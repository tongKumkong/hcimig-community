package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

const gib = int64(1) << 30

func vol(at, label string, size int64) inventory.DiskVolume {
	return inventory.DiskVolume{At: at, Label: label, Size: size, Used: size / 2}
}

// drivesRig: a machine with these disks is cut over, and its system has started. mod: before
// that.
func drivesRig(t *testing.T, os string, agent bool, disks []inventory.Disk, mod func(n *Node, j *Job)) (*checkRig, *Job) {
	t.Helper()
	r, hidden := newCheckRig(t), 0
	r.m.mu.Lock()
	t.Cleanup(r.m.mu.Unlock)
	r.m.Nodes["server"] = &Node{ID: "server", Kind: "receiver", Hardware: &inventory.Hardware{Physical: true}}
	src := r.source("src-a", "192.0.2.60", !agent, os)
	src.Machine.Disks = disks
	j := r.cut(t, "a", lookPlaced, func(j *Job) {
		j.SourceAfter, j.Tools, j.ToolsKey = "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		j.Spec.DiskMB = make([]int64, len(disks))
		if mod != nil {
			mod(src, j)
		}
		hidden = j.IDEHidden
		r.m.lookBefore(j)
	})
	if hidden > 0 { // the switch to the new VM's disk finds it
		j.IDEHidden = hidden
		j.Detail += ideHiddenNote(j)
		r.m.disksRowBegin(j, time.Now())
	}
	at := j.newFrom()
	j.NewLook.FirstAt = &at
	return r, j
}

// hearDrives: so long after the start the new system says what it has. m.mu held.
func hearDrives(m *Manager, j *Job, after time.Duration, d *inventory.Drives) time.Duration {
	in := &toolsReportIn{Drives: d}
	now := j.newFrom().Add(after)
	m.mu.Unlock()
	defer m.mu.Lock()
	again, _ := m.lookSaid(j.ID, in, now)
	return again
}

func winDisks() []inventory.Disk {
	return []inventory.Disk{{Name: "PhysicalDrive0", Boot: true, Holds: []inventory.DiskVolume{vol("C:", "", 120*gib)}},
		{Name: "PhysicalDrive1", Holds: []inventory.DiskVolume{vol("D:", "Data", 2048*gib)}},
		{Name: "PhysicalDrive2", Holds: []inventory.DiskVolume{vol("E:", "Logs", 500*gib)}}}
}

// twoAlike: two of its volumes have one name and one size.
func twoAlike() []inventory.Disk {
	l := winDisks()
	l[1].Holds, l[2].Holds = []inventory.DiskVolume{vol("D:", "New Volume", 500*gib)}, []inventory.DiskVolume{vol("E:", "New Volume", 500*gib)}
	return l
}

func linuxDisks() []inventory.Disk {
	return []inventory.Disk{{Name: "sda", Boot: true, Holds: []inventory.DiskVolume{vol("/", "", 50*gib), vol("/boot", "", gib)}},
		{Name: "sdb", Holds: []inventory.DiskVolume{vol("/srv/rec", "", 2048*gib)}}, {Name: "sdc", Holds: []inventory.DiskVolume{vol("/backup", "", 500*gib)}}}
}

// here: volumes as the new system names them.
func here(l ...inventory.DiskVolume) (out []inventory.DiskVolume) {
	for _, v := range l {
		v.Used = 0
		out = append(out, v)
	}
	return out
}

