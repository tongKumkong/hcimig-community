//go:build windows

package vhdx

import (
	"os"
	"syscall"
)

// OpenShared opens a file read-only and lets every other process keep
// reading, writing and even deleting it (FILE_SHARE_READ | FILE_SHARE_WRITE
// | FILE_SHARE_DELETE), so a file that a running VM or Hyper-V holds open
// can still be read. os.Open would ask for read/write sharing only.
func OpenShared(path string) (File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return osFile{os.NewFile(uintptr(h), path)}, nil
}
