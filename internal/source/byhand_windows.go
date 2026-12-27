package source

import (
	"os"
	"strings"
	"syscall"
	"time"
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
	if clusterNode() {
		return nil
	}
	server, alone := regString(`SYSTEM\CurrentControlSet\Control\ProductOptions`, "ProductType") != "WinNT", signsInByItself()
	localDesk.watch(deskHere)
	desk := func(program string) bool { return !alone && (server || localDesk.asked(program)) }
	w := servicesNow()
	out := servicesByHand(listens, w.look, w.needed, desk, w.list(fileTime(time.Now()), UpFor(), nil))
	if alone {
		return out
	}
	named := map[string]bool{} // by its port
	for _, h := range out {
		named[strings.ToLower(h.Desk)] = true
	}
	for _, h := range localDesk.list(time.Now()) {
		if !named[strings.ToLower(h.Desk)] {
			out = append(out, h)
		}
	}
	return out
}

// OwnServices: the services of this machine's own programs that run now: auto start
// with the system, hand were started by somebody, in that order. stopped: those that
// hcimig itself stopped for this final copy.
func OwnServices(stopped []string) (auto, hand []string) {
	return parted(servicesNow().list(fileTime(time.Now()), UpFor(), stopped), clusterNode())
}

// servicesNow looks at the services of this Windows.
func servicesNow() winRan {
	const services = `SYSTEM\CurrentControlSet\Services`
	w := winRan{services: servicesByPID(), started: startedAt}
	w.look = func(name string) (uint32, bool) {
		start, _ := regDword(services+`\`+name, "Start")
		return start, len(regSubKeys(services+`\`+name+`\TriggerInfo`)) > 0
	}
	var needed map[string]bool // in capitals; read when it is first asked for
	w.needed = func(name string) bool {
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
	}
	maker := func(file string) string { _, m := versionOf(file); return m }
	w.own = func(pid uint32) bool {
		f := programFile(pid)
		return !ofWindows(f, os.Getenv("SystemRoot"), maker) && !makesDevices(maker(f))
	}
	return w
}

// fileTime: t in units of 100 ns, as Windows says when a process was started.
func fileTime(t time.Time) int64 {
	f := syscall.NsecToFiletime(t.UnixNano())
	return int64(f.HighDateTime)<<32 | int64(f.LowDateTime)
}

// servicePIDs: the service that runs in each process, "" for a process with
// more than one.
func servicePIDs() map[uint32]string { return onlyService(servicesByPID()) }

// servicesByPID: the services that run, by their process.
func servicesByPID() map[uint32][]string {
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
	out := map[uint32][]string{}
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
			out[s.status[7]] = append(out[s.status[7]], wideString(unsafe.Pointer(s.name)))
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

// localNotMounted: a Windows has no file of what it mounts.
func localNotMounted() []string { return nil }
