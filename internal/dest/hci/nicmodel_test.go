package hci

import (
	"bytes"
	"net/url"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// The cards are VirtIO while the VM copies. At the switch to its own disk
// a system without the VirtIO network driver gets e1000 cards, in an edit
// of their own after the switch (which stays as it was): each card keeps
// its address, network and connect state, and with the source's MAC
// addresses both are set. A system with the driver keeps VirtIO: no edit.
// A refusal never stops the switch; the VM says what to set by hand.
func TestNICModelAtTheSwitchToDisk(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	var rec bytes.Buffer
	tl := trace.New(trace.Options{Stderr: &rec})
	c.tr = tl
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c, tl: tl}
	st, _ := c.pickStorage("DS1")
	nw, err := c.pickNetwork("DefaultEdge")
	if err != nil {
		t.Fatal(err)
	}
	spec := &dest.VMSpec{Name: "web01", CPUs: 2, MemoryMB: 2048, Firmware: "bios", DiskBus: "virtio", OS: "Ubuntu 22.04", DiskMB: []int64{1024},
		NICs: []dest.NICSpec{{Model: dest.CopyNICModel, Connect: true}, {Model: dest.CopyNICModel, Connect: false}}}
	vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
	if err != nil {
		t.Fatal(err)
	}
	n0, n1 := f.vms[vm.ID]["net0"].(string), f.vms[vm.ID]["net1"].(string)
	if !strings.HasPrefix(n0, "virtio=FE:FC:FE:12:34:00,") || !strings.HasPrefix(n1, "virtio=") || !strings.Contains(n1, "connect=off") {
		t.Fatalf("made with %q / %q, want VirtIO cards", n0, n1)
	}

	// The driver is there: nothing to change.
	f.edits = nil
	if err := d.BootDisk(vm, dest.BootOptions{OS: spec.OS, NICModel: "virtio"}); err != nil {
		t.Fatal(err)
	}
	if len(f.edits) != 1 || vm.NICModel != "virtio" || vm.NICNote != "" {
		t.Fatalf("VirtIO kept: %d edits, model %q note %q", len(f.edits), vm.NICModel, vm.NICNote)
	}

	// No driver, and the source's addresses: the switch (cards as they
	// were), then the model (naming the disk type, as every later edit of
	// the switch does), then the addresses.
	f.edits = nil
	if err := d.BootDisk(vm, dest.BootOptions{OS: spec.OS, NICModel: "e1000", MACs: []string{"00:50:56:aa:bb:01", ""}}); err != nil {
		t.Fatal(err)
	}
	if len(f.edits) != 3 || f.edits[0].Get("net0") != n0 || f.edits[0].Get("boot") != "cd" {
		t.Fatalf("edits: %v", f.edits)
	}
	e := f.edits[1]
	if e.Get("net0") != "e1000="+strings.TrimPrefix(n0, "virtio=") || e.Get("net1") != "e1000="+strings.TrimPrefix(n1, "virtio=") || e.Get("use_vblk") != "no" || e.Get("boot") != "cd" {
		t.Fatalf("model edit: net0=%q net1=%q use_vblk=%q", e.Get("net0"), e.Get("net1"), e.Get("use_vblk"))
	}
	if m := f.edits[2].Get("net0"); !strings.HasPrefix(m, "e1000=00:50:56:AA:BB:01,") {
		t.Fatalf("MAC edit: %q", m)
	}
	if got := f.vms[vm.ID]["net1"].(string); !strings.HasPrefix(got, "e1000=FE:FC:FE:12:34:01,") || !strings.Contains(got, "connect=off") {
		t.Fatalf("card 2 after: %q", got)
	}
	if vm.NICModel != "e1000" || vm.NICNote != "" || !strings.Contains(rec.String(), "network cards of VM "+vm.ID+" set to e1000 (they were virtio while the boot image copied)") {
		t.Fatalf("model %q note %q record: %s", vm.NICModel, vm.NICNote, rec.String())
	}

	// A test copy: disconnected and switched in the same go.
	f.vms[vm.ID]["net0"] = "virtio=" + strings.TrimPrefix(f.vms[vm.ID]["net0"].(string), "e1000=")
	f.edits = nil
	if err := d.BootDisk(vm, dest.BootOptions{OS: spec.OS, NICModel: "e1000", Disconnect: true}); err != nil {
		t.Fatal(err)
	}
	if got := f.vms[vm.ID]["net0"].(string); !strings.HasPrefix(got, "e1000=") || !strings.Contains(got, "connect=off") {
		t.Fatalf("test copy's card: %q", got)
	}

	// HCI refuses the model: the switch stands, the VM says what to do.
	f.vms[vm.ID]["net0"] = "virtio=" + strings.TrimPrefix(f.vms[vm.ID]["net0"].(string), "e1000=")
	rec.Reset()
	f.failEdit = func(form url.Values) string {
		if strings.HasPrefix(form.Get("net0"), "e1000=") {
			return "the model is not allowed"
		}
		return ""
	}
	if err := d.BootDisk(vm, dest.BootOptions{OS: spec.OS, NICModel: "e1000"}); err != nil {
		t.Fatalf("a refused model stopped the switch: %v", err)
	}
	if vm.NICModel != "virtio" || !strings.Contains(vm.NICNote, "HCI did not change the network cards to e1000") || !strings.Contains(vm.NICNote, "Set the model of each card to e1000") ||
		!strings.Contains(rec.String(), "did not change the network cards") {
		t.Fatalf("refused: model %q note %q record %s", vm.NICModel, vm.NICNote, rec.String())
	}
}
