package sockets

import (
	"strings"
	"syscall"
	"unsafe"
)

// Process is one running program.
type Process struct {
	Name   string // without ".exe"
	Parent uint32 // the process that started it; by now perhaps another one with the same id
}

// Processes: the running programs by process id, all from one snapshot. None for 0, with
// which Windows says that it does not know whose a socket is.
func Processes() map[uint32]Process {
	out := map[uint32]Process{}
	h, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer syscall.CloseHandle(h)
	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = syscall.Process32First(h, &e); err == nil; err = syscall.Process32Next(h, &e) {
		if e.ProcessID == 0 {
			continue
		}
		n := syscall.UTF16ToString(e.ExeFile[:])
		if strings.HasSuffix(strings.ToLower(n), ".exe") {
			n = n[:len(n)-4]
		}
		out[e.ProcessID] = Process{Name: n, Parent: e.ParentProcessID}
	}
	return out
}

// Names: the program behind each of these ports; for one that a service in svchost opened
// by UDP, that service.
func Names(ports []Port) []string {
	all, out := Processes(), make([]string, len(ports))
	for i, p := range ports {
		out[i] = all[uint32(p.Owner)].Name
		if p.UDP && strings.EqualFold(out[i], "svchost") {
			if s := p.Service(); s != "" {
				out[i] = s
			}
		}
	}
	return out
}

// programs: the programs that hold these connections, "" for svchost, in which many
// services run.
func programs(owners map[uint64]bool) map[uint64]string {
	all, out := Processes(), map[uint64]string{}
	for o := range owners {
		if p, ok := all[uint32(o)]; ok && !strings.EqualFold(p.Name, "svchost") {
			out[o] = p.Name
		}
	}
	return out
}
