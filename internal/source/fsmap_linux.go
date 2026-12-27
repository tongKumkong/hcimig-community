package source

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"hcimig/internal/transfer"
)

// The questions to the file systems of a running Linux (fsmap.go).
const (
	fsGetMap     = 0xC0C0583B // FS_IOC_GETFSMAP, _IOWR('X', 59, struct fsmap_head)
	btrfsSearch  = 0xC0709411 // BTRFS_IOC_TREE_SEARCH_V2
	btrfsDevInfo = 0xD000941E // BTRFS_IOC_DEV_INFO
	btrfsFSInfo  = 0x8400941F // BTRFS_IOC_FS_INFO
	btrfsSpaces  = 0xC0109414 // BTRFS_IOC_SPACE_INFO

	// freeLimit: how long a file system has for its answer. One of 16 TiB with
	// millions of files needs some seconds.
	freeLimit = 2 * time.Minute
)

// fsmapRecs: records in one answer. XFS keeps one of its areas locked while it writes
// down what is free there, so it is asked for little at a time. ext4 locks nothing for
// long, but lists the places of its own structures anew for every answer, in all of
// the file system.
var fsmapRecs = map[string]int{"xfs": 4 << 10, "ext4": 64 << 10}

// syncFS is the number of syncfs, which writes out one file system. Where it is
// not known here all of them are written out.
var syncFS = map[string]uintptr{"amd64": 306, "386": 344, "arm64": 267}[runtime.GOARCH]

// freeOn is what the mounted file systems call free on a disk, and the swap in
// use there. Each of them has a line in the copy's record.
func freeOn(disk string, logf func(string, ...interface{})) (free []transfer.Extent) {
	m := readMap([]string{disk})
	for _, p := range mountedPlaces(m) {
		p, dev := p, ""
		for name := range p.devs {
			if dev == "" || name < dev {
				dev = name
			}
		}
		a, err := inTime(p.id, freeLimit, func() (*fsFree, error) {
			fs, err := openFS(p)
			if err != nil {
				return nil, err
			}
			defer fs.f.Close()
			return askFree(fs)
		})
		if err != nil {
			logf("%s %s on %s: read whole, free space included (%v)", dev, p.kind, disk, err)
			continue
		}
		var here []transfer.Extent
		for name, l := range p.devs {
			here = append(here, onDisk(l, disk, a.free[name])...)
		}
		here = wholeBlocks(here, transfer.DefaultBlockSize)
		logf("%s", a.line(p.kind, disk, extentBytes(here)))
		free = append(free, here...)
	}
	for _, dev := range swapAreas(readTrim("/proc/swaps")) {
		// Its first page says that it is swap, and is kept.
		here := onDisk(m.pieces(blockName(dev), 0), disk, []transfer.Extent{{Offset: 64 << 10, Length: 1 << 60}})
		if here = wholeBlocks(here, transfer.DefaultBlockSize); len(here) > 0 {
			logf("%s swap: %s on %s are not read, a machine that starts anew uses nothing of it", dev, transfer.Human(extentBytes(here)), disk)
			free = append(free, here...)
		}
	}
	return free
}

