package manager

import (
	"syscall"
	"unsafe"
)

var getDiskFreeSpaceEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// freeRoomOf: the bytes free for this user on the disk that holds dir, and
// how many that disk has in all.
func freeRoomOf(dir string) (free, size int64, err error) {
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, err
	}
	var avail, total uint64
	if ok, _, err := getDiskFreeSpaceEx.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&avail)), uintptr(unsafe.Pointer(&total)), 0); ok == 0 {
		return 0, 0, err
	}
	return int64(avail), int64(total), nil
}
