//go:build windows

package hyperv

import (
	"encoding/binary"
	"strings"
	"syscall"
	"unsafe"
)

var (
	spaceKernel32                         = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceExW               = spaceKernel32.NewProc("GetDiskFreeSpaceExW")
	procGetVolumePathNameW                = spaceKernel32.NewProc("GetVolumePathNameW")
	procGetVolumeNameForVolumeMountPointW = spaceKernel32.NewProc("GetVolumeNameForVolumeMountPointW")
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

// volumeInFile: the disk under the volume mounted at root is a virtual disk file
// that is mounted on this host. Its driver knows (IOCTL_STORAGE_QUERY_PROPERTY, bus
// type 15, "file backed virtual"), and nothing is read from the disk for it. false
// when there is no answer: a share, a volume over several disks.
func volumeInFile(root string) bool {
	p, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return false
	}
	name := make([]uint16, 260)
	if r, _, _ := procGetVolumeNameForVolumeMountPointW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&name[0])), uintptr(len(name))); r == 0 {
		return false
	}
	if p, err = syscall.UTF16PtrFromString(strings.TrimRight(syscall.UTF16ToString(name), `\`)); err != nil {
		return false
	}
	h, err := syscall.CreateFile(p, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	query, desc := make([]byte, 12), make([]byte, 1024) // STORAGE_PROPERTY_QUERY, STORAGE_DEVICE_DESCRIPTOR
	var got uint32
	err = syscall.DeviceIoControl(h, 0x2D1400, &query[0], uint32(len(query)), &desc[0], uint32(len(desc)), &got, nil)
	return err == nil && got >= 32 && binary.LittleEndian.Uint32(desc[28:]) == 15
}
