package hci

import (
	"bytes"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// SetCards takes the VM's cards off the network and puts back the ones it
// had taken off, whether the VM is off or runs: only "connect" differs, a
// card that was disconnected before stays so, asking twice changes nothing,
// and the disk type HCI merely shows is not sent back.
func TestSetCards(t *testing.T) {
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
	win := "Microsoft Windows Server 2019 (64-bit)"
	f.winAsHCI = true
	vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, &dest.VMSpec{Name: "web01", CPUs: 2, MemoryMB: 2048, Firmware: "bios", DiskBus: "virtio", OS: win, DiskMB: []int64{1024},
		NICs: []dest.NICSpec{{Model: dest.CopyNICModel, Connect: true}, {Model: dest.CopyNICModel, Connect: false}, {Model: dest.CopyNICModel, Connect: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.BootDisk(vm, dest.BootOptions{OS: win, Virtio: true, NICModel: "virtio"}); err != nil {
		t.Fatal(err)
	}
	if vm.DiskHint == "" || f.realBus[vm.ID] != "yes" {
		t.Fatalf("the VM must be one HCI shows on IDE although it is on VirtIO: %+v really %q", vm, f.realBus[vm.ID])
	}
	card := func(k string) string { s, _ := f.vms[vm.ID][k].(string); return s }
	was := []string{card("net0"), card("net1"), card("net2")}

	f.edits = nil
	changed, err := d.SetCards(vm, false, nil)
	if err != nil || !reflect.DeepEqual(changed, []string{"net0", "net2"}) || len(f.edits) != 1 {
		t.Fatalf("off: %v %v, %d edits", changed, err, len(f.edits))
	}
	for i, k := range []string{"net0", "net1", "net2"} {
		if got := card(k); got != cardConnect(was[i], false) {
			t.Fatalf("%s after: %q, before: %q", k, got, was[i])
		}
	}
	if again, err := d.SetCards(vm, false, nil); err != nil || again != nil || len(f.edits) != 1 {
		t.Fatalf("asked twice: %v %v, %d edits", again, err, len(f.edits))
	}
	if f.realBus[vm.ID] != "yes" {
		t.Fatal("the edit moved the disk to IDE")
	}

	// It runs; the cards it had taken off come back, the other stays off.
	if err := d.Start(vm); err != nil {
		t.Fatal(err)
	}
	f.failEdit = func(url.Values) string { return "The VM is running" }
	if _, err := d.SetCards(vm, true, changed); err == nil || !strings.Contains(err.Error(), "The VM is running") || !strings.Contains(card("net0"), "connect=off") {
		t.Fatalf("a refusal on a VM that runs: %v, card %q", err, card("net0"))
	}
	f.failEdit, f.keepNet = nil, true
	if _, err := d.SetCards(vm, true, changed); err == nil || !strings.Contains(err.Error(), "HCI took the change, but net0, net2 of the VM is not connected") {
		t.Fatalf("an edit that changed nothing must not be believed: %v", err)
	}
	f.keepNet, f.edits = false, nil
	if back, err := d.SetCards(vm, true, changed); err != nil || !reflect.DeepEqual(back, changed) || len(f.edits) != 1 {
		t.Fatalf("on: %v %v, %d edits", back, err, len(f.edits))
	}
	if card("net0") != was[0] || card("net1") != was[1] || card("net2") != was[2] {
		t.Fatalf("after: %q %q %q, before: %q", card("net0"), card("net1"), card("net2"), was)
	}
	if !f.running[vm.ID] || f.realBus[vm.ID] != "yes" {
		t.Fatalf("running %v, disk on VirtIO %q", f.running[vm.ID], f.realBus[vm.ID])
	}
	if s := rec.String(); !strings.Contains(s, "network card(s) net0, net2 of VM "+vm.ID+" disconnected") || !strings.Contains(s, "network card(s) net0, net2 of VM "+vm.ID+" connected") {
		t.Fatalf("the record: %s", s)
	}

	// Back on the boot image: a card that is off beside connected ones was
	// disconnected by a person and stays so; with none connected the image
	// could not report in, so every card is connected.
	f.isos, d.p["iso"] = []string{"custom.iso"}, "custom.iso"
	off := func() (l []string) {
		for _, k := range []string{"net0", "net1", "net2"} {
			if strings.Contains(card(k), "connect=off") {
				l = append(l, k)
			}
		}
		return l
	}
	if err := d.Reimage(vm); err != nil || !reflect.DeepEqual(off(), []string{"net1"}) {
		t.Fatalf("a card beside connected ones: %v, off %v", err, off())
	}
	if _, err := d.SetCards(vm, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.Reimage(vm); err != nil || off() != nil {
		t.Fatalf("no card connected: %v, off %v", err, off())
	}
}

// A cutover gave the new VM the source's MAC address and was given up. Restarted
// from the image the VM has its own again: the source is on the network with the
// other one, and the manager knows the new VM by its own. When HCI does not take
// that, the VM stays off.
func TestReimageGivesTheVMItsOwnAddressBack(t *testing.T) {
	quick(t)
	for _, off := range []bool{false, true} {
		s := newLostSite(t, "Debian GNU/Linux 12")
		s.f.isos, s.d.p["iso"] = []string{"custom.iso"}, "custom.iso"
		card := func() string {
			s.f.mu.Lock()
			defer s.f.mu.Unlock()
			return s.f.vms[s.vm.ID]["net0"].(string)
		}
		own := card()
		if err := s.d.BootDisk(s.vm, dest.BootOptions{Start: true, OS: "Debian GNU/Linux 12", Virtio: true, CPUs: 1, MACs: []string{"00:50:56:aa:bb:01"}}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(card(), "=00:50:56:AA:BB:01,") {
			t.Fatalf("after the cutover: %s", card())
		}
		if off {
			if _, err := s.d.SetCards(s.vm, false, nil); err != nil {
				t.Fatal(err)
			}
		}
		s.f.failEdit = func(url.Values) string { return "The address is in use" }
		if err := s.d.Reimage(s.vm); err == nil || !strings.Contains(err.Error(), "The address is in use") || s.f.running[s.vm.ID] {
			t.Errorf("off %v, refused: %v, running %v", off, err, s.f.running[s.vm.ID])
		}
		s.f.failEdit = nil
		if err := s.d.Reimage(s.vm); err != nil || !s.f.running[s.vm.ID] {
			t.Fatalf("off %v: %v, running %v", off, err, s.f.running[s.vm.ID])
		}
		if got := card(); !strings.Contains(strings.ToLower(got), "="+s.vm.MACs[0]+",") || strings.Contains(got, "connect=off") || !strings.HasPrefix(got, own[:strings.Index(own, "=")]) {
			t.Errorf("off %v: %s, made with %s (%v)", off, got, own, s.vm.MACs)
		}
		if !strings.Contains(s.rec.String(), "its own MAC address") {
			t.Error("the record does not say it")
		}
	}
}
