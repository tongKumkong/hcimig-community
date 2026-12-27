package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// The first good copy fixes the set of source disks of a job; every later
// copy is ordered with it; a copy from a reader that does not hold to it
// and read another set counts as failed; a new VM starts afresh.
func TestJobHoldsItsCopiesToTheFirstCopysDisks(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "src", Name: "vm", Kind: "agent", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware"}, wake: make(chan struct{}, 1)}
	m.Nodes[src.ID] = src
	j := &Job{ID: "j", Name: "vm", State: "syncing", SourceNode: src.ID, VM: &dest.VM{ID: "1"}, Spec: &dest.VMSpec{Name: "vm"}, Passes: []Pass{{Start: time.Now()}}}
	m.Jobs[j.ID] = j
	three := []transfer.DiskRef{{Name: "Hard disk 1", Size: 50 << 30}, {Name: "Hard disk 2", Size: 100 << 30}, {Name: "Hard disk 3", Size: 100 << 30}}
	m.passDone(j, &transfer.SendResult{Sent: three}, "")
	if len(j.SrcDisks) != 3 || j.SrcDisks[1].Name != "Hard disk 2" || j.State != "synced" {
		t.Fatalf("the first good copy fixes the set: %+v %q", j.SrcDisks, j.State)
	}
	if !diskNamesHold(src) || diskNamesHold(&Node{Machine: &inventory.Machine{Platform: "linux"}}) {
		t.Fatal("names are held to for a VMware VM only")
	}
	// The same set again: fine, and the record is not replaced.
	j.State, j.Passes = "syncing", append(j.Passes, Pass{Start: time.Now()})
	m.passDone(j, &transfer.SendResult{Sent: []transfer.DiskRef{three[2], three[0], three[1]}}, "")
	if j.State != "synced" || j.SrcDisks[0].Name != "Hard disk 1" {
		t.Fatalf("the same disks: %q %+v", j.State, j.SrcDisks)
	}
	// A reader that did not hold to the order reports a copy of two disks.
	j.State, j.Passes = "syncing", append(j.Passes, Pass{Start: time.Now()})
	m.passDone(j, &transfer.SendResult{Sent: []transfer.DiskRef{three[0], three[2]}}, "")
	lp := j.Passes[len(j.Passes)-1]
	log := strings.Join(j.Log, "\n")
	if j.State != "failed" || lp.OK || j.Memo != nil || !strings.Contains(log+j.Detail, transfer.DiskSetChanged) || !strings.Contains(log+j.Detail, "gone: Hard disk 2") || !strings.Contains(log+j.Detail, "do not cut over") {
		t.Fatalf("a copy of another set of disks is a failed copy: %q ok=%v\n%s\n%s", j.State, lp.OK, j.Detail, log)
	}
	if len(j.SrcDisks) != 3 {
		t.Fatal("the record of the first copy stays")
	}
	// An older reader that names no disks: the number and sizes it reports.
	j2 := &Job{ID: "j2", Name: "old", State: "syncing", SourceNode: src.ID, VM: &dest.VM{ID: "2"}, Spec: &dest.VMSpec{Name: "old"}, Passes: []Pass{{Start: time.Now()}}}
	m.Jobs[j2.ID] = j2
	m.passDone(j2, &transfer.SendResult{Disks: []transfer.DiskStats{{Disk: 0, Size: 1 << 30}, {Disk: 1, Size: 2 << 30}}}, "")
	if len(j2.SrcDisks) != 2 || j2.SrcDisks[1].Size != 2<<30 {
		t.Fatalf("from an older reader: %+v", j2.SrcDisks)
	}
	j2.State, j2.Passes = "syncing", append(j2.Passes, Pass{Start: time.Now()})
	m.passDone(j2, &transfer.SendResult{Disks: []transfer.DiskStats{{Disk: 0, Size: 1 << 30}}}, "")
	if j2.State != "failed" || !strings.Contains(strings.Join(j2.Log, "\n")+j2.Detail, "there were 2, there are 1 now") {
		t.Fatalf("one disk fewer from an older reader: %q %s", j2.State, j2.Detail)
	}
}

