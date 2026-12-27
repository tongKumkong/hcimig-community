package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

var (
	startsBIOS = inventory.Disk{Name: "sda", Size: 40 << 30, Table: "mbr", Bootable: true, Boot: true}
	startsUEFI = inventory.Disk{Name: "sda", Size: 40 << 30, Table: "gpt", HasESP: true, Bootable: true, Boot: true}
	startsBoth = inventory.Disk{Name: "sda", Size: 40 << 30, Table: "gpt", HasESP: true, BIOSBoot: true, Bootable: true, Boot: true}
	startsNone = inventory.Disk{Name: "sda", Size: 40 << 30, Table: "none", Boot: true}
	unreadDisk = inventory.Disk{Name: "sda", Size: 40 << 30, Boot: true}
)

// startRig: a job of a source with these disks. stick: how the boot image was started on
// it ("" = it is no boot image, and says itself how it starts: firmware).
func startRig(t *testing.T, stick, firmware string, disks ...inventory.Disk) (*Manager, *Job, *Node) {
	t.Helper()
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "pc-01", &Origin{Site: "local"})
	n.Machine.Platform, n.Machine.OS, n.Machine.Disks, n.Machine.Firmware = "windows", "Windows 10 Pro", disks, firmware
	if stick != "" {
		n.Machine.BootImage, n.Machine.Firmware = true, stick
	}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	return m, j, n
}

// reports: the new VM of j reports in, started so.
func reports(m *Manager, j *Job, firmware string, physical bool) *Node {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes["r"]
	if n == nil {
		n = &Node{ID: "r", Kind: "receiver", Name: "vm"}
		m.Nodes["r"] = n
	}
	n.LastSeen, n.Hardware = time.Now(), &inventory.Hardware{Physical: physical, Firmware: firmware}
	if j.Receiver == "" {
		m.bind(j, n)
	} else {
		m.matchReceiver(n)
	}
	return n
}

// A stick that is older than StartsAs says how it was started. The disks have the say all
// the same, those of this migration.
func TestTheNewVMGetsTheFirmwareOfTheDisks(t *testing.T) {
	for _, c := range []struct {
		name, stick, want string
		disks             []inventory.Disk
		open              bool
	}{
		{"BIOS, the stick by UEFI", "uefi", "bios", []inventory.Disk{startsBIOS}, false},
		{"UEFI, the stick by BIOS", "bios", "uefi", []inventory.Disk{startsUEFI}, false},
		{"BIOS, the stick too", "bios", "bios", []inventory.Disk{startsBIOS}, false},
		{"both ways", "uefi", "uefi", []inventory.Disk{startsBoth}, true},
		{"nothing that starts", "uefi", "uefi", []inventory.Disk{startsNone}, true},
		{"nothing that starts, by BIOS", "bios", "bios", []inventory.Disk{startsNone}, true},
		{"it says itself how it starts", "", "uefi", []inventory.Disk{startsNone}, false},
	} {
		_, j, _ := startRig(t, c.stick, "uefi", c.disks...)
		if j.Spec.Firmware != c.want {
			t.Errorf("%s: the new VM gets %s, want %s", c.name, j.Spec.Firmware, c.want)
		}
		up := strings.ToUpper(c.want)
		other := map[string]string{"bios": "UEFI", "uefi": "BIOS"}[c.want]
		n := recordHas(j, "preflight: the disks of this machine do not show whether it starts with BIOS or with UEFI. The new VM gets "+up+", because the boot image was started with it here")
		if (n == 1) != c.open || c.open && recordHas(j, "set the new VM to "+other+" before the cutover") != 1 {
			t.Errorf("%s: open %v, and the record says %d times what to look at:\n%s", c.name, c.open, n, strings.Join(j.Log, "\n"))
		}
	}
	// Two systems, one of each kind: only the disks that are copied count.
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "pc-01", &Origin{Site: "local"})
	second := startsUEFI
	second.Name, second.Boot = "sdb", false
	n.Machine.BootImage, n.Machine.Firmware, n.Machine.Disks = true, "bios", []inventory.Disk{startsBIOS, second}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d", Disks: []string{"sdb"}})
	if err != nil || j.Spec.Firmware != "uefi" {
		t.Fatalf("the disk with the EFI partition alone: %+v, %v", j, err)
	}
}

// A new VM that somebody made, or changed by hand, starts with the other firmware: it is
// said when it reports in, once, and until it is right.
func TestANewVMThatStartsTheOtherWay(t *testing.T) {
	const way = "a system that is set up for one of them does not start with the other"
	m, j, _ := startRig(t, "", "bios", startsBIOS)
	reports(m, j, "uefi", false)
	if o := j.OtherStart; o == nil || o.VM != "uefi" || o.Needs != "bios" || o.Physical {
		t.Fatalf("a UEFI VM for a BIOS system: %+v", o)
	}
	recordOnce(t, j, "the new VM starts with UEFI, this machine with BIOS: "+way+". Before the cutover, power the new VM off, set it to BIOS in its settings on the platform (Sangfor HCI: Other Hardware, BIOS Type) and start it from the boot image again")
	if l := levelOf(m, way); l != "warn" {
		t.Fatalf("recorded as %q", l)
	}
	reports(m, j, "uefi", false)
	recordOnce(t, j, way)
	reports(m, j, "bios", false)
	if j.OtherStart != nil {
		t.Fatalf("put right: %+v", j.OtherStart)
	}
	recordOnce(t, j, "the new VM starts with BIOS now, as this machine does")
	reports(m, j, "bios", false)
	recordOnce(t, j, "the new VM starts with BIOS now")

	// A computer that takes the system.
	m, j, _ = startRig(t, "", "bios", startsBIOS)
	reports(m, j, "uefi", true)
	recordOnce(t, j, "the destination computer was started from the boot image with UEFI, this machine starts with BIOS: "+way+". Before the cutover, set the destination computer to start its disk with BIOS (its setup often calls it Legacy or CSM). A computer without that choice cannot start such a system")
	m, j, _ = startRig(t, "", "uefi", startsUEFI)
	reports(m, j, "bios", true)
	recordOnce(t, j, "Before the cutover, set the destination computer to start with UEFI in its setup")
}

