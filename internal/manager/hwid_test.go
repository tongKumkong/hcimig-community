package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

const srcUUID = "42302f7d-0b13-49a5-b3c1-aa5e1f3b0a77"

// idAtSwitch is a platform that changes the hardware id of a VM that is off, as HCI does.
type idAtSwitch struct {
	*lookDriver
	refuses string // its words, "" when it does it
	asked   string
	disks   []string
	during  func() // what goes on while the platform works
}

func (*idAtSwitch) GivesHardwareID() bool { return true }
func (d *idAtSwitch) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	if d.asked = o.UUID; o.UUID != "" && d.refuses == "" {
		vm.GivenUUID = o.UUID
	} else if o.UUID != "" {
		vm.UUIDNote = d.refuses
	}
	if d.disks = o.DiskSerials; d.refuses == "" {
		vm.DiskSerials = o.DiskSerials
	}
	if d.during != nil {
		d.during()
	}
	return d.lookDriver.BootDisk(vm, o)
}

// idAtCreation is one that gives a hardware id only to a VM that it makes, as SCP does.
type idAtCreation struct {
	autoDriver
	refuses string
	asked   *string
}

func (idAtCreation) GivesHardwareID() bool { return false }
func (d idAtCreation) Create(s *dest.VMSpec) (*dest.VM, error) {
	vm, err := d.autoDriver.Create(s)
	if *d.asked = s.UUID; s.UUID != "" && d.refuses == "" {
		vm.GivenUUID = s.UUID
	} else if s.UUID != "" {
		vm.UUIDNote = d.refuses
	}
	return vm, err
}

// The new VM gets the hardware id of its source at the switch to its own disk, and only
// where the source does not run beside it. What stands in the way stops no cutover: the
// machine and its record say it.
func TestHardwareIDAtTheSwitch(t *testing.T) {
	for _, c := range []struct {
		name, after, id, refuses string
		off                      bool // the setting is off
		asked, left, says        string
	}{
		{name: "shut down at the cutover", after: "shutdown", id: srcUUID, asked: srcUUID, says: "has the hardware id of its source (" + srcUUID + ")"},
		{name: "left running", after: "keep", id: srcUUID, left: uuidLeftRuns, says: "WARNING: the new VM has a hardware id of its own, because its source is not shut down"},
		{name: "only taken off the network", after: "disconnect", id: srcUUID, left: uuidLeftRuns, says: "because its source is not shut down"},
		{name: "refused by the platform", after: "shutdown", id: srcUUID, refuses: "the new VM has a hardware id of its own: HCI did not take that of the source", asked: srcUUID, left: uuidLeftRefused, says: "WARNING: the new VM has a hardware id of its own: HCI did not take that of the source"},
		{name: "never read", after: "shutdown", left: uuidLeftUnknown, says: "the hardware id of this machine is not known"},
		{name: "not asked for", after: "shutdown", id: srcUUID, off: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newAgain(t, "linux")
			off := a.newVMOnlyAfterSource()
			var look dest.Driver
			var err error
			a.with(func(m *Manager) {
				look, err = m.driverFor(a.j)
				a.src.VMRef, a.src.Knows = "", nil
				a.src.Machine.HardwareID = inventory.NewHardwareID(c.id, false)
				a.j.KeepUUID = !c.off
				a.j.Spec.DiskSerials = []string{"WD-WCC4E0123456"}
				a.j.setAfter(c.after)
			})
			if err != nil {
				t.Fatal(err)
			}
			drv := &idAtSwitch{lookDriver: look.(*lookDriver), refuses: c.refuses}
			drv.during = func() { // the job is saved and shown all the time
				a.with(func(*Manager) {
					if v := a.j.VM; v.GivenUUID+v.UUIDNote != "" || v.DiskSerials != nil {
						t.Error("the platform's call writes into the job's own record, which others read meanwhile")
					}
					a.j.VM.DiskHint = "noted meanwhile"
				})
			}
			dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
			if c.after == "keep" {
				*off = true
			} else {
				go a.goesOffWhenTold(off)
			}
			a.do("cutover", "")
			a.takes()
			a.says(Report{Done: true, Result: goodFinal()})
			for i := 0; i < 2000; i++ {
				if st, _ := a.state(); st == "done" {
					break
				}
				time.Sleep(time.Millisecond)
			}
			a.with(func(*Manager) {
				if a.j.VM.DiskHint != "noted meanwhile" {
					t.Errorf("what was noted during the call is gone: %+v", a.j.VM)
				}
				log := logOf(a.j)
				if a.j.State != "done" || drv.asked != c.asked || a.j.UUIDLeft != c.left || !strings.Contains(log, c.says) {
					t.Fatalf("%s %q; asked for %q, left %q\n%s", a.j.State, a.j.Detail, drv.asked, a.j.UUIDLeft, log)
				}
				if c.off && (strings.Contains(log, "hardware id") || strings.Contains(log, "serial number") || drv.disks != nil) {
					t.Fatalf("nobody asked for it:\n%s", log)
				}
				// Nothing outside of a machine sees the serial numbers of its disks: also
				// beside a source that runs on.
				disks := "the disks of the new VM have the serial numbers of the source's disks (disk 1: WD-WCC4E0123456)"
				if c.refuses != "" {
					disks = "WARNING: HCI did not give the disks of the new VM the serial numbers of the source's disks (disk 1: WD-WCC4E0123456)"
				}
				if !c.off && !strings.Contains(log, disks) {
					t.Fatalf("nothing of the disks:\n%s", log)
				}
			})
		})
	}
}

