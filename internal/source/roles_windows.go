package source

import (
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
)

// localRoles: what this Windows is used for where that decides how it may
// be migrated (inventory/roles.go): read from the registry's list of
// services, from what Windows calls itself, and from the programs that take
// connections (a licence service that has a name of its owner's). Nothing is
// changed and no service is asked anything.
func localRoles(listens []inventory.Listen) []inventory.Role {
	const services = `SYSTEM\CurrentControlSet\Services`
	f := inventory.GuestFacts{ProductType: regString(`SYSTEM\CurrentControlSet\Control\ProductOptions`, "ProductType")}
	add := func(n string) {
		f.Services = append(f.Services, n)
		// Whether it runs now, so that the role's line does not say "runs"
		// of a service that is stopped (the lab, 2026-12-10: Windows
		// Internal Database). Not known: said as neither.
		run, takesStop := serviceRunning(n)
		switch run {
		case 1:
			f.Running = append(f.Running, n)
		case 0:
			f.Stopped = append(f.Stopped, n)
		}
		if takesStop {
			f.TakesStop = append(f.TakesStop, n)
		}
	}
	for _, n := range regSubKeys(services) {
		if !inventory.InterestingService(n) {
			continue
		}
		// Only a key with a Start value of its own is a service; Start 4:
		// disabled, it holds nothing open (inventory.ServiceCounts).
		if st, ok := regDword(services+`\`+n, "Start"); !inventory.ServiceCounts(st, ok) {
			continue
		}
		add(n)
	}
	if st, ok := regDword(services+`\LanmanServer`, "Start"); inventory.ServiceCounts(st, ok) {
		f.Shares = sharedFolders(regValues(sharesKey))
	}
	if f.Shares > 0 {
		add("LanmanServer")
	}
	for _, l := range listens {
		if inventory.LicenceProc(l.By) {
			f.Procs = append(f.Procs, l.By)
		}
	}
	return f.Roles()
}

var (
	procOpenSCManagerW     = advapi32.NewProc("OpenSCManagerW")
	procOpenServiceW       = advapi32.NewProc("OpenServiceW")
	procQueryServiceStatus = advapi32.NewProc("QueryServiceStatus")
	procCloseServiceHandle = advapi32.NewProc("CloseServiceHandle")
)

// serviceRunning asks the service control manager (read only) whether a
// service runs: 1 it does (any state but stopped), 0 it is stopped, -1 not
// known. takesStop: it says that it can be stopped now.
func serviceRunning(name string) (run int, takesStop bool) {
	const scManagerConnect, serviceQueryStatus, serviceStopped, acceptStop = 0x0001, 0x0004, 1, 1
	for _, p := range []*syscall.LazyProc{procOpenSCManagerW, procOpenServiceW, procQueryServiceStatus, procCloseServiceHandle} {
		if p.Find() != nil {
			return -1, false
		}
	}
	scm, _, _ := procOpenSCManagerW.Call(0, 0, scManagerConnect)
	if scm == 0 {
		return -1, false
	}
	defer procCloseServiceHandle.Call(scm)
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return -1, false
	}
	h, _, _ := procOpenServiceW.Call(scm, uintptr(unsafe.Pointer(np)), serviceQueryStatus)
	if h == 0 {
		return -1, false
	}
	defer procCloseServiceHandle.Call(h)
	var st [7]uint32 // SERVICE_STATUS: type, current state, the controls it takes, ...
	if r, _, _ := procQueryServiceStatus.Call(h, uintptr(unsafe.Pointer(&st[0]))); r == 0 {
		return -1, false
	}
	if st[1] == serviceStopped {
		return 0, false
	}
	return 1, st[2]&acceptStop != 0
}

// regSubKeys lists the names of the keys below a key of HKEY_LOCAL_MACHINE
// (nil when it cannot be opened).
func regSubKeys(key string) []string {
	kp, _ := syscall.UTF16PtrFromString(key)
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, kp, 0, syscall.KEY_READ|0x0100 /* KEY_WOW64_64KEY */, &h) != nil {
		return nil
	}
	defer syscall.RegCloseKey(h)
	var out []string
	buf := make([]uint16, 256) // a key name is at most 255 characters
	for i := uint32(0); i < 100000; i++ {
		n := uint32(len(buf))
		if err := syscall.RegEnumKeyEx(h, i, &buf[0], &n, nil, nil, nil, nil); err != nil {
			break // ERROR_NO_MORE_ITEMS, or a key that cannot be read further
		}
		out = append(out, syscall.UTF16ToString(buf[:n]))
	}
	return out
}