// What the new system has is compared with what the source had: a drive that is missing is
// named, with the reason that the system knows and with what to do; and nothing is called
// missing that is not.
func TestTheDrivesOfTheOldMachineAreLookedFor(t *testing.T) {
	c, d, e := vol("C:", "", 120*gib), vol("D:", "Data", 2048*gib), vol("E:", "Logs", 500*gib)
	at := func(v inventory.DiskVolume, at string) inventory.DiskVolume { v.At = at; return v }
	on := func(l ...string) (out []inventory.DiskVolume) {
		for _, p := range l {
			out = append(out, inventory.DiskVolume{At: p})
		}
		return out
	}
	const online, letter = " is offline on the new VM. Bring it online in Disk Management", ". Give each its old letter in Disk Management: programs look for it there"
	pool := func(n *Node, j *Job) {
		n.Machine.Disks[1].NotEmpty = &inventory.Need{Why: inventory.NeedJoined, Who: "Storage Spaces"}
	}
	server := func(n *Node, j *Job) { j.Receiver = "server" } // the new machine is one
	for name, x := range map[string]struct {
		linux, reader bool
		disks         []inventory.Disk // nil: three
		mod           func(n *Node, j *Job)
		has           inventory.Drives
		state, text   string // "": no row
	}{
		"all there":               {has: inventory.Drives{Disks: 3, Here: here(c, d, e, vol("", "Recovery", gib))}, state: rowChecked, text: `every drive of the old machine is there: C:, D: "Data", E: "Logs"`},
		"a disk is offline":       {has: inventory.Drives{Disks: 3, Here: here(c, d), Offline: []inventory.OfflineDisk{{Disk: 2, Size: 500 * gib}}}, state: rowLook, text: `missing on the new VM: E: "Logs" (500.0 GiB). Disk 2 (500.0 GiB)` + online},
		"two are offline":         {has: inventory.Drives{Disks: 3, Here: here(c), Offline: []inventory.OfflineDisk{{Disk: 1}, {Disk: 2}}}, state: rowLook, text: `missing on the new VM: D: "Data" (2.0 TiB), E: "Logs" (500.0 GiB). Disks 1, 2 are offline on the new VM. Bring them online in Disk Management`},
		"one without a letter":    {has: inventory.Drives{Disks: 3, Here: here(c, d, at(e, ""))}, state: rowLook, text: `without a drive letter on the new VM: E: "Logs" (500.0 GiB)` + letter},
		"another letter":          {has: inventory.Drives{Disks: 3, Here: here(c, d, at(e, "F:"))}, state: rowLook, text: `by another drive letter on the new VM: E: "Logs" -> F:` + letter},
		"letters changed":         {has: inventory.Drives{Disks: 3, Here: here(c, at(d, "E:"), at(e, "D:"))}, state: rowLook, text: `by another drive letter on the new VM: D: "Data" -> E:, E: "Logs" -> D:` + letter},
		"locked":                  {has: inventory.Drives{Disks: 3, Here: here(c, e), Locked: []string{"D:", "X:"}}, state: rowLook, text: `locked by BitLocker on the new VM: D: "Data" (2.0 TiB). Unlock there with the password or the recovery key`},
		"a disk is not seen":      {has: inventory.Drives{Disks: 2, Here: here(c, d)}, state: rowLook, text: `missing on the new VM: E: "Logs" (500.0 GiB). Its system sees 2 of 3 disks of the new VM. Look on the platform whether a disk of the new VM is missing`},
		"nobody knows why":        {has: inventory.Drives{Disks: 3, Here: here(c, d)}, state: rowLook, text: `missing on the new VM: E: "Logs" (500.0 GiB). Look in Disk Management there`},
		"a storage pool":          {mod: pool, has: inventory.Drives{Disks: 2, Pooled: true, Here: here(c, d, e)}, state: rowChecked, text: "every drive"},
		"a storage pool is away":  {mod: pool, has: inventory.Drives{Disks: 2, Here: here(c, e)}, state: rowLook, text: `missing on the new VM: D: "Data" (2.0 TiB). Look in Server Manager there, under Storage Pools`},
		"it does not count them":  {has: inventory.Drives{Here: here(c, d, e)}, state: rowChecked, text: "every drive"},
		"two alike":               {disks: twoAlike(), has: inventory.Drives{Disks: 3, Here: here(c, vol("D:", "New Volume", 500*gib))}, state: rowLook, text: `missing on the new VM: E: "New Volume" (500.0 GiB). Look in`},
		"two alike, both moved":   {disks: twoAlike(), has: inventory.Drives{Disks: 3, Here: here(c, vol("F:", "New Volume", 500*gib), vol("G:", "New Volume", 500*gib))}, state: rowLook, text: `letter on the new VM: D: "New Volume" -> F:, E: "New Volume" -> G:` + letter},
		"two alike, one is away":  {disks: twoAlike(), has: inventory.Drives{Disks: 3, Here: here(c, vol("F:", "New Volume", 500*gib))}, state: rowLook, text: `missing on the new VM: E: "New Volume" (500.0 GiB). Look in`},
		"two alike, no letters":   {disks: twoAlike(), has: inventory.Drives{Disks: 3, Here: here(c, vol("", "New Volume", 500*gib), vol("", "New Volume", 500*gib))}, state: rowLook, text: `without a drive letter on the new VM: D: "New Volume" (500.0 GiB), E: "New Volume" (500.0 GiB)` + letter},
		"two alike, one without":  {disks: twoAlike(), has: inventory.Drives{Disks: 3, Here: here(c, vol("", "New Volume", 500*gib))}, state: rowLook, text: `missing on the new VM: E: "New Volume" (500.0 GiB). Look in`},
		"others there":            {has: inventory.Drives{Disks: 3, Here: here(c, d, vol("F:", "Logs", 400*gib), vol("G:", "", 500*gib))}, state: rowLook, text: `missing on the new VM: E: "Logs" (500.0 GiB). Look in`},
		"its letter is taken":     {has: inventory.Drives{Disks: 3, Here: here(c, at(e, "D:"))}, state: rowLook, text: `missing on the new VM: D: "Data" (2.0 TiB). Look in`},
		"a server":                {mod: server, has: inventory.Drives{Disks: 2, Here: here(c, d, e), Offline: []inventory.OfflineDisk{{Disk: 7}}}, state: rowChecked, text: "every drive"},
		"a server, one is away":   {mod: server, has: inventory.Drives{Disks: 2, Here: here(c, d), Offline: []inventory.OfflineDisk{{Disk: 7}}}, state: rowLook, text: `missing on the new VM: E: "Logs" (500.0 GiB). Disk 7` + online},
		"a disk without a volume": {disks: append(winDisks(), inventory.Disk{Name: "PhysicalDrive3"}), has: inventory.Drives{Disks: 4, Here: here(c, d, e), Offline: []inventory.OfflineDisk{{Disk: 3, Size: 100 * gib}}}, state: rowLook, text: `disk 3 (100.0 GiB)` + online},
		"with a mark in its name": {disks: []inventory.Disk{{Holds: []inventory.DiskVolume{c, vol("D:", `The "old" one`, gib)}}}, has: inventory.Drives{Disks: 1, Here: here(c, vol("D:", `The "old" one`, gib))}, state: rowChecked, text: `there: C:, D: "The 'old' one"`},
		"renamed and larger":      {has: inventory.Drives{Disks: 3, Here: here(c, vol("D:", "New data", 4096*gib), e)}, state: rowChecked, text: `every drive of the old machine is there`},
		"more than one report":    {has: inventory.Drives{Disks: 3, Here: here(c, d, vol("F:", "", gib), vol("G:", "", gib), vol("H:", "", gib), vol("I:", "", gib)), More: 7}, state: rowChecked, text: `its system sees all 3 disks of the new VM, with these drives: C:, D: "Data", F:, G:, H: +8`},
		"a cluster": {mod: func(n *Node, j *Job) {
			j.GuestRoles = &GuestRoles{At: time.Now(), Roles: []inventory.Role{{Kind: inventory.RoleCluster}}}
		}, has: inventory.Drives{Disks: 3, Here: here(c, d), Offline: []inventory.OfflineDisk{{Disk: 2}}}, state: rowUnknown, text: `missing on the new VM: E: "Logs" (500.0 GiB). Another machine of its cluster can have what is missing here`},
		"hidden by IDE": {disks: append(winDisks(), inventory.Disk{Name: "PhysicalDrive3", Holds: []inventory.DiskVolume{vol("F:", "", gib)}}), mod: func(n *Node, j *Job) { j.IDEHidden = 1 },
			has: inventory.Drives{Disks: 3, Here: here(c, d, e)}, state: rowLook, text: "1 of its 4 disks are not visible to its system: the new VM runs on IDE"},
		"no longer hidden":     {disks: append(winDisks(), inventory.Disk{Name: "PhysicalDrive3"}), mod: func(n *Node, j *Job) { j.IDEHidden = 1 }, has: inventory.Drives{Disks: 4, Here: here(c, d, e)}, state: rowChecked, text: "every drive"},
		"one disk, one drive":  {disks: winDisks()[:1], has: inventory.Drives{Disks: 1, Here: here(c)}},
		"one disk, two drives": {disks: []inventory.Disk{{Name: "PhysicalDrive0", Holds: []inventory.DiskVolume{c, d}}}, has: inventory.Drives{Disks: 1, Here: here(c, d)}, state: rowChecked, text: `is there: C:, D: "Data"`},

		"Linux":                      {linux: true, has: inventory.Drives{Disks: 3, Here: on("/", "/boot", "/srv/rec", "/backup")}, state: rowChecked, text: "every drive of the old machine is there: /, /srv/rec, /backup"},
		"mounted when somebody asks": {linux: true, has: inventory.Drives{Disks: 3, Here: on("/", "/boot", "/srv/rec"), NotMounted: []inventory.NotMounted{{At: "/backup", Dev: "UUID=1", OnDemand: true}}}, state: rowChecked, text: "every drive"},
		"below an automounter":       {linux: true, has: inventory.Drives{Disks: 3, Here: on("/", "/boot", "/backup"), NotMounted: []inventory.NotMounted{{At: "/srv", OnDemand: true}}}, state: rowChecked, text: "every drive"},
		"its mount failed":           {linux: true, has: inventory.Drives{Disks: 3, Here: on("/", "/boot", "/backup"), NotMounted: []inventory.NotMounted{{At: "/srv/rec", Dev: "UUID=1"}}}, state: rowLook, text: `not mounted on the new VM: /srv/rec (2.0 TiB). Run "mount -a" there: it says why`},
		"its device is not there":    {linux: true, has: inventory.Drives{Disks: 3, Here: on("/", "/boot", "/backup"), NotMounted: []inventory.NotMounted{{At: "/srv/rec", Dev: "/dev/mapper/vg-rec", Gone: true}}}, state: rowLook, text: `not mounted on the new VM: /srv/rec (2.0 TiB). /etc/fstab there names what the new VM does not have: /dev/mapper/vg-rec. Run "lsblk" there: it shows the disks that it has`},
		"by hand": {linux: true, mod: func(n *Node, j *Job) {
			n.Machine.ByHand = []inventory.ByHand{{What: "app.service (java)"}, {What: "file system /srv/rec (/dev/sdb)", Fix: "a line in /etc/fstab"}}
		}, has: inventory.Drives{Disks: 3, Here: on("/", "/boot", "/backup")}, state: rowLook, text: `not mounted on the new VM: /srv/rec (2.0 TiB). Mounted by hand on the old machine: /srv/rec. Mount it again, and add it to /etc/fstab`},
		"not in its list":           {linux: true, has: inventory.Drives{Disks: 3, Here: on("/", "/boot", "/backup"), NotMounted: []inventory.NotMounted{{At: "/srv/r", OnDemand: true}, {At: "/srv", Dev: "UUID=1", OnDemand: true}}}, state: rowLook, text: `not mounted on the new VM: /srv/rec (2.0 TiB). Mount there what is missing`},
		"one of its disks":          {linux: true, has: inventory.Drives{Disks: 2, Here: on("/", "/boot", "/srv/rec", "/backup")}, state: rowLook, text: `its system sees 2 of 3 disks of the new VM. Look on the platform whether a disk of the new VM is missing`},
		"what it starts from":       {linux: true, disks: linuxDisks()[:1], has: inventory.Drives{Disks: 1, Here: on("/", "/boot")}},
		"what it starts from fails": {linux: true, disks: linuxDisks()[:1], has: inventory.Drives{Disks: 1, Here: on("/"), NotMounted: []inventory.NotMounted{{At: "/boot", Dev: "UUID=1"}}}, state: rowLook, text: "not mounted on the new VM: /boot (1.0 GiB). "},

		"read from outside":         {reader: true, has: inventory.Drives{Disks: 3, Here: here(vol("", "Recovery", gib), c, d, e)}, state: rowChecked, text: `its system sees all 3 disks of the new VM, with these drives: C:, D: "Data", E: "Logs"`},
		"read from outside, fewer":  {reader: true, has: inventory.Drives{Disks: 2, Here: here(c, d)}, state: rowLook, text: `its system sees 2 of 3 disks of the new VM. Look on`},
		"read from outside, pool":   {reader: true, has: inventory.Drives{Disks: 1, Pooled: true, Here: here(c, d)}, state: rowUnknown, text: `its system has these drives: C:, D: "Data". Whether it sees every disk is not known`},
		"read from outside, server": {reader: true, mod: server, has: inventory.Drives{Disks: 9, Here: here(c, d), Offline: []inventory.OfflineDisk{{Disk: 7}}}, state: rowUnknown, text: `its system has these drives: C:, D: "Data". Whether`},
		"read from outside, off":    {reader: true, has: inventory.Drives{Disks: 3, Here: here(c, d), Offline: []inventory.OfflineDisk{{Disk: 2, Size: 500 * gib}}}, state: rowLook, text: `disk 2 (500.0 GiB)` + online},
		"read from outside, locked": {reader: true, has: inventory.Drives{Disks: 3, Here: here(c, d), Locked: []string{"E:"}}, state: rowLook, text: `locked by BitLocker on the new VM: E:. Unlock there`},
		"read from outside, single": {reader: true, disks: winDisks()[:1], has: inventory.Drives{Disks: 1, Here: here(c, d)}},
		"Linux from outside":        {reader: true, linux: true, has: inventory.Drives{Disks: 3, Here: on("/", "/boot", "/srv/rec"), NotMounted: []inventory.NotMounted{{At: "/old", Dev: "LABEL=old", Gone: true}, {At: "/usb", OnDemand: true}}}, state: rowChecked, text: "its system sees all 3 disks of the new VM, with these drives: /, /srv/rec"},
		"Linux from outside, fails": {reader: true, linux: true, has: inventory.Drives{Disks: 3, Here: on("/", "/boot", "/srv/rec"), NotMounted: []inventory.NotMounted{{At: "/backup", Dev: "UUID=1"}}}, state: rowUnknown, text: "its system sees all 3 disks of the new VM, with these drives: /, /srv/rec. In /etc/fstab there, but not mounted: /backup"},
		"Linux of another kind":     {reader: true, linux: true, has: inventory.Drives{Disks: 3}, state: rowChecked, text: "its system sees all 3 disks of the new VM"},
		"Linux that says nothing":   {reader: true, linux: true, state: rowUnknown, text: "hcimig has not looked inside the system"},
		"Linux from outside, fewer": {reader: true, linux: true, has: inventory.Drives{Disks: 2, Here: on("/", "/boot")}, state: rowLook, text: "its system sees 2 of 3 disks of the new VM. "},
	} {
		t.Run(name, func(t *testing.T) {
			os, disks := "Windows Server 2019 Standard", x.disks
			if x.linux {
				os = "AlmaLinux 9.5"
			}
			if disks == nil {
				if disks = winDisks(); x.linux {
					disks = linuxDisks()
				}
			}
			r, j := drivesRig(t, os, !x.reader, disks, x.mod)
			again := hearDrives(r.m, j, drivesLate, &x.has)
			row := j.Check.row(rowDisks)
			if x.text == "" {
				if row != nil || again != 0 {
					t.Fatalf("a row that says nothing: %+v, again %s", row, again)
				}
				return
			}
			rowIs(t, j, rowDisks, x.state, x.text)
			if want := map[string]time.Duration{rowLook: openAgainLate}[x.state]; again != want {
				t.Errorf("asked again after %s, want %s", again, want)
			}
			if want := map[string]string{rowLook: checkLook}[x.state]; j.Check.State != firstOf(want, checkOK) || j.Check.WaitsDrives != "" {
				t.Errorf("the check says %+v", j.Check)
			}
			if hidden := name == "hidden by IDE"; (j.IDEHidden > 0) != hidden || strings.Contains(j.Detail, "not visible") != hidden {
				t.Errorf("%d disks are hidden, %q", j.IDEHidden, j.Detail)
			}
			if len(row.Text) > 260 {
				t.Errorf("%d characters: %s", len(row.Text), row.Text)
			}
		})
	}
}

