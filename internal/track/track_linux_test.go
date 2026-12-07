//go:build linux

package track

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"hcimig/internal/transfer"
)

// The kernel filters chosen by version: never a glob character class on a
// kernel that would take it literally (and so filter out every write).
func TestReadFiltersByKernel(t *testing.T) {
	for rel, want := range map[string][]string{
		"3.10.0-1160.el7.x86_64":   nil,
		"4.9.0-19-amd64":           nil,
		"4.14.336":                 {`rwbs ~ "[!R]*"`},
		"4.18.0-553.el8_10.x86_64": {`!(rwbs ~ "R*")`, `rwbs ~ "[!R]*"`},
		"6.8.0-117-generic":        {`!(rwbs ~ "R*")`, `rwbs ~ "[!R]*"`},
		"":                         nil,
	} {
		if got := readFilters(rel); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q, want %q", rel, got, want)
		}
	}
}

const (
	loopCtlGetFree  = 0x4C82
	loopSetFd       = 0x4C00
	loopClrFd       = 0x4C01
	loopSetStatus64 = 0x4C04
	loFlagsPartscan = 8
	blkDiscard      = 0x1277
)

func ioctl(fd uintptr, req, arg uintptr) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg); e != 0 {
		return e
	}
	return nil
}

func mkdev(major, minor uint32) int {
	return int((uint64(major&0xfff) << 8) | uint64(minor&0xff) | (uint64(minor&^0xff) << 12))
}

// blockNode returns a device node for a block device listed in /sys/block
// (or a partition under it), making one where the container has none.
func blockNode(t *testing.T, sysDir, name string) string {
	t.Helper()
	dev, err := readDev(filepath.Join(sysDir, "dev"))
	if err != nil {
		t.Fatal(err)
	}
	p := "/dev/" + name
	if _, err := os.Stat(p); err == nil {
		return p
	}
	p = filepath.Join(t.TempDir(), name)
	if err := syscall.Mknod(p, syscall.S_IFBLK|0o600, mkdev(dev.major, dev.minor)); err != nil {
		t.Fatalf("mknod %s: %v", p, err)
	}
	return p
}

// loopDisk attaches a 64 MiB file with an MBR and one partition (from
// sector 2048 to the end) as a loop device that shows its partitions.
func loopDisk(t *testing.T) (name, node, partNode string) {
	t.Helper()
	const size = 64 << 20
	img := filepath.Join(t.TempDir(), "disk.img")
	f, err := os.OpenFile(img, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	mbr := make([]byte, 512)
	e := mbr[446:]
	e[4] = 0x83
	binary.LittleEndian.PutUint32(e[8:], 2048)
	binary.LittleEndian.PutUint32(e[12:], size/512-2048)
	mbr[510], mbr[511] = 0x55, 0xAA
	if _, err := f.WriteAt(mbr, 0); err != nil {
		t.Fatal(err)
	}
	f.Sync()
	ctl, err := os.OpenFile("/dev/loop-control", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no loop devices here: %v", err)
	}
	defer ctl.Close()
	n, _, e1 := syscall.Syscall(syscall.SYS_IOCTL, ctl.Fd(), loopCtlGetFree, 0)
	if e1 != 0 {
		t.Skipf("no free loop device: %v", e1)
	}
	name = "loop" + strconv.Itoa(int(n))
	node = "/dev/" + name
	if _, err := os.Stat(node); err != nil {
		node = filepath.Join(t.TempDir(), name)
		if err := syscall.Mknod(node, syscall.S_IFBLK|0o600, mkdev(7, uint32(n))); err != nil {
			t.Fatalf("mknod %s: %v", node, err)
		}
	}
	lf, err := os.OpenFile(node, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := ioctl(lf.Fd(), loopSetFd, f.Fd()); err != nil {
		t.Fatalf("LOOP_SET_FD: %v", err)
	}
	t.Cleanup(func() {
		if lf, err := os.OpenFile(node, os.O_RDWR, 0); err == nil {
			ioctl(lf.Fd(), loopClrFd, 0)
			lf.Close()
		}
	})
	var info [232]byte
	binary.LittleEndian.PutUint32(info[52:], loFlagsPartscan)
	copy(info[56:], img)
	if err := ioctl(lf.Fd(), loopSetStatus64, uintptr(unsafe.Pointer(&info[0]))); err != nil {
		t.Fatalf("LOOP_SET_STATUS64: %v", err)
	}
	part := filepath.Join("/sys/block", name, name+"p1")
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(filepath.Join(part, "dev")); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(part, "dev")); err != nil {
		t.Fatalf("the partition of %s did not appear", name)
	}
	return name, node, blockNode(t, part, name+"p1")
}

// testDisk is the disk the real-kernel tests write to: a new loop device,
// or the scratch disk named by HCIMIG_TRACK_TEST_DISK (for kernels whose
// loop devices keep no I/O counters, such as 3.10: a disk of a test VM
// with an MBR partition starting at sector 2048 and at least 64 MiB; its
// content is destroyed).
func testDisk(t *testing.T) (name, node, partNode string) {
	name = os.Getenv("HCIMIG_TRACK_TEST_DISK")
	if name == "" {
		return loopDisk(t)
	}
	sys := filepath.Join("/sys/block", name)
	return name, blockNode(t, sys, name), blockNode(t, filepath.Join(sys, name+"1"), name+"1")
}

func directWrite(t *testing.T, path string, off int64, n int) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_DIRECT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := transfer.AlignedBuf(n)
	for i := range buf {
		buf[i] = byte(i*7 + 1)
	}
	if _, err := f.WriteAt(buf, off); err != nil {
		t.Fatalf("write %s at %d: %v", path, off, err)
	}
}

