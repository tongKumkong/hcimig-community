package source

import (
	"strconv"
	"strings"
	"syscall"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// udpRoles: the services in Windows' svchost whose UDP ports other machines ask: the
// server roles for addresses, sign-in to a network (RADIUS), installing over the
// network and dial-in. The others there open theirs on every Windows.
var udpRoles = map[string]bool{"DHCPServer": true, "IAS": true, "WDSServer": true, "RemoteAccess": true}

// udpRole: does this one serve others by UDP? The time service has its port open
// where it only asks others, too.
func udpRole(service string) bool {
	if service == "W32Time" {
		on, _ := regDword(`SYSTEM\CurrentControlSet\Services\W32Time\TimeProviders\NtpServer`, "Enabled")
		return on == 1
	}
	return udpRoles[service]
}

// localListens: the ports this Windows serves to others, from its own tables.
// Nothing is connected to.
func localListens() (tcp, udp []inventory.Listen) {
	procs := processes()
	serviceOf := serviceFinder(procs, servicePIDs(), startedAt)
	for _, p := range steadyUDP.keep(sockets.Ports(), time.Now()) {
		pid := uint32(p.Owner)
		l := inventory.Listen{Port: p.Port, By: procs[pid].name}
		switch {
		case !strings.EqualFold(l.By, "svchost"):
			// The service first: one may have its program in a person's
			// session.
			if l.Unit = serviceOf(pid); l.Unit == "" {
				if s := sessionOf(pid); s != 0 {
					l.Unit = "session-" + strconv.Itoa(int(s))
				}
			}
		case p.UDP: // Windows' own services: it says which one opened the port
			s := p.Service()
			if !udpRole(s) {
				continue
			}
			l.By, l.Unit = s, s
		}
		if p.UDP {
			udp = append(udp, l)
		} else {
			tcp = append(tcp, l)
		}
	}
	from, to := sockets.HandOut(false)
	tcp = inventory.FixedListens(tcp, from, to)
	from, to = sockets.HandOut(true)
	return tcp, inventory.FixedUDP(udp, from, to)
}

// processes: the running programs by process id, all from one snapshot.
func processes() map[uint32]proc {
	out := map[uint32]proc{}
	for id, p := range sockets.Processes() {
		out[id] = proc{name: p.Name, parent: p.Parent}
	}
	return out
}

// startedAt: when a process was created, in units of 100 ns; false where
// Windows does not say it.
func startedAt(pid uint32) (int64, bool) {
	at, _, ok := timesOf(pid)
	return at, ok
}

// timesOf: that, and how much of the processors it has used since.
func timesOf(pid uint32) (at int64, used time.Duration, ok bool) {
	const queryLimited = 0x1000 // PROCESS_QUERY_LIMITED_INFORMATION, from Windows Vista on
	h, err := syscall.OpenProcess(queryLimited, false, pid)
	if err != nil {
		return 0, 0, false
	}
	defer syscall.CloseHandle(h)
	var created, ended, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(h, &created, &ended, &kernel, &user) != nil {
		return 0, 0, false
	}
	n := func(t syscall.Filetime) int64 { return int64(t.HighDateTime)<<32 | int64(t.LowDateTime) }
	return n(created), time.Duration(n(kernel)+n(user)) * 100, true
}