// idJob: a machine with a licence server, set up for a platform that gives the id as drv
// says.
func idJob(t *testing.T, m *Manager, drv dest.Driver, mc inventory.Machine, j Job) *Job {
	t.Helper()
	dest.Register("id-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m.mu.Lock()
	m.Dests["id"] = &Destination{Name: "id", Driver: "id-test"}
	m.mu.Unlock()
	mc.Hostname, mc.Platform, mc.Firmware = "lic1", orText(mc.Platform, "linux"), "bios"
	mc.OS = orText(mc.OS, "Rocky Linux 8.9")
	mc.Disks = []inventory.Disk{{Name: "sda", Size: 8 << 30, Boot: true, Bootable: true, Model: "VMware Virtual disk"}}
	mc.NICs = []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:01"}}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "lic1", Version: "2026.12.25.0823", Machine: &mc}, "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	j.SourceNode, j.Destination, j.Name = n.ID, "id", "lic1"
	out, err := m.CreateJob(&j)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// SCP gives a hardware id only to a VM that it makes. Refused, the VM is there without it.
func TestHardwareIDAtCreation(t *testing.T) {
	for _, c := range []struct {
		name, refuses     string
		keep              bool
		asked, left, says string
	}{
		{"given", "", true, srcUUID, "", "the new VM has the hardware id of its source (" + srcUUID + "): leave the source off once the new VM runs its own system"},
		{"refused", "the new VM has a hardware id of its own: SCP did not take that of the source", true, srcUUID, uuidLeftRefused, "WARNING: the new VM has a hardware id of its own: SCP did not take that of the source"},
		{"not asked for", "", false, "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _ := testManager(t)
			asked, n := "", 0
			j := idJob(t, m, idAtCreation{autoDriver{created: &n}, c.refuses, &asked}, inventory.Machine{HardwareID: inventory.NewHardwareID(srcUUID, false)}, Job{KeepUUID: c.keep, SourceAfter: "keep"})
			if err := m.Action(j.ID, "provision", ""); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if log := logOf(j); j.VM == nil || asked != c.asked || j.UUIDLeft != c.left || !strings.Contains(log, c.says) || !c.keep && strings.Contains(log, "hardware id") {
				t.Fatalf("asked for %q, left %q, VM %+v\n%s", asked, j.UUIDLeft, j.VM, log)
			}
		})
	}
}

// On the boot image again, the new VM has its own id until the next cutover, which says
// anew what comes of it. One that was made without the source's never gets it.
func TestHardwareIDAfterARestartFromTheBootImage(t *testing.T) {
	for _, atSwitch := range []bool{true, false} {
		var n int32
		m, _ := testManager(t)
		j := idJob(t, m, struct {
			reimageDriver
			giver
		}{reimageDriver{n: &n}, giver(atSwitch)}, inventory.Machine{HardwareID: inventory.NewHardwareID(srcUUID, false)}, Job{KeepUUID: true})
		m.locked(func() { j.State, j.VM, j.UUIDLeft = "failed", &dest.VM{ID: "9", OwnDisk: true}, uuidLeftRefused })
		if err := m.Action(j.ID, "reimage", ""); err != nil || n != 1 || (j.UUIDLeft == "") != atSwitch {
			t.Fatalf("given at the switch %v: %v, restarted %d times, left %q", atSwitch, err, n, j.UUIDLeft)
		}
	}
}

// The setting is taken where it can be kept, and refused with what to do elsewhere.
func TestHardwareIDSetting(t *testing.T) {
	n, asked := 0, ""
	made := autoDriver{created: &n}
	atSwitch := struct {
		autoDriver
		giver
	}{made, true}
	for _, c := range []struct {
		name string
		drv  dest.Driver
		mc   inventory.Machine
		set  func(*Job)
		on   string // the answer to switching it on
		off  string // and to switching it off again
	}{
		{name: "HCI, before the new VM is made", drv: atSwitch},
		{name: "HCI, while it copies", drv: atSwitch, set: func(j *Job) { j.VM = &dest.VM{ID: "9"} }},
		{name: "SCP, before the new VM is made", drv: idAtCreation{made, "", &asked}},
		{name: "SCP, afterwards", drv: idAtCreation{made, "", &asked}, set: func(j *Job) { j.VM = &dest.VM{ID: "9"} }, on: "Remove this migration together with its new VM"},
		{name: "SCP, with the id", drv: idAtCreation{made, "", &asked}, set: func(j *Job) { j.KeepUUID, j.VM = true, &dest.VM{ID: "9", GivenUUID: srcUUID} }, off: "SCP gives a hardware id only to a VM that it is making"},
		{name: "a platform where a person makes the VM", drv: made, on: "only where it makes that VM itself"},
		{name: "an id that was never read", drv: atSwitch, mc: inventory.Machine{HardwareID: &inventory.HardwareID{}}, on: "the hardware id of this machine is not known"},
		{name: "a Windows whose agent is too old to say it", drv: atSwitch, mc: inventory.Machine{Platform: "windows", OS: "Windows Server 2019 Standard", HardwareID: &inventory.HardwareID{}}, on: "Update hcimig on that machine first"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _ := testManager(t)
			m.cfg.Version = "2026.12.26.0900"
			if c.mc.HardwareID == nil {
				c.mc.HardwareID = inventory.NewHardwareID(srcUUID, false)
			} else {
				c.mc.HardwareID = nil
			}
			j := idJob(t, m, c.drv, c.mc, Job{})
			if c.set != nil {
				m.locked(func() { c.set(j) })
			}
			for _, s := range []struct{ arg, want string }{{`{"keep_uuid":true}`, c.on}, {`{"keep_uuid":false}`, c.off}} {
				was := j.KeepUUID
				err := m.Action(j.ID, "settings", s.arg)
				if s.want == "" && (err != nil || j.KeepUUID != strings.Contains(s.arg, "true")) {
					t.Fatalf("%s: %v, %v", s.arg, err, j.KeepUUID)
				}
				if s.want != "" && (err == nil || !strings.Contains(err.Error(), s.want) || !strings.HasPrefix(err.Error(), "keep_uuid: ") || j.KeepUUID != was) {
					t.Fatalf("%s: %v, %v", s.arg, err, j.KeepUUID)
				}
			}
		})
	}
}