// What the source had is known from its agent, and only of the disks that the new VM has.
func TestWhichDrivesTheNewVMIsToHave(t *testing.T) {
	spanned := vol("G:", "Both", 900*gib)
	for name, x := range map[string]struct {
		os     string
		mod    func(n *Node, j *Job)
		want   string
		pooled bool
	}{
		"all":            {"Windows Server 2019", nil, "C: D: E:", false},
		"one left out":   {"Windows Server 2019", func(n *Node, j *Job) { j.Disks = []string{"PhysicalDrive0", "PhysicalDrive1"} }, "C: D:", false},
		"new and empty":  {"Windows Server 2019", func(n *Node, j *Job) { j.EmptyDisks = []string{"PhysicalDrive2"} }, "C: D: E:", false},
		"across two":     {"Windows Server 2019", func(n *Node, j *Job) { across(n, spanned) }, "C: D: G: E:", false},
		"half left out":  {"Windows Server 2019", func(n *Node, j *Job) { across(n, spanned); j.Disks = []string{"PhysicalDrive0", "PhysicalDrive1"} }, "C: D:", false},
		"an older agent": {"Windows Server 2019", func(n *Node, j *Job) { n.Machine.Disks = []inventory.Disk{{Name: "PhysicalDrive0"}} }, "", false},
		"no agent":       {"Windows Server 2019", func(n *Node, j *Job) { n.Machine.Platform = "vmware" }, "", false},
		"boot image":     {"Windows Server 2019", func(n *Node, j *Job) { n.Machine.BootImage = true }, "", false},
		"not formatted":  {"Windows Server 2019", func(n *Node, j *Job) { n.Machine.Disks[2].Holds = []inventory.DiskVolume{{At: "E:"}} }, "C: D:", false},
		"a pool": {"Windows Server 2019", func(n *Node, j *Job) {
			n.Machine.Disks[2].NotEmpty = &inventory.Need{Why: inventory.NeedJoined, Who: "Storage Spaces"}
		}, "C: D: E:", true},
		"joined by another": {"Debian 12", func(n *Node, j *Job) {
			n.Machine.Disks[2].NotEmpty = &inventory.Need{Why: inventory.NeedJoined, Who: "LVM"}
		}, "C: D: E:", false},
		"a pool that is left out": {"Windows Server 2019", func(n *Node, j *Job) {
			j.Disks = []string{"PhysicalDrive0", "PhysicalDrive1"}
			n.Machine.Disks[2].NotEmpty = &inventory.Need{Why: inventory.NeedJoined, Who: "Storage Spaces"}
		}, "C: D:", false},
		"on USB, not chosen": {"Windows Server 2019", func(n *Node, j *Job) {
			n.Machine.USBDisks = []inventory.Disk{{Name: "PhysicalDrive3", Bus: "usb", Holds: []inventory.DiskVolume{vol("U:", "", gib)}}}
		}, "C: D: E:", false},
		"on USB, chosen": {"Windows Server 2019", func(n *Node, j *Job) {
			n.Machine.USBDisks = []inventory.Disk{{Name: "PhysicalDrive3", Bus: "usb", Holds: []inventory.DiskVolume{vol("U:", "", gib)}}}
			j.Disks = []string{"PhysicalDrive0", "PhysicalDrive3"}
		}, "C: U:", false},
		"names of today": {"Windows Server 2019", func(n *Node, j *Job) {
			j.Disks, j.DiskPlaces = []string{"PhysicalDrive0", "PhysicalDrive1"}, map[string]string{"PhysicalDrive1": "slot-2"}
			n.Machine.Disks[1].Place, n.Machine.Disks[2].Place = "slot-1", "slot-2"
		}, "C: E:", false},
		"plain": {"Windows Server 2019", func(n *Node, j *Job) {
			plainOf(n, "vol-d", "PhysicalDrive1", "PhysicalDrive2")
			j.Plain = true
		}, "C: D: E:", false},
		"plain, one set left out": {"Windows Server 2019", func(n *Node, j *Job) {
			plainOf(n, "vol-d", "PhysicalDrive1")
			j.Plain, j.Disks = true, []string{"PhysicalDrive0", "PhysicalDrive2"}
		}, "C: E:", false},
		"plain, one of two sets on a disk left out": {"Windows Server 2019", func(n *Node, j *Job) {
			plainOf(n, "vol-d", "PhysicalDrive1", "PhysicalDrive2")
			n.Machine.Plain.Disks = append(n.Machine.Plain.Disks, inventory.Disk{Name: "vol-e", Plain: &inventory.PlainDisk{Kind: "winvol", Dev: "volume-e", Under: []string{"PhysicalDrive2"}}})
			j.Plain, j.Disks = true, []string{"PhysicalDrive0", "vol-d"}
		}, "C: D:", false},
		"what a program mounts": {"Debian 12", func(n *Node, j *Job) {
			n.Machine.Disks = linuxDisks()
			n.Machine.Disks[2].Holds = []inventory.DiskVolume{vol("/media/somebody/Data", "", gib), vol("/var/lib/docker", "", gib)}
		}, "/ /boot /srv/rec /var/lib/docker", false},
	} {
		r := newCheckRig(t)
		n := r.source("src-a", "192.0.2.60", false, x.os)
		n.Machine.Disks = winDisks()
		j := &Job{ID: "a", SourceNode: "src-a"}
		if x.mod != nil {
			x.mod(n, j)
		}
		got := r.m.drivesBefore(j, n)
		var l []string
		for _, v := range got.Had {
			l = append(l, v.At)
			if v.Used != 0 || v.Size == 0 {
				t.Errorf("%s: %+v", name, v)
			}
		}
		if s := strings.Join(l, " "); s != x.want || got.Pooled != x.pooled {
			t.Errorf("%s: %q, pooled %v; want %q, %v", name, s, got.Pooled, x.want, x.pooled)
		}
	}
}

