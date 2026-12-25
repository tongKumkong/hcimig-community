//go:build windows

package source

import (
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
)

var (
	netapi32                  = syscall.NewLazyDLL("netapi32.dll")
	procNetGetJoinInformation = netapi32.NewProc("NetGetJoinInformation")
	procNetApiBufferFree      = netapi32.NewProc("NetApiBufferFree")
)

// localDomain: the directory domain this Windows is a member of
// (inventory.Machine.Domain). Windows answers from its own records, for any
// account: no domain controller is asked.
func localDomain() string {
	const unjoined, workgroup, domain = 1, 2, 3 // NETSETUP_JOIN_STATUS (lmjoin.h)
	if procNetGetJoinInformation.Find() != nil || procNetApiBufferFree.Find() != nil {
		return ""
	}
	var name unsafe.Pointer
	var st uint32
	if r, _, _ := procNetGetJoinInformation.Call(0, uintptr(unsafe.Pointer(&name)), uintptr(unsafe.Pointer(&st))); r != 0 {
		return ""
	}
	if name != nil {
		defer procNetApiBufferFree.Call(uintptr(name))
	}
	switch st {
	case unjoined, workgroup:
		return inventory.NoDomain
	case domain:
		return wideString(name)
	}
	return ""
}
