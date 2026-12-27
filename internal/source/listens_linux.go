package source

import (
	"path/filepath"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// listenNames: the program behind each open port (its name and unit), by the
// socket's inode, which stays the same as long as the socket is open.
// Finding it means reading every process's open files, so it is done only
// when a socket is new.
var listenNames = struct {
	sync.Mutex
	by map[uint64]inventory.Listen
}{by: map[uint64]inventory.Listen{}}

// localListens: the ports this machine serves to others, read from /proc.
// Nothing is connected to.
func localListens() (tcp, udp []inventory.Listen) {
	return linuxListens("/proc", &steadyUDP, time.Now())
}

func linuxListens(proc string, s *steady, now time.Time) (tcp, udp []inventory.Listen) {
	from, to := sockets.HandOutProc(proc)
	ports := s.keep(sockets.PortsProc(proc), now)
	listenNames.Lock()
	defer listenNames.Unlock()
	names, unknown := map[uint64]inventory.Listen{}, map[uint64]bool{}
	for _, p := range ports {
		if n, ok := listenNames.by[p.Owner]; ok {
			names[p.Owner] = n
		} else if p.Port < from || p.Port > to {
			names[p.Owner], unknown[p.Owner] = inventory.Listen{}, true
		}
	}
	for ino, dir := range sockets.Holders(proc, unknown) {
		names[ino] = inventory.Listen{By: sockets.Comm(dir), Unit: cgroupUnit(readSmall(filepath.Join(dir, "cgroup")))}
	}
	listenNames.by = names
	for _, p := range ports {
		l := names[p.Owner]
		if l.Port = p.Port; p.UDP {
			udp = append(udp, l)
		} else {
			tcp = append(tcp, l)
		}
	}
	return inventory.FixedListens(tcp, from, to), inventory.FixedUDP(udp, from, to)
}
