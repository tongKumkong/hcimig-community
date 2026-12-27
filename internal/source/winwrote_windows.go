package source

import (
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"hcimig/internal/inventory"
)

var procProcessIoCounters = kernel32.NewProc("GetProcessIoCounters")

// localWrites: the programs of this Windows that have written.
func localWrites(m *inventory.Machine) []wrote {
	w := winPrograms{procs: processes(), services: servicesByPID(), windows: os.Getenv("SystemRoot"), offered: inventory.StopSuggestions(m.Roles), serving: map[string]bool{},
		started: startedAt, wrote: writtenBy, file: programFile, session: sessionOf,
		canStop: func(service string) bool {
			_, takesStop := serviceRunning(service)
			kept, _ := regDword(`SYSTEM\CurrentControlSet\Services\`+service, "LaunchProtected") // a virus scanner's: Windows refuses to stop it
			return takesStop && kept == 0
		}}
	makers := map[string]string{} // by the file: many programs run from one
	w.maker = func(file string) string {
		if _, ok := makers[file]; !ok {
			_, makers[file] = versionOf(file)
		}
		return makers[file]
	}
	for _, l := range m.Listens {
		if strings.HasPrefix(l.Unit, "session-") {
			w.serving[strings.ToLower(l.By)] = true
		}
	}
	return w.look(fileTime(time.Now()))
}

// writtenBy: the bytes a process has handed over to be written since it started.
func writtenBy(pid uint32) uint64 {
	const queryLimited = 0x1000 // PROCESS_QUERY_LIMITED_INFORMATION
	h, err := syscall.OpenProcess(queryLimited, false, pid)
	if err != nil {
		return 0
	}
	defer syscall.CloseHandle(h)
	var c [6]uint64 // IO_COUNTERS: reads, writes and others as operations, then the same in bytes
	if r, _, _ := procProcessIoCounters.Call(uintptr(h), uintptr(unsafe.Pointer(&c[0]))); r == 0 {
		return 0
	}
	return c[4]
}
