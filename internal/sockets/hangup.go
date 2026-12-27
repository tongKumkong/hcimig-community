package sockets

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

// Hanging up: the one thing here that changes something.
//
// A program that ends closes its connections, and the other end knows. A machine whose
// network is shut, or whose card goes down, just falls silent, and whomever it had called
// keeps what it holds for it: a device with room for one caller refuses the new VM until
// it finds out by itself, after minutes or hours, a database keeps the locks of a session,
// a licence server the seat. So a source that leaves its network has its own system close
// first what its programs had opened to other machines (HangUp).
//
// What others opened to it stays as it is: a client that hears nothing sends again, and
// goes on when the new VM answers; one that is told at once tries while nobody is there,
// and may give up.
//
// A program that is told calls again, some at once, and has its place back before the card
// is down (seen on five Linux systems). So none may open a new connection in that moment:
// a Windows shuts its network right after (internal/netshut), a Linux gives out no port.

// storagePorts: file servers and disks (SMB, NFS, iSCSI, NVMe). A system ends those in its
// own way.
var storagePorts = []int{139, 445, 2049, 3260, 4420}

// called: a program of this machine opened c, and it stands. open: the ports that this
// machine serves.
func called(c Conn, open map[int]bool, own map[netip.Addr]bool) bool {
	for _, p := range storagePorts {
		if int(c.Far.Port()) == p {
			return false
		}
	}
	return c.State == Up && elsewhere(c.Own, c.Far) && !open[int(c.Own.Port())] && !own[c.Far.Addr()]
}

// ssFilter says the same to ss.
func ssFilter(open map[int]bool, own map[netip.Addr]bool) string {
	var ports, addrs []string
	for p := range open {
		ports = append(ports, fmt.Sprintf("sport != :%d", p))
	}
	for _, p := range storagePorts {
		ports = append(ports, fmt.Sprintf("dport != :%d", p))
	}
	for a := range own {
		if a.IsLoopback() {
			continue
		}
		s := a.WithZone("").String()
		if a.Is6() {
			s = "[" + s + "]"
		}
		addrs = append(addrs, "not dst "+s)
	}
	sort.Strings(ports)
	sort.Strings(addrs)
	return "( " + strings.Join(append(append(ports, "not dst 127.0.0.0/8", "not dst [::1]"), addrs...), " and ") + " )"
}
