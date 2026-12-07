package hci

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// A source that boots with UEFI gets a VM with UEFI firmware (uefi_bios 1):
// its disk has no BIOS boot loader, and a new VM's empty NVRAM leaves only
// the fallback path EFI/BOOT/BOOTX64.EFI, which the adaptation sees to. A
// BIOS source, or one that says nothing, gets BIOS. The route into an SCP
// pool makes its VM through this same driver.
func TestUEFISourceGetsUEFIFirmware(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	var form map[string]string
	f.onCreate = func(fm map[string]string) { form = fm }
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c}
	st, _ := c.pickStorage("DS1")
	nw, err := c.pickNetwork("DefaultEdge")
	if err != nil {
		t.Fatal(err)
	}
	for _, fw := range []struct{ source, want string }{{"uefi", "1"}, {"bios", "0"}, {"", "0"}} {
		m := &inventory.Machine{CPUs: 2, MemoryMB: 4096, Firmware: fw.source, OS: "Rocky Linux 9",
			Disks: []inventory.Disk{{Size: 12 << 30, Table: "gpt", HasESP: fw.source == "uefi"}}}
		spec := dest.SpecFor(m, "mig_el9", false)
		if _, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec); err != nil {
			t.Fatal(err)
		}
		if form["uefi_bios"] != fw.want {
			t.Errorf("source firmware %q: uefi_bios %q, want %q", fw.source, form["uefi_bios"], fw.want)
		}
	}
}

// The switch to the VM's own disk at cutover is an edit. HCI reports a UEFI
// VM without uefi_bios, and an edit that does not carry uefi_bios 1 makes it
// a BIOS VM: the first UEFI guest cut over on the lab (2026-12-03) came up
// in SeaBIOS and could not start. Every edit of a UEFI VM keeps it UEFI,
// and an edit after which the firmware is not as it must be is an error.
func TestEditKeepsUEFI(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c}
	st, _ := c.pickStorage("DS1")
	nw, err := c.pickNetwork("DefaultEdge")
	if err != nil {
		t.Fatal(err)
	}
	for _, fw := range []string{"uefi", "bios"} {
		m := &inventory.Machine{CPUs: 2, MemoryMB: 4096, Firmware: fw, OS: "Rocky Linux 9",
			Disks: []inventory.Disk{{Size: 12 << 30, Table: "gpt", HasESP: fw == "uefi"}}}
		spec := dest.SpecFor(m, "mig_"+fw, false)
		vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
		if err != nil {
			t.Fatal(err)
		}
		cfg, _ := c.config(vm.ID)
		if _, has := cfg["uefi_bios"]; cfg.UEFI() != (fw == "uefi") || (fw == "uefi" && has) {
			t.Fatalf("%s: created as UEFI=%v (uefi_bios reported: %v)", fw, cfg.UEFI(), has)
		}
		f.edits = nil
		if err := d.BootDisk(vm, dest.BootOptions{OS: spec.OS}); err != nil {
			t.Fatalf("%s: switch to disk: %v", fw, err)
		}
		if cfg, _ = c.config(vm.ID); cfg.UEFI() != (fw == "uefi") {
			t.Errorf("%s: after the switch to its own disk the VM has UEFI=%v", fw, cfg.UEFI())
		}
		for i, e := range f.edits {
			if got, want := e.Get("uefi_bios"), map[string]string{"uefi": "1", "bios": "0"}[fw]; got != want {
				t.Errorf("%s: edit %d carried uefi_bios %q, want %q", fw, i, got, want)
			}
		}
		if sv := sourceVMFrom(vm.ID, cfg); sv.UEFI != (fw == "uefi") {
			t.Errorf("%s: read as a source with UEFI=%v", fw, sv.UEFI)
		}
	}
	// A platform that does not take the firmware as asked: said, not passed over.
	vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, dest.SpecFor(&inventory.Machine{CPUs: 1, MemoryMB: 2048, Firmware: "bios", OS: "Rocky Linux 9",
		Disks: []inventory.Disk{{Size: 8 << 30}}}, "mig_odd", false))
	if err != nil {
		t.Fatal(err)
	}
	f.keepFirmware = true
	if err := c.edit(vm.ID, map[string]string{"uefi_bios": "1"}); err == nil || !strings.Contains(err.Error(), "BIOS Type") {
		t.Errorf("firmware not as asked after an edit: %v", err)
	}
}

