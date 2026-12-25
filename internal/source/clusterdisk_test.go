package source

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The disk of a cluster's service goes to another node, which writes, and comes
// back. The record of this node knows nothing of that.
func TestADiskThatWasWithAnotherNodeIsNotAskedFor(t *testing.T) {
	dir := t.TempDir()
	put := func(path, text string) {
		p := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	thread := func(pid int, name string, parent, began int) {
		put(fmt.Sprintf("proc/%d/stat", pid), fmt.Sprintf("%d (%s) S %d 0 0 0 -1 2129984 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0 18446744073709551615 0\n", pid, name, parent, began))
	}
	for _, p := range []string{"sda/sda1", "sdb/sdb1", "nvme0n1/nvme0n1p1", "cciss!c0d1/cciss!c0d1p2"} {
		put("sys/"+p+"/partition", "1")
	}
	put("sys/sdb/sdb1/holders/dm-3/dev", "253:3") // LVM on the shared disk
	put("sys/dm-3/dev", "253:3")
	put("sys/sdc/dev", "8:32") // nothing mounted

	thread(310, "jbd2/sda1-8", 2, 620)
	thread(900, "xfsaild/dm-3", 2, 41000)
	thread(901, "xfsaild/dm-30", 2, 99000) // another disk
	thread(902, "jbd2/dm-3-8", 1700, 99000)
	thread(903, "xfsaild/nvme0n1", 2, 700) // cut to 15 letters
	thread(904, "jbd2/cciss!c0d1", 2, 800)
	put("proc/meminfo", "MemTotal: 1 kB")
	at := func(disk string) uint64 {
		return lastMount(mountThreads(filepath.Join(dir, "proc")), filepath.Join(dir, "sys"), disk)
	}
	for disk, want := range map[string]uint64{"sda": 620, "sdb": 41000, "sdc": 0, "nvme0n1": 700, "cciss!c0d1": 800} {
		if got := at(disk); got != want {
			t.Errorf("%s: last mounted at %d, want %d", disk, got, want)
		}
	}

	const cut = "linux-trace v1|boot=b|sess=5e55|dev=8:16|cut=4"
	copied, idle := withMount(cut, at("sdb")), withMount(cut, 0)
	ask := func(when, token string, want bool) {
		t.Helper()
		if tok, later := mountedSince(token, at("sdb")); tok != cut || later != want {
			t.Errorf("%s: %q, mounted since: %v", when, tok, later)
		}
	}
	ask("it stayed here", copied, false)
	ask("it came here after the copy", idle, true)
	os.RemoveAll(filepath.Join(dir, "proc/900"))
	ask("the cluster was stopped for the last copy", copied, false)
	thread(2100, "xfsaild/dm-3", 2, 880000)
	ask("it was with another node", copied, true)
	if withMount("", 5) != "" {
		t.Error("a copy without a record has a token")
	}
}