// blockName is the kernel's name of the block device that a node in /dev stands for
// ("": none). The node's own name says nothing: /dev/mapper/sda2 can be a device that
// lies on sda2, or on another disk.
func blockName(node string) string {
	var st syscall.Stat_t
	if syscall.Stat(node, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFBLK {
		return ""
	}
	d := uint64(st.Rdev)
	real, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/block/%d:%d", d>>8&0xfff|d>>32&^0xfff, d&0xff|d>>12&^0xff))
	if err != nil {
		return ""
	}
	return filepath.Base(real)
}

// mountedFS is a file system that can be asked by a folder of it that is open.
type mountedFS struct {
	fsPlace
	f    *os.File
	line mountLine
}

const mountInfo = "/proc/self/mountinfo"

// openFS finds a place where the file system is mounted. What lies there can be
// covered by another one, so it is asked who it is.
func openFS(p fsPlace) (*mountedFS, error) {
	why := errors.New("it is not mounted where this program sees it")
	for _, l := range mountLines(readTrim(mountInfo)) {
		if l.kind != p.kind && !(p.kind == "ext4" && (l.kind == "ext3" || l.kind == "ext2")) {
			continue
		}
		if p.kind != "btrfs" && l.dev != sysText("/sys/class/block/"+filepath.Base(p.dir)+"/dev") {
			continue
		}
		f, err := os.Open(l.point)
		if err != nil {
			continue
		}
		fs := &mountedFS{fsPlace: p, f: f, line: l}
		if !fs.itself() {
			f.Close()
			continue
		}
		if l.ro {
			why = errors.New("it is mounted read-only")
			f.Close()
			continue
		}
		return fs, nil
	}
	return nil, why
}

func (fs *mountedFS) itself() bool {
	if fs.kind == "btrfs" {
		b := make([]byte, 1024)
		if fs.ioctl(btrfsFSInfo, b) != nil {
			return false
		}
		u := b[16:32]
		return filepath.Base(fs.dir) == fmt.Sprintf("%x-%x-%x-%x-%x", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
	}
	major, minor, err := fs.dev()
	return err == nil && fs.line.dev == fmt.Sprintf("%d:%d", major, minor)
}

// dev is the device that the folder says it is on.
func (fs *mountedFS) dev() (major, minor uint32, err error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(int(fs.f.Fd()), &st); err != nil {
		return 0, 0, err
	}
	d := uint64(st.Dev)
	return uint32(d>>8&0xfff | d>>32&^0xfff), uint32(d&0xff | d>>12&^0xff), nil
}

func (fs *mountedFS) ioctl(req uintptr, b []byte) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fs.f.Fd(), req, uintptr(unsafe.Pointer(&b[0]))); e != 0 {
		return e
	}
	return nil
}

func (fs *mountedFS) flush() error {
	if syncFS == 0 {
		syscall.Sync()
		return nil
	}
	if _, _, e := syscall.Syscall(syncFS, fs.f.Fd(), 0, 0); e != 0 {
		return fmt.Errorf("it could not be written out: %w", e)
	}
	return nil
}

// flushOne is flushDisks's: false where another file system covers the place, for
// one that names another device than its mount does (Btrfs), and on a kernel
// before 2.6.39.
func flushOne(l mountLine) (bool, error) {
	f, err := os.Open(l.point)
	if err != nil {
		return false, nil
	}
	defer f.Close()
	fs := &mountedFS{f: f, line: l}
	if !fs.itself() {
		return false, nil
	}
	if err = fs.flush(); errors.Is(err, syscall.ENOSYS) {
		return false, nil
	}
	return true, err
}

// sound: a file system that has stopped itself for an error keeps in memory
// what it could not write any more, and one that has found errors may have lost
// count of what is free.
func (fs *mountedFS) sound() error {
	for _, l := range mountLines(readTrim(mountInfo)) {
		if l.dev == fs.line.dev && l.point == fs.line.point && l.ro {
			return errors.New("it takes no writes any more")
		}
	}
	if n := sysText(fs.dir + "/errors_count"); n != "" && n != "0" {
		return errors.New("it has found errors in itself")
	}
	if _, err := fs.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := fs.f.Readdirnames(1); err != nil && err != io.EOF {
		return err
	}
	return nil
}

// asNobody runs ask on a thread of its own that has laid down the right to
// administer the system (CAP_SYS_ADMIN); the thread ends with it. An XFS that
// notes the owner of every place (rmapbt, which mkfs.xfs makes since 6.6) answers
// whoever has that right from those notes, and calls free what has no owner. But
// a place that goes from one file to another has none for a moment, whatever it
// holds. xfs_fsr does that (14 of 5,700 answers of kernel 6.8 called the whole of
// two files free while they changed places) and, by the kernel's source, the end
// of a write to a file that shares places. Anybody else is told what is in the
// file system's own list of free places, where nothing is that is in use.
func asNobody(ask func() error) error {
	end := make(chan error, 1)
	go func() {
		runtime.LockOSThread()           // and never unlocked: Go ends the thread
		head := [2]uint32{0x20080522, 0} // struct __user_cap_header_struct: version 3, this thread
		var caps [6]uint32               // effective, permitted, inheritable; the first 32 rights, then the others
		if _, _, e := syscall.RawSyscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&head)), uintptr(unsafe.Pointer(&caps)), 0); e != 0 {
			end <- fmt.Errorf("the rights of this program are not known: %v", e)
			return
		}
		caps[0] &^= 1 << 21 // CAP_SYS_ADMIN
		if _, _, e := syscall.RawSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&head)), uintptr(unsafe.Pointer(&caps)), 0); e != 0 {
			end <- fmt.Errorf("a right of this program could not be laid down: %v", e)
			return
		}
		end <- ask()
	}()
	return <-end
}

