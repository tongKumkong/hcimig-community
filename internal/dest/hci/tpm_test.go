package hci

import (
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// A source with a TPM gets a VM with "Enable TPM 2.0" (tpm_enabled 1); a
// source without one, or that cannot say, gets the VM it got before. The
// switch to the VM's own disk, a reimage and a test copy keep the TPM.
func TestNewVMTPM(t *testing.T) {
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
	// What varies from one VM to the next (its addresses) is left out.
	fixed := func(fm map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range fm {
			if !isSlot(k, "net") && !strings.HasPrefix(k, "ip_") && !strings.HasPrefix(k, "ip6_") {
				out[k] = v
			}
		}
		return out
	}
	forms := map[string]map[string]string{}
	vms := map[string]*dest.VM{}
	for _, tpm := range []string{"2.0", "1.2", "none", ""} {
		m := &inventory.Machine{CPUs: 2, MemoryMB: 4096, Firmware: "uefi", TPM: tpm, OS: "Microsoft Windows 11 Pro",
			Disks: []inventory.Disk{{Size: 12 << 30}}, NICs: []inventory.NIC{{MAC: "00:15:5d:00:00:01"}}}
		vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, dest.SpecFor(m, "mig_w11", false))
		if err != nil {
			t.Fatal(err)
		}
		forms[tpm], vms[tpm] = fixed(form), vm
		want := map[bool]string{true: "1", false: "0"}[tpm == "2.0" || tpm == "1.2"]
		if form["tpm_enabled"] != want {
			t.Errorf("source TPM %q: tpm_enabled %q, want %q", tpm, form["tpm_enabled"], want)
		}
	}
	// No TPM, or not known: the very same create call.
	if !reflect.DeepEqual(forms["none"], forms[""]) {
		t.Errorf("not known and none differ:\n%v\n%v", forms["none"], forms[""])
	}
	delete(forms["2.0"], "tpm_enabled")
	delete(forms["none"], "tpm_enabled")
	if !reflect.DeepEqual(forms["2.0"], forms["none"]) {
		t.Errorf("a TPM changed more than tpm_enabled:\n%v\n%v", forms["2.0"], forms["none"])
	}
	// Every later edit sends the TPM back as read.
	vm := vms["2.0"]
	f.edits = nil
	if err := d.BootDisk(vm, dest.BootOptions{OS: "Microsoft Windows 11 Pro", Virtio: true, NICModel: "virtio"}); err != nil {
		t.Fatal(err)
	}
	f.isos, d.p["iso"] = []string{"custom.iso"}, "custom.iso"
	err = d.Reimage(vm)
	f.isos = nil
	delete(d.p, "iso")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.edits) == 0 {
		t.Fatal("no edit was made")
	}
	for i, e := range f.edits {
		if e.Get("tpm_enabled") != "1" {
			t.Errorf("edit %d carried tpm_enabled %q", i, e.Get("tpm_enabled"))
		}
	}
	if cfg, _ := c.config(vm.ID); cfg["tpm_enabled"] != "1" {
		t.Errorf("after the edits tpm_enabled is %v", cfg["tpm_enabled"])
	}
	f.clones = nil
	if _, err := d.CloneForTest(vm, "mig_w11-test"); err != nil {
		t.Fatal(err)
	}
	if len(f.clones) != 1 || f.clones[0]["edit_param"].(map[string]interface{})["tpm_enabled"] != "1" {
		t.Errorf("the test copy: %v", f.clones)
	}
}

// An HCI that refuses the VM because of its TPM: the error says that the
// VM was asked with one and what to do.
func TestNewVMTPMRefused(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c}
	st, _ := c.pickStorage("DS1")
	nw, _ := c.pickNetwork("DefaultEdge")
	f.failCreate = "Parameter verification failed"
	for _, tpm := range []bool{true, false} {
		spec := &dest.VMSpec{Name: "a", CPUs: 1, MemoryMB: 512, Firmware: "bios", DiskBus: "virtio", DiskMB: []int64{1024}, TPM: tpm}
		_, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
		if err == nil || strings.Contains(err.Error(), "TPM 2.0") != tpm || !strings.Contains(err.Error(), "Parameter verification failed") {
			t.Errorf("TPM %v: %v", tpm, err)
		}
	}
}
