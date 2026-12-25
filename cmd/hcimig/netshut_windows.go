package main

import (
	"os/exec"
	"syscall"
	"unsafe"
)

var (
	kernel32                         = syscall.NewLazyDLL("kernel32.dll")
	procSetProcessShutdownParameters = kernel32.NewProc("SetProcessShutdownParameters")
	procProcessIdToSessionId         = kernel32.NewProc("ProcessIdToSessionId")
)

// outlastServices asks Windows to tell this process at this level that the
// machine shuts down, and not to ask a person about it. Windows goes from the
// high levels to the low ones and waits for each process. Every process starts
// at 0x280; the service manager stands at 0x1E0 and is done when the services
// have ended ("Service Control Handler Function"); applications may have 0x100
// to 0x3FF. True: this process is told after the services. A program in a
// person's own session never is: that session ends before them.
func outlastServices(level int) bool {
	const servicesLevel, noRetry = 0x1E0, 1
	if procSetProcessShutdownParameters.Find() != nil {
		return false
	}
	if r, _, _ := procSetProcessShutdownParameters.Call(uintptr(level), noRetry); r == 0 {
		return false
	}
	session := uint32(1)
	r, _, _ := procProcessIdToSessionId.Call(uintptr(syscall.Getpid()), uintptr(unsafe.Pointer(&session)))
	return r != 0 && session == 0 && level < servicesLevel
}

func withoutWindow(cmd *exec.Cmd) {
	const createNoWindow = 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}
