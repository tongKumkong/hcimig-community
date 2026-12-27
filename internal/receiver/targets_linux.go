//go:build linux

package receiver

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const (
	blkGetSize64 = 0x80081272
	blkZeroOut   = 0x127f
	blkSszGet    = 0x1268 // _IO(0x12, 104): the size of a logical sector
	blkFlsBuf    = 0x1261 // _IO(0x12, 97): write and drop the buffer cache
)

func readTrim(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

// busRank orders disk families the way a hypervisor presents them.
func busRank(name string) int {
	for i, p := range []string{"hd", "sd", "vd", "xvd", "nvme"} {
		if strings.HasPrefix(name, p) {
			return i
		}
	}
	return 9
}

// isBootMedium reports whether the device is the migration boot image
// (an ISO9660 volume whose label starts with HCIMIG), e.g. when booted from
// a USB stick that shows up as a normal disk.
func isBootMedium(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	return inventory.IsBootImage(f)
}

// diskPlace is where a disk sits, as the path of its device: the place of its
// controller, then its own on that. "" for the families that the kernel looks
// at one after the other, so that their names say it. It looks at SCSI, IDE,
// SATA and NVMe disks all at once (Linux 5.3 and later), and which one is sda
// can be another one at every start.
func diskPlace(sys string) string {
	if n := filepath.Base(sys); !strings.HasPrefix(n, "sd") && !strings.HasPrefix(n, "nvme") {
		return ""
	}
	p, _ := filepath.EvalSymlinks(sys)
	return p
}

// placeLess compares two places by the first part in which they differ. The
// numbers there have a fixed width (0000:00:1f.2) or no zeros before them
// (ata9, ata10). A disk on USB, where one was chosen, comes after the machine's
// own, wherever its controller sits.
func placeLess(a, b string) bool {
	if x, y := strings.Contains(a, "/usb"), strings.Contains(b, "/usb"); x != y {
		return y
	}
	p, q := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(p) && i < len(q); i++ {
		if p[i] != q[i] {
			if len(p[i]) != len(q[i]) {
				return len(p[i]) < len(q[i])
			}
			return p[i] < q[i]
		}
	}
	return len(p) < len(q)
}

// ListAllDisks returns the disks of this machine that copies are written to, in
// the order of their places. It is meant for the boot image, where every fixed,
// writable disk is a destination: the source's first disk goes to the first of
// them, the one that the machine starts from. A disk on USB is somebody's backup
// that was left plugged in, and does not call itself removable: it is one of them
// only when a person chose it (chosen: where /sys shows it, or its name), else it
// is in left.
func ListAllDisks(chosen []string) (paths []string, left []transfer.DiskRef, err error) {
	return listDisks(sysBlock, chosen)
}

const sysBlock = "/sys/block"

func listDisks(block string, chosen []string) (names []string, left []transfer.DiskRef, err error) {
	ents, err := os.ReadDir(block)
	if err != nil {
		return nil, nil, err
	}
	place := map[string]string{}
	for _, e := range ents {
		n := e.Name()
		if busRank(n) == 9 {
			continue
		}
		sys := filepath.Join(block, n)
		// hidden: a path to an NVMe disk that is listed itself (nvme0c0n1
		// beside nvme0n1), with no file in /dev.
		if readTrim(sys+"/hidden") == "1" || readTrim(sys+"/removable") == "1" || readTrim(sys+"/ro") == "1" || readTrim(sys+"/size") == "0" {
			continue
		}
		if isBootMedium("/dev/" + n) {
			continue
		}
		if inventory.OnUSB(sys) && !isChosen(chosen, sys) {
			sectors, _ := strconv.ParseInt(readTrim(sys+"/size"), 10, 64)
			left = append(left, transfer.DiskRef{Name: n, Size: sectors * 512})
			continue
		}
		names = append(names, n)
		place[n] = diskPlace(sys)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := names[i], names[j]
		if busRank(a) != busRank(b) {
			return busRank(a) < busRank(b)
		}
		if place[a] != place[b] {
			return placeLess(place[a], place[b])
		}
		if len(a) != len(b) && !strings.HasPrefix(a, "nvme") {
			return len(a) < len(b)
		}
		return a < b
	})
	for i := range names {
		names[i] = "/dev/" + names[i]
	}
	return names, left, nil
}

