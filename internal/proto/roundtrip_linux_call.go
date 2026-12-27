//go:build linux && !386

package proto

import (
	"syscall"
	"unsafe"
)

func (k *infoCall) ask(fd uintptr) bool {
	k.size = uint32(len(k.b))
	_, _, e := syscall.Syscall6(syscall.SYS_GETSOCKOPT, fd, syscall.IPPROTO_TCP, syscall.TCP_INFO, uintptr(unsafe.Pointer(&k.b[0])), uintptr(unsafe.Pointer(&k.size)), 0)
	return e == 0
}
