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
	// Read off the copied disks, for a VM read through its platform.
	f := inventory.GuestFacts{ISCSI: []string{target}}
	if l := roleLine(f.Roles()[0], nil); !strings.Contains(l, "signs in by itself to iSCSI storage ("+target+")") {
		t.Errorf("%q", l)
	}
}
