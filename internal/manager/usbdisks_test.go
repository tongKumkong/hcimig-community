package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// usbSource is a machine whose reader tells a disk on USB, sdb, from its own.
func usbSource(t *testing.T, m *Manager, shares ...string) *Node {
	t.Helper()
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "files1", Version: "test", Machine: usbMachine(shares...)}, "192.0.2.20")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func usbMachine(shares ...string) *inventory.Machine {
	return &inventory.Machine{Hostname: "files1", Platform: "linux", OS: "Example Linux 9", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
		NICs:     []inventory.NIC{{Name: "eth0", MAC: "52:54:00:00:00:01"}},
		Disks:    []inventory.Disk{{Name: "sda", Size: 8 << 30, Place: "own1", Boot: true, Bootable: true}, {Name: "sdc", Size: 3 << 30, Place: "own2", Index: 1}},
		USBDisks: []inventory.Disk{{Name: "sdb", Size: 2 << 40, Place: "usb1", Bus: "usb", Index: 1, Shares: shares}}}
}

// inOrder: the disks of a machine as a migration sees them, those that it leaves
// out behind a bar.
func inOrder(mc *inventory.Machine) string {
	s := ""
	for _, d := range mc.Disks {
		s += fmt.Sprintf("%s %d, ", d.Name, d.Size>>30)
	}
	s += "|"
	for _, d := range mc.USBDisks {
		s += fmt.Sprintf(" %s %d", d.Name, d.Size>>30)
	}
	return s
}

func said(j *Job, words string) (lines []string) {
	for _, l := range j.Log {
		if strings.Contains(l, words) {
			lines = append(lines, l)
		}
	}
	return lines
}

// "All disks" are all but those on USB: they hold somebody's backup, or are
// carried about. A person can choose one, and what is left out is said where
// people work with it.
func TestAMigrationCopiesADiskOnUSBOnlyWhenItIsChosen(t *testing.T) {
	const own, all = "8192 3072", "8192 2097152 3072" // MiB
	for _, c := range []struct {
		disks  []string
		shares []string
		mb     string
		left   string // the places it keeps of disks that it leaves out
		says   string
	}{
		{nil, nil, own, "map[sdb:usb1]", "on USB and not chosen, so not copied: sdb (2.0 TiB)"},
		{nil, []string{"Scan"}, own, "map[sdb:usb1]", `preflight: disk sdb (2.0 TiB, on USB) is not copied, and the shared folder "Scan" is on it. Move the folder to a disk that is copied, or connect this disk to the new VM`},
		{nil, []string{"Scan", "Old jobs"}, own, "map[sdb:usb1]", `preflight: disk sdb (2.0 TiB, on USB) is not copied, and 2 shared folders are on it: Scan, Old jobs. Move them to a disk that is copied, or connect this disk to the new VM`},
		{[]string{"sda", "sdb", "sdc"}, []string{"Scan"}, all, "map[]", ""},
		{[]string{"sdc", "sda", "SDB"}, []string{"Scan"}, all, "map[]", ""},
	} {
		m, _ := testManager(t)
		j, err := m.CreateJob(&Job{SourceNode: usbSource(t, m, c.shares...).ID, Disks: c.disks})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Trim(fmt.Sprint(j.Spec.DiskMB), "[]"); got != c.mb || fmt.Sprint(j.LeftPlaces) != c.left || len(j.DisksLeft) != 0 {
			t.Errorf("%v: the new VM gets %s MiB, want %s; left %v, want %s; %v", c.disks, got, c.mb, j.LeftPlaces, c.left, j.DisksLeft)
		}
		if l := said(j, "on USB"); (c.says == "") != (len(l) == 0) || len(l) > 1 || len(l) == 1 && !strings.HasSuffix(l[0], " "+c.says) {
			t.Errorf("%v with %v shared: the record says %q, want %q", c.disks, c.shares, l, c.says)
		}
	}
	m, _ := testManager(t)
	if _, err := m.CreateJob(&Job{SourceNode: usbSource(t, m).ID, Disks: []string{"sda", "sdd"}}); err == nil || !strings.Contains(err.Error(), `asked for "sdd"; the source has "sda" (8.0 GiB), "sdc" (3.0 GiB), "sdb" (2.0 TiB)`) {
		t.Errorf("a disk that is not there: %v", err)
	}
}

