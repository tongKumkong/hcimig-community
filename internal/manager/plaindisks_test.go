package manager

import (
	"encoding/json"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// plainSource: a Linux source as its agent reports it: the system disk,
// two disks that hold nothing but the members of a mirror, and the plan
// that turns the mirror into one plain disk.
func plainSource(t *testing.T, m *Manager, name string) *Node {
	t.Helper()
	asIs := "md RAID set md0 (raid1, 2 of 2 members: vdb1, vdc1; state clean) is copied with its disks (vdb, vdc) and put together again by the system on the new VM, so every one of these disks must be in the migration"
	turned := "md RAID set md0 (raid1, 2 of 2 members: vdb1, vdc1; state clean) becomes one plain disk of 2.0 GiB on the new VM"
	vda := inventory.Disk{Name: "vda", Size: 8 << 30, Boot: true, Bootable: true}
	md0 := inventory.Disk{Index: 1, Name: "md0", Path: "/dev/md0", Size: 2<<30 - 1<<20, Plain: &inventory.PlainDisk{Kind: "md", Dev: "/dev/md0", Level: "raid1", Under: []string{"vdb", "vdc"}}}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: name, Version: "test", Machine: &inventory.Machine{Hostname: name, Platform: "linux", OS: "CentOS 6", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
		Disks: []inventory.Disk{vda, {Index: 1, Name: "vdb", Size: 2 << 30}, {Index: 2, Name: "vdc", Size: 2 << 30}},
		NICs:  []inventory.NIC{{Name: "eth0", MAC: "52:54:00:00:00:01"}},
		Notes: []string{asIs},
		Sets:  []inventory.DiskSet{{Name: "md RAID set md0 (raid1)", Disks: []string{"vdb", "vdc"}}},
		Plain: &inventory.PlainPlan{Disks: []inventory.Disk{vda, md0}, Dropped: []string{"vdb", "vdc"},
			Changes: []inventory.PlainChange{{Set: "md RAID set md0 (raid1)", Disk: "md0", Size: md0.Size, From: []string{"vdb1", "vdc1"}, Note: turned, AsIs: asIs}}},
	}}, "192.0.2.20")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// By default a set the reader can turn arrives as one plain disk: the new
