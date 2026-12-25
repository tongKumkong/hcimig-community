package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	advapi32               = syscall.NewLazyDLL("advapi32.dll")
	procOpenSCManager      = advapi32.NewProc("OpenSCManagerW")
	procOpenService        = advapi32.NewProc("OpenServiceW")
	procQueryServiceStatus = advapi32.NewProc("QueryServiceStatus")
	procCloseServiceHandle = advapi32.NewProc("CloseServiceHandle")
)

const (
	scManagerConnect    = 0x0001
	serviceQueryStatus  = 0x0004
	serviceStopped      = 1
	errNoSuchServiceWin = syscall.Errno(1060) // ERROR_SERVICE_DOES_NOT_EXIST
)

// scmRuns: Windows' service of that name is not stopped.
func scmRuns(name string) (bool, error) {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return false, err
	}
	mgr, _, err := procOpenSCManager.Call(0, 0, scManagerConnect)
	if mgr == 0 {
		return false, fmt.Errorf("Windows' service control manager does not answer: %w", err)
	}
	defer procCloseServiceHandle.Call(mgr)
	svc, _, err := procOpenService.Call(mgr, uintptr(unsafe.Pointer(p)), serviceQueryStatus)
	if svc == 0 {
		if err == errNoSuchServiceWin {
			return false, nil // removed since
		}
		return false, fmt.Errorf("Windows does not let it be looked at: %w", err)
	}
	defer procCloseServiceHandle.Call(svc)
	var s struct{ Type, State, Accepts, ExitCode, OwnExitCode, CheckPoint, WaitHint uint32 } // SERVICE_STATUS
	if ok, _, err := procQueryServiceStatus.Call(svc, uintptr(unsafe.Pointer(&s))); ok == 0 {
		return false, fmt.Errorf("Windows does not say its state: %w", err)
	}
	return s.State != serviceStopped, nil
}