// The same with software RAID that becomes plain disks: the disk on USB is one of
// the disks to choose from there, too, and a restart that gives its name to another
// changes nothing.
func TestADiskOnUSBBesideSoftwareRAID(t *testing.T) {
	machine := func(own, usb string) *inventory.Machine {
		mc := usbMachine("Scan")
		mc.Disks[0].Name, mc.USBDisks[0].Name = own, usb
		mc.Plain = &inventory.PlainPlan{Disks: []inventory.Disk{mc.Disks[0], {Index: 1, Name: "md0", Size: 1 << 30, Plain: &inventory.PlainDisk{Kind: "md", Dev: "/dev/md0", ID: "a"}}}, USBDisks: mc.USBDisks,
			Changes: []inventory.PlainChange{{Set: "md RAID set md0 (raid1)", Disk: "md0", Size: 1 << 30, From: []string{"sdc1", "sdc2"}}}, Dropped: []string{"sdc"}}
		return mc
	}
	for _, c := range []struct {
		disks []string
		asIs  bool
		mb    string
		says  string
	}{
		{nil, false, "8192 1024", `preflight: disk sdb (2.0 TiB, on USB) is not copied, and the shared folder "Scan" is on it. Move the folder to a disk that is copied, or connect this disk to the new VM`},
		{[]string{"sda", "md0"}, false, "8192 1024", `preflight: disk sdb (2.0 TiB, on USB) is not copied, and the shared folder "Scan" is on it. Move the folder to a disk that is copied, or connect this disk to the new VM`},
		{[]string{"sda", "sdb", "md0"}, false, "8192 2097152 1024", ""},
		{[]string{"sda", "sdb", "sdc"}, true, "8192 2097152 3072", ""},
		{[]string{"sda", "sdb"}, false, "8192 2097152", ""},
	} {
		m, _ := testManager(t)
		n, err := m.register(&RegisterReq{Kind: "agent", Name: "files1", Version: "test", Machine: machine("sda", "sdb")}, "192.0.2.20")
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: c.disks, RaidAsIs: c.asIs})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Trim(fmt.Sprint(j.Spec.DiskMB), "[]"); got != c.mb || j.Plain == c.asIs {
			t.Errorf("%v: the new VM gets %s MiB, want %s; plain %v", c.disks, got, c.mb, j.Plain)
		}
		if l := said(j, "on USB"); (c.says == "") != (len(l) == 0) || len(l) > 1 || len(l) == 1 && !strings.HasSuffix(l[0], " "+c.says) {
			t.Errorf("%v: the record says %q, want %q", c.disks, l, c.says)
		}
		// Of a set that is not copied at all, nothing is said to become of it.
		if l := said(j, "software RAID"); len(l) == 0 != (len(j.Disks) == 2 && j.Disks[1] == "sdb") {
			t.Errorf("%v: of its RAID set the record says %q", c.disks, l)
		}
		if now, then := inOrder(jobMachine(j, machine("sdb", "sda"))), inOrder(jobMachine(j, machine("sda", "sdb"))); now != then {
			t.Errorf("%v: after a restart it has %s, before %s", c.disks, now, then)
		}
	}
}

