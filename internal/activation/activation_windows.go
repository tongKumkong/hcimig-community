package activation

import (
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
)

var (
	slc           = syscall.NewLazyDLL("slc.dll")
	procSLOpen    = slc.NewProc("SLOpen")
	procSLStatus  = slc.NewProc("SLGetLicensingStatusInformation")
	procSLClose   = slc.NewProc("SLClose")
	procLocalFree = syscall.NewLazyDLL("kernel32.dll").NewProc("LocalFree")
)

// windows is the id of Windows itself among the products whose licences its licence
// service keeps, as its own script slmgr.vbs has it.
var windows = syscall.GUID{Data1: 0x55c92734, Data2: 0xd682, Data3: 0x4d71, Data4: [8]byte{0x98, 0x3e, 0xd6, 0xec, 0x3f, 0x16, 0x05, 0x9f}}

// Now asks the licence service of this Windows; false: it does not say. The service starts
// for the question where it does not run, and can take its time then.
func Now() (inventory.Activation, bool) {
	for _, p := range []*syscall.LazyProc{procSLOpen, procSLStatus, procSLClose, procLocalFree} {
		if p.Find() != nil {
			return inventory.Activation{}, false
		}
	}
	var h uintptr
	if r, _, _ := procSLOpen.Call(uintptr(unsafe.Pointer(&h))); int32(r) < 0 {
		return inventory.Activation{}, false
	}
	defer procSLClose.Call(h)
	var n uint32
	var list unsafe.Pointer
	if r, _, _ := procSLStatus.Call(h, uintptr(unsafe.Pointer(&windows)), 0, 0, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&list))); int32(r) < 0 || list == nil {
		return inventory.Activation{}, false
	}
	defer procLocalFree.Call(uintptr(list))
	if n == 0 || n > 4096 {
		return inventory.Activation{}, false
	}
	return judge(unsafe.Slice((*licence)(list), n), keyKind()), true
}

// keyKind: inventory.KeyKind of this Windows.
func keyKind() string {
	key, _ := syscall.UTF16PtrFromString(`SOFTWARE\Microsoft\Windows NT\CurrentVersion`)
	name, _ := syscall.UTF16PtrFromString("DigitalProductId4")
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, key, 0, syscall.KEY_READ|0x0100 /* KEY_WOW64_64KEY */, &h) != nil {
		return ""
	}
	defer syscall.RegCloseKey(h)
	v := make([]byte, 4096)
	n := uint32(len(v))
	if syscall.RegQueryValueEx(h, name, nil, nil, &v[0], &n) != nil {
		return ""
	}
	return inventory.KeyKindIn(v[:n])
}