// across: a volume that lies on the second and the third disk.
func across(n *Node, v inventory.DiskVolume) {
	n.Machine.Disks[1].Holds = append(n.Machine.Disks[1].Holds, v)
	n.Machine.Disks[2].Holds = append([]inventory.DiskVolume{v}, n.Machine.Disks[2].Holds...)
}

// plainOf: a volume of these dynamic disks can be a plain disk of its own.
func plainOf(n *Node, name string, under ...string) {
	p := &inventory.PlainPlan{Changes: []inventory.PlainChange{{Set: name, Disk: name}}, Dropped: under}
	for _, d := range n.Machine.Disks {
		if d.Holds = nil; !contains(under, d.Name) {
			p.Disks = append(p.Disks, d)
		}
	}
	p.Disks = append(p.Disks, inventory.Disk{Name: name, Plain: &inventory.PlainDisk{Kind: "winvol", Dev: "volume-d", Under: under}})
	n.Machine.Plain = p
}

// A drive that comes a little later is waited for, and the machine is not called checked
// meanwhile. One that stays away is told; once it is there the finding goes by itself, and
// what somebody does with the drive after that is their own doing.
func TestADriveIsWaitedForAndComesBack(t *testing.T) {
	c, d, e := vol("C:", "", 120*gib), vol("D:", "Data", 2048*gib), vol("E:", "Logs", 500*gib)
	less := &inventory.Drives{Disks: 3, Here: here(c, d), Offline: []inventory.OfflineDisk{{Disk: 2, Size: 500 * gib}}}
	all := &inventory.Drives{Disks: 3, Here: here(c, d, e)}
	r, j := drivesRig(t, "Windows Server 2019 Standard", true, winDisks(), nil)
	r.listen()
	if again := hearDrives(r.m, j, time.Minute, less); again != openAgain {
		t.Errorf("a drive that is not there yet: asked again after %s", again)
	}
	const yet = `missing on the new VM: E: "Logs" (500.0 GiB). hcimig looks again`
	rowIs(t, j, rowDisks, rowUnknown, yet)
	if j.Check.State != checkPending || j.Check.Why != yet || r.told("a") != "" {
		t.Fatalf("the machine is called %s (%s), told %q", j.Check.State, j.Check.Why, r.told("a"))
	}
	r.m.drivesTick(j, j.newFrom().Add(9*time.Minute)) // it was heard a moment ago
	if j.Check.State != checkPending {
		t.Fatalf("decided too soon: %+v", j.Check)
	}
	if again := hearDrives(r.m, j, 6*time.Minute, less); again != openAgainLate || j.Check.State != checkLook || r.told("a") != "check.look" {
		t.Fatalf("after five minutes: again %s, %s, told %q", again, j.Check.State, r.told("a"))
	}
	if hearDrives(r.m, j, 7*time.Minute, less); r.told("a") != "check.look" {
		t.Errorf("told twice: %q", r.told("a"))
	}
	if again := hearDrives(r.m, j, 30*time.Minute, all); again != 0 || j.Check.State != checkOK || logCount(j, "every drive of the old machine is there") != 1 {
		t.Fatalf("somebody brought it online: again %s, %+v, %v", again, j.Check, j.Log)
	}
	if again := hearDrives(r.m, j, 40*time.Minute, less); again != 0 || j.Check.State != checkOK {
		t.Errorf("taken away since: again %s, %s", again, j.Check.State)
	}
}

