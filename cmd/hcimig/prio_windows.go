package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

const prioWhat = "below-normal CPU priority, low disk priority"

var (
	procSetPriorityClass        = syscall.NewLazyDLL("kernel32.dll").NewProc("SetPriorityClass")
	procNtSetInformationProcess = syscall.NewLazyDLL("ntdll.dll").NewProc("NtSetInformationProcess")
)

const (
	belowNormalPriorityClass = 0x4000
	normalPriorityClass      = 0x20
	processIoPriority        = 33 // PROCESS_INFORMATION_CLASS
	ioPriorityLow            = 1
	ioPriorityNormal         = 2
)

// setLowPriority sets the process's CPU priority class and its disk
// priority; child processes it starts take the class from it.
func setLowPriority(low bool) error {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return err
	}
	class, io := uintptr(normalPriorityClass), uint32(ioPriorityNormal)
	if low {
		class, io = belowNormalPriorityClass, ioPriorityLow
	}
	if r, _, e := procSetPriorityClass.Call(uintptr(h), class); r == 0 {
		return fmt.Errorf("CPU priority: %v", e)
	}
	// Disk priority is a second, softer step: an older Windows without it
	// keeps the CPU part.
	if err := procNtSetInformationProcess.Find(); err == nil {
		if st, _, _ := procNtSetInformationProcess.Call(uintptr(h), processIoPriority, uintptr(unsafe.Pointer(&io)), unsafe.Sizeof(io)); st != 0 {
			return fmt.Errorf("disk priority: NTSTATUS %#x", st)
		}
	}
	return nil
}
