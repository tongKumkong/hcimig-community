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
// (ata9, ata10). A disk on USB comes after the machine's own, wherever its
// controller sits.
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

// ListAllDisks returns every fixed, writable disk of this machine in the order
// of their places. It is meant for the boot image, where all disks are
// destinations: the source's first disk goes to the first of them, the one
// that the machine starts from.
func ListAllDisks() ([]string, error) { return listDisks("/sys/block") }

func listDisks(block string) ([]string, error) {
	ents, err := os.ReadDir(block)
	if err != nil {
		return nil, err
	}
	var names []string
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
	return names, nil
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