// isChosen: a person chose the disk at sys, by its place or by its name. By its
// place it stays the same disk: another one that is plugged in later, even into
// the same port, has another.
func isChosen(chosen []string, sys string) bool {
	at, _ := filepath.EvalSymlinks(sys)
	for _, c := range chosen {
		if c != "" && (c == at || strings.TrimPrefix(c, "/dev/") == filepath.Base(sys)) {
			return true
		}
	}
	return false
}

// HideUSB takes the disks on USB that are not among targets out of this running
// system: nothing is written to them, and after a restart they are there again. It
// goes before everything that looks for the copied system. That is looked for on
// every disk there is: a backup of a whole machine on USB would be found too, and
// would be adapted in place of the copy, or beside it.
func HideUSB(tl *trace.Logger, targets []transfer.TargetInfo) error {
	return hideUSB(sysBlock, "/dev", tl, targets)
}

func hideUSB(block, dev string, tl *trace.Logger, targets []transfer.TargetInfo) error {
	ents, err := os.ReadDir(block)
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		sys := filepath.Join(block, n)
		target := false
		for _, t := range targets {
			target = target || t.Device == "/dev/"+n
		}
		if target || !strings.HasPrefix(n, "sd") || !inventory.OnUSB(sys) || isBootMedium(filepath.Join(dev, n)) {
			continue
		}
		if err := os.WriteFile(sys+"/device/delete", []byte("1"), 0o200); err != nil {
			return fmt.Errorf("the disk %s on USB is no disk of this migration, and could not be kept out of the last step, which prepares the copied system: unplug it and copy again (%v)", n, err)
		}
		tl.Event(trace.Info, "disk.usb", "the disk "+n+" on USB is no disk of this migration: it is out of reach until this machine restarts, so that nothing is written to it", trace.F{"disk": n})
	}
	return nil
}

// OpenTarget opens a block device (exclusively, so a mounted or in-use disk
// is refused) or a raw image file as a destination.
func OpenTarget(path string) (transfer.TargetDisk, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeDevice == 0 {
		return transfer.OpenImageTarget(path, 0)
	}
	// An exclusive open fails when the disk or one of its partitions is
	// mounted or otherwise in use: refuse to write to such a disk. The check
	// is all we need it for; holding the disk exclusively would stop the
	// kernel from re-reading the partition table after the copy.
	x, err := os.OpenFile(path, os.O_RDWR|syscall.O_EXCL, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s for writing: %v (is it mounted or in use?)", path, err)
	}
	x.Close()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	var size uint64
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), blkGetSize64, uintptr(unsafe.Pointer(&size))); e != 0 {
		f.Close()
		return nil, fmt.Errorf("size of %s: %v", path, e)
	}
	var sector int32 // stays 0 (not known) when the kernel does not say
	syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), blkSszGet, uintptr(unsafe.Pointer(&sector)))
	d := &transfer.FileDisk{F: f, DiskInfo: inventory.Disk{Name: path, Path: path, Size: int64(size), SectorSize: int(sector)}}
	d.ZeroFn = func(off, n int64) error {
		if off%512 != 0 || n%512 != 0 {
			return syscall.EINVAL
		}
		r := [2]uint64{uint64(off), uint64(n)}
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), blkZeroOut, uintptr(unsafe.Pointer(&r[0]))); e != 0 {
			return e
		}
		return nil
	}
	d.DropFn = func() error {
		if err := f.Sync(); err != nil {
			return &transfer.FlushError{Err: err}
		}
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), blkFlsBuf, 0); e != 0 {
			return e
		}
		return nil
	}
	return d, nil
}

// LocalInfo describes the machine the receiver runs on, for the manager.
func LocalInfo() (uuid string, macs []string, memMB int64) {
	uuid = strings.ToLower(readTrim("/sys/class/dmi/id/product_uuid"))
	ents, _ := os.ReadDir("/sys/class/net")
	for _, e := range ents {
		if _, err := os.Stat("/sys/class/net/" + e.Name() + "/device"); err == nil {
			if m := readTrim("/sys/class/net/" + e.Name() + "/address"); m != "" {
				macs = append(macs, strings.ToLower(m))
			}
		}
	}
	for _, l := range strings.Split(readTrim("/proc/meminfo"), "\n") {
		if fs := strings.Fields(l); len(fs) >= 2 && fs[0] == "MemTotal:" {
			kb, _ := strconv.ParseInt(fs[1], 10, 64)
			memMB = kb / 1024
		}
	}
	return
}
