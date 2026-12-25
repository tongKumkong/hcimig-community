package wintrack

import (
	"syscall"
	"unsafe"
)

var procQueryDosDeviceW = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryDosDeviceW")

// DosDevice: the device that a name like PhysicalDrive2 or Volume{GUID} stands
// for now, "" when Windows does not say. (For 32 bit too, where nothing is
// recorded.)
func DosDevice(name string) string {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 260)
	if n, _, _ := procQueryDosDeviceW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}