// What is reckoned from a machine's disks counts one on USB that its migration
// copies, and no other.
func TestADiskOnUSBCountsWhenItIsCopied(t *testing.T) {
	for _, c := range []struct {
		disks []string
		want  string
	}{
		{nil, "0, 256 blocks, []"},
		{[]string{"sda", "PhysicalDrive1"}, "4398046511104, 4194 blocks, [PhysicalDrive1 (BitLocker, partition 1)]"},
	} {
		m, j, src, _ := retryRig(t)
		m.mu.Lock()
		own := m.jobRow(j, m.rowContext()).DiskBytes
		src.Machine.Platform = "windows"
		src.Machine.USBDisks = []inventory.Disk{{Index: 1, Name: "PhysicalDrive1", Size: 4 << 40, Bus: "usb", Encrypted: "BitLocker, partition 1"}}
		j.Disks = c.disks
		got := fmt.Sprintf("%d, %d blocks, ", m.jobRow(j, m.rowContext()).DiskBytes-own, recordSample(j, src))
		err := m.startPass(j, true)
		got += fmt.Sprint(j.BitLockerAgent)
		m.mu.Unlock()
		if err != nil || got != c.want {
			t.Errorf("%v: %s, want %s; %v", c.disks, got, c.want, err)
		}
	}
}

// A migration that was set up while the agent still called such a disk one of the
// machine's goes on with it, and with its names: the new VM has a disk for it.
func TestAMigrationKeepsTheDiskOnUSBItWasSetUpWith(t *testing.T) {
	old := func() *inventory.Machine {
		mc := usbMachine()
		usb := mc.USBDisks[0]
		usb.Bus = "scsi"
		mc.Disks, mc.USBDisks = []inventory.Disk{mc.Disks[0], usb, mc.Disks[1]}, nil
		return mc
	}
	for _, how := range []string{"enrolled again", "a fresh inventory", "none of its places was known"} {
		m, _ := testManager(t)
		was := old()
		if how == "none of its places was known" {
			for i := range was.Disks {
				was.Disks[i].Place = ""
			}
		}
		n, err := m.register(&RegisterReq{Kind: "agent", Name: "files1", Version: "old", Machine: was}, "192.0.2.20")
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID})
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if how == "a fresh inventory" {
				m.noteMachine(n.ID, n.Secret, usbMachine("Scan"))
			} else if _, err := m.register(&RegisterReq{Kind: "agent", Name: "files1", ID: n.ID, Secret: n.Secret, Version: "test", Machine: usbMachine("Scan"), Up: 7200}, "192.0.2.20"); err != nil {
				t.Fatal(err)
			}
		}
		if got := fmt.Sprint(j.Disks, j.DiskPlaces, j.LeftPlaces); got != "[sda sdb sdc] map[sda:own1 sdb:usb1 sdc:own2] map[]" {
			t.Errorf("%s: it copies %s", how, got)
		}
		if l := said(j, "on USB"); len(l) != 1 || !strings.Contains(l[0], "this migration goes on copying sdb (2.0 TiB), as it was set up. A migration that is set up now leaves a disk on USB out unless somebody chooses it") {
			t.Errorf("%s: the record says %q", how, l)
		}
		if l := said(j, "changed inventory"); len(l) != 0 {
			t.Errorf("%s: called a change of the source: %q", how, l)
		}
	}
	// One that leaves it out stays so, whatever its agent called it.
	for _, c := range []struct {
		was   *inventory.Machine
		disks []string
	}{{usbMachine(), nil}, {old(), []string{"sda", "sdc"}}} {
		m, _ := testManager(t)
		n, err := m.register(&RegisterReq{Kind: "agent", Name: "files1", Version: "old", Machine: c.was}, "192.0.2.20")
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: c.disks})
		if err != nil {
			t.Fatal(err)
		}
		m.noteMachine(n.ID, n.Secret, usbMachine("Scan"))
		if fmt.Sprint(j.Disks) != fmt.Sprint(c.disks) || len(said(j, "goes on copying")) != 0 {
			t.Errorf("set up with %v, it copies %v: %q", c.disks, j.Disks, j.Log)
		}
		m.mu.Lock()
		j.State = "done" // by a release that did not keep the disks of the cutover
		_, left := diskSplit(j, jobMachine(j, m.Nodes[n.ID].Machine))
		m.mu.Unlock()
		if len(left) != 1 || !left[0].USB {
			t.Errorf("set up with %v, its record leaves out %+v", c.disks, left)
		}
	}
}

