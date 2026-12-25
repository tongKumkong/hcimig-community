package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

const prioWhat = "below-normal CPU priority; its reads at normal disk priority"

var (
	procSetPriorityClass        = syscall.NewLazyDLL("kernel32.dll").NewProc("SetPriorityClass")
	procNtSetInformationProcess = syscall.NewLazyDLL("ntdll.dll").NewProc("NtSetInformationProcess")
)

const processIoPriority = 33 // PROCESSINFOCLASS

// setLowPriority sets the process's CPU priority class and its disk
// priority (winPriority); child processes it starts take the class from it.
// The disk priority is set although it is the normal one: the startup task of
// an earlier build starts this program at the low one (taskOutdated).
func setLowPriority(low bool) error {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return err
	}
	class, io := winPriority(low)
	if r, _, e := procSetPriorityClass.Call(uintptr(h), uintptr(class)); r == 0 {
		return fmt.Errorf("CPU priority: %v", e)
	}
	if err := procNtSetInformationProcess.Find(); err == nil {
		if st, _, _ := procNtSetInformationProcess.Call(uintptr(h), processIoPriority, uintptr(unsafe.Pointer(&io)), unsafe.Sizeof(io)); st != 0 {
			return fmt.Errorf("disk priority: NTSTATUS %#x", st)
		}
	}
	return nil
}