// A disk in the new system does not answer: that is waited for, though not for ever, and
// nothing is said of what is not known.
func TestADiskThatDoesNotAnswer(t *testing.T) {
	r, j := drivesRig(t, "Windows Server 2019 Standard", true, winDisks(), nil)
	was := *j.Check.row(rowDisks)
	for _, x := range []struct{ after, again time.Duration }{{time.Minute, openAgain}, {drivesLate, 0}} {
		again := hearDrives(r.m, j, x.after, &inventory.Drives{Asked: true})
		if row := *j.Check.row(rowDisks); again != x.again || j.lookOpen() != (again > 0) || row != was {
			t.Errorf("after %s: again %s, %+v", x.after, again, row)
		}
	}
}

// Its word can come when the check is over, because its system was cut off so long: the
// check goes on. And a person's word ends the waiting.
func TestADriveThatIsMissingLate(t *testing.T) {
	less := &inventory.Drives{Disks: 3, Here: here(vol("C:", "", 120*gib))}
	r, j := drivesRig(t, "Windows Server 2019 Standard", true, winDisks(), nil)
	j.Check.Closed, j.Check.Told, j.Check.Looks, j.Check.Waits = true, checkOK, len(answerAt), "its system is up, but port 445 does not answer yet"
	delete(r.m.checkOpen, j.ID)
	hearDrives(r.m, j, time.Minute, less)
	if !j.drivesOpen() || j.Check.Closed || !r.m.checkOpen[j.ID] || j.Check.waits() != j.Check.WaitsDrives {
		t.Fatalf("%+v", j.Check)
	}
	r.m.checkTick()
	if j.Check.Closed {
		t.Error("the check ends while a drive is waited for")
	}
	j.Check.takeWord("", time.Now())
	if r.m.checkJudge(j, time.Now()); j.drivesOpen() || j.Check.State != checkOK {
		t.Errorf("after a person's word: %+v", j.Check)
	}
	hearDrives(r.m, j, 2*time.Minute, less)
	old := time.Now().Add(-20 * time.Minute) // it said that so long ago, and nothing since
	j.Check.Since, j.NewLook.FirstAt, j.NewDrives.SaidAt = old, &old, &old
	r.m.checkTick()
	rowIs(t, j, rowDisks, rowLook, "missing on the new VM: ")
	if j.drivesOpen() || j.Check.State != checkLook {
		t.Errorf("found after the word: %+v", j.Check)
	}

	// The new VM is started anew: what its system said before is over.
	r.m.lookBegin(j, time.Now())
	if n := j.NewDrives; n.Now != nil || n.SaidAt != nil || len(n.Had) != 3 || j.drivesOpen() {
		t.Errorf("%+v", n)
	}
}