// On a real kernel: writes to known places of a loop device (O_DIRECT,
// through the page cache with fdatasync, through a partition, a discard)
// are exactly what Since reports between two cuts, at 64 KiB alignment;
// reads are not; a generation without writes is empty; Close removes the
// instance; a leftover instance of a crashed run is taken over. Runs as
// root with tracefs and loop devices (scripts/test-track-linux.sh).
func TestRealKernelTracksALoopDevice(t *testing.T) {
	realKernelRun(t)
}

// The same where the kernel takes no filter: reads reach the pipe and are
// dropped by the tracker.
func TestRealKernelWithoutKernelFilter(t *testing.T) {
	noKernelFilter = true
	defer func() { noKernelFilter = false }()
	realKernelRun(t)
}

func realKernelRun(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	rel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	t.Logf("kernel %s", strings.TrimSpace(string(rel)))
	name, node, partNode := testDisk(t)

	// A leftover of a run that crashed is removed and made again.
	root, _, err := findTracefs(Config{})
	if err != nil {
		t.Skipf("no tracefs: %v", err)
	}
	os.Mkdir(filepath.Join(root, "instances", "hcimig-test"), 0o700)

	tr, err := Start(Config{Instance: "hcimig-test", Logf: t.Logf})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Log(tr.Describe())
	closed := false
	defer func() {
		if !closed {
			tr.Close()
		}
	}()
	if err := tr.Add(name); err != nil {
		t.Fatal(err)
	}
	t1, err := tr.Cut(name)
	if err != nil {
		t.Fatal(err)
	}

	directWrite(t, node, 1<<20, 4096)         // 4 KiB at 1 MiB
	directWrite(t, node, 10<<20+4096, 64<<10) // 64 KiB across two areas
	directWrite(t, partNode, 20<<20, 4096)    // the partition: 1 MiB + 20 MiB on the disk
	f, err := os.OpenFile(node, os.O_RDWR, 0) // through the page cache
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, 8192), 30<<20); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Fdatasync(int(f.Fd())); err != nil {
		t.Fatal(err)
	}
	rng := [2]uint64{40 << 20, 1 << 20}
	discarded := ioctl(f.Fd(), blkDiscard, uintptr(unsafe.Pointer(&rng[0]))) == nil
	f.Close()
	r, err := os.OpenFile(node, os.O_RDONLY|syscall.O_DIRECT, 0) // reads: not reported
	if err != nil {
		t.Fatal(err)
	}
	r.ReadAt(transfer.AlignedBuf(1<<20), 50<<20)
	r.Close()

	t2, err := tr.Cut(name)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tr.Since(name, t1)
	if err != nil {
		t.Fatal(err)
	}
	want := []transfer.Extent{
		{Offset: 1 << 20, Length: 64 << 10},
		{Offset: 10 << 20, Length: 128 << 10},
		{Offset: 21 << 20, Length: 64 << 10},
		{Offset: 30 << 20, Length: 64 << 10},
	}
	if discarded {
		want = append(want, transfer.Extent{Offset: 40 << 20, Length: 1 << 20})
	} else {
		t.Log("the disk refused the discard; not tested")
	}
	tr.mu.Lock()
	d := tr.disks[name]
	t.Logf("traced: %d sectors queued, %d completed; request events seen: %v; events naming the partition: %d", d.bioSum, d.rqSum, d.sawRQ, d.viaPart)
	tr.mu.Unlock()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("written between the cuts:\n got %v\nwant %v", got, want)
	}
	if _, err := tr.Cut(name); err != nil {
		t.Fatal(err)
	}
	if e, err := tr.Since(name, t2); err != nil || len(e) != 0 {
		t.Fatalf("a generation without writes: %v %v", e, err)
	}
	inst := filepath.Join(root, "instances", "hcimig-test")
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	if _, err := os.Stat(inst); !os.IsNotExist(err) {
		t.Fatalf("the instance is still there after Close: %v", err)
	}
}

