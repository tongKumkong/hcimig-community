package proto

import (
	"syscall"
	"unsafe"
)

// ask: on 32-bit x86 all calls for sockets are one, with a list of arguments
// (linux/net.h).
func (k *infoCall) ask(fd uintptr) bool {
	const getsockopt = 15
	k.size = uint32(len(k.b))
	k.args = [5]uintptr{fd, syscall.IPPROTO_TCP, syscall.TCP_INFO, uintptr(unsafe.Pointer(&k.b[0])), uintptr(unsafe.Pointer(&k.size))}
	_, _, e := syscall.Syscall(syscall.SYS_SOCKETCALL, getsockopt, uintptr(unsafe.Pointer(&k.args[0])), 0)
	return e == 0
}
