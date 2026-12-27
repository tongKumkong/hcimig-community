package source

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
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
	if f.Shares = len(localShares()); f.Shares > 0 {
		add("LanmanServer")
	}
	var files []string
	if f.Licences, files = inventory.WindowsLicences(liveRegistry{}); len(files) > 0 {
		host, _ := os.Hostname()
		f.LicenceHosts = liveHosts.read(files, host, func(p string) string { return p })
	}
	for n := range f.Licences { // only one that does not run is told apart
		if run, _ := serviceRunning(n); run == 0 && !inventory.InterestingService(n) {
			f.Stopped = append(f.Stopped, n)
		}
	}
	for _, l := range listens {
		if inventory.LicenceProc(l.By) {
			f.Procs = append(f.Procs, l.By)
		} else if inventory.KMSProgram(l.By) {
			f.Licences["sppsvc"] = inventory.LicenceKMS
		}
	}
	procs := processes()
	var names []string
	for _, p := range procs {
		names = append(names, p.name)
	}
	f.VMHost, f.VMs = inventory.VMHostOf("windows", names)
	f.Engines, f.OldTables, f.OldTablesSize = localEngines(procs)
	databasePartners(&f, procs)
	f.StandIns = inventory.WindowsStandIns(liveRegistry{}, "")
	// The Linux inside a PC's Windows (WSL) runs as such a machine as well, but
	// without the service that manages virtual machines.
	if run, _ := serviceRunning("vmms"); f.VMHost == "Hyper-V" && run != 1 {
		f.VMHost, f.VMs = "", 0
	}
	return f.Roles()
}

// localEngines: the database servers of this Windows. A service that starts one says
// so in its ImagePath, whatever its name is; one behind a wrapper is found by the
// program that runs (serviceFinder). Of the services that do not run only those
// count that Windows starts by itself. And the tables of a MySQL that do not recover.
func localEngines(procs map[uint32]proc) (out []inventory.Engine, tables int, tablesSize int64) {
	const services = `SYSTEM\CurrentControlSet\Services`
	have := map[string]bool{} // by the server's kind, and by the service
	add := func(e inventory.Engine) {
		have[inventory.EngineOf(e.Program)], have["service "+strings.ToLower(e.Service)] = true, true
		out = append(out, e)
	}
	for _, n := range regSubKeys(services) {
		image := regString(services+`\`+n, "ImagePath")
		p := inventory.ImageProgram(image)
		kind := inventory.EngineOf(p)
		if kind == "" {
			continue
		}
		st, ok := regDword(services+`\`+n, "Start")
		run, _ := serviceRunning(n)
		if !inventory.ServiceCounts(st, ok) || run != 1 && st != 2 {
			continue
		}
		add(inventory.Engine{Program: p, Service: n, Stopped: run == 0})
		if kind == inventory.RoleMySQL && run == 1 {
			dir := mysqlDataDir(image, func(path string) string {
				if fi, err := os.Stat(path); err != nil || fi.Size() > 1<<20 {
					return ""
				}
				return readSmall(path)
			})
			if filepath.IsAbs(dir) {
				t, size := oldTables(dir, time.Now())
				tables, tablesSize = tables+t, tablesSize+size
			}
		}
	}
	var alone []inventory.Engine
	var serviceOf func(uint32) string
	for pid, p := range procs {
		if inventory.EngineOf(p.name) == "" {
			continue
		}
		if serviceOf == nil {
			serviceOf = serviceFinder(procs, servicePIDs(), startedAt)
		}
		if s := serviceOf(pid); s == "" {
			alone = append(alone, inventory.Engine{Program: p.name})
		} else if !have["service "+strings.ToLower(s)] {
			add(inventory.Engine{Program: p.name, Service: s})
		}
	}
	for _, e := range alone {
		if !have[inventory.EngineOf(e.Program)] {
			add(e)
		}
	}
	sort.SliceStable(out, func(i, k int) bool { return out[i].Service < out[k].Service })
	return out, tables, tablesSize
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