// What a migration does, on a real kernel, while something keeps writing:
// a first pass copies the whole disk, every later pass copies only the
// areas Since reports. Every other pass the writer is paused before the
// cut (its last write done and synced), and right after that pass the copy
// must equal the disk byte for byte: every write finished before a cut is
// in the areas up to that cut. The other passes cut and copy while the
// writer runs, so writes also fall during and across cuts.
func TestRealKernelCopyWhileWriting(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if _, _, err := findTracefs(Config{}); err != nil {
		t.Skipf("no tracefs: %v", err)
	}
	name, node, partNode := testDisk(t)
	tr, err := Start(Config{Instance: "hcimig-test", Logf: t.Logf})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer tr.Close()
	if err := tr.Add(name); err != nil {
		t.Fatal(err)
	}
	const size = 64 << 20
	src, err := os.OpenFile(node, os.O_RDONLY|syscall.O_DIRECT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	replica := make([]byte, size)
	buf := transfer.AlignedBuf(1 << 20)
	copyArea := func(off, n int64) {
		for n > 0 {
			k := int64(len(buf))
			if k > n {
				k = n
			}
			if _, err := src.ReadAt(buf[:k], off); err != nil {
				t.Fatalf("read at %d: %v", off, err)
			}
			copy(replica[off:], buf[:k])
			off, n = off+k, n-k
		}
	}
	compare := func(pass int) {
		for off := int64(0); off < size; off += int64(len(buf)) {
			if _, err := src.ReadAt(buf, off); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < len(buf); i += 4096 {
				if string(buf[i:i+4096]) != string(replica[off+int64(i):off+int64(i)+4096]) {
					t.Fatalf("pass %d: the copy differs from the disk at %d: a write finished before the cut was not reported", pass, off+int64(i))
				}
			}
		}
	}

	pause := make(chan chan struct{})
	resume := make(chan struct{})
	stop := make(chan struct{})
	var writes int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		w, err := os.OpenFile(node, os.O_WRONLY|syscall.O_DIRECT, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer w.Close()
		pw, err := os.OpenFile(partNode, os.O_RDWR, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer pw.Close()
		b := transfer.AlignedBuf(64 << 10)
		seed := uint64(time.Now().UnixNano())
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case ack := <-pause:
				close(ack)
				<-resume
			default:
			}
			seed = seed*6364136223846793005 + 1442695040888963407
			for i := range b {
				b[i] = byte(seed>>32) + byte(i)
			}
			ln := int64(4096) << (seed >> 60 % 5) // 4 to 64 KiB
			off := int64(seed>>8) % (size - (1 << 20) - ln) &^ 4095
			if n%5 == 4 { // through the partition and the page cache
				pw.WriteAt(b[:ln], off)
				syscall.Fdatasync(int(pw.Fd()))
			} else if _, err := w.WriteAt(b[:ln], off); err != nil {
				t.Error(err)
				return
			}
			atomic.AddInt64(&writes, 1)
		}
	}()
	defer func() { close(stop); wg.Wait() }()

	tok, err := tr.Cut(name)
	if err != nil {
		t.Fatal(err)
	}
	copyArea(0, size)
	var read int64
	for pass := 1; pass <= 30; pass++ {
		time.Sleep(10 * time.Millisecond)
		quiet := pass%2 == 0
		if quiet {
			ack := make(chan struct{})
			pause <- ack
			<-ack
		}
		next, err := tr.Cut(name)
		if err != nil {
			t.Fatal(err)
		}
		ext, err := tr.Since(name, tok)
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		for _, e := range ext {
			copyArea(e.Offset, e.Length)
			read += e.Length
		}
		tok = next
		if quiet {
			compare(pass)
			resume <- struct{}{}
		}
	}
	t.Logf("%d writes; the copy equalled the disk after every quiet pass; the later passes read %d MiB in all", atomic.LoadInt64(&writes), read>>20)
}
