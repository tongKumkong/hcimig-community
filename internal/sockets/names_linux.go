package sockets

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Holders finds a process that holds each of these sockets (their inodes): its
// directory below proc. None for one that no process holds: the kernel's own, such as
// an NFS server's. Every process's open files are read for it.
func Holders(proc string, want map[uint64]bool) map[uint64]string {
	found := map[uint64]string{}
	if len(want) == 0 {
		return found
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
			ino, err := strconv.ParseUint(strings.TrimSuffix(l[len("socket:["):], "]"), 10, 64)
			if err == nil && want[ino] && found[ino] == "" && Comm(p) != "" {
				found[ino] = p
			}
		}
		if len(found) == len(want) {
			break
		}
	}
	return found
}

// Comm: the name of the program that runs in a process.
func Comm(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "comm"))
	return strings.TrimSpace(string(b))
}

// Names: the program behind each of these ports, "" for one of the kernel.
func Names(ports []Port) []string {
	want, out := map[uint64]bool{}, make([]string, len(ports))
	for _, p := range ports {
		want[p.Owner] = true
	}
	held := Holders("/proc", want)
	for i, p := range ports {
		if dir := held[p.Owner]; dir != "" {
			out[i] = Comm(dir)
		}
	}
	return out
}

// programs: the programs that hold these connections.
func programs(owners map[uint64]bool) map[uint64]string {
	out := map[uint64]string{}
	for o, dir := range Holders("/proc", owners) {
		out[o] = Comm(dir)
	}
	return out
}