// giver says when a platform gives a hardware id: at the switch, or when it makes the VM.
type giver bool

func (g giver) GivesHardwareID() bool { return bool(g) }

// A FlexNet licence that names the hardware id of its machine: the setting is offered on
// that machine alone, and once it is on there is nothing to ask the licence's maker for.
func TestLicenceBoundToTheHardwareID(t *testing.T) {
	lic := func(id string) []inventory.Role {
		return []inventory.Role{{Kind: inventory.RoleLicence, Name: "FlexNet", Hosts: []inventory.LicenceHost{{Kind: inventory.LicenceVM, Value: id}}}}
	}
	n := 0
	atSwitch := struct {
		autoDriver
		giver
	}{autoDriver{created: &n}, true}
	for _, form := range []string{srcUUID, inventory.OtherUUID(srcUUID)} { // a program may read it in another way than the system
		m, _ := testManager(t)
		j := idJob(t, m, atSwitch, inventory.Machine{HardwareID: inventory.NewHardwareID(srcUUID, false), Roles: lic(form)}, Job{})
		m.mu.Lock()
		src := m.Nodes[j.SourceNode]
		if got := boundToID(src); got != "FlexNet" || preflightLines(j, "is bound to its hardware id (BIOS UUID)") != 1 {
			t.Fatalf("%q\n%s", got, logOf(j))
		}
		v := m.aheadViewOf(j)
		if v.KeepUUIDFor == nil || *v.KeepUUIDFor != (keepUUIDFor{"FlexNet", false, "settings"}) || strings.Contains(v.SeeTo, "licence") {
			t.Fatalf("the machine's page: %+v %+v", v, v.KeepUUIDFor)
		}
		if p, _ := openKeys(m, j); !strings.Contains(strings.Join(p, " "), "licence") {
			t.Fatalf("without the id the licence is left to do: %v", p)
		}
		m.mu.Unlock()
		if err := m.Action(j.ID, "settings", `{"keep_uuid":true}`); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if v = m.aheadViewOf(j); v.KeepUUIDFor == nil || !v.KeepUUIDFor.On {
			t.Fatalf("switched on: %+v", v.KeepUUIDFor)
		}
		if k := m.jobKinds(j); len(k) != 0 {
			t.Fatalf("nothing is left to see to: %v", k)
		}
		if u := m.uuidViewOf(j); u == nil || u.Shown != srcUUID || u.Has {
			t.Fatalf("the Cut over dialog: %+v", u)
		}
		j.VM = &dest.VM{ID: "9", GivenUUID: srcUUID}
		if p, _ := openKeys(m, j); strings.Contains(strings.Join(p, " "), "licence") {
			t.Fatalf("the new VM has the id: %v", p)
		}
		j.VM.GivenUUID, j.UUIDLeft = "", uuidLeftRefused
		if p, _ := openKeys(m, j); !strings.Contains(strings.Join(p, " "), "licence") {
			t.Fatalf("the platform refused it: %v", p)
		}
		// Kept for a licence that hcimig does not know: said as well.
		j.GuestRoles, src.Machine.Roles = nil, nil
		if p, _ := openKeys(m, j); !strings.Contains(" "+strings.Join(p, " ")+" ", " hwid ") {
			t.Fatalf("refused, and no licence was found: %v", p)
		}
		if s, sub := (&reportPoint{Key: "hwid", T: reportWords["en"]["do.hwid"]}).title(reportWords["en"]); s != "See whether a licence is bound to the old hardware id" || !strings.Contains(sub, "ask the maker for a new licence") {
			t.Fatalf("in the list of what is open: %q, %q", s, sub)
		}
		m.mu.Unlock()
	}
	// The number of another machine, or of the platform's own: as before, a licence for the new VM.
	m, _ := testManager(t)
	j := idJob(t, m, atSwitch, inventory.Machine{HardwareID: inventory.NewHardwareID(srcUUID, false), Roles: lic("564d2a1e-0000-1111-2222-333344445555")}, Job{})
	m.mu.Lock()
	defer m.mu.Unlock()
	if v := m.aheadViewOf(j); v.KeepUUIDFor != nil || boundToID(m.Nodes[j.SourceNode]) != "" || preflightLines(j, "bound to the machine itself or to its platform") != 1 {
		t.Fatalf("%+v\n%s", v, logOf(j))
	}
}

