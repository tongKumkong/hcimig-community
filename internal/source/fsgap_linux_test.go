package source

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"hcimig/internal/transfer"
)

// extentsOf is where a file lies (FIEMAP), in bytes of its file system.
func extentsOf(f *os.File) (l []transfer.Extent, err error) {
	const head, rec, most = 32, 56, 2000
	b := make([]byte, head+rec*most)
	*(*uint64)(unsafe.Pointer(&b[8])) = 1<<64 - 1
	*(*uint32)(unsafe.Pointer(&b[24])) = most
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0xC020660B, uintptr(unsafe.Pointer(&b[0]))); e != 0 {
		return nil, e
	}
	for i := 0; i < int(*(*uint32)(unsafe.Pointer(&b[20]))); i++ {
		r := b[head+i*rec:]
		l = append(l, transfer.Extent{Offset: int64(*(*uint64)(unsafe.Pointer(&r[8]))), Length: int64(*(*uint64)(unsafe.Pointer(&r[16])))})
	}
	return mergeExtents(l), nil
}

// XFS moves the data of files without writing it: xfs_fsr lets two files change
// their places (asNobody). What they hold must never be called free.
// Needs root and loop devices: scripts/test-live-linux.sh runs it.
func TestRealKernelFreeSpaceWhilePlacesMove(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-live-linux.sh runs it")
	}
	dir := t.TempDir()
	must := func(out string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return out
	}
	img, mnt := filepath.Join(dir, "img"), filepath.Join(dir, "mnt")
	mbr := make([]byte, 512)
	mbr[446+4], mbr[510], mbr[511] = 0x83, 0x55, 0xAA
	for i, n := range []uint32{2048, 600<<20/512 - 2048} {
		for b := 0; b < 4; b++ {
			mbr[446+8+4*i+b] = byte(n >> (8 * b))
		}
	}
	os.WriteFile(img, mbr, 0o600)
	os.Truncate(img, 600<<20)
	loop, part, err := liveDisk(img)
	must(part, err)
	defer func() { os.Remove(part); run("losetup", "-d", loop) }()
	must(run("mkfs.xfs", "-q", "-f", "-m", "metadir=0,rmapbt=1", "-i", "exchange=0,nrext64=0", "-n", "parent=0", part))
	os.Mkdir(mnt, 0o700)
	must(run("mount", "-t", "xfs", part, mnt))
	defer run("umount", mnt)
	var files []*os.File
	for _, n := range []string{"a", "b"} {
		b := make([]byte, 16<<20)
		rand.New(rand.NewSource(1)).Read(b)
		if err := os.WriteFile(filepath.Join(mnt, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(filepath.Join(mnt, n))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		files = append(files, f)
	}
	run("sync")
	var held []transfer.Extent
	for _, f := range files {
		l, err := extentsOf(f)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, l...)
	}
	held = mergeExtents(held)
	stop := make(chan bool)
	var swaps int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if out, err := exec.Command("xfs_io", "-c", "swapext "+mnt+"/a", mnt+"/b").CombinedOutput(); err != nil || strings.Contains(string(out), "xfs_") {
				t.Errorf("swapext: %v %s", err, out)
				return
			}
			atomic.AddInt64(&swaps, 1)
		}
	}()
	asked, wrong := 0, 0
	said := ""
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); asked++ {
		var free []transfer.Extent
		for _, p := range mountedPlaces(readMap([]string{filepath.Base(loop)})) {
			fs, err := openFS(p)
			if err != nil {
				t.Fatal(err)
			}
			a, err := fs.free()
			fs.f.Close()
			if err != nil {
				t.Fatal(err)
			}
			free = append(free, a.free[filepath.Base(part)]...)
		}
		if len(free) == 0 {
			t.Fatal("nothing is free")
		}
		if left := extentBytes(subtractExtents(held, mergeExtents(free))); left != extentBytes(held) {
			wrong++
			said = fmt.Sprintf("%s of %s", transfer.Human(extentBytes(held)-left), transfer.Human(extentBytes(held)))
		}
	}
	close(stop)
	wg.Wait()
	t.Logf("asked %d times while two files changed places %d times; wrong %d times", asked, atomic.LoadInt64(&swaps), wrong)
	if wrong > 0 {
		t.Errorf("%d of %d answers called places of the two files free (%s)", wrong, asked, said)
	}
	if swaps < 20 {
		t.Errorf("only %d swaps", swaps)
	}
}

// /proc/swaps names swap by its node in /dev, which need not have the name that the
// kernel gives the device. Taken for that name, all of another partition was free.
// Needs root and loop devices: scripts/test-live-linux.sh runs it.
func TestRealKernelFreeSpaceOfAnotherName(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-live-linux.sh runs it")
	}
	dir := t.TempDir()
	var loop [2]string
	for i := range loop {
		img := filepath.Join(dir, fmt.Sprint(i))
		os.WriteFile(img, make([]byte, 1<<20), 0o600)
		out, err := run("losetup", "-f", "--show", img)
		if err != nil {
			t.Fatal(out)
		}
		defer run("losetup", "-d", out)
		loop[i] = out
	}
	node := filepath.Join(dir, filepath.Base(loop[1])) // called like the second, and is the first
	var st syscall.Stat_t
	if err := syscall.Stat(loop[0], &st); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mknod(node, syscall.S_IFBLK|0o600, int(st.Rdev)); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	os.Symlink(loop[1], link)
	for path, want := range map[string]string{node: filepath.Base(loop[0]), loop[1]: filepath.Base(loop[1]), link: filepath.Base(loop[1]), dir: "", dir + "/0": "", dir + "/none": ""} {
		if got := blockName(path); got != want {
			t.Errorf("%s is %q, want %q", path, got, want)
		}
	}
}
