package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A server that signs in to iSCSI storage by itself: what is copied needs no
// word, what is left out is said before the start, and half a target too.
func TestISCSIStorageIsSaidBeforeTheStart(t *testing.T) {
	const target = "iqn.2001-05.com.example:vol1"
	mach := func(auto bool, disks ...string) *inventory.Machine {
		m := &inventory.Machine{Platform: "linux", ISCSI: []inventory.ISCSI{{Target: target, LUNs: [][]string{{"sdb", "sdc"}, {"sdd"}}, Auto: auto}}}
		for _, d := range disks {
			m.Disks = append(m.Disks, inventory.Disk{Name: d, Size: 1 << 30, Boot: d == "sda", Bootable: d == "sda"})
		}
		return m
	}
	for _, c := range []struct {
		m    *inventory.Machine
		want string
	}{
		{mach(true, "sda", "sdc", "sdd"), ""},
		{mach(false, "sda"), ""},
		{mach(true, "sda"), "are not copied (sdb, sdd; target " + target + "). The new VM signs in to the same storage under the same name"},
		{mach(true, "sda", "sdd"), "holds disks that are copied (sdd) and disks that are not (sdb)"},
	} {
		got := ""
		for _, l := range Preflight(c.m) {
			if strings.Contains(l, target) {
				got += l
			}
		}
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%q\nwants %q", got, c.want)
		}
	}

	// In the Cut over dialog, by the job's choice of disks.
	m, _ := testManager(t)
	n := agentOf(t, m, "files01", "02:00:00:00:00:31", "linux", false)
	m.mu.Lock()
	defer m.mu.Unlock()
	n.Machine.ISCSI = mach(true).ISCSI
	if r, _ := m.cutoverRoles(&Job{SourceNode: n.ID, Disks: []string{"sda"}}); len(r) != 1 || r[0].Kind != "iscsi" || !strings.Contains(r[0].Note, "before the new VM starts") {
		t.Errorf("left out: %+v", r)
	}
	if r, _ := m.cutoverRoles(&Job{SourceNode: n.ID}); len(r) != 0 {
		t.Errorf("all copied: %+v", r)
	}
	// A Windows names its disks and no target; its copy keeps the list, so
	// the original of a disk that is copied is opened too.
	win := func(auto bool, copied ...string) *inventory.Machine {
		w := mach(auto, copied...)
		w.Platform, w.ISCSI = "windows", []inventory.ISCSI{{LUNs: [][]string{{"PhysicalDrive1"}, {"PhysicalDrive2"}}, Auto: auto}}
		return w
	}
	for _, c := range []struct {
		m    *inventory.Machine
		want string
	}{
		{win(true, "PhysicalDrive0", "PhysicalDrive1", "PhysicalDrive2"), "are copied (PhysicalDrive1, PhysicalDrive2)"},
		{win(true, "PhysicalDrive0", "PhysicalDrive1"), "these are not copied: PhysicalDrive2"},
		{win(true, "PhysicalDrive0"), "whose disks are not copied (PhysicalDrive1, PhysicalDrive2). The new VM signs in"},
		{win(false, "PhysicalDrive0", "PhysicalDrive1"), ""},
	} {
		got := strings.Join(iscsiLines(c.m), "\n")
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%q\nwants %q", got, c.want)
		}
	}
	n.Machine.Platform, n.Machine.ISCSI = "windows", win(true).ISCSI
	if r, _ := m.cutoverRoles(&Job{SourceNode: n.ID}); len(r) != 1 || r[0].Kind != "iscsi" || !r[0].Copied || !strings.Contains(r[0].Note, "opens the originals too") || r[0].Name != "PhysicalDrive1, PhysicalDrive2" {
		t.Errorf("a Windows, all copied: %+v", r)
	}
	if r, _ := m.cutoverRoles(&Job{SourceNode: n.ID, Disks: []string{"PhysicalDrive0"}}); len(r) != 1 || r[0].Copied || !strings.Contains(r[0].Note, "not copied") {
		t.Errorf("a Windows, left out: %+v", r)
	}
	// One that names its targets: those whose disks are copied leave its list on the new
	// VM (finalize.sh), as on a Linux.
	named := win(true, "PhysicalDrive0", "PhysicalDrive1", "PhysicalDrive2")
	named.ISCSI = []inventory.ISCSI{{Target: target, LUNs: [][]string{{"PhysicalDrive1"}, {"PhysicalDrive2"}}, Auto: true}}
	n.Machine.ISCSI = named.ISCSI
	if r, _ := m.cutoverRoles(&Job{SourceNode: n.ID}); len(r) != 0 || len(iscsiLines(named)) != 0 {
		t.Errorf("a Windows with names, all copied: %+v %q", r, iscsiLines(named))
	}
	if r, _ := m.cutoverRoles(&Job{SourceNode: n.ID, Disks: []string{"PhysicalDrive0"}}); len(r) != 1 || r[0].Copied || r[0].Name != target {
		t.Errorf("a Windows with names, left out: %+v", r)
	}
	// Read off the copied disks, for a VM read through its platform.
	f := inventory.GuestFacts{ISCSI: []string{target}}
	if l := roleLine(f.Roles()[0], nil); !strings.Contains(l, "signs in by itself to iSCSI storage ("+target+")") {
		t.Errorf("%q", l)
	}
}