// Seen on the lab (2026-12-06, HCI 6.12): a new VM with UEFI firmware and
// ONE core never started the boot image; with two it did. Such a VM is made
// with two cores, gets the source's one at the switch to its own disk (and
// stays UEFI through that edit), and a count a person set on HCI meanwhile
// is left alone. A BIOS VM keeps its one core throughout.
func TestUEFIOneCoreCopiesWithTwo(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c}
	st, _ := c.pickStorage("DS1")
	nw, err := c.pickNetwork("DefaultEdge")
	if err != nil {
		t.Fatal(err)
	}
	cores := func(id string) string {
		cfg, _ := c.config(id)
		s, _ := scalar(cfg["cores"])
		return s
	}
	mk := func(fw, name string) (*dest.VM, *dest.VMSpec) {
		spec := dest.SpecFor(&inventory.Machine{CPUs: 1, MemoryMB: 2048, Firmware: fw, OS: "Debian GNU/Linux 12",
			Disks: []inventory.Disk{{Size: 3 << 30, Table: "gpt", HasESP: fw == "uefi"}}}, name, false)
		vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
		if err != nil {
			t.Fatal(err)
		}
		return vm, spec
	}
	switchTo := func(vm *dest.VM, spec *dest.VMSpec) {
		t.Helper()
		o := dest.BootOptions{OS: spec.OS}
		if dest.CopyCores(spec) != spec.CPUs {
			o.CPUs = spec.CPUs // as the manager does
		}
		f.edits = nil
		if err := d.BootDisk(vm, o); err != nil {
			t.Fatalf("%s: switch to disk: %v", spec.Name, err)
		}
	}

	vm, spec := mk("uefi", "mig_u1")
	if got := cores(vm.ID); got != "2" || spec.CPUs != 1 {
		t.Fatalf("UEFI source with one CPU: the VM copies with %s core(s) (spec %d), want 2 (spec 1)", got, spec.CPUs)
	}
	switchTo(vm, spec)
	if cfg, _ := c.config(vm.ID); cores(vm.ID) != "1" || !cfg.UEFI() {
		t.Errorf("after the switch to its own disk: %s core(s), UEFI=%v; want 1 and UEFI", cores(vm.ID), cfg.UEFI())
	}
	if len(f.edits) != 1 {
		t.Errorf("the cores were set in %d edits, want the one edit of the switch", len(f.edits))
	}

	// A person gave it four cores on HCI while it copied: theirs.
	vm, spec = mk("uefi", "mig_u4")
	if err := c.edit(vm.ID, map[string]string{"cores": "4"}); err != nil {
		t.Fatal(err)
	}
	switchTo(vm, spec)
	if got := cores(vm.ID); got != "4" {
		t.Errorf("a core count set by hand on HCI was changed to %s", got)
	}

	// BIOS: one core while copying and afterwards, no word about cores.
	vm, spec = mk("bios", "mig_b1")
	if got := cores(vm.ID); got != "1" {
		t.Fatalf("BIOS source with one CPU: the VM copies with %s core(s), want 1", got)
	}
	switchTo(vm, spec)
	if got := cores(vm.ID); got != "1" {
		t.Errorf("BIOS VM after the switch: %s core(s), want 1", got)
	}
}