// A disk of the source is made larger than the new VM's, or a disk is added: the next copy
// is refused for it, and a final copy would be with the source off. The check before a
// cutover says so, no cutover is started, and one that is planned is said to be held.
func TestDisksThatNoLongerFitHoldTheCutover(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	gib := func(names string, sizes ...int64) (l []inventory.Disk) {
		for i, n := range strings.Fields(names) {
			l = append(l, inventory.Disk{Name: n, Index: i, Size: sizes[i] << 30})
		}
		return l
	}
	now := time.Now()
	src := &Node{ID: "src", Name: "db", Kind: "agent", LastSeen: now, Machine: &inventory.Machine{Hostname: "db", Platform: "linux", Disks: gib("sda sdb", 40, 100)}, wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "rcv", Name: "new", Kind: "receiver", LastSeen: now, JobID: "j", DiskMB: []int64{40 << 10, 100 << 10}, wake: make(chan struct{}, 1)}
	m.Nodes[src.ID], m.Nodes[rcv.ID] = src, rcv
	j := &Job{ID: "j", Name: "db", State: "synced", SourceNode: src.ID, Receiver: rcv.ID, VM: &dest.VM{ID: "1"}, Spec: &dest.VMSpec{Name: "db", DiskMB: rcv.DiskMB},
		Passes: []Pass{{Start: now, OK: true}}, SrcDisks: transfer.DiskRefs(src.Machine.Disks)}
	m.Jobs[j.ID] = j
	plan := now.Add(time.Hour)
	j.CutoverPlan = &plan
	for _, c := range []struct {
		name  string
		disks []inventory.Disk
		have  []int64
		says  string // "": it fits
	}{
		{"as it was", gib("sda sdb", 40, 100), nil, ""},
		{"larger, but not than the new VM's", gib("sda sdb", 40, 120), []int64{40 << 10, 120 << 10}, ""},
		{"larger than the new VM's", gib("sda sdb", 40, 120), nil, "disk sdb of the source has grown to 120.0 GiB and fits on no disk of the new VM any more, so it is not copied. Shut the new VM down, make its disk for it at least 120 GiB and start it again"},
		{"by less than a GiB", []inventory.Disk{{Name: "sda", Size: 40<<30 + 5<<20}, {Name: "sdb", Index: 1, Size: 100 << 30}}, nil, "make its disk for it at least 41 GiB"},
		{"and the new VM's was made larger", gib("sda sdb", 40, 120), []int64{40 << 10, 121 << 10}, ""},
		{"one more", gib("sda sdb sdc", 40, 100, 5), nil, transfer.DiskSetChanged + " (there were 2, there are 3 now)"},
	} {
		src.Machine.Disks, rcv.DiskMB = c.disks, []int64{40 << 10, 100 << 10}
		if c.have != nil {
			rcv.DiskMB = c.have
		}
		check, held, err := m.cutoverCheckOf(j), m.planHold(j), m.startCutover(j)
		if c.says == "" {
			if strings.Contains(check.NotNow, "disk") || held != "" || err != nil && strings.Contains(err.Error(), "disk") {
				t.Errorf("%s: %q, %q, %v", c.name, check.NotNow, held, err)
			}
		} else if check.Can || !strings.Contains(check.NotNow, c.says) || !strings.Contains(held, c.says) || err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: can %v, %q, %q, %v", c.name, check.Can, check.NotNow, held, err)
		}
		j.State, j.ThenCutover, j.CutoverPlan = "synced", false, &plan
	}
}