// Of a machine that was read from outside, and has one disk, there is a row when something
// was found; put right, it says what is there.
func TestALockedDriveOfOneDiskIsOpened(t *testing.T) {
	c, d := vol("C:", "", 120*gib), vol("D:", "Data", 2048*gib)
	r, j := drivesRig(t, "Windows Server 2019 Standard", false, winDisks()[:1], nil)
	hearDrives(r.m, j, drivesLate, &inventory.Drives{Disks: 1, Here: here(c), Locked: []string{"D:"}})
	rowIs(t, j, rowDisks, rowLook, "locked by BitLocker on the new VM: D:. ")
	hearDrives(r.m, j, 6*time.Minute, &inventory.Drives{Disks: 1, Here: here(c, d)})
	if rowIs(t, j, rowDisks, rowChecked, `its system has these drives: C:, D: "Data"`); strings.Contains(j.Check.row(rowDisks).Text, "not known") {
		t.Error("whether its one disk is seen is known")
	}
}

// Of a machine with one disk the report says nothing where the check has nothing to say.
func TestTheReportOfAMachineWithOneDisk(t *testing.T) {
	for n, want := range map[int]string{1: "", 2: reportWords["en"]["p.up.norow"]} {
		r, j := drivesRig(t, "Windows Server 2019 Standard", true, winDisks()[:n], nil)
		var rows []CheckRow
		for _, x := range j.Check.Rows {
			if x.Key != rowDisks {
				rows = append(rows, x)
			}
		}
		j.Check.Rows = rows
		rm, got := r.m.reportOf(j), ""
		rm.Done, rm.TrailRead = true, true
		for _, g := range (reportCtx{w: reportWords["en"], z: time.UTC}).checks(rm) {
			for _, row := range g.Rows {
				if row.Key == rowDisks {
					got = row.Ev
				}
			}
		}
		if got != want {
			t.Errorf("%d disks: %q", n, got)
		}
		r.m.mu.Unlock()
		slim, all := r.m.view(stateOpts{slim: true}), r.m.view(stateOpts{})
		r.m.mu.Lock()
		if strings.Contains(string(slim), `"new_drives"`) || !strings.Contains(string(all), `"new_drives"`) {
			t.Error("the drives of each machine are in the list of all, or nowhere")
		}
	}
}

