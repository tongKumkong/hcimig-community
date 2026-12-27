package svc

import (
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

var (
	advapi32           = syscall.NewLazyDLL("advapi32.dll")
	procOpenManager    = advapi32.NewProc("OpenSCManagerW")
	procOpenService    = advapi32.NewProc("OpenServiceW")
	procStatus         = advapi32.NewProc("QueryServiceStatusEx")
	procStartService   = advapi32.NewProc("StartServiceW")
	procCloseService   = advapi32.NewProc("CloseServiceHandle")
	errNoSuchService   = syscall.Errno(1060)
	errRunsAlready     = syscall.Errno(1056)
	startAuto, startNo = uint32(2), uint32(4)
)

const queryStatus, startIt = 0x0004, 0x0010

// open gives a handle of this service, to be closed with the function.
func open(name string, access uintptr) (h uintptr, done func(), err error) {
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, nil, err
	}
	m, _, err := procOpenManager.Call(0, 0, 0x0001) // SC_MANAGER_CONNECT
	if m == 0 {
		return 0, nil, err
	}
	h, _, err = procOpenService.Call(m, uintptr(unsafe.Pointer(n)), access)
	if h == 0 {
		procCloseService.Call(m)
		return 0, nil, err
	}
	return h, func() { procCloseService.Call(h); procCloseService.Call(m) }, nil
}

// Look says how these services are; one of which Windows says nothing is not in it.
func Look(names []string) map[string]State {
	out := map[string]State{}
	for _, n := range names {
		if s, ok := look(n); ok {
			out[n] = s
		}
	}
	return out
}

func look(name string) (s State, ok bool) {
	h, done, err := open(name, queryStatus)
	if err != nil {
		return State{Gone: true}, err == errNoSuchService
	}
	defer done()
	var is struct{ Type, State, Accepts, ExitCode, OwnExitCode, CheckPoint, WaitHint, PID, Flags uint32 } // SERVICE_STATUS_PROCESS
	var n uint32
	if r, _, _ := procStatus.Call(h, 0, uintptr(unsafe.Pointer(&is)), unsafe.Sizeof(is), uintptr(unsafe.Pointer(&n))); r == 0 {
		return s, false
	}
	start := startType(name)
	s.Auto = start == startAuto
	const stopped, starting, stopping = 1, 2, 3
	switch is.State {
	case stopped, stopping:
		s.Gone = start == startNo
		s.Error, s.Waits = winEnded(is.ExitCode, is.OwnExitCode, s.Auto)
	case starting:
		s.Waits = true
	default:
		s.Up, s.New = true, ranFor(is.PID) < steady
	}
	return s, true
}

func startType(name string) (start uint32) {
	k, _ := syscall.UTF16PtrFromString(`SYSTEM\CurrentControlSet\Services\` + name)
	v, _ := syscall.UTF16PtrFromString("Start")
	var h syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, k, 0, syscall.KEY_READ, &h) != nil {
		return 0
	}
	defer syscall.RegCloseKey(h)
	n := uint32(unsafe.Sizeof(start))
	syscall.RegQueryValueEx(h, v, nil, nil, (*byte)(unsafe.Pointer(&start)), &n)
	return start
}

// ranFor: how long this process has been running; one that Windows does not show: long.
func ranFor(pid uint32) time.Duration {
	h, err := syscall.OpenProcess(0x1000, false, pid) // PROCESS_QUERY_LIMITED_INFORMATION
	if err != nil {
		return time.Hour
	}
	defer syscall.CloseHandle(h)
	var from, end, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(h, &from, &end, &kernel, &user) != nil {
		return time.Hour
	}
	return time.Since(time.Unix(0, from.Nanoseconds()))
}

// Start starts this service. It comes back when the service's program answers Windows,
// and does not wait until it is up.
func Start(name string) error {
	h, done, err := open(name, startIt)
	if err != nil {
		return err
	}
	defer done()
	if r, _, err := procStartService.Call(h, 0, 0); r == 0 && err != errRunsAlready {
		return fmt.Errorf("error %d", uint32(err.(syscall.Errno)))
	}
	return nil
}
