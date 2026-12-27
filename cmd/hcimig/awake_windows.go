package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	procPowerCreateRequest   = syscall.NewLazyDLL("kernel32.dll").NewProc("PowerCreateRequest")
	procPowerSetRequest      = syscall.NewLazyDLL("kernel32.dll").NewProc("PowerSetRequest")
	procGetSystemPowerStatus = syscall.NewLazyDLL("kernel32.dll").NewProc("GetSystemPowerStatus")
)

// POWER_REQUEST_TYPE.
const (
	powerSystemRequired    = 1
	powerExecutionRequired = 3 // Windows 8 and Server 2012 on
)

// reasonContext is REASON_CONTEXT with a simple string as the reason; the
// other form of its union is longer.
type reasonContext struct {
	version uint32 // POWER_REQUEST_CONTEXT_VERSION: 0
	flags   uint32 // POWER_REQUEST_CONTEXT_SIMPLE_STRING: 1
	reason  *uint16
	_       [2]uint32
	_       uintptr
}

// 32 bytes in 64-bit Windows and 24 in 32-bit: anything else does not build.
var _ = [1]struct{}{}[unsafe.Sizeof(reasonContext{})-(16+2*unsafe.Sizeof(uintptr(0)))]

func askAwake() (func(), error) {
	if procPowerCreateRequest.Find() != nil || procPowerSetRequest.Find() != nil {
		return nil, nil
	}
	reason, err := syscall.UTF16PtrFromString("a copy with hcimig runs on this machine, or is about to begin")
	if err != nil {
		return nil, err
	}
	h, _, e := procPowerCreateRequest.Call(uintptr(unsafe.Pointer(&reasonContext{flags: 1, reason: reason})))
	if syscall.Handle(h) == syscall.InvalidHandle || h == 0 {
		return nil, fmt.Errorf("PowerCreateRequest: %v", e)
	}
	if r, _, e := procPowerSetRequest.Call(h, powerSystemRequired); r == 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return nil, fmt.Errorf("PowerSetRequest: %v", e)
	}
	// Where a machine sleeps with its programs held (Modern Standby), this
	// program goes on. Windows 7 and Server 2008 R2 do not know this kind.
	procPowerSetRequest.Call(h, powerExecutionRequired)
	return func() { syscall.CloseHandle(syscall.Handle(h)) }, nil // both end with the handle
}

func onBattery() bool {
	st := new([3]uint32) // SYSTEM_POWER_STATUS: four bytes and two DWORDs; its first byte is ACLineStatus
	r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(st)))
	return r != 0 && byte(st[0]) == 0
}