// A UEFI VM gets the Standard VGA display, a BIOS VM keeps Cirrus. With
// Cirrus, HCI's UEFI firmware leaves no usable memory below 1 MB (lab,
// 2026-12-06): the boot image did not start on one core and a migrated
// Debian 12 (GRUB 2.06) never started; with Standard VGA both did. A UEFI
// VM made with Cirrus before that is set right in the edit that switches it
// to its disk; a display type somebody chose is left alone.
func TestUEFIGetsStandardVGA(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c}
	st, _ := c.pickStorage("DS1")
	nw, err := c.pickNetwork("DefaultEdge")
	if err != nil {
		t.Fatal(err)
	}
	display := func(id string) string {
		cfg, _ := c.config(id)
		s, _ := scalar(cfg["graphic_type"])
		return s
	}
	mk := func(fw, name string) (*dest.VM, *dest.VMSpec) {
		spec := dest.SpecFor(&inventory.Machine{CPUs: 2, MemoryMB: 2048, Firmware: fw, OS: "Debian GNU/Linux 12",
			Disks: []inventory.Disk{{Size: 3 << 30, Table: "gpt", HasESP: fw == "uefi"}}}, name, false)
		vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
		if err != nil {
			t.Fatal(err)
		}
		return vm, spec
	}
	uvm, uspec := mk("uefi", "mig_vga_u")
	if got := display(uvm.ID); got != "std" {
		t.Fatalf("new UEFI VM: display %q, want std", got)
	}
	bvm, bspec := mk("bios", "mig_vga_b")
	if got := display(bvm.ID); got != "cirrus" {
		t.Fatalf("new BIOS VM: display %q, want cirrus", got)
	}

	// Made with Cirrus (an older hcimig, or by hand): set right at the switch.
	if err := c.edit(uvm.ID, map[string]string{"graphic_type": "cirrus"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := c.config(uvm.ID); display(uvm.ID) != "cirrus" || !cfg.UEFI() {
		t.Fatalf("test setup: display %q, UEFI=%v", display(uvm.ID), cfg.UEFI())
	}
	f.edits = nil
	if err := d.BootDisk(uvm, dest.BootOptions{OS: uspec.OS}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := c.config(uvm.ID); display(uvm.ID) != "std" || !cfg.UEFI() {
		t.Errorf("UEFI VM with Cirrus after the switch to its disk: display %q, UEFI=%v; want std and UEFI", display(uvm.ID), cfg.UEFI())
	}
	if len(f.edits) != 1 {
		t.Errorf("the display was set in %d edits, want the one edit of the switch", len(f.edits))
	}

	// Somebody chose another display on HCI: theirs.
	if err := c.edit(uvm.ID, map[string]string{"graphic_type": "qxl"}); err != nil {
		t.Fatal(err)
	}
	if err := d.BootDisk(uvm, dest.BootOptions{OS: uspec.OS}); err != nil {
		t.Fatal(err)
	}
	if got := display(uvm.ID); got != "qxl" {
		t.Errorf("a display type set by hand on HCI was changed to %q", got)
	}

	// BIOS: Cirrus before and after.
	if err := d.BootDisk(bvm, dest.BootOptions{OS: bspec.OS}); err != nil {
		t.Fatal(err)
	}
	if got := display(bvm.ID); got != "cirrus" {
		t.Errorf("BIOS VM after the switch: display %q, want cirrus", got)
	}
	if ch := uefiDisplay(Config{"graphic_type": "cirrus"}); ch != nil {
		t.Errorf("a BIOS VM's display would be changed: %v", ch)
	}
	if ch := uefiDisplay(Config{"graphic_type": "cirrus", "biosfile": "SANGFOR_LINUX_UEFI"}); ch["graphic_type"] != "std" {
		t.Errorf("a UEFI VM with Cirrus: %v, want graphic_type std", ch)
	}
}

// HCI was moving the VM to another node when the cutover wanted the tools
// image in it (status "running/migrate", seen on the lab): the load waits
// for the VM instead of giving up; a VM that is off is still refused.
func TestToolsImageWaitsForABusyVM(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c}
	oldW, oldS := toolsBusyWait, toolsBusyStep
	toolsBusyWait, toolsBusyStep = 2*time.Second, 5*time.Millisecond
	defer func() { toolsBusyWait, toolsBusyStep = oldW, oldS }()
	f.mu.Lock()
	f.vms["77"] = map[string]interface{}{"name": "moving"}
	f.running = map[string]bool{"77": true}
	f.busy = map[string]int{"77": 3}
	f.mu.Unlock()
	if s, _ := c.Status("77"); s != "running/migrate" {
		t.Fatalf("status %q", s)
	}
	if err := d.LoadTools(&dest.VM{ID: "77"}); err != nil {
		t.Fatalf("a VM HCI was moving: %v", err)
	}
	f.mu.Lock()
	loads, left := len(f.toolsLoads), f.busy["77"]
	f.running["77"] = false
	f.mu.Unlock()
	if loads != 1 || left != 0 {
		t.Fatalf("loads %d, busy answers left %d", loads, left)
	}
	if err := d.LoadTools(&dest.VM{ID: "77"}); err == nil || !strings.Contains(err.Error(), "the VM is stopped") {
		t.Fatalf("a VM that is off: %v", err)
	}
}