// The program in the new system fell silent: what it said last decides. And what is kept of
// it all is there after a restart of the manager.
func TestADriveOfASilentSystem(t *testing.T) {
	less := &inventory.Drives{Disks: 3, Here: here(vol("C:", "", 120*gib))}
	r, j := drivesRig(t, "Windows Server 2019 Standard", true, winDisks(), nil)
	hearDrives(r.m, j, time.Minute, less)
	r.m.drivesTick(j, j.newFrom().Add(12*time.Minute))
	rowIs(t, j, rowDisks, rowLook, `missing on the new VM: D: "Data" (2.0 TiB), E: "Logs" (500.0 GiB). `)
	if j.drivesOpen() || j.Check.State != checkLook {
		t.Errorf("%+v", j.Check)
	}

	// Taken away on purpose: a word settles it, and it is not asked for again.
	j.Check.Settled = []PointMark{{Key: rowDisks}}
	if again := hearDrives(r.m, j, 20*time.Minute, less); again != 0 {
		t.Errorf("a settled finding is asked for again after %s", again)
	}
	r.m.checkJudge(j, time.Now())
	if j.Check.State != checkOK {
		t.Errorf("settled, and the check says %s", j.Check.State)
	}

	// The program of an older boot image says nothing of it, and the row stays as it was.
	r2, j2 := drivesRig2(t, r)
	if again := hearDrives(r2, j2, 6*time.Minute, nil); again != 0 {
		t.Errorf("an older program: asked again after %s", again)
	}
	rowIs(t, j2, rowDisks, rowUnknown, "hcimig has not looked inside the system")

	// What was kept is there again after a restart of the manager, and in the API.
	b, _ := json.Marshal(j)
	var back Job
	if err := json.Unmarshal(b, &back); err != nil || back.NewDrives == nil || len(back.NewDrives.Had) != 3 || back.NewDrives.Now.Disks != 3 || !strings.Contains(string(b), `"new_drives":{"of":3,"had":[{"at":"C:","size":`) {
		t.Errorf("%v %+v", err, back.NewDrives)
	}
}

