//go:build linux

package track

import (
	"encoding/binary"
	"fmt"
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

	"hcimig/internal/platform"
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
// (or a partition under it), making one where the container has none. Its /dev
// is a copy from its start: a name there can stand for another disk by now.
func blockNode(t *testing.T, sysDir, name string) string {
	t.Helper()
	dev, err := readDev(filepath.Join(sysDir, "dev"))
	if err != nil {
		t.Fatal(err)
	}
	p := "/dev/" + name
	var st syscall.Stat_t
	if syscall.Stat(p, &st) == nil && uint64(st.Rdev) == uint64(mkdev(dev.major, dev.minor)) {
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
// are exactly what Since reports between two cuts, at 4 KiB alignment;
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

// realKernel skips where nothing can be traced. instances: where the kernel has
// its tracing instances; "" for one that has only perf events (perf_linux.go).
func realKernel(t *testing.T) (instances string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	root, _, err := findTracefs(Config{})
	if err == nil {
		return filepath.Join(root, "instances")
	}
	if _, perr := os.Stat("/proc/sys/kernel/perf_event_paranoid"); perr != nil || !platform.OldLinux(readTrim("/proc/sys/kernel/osrelease")) {
		t.Skipf("no tracefs: %v", err)
	}
	return ""
}

func realKernelRun(t *testing.T) {
	instances := realKernel(t)
	rel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	t.Logf("kernel %s", strings.TrimSpace(string(rel)))
	name, node, partNode := testDisk(t)

	if instances != "" { // a leftover of a run that crashed is removed and made again
		os.Mkdir(filepath.Join(instances, "hcimig-test"), 0o700)
	}

	tr, err := Start(Config{PerfEvents: true, Instance: "hcimig-test", Logf: t.Logf})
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
		{Offset: 1 << 20, Length: 4 << 10},
		{Offset: 10<<20 + 4096, Length: 64 << 10},
		{Offset: 21 << 20, Length: 4 << 10},
		{Offset: 30 << 20, Length: 8 << 10},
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
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	if _, err := os.Stat(filepath.Join(instances, "hcimig-test")); instances != "" && !os.IsNotExist(err) {
		t.Fatalf("the instance is still there after Close: %v", err)
	}
	if n := perfFiles(); n != 0 {
		t.Fatalf("%d perf events are still there after Close", n)
	}
}

// A burst that the buffer does not hold, on a real kernel: that pass compares
// the disk, the buffer grows while something keeps writing, and the record goes
// on. Current kernels record nothing while they enlarge a buffer.
func TestRealKernelAfterALoss(t *testing.T) {
	instances := realKernel(t)
	name, node, _ := testDisk(t)
	tr, err := Start(Config{PerfEvents: true, Instance: "hcimig-test", BufferKB: 8, Logf: t.Logf})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer tr.Close()
	if err := tr.Add(name); err != nil {
		t.Fatal(err)
	}
	cut := func() string {
		t.Helper()
		tok, err := tr.Cut(name)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	t1 := cut()
	lost0, _ := tr.lostNow()
	for i := 0; ; i++ {
		if n, _ := tr.lostNow(); n != lost0 {
			break
		}
		if i == 40 {
			t.Fatal("no event was lost")
		}
		var wg sync.WaitGroup
		tr.mu.Lock() // the reader waits: on a quiet machine it keeps up with this
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for k := 0; k < 100; k++ {
					directWrite(t, node, int64(w*100+k)<<12, 4096)
				}
			}(w)
		}
		wg.Wait()
		tr.mu.Unlock()
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for k := 0; ; k++ {
			select {
			case <-stop:
				return
			default:
				directWrite(t, node, int64(8<<20+k%256<<12), 4096)
			}
		}
	}()
	cut()
	close(stop)
	<-done
	why := "lost"
	if tr.k.old() {
		why = "did not show every write"
	}
	if _, err := tr.Since(name, t1); err == nil || !strings.Contains(err.Error(), why) {
		t.Fatalf("events were lost: %v", err)
	}
	var kb int // the kernel rounds up
	if p, ok := tr.k.(*perfTrace); ok {
		kb = p.kb
	} else {
		fmt.Sscan(readTrim(filepath.Join(instances, "hcimig-test", "buffer_size_kb")), &kb)
	}
	if kb < 32 {
		t.Fatalf("the buffer has %d KiB for each CPU, want 32", kb)
	}
	cut() // the writer went on during the cut before: this generation may lack events too
	t2 := cut()
	directWrite(t, node, 5<<20, 4096)
	cut()
	if e, err := tr.Since(name, t2); err != nil || !reflect.DeepEqual(e, []transfer.Extent{{Offset: 5 << 20, Length: Granularity}}) {
		t.Fatalf("one write later: %v %v", e, err)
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
	realKernel(t)
	name, node, partNode := testDisk(t)
	tr, err := Start(Config{PerfEvents: true, Instance: "hcimig-test", Logf: t.Logf})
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
	ended := make(chan struct{})
	var writes int64
	go func() {
		defer close(ended)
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
				select {
				case <-resume:
				case <-stop: // the test has failed meanwhile
					return
				}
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
	defer func() { close(stop); <-ended }()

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
			select {
			case pause <- ack:
				<-ack
			case <-ended:
				t.FailNow() // the writer has said why
			}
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

// The steps at the end of a final copy (transfer/settle.go) on a real kernel.
// A program writes to one place after another, each write begun when the one
// before has ended. What was written up to a step is read again; a round in
// which no write to those places was handed to the disk gives a copy that
// holds the writes up to some moment and none after it: read out of it, the
// numbers of the writes have no gap. How long a step takes is logged.
func TestRealKernelStepsShowOneMoment(t *testing.T) {
	realKernel(t)
	name, node, _ := testDisk(t)
	tr, err := Start(Config{PerfEvents: true, Instance: "hcimig-test", Logf: t.Logf})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer tr.Close()
	if err := tr.Add(name); err != nil {
		t.Fatal(err)
	}
	const places, first = 2000, 8 << 20 // 4 KiB each, one after the other
	// Another test may have left something in them.
	empty, err := os.OpenFile(node, os.O_WRONLY|syscall.O_DIRECT, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = empty.WriteAt(transfer.AlignedBuf(places*4096), first)
	if empty.Close(); err != nil {
		t.Fatal(err)
	}
	src, err := os.OpenFile(node, os.O_RDONLY|syscall.O_DIRECT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	stop := make(chan struct{})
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
		b := transfer.AlignedBuf(4096)
		for n := uint64(1); ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			binary.LittleEndian.PutUint64(b, n)
			if _, err := w.WriteAt(b, first+int64(n%places)*4096); err != nil {
				t.Error(err)
				return
			}
			time.Sleep(200 * time.Microsecond)
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	time.Sleep(50 * time.Millisecond)

	exact, rounds := 0, 0
	var longest time.Duration
	for copyNo := 0; copyNo < 12; copyNo++ {
		toks, errs := tr.CutDisks([]string{name})
		if errs[0] != nil {
			t.Fatal(errs[0])
		}
		replica := make([]byte, places*4096)
		buf := transfer.AlignedBuf(64 << 10)
		read := func(off, n int64) {
			for n > 0 {
				k := int64(len(buf))
				if k > n {
					k = n
				}
				if _, err := src.ReadAt(buf[:k], off); err != nil {
					t.Fatal(err)
				}
				for i := int64(0); i < k; i++ {
					if at := off + i - first; at >= 0 && at < int64(len(replica)) {
						replica[at] = buf[i]
					}
				}
				off, n = off+k, n-k
			}
		}
		// The copy itself: slow, from the last place to the first, so that
		// it shows no one moment.
		for i := places/16 - 1; i >= 0; i-- {
			read(first+int64(i)*64<<10, 64<<10)
			time.Sleep(time.Millisecond)
		}
		step := func(since string) Stepped {
			t0 := time.Now()
			st := tr.Step([]string{name}, []string{since})[0]
			if d := time.Since(t0); d > longest {
				longest = d
			}
			if st.Err != nil {
				t.Fatal(st.Err)
			}
			return st
		}
		for st, tries := step(toks[0]), 0; tries < 200; tries++ {
			for _, e := range st.Written {
				read(e.Offset, e.Length)
			}
			rounds++
			next := step(st.Token)
			hit := false
			for _, a := range st.Written {
				for _, b := range next.Begun {
					hit = hit || a.Offset < b.Offset+b.Length && b.Offset < a.Offset+a.Length
				}
			}
			if st = next; !hit {
				exact++
				break
			}
		}
		var top uint64
		for i := 0; i < places; i++ {
			if n := binary.LittleEndian.Uint64(replica[i*4096:]); n > top {
				top = n
			}
		}
		for i := uint64(0); i < places && i < top; i++ {
			n := top - i
			if got := binary.LittleEndian.Uint64(replica[n%places*4096:]); got != n {
				t.Fatalf("copy %d holds write %d but not write %d, which had ended before it (its place holds %d)", copyNo, top, n, got)
			}
		}
	}
	if exact != 12 {
		t.Errorf("%d of 12 copies came to one moment", exact)
	}
	t.Logf("%d rounds for 12 copies; the longest step took %s", rounds, longest.Round(10*time.Microsecond))
}
