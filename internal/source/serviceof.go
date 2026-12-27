package source

import "strings"

// proc is one running program in a snapshot of all of them.
type proc struct {
	name   string // without ".exe"
	parent uint32 // the process that started it; by now perhaps another one with the same id
}

// onlyService: the service of each process, "" for a process with more than one.
func onlyService(services map[uint32][]string) map[uint32]string {
	out := map[uint32]string{}
	for pid, names := range services {
		if out[pid] = ""; len(names) == 1 {
			out[pid] = names[0]
		}
	}
	return out
}

// serviceSteps: how many parents are asked at most. Between a service and the
// program that holds the port stand a wrapper, a shell and a launcher.
const serviceSteps = 8

// runsForOthers: programs that start others which are no part of them or of
// their service. Windows' svchost starts the scheduled tasks and what COM and
// remote management ask for; through the others a person signs in or sends a
// command.
var runsForOthers = map[string]bool{"svchost": true, "sshd": true, "psexesvc": true, "vmtoolsd": true, "qemu-ga": true}

// serviceFinder answers, for one look at this Windows, which service a process
// belongs to: its own, else that of the nearest parent that is one. pg_ctl,
// NSSM and other wrappers are the service, and a child of theirs holds the
// port: its service was not named, nor that somebody has to start it by hand
// (the lab, 2026-12-25). "" for none, and for a process with more than one.
//
// services: as servicePIDs returns them. started: when a process was created.
// Windows gives an id to another process when the first one has ended, and a
// child keeps the id of a parent that is gone: what was created after its
// child is not its parent. Where the time cannot be read, no service is named.
func serviceFinder(procs map[uint32]proc, services map[uint32]string, started func(pid uint32) (at int64, ok bool)) func(pid uint32) string {
	find := func(pid uint32) string {
		if s, ok := services[pid]; ok {
			return s
		}
		at, ok := started(pid)
		for i := 0; ok && i < serviceSteps; i++ {
			up := procs[pid].parent
			p, runs := procs[up]
			if !runs || strings.EqualFold(p.name, "services") || runsForOthers[strings.ToLower(p.name)] {
				return "" // services.exe starts the services, and is none
			}
			since, known := started(up)
			if !known || since > at {
				return ""
			}
			if s, is := services[up]; is {
				return s
			}
			pid, at = up, since
		}
		return ""
	}
	found := map[uint32]string{} // a program has many ports
	return func(pid uint32) string {
		s, ok := found[pid]
		if !ok {
			s = find(pid)
			found[pid] = s
		}
		return s
	}
}
