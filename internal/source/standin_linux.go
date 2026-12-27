package source

import (
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"hcimig/internal/inventory"
)

// Who takes over from this Linux when it goes off (inventory/standin.go): from the
// settings of its cluster software and of its VRRP program. Reading only.

// localStandIns: that of the running system.
func localStandIns() []inventory.StandIn {
	host, _ := os.Hostname()
	self := []string{host}
	if as, err := net.InterfaceAddrs(); err == nil {
		for _, a := range as {
			if p := inventory.PlainAddr(a.String()); p != "" {
				self = append(self, p)
			}
		}
	}
	progs := map[string]string{} // by the program's name: its folder in /proc
	comms, _ := filepath.Glob("/proc/[0-9]*/comm")
	for _, c := range comms {
		progs[strings.TrimSpace(readSmall(c))] = filepath.Dir(c)
	}
	return linuxStandIns("/", progs, self...)
}

// linuxStandIns: that of the system below root. progs: the programs that run there,
// nil for a system that does not run: then what starts with it counts. self: its
// name and its addresses, as far as they are known.
func linuxStandIns(root string, progs map[string]string, self ...string) (out []inventory.StandIn) {
	runs := func(names ...string) bool {
		found := false
		if progs == nil {
			eachStarted(root, func(u string) { found = found || contains(names, strings.TrimSuffix(u, ".service")) })
			return found
		}
		for _, n := range names {
			_, ok := progs[n]
			found = found || ok
		}
		return found
	}
	// (cman, of older systems, starts aisexec or corosync.)
	if runs("corosync", "aisexec", "pacemaker", "cman") {
		if c, ok := inventory.LinuxCluster(clusterFiles(root), self...); ok {
			out = append(out, c)
		}
	}
	if runs("keepalived") {
		at, conf := root, "/etc/keepalived/keepalived.conf"
		if dir := progs["keepalived"]; dir != "" {
			args := strings.Split(readSmall(filepath.Join(dir, "cmdline")), "\x00")
			for i, a := range args {
				if v := strings.TrimPrefix(a, "--use-file="); v != a {
					conf = v
				} else if (a == "-f" || a == "--use-file") && i+1 < len(args) {
					conf = args[i+1]
				}
			}
			if in := filepath.Join(dir, "root"); root == "/" && filepath.IsAbs(conf) {
				at = in // in a container it has files of its own
			}
		}
		out = append(out, inventory.Keepalived(withIncludes(at, conf, 0))...)
	}
	return out
}

// clusterFiles: the settings of the cluster software below root.
func clusterFiles(root string) inventory.ClusterFiles {
	read := func(p string) string { return readSmall(InRoot(root, p, false)) }
	return inventory.ClusterFiles{Corosync: read("/etc/corosync/corosync.conf"), CIB: read("/var/lib/pacemaker/cib/cib.xml"), Cluster: read("/etc/cluster/cluster.conf")}
}

// ownDisksCluster: is this machine in a cluster that says what it runs, and nothing
// of that is on a disk that its machines share?
func ownDisksCluster() bool {
	f := clusterFiles("/")
	c, ok := inventory.LinuxCluster(f, "")
	return ok && !c.Disks && (f.CIB != "" || f.Cluster != "")
}

// withIncludes: a settings file with those that it includes in their place, as
// keepalived and DRBD do it: "include PATTERN", from the file's own folder on.
func withIncludes(root, file string, depth int) string {
	text := readSmall(InRoot(root, file, false))
	if depth > 4 || !strings.Contains(text, "include") {
		return text
	}
	var out []string
	for _, l := range strings.Split(text, "\n") {
		w := strings.Fields(strings.TrimRight(strings.TrimSpace(l), ";"))
		if len(w) != 2 || w[0] != "include" {
			out = append(out, l)
			continue
		}
		p := strings.Trim(w[1], `"`)
		if !filepath.IsAbs(p) {
			p = filepath.Join(filepath.Dir(file), p)
		}
		more, _ := filepath.Glob(filepath.Join(root, p))
		sort.Strings(more)
		for _, m := range more {
			if rel, err := filepath.Rel(root, m); err == nil && len(out) < 100000 {
				out = append(out, withIncludes(root, "/"+rel, depth+1))
			}
		}
	}
	return strings.Join(out, "\n")
}

// mirroredTo: the machines that DRBD mirrors disks of the system below root to, and
// what holds them still for a final copy: the cluster software that decides over
// them, DRBD's own service where nothing here uses the disks, else nothing. live:
// the system runs.
func mirroredTo(root, host string, live bool) (with []string, stop string) {
	if live {
		if d, _ := filepath.Glob(filepath.Join(root, "sys/block/drbd*")); len(d) == 0 {
			return nil, ""
		}
	}
	if with = inventory.Mirrored(withIncludes(root, "/etc/drbd.conf", 0), host); len(with) == 0 || !live {
		return with, ""
	}
	if c, ok := inventory.LinuxCluster(clusterFiles(root), host); ok {
		return with, c.Stop
	}
	// Its own service, where that began them and nothing here uses them: one whose
	// file systems are mounted cannot be stopped.
	if !strings.Contains(readSmall(filepath.Join(root, "proc/self/mounts")), "/dev/drbd") {
		eachStarted(root, func(u string) {
			if strings.TrimSuffix(u, ".service") == "drbd" {
				stop = "drbd"
			}
		})
	}
	return with, stop
}