func TestWhenNothingIsSaidOfTheNewVMsStart(t *testing.T) {
	for _, c := range []struct {
		name, stick, firmware, vm string
		disk                      inventory.Disk
		said                      bool
	}{
		{"the same", "", "uefi", "uefi", startsUEFI, false},
		{"its boot image is older and does not say it", "", "uefi", "", startsUEFI, false},
		{"its disk starts either way", "", "uefi", "bios", startsBoth, false},
		{"its platform says it, nobody read the disks", "", "uefi", "bios", unreadDisk, true},
		{"the stick, and the disks say it", "bios", "", "uefi", startsBIOS, true},
		{"the stick, and the disks do not say it", "bios", "", "uefi", startsNone, false},
	} {
		m, j, _ := startRig(t, c.stick, c.firmware, c.disk)
		reports(m, j, c.vm, false)
		if (j.OtherStart != nil) != c.said {
			t.Errorf("%s: %+v", c.name, j.OtherStart)
		}
	}
	// Its disks are read with the first copy: they start either way.
	m, j, n := startRig(t, "", "uefi", unreadDisk)
	reports(m, j, "bios", false)
	m.mu.Lock()
	n.Machine.Disks = []inventory.Disk{startsBoth}
	m.lookStart(j)
	m.mu.Unlock()
	if j.OtherStart != nil {
		t.Fatalf("read, and it starts either way: %+v", j.OtherStart)
	}
	recordOnce(t, j, "the new VM starts with BIOS, and the disks of this machine can be started with it too")
}

// Before the cutovers of a wave it is said with the names.
func TestAWaveWhoseNewVMsStartTheOtherWay(t *testing.T) {
	m, j, _ := startRig(t, "", "bios", startsBIOS)
	reports(m, j, "uefi", false)
	m.mu.Lock()
	defer m.mu.Unlock()
	said := func() *someJobs {
		out := map[string]interface{}{}
		m.putRight(out, []*Job{j})
		s, _ := out["other_start"].(*someJobs)
		return s
	}
	if s := said(); s == nil || s.Count != 1 || s.Names[0] != j.Name {
		t.Fatalf("%+v", s)
	}
	for _, state := range []string{"cutover", "done"} {
		j.State = state
		if s := said(); s != nil {
			t.Fatalf("%s: too late for it: %+v", state, s)
		}
	}
}

// Somebody started such a new VM all the same, or changed it after the cutover, and has
// hcimig look: that is why, and nothing that "stops early in its start".
func TestTheLookNamesTheOtherStart(t *testing.T) {
	// A code that is new: it has to be said here, or in nsCameUp, whether the system came up.
	not := " firmware bitlocker luks disks no-system adapt filter fstab damaged unread update relabel full mute-windows mute-linux "
	for _, f := range nsFinds {
		if nsCameUp[f.code] == strings.Contains(not, " "+f.code+" ") {
			t.Errorf("%s: does it show that the system came up?", f.code)
		}
	}
	const mute = `{"code":"mute-windows"}`
	for _, c := range []struct {
		name, needs, with, found string
		want                     string // the codes, in their order
	}{
		{"a system with UEFI in a VM with BIOS", "uefi", "bios", mute, "firmware"},
		{"the other way round", "bios", "uefi", mute + `,{"code":"disks","args":{"have":"1","want":"2"}}`, "firmware disks"},
		{"as its source", "uefi", "uefi", mute, "mute-windows"},
		{"an older boot image does not say it", "uefi", "", mute, "mute-windows"},
		{"what no firmware is called", "uefi", "<b>", mute, "mute-windows"},
		{"it did come up since", "uefi", "bios", `{"code":"stop","args":{"code":"0xD1","at":"2026-12-26 07:02 UTC"}}`, "stop"},
		{"nothing else was found", "uefi", "bios", "", "firmware"},
	} {
		r := newWhyRig(t)
		r.with(func(m *Manager) { m.Jobs["db"].Spec.Firmware = c.needs })
		r.to(nsWaits)
		a := r.asks(KnowsLook)
		if code, b := r.says(a.Look.Code, `{"job":"db","firmware":"`+c.with+`","found":[`+c.found+`]}`); code != 200 {
			t.Fatalf("%s: %d %s", c.name, code, b)
		}
		r.with(func(m *Manager) {
			got, f := []string{}, m.Jobs["db"].NoStart.Found
			for _, x := range f {
				got = append(got, x.Code)
			}
			if strings.Join(got, " ") != c.want {
				t.Errorf("%s: %v, want %s", c.name, got, c.want)
				return
			}
			vm, needs := strings.ToUpper(c.with), strings.ToUpper(c.needs)
			if got[0] == "firmware" && (f[0].Text != "the new VM starts with "+vm+", and its system only with "+needs || !strings.Contains(f[0].Do, " set it to "+needs+" ")) {
				t.Errorf("%s: %+v", c.name, f[0])
			}
		})
	}
}
