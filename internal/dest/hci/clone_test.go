package hci

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// A test copy of a new VM: a VM of its own (id, MAC addresses), with the
// original's firmware, made without a change to the original; started
// from its disk only with every card disconnected.
func TestCloneForTest(t *testing.T) {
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
	spec := dest.SpecFor(&inventory.Machine{CPUs: 2, MemoryMB: 2048, Firmware: "uefi", OS: "Debian GNU/Linux 12",
		NICs:  []inventory.NIC{{Name: "eth0", MAC: "00:50:56:aa:bb:01"}},
		Disks: []inventory.Disk{{Size: 3 << 30, Table: "gpt", HasESP: true}}}, "mig_c1", false)
	vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func(id string) map[string]interface{} {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := map[string]interface{}{}
		for k, v := range f.vms[id] {
			out[k] = v
		}
		return out
	}
	before := snapshot(vm.ID)
	f.running = map[string]bool{vm.ID: true} // the new VM runs the boot image

	clone, err := d.CloneForTest(vm, "mig_c1-test")
	if err != nil {
		t.Fatal(err)
	}
	if clone.ID == vm.ID || clone.ID == "" || clone.Name != "mig_c1-test" {
		t.Fatalf("clone %+v of %+v", clone, vm)
	}
	if !reflect.DeepEqual(before, snapshot(vm.ID)) || !f.running[vm.ID] {
		t.Fatalf("the original was changed by the clone: %v -> %v (running %v)", before, snapshot(vm.ID), f.running[vm.ID])
	}
	if len(f.clones) != 1 {
		t.Fatalf("%d clone calls", len(f.clones))
	}
	cp := f.clones[0]["clone_param"].(map[string]interface{})
	ep := f.clones[0]["edit_param"].(map[string]interface{})
	if cp["clone_type"] != "fast" || cp["start"] != float64(0) || cp["clone_share_disk"] != float64(0) || ep["name"] != "mig_c1-test" || ep["uefi_bios"] != float64(1) {
		t.Fatalf("clone call: %v / name %v uefi %v", cp, ep["name"], ep["uefi_bios"])
	}
	if _, has := ep["digest"]; has {
		t.Fatal("the original's digest was sent with the clone")
	}
	ccfg, _ := c.config(clone.ID)
	if !ccfg.UEFI() {
		t.Fatal("the clone of a UEFI VM is not UEFI")
	}
	orig := cardMACs(Config(before))
	if len(clone.MACs) != 1 || len(orig) != 1 || clone.MACs[0] == orig[0] || !reflect.DeepEqual(cardMACs(ccfg), clone.MACs) {
		t.Fatalf("clone MACs %v, original %v, on HCI %v", clone.MACs, orig, cardMACs(ccfg))
	}
	if s, _ := ccfg["net0"].(string); !strings.Contains(s, "connect=on") {
		t.Fatalf("the clone's card must reach the manager while the boot image runs: %q", s)
	}

	// Started from its disk as a test: no card connected, and it runs.
	f.edits = nil
	if err := d.BootDisk(clone, dest.BootOptions{Start: true, OS: spec.OS, Disconnect: true}); err != nil {
		t.Fatal(err)
	}
	ccfg, _ = c.config(clone.ID)
	if s, _ := ccfg["net0"].(string); !strings.Contains(s, "connect=off") || strings.Contains(s, "connect=on") {
		t.Fatalf("test VM started with its card connected: %q", s)
	}
	if !ccfg.UEFI() || !f.running[clone.ID] {
		t.Fatalf("test VM: UEFI %v, running %v", ccfg.UEFI(), f.running[clone.ID])
	}
	if s, _ := snapshot(vm.ID)["net0"].(string); !strings.Contains(s, "connect=on") {
		t.Fatalf("the new VM's card was disconnected with the test VM's: %q", s)
	}

	// A platform that takes the edit but keeps the disk on IDE: said in
	// the record, and the VM is started all the same.
	cloneV, err := d.CloneForTest(vm, "mig_c1-testv")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.edit(cloneV.ID, map[string]string{"use_vblk": "no"}); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	f.keepIDE, d.tl = true, trace.New(trace.Options{Stderr: &said})
	err = d.BootDisk(cloneV, dest.BootOptions{Start: true, Virtio: true, OS: spec.OS, Disconnect: true})
	f.keepIDE, d.tl = false, nil
	if err != nil || !f.running[cloneV.ID] {
		t.Fatalf("err %v, running %v", err, f.running[cloneV.ID])
	}
	if s := said.String(); !strings.Contains(s, "VM "+cloneV.ID+": HCI kept the disk on emulated IDE") || strings.Contains(s, "set to VirtIO") {
		t.Fatalf("the record: %s", s)
	}
	if !cloneV.IDEKept || !strings.Contains(cloneV.DiskNote, "Support VirtIO") {
		t.Fatalf("the VM's record: %+v", cloneV)
	}

	// As HCI does it (winAsHCI). A Windows VM switched from the copy's
	// guest type with VirtIO stays on VirtIO although HCI shows "Support
	// VirtIO" as off: no warning, a plain line for the operator, and the
	// edits that follow (the source's MAC addresses) do not send that
	// "no" back, which would move the disk to IDE for real.
	win := "Microsoft Windows Server 2003 (64-bit)"
	cv, err := d.CloneForTest(vm, "mig_c1-testwv")
	if err != nil {
		t.Fatal(err)
	}
	said.Reset()
	f.winAsHCI, d.tl = true, trace.New(trace.Options{Stderr: &said})
	err = d.BootDisk(cv, dest.BootOptions{Start: true, Virtio: true, OS: win, Disconnect: true, MACs: []string{"fe:fc:fe:00:00:77"}})
	if err != nil || !f.running[cv.ID] {
		t.Fatalf("err %v, running %v\n%s", err, f.running[cv.ID], said.String())
	}
	cfgv, _ := c.config(cv.ID)
	if shown, _ := scalar(cfgv["use_vblk"]); shown != "no" || f.realBus[cv.ID] != "yes" {
		t.Fatalf("shown %q, really %q", shown, f.realBus[cv.ID])
	}
	if cv.IDEKept || cv.DiskNote != "" || !strings.Contains(cv.DiskHint, "do not save a change") || !strings.Contains(said.String(), "set to VirtIO") || strings.Contains(said.String(), "emulated IDE") {
		t.Fatalf("a Windows VM on VirtIO: %+v\n%s", cv, said.String())
	}
	if !strings.Contains(said.String(), "given the source's MAC addresses") {
		t.Fatalf("the MAC edit did not run, so it proved nothing: %s", said.String())
	}

	// Back on the boot image (a copy taken up again after the switch): the
	// VM gets the copy's guest type and VirtIO by name, not the "no" HCI
	// shows, which would put its disks on IDE for the copy.
	f.isos, d.p["iso"] = []string{"custom.iso"}, "custom.iso"
	said.Reset()
	err = d.Reimage(cv)
	f.isos = nil
	delete(d.p, "iso")
	if err != nil {
		t.Fatal(err)
	}
	cfgv, _ = c.config(cv.ID)
	if gt, _ := scalar(cfgv["ostype"]); gt != copyOSType || f.realBus[cv.ID] != "yes" || !f.running[cv.ID] {
		t.Fatalf("back on the boot image: guest type %s, really %q, running %v", gt, f.realBus[cv.ID], f.running[cv.ID])
	}
	// It was started with its cards disconnected: the boot image needs the
	// network to report in (lab, 2026-12-10), so they are connected again.
	nets := 0
	for k, v := range cfgv {
		if s, ok := v.(string); ok && isSlot(k, "net") {
			nets++
			if strings.Contains(s, "connect=off") {
				t.Fatalf("back on the boot image with card %s still disconnected: %s", k, s)
			}
		}
	}
	if nets == 0 || !strings.Contains(said.String(), "connected again") {
		t.Fatalf("cards %d, the record: %s", nets, said.String())
	}

	// A VM whose disk was on IDE before: HCI refuses VirtIO for the
	// Windows guest type. One with more disks than IDE shows keeps the
	// copy's guest type and VirtIO, and says so; one that fits on IDE
	// stays on IDE with its own guest type.
	for _, must := range []bool{true, false} {
		cw, err := d.CloneForTest(vm, fmt.Sprintf("mig_c1-testw%v", must))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.edit(cw.ID, map[string]string{"use_vblk": "no"}); err != nil {
			t.Fatal(err)
		}
		said.Reset()
		err = d.BootDisk(cw, dest.BootOptions{Start: true, Virtio: true, MustVirtio: must, OS: win, Disconnect: true})
		if err != nil || !f.running[cw.ID] {
			t.Fatalf("must %v: err %v, running %v", must, err, f.running[cw.ID])
		}
		cfg, _ := c.config(cw.ID)
		gt, _ := scalar(cfg["ostype"])
		if must && (gt != copyOSType || f.realBus[cw.ID] != "yes" || cw.IDEKept || !strings.Contains(cw.DiskNote, "keeps the guest type") || !strings.Contains(said.String(), "keeps the guest type")) {
			t.Fatalf("more disks than IDE shows: guest type %s, really %q, %+v\n%s", gt, f.realBus[cw.ID], cw, said.String())
		}
		if !must && (gt == copyOSType || f.realBus[cw.ID] != "no" || !cw.IDEKept || !strings.Contains(cw.DiskNote, "emulated IDE")) {
			t.Fatalf("fits on IDE: guest type %s, really %q, %+v", gt, f.realBus[cw.ID], cw)
		}
	}
	f.winAsHCI, d.tl = false, nil

	// A platform that leaves the card connected: the test VM is not started.
	clone2, err := d.CloneForTest(vm, "mig_c1-test2")
	if err != nil {
		t.Fatal(err)
	}
	f.keepNet = true
	err = d.BootDisk(clone2, dest.BootOptions{Start: true, OS: spec.OS, Disconnect: true})
	f.keepNet = false
	if err == nil || !strings.Contains(err.Error(), "not started") || f.running[clone2.ID] {
		t.Fatalf("a test VM whose card stayed connected: err %v, running %v", err, f.running[clone2.ID])
	}

	// A clone that comes out as BIOS is set right before it is used.
	f.cloneAsBIOS = true
	clone3, err := d.CloneForTest(vm, "mig_c1-test3")
	f.cloneAsBIOS = false
	if err != nil {
		t.Fatal(err)
	}
	if cfg, _ := c.config(clone3.ID); !cfg.UEFI() {
		t.Fatal("a clone that came out as BIOS was left so")
	}

	// A refusal is said in HCI's words and leaves nothing behind.
	f.failClone = "The name already exists"
	n := len(f.vms)
	if _, err := d.CloneForTest(vm, "mig_c1-test"); err == nil || !strings.Contains(err.Error(), "The name already exists") || len(f.vms) != n {
		t.Fatalf("refused clone: %v (%d VMs, were %d)", err, len(f.vms), n)
	}
}

func TestCardConnect(t *testing.T) {
	for in, want := range map[string]string{
		"e1000=FE:FC:FE:00:00:01,peer_device_id=x,connect=on,qos_enable=0": "e1000=FE:FC:FE:00:00:01,peer_device_id=x,connect=off,qos_enable=0",
		"virtio=FE:FC:FE:00:00:01,peer_device_id=x":                        "virtio=FE:FC:FE:00:00:01,peer_device_id=x,connect=off",
		"e1000=FE:FC:FE:00:00:01,connect=off":                              "e1000=FE:FC:FE:00:00:01,connect=off",
	} {
		if got := cardConnect(in, false); got != want {
			t.Errorf("cardConnect(%q) = %q, want %q", in, got, want)
		}
	}
}
