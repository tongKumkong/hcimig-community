package source

import (
	"strings"
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
)

var (
	procEnumServicesStatusEx = advapi32.NewProc("EnumServicesStatusExW")
	procProcessIDToSessionID = kernel32.NewProc("ProcessIdToSessionId")
)

// localByHand reads from the registry how the services behind these ports are
// started. A failover cluster starts its services itself, and they are set to
// manual on purpose: nothing is said on one of its nodes.
func localByHand(listens []inventory.Listen) []inventory.ByHand {
	const services = `SYSTEM\CurrentControlSet\Services`
	if st, ok := regDword(services+`\ClusSvc`, "Start"); inventory.ServiceCounts(st, ok) {
		return nil
	}
	look := func(name string) (uint32, bool) {
		start, _ := regDword(services+`\`+name, "Start")
		return start, len(regSubKeys(services+`\`+name+`\TriggerInfo`)) > 0
	}
	var needed map[string]bool // in capitals; read when it is first asked for
	return servicesByHand(listens, look, func(name string) bool {
		if needed == nil {
			needed = map[string]bool{}
			for _, s := range regSubKeys(services) {
				if start, ok := regDword(services+`\`+s, "Start"); ok && start <= 2 {
					for _, d := range regMultiString(services+`\`+s, "DependOnService") {
						needed[strings.ToUpper(d)] = true
					}
				}
			}
		}
		return needed[strings.ToUpper(name)]
	}, regString(`SYSTEM\CurrentControlSet\Control\ProductOptions`, "ProductType") != "WinNT")
}

// servicePIDs: the service that runs in each process, "" for a process with
// more than one.
func servicePIDs() map[uint32]string {
	const connect, enumerate, win32Services, active, moreData = 0x0001, 0x0004, 0x30, 1, syscall.Errno(234)
	for _, p := range []*syscall.LazyProc{procOpenSCManagerW, procEnumServicesStatusEx, procCloseServiceHandle} {
		if p.Find() != nil {
			return nil
		}
	}
	scm, _, _ := procOpenSCManagerW.Call(0, 0, connect|enumerate)
	if scm == 0 {
		return nil
	}
	defer procCloseServiceHandle.Call(scm)
	type row struct { // ENUM_SERVICE_STATUS_PROCESSW
		name, display *uint16
		status        [9]uint32 // SERVICE_STATUS_PROCESS: [7] is the process id
	}
	out := map[uint32]string{}
	buf := make([]byte, 256<<10) // the most that Windows fills in one call
	var resume uint32
	for {
		var missing, n uint32
		r, _, err := procEnumServicesStatusEx.Call(scm, 0, win32Services, active, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
			uintptr(unsafe.Pointer(&missing)), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&resume)), 0)
		if r == 0 && err != moreData {
			return out
		}
		for i := uintptr(0); i < uintptr(n); i++ {
			s := (*row)(unsafe.Pointer(&buf[i*unsafe.Sizeof(row{})]))
			pid := s.status[7]
			if _, more := out[pid]; more {
				out[pid] = ""
			} else {
				out[pid] = wideString(unsafe.Pointer(s.name))
			}
		}
		if r != 0 || n == 0 {
			return out
		}
	}
}

// sessionOf: the session a process runs in; 0 is that of the services.
func sessionOf(pid uint32) (s uint32) {
	if procProcessIDToSessionID.Find() == nil {
		procProcessIDToSessionID.Call(uintptr(pid), uintptr(unsafe.Pointer(&s)))
	}
	return s
}