// size is its own count.
func (fs *mountedFS) size() (*fsFree, error) {
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(int(fs.f.Fd()), &st); err != nil {
		return nil, err
	}
	unit := int64(st.Bsize)
	return &fsFree{name: fs.line.point, size: int64(st.Blocks) * unit, used: int64(st.Blocks-st.Bfree) * unit}, nil
}

func (fs *mountedFS) free() (*fsFree, error) {
	a, err := fs.size()
	if err != nil {
		return nil, err
	}
	a.free = map[string][]transfer.Extent{}
	if fs.kind == "btrfs" {
		return a, fs.freeBtrfs(a)
	}
	major, minor, err := fs.dev()
	if err != nil {
		return nil, err
	}
	b, l := fsmapAsk(fsmapRecs[fs.kind]), &freeList{least: transfer.DefaultBlockSize, only: fs.kind == "xfs"}
	end := time.Now().Add(freeLimit)
	ask := func() error {
		for done := false; !done; {
			if time.Now().After(end) {
				return errors.New("it did not say in time what is free") // and nobody waits any more
			}
			err := fs.ioctl(fsGetMap, b)
			if err == syscall.ENOTTY || err == syscall.EOPNOTSUPP || err == syscall.EINVAL {
				return errors.New("this kernel does not say what is free in it")
			} else if err != nil {
				return err
			}
			if done, err = fsmapRead(b, encodeDev(major, minor), l); err != nil {
				return err
			}
		}
		return nil
	}
	if l.only {
		err = asNobody(ask)
	} else {
		err = ask()
	}
	if err != nil {
		return nil, err
	}
	if tooMuchFree(l.l, a.size-a.used, a.size) {
		return nil, errors.New("the kernel's map of it does not agree with its own count of free space")
	}
	a.free[filepath.Base(fs.dir)] = l.l
	return a, nil
}

// freeBtrfs asks for what each device has given out. Btrfs counts that too: when
// the sum is another one, an area was given out just now, and is not in the tree
// yet.
func (fs *mountedFS) freeBtrfs(a *fsFree) error {
	le, info := binary.LittleEndian, make([]byte, 1024)
	if err := fs.ioctl(btrfsFSInfo, info); err != nil {
		return err
	}
	spaces := make([]byte, 16+24*64)
	le.PutUint64(spaces, 64)
	if err := fs.ioctl(btrfsSpaces, spaces); err != nil {
		return err
	} else if btrfsParity(spaces) {
		return errors.New("it has RAID 5 or 6, and their parity covers what is free as well")
	}
	for id := uint64(1); id <= le.Uint64(info); id++ {
		for try := 0; ; try++ {
			var used []transfer.Extent
			for from, none := uint64(0), false; !none; {
				b := btrfsAsk(id, from, 64<<10)
				err := fs.ioctl(btrfsSearch, b)
				if err == nil {
					used, none, err = btrfsRead(b, id, used)
				}
				if err != nil {
					return fmt.Errorf("its device tree cannot be read: %v", err)
				}
				if n := len(used); n > 0 {
					from = uint64(used[n-1].Offset) + 1
				}
			}
			dev := make([]byte, 4096)
			le.PutUint64(dev, id)
			if err := fs.ioctl(btrfsDevInfo, dev); err == syscall.ENODEV {
				break // no device has this number
			} else if err != nil {
				return err
			}
			path := dev[3072:]
			if i := strings.IndexByte(string(path), 0); i >= 0 {
				path = path[:i]
			}
			if name := blockName(string(path)); fs.devs[name] == nil {
				break // read whole: not known which one it is
			} else if extentBytes(used) == int64(le.Uint64(dev[24:])) {
				a.free[name] = btrfsFree(used, int64(le.Uint64(dev[32:])))
				break
			}
			if try == 5 {
				return errors.New("what it has given out does not agree with its own count")
			}
			if err := fs.flush(); err != nil {
				return err
			}
		}
	}
	return nil
}