// The new VM that was given the hardware id of its source has the system's own id as well:
// what the manager knows the source by. An agent that is installed on it is not the source,
// or an order to shut the source down would reach the new VM.
func TestNewVMWithTheSourcesIDIsNotTheSource(t *testing.T) {
	vmware := []inventory.Disk{{Name: "PhysicalDrive0", Model: "VMware Virtual disk SCSI Disk Device"}}
	qemu := []inventory.Disk{{Name: "PhysicalDrive0", Model: "QEMU HARDDISK"}}
	const newMAC = "fe:fc:fe:00:00:21"
	for _, c := range []struct {
		name    string
		was     []inventory.Disk // of the source
		mac     string           // of the machine that asks
		disks   []inventory.Disk
		keepMAC bool
		same    bool
	}{
		{"the new VM", vmware, newMAC, qemu, false, false},
		{"the source", vmware, againMAC, vmware, false, true},
		{"the new VM, with the source's network address too", vmware, againMAC, qemu, true, false},
		{"the source, whose network address the new VM has too", vmware, againMAC, vmware, true, true},
		{"one of the two on the same platform, with both", qemu, againMAC, qemu, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newAgainWorld(t)
			w.m.locked(func() {
				w.n.Machine.Disks, w.n.LastSeen = c.was, time.Now().Add(-time.Hour)
				w.j.State, w.j.KeepMAC, w.j.Passes = "done", c.keepMAC, []Pass{{Start: time.Now().Add(-2 * time.Hour), Seconds: 60, OK: true, Final: true}}
				w.j.VM = &dest.VM{ID: "9", MACs: []string{newMAC}, GivenUUID: "4c4c4544-0042-4a10-8053-b7c04f4d3732"}
				if c.keepMAC {
					w.j.VM.MACs = []string{againMAC}
				}
			})
			r := againReq("app9", againID, c.mac)
			r.Machine.Disks = c.disks
			n, err := w.m.registerWith(r, againIP, w.command(""), false)
			if err != nil {
				t.Fatal(err)
			}
			if (n == w.n) != c.same {
				t.Fatalf("taken for the source: %v, want %v", n == w.n, c.same)
			}
			// The agent that came over with the disks has the source's own secret.
			w.m.locked(func() { w.n.LastSeen = time.Now().Add(-time.Hour) })
			r = againReq("app9", againID, c.mac)
			r.Machine.Disks, r.ID, r.Secret = c.disks, w.n.ID, w.n.Secret
			if _, err := w.m.registerWith(r, againIP, "", false); (err == nil) != c.same {
				t.Fatalf("with the source's secret: %v, want it taken: %v", err, c.same)
			}
		})
	}
}