// A set kept from an older reader has no names. When that reader is updated
// the machine is not refused for it: held to the number until a good copy
// of the same disks gives the names, and to those from then on.
func TestNamelessDiskSetAfterTheReaderIsUpdated(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "vc", Name: "vm", Kind: "agent", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware"}, wake: make(chan struct{}, 1)}
	m.Nodes[src.ID] = src
	j := &Job{ID: "j", Name: "vm", State: "syncing", SourceNode: src.ID, VM: &dest.VM{ID: "1"}, Spec: &dest.VMSpec{Name: "vm"}, Passes: []Pass{{Start: time.Now()}}}
	m.Jobs[j.ID] = j
	m.passDone(j, &transfer.SendResult{Disks: []transfer.DiskStats{{Disk: 0, Size: 1 << 30}, {Disk: 1, Size: 2 << 30}}}, "")
	disks := []inventory.Disk{{Index: 0, Name: "Hard disk 1", Size: 1 << 30}, {Index: 1, Name: "Hard disk 2", Size: 2 << 30}}
	if err := transfer.CheckDiskSet(j.SrcDisks, disks, diskNamesHold(src)); err != nil {
		t.Fatalf("the updated reader refuses the machine for good: %v", err)
	}
	if err := transfer.CheckDiskSet(j.SrcDisks, disks[:1], diskNamesHold(src)); err == nil {
		t.Fatal("a disk that is gone was not noticed")
	}
	j.State, j.Passes = "syncing", append(j.Passes, Pass{Start: time.Now()})
	m.passDone(j, &transfer.SendResult{Sent: transfer.DiskRefs(disks), Disks: []transfer.DiskStats{{Disk: 0, Size: 1 << 30}, {Disk: 1, Size: 2 << 30}}}, "")
	if j.State == "failed" || !transfer.DisksNamed(j.SrcDisks) || j.SrcDisks[1].Name != "Hard disk 2" {
		t.Fatalf("the names were not taken from the good copy: %s %+v", j.State, j.SrcDisks)
	}
	other := []inventory.Disk{disks[0], {Index: 1, Name: "Hard disk 3", Size: 2 << 30}}
	if err := transfer.CheckDiskSet(j.SrcDisks, other, diskNamesHold(src)); err == nil {
		t.Fatal("another disk in the place of Hard disk 2 was not noticed")
	}
}

// H3: a Hyper-V VM is held to its disks' places and identities. A set kept
// before identities were reported takes them from the next good copy.
func TestHyperVDiskIdentityHeld(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "hv", Name: "vm", Kind: "agent", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "hyperv"}, wake: make(chan struct{}, 1)}
	m.Nodes[src.ID] = src
	if !diskNamesHold(src) {
		t.Fatal("a Hyper-V VM's disk names are its controller places: held to")
	}
	j := &Job{ID: "j", Name: "vm", State: "syncing", SourceNode: src.ID, VM: &dest.VM{ID: "1"}, Spec: &dest.VMSpec{Name: "vm"}, Passes: []Pass{{Start: time.Now()}}}
	m.Jobs[j.ID] = j
	m.passDone(j, &transfer.SendResult{Sent: []transfer.DiskRef{{Name: "Hard disk SCSI 0:0", Size: 40 << 30}, {Name: "Hard disk SCSI 0:1", Size: 8 << 30}}}, "")
	next := func(ids ...string) {
		j.State, j.Passes = "syncing", append(j.Passes, Pass{Start: time.Now()})
		m.passDone(j, &transfer.SendResult{Sent: []transfer.DiskRef{{Name: "Hard disk SCSI 0:0", Size: 40 << 30, ID: ids[0]}, {Name: "Hard disk SCSI 0:1", Size: 8 << 30, ID: ids[1]}}}, "")
	}
	next("disk id a", "disk id b")
	if j.State != "synced" || j.SrcDisks[1].ID != "disk id b" {
		t.Fatalf("identities taken from a good copy of the same disks: %q %+v", j.State, j.SrcDisks)
	}
	next("disk id a", "disk id c")
	if j.State != "failed" || !strings.Contains(j.Detail+strings.Join(j.Log, "\n"), "another disk in the same place: Hard disk SCSI 0:1 was disk id b, is disk id c now") {
		t.Fatalf("another VHDX at SCSI 0:1: %q %s", j.State, j.Detail)
	}
}