// A note of the source about one disk is not said where this migration leaves that disk out. One
// about a disk that nobody can copy, and which is in no list, is said always: it is missing on the
// new VM, and that is the only place that says so.
func TestANoteOfADiskThatIsLeftOutIsNotSaid(t *testing.T) {
	const san = "disk mapper/data (5.0 GiB) lies on a SAN (iSCSI). It is copied like a local disk. If the new VM is to use the SAN itself, leave this disk out when you add the machine"
	const set = "md RAID set md0 (raid1, 2 of 2 members: sda1, sdb1; state clean) is copied with its disks (sda, sdb), so every one of these disks must be in the migration"
	const hv = `disk SCSI 0:1 (D:\vm\data.vhdx) is not copied: its file cannot be opened from this host`
	const vm = `disk "Hard disk 2" ([ds1] files/files_1.vmdk) is independent: a snapshot leaves it out, so it can be copied only while the VM is off`
	const vm2 = `disk "Hard disk 2 (old)" ([ds1] files/files_2.vmdk) is independent: a snapshot leaves it out, so it can be copied only while the VM is off`
	for _, c := range []struct {
		platform, notes, disks, take, said, not string
	}{
		{"linux", san + "\n" + set, "sda,mapper/data", "", san + "\n" + set, ""},
		{"linux", san + "\n" + set, "sda,mapper/data", "sda", set, san},
		{"hyperv", hv, "Hard disk SCSI 0:0", "", hv, ""},
		{"hyperv", hv, "Hard disk SCSI 0:0,Hard disk SCSI 0:2", "Hard disk SCSI 0:0", hv, ""},
		{"vmware", vm + "\n" + vm2, "Hard disk 1,Hard disk 2,Hard disk 2 (old)", "", vm + "\n" + vm2, ""},
		{"vmware", vm + "\n" + vm2, "Hard disk 1,Hard disk 2,Hard disk 2 (old)", "Hard disk 1,Hard disk 2 (old)", vm2, vm},
	} {
		src := &inventory.Machine{Hostname: "files", Platform: c.platform, OS: "Linux", Notes: strings.Split(c.notes, "\n")}
		for i, d := range strings.Split(c.disks, ",") {
			src.Disks = append(src.Disks, inventory.Disk{Name: d, Size: 1 << 30, Boot: i == 0, Bootable: i == 0})
		}
		j, mach := &Job{}, *src
		if c.take != "" {
			j.Disks, mach.Disks = strings.Split(c.take, ","), nil
			for _, d := range src.Disks {
				if contains(j.Disks, d.Name) {
					mach.Disks = append(mach.Disks, d)
				}
			}
		}
		got := strings.Join(Preflight(withLeft(j, src, mach)), "\n")
		for _, l := range strings.Split(c.said, "\n") {
			if !strings.Contains(got, l) {
				t.Errorf("%s, copied %q of %q: not said: %s\n%s", c.platform, c.take, c.disks, l, got)
			}
		}
		if c.not != "" && strings.Contains(got, c.not) {
			t.Errorf("%s, copied %q of %q: said all the same: %s", c.platform, c.take, c.disks, c.not)
		}
	}
}

// The record of a new migration says it so, too: what is said of the disk it leaves out is not in
// it, what is said of a disk that nobody can copy is.
func TestTheRecordOfANewMigrationHasNoNoteOfADiskLeftOut(t *testing.T) {
	const out = `disk "Hard disk 2" ([ds1] files/files_1.vmdk) is independent: a snapshot leaves it out, so it can be copied only while the VM is off`
	const never = `disk "Hard disk 9" ([ds1] files/files_9.vmdk) is a raw device: nobody can copy it from here`
	for _, c := range []struct {
		take []string
		said bool // of the second disk
	}{{[]string{"Hard disk 1"}, false}, {nil, true}} {
		m, _ := testManager(t)
		n := vmWithDisks(t, m, "Hard disk 1", "Hard disk 2")
		m.mu.Lock()
		n.Machine.Notes = []string{out, never}
		m.mu.Unlock()
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: c.take})
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		log := strings.Join(j.Log, "\n")
		m.mu.Unlock()
		if strings.Contains(log, out) != c.said || !strings.Contains(log, never) {
			t.Errorf("copied %q: the record says\n%s", c.take, log)
		}
	}
}
