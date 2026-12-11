package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// Q5, the lab, release 144: a job set up before release 142 kept a disk a
// copy found added later in DisksLeft only (no DisksLater): it was shown
// as "Not copied, as chosen". Its record line says it was found later: it
// is marked so. And the same disk removed from the source and added again
// got no line at all: a disk left out that the source lost and has again
// is a disk added since, said once.
func TestDiskAddedLaterOnAnOldJobAndAddedAgain(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("g9", "esx01")
	src := m.Nodes[j.SourceNode]
	src.Machine.Disks = []inventory.Disk{{Name: "Hard disk 1", Size: 60 << 30}, {Name: "Hard disk 2", Size: 1 << 30}, {Name: "Hard disk 3", Size: 2 << 30}}
	j.Disks = []string{"Hard disk 1"}
	// As release 141 left it: both in DisksLeft, Hard disk 3 said found.
	j.DisksLeft = []transfer.DiskRef{{Name: "Hard disk 2", Size: 1 << 30}, {Name: "Hard disk 3", Size: 2 << 30}}
	j.Log = []string{"the source has Hard disk 3 (2.0 GiB), added since this migration was set up: it is not copied, because this migration copies only the disks chosen then (Hard disk 1). To copy it too, remove this migration and add the machine again with that disk chosen"}
	if !diskLater(j, "Hard disk 3") || diskLater(j, "Hard disk 2") {
		t.Fatalf("an old job: Hard disk 3 is added later, Hard disk 2 left out at the set-up")
	}
	_, left := diskSplit(j, src.Machine)
	if len(left) != 2 || left[0].Later || !left[1].Later {
		t.Fatalf("an old job's left-out disks: %+v", left)
	}
	both := &transfer.SendResult{Left: []transfer.DiskRef{{Name: "Hard disk 2", Size: 1 << 30}, {Name: "Hard disk 3", Size: 2 << 30}}}
	m.noteDisksLeft(j, both)
	if !hasName(j.DisksLater, "Hard disk 3") || hasName(j.DisksLater, "Hard disk 2") || len(j.Log) != 1 {
		t.Fatalf("the old job's record: later %v log %q", j.DisksLater, j.Log)
	}

	// Hard disk 3 is removed from the source: said once.
	src.Machine.Disks = src.Machine.Disks[:2]
	m.noteDisksLeft(j, &transfer.SendResult{Left: both.Left[:1]})
	m.noteDisksLeft(j, &transfer.SendResult{Left: both.Left[:1]})
	if l := logOf(j); strings.Count(l, "Hard disk 3 (2.0 GiB), which this migration does not copy, is no longer on the source") != 1 {
		t.Fatalf("the removal:\n%s", l)
	}
	// ... and added again (a new disk, the same name): said as added.
	src.Machine.Disks = append(src.Machine.Disks, inventory.Disk{Name: "Hard disk 3", Size: 4 << 30})
	m.noteDisksLeft(j, &transfer.SendResult{Left: []transfer.DiskRef{{Name: "Hard disk 2", Size: 1 << 30}, {Name: "Hard disk 3", Size: 4 << 30}}})
	if l := j.Log[len(j.Log)-1]; !strings.Contains(l, "the source has Hard disk 3 (4.0 GiB), added since this migration was set up") {
		t.Fatalf("added again: %s", l)
	}
	if len(j.DisksGone) != 0 || len(j.DisksLeft) != 2 || j.DisksLeft[1].Size != 4<<30 {
		t.Fatalf("after it came back: gone %v left %+v", j.DisksGone, j.DisksLeft)
	}
}