// The backup disk comes and goes, and a restart of the source gives its name to
// another: a migration that leaves it out hears nothing of it, and its record pairs
// each name with its disk. So does that of one that copies it.
func TestADiskOnUSBIsNoChangeOfTheMachine(t *testing.T) {
	m, _ := testManager(t)
	n := usbSource(t, m, "Scan")
	j, err := m.CreateJob(&Job{SourceNode: n.ID})
	if err != nil {
		t.Fatal(err)
	}
	lines := len(j.Log)
	gone := usbMachine()
	gone.USBDisks, gone.Disks[1].Name = nil, "sdb"
	m.noteMachine(n.ID, n.Secret, gone)
	back := usbMachine("Scan")
	back.Disks[1].Name, back.USBDisks[0].Name = "sdb", "sdc"
	m.noteMachine(n.ID, n.Secret, back)
	if len(j.Log) != lines {
		t.Errorf("said: %q", j.Log[lines:])
	}
	copied, left := diskSplit(j, jobMachine(j, m.Nodes[n.ID].Machine))
	if got, want := fmt.Sprintf("%+v %+v", copied, left), fmt.Sprintf("%+v %+v", []HandoffDisk{{Name: "sda", Bytes: 8 << 30}, {Name: "sdc", Bytes: 3 << 30}}, []HandoffDisk{{Name: "sdb", Bytes: 2 << 40, USB: true, Shares: []string{"Scan"}}}); got != want {
		t.Errorf("the record: %s, want %s", got, want)
	}
	m, _ = testManager(t)
	n = usbSource(t, m)
	if j, err = m.CreateJob(&Job{SourceNode: n.ID, Disks: []string{"sda", "sdb", "sdc"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := inOrder(jobMachine(j, back)), "sda 8, sdb 2048, sdc 3, |"; got != want {
		t.Errorf("one that copies it has %s, want %s", got, want)
	}
}

// The hand-off record, its table and the report name the disk as it was when the
// final copy started, with what lies on it.
func TestTheRecordNamesADiskOnUSB(t *testing.T) {
	m, j, _, _ := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.Nodes[j.SourceNode]
	src.Machine.USBDisks = usbMachine("Scan").USBDisks
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	j.State = "done"
	src.Machine.USBDisks = nil // it was taken away with the old machine
	h := m.handoffOf(j)
	if len(h.LeftOut) != 1 || !h.LeftOut[0].USB || fmt.Sprint(h.LeftOut[0].Shares) != "[Scan]" || h.LeftOut[0].Later {
		t.Fatalf("left out: %+v", h.LeftOut)
	}
	if row := strings.Join(handoffCells(h), "|"); !strings.HasSuffix(row, "|sdb 2199023255552 usb") {
		t.Errorf("the table: %s", row)
	}
	r := m.reportOf(j)
	if got := diskRowsOf(r); !strings.HasSuffix(got, "; sdb, 2.0 TiB: On USB, not copied. Shared folders on it: Scan") {
		t.Errorf("the disks: %s", got)
	}
	for lang, want := range map[string][2]string{
		"en": {"On USB, not copied. Shared folders on it: Scan", "Shared folders of the old machine that the new VM lacks: Scan. They are on a disk on USB that was not copied (sdb, 2.0 TiB)."},
		"th": {"ต่อผ่าน USB ไม่ได้คัดลอก โฟลเดอร์ที่แชร์บนดิสก์นี้: Scan", "โฟลเดอร์ที่แชร์บนเครื่องเดิมแต่ไม่มีบน VM ใหม่: Scan"},
	} {
		page, err := renderReport([]*reportMachine{r}, lang, "v", time.Now(), reportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if !strings.Contains(string(page), w) {
				t.Errorf("the report (%s) does not say %q", lang, w)
			}
		}
	}
}

// Shared folders that the new VM lacks are open in the report, once for each machine
// whatever the number of disks, and in a list of machines in words that hold for all of
// them. A disk on USB with no shared folder leaves nothing to do.
func TestMissingSharesAreOpenInTheReport(t *testing.T) {
	disk := func(name string, shares ...string) HandoffDisk {
		return HandoffDisk{Name: name, Bytes: 2 << 40, USB: true, Shares: shares}
	}
	w := reportWords["en"]
	point := func(left ...HandoffDisk) *reportPoint {
		r := &reportMachine{Done: true, Handoff: &Handoff{LeftOut: left}}
		var p *reportPoint
		for _, x := range r.follow(w) {
			if x := x; x.Key == "usb" {
				if p != nil {
					t.Error("twice on one machine")
				}
				p = &x
			}
		}
		return p
	}
	if p := point(disk("sdb")); p != nil {
		t.Errorf("no shared folder on it, and open is %+v", p)
	}
	p := point(disk("sdb", "Scan", "HR"), disk("sdc"), disk("sdd", "Old"))
	if p == nil || p.note || p.said || !strings.Contains(p.T, "lacks: Scan, HR. They are on a disk on USB that was not copied (sdb, 2.0 TiB)") || !strings.Contains(p.T, "lacks: Old. They are on a disk on USB that was not copied (sdd, 2.0 TiB)") || strings.Contains(p.T, "sdc") {
		t.Fatalf("%+v", p)
	}
	title, sub := p.title(w)
	if title == p.Many {
		t.Error("it has no title of its own")
	}
	for _, name := range []string{"Scan", "HR", "Old", "sdb", "sdd"} {
		if strings.Contains(title+sub, name) {
			t.Errorf("in a list of machines: %q, %q", title, sub)
		}
	}
}

// A machine started again from the boot image is known by its own disks: a disk on
// USB is carried from one to the next.
func TestADiskOnUSBDoesNotTellAMachine(t *testing.T) {
	disk := func(place string, gb int64) inventory.Disk { return inventory.Disk{Place: place, Size: gb << 30} }
	one := &inventory.Machine{Disks: []inventory.Disk{disk("a", 10)}, USBDisks: []inventory.Disk{disk("u", 99)}}
	for _, c := range []struct {
		what string
		b    *inventory.Machine
		want bool
	}{
		{"another machine with the same disk on USB", &inventory.Machine{Disks: []inventory.Disk{disk("b", 10)}, USBDisks: one.USBDisks}, false},
		{"the same without it", &inventory.Machine{Disks: []inventory.Disk{disk("a", 10)}}, true},
	} {
		if got := sameDisks(one, c.b); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
	// An older image says nothing but the sizes, and counted it among the others.
	old := &inventory.Machine{Disks: []inventory.Disk{disk("", 10), disk("", 99)}}
	if !sameDisks(old, one) || sameDisks(old, &inventory.Machine{Disks: one.Disks}) {
		t.Error("a machine that an older image described is not known again by the sizes of its disks")
	}
}

// A physical machine that waits for its copy is listed with the disks on USB that
// are left alone.
func TestDisksOnUSBOfAPhysicalDestination(t *testing.T) {
	m, _ := testManager(t)
	n, err := m.register(&RegisterReq{Kind: "receiver", Name: "node7", MACs: []string{"52:54:00:00:00:77"}, DiskMB: []int64{1 << 10}, USBDisks: []transfer.DiskRef{{Name: "sdb", Size: 2 << 40}}}, "192.0.2.21")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if row := m.nodeRowOf(n); len(row.USBDisks) != 1 || row.USBDisks[0].Name != "sdb" || len(row.DiskMB) != 1 {
		t.Fatalf("listed as %+v", row)
	}
}
