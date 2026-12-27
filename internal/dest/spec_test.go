package dest

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A memory size read inside the machine is not round; the platforms take
// 512 MB steps (HCI refused 3660 MB on the lab, 2026-12-03).
func TestSpecForMemoryIsAMultipleOf512(t *testing.T) {
	for in, want := range map[int64]int64{0: 2048, 1900: 2048, 2048: 2048, 3660: 4096, 4096: 4096, 7821: 8192, 64205: 64512} {
		s := SpecFor(&inventory.Machine{MemoryMB: in}, "x", false)
		if s.MemoryMB != want {
			t.Errorf("memory %d MB: the VM gets %d MB, want %d", in, s.MemoryMB, want)
		}
	}
}

// A hand-made VM for a Windows system on a VirtIO disk: the person is told to
// put the platform's tools image into a second CD drive, which is where the
// adaptation takes the VirtIO disk driver from (lab, 2026-12-07: without
// that word the cutover ended with "change it to IDE first").
func TestInstructionsNameTheToolsImageForWindows(t *testing.T) {
	for _, c := range []struct {
		os, bus string
		want    bool
	}{{"Windows Server 2022 Standard", "virtio", true}, {"Windows Server 2022 Standard", "ide", false},
		{"Rocky Linux 9.6", "virtio", false}, {"", "virtio", false}} {
		s := &VMSpec{Name: "x", CPUs: 2, MemoryMB: 2048, Firmware: "bios", DiskMB: []int64{1024}, DiskBus: c.bus, OS: c.os}
		text := Instructions(s)
		if said := strings.Contains(text, "guest tools image"); said != c.want {
			t.Errorf("%q on %s: the instructions name the tools image=%v, want %v:\n%s", c.os, c.bus, said, c.want, text)
		}
		if !strings.HasSuffix(text, "Power it on. It reports in to this manager by itself.") {
			t.Errorf("the instructions do not end with the power-on step:\n%s", text)
		}
	}
}

// A hand-made UEFI VM: the person is told to choose Standard VGA (the lab,
// 2026-12-07: a hand-made VM on SCP kept the default Cirrus and the migrated
// Debian 12 stayed in its boot loader). A BIOS VM is not told.
func TestInstructionsNameTheDisplayAdapterForUEFI(t *testing.T) {
	for _, c := range []struct {
		fw   string
		want bool
	}{{"uefi", true}, {"UEFI", true}, {"bios", false}, {"", false}} {
		s := &VMSpec{Name: "x", CPUs: 2, MemoryMB: 2048, Firmware: c.fw, DiskMB: []int64{1024}, DiskBus: "virtio"}
		if said := strings.Contains(Instructions(s), "Standard VGA"); said != c.want {
			t.Errorf("firmware %q: the instructions name Standard VGA=%v, want %v", c.fw, said, c.want)
		}
	}
}

// Seen on the lab (2026-12-06): a new VM on HCI with UEFI firmware and one
// core never started the boot image (the kernel panics before the screen is
// taken over). With UEFI the VM has two cores while it copies; the spec
// keeps the source's number for the migrated system.
func TestCopyCores(t *testing.T) {
	for _, c := range []struct {
		fw       string
		cpus, in int
	}{{"uefi", 1, 2}, {"uefi", 2, 2}, {"uefi", 8, 8}, {"bios", 1, 1}, {"bios", 4, 4}} {
		s := SpecFor(&inventory.Machine{CPUs: c.cpus, MemoryMB: 2048, Firmware: c.fw, Disks: []inventory.Disk{{Size: 1 << 30}}}, "x", false)
		if s.CPUs != c.cpus || CopyCores(s) != c.in {
			t.Errorf("%s with %d CPU(s): spec %d, while copying %d, want %d and %d", c.fw, c.cpus, s.CPUs, CopyCores(s), c.cpus, c.in)
		}
		text := Instructions(s)
		if said := strings.Contains(text, "cores while it copies"); said != (c.in != c.cpus) {
			t.Errorf("%s with %d CPU(s): the instructions for a hand-made VM say it=%v:\n%s", c.fw, c.cpus, said, text)
		}
	}
}

// The cards: VirtIO while copying (also the one made when the source
// reported none); at cutover VirtIO with the driver, e1000 without, the
// job's setting over both.
func TestNICModels(t *testing.T) {
	if s := SpecFor(&inventory.Machine{}, "x", false); len(s.NICs) != 1 || s.NICs[0].Model != "virtio" {
		t.Errorf("no card reported: %+v", s.NICs)
	}
	for _, c := range []struct {
		job        string
		net        bool
		own        string
		model, why string
	}{{"", true, "", "virtio", "driver"}, {"", false, "", "e1000", "no-driver"}, {"", false, "rtl8139", "rtl8139", "own-driver"},
		{"e1000", true, "", "e1000", "job"}, {"e1000", false, "rtl8139", "e1000", "job"}, {"rtl8139", false, "", "rtl8139", "job"}} {
		if m, w := CutoverNICModel(c.job, c.net, c.own); m != c.model || w != c.why {
			t.Errorf("job %q driver %v: %s (%s), want %s (%s)", c.job, c.net, m, w, c.model, c.why)
		}
	}
	s := &VMSpec{Name: "x"}
	if a := AfterCutover(s, true, "e1000", ""); !strings.Contains(a, "change the model of each card to e1000") {
		t.Errorf("a person is not told to set e1000: %s", a)
	}
	if a := AfterCutover(s, true, "virtio", ""); strings.Contains(a, "network cards") {
		t.Errorf("VirtIO cards stay as made, nothing to say: %s", a)
	}
}