// VM is made from the plan's disks, the pre-check says what becomes of the
// set, and the copy is ordered with the plan.
func TestSoftwareRAIDBecomesPlainDisksByDefault(t *testing.T) {
	m, _ := testManager(t)
	n := plainSource(t, m, "db1")
	j, err := m.CreateJob(&Job{SourceNode: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !j.Plain || j.RaidAsIs || len(j.PlainChanges) != 1 || j.PlainChanges[0].Disk != "md0" || j.PlainChanges[0].AsIs != "" || strings.Join(j.PlainDropped, ",") != "vdb,vdc" {
		t.Fatalf("job %+v", j)
	}
	if len(j.Spec.DiskMB) != 2 || j.Spec.DiskMB[0] != 8<<10 || j.Spec.DiskMB[1] != 2<<10-1 {
		t.Fatalf("the new VM's disks: %v", j.Spec.DiskMB)
	}
	log := strings.Join(j.Log, "\n")
	for _, want := range []string{"software RAID is turned into plain disks, as is the default: md RAID set md0 (raid1) becomes the plain disk md0 (2.0 GiB)",
		"Not copied, because nothing else is on them: vdb, vdc", "The source is only read",
		"preflight: md RAID set md0 (raid1, 2 of 2 members: vdb1, vdc1; state clean) becomes one plain disk"} {
		if !strings.Contains(log, want) {
			t.Errorf("the record lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "put together again by the system on the new VM") || strings.Contains(log, "disks that are not in this migration") {
		t.Errorf("the record still speaks of the set as copied with its disks:\n%s", log)
	}
	// The source's own inventory is as it was.
	if mc := m.Nodes[n.ID].Machine; len(mc.Disks) != 3 || len(mc.Sets) != 1 || !strings.Contains(mc.Notes[0], "put together again") {
		t.Fatalf("the source's inventory was changed: %+v", mc)
	}
	if mc := jobMachine(j, m.Nodes[n.ID].Machine); len(mc.Disks) != 2 || mc.Disks[1].Name != "md0" {
		t.Fatalf("the machine as the job reads it: %+v", mc.Disks)
	}
}

// Unticked: the disks are copied as they are, as before the choice existed.
func TestSoftwareRAIDCopiedAsItIsWhenChosen(t *testing.T) {
	m, _ := testManager(t)
	n := plainSource(t, m, "db2")
	j, err := m.CreateJob(&Job{SourceNode: n.ID, RaidAsIs: true})
	if err != nil {
		t.Fatal(err)
	}
	if j.Plain || !j.RaidAsIs || len(j.PlainChanges) != 0 || len(j.Spec.DiskMB) != 3 {
		t.Fatalf("job plain=%v changes=%v disks=%v", j.Plain, j.PlainChanges, j.Spec.DiskMB)
	}
	log := strings.Join(j.Log, "\n")
	if !strings.Contains(log, "as chosen, this machine's software RAID is copied as it is") || !strings.Contains(log, "put together again by the system on the new VM") || strings.Contains(log, "becomes one plain disk") {
		t.Fatalf("the record:\n%s", log)
	}
	if mc := jobMachine(j, m.Nodes[n.ID].Machine); len(mc.Disks) != 3 {
		t.Fatalf("the machine as the job reads it: %+v", mc.Disks)
	}
}

// The disks chosen are disks of the plan; a name of the source's own disk
// list that the plan does not have is refused with what to choose from.
func TestPlainDisksChosenFromThePlan(t *testing.T) {
	m, _ := testManager(t)
	n := plainSource(t, m, "db3")
	if _, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: []string{"vda", "vdb"}}); err == nil ||
		!strings.Contains(err.Error(), "missing vdb") || !strings.Contains(err.Error(), "this machine's disks are vda, md0: choose among those, or choose to copy the RAID sets as they are") {
		t.Fatalf("a disk that is not in the plan: %v", err)
	}
	if n.JobID != "" || len(m.Jobs) != 0 {
		t.Fatal("a refused set-up left a job")
	}
	// Only the system disk: the set is not in this migration at all.
	j, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: []string{"vda"}})
	if err != nil {
		t.Fatal(err)
	}
	if !j.Plain || len(j.PlainChanges) != 0 || len(j.Spec.DiskMB) != 1 {
		t.Fatalf("job %+v", j)
	}
	// The same names with the sets as they are: the source's own disks.
	m2, _ := testManager(t)
	n2 := plainSource(t, m2, "db4")
	j2, err := m2.CreateJob(&Job{SourceNode: n2.ID, Disks: []string{"vda", "vdb"}, RaidAsIs: true})
	if err != nil || len(j2.Spec.DiskMB) != 2 || j2.Plain {
		t.Fatalf("as it is with two disks: %v %+v", err, j2)
	}
	// A source without a plan (an older agent, a reader that cannot):
	// nothing changes, whatever the request says.
	m3, _ := testManager(t)
	j3 := addJob(t, m3, addAgent(t, m3, "plain-old", "52:54:00:00:00:09"))
	if j3.Plain || len(j3.PlainChanges) != 0 {
		t.Fatalf("a source without a plan got one: %+v", j3)
	}
}

