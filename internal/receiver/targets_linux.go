//go:build linux

package receiver

import (
	"fmt"
	"os"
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

// ListAllDisks returns every fixed, writable disk of this machine in bus
// order. It is meant for the boot image, where all disks are destinations.
func ListAllDisks() ([]string, error) {
	ents, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		n := e.Name()
		if busRank(n) == 9 {
			continue
		}
		sys := "/sys/block/" + n
		if readTrim(sys+"/removable") == "1" || readTrim(sys+"/ro") == "1" || readTrim(sys+"/size") == "0" {
			continue
		}
		if isBootMedium("/dev/" + n) {
			continue
		}
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := names[i], names[j]
		if busRank(a) != busRank(b) {
			return busRank(a) < busRank(b)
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
	d := &transfer.FileDisk{F: f, DiskInfo: inventory.Disk{Name: path, Path: path, Size: int64(size)}}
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
			return err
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
