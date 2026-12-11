package manager

import (
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// Q8, the lab, release 144: vmware-11's new VM had an unused 1 GiB second
// disk (/dev/vdb), made at set-up for a disk the source lost before the
// copies; the job's lines and the report named only Hard disk 1. A good
// copy that writes fewer of the new VM's disks than it has says so once,
// and the report names the empty disk. Nothing is deleted.
func TestUnusedDiskOnTheNewVMIsSaid(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("g11", "esx01")
	rcv := m.Nodes[j.Receiver]
	rcv.DiskMB = []int64{60 << 10, 1 << 10}
	res := &transfer.SendResult{Sent: []transfer.DiskRef{{Name: "Hard disk 1", Size: 60 << 30}}, Targets: []transfer.TargetInfo{{Disk: 0, Device: "/dev/vda", Size: 60 << 30}}}
	m.noteUnusedDisks(j, res)
	m.noteUnusedDisks(j, res)
	l := logOf(j)
	if strings.Count(l, "the new VM has 1 disk(s) that no copy writes (1.0 GiB)") != 1 || !strings.Contains(l, "the copies read only Hard disk 1") || !strings.Contains(l, "hcimig deletes nothing") {
		t.Fatalf("the record:\n%s", l)
	}
	if len(j.UnusedDisks) != 1 || j.UnusedDisks[0] != 1<<30 {
		t.Fatalf("kept: %v", j.UnusedDisks)
	}
	if r := m.reportOf(j); len(r.Unused) != 1 || r.Unused[0] != "1.0 GiB" {
		t.Fatalf("report: %v", r.Unused)
	}
	// Every disk written: nothing is said and nothing kept.
	rcv.DiskMB = rcv.DiskMB[:1]
	m.noteUnusedDisks(j, res)
	if len(j.UnusedDisks) != 0 {
		t.Fatalf("kept after every disk was written: %v", j.UnusedDisks)
	}
}