// drivesRig2: one more machine of the same manager.
func drivesRig2(t *testing.T, r *checkRig) (*Manager, *Job) {
	src := r.source("src-b", "192.0.2.61", false, "Windows Server 2019 Standard")
	src.Machine.Disks = winDisks()
	return r.m, r.cut(t, "b", lookPlaced, func(j *Job) {
		j.SourceAfter, j.Tools, j.ToolsKey = "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		j.Spec.DiskMB = make([]int64, 3)
		r.m.lookBefore(j)
	})
}

// A report comes from a system that anybody can have changed: what it says is made short.
func TestAReportOfDrivesIsMadeShort(t *testing.T) {
	in := &inventory.Drives{Disks: 2}
	for i := 0; i < 2*drivesMost; i++ {
		in.Offline = append(in.Offline, inventory.OfflineDisk{Disk: i})
		in.Here = append(in.Here, vol(strings.Repeat("x", 9000), "a\nb\x1b[31m", 1))
		in.Locked = append(in.Locked, "E:\x00")
		in.NotMounted = append(in.NotMounted, inventory.NotMounted{At: "/a\r\n", Dev: strings.Repeat("y", 9000)})
	}
	d := cleanDrives(in)
	if len(d.Offline) != drivesMost || len(d.Here) != drivesMost || len(d.Locked) != drivesMost || len(d.NotMounted) != drivesMost {
		t.Errorf("%d %d %d %d", len(d.Offline), len(d.Here), len(d.Locked), len(d.NotMounted))
	}
	if v := d.Here[0]; len(v.At) != 300 || v.Label != "ab[31m" || v.Used != 0 || d.Locked[0] != "E:" || d.NotMounted[0].At != "/a" || len(d.NotMounted[0].Dev) != 300 {
		t.Errorf("%+v %q %+v", v.Label, d.Locked[0], d.NotMounted[0].At)
	}
}
