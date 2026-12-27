package manager

import (
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// ideDriver is a platform whose IDE shows a system three disks (as HCI's).
type ideDriver struct{ got *dest.BootOptions }

func (ideDriver) Check(*dest.VMSpec) error                        { return nil }
func (ideDriver) Create(*dest.VMSpec) (*dest.VM, error)           { return &dest.VM{ID: "1"}, nil }
func (ideDriver) BootImage(*dest.VM, *dest.VMSpec) error          { return nil }
func (ideDriver) Manual() bool                                    { return false }
func (ideDriver) IDEDisks() int                                   { return 3 }
func (d ideDriver) BootDisk(_ *dest.VM, o dest.BootOptions) error { *d.got = o; return nil }

func disksSource(t *testing.T, m *Manager, name, bus string, disks int) *Node {
	t.Helper()
	var ds []inventory.Disk
	for i := 0; i < disks; i++ {
		ds = append(ds, inventory.Disk{Index: i, Name: "d" + string(rune('a'+i)), Size: 1 << 30, Bus: bus, Boot: i == 0, Bootable: i == 0})
	}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: name, Version: "test", Machine: &inventory.Machine{
		Hostname: name, OS: "CentOS 6.6", Platform: "linux", Firmware: "bios", CPUs: 2, MemoryMB: 2048, Disks: ds,
		NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:01:" + name[len(name)-2:]}}}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Seen on the lab (2026-12-06): a machine with four disks, left as it is,
// started on HCI's IDE with three of them and two RAID sets degraded, and
// the job said nothing. What is sure at set-up is refused there; what only
// the cutover knows is said at the cutover and in the report; a system
// that runs on VirtIO disks where it is keeps VirtIO.
func TestDisksThatIDEDoesNotShow(t *testing.T) {
	var got dest.BootOptions
	dest.Register("ide3-test", func(map[string]string) (dest.Driver, error) { return ideDriver{&got}, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["ide3"] = &Destination{Name: "ide3", Driver: "ide3-test"}
	m.mu.Unlock()

	scsi4 := disksSource(t, m, "db41", "scsi", 4)
	if _, err := m.CreateJob(&Job{SourceNode: scsi4.ID, Destination: "ide3", Params: map[string]string{"adapt": "off"}}); err == nil || !strings.Contains(err.Error(), "sees only 3") {
		t.Fatalf("four disks, left as it is, no VirtIO on the source: %v", err)
	}
	if _, err := m.CreateJob(&Job{SourceNode: scsi4.ID, Destination: "ide3", Params: map[string]string{"virtio": "off"}}); err == nil || !strings.Contains(err.Error(), "virtio=off") {
		t.Fatalf("four disks, asked to stay on IDE: %v", err)
	}
	// disk_bus=ide is the same wish in other words: refused here too, not
	// only when the destination is asked to make the VM.
	if _, err := m.CreateJob(&Job{SourceNode: scsi4.ID, Destination: "ide3", Params: map[string]string{"disk_bus": "ide"}}); err == nil || !strings.Contains(err.Error(), "disk_bus=ide") || !strings.Contains(err.Error(), "sees only 3") {
		t.Fatalf("four disks, asked for with IDE disks: %v", err)
	}
	adapted, err := m.CreateJob(&Job{SourceNode: scsi4.ID, Destination: "ide3"})
	if err != nil {
		t.Fatalf("four disks, adapted: %v", err)
	}
	// Nor may it be switched to "stay on IDE" afterwards.
	if err := m.Action(adapted.ID, "virtio", "off"); err == nil || !strings.Contains(err.Error(), "cannot be kept on IDE") {
		t.Fatalf("four disks, switched to IDE after set-up: %v", err)
	}
	scsi3 := disksSource(t, m, "db42", "scsi", 3)
	if _, err := m.CreateJob(&Job{SourceNode: scsi3.ID, Destination: "ide3", Params: map[string]string{"adapt": "off"}}); err != nil {
		t.Fatalf("three disks fit on IDE: %v", err)
	}
	vio4 := disksSource(t, m, "db43", "virtio", 4)
	asIs, err := m.CreateJob(&Job{SourceNode: vio4.ID, Destination: "ide3", Params: map[string]string{"adapt": "off"}})
	if err != nil {
		t.Fatalf("four VirtIO disks, left as it is: %v", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	end := func(j *Job, log string) {
		j.State, j.StartDest, j.VM, j.Passes = "cutover", true, &dest.VM{ID: "1", Name: j.Name}, []Pass{{Final: true}}
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: log}, "")
		got = dest.BootOptions{}
		j.State = "cutover"
		if err := m.bootDestination(j); err != nil {
			t.Fatalf("%s: %v", j.Name, err)
		}
	}
	// Left as it is, the source on VirtIO: VirtIO, every disk seen.
	end(asIs, finalizeLogAsIs)
	if !got.Virtio || asIs.IDEHidden != 0 || !strings.Contains(asIs.Detail, "VirtIO disk") {
		t.Errorf("as it is from a VirtIO source: virtio=%v hidden=%d detail=%q", got.Virtio, asIs.IDEHidden, asIs.Detail)
	}
	// Adapted, but the adaptation found no driver: IDE, and it is said.
	end(adapted, "[finalize] RESULT virtio=no (the disk stays on IDE)\n[finalize] finished\n")
	if got.Virtio || adapted.IDEHidden != 1 || !strings.Contains(adapted.Detail, "1 of its 4 disks are not visible") {
		t.Fatalf("four disks ending on IDE: virtio=%v hidden=%d detail=%q", got.Virtio, adapted.IDEHidden, adapted.Detail)
	}
	// Each of the two ends has one line in the log, not a second one without its mark.
	if n := logCount(adapted, ideHiddenText(4, 3)); n == 0 || n != logCount(adapted, "WARNING: "+ideHiddenText(4, 3)) {
		t.Fatalf("said %d times:\n%s", n, strings.Join(adapted.Log, "\n"))
	}
	warned := false
	for _, e := range m.tr.Recent(3000) {
		if e.Step == "boot.ide-disks" && e.Level == "warn" && strings.Contains(e.Msg, "sees only the first 3") {
			warned = true
		}
	}
	if !warned {
		t.Error("no warning in the trail before the system starts without a disk")
	}
	for _, lang := range []string{"en", "th"} {
		todo := strings.Join(m.reportOf(adapted).todo(reportWords[lang]), "\n")
		if !strings.Contains(todo, "1") || !strings.Contains(todo, "Support VirtIO") || strings.Contains(todo, "%!") || reportWords[lang]["do.idehidden"] == "" {
			t.Errorf("the report's to-do (%s) does not name the missing disk:\n%s", lang, todo)
		}
	}
	if todo := strings.Join(m.reportOf(adapted).todo(reportWords["en"]), "\n"); !strings.Contains(todo, "Disks missing in the new VM's system: it does not see 1 of its 4 disks") {
		t.Errorf("to-do:\n%s", todo)
	}
}

// The adaptation hears that the disks become VirtIO disks: a ramdisk made for a KVM host's
// VM needs nothing more then. Not where they stay on IDE, nor of a machine that a person
// runs, whose disks may be moved. A test VM gets the same ramdisks.
func TestAdaptationHearsWhereTheDisksGo(t *testing.T) {
	var got dest.BootOptions
	dest.Register("after-test", func(map[string]string) (dest.Driver, error) { return ideDriver{&got}, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["hci"], m.Dests["hand"] = &Destination{Name: "hci", Driver: "after-test"}, &Destination{Name: "hand", Driver: "manual"}
	for _, c := range []struct {
		dest, bus string
		params    map[string]string
		want      string
	}{
		{"hci", "", nil, "virtio"},
		{"hci", "", map[string]string{"virtio": "off"}, ""},
		{"hci", "ide", nil, ""},
		{"hand", "", nil, ""},
		{"gone", "", nil, ""},
	} {
		for _, test := range []bool{false, true} {
			o := map[string]string{}
			m.adaptOptions(&Job{ID: "j", Destination: c.dest, Params: c.params, Spec: &dest.VMSpec{DiskBus: c.bus}}, nil, nil, o, test)
			if o["disk_after"] != c.want {
				t.Errorf("%s %q %v (test %v): disk_after=%q, want %q", c.dest, c.bus, c.params, test, o["disk_after"], c.want)
			}
		}
	}
}

// A UEFI machine with one CPU copies in a VM with two cores (the boot image
// does not start on HCI with UEFI and one core, lab 2026-12-06): the switch
// to its own disk is told the source's number. Any other machine: nothing
// is said about cores, the VM keeps what it was made with.
func TestSwitchGivesTheSourceItsCores(t *testing.T) {
	var got dest.BootOptions
	dest.Register("cores-test", func(map[string]string) (dest.Driver, error) { return ideDriver{&got}, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["cores"] = &Destination{Name: "cores", Driver: "cores-test"}
	m.mu.Unlock()
	for _, c := range []struct {
		name, fw   string
		cpus, want int
	}{{"u1-01", "uefi", 1, 1}, {"u2-02", "uefi", 2, 0}, {"b1-03", "bios", 1, 0}} {
		n, err := m.register(&RegisterReq{Kind: "agent", Name: c.name, Version: "test", Machine: &inventory.Machine{
			Hostname: c.name, OS: "Debian GNU/Linux 12", Platform: "linux", Firmware: c.fw, CPUs: c.cpus, MemoryMB: 2048,
			Disks: []inventory.Disk{{Index: 0, Name: "sda", Size: 1 << 30, Bus: "scsi", Boot: true, Bootable: true}},
			NICs:  []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:02:" + c.name[len(c.name)-2:]}}}}, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: "cores"})
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if j.Spec.CPUs != c.cpus {
			t.Errorf("%s: the job's VM is planned with %d core(s), want the source's %d", c.name, j.Spec.CPUs, c.cpus)
		}
		j.State, j.StartDest, j.VM, j.Passes = "cutover", true, &dest.VM{ID: "1", Name: j.Name}, []Pass{{Final: true}}
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes\n[finalize] finished\n"}, "")
		got = dest.BootOptions{CPUs: -1}
		j.State = "cutover"
		if err := m.bootDestination(j); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		m.mu.Unlock()
		if got.CPUs != c.want {
			t.Errorf("%s (%s, %d CPU): the switch to disk was told %d core(s), want %d", c.name, c.fw, c.cpus, got.CPUs, c.want)
		}
	}
}

// HCI and SCP make no VM with 3 or 5 cores: its machine gets one more, in what is
// planned, shown and asked for, and the record says so. Elsewhere it stays as it is.
func TestAnOddNumberOfCoresIsRoundedUp(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "hci"}
	m.Dests["s"] = &Destination{Name: "s", Driver: "scp"}
	m.mu.Unlock()
	said := func(j *Job) string { return strings.Join(j.Log, "\n") }
	for i, c := range []struct {
		dest       string
		cpus, want int
		word       string
	}{{"h", 3, 4, "HCI"}, {"h", 1, 1, ""}, {"h", 8, 8, ""}, {"manual", 3, 3, ""}} {
		n, err := m.register(&RegisterReq{Kind: "agent", Name: fmt.Sprint("odd-", i), Version: "test", Machine: &inventory.Machine{
			Hostname: fmt.Sprint("odd-", i), OS: "Debian GNU/Linux 12", Platform: "linux", Firmware: "bios", CPUs: c.cpus, MemoryMB: 4096,
			Disks: []inventory.Disk{{Index: 0, Name: "sda", Size: 1 << 30, Bus: "scsi", Boot: true, Bootable: true}},
			NICs:  []inventory.NIC{{Name: "eth0", MAC: fmt.Sprintf("00:50:56:00:07:%02x", i)}}}}, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: c.dest})
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		line := fmt.Sprintf("the new VM gets %d CPU instead of %d: %s takes only 1 or an even number", c.want, c.cpus, c.word)
		if j.Spec.CPUs != c.want || strings.Contains(said(j), line) != (c.word != "") {
			t.Errorf("%s, %d: planned with %d, want %d; record:\n%s", c.dest, c.cpus, j.Spec.CPUs, c.want, said(j))
		}
		m.mu.Unlock()
		if i > 0 {
			continue
		}
		// A person's own number, of a machine that goes to SCP now.
		m.mu.Lock()
		j.Destination = "s"
		m.mu.Unlock()
		if err := m.Action(j.ID, "settings", `{"cpus": 5}`); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if j.Spec.CPUs != 6 || !strings.Contains(said(j), "the new VM is made with 6 CPU: SCP takes only 1 or an even number") {
			t.Errorf("5 asked for: %d; record:\n%s", j.Spec.CPUs, said(j))
		}
		// One that was made before this was known: it copies with 4 and keeps them.
		j.Spec.CPUs, j.VM = 3, &dest.VM{ID: "1", Name: j.Name, Cores: 4, Sockets: 1}
		if line := m.evenCores(j); line == "" || dest.OtherCores(j.VM, j.Spec) {
			t.Errorf("made before: %q, %d planned", line, j.Spec.CPUs)
		}
		if line := m.evenCores(j); line != "" {
			t.Errorf("said twice: %q", line)
		}
		m.mu.Unlock()
	}
	for _, c := range []struct {
		dest    string
		n, want int
	}{{"h", 5, 6}, {"s", 7, 8}, {"s", 1, 1}, {"manual", 5, 5}, {"none", 3, 3}} {
		if got := m.takesCores(c.dest, c.n); got != c.want {
			t.Errorf("%s takes %d for %d, want %d", c.dest, got, c.n, c.want)
		}
	}
}

// A disk image file cannot say how its machine started: the firmware is
// read off the partition table, and a disk with both a BIOS-boot and an EFI
// partition (every such cloud image) is taken as BIOS. The job may say it
// (two lab lanes edited their images to get a UEFI VM, 2026-12-06). Any
// other source says it itself and is not overruled; an image source's
// missing cards are nothing to note.
func TestFirmwareOfAnImageSource(t *testing.T) {
	var got dest.BootOptions
	dest.Register("fw-test", func(map[string]string) (dest.Driver, error) { return ideDriver{&got}, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["fw"] = &Destination{Name: "fw", Driver: "fw-test"}
	m.mu.Unlock()
	img, err := m.register(&RegisterReq{Kind: "agent", Name: "leap16", Version: "test", Machine: &inventory.Machine{
		Hostname: "leap16-btrfs", OS: "disk image", Platform: "image", Firmware: "bios", CPUs: 2, MemoryMB: 4096,
		Disks: []inventory.Disk{{Index: 0, Name: "image0", Size: 1 << 30, Table: "gpt", HasESP: true, BIOSBoot: true, Boot: true, Bootable: true}}}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	j, err := m.CreateJob(&Job{SourceNode: img.ID, Destination: "fw"})
	if err != nil || j.Spec.Firmware != "bios" {
		t.Fatalf("as read off the disk: %v, %+v", err, j)
	}
	if lg := strings.Join(j.Log, "\n"); strings.Contains(lg, "no network interfaces") {
		t.Fatalf("an image source's missing cards were noted:\n%s", lg)
	}
	m.mu.Lock()
	delete(m.Jobs, j.ID)
	m.mu.Unlock()
	j, err = m.CreateJob(&Job{SourceNode: img.ID, Destination: "fw", Params: map[string]string{"firmware": "uefi"}})
	if err != nil || j.Spec.Firmware != "uefi" {
		t.Fatalf("firmware=uefi on an image source: %v, %+v", err, j)
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "firmware uefi") {
		t.Fatalf("the record does not say it: %v", j.Log)
	}
	// The adaptation is told too: its own lines said "bios" beside a job
	// that said uefi (the lab, release 94).
	o := map[string]string{}
	m.mu.Lock()
	m.adaptOptions(j, m.Nodes[j.SourceNode], m.Nodes[j.Receiver], o, true)
	m.mu.Unlock()
	if o["firmware"] != "uefi" {
		t.Fatalf("the adaptation's options: %v", o)
	}
	if _, err := m.CreateJob(&Job{SourceNode: img.ID, Destination: "fw", Params: map[string]string{"firmware": "efi"}}); err == nil || !strings.Contains(err.Error(), "bios or uefi") {
		t.Fatalf("a value that is neither: %v", err)
	}
	run := disksSource(t, m, "db51", "scsi", 1)
	if _, err := m.CreateJob(&Job{SourceNode: run.ID, Destination: "fw", Params: map[string]string{"firmware": "uefi"}}); err == nil || !strings.Contains(err.Error(), "disk image file only") {
		t.Fatalf("a source that says how it starts: %v", err)
	}
}
