package source

import (
	"runtime"
	"syscall"
	"unsafe"
)

// localArch: the processor of this machine.
func localArch() string {
	// Windows 10 1709 and newer; an older one runs on x86 only.
	p := kernel32.NewProc("IsWow64Process2")
	if p.Find() != nil {
		return runtime.GOARCH
	}
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return runtime.GOARCH
	}
	m := new([2]uint16) // of this program (0: the machine's own), of the machine
	if r, _, _ := p.Call(uintptr(self), uintptr(unsafe.Pointer(&m[0])), uintptr(unsafe.Pointer(&m[1]))); r == 0 {
		return runtime.GOARCH
	}
	return archOf(runtime.GOARCH, peArch(m[1]))
}