// The copy is ordered with the plan for a machine that turns its sets, and
// without it for one that copies them as they are.
func TestTheCopyIsOrderedWithThePlan(t *testing.T) {
	for _, asIs := range []bool{false, true} {
		m, _ := testManager(t)
		n := plainSource(t, m, "db5")
		j, err := m.CreateJob(&Job{SourceNode: n.ID, RaidAsIs: asIs})
		if err != nil {
			t.Fatal(err)
		}
		mb := []int64{8 << 10, 2 << 10}
		if asIs {
			mb = []int64{8 << 10, 2 << 10, 2 << 10}
		}
		rcv, err := m.register(&RegisterReq{Kind: "receiver", Name: "vm-db5", MACs: []string{"fe:fc:fe:00:00:55"}, DiskMB: mb, IPs: []string{"127.0.0.1"}}, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Action(j.ID, "bind", rcv.ID); err != nil {
			t.Fatal(err)
		}
		pollCmds(t, m, rcv, nil)
		if err := m.Action(j.ID, "sync", ""); err != nil {
			t.Fatal(err)
		}
		var sync *Command
		for _, c := range pollCmds(t, m, n, nil) {
			if c.Cmd == "sync" {
				c := c
				sync = &c
			}
		}
		if sync == nil || sync.PlainDisks == asIs {
			t.Fatalf("as it is = %v: the copy's order %+v", asIs, sync)
		}
	}
}

// A changed inventory of a machine that turns its sets is told in the
// migration's own terms: nothing for a running set's state, and a warning
// when the source no longer offers the plan.
func TestChangedInventoryOfAPlainDisksMachine(t *testing.T) {
	m, _ := testManager(t)
	n := plainSource(t, m, "db7")
	j, err := m.CreateJob(&Job{SourceNode: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	lines := func() string { return strings.Join(m.Jobs[j.ID].Log, "\n") }
	cp := func(f func(mc *inventory.Machine)) *inventory.Machine {
		b, _ := json.Marshal(m.Nodes[n.ID].Machine)
		var mc inventory.Machine
		if err := json.Unmarshal(b, &mc); err != nil {
			t.Fatal(err)
		}
		f(&mc)
		return &mc
	}
	// The set's state went from clean to write-pending: not a change.
	m.noteMachine(n.ID, n.Secret, cp(func(mc *inventory.Machine) {
		mc.Notes[0] = strings.Replace(mc.Notes[0], "state clean", "state write-pending", 1)
		mc.Plain.Changes[0].Note = strings.Replace(mc.Plain.Changes[0].Note, "state clean", "state write-pending", 1)
		mc.Plain.Changes[0].AsIs = mc.Notes[0]
	}))
	if l := lines(); strings.Contains(l, "changed inventory") || strings.Contains(l, "must be in the migration") {
		t.Fatalf("a running set's state made a line, or the line speaks of sets copied with their disks:\n%s", l)
	}
	// The set lost a member: said as the plain-disks note, not the other.
	m.noteMachine(n.ID, n.Secret, cp(func(mc *inventory.Machine) {
		mc.Plain.Changes[0].Note += ". It is degraded on the source now"
	}))
	if l := lines(); !strings.Contains(l, "changed inventory") || !strings.Contains(l, "becomes one plain disk") || strings.Contains(l, "must be in the migration") {
		t.Fatalf("the change is not told in the migration's terms:\n%s", l)
	}
	// The set was stopped: the plan is gone.
	m.noteMachine(n.ID, n.Secret, cp(func(mc *inventory.Machine) { mc.Plain = nil }))
	if l := lines(); !strings.Contains(l, "no longer offers its software RAID as the plain disks this migration was set up with") {
		t.Fatalf("a plan that is gone is not said:\n%s", l)
	}
}

// A restart of the source numbered its sets anew: the migration keeps the
// ids it was set up with, sends them with every copy's order, and its
// record says once that the sets are followed by their ids.
func TestSetsAreFollowedByTheirOwnIDs(t *testing.T) {
	m, _ := testManager(t)
	n := plainSource(t, m, "db8")
	// Two sets with ids, as a newer reader reports them.
	mc := m.Nodes[n.ID].Machine
	mc.Plain.Disks[1].Plain.ID = "aaaa"
	other := inventory.Disk{Index: 2, Name: "md1", Path: "/dev/md1", Size: 1 << 30, Plain: &inventory.PlainDisk{Kind: "md", Dev: "/dev/md1", ID: "bbbb"}}
	mc.Plain.Disks = append(mc.Plain.Disks, other)
	mc.Plain.Changes = append(mc.Plain.Changes, inventory.PlainChange{Set: "md RAID set md1 (raid1)", Disk: "md1", Size: other.Size, Note: "md RAID set md1 becomes one plain disk"})
	j, err := m.CreateJob(&Job{SourceNode: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(j.PlainIDs) != 2 || j.PlainIDs["md0"] != "aaaa" || j.PlainIDs["md1"] != "bbbb" {
		t.Fatalf("the migration's set ids: %v", j.PlainIDs)
	}
	rcv, err := m.register(&RegisterReq{Kind: "receiver", Name: "vm-db8", MACs: []string{"fe:fc:fe:00:00:58"}, DiskMB: j.Spec.DiskMB, IPs: []string{"127.0.0.1"}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Action(j.ID, "bind", rcv.ID); err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, rcv, nil)
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	sent := false
	for _, c := range pollCmds(t, m, n, nil) {
		if c.Cmd == "sync" {
			sent = c.PlainDisks && c.PlainIDs["md0"] == "aaaa" && c.PlainIDs["md1"] == "bbbb"
		}
	}
	if !sent {
		t.Fatal("the copy's order does not carry the sets' ids")
	}
	// The source restarted and the two sets changed numbers.
	b, _ := json.Marshal(m.Nodes[n.ID].Machine)
	var now inventory.Machine
	if err := json.Unmarshal(b, &now); err != nil {
		t.Fatal(err)
	}
	now.Plain.Disks[1].Plain.ID, now.Plain.Disks[2].Plain.ID = "bbbb", "aaaa"
	now.Plain.Disks[1].Size, now.Plain.Disks[2].Size = now.Plain.Disks[2].Size, now.Plain.Disks[1].Size
	m.noteMachine(n.ID, n.Secret, &now)
	l := strings.Join(m.Jobs[j.ID].Log, "\n")
	if !strings.Contains(l, "numbers its RAID sets otherwise") || !strings.Contains(l, "copies as md0 is called md1 by the system now") || strings.Contains(l, "no longer offers") {
		t.Fatalf("the record after the renumbering:\n%s", l)
	}
	if strings.Contains(l, "its disks are now") {
		t.Fatalf("the renumbering is told as a change of the disks:\n%s", l)
	}
	// As the migration reads the machine now: its own names, its own sizes.
	pm, _, err := jobPlain(m.Jobs[j.ID], m.Nodes[n.ID].Machine)
	if err != nil || len(pm.Disks) != 3 || pm.Disks[1].Name != "md0" || pm.Disks[1].Plain.ID != "aaaa" || pm.Disks[1].Size != 2<<30-1<<20 || pm.Disks[1].Path != "/dev/md1" {
		t.Fatalf("%v %+v", err, pm.Disks)
	}
	// Told once, not at every later report.
	b, _ = json.Marshal(m.Nodes[n.ID].Machine)
	var again inventory.Machine
	json.Unmarshal(b, &again)
	again.MemoryMB++
	m.noteMachine(n.ID, n.Secret, &again)
	if c := strings.Count(strings.Join(m.Jobs[j.ID].Log, "\n"), "numbers its RAID sets otherwise"); c != 1 {
		t.Fatalf("told %d times", c)
	}
}

// A machine whose sets cannot be turned (the system starts from them): the
// migration's record says so and why, not only the machine's details.
func TestKeptSetsAreSaidWhenTheMigrationIsSetUp(t *testing.T) {
	m, _ := testManager(t)
	n := plainSource(t, m, "db9")
	mc := m.Nodes[n.ID].Machine
	mc.Plain = &inventory.PlainPlan{Disks: mc.Disks, Kept: []inventory.PlainKept{{Set: "md RAID set md0 (raid1)", Why: "the system starts from it (it holds /)"}}}
	j, err := m.CreateJob(&Job{SourceNode: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	l := strings.Join(j.Log, "\n")
	if j.Plain || !strings.Contains(l, "none of its sets can be turned into a plain disk. md RAID set md0 (raid1): the system starts from it (it holds /)") {
		t.Fatalf("plain %v, record:\n%s", j.Plain, l)
	}
}
