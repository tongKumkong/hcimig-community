package drives

import (
	"fmt"
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procFirstVolume  = kernel32.NewProc("FindFirstVolumeW")
	procNextVolume   = kernel32.NewProc("FindNextVolumeW")
	procCloseVolumes = kernel32.NewProc("FindVolumeClose")
	procDriveType    = kernel32.NewProc("GetDriveTypeW")
	procVolumeInfo   = kernel32.NewProc("GetVolumeInformationW")
	procVolumePaths  = kernel32.NewProc("GetVolumePathNamesForVolumeNameW")
	procVolumeSize   = kernel32.NewProc("GetDiskFreeSpaceExW")
)

const (
	askGeometry   = 0x000700A0 // IOCTL_DISK_GET_DRIVE_GEOMETRY_EX
	askAttributes = 0x000700F0 // IOCTL_DISK_GET_DISK_ATTRIBUTES
	askDevice     = 0x002D1400 // IOCTL_STORAGE_QUERY_PROPERTY
	askExtents    = 0x00560000 // IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS
	fixedDrive    = 3
	errLocked     = 0x80310000 // FVE_E_LOCKED_VOLUME: BitLocker has it, and no key was given
)

// Now says it of this Windows.
func Now() *inventory.Drives {
	d, away := &inventory.Drives{}, map[int]bool{}
	for n := 0; n < 64; n++ {
		h, ok := open(fmt.Sprintf(`\\.\PhysicalDrive%d`, n))
		if !ok {
			continue
		}
		size, removable := geometry(ask(h, askGeometry, nil, 64))
		kind := bus(ask(h, askDevice, make([]byte, 12), 1024))
		off := offline(ask(h, askAttributes, nil, 16))
		syscall.CloseHandle(h)
		if away[n] = size <= 0 || removable || kind == busUSB || kind == busISCSI || kind == busVHDFile; away[n] {
			continue
		}
		if kind == busSpaces {
			d.Pooled = true
		} else {
			d.Disks++
		}
		if off {
			d.Offline = append(d.Offline, inventory.OfflineDisk{Disk: n, Size: size})
		}
	}
next:
	for _, name := range volumes() {
		p, err := syscall.UTF16PtrFromString(name)
		if err != nil {
			continue
		}
		if t, _, _ := procDriveType.Call(uintptr(unsafe.Pointer(p))); t != fixedDrive {
			continue
		}
		if h, ok := open(name[:len(name)-1]); ok {
			on := disksOf(ask(h, askExtents, nil, 8+24*64))
			syscall.CloseHandle(h)
			for _, n := range on {
				if away[n] {
					continue next
				}
			}
		}
		v, label := inventory.DiskVolume{At: placeOf(p)}, make([]uint16, 64)
		r, _, err := procVolumeInfo.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&label[0])), uintptr(len(label)), 0, 0, 0, 0, 0)
		if r == 0 {
			if e, is := err.(syscall.Errno); is && uint32(e) == errLocked && v.At != "" && len(d.Locked) < most {
				d.Locked = append(d.Locked, v.At)
			}
			continue // nobody can use it as it is
		}
		var total uint64
		procVolumeSize.Call(uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&total)), 0)
		v.Label, v.Size = syscall.UTF16ToString(label), int64(total)
		list(d, v)
	}
	return d
}

// open opens a disk or a volume to ask about it. That needs no right to read it.
func open(name string) (syscall.Handle, bool) {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, false
	}
	h, err := syscall.CreateFile(p, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	return h, err == nil
}

// ask: what it answers; nil: nothing.
func ask(h syscall.Handle, code uint32, in []byte, most int) []byte {
	out, n := make([]byte, most), uint32(0)
	var question *byte
	if len(in) > 0 {
		question = &in[0]
	}
	if err := syscall.DeviceIoControl(h, code, question, uint32(len(in)), &out[0], uint32(len(out)), &n, nil); err != nil && err != syscall.ERROR_MORE_DATA {
		return nil
	}
	return out[:n]
}

// volumes: the names by which Windows knows them, "\\?\Volume{...}\".
func volumes() (out []string) {
	buf := make([]uint16, 260)
	h, _, _ := procFirstVolume.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if h == uintptr(syscall.InvalidHandle) {
		return nil
	}
	defer procCloseVolumes.Call(h)
	for {
		if name := syscall.UTF16ToString(buf); name != "" {
			out = append(out, name)
		}
		if r, _, _ := procNextVolume.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); r == 0 {
			return out
		}
	}
}

// placeOf: the letter of a volume ("D:"), or its folder; "" without either.
func placeOf(volume *uint16) string {
	buf, n := make([]uint16, 4096), uint32(0)
	if r, _, _ := procVolumePaths.Call(uintptr(unsafe.Pointer(volume)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&n))); r == 0 {
		return ""
	}
	at := syscall.UTF16ToString(buf) // several end in zeros: the first is enough
	if len(at) == 3 && at[1] == ':' {
		return at[:2]
	}
	return at
}
