//go:build windows

package hyperv

import (
	"syscall"
	"unsafe"
)

var (
	spaceKernel32           = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceExW = spaceKernel32.NewProc("GetDiskFreeSpaceExW")
	procGetVolumePathNameW  = spaceKernel32.NewProc("GetVolumePathNameW")
)

// volumeSpace asks Windows about the volume a folder lies on
// (GetDiskFreeSpaceExW: any folder, also one on a mounted volume, a
// cluster shared volume or a share). The free space is the volume's, not
// what a quota leaves this account: the VM's files are not written by it.
func volumeSpace(dir string) (Volume, error) {
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return Volume{}, err
	}
	var avail, total, free uint64
	r, _, e := procGetDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&avail)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&free)))
	if r == 0 {
		return Volume{}, e
	}
	v := Volume{Capacity: int64(total), Free: int64(free)}
	buf := make([]uint16, 1024)
	if r, _, _ := procGetVolumePathNameW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); r != 0 {
		v.Root = syscall.UTF16ToString(buf)
	}
	return v, nil
}