// The same at an address of another network, where a machine is taken for the source by its
// network card and the system's own id (elsewhere.go).
func TestNewVMWithTheSourcesIDAtAnotherAddress(t *testing.T) {
	const mac = "00:25:90:00:00:21"
	for _, c := range []struct {
		disk string // of the machine that asks
		same bool
	}{{"VMware Virtual disk SCSI Disk Device", true}, {"QEMU HARDDISK", false}} {
		was := bootReq("SITE-7", "", mac, inventory.Disk{Name: "PhysicalDrive0", Model: "VMware Virtual disk SCSI Disk Device"})
		was.Machine.BootImage, was.Machine.MachineID = false, againID
		w := newElseWorld(t, was)
		w.m.locked(func() {
			w.j.State, w.j.KeepMAC, w.j.KeepUUID = "done", true, true
			w.j.VM = &dest.VM{ID: "9", MACs: []string{mac}, GivenUUID: "4c4c4544-0042-4a10-8053-b7c04f4d3732"}
		})
		nodeSilent(w.m, w.src.ID)
		now := bootReq("SITE-7", "", mac, inventory.Disk{Name: "PhysicalDrive0", Model: c.disk})
		now.Machine.BootImage, now.Machine.MachineID = false, againID
		n, err := w.m.registerWith(now, siteNow, w.code, false)
		if got := err == nil && n == w.src; got != c.same {
			t.Errorf("%s: taken for the source %v, want %v (%v)", c.disk, got, c.same, err)
		}
	}
}

// The new VM that SCP made with the hardware id and the network addresses of its source is
// not known by them on the boot image: the source may have been started from that image,
// and a copy would overwrite its disks.
func TestBootImageOnTheSourceIsNotTheNewVM(t *testing.T) {
	src := &inventory.Machine{NICs: []inventory.NIC{{Name: "eth0", MAC: againMAC}}}
	for _, c := range []struct {
		name, vmMAC, given string
		want               bool
	}{
		{"an id of its own", againMAC, "", true},
		{"the source's id, addresses of its own", "fe:fc:fe:00:00:21", srcUUID, true},
		{"both of the source", againMAC, srcUUID, false},
	} {
		m, _ := testManager(t)
		j := &Job{ID: "j", SourceNode: "s", Receiver: "r", VM: &dest.VM{ID: "9", MACs: []string{c.vmMAC}, GivenUUID: c.given}}
		rcv := &Node{ID: "r", Kind: "receiver", JobID: "j", Board: srcUUID, Remote: "192.0.2.50:1"}
		m.mu.Lock()
		m.Nodes["s"], m.Nodes["r"], m.Jobs["j"] = &Node{ID: "s", Kind: "agent", Machine: src}, rcv, j
		if got := m.itsBoard(j, rcv, &RegisterReq{Kind: "receiver", Board: srcUUID, MACs: []string{againMAC}}, "198.51.100.7:1"); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		m.mu.Unlock()
	}
	// Nor from the image that was made for its migration, in another network.
	h := newHandVM(t)
	h.req.Board = aBoard
	code := h.image()
	n := h.copied(code)
	h.silent(n, 5*time.Minute)
	h.m.locked(func() {
		h.j.VM = &dest.VM{ID: "9", MACs: h.req.MACs, GivenUUID: aBoard}
		h.m.Nodes["s1"].Machine = &inventory.Machine{NICs: []inventory.NIC{{Name: "eth0", MAC: h.req.MACs[0]}}}
	})
	if _, err := h.start(code, siteNow, h.req); err == nil || !strings.Contains(err.Error(), "used there already") {
		t.Fatalf("a machine with both of the source: %v", err)
	}
}
