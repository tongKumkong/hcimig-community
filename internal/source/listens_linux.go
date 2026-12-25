package source

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"hcimig/internal/inventory"
)

// listenNames: the program behind each listening socket (its name and unit),
// by the socket's inode, which stays the same as long as the socket is open.
// Finding it means reading every process's open files, so it is done only
// when a socket is new.
var listenNames = struct {
	sync.Mutex
	by map[string]inventory.Listen
}{by: map[string]inventory.Listen{}}

// localListens: the TCP ports this machine serves to others, read from
// /proc. Nothing is connected to.
func localListens() []inventory.Listen { return linuxListens("/proc") }

func linuxListens(proc string) []inventory.Listen {
	ports := map[string]int{}
	for _, f := range []string{"net/tcp", "net/tcp6"} {
		if fh, err := os.Open(filepath.Join(proc, f)); err == nil {
			inventory.ProcListens(fh, ports)
			fh.Close()
		}
	}
	listenNames.Lock()
	defer listenNames.Unlock()
	names, unknown := map[string]inventory.Listen{}, map[string]bool{}
	for ino := range ports {
		if n, ok := listenNames.by[ino]; ok {
			names[ino] = n
		} else {
			unknown[ino] = true
		}
	}
	socketOwners(proc, unknown, names)
	listenNames.by = names
	var all []inventory.Listen
	for ino, p := range ports {
		l := names[ino]
		l.Port = p
		all = append(all, l)
	}
	from, to := 32768, 60999
	if b, err := os.ReadFile(filepath.Join(proc, "sys/net/ipv4/ip_local_port_range")); err == nil {
		if f := strings.Fields(string(b)); len(f) == 2 {
			a, err1 := strconv.Atoi(f[0])
			z, err2 := strconv.Atoi(f[1])
			if err1 == nil && err2 == nil {
				from, to = a, z
			}
		}
	}
	return inventory.FixedListens(all, from, to)
}

// socketOwners finds the processes that hold the sockets in want and puts
// their names and units in names; none for one no process holds (the kernel's
// own, such as an NFS server's).
func socketOwners(proc string, want map[string]bool, names map[string]inventory.Listen) {
	left := len(want)
	for ino := range want {
		names[ino] = inventory.Listen{}
	}
	if left == 0 {
		return
	}
	pids, _ := filepath.Glob(filepath.Join(proc, "[0-9]*"))
	for _, p := range pids {
		d, err := os.Open(filepath.Join(p, "fd"))
		if err != nil {
			continue
		}
		fds, _ := d.Readdirnames(-1)
		d.Close()
		for _, fd := range fds {
			l, err := os.Readlink(filepath.Join(p, "fd", fd))
			if err != nil || !strings.HasPrefix(l, "socket:[") {
				continue
			}
			ino := strings.TrimSuffix(strings.TrimPrefix(l, "socket:["), "]")
			if !want[ino] || names[ino].By != "" {
				continue
			}
			if by := strings.TrimSpace(readSmall(filepath.Join(p, "comm"))); by != "" {
				names[ino] = inventory.Listen{By: by, Unit: cgroupUnit(readSmall(filepath.Join(p, "cgroup")))}
				left--
			}
		}
		if left == 0 {
			return
		}
	}
}
