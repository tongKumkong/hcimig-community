package source

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// A disk that the nodes of a cluster share goes to another node with its
// service and comes back later, while this machine runs on. What the other node
// wrote is in no record of this machine, and a Linux does not mark such a disk.
// Its file system tells: it was mounted here again. On a machine with cluster
// software the record is therefore not asked what was written since a copy when
// a file system on the disk was mounted here after that copy.

// clusterHere is the settings file of cluster software whose nodes can share
// disks, "" when this machine has none.
func clusterHere() string {
	for _, p := range []string{"/etc/corosync/corosync.conf", "/etc/cluster/cluster.conf", "/etc/oracle/olr.loc"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// mountThreads: every mount of an ext4 or XFS file system has a thread of the
// kernel for itself, called by the device (jbd2/sdb1-8, xfsaild/dm-3), that ends
// with it. Name -> when it began, in clock ticks since the machine started.
func mountThreads(proc string) map[string]uint64 {
	began := map[string]uint64{}
	ents, _ := os.ReadDir(proc)
	for _, e := range ents {
		if n := e.Name(); n[0] < '0' || n[0] > '9' {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(proc, e.Name(), "stat"))
		from, to := strings.IndexByte(string(b), '('), strings.LastIndexByte(string(b), ')')
		if from < 0 || to < from {
			continue // it has ended
		}
		name, f := string(b[from+1:to]), strings.Fields(string(b[to+1:]))
		if len(f) < 20 || f[1] != "2" || !strings.HasPrefix(name, "jbd2/") && !strings.HasPrefix(name, "xfsaild/") {
			continue // (the kernel's threads are children of number 2)
		}
		if at, _ := strconv.ParseUint(f[19], 10, 64); at > began[name] {
			began[name] = at
		}
	}
	return began
}

// lastMount: when the newest mount on a disk (its folder in /sys/block), on its
// partitions and on what is built on them (LVM) began; 0 without any.
func lastMount(threads map[string]uint64, sysBlock, disk string) (at uint64) {
	seen := map[string]bool{}
	var look func(dir string)
	look = func(dir string) {
		dev := filepath.Base(dir)
		if seen[dev] {
			return
		}
		seen[dev] = true
		for name, began := range threads {
			for _, full := range []string{"jbd2/" + dev + "-", "xfsaild/" + dev} {
				// (Kernels before 5.17 show the first 15 letters.)
				if began > at && (name == full || full[0] == 'j' && strings.HasPrefix(name, full) || len(name) == 15 && strings.HasPrefix(full, name)) {
					at = began
				}
			}
		}
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			part := filepath.Join(dir, e.Name())
			if _, err := os.Stat(filepath.Join(part, "partition")); err == nil {
				look(part)
			}
		}
		above, _ := os.ReadDir(filepath.Join(dir, "holders"))
		for _, h := range above {
			look(filepath.Join(sysBlock, h.Name()))
		}
	}
	look(filepath.Join(sysBlock, disk))
	return at
}

const mountedWord = "|mounted="

// withMount puts the last mount into the token that the next copy asks with.
func withMount(token string, at uint64) string {
	if token == "" || at == 0 {
		return token
	}
	return token + mountedWord + strconv.FormatUint(at, 10)
}

// mountedSince takes it out again, and says whether the last mount is a later
// one now.
func mountedSince(token string, now uint64) (string, bool) {
	at := uint64(0)
	if i := strings.LastIndex(token, mountedWord); i >= 0 {
		at, _ = strconv.ParseUint(token[i+len(mountedWord):], 10, 64)
		token = token[:i]
	}
	return token, now > at
}
