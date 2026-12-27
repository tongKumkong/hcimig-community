package source

import (
	"strconv"
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
)

var (
	iscsidsc                      = syscall.NewLazyDLL("iscsidsc.dll")
	procGetIScsiSessionList       = iscsidsc.NewProc("GetIScsiSessionListW")
	procGetDevicesForIScsiSession = iscsidsc.NewProc("GetDevicesForIScsiSessionW")
)

// winISCSISession is ISCSI_SESSION_INFOW. In a list each one begins at a multiple of
// eight bytes.
type winISCSISession struct {
	id          [2]uint64
	initiator   *uint16
	node        *uint16
	target      *uint16
	isid        [6]byte
	tsid        [2]byte
	connections uint32
	list        uintptr
}

// winISCSIDevice is ISCSI_DEVICE_ON_SESSIONW.
type winISCSIDevice struct {
	initiator               [256]uint16
	target                  [224]uint16
	scsi                    [8]byte
	class                   [16]byte
	name                    [syscall.MAX_PATH]uint16
	legacy                  [syscall.MAX_PATH]uint16
	kind, number, partition uint32
	instance                uint32
}

// localISCSI: the iSCSI disks of this Windows by their targets.
func localISCSI(disks []inventory.Disk) []inventory.ISCSI {
	for _, d := range disks {
		if d.Bus == "iscsi" {
			favourites, starts := inventory.ISCSIFavourites(liveRegistry{})
			return iscsiOfWindows(disks, iscsiDiskTargets(), favourites, starts)
		}
	}
	return nil
}

// iscsiDiskTargets asks the initiator which target each disk comes from. A disk of which
// it does not say so (or all of them, where it does not answer) is not in the list.
func iscsiDiskTargets() map[string]string {
	if procGetIScsiSessionList.Find() != nil || procGetDevicesForIScsiSession.Find() != nil {
		return nil // Server 2003 without the initiator
	}
	const enough = 122 // ERROR_INSUFFICIENT_BUFFER
	size, count := uint32(1<<16), uint32(0)
	var buf []uint64
	for i := 0; ; i++ {
		buf = make([]uint64, size/8+1)
		r, _, _ := procGetIScsiSessionList.Call(uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0])))
		if r == 0 {
			break
		}
		if r != enough || i == 3 || size > 1<<24 {
			return nil
		}
	}
	out := map[string]string{}
	step := (unsafe.Sizeof(winISCSISession{}) + 7) &^ 7
	for i := uintptr(0); i < uintptr(count) && (i+1)*step <= uintptr(len(buf))*8; i++ {
		s := (*winISCSISession)(unsafe.Pointer(uintptr(unsafe.Pointer(&buf[0])) + i*step))
		n := uint32(64) // LUNs of one session
		devs := make([]winISCSIDevice, n)
		r, _, _ := procGetDevicesForIScsiSession.Call(uintptr(unsafe.Pointer(&s.id)), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&devs[0])))
		if r == enough && n > 64 && n <= 4096 {
			devs = make([]winISCSIDevice, n)
			r, _, _ = procGetDevicesForIScsiSession.Call(uintptr(unsafe.Pointer(&s.id)), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&devs[0])))
		}
		if r != 0 || int(n) > len(devs) {
			continue
		}
		for _, d := range devs[:n] {
			if t := syscall.UTF16ToString(d.target[:]); t != "" && d.kind == 7 { // FILE_DEVICE_DISK
				out["PhysicalDrive"+strconv.FormatUint(uint64(d.number), 10)] = t
			}
		}
	}
	return out
}
