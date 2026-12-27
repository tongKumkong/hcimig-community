package vmware

import (
	"testing"

	"hcimig/internal/inventory"
)

// config.uuid has the bytes of the hardware id in their order; Windows turns the first
// three groups, a Linux only on a table of SMBIOS 2.6 or later. That table comes with
// hardware version 13, unless the VM was raised to it in vCenter.
func TestHardwareIDOfAVM(t *testing.T) {
	const written, turned = "4219a07a-feee-d509-5fb8-4b7e5c2d92c5", "7aa01942-eefe-09d5-5fb8-4b7e5c2d92c5"
	flag := func(key, v string) map[string]string {
		return map[string]string{"config.extraConfig": val("ArrayOfOptionValue", `<OptionValue xsi:type="OptionValue"><key>svga.present</key><value xsi:type="xsd:string">TRUE</value></OptionValue>`+
			`<OptionValue xsi:type="OptionValue"><key>`+key+`</key><value xsi:type="xsd:string">`+v+`</value></OptionValue>`)}
	}
	const linux = "Ubuntu Linux (64-bit)"
	for _, c := range []struct {
		name, guest, hwv, uuid string
		more                   map[string]string
		shown                  string // what its system shows
		give                   string // what the new VM is given for that
		old                    bool
	}{
		{name: "Windows", hwv: "vmx-19", uuid: written, shown: turned, give: turned},
		{name: "Windows on an old version", hwv: "vmx-11", uuid: written, shown: turned, give: turned, old: true},
		{name: "Linux", guest: linux, hwv: "vmx-19", uuid: written, shown: turned, give: turned},
		{name: "Linux on an old version", guest: linux, hwv: "vmx-11", uuid: written, shown: written, give: written, old: true},
		{name: "Linux, raised in vCenter", guest: linux, hwv: "vmx-19", uuid: written, more: flag("acpi.smbiosVersion2.7", "FALSE"), shown: written, give: written, old: true},
		{name: "Linux, raised and switched over", guest: linux, hwv: "vmx-19", uuid: written, more: flag("acpi.smbiosVersion2.7", "TRUE"), shown: turned, give: turned},
		{name: "none said", guest: linux, hwv: "vmx-19"},
	} {
		f := newFake(t)
		vm, _ := f.webVM("vm-1", "poweredOn")
		if vm.hwv, vm.uuid, vm.more = c.hwv, c.uuid, c.more; c.guest != "" {
			vm.guest = c.guest
		}
		m, err := connect(t, f).Inventory("vm-1")
		if err != nil {
			t.Fatal(c.name, err)
		}
		if m.ShownUUID() != c.shown || m.GiveUUID() != c.give || m.HardwareID == nil != (c.uuid == "") || m.HardwareID != nil && m.HardwareID.Old != c.old {
			t.Errorf("%s: shown %q, given %q, %+v", c.name, m.ShownUUID(), m.GiveUUID(), m.HardwareID)
		}
	}
	// vSphere Replication leaves its settings in the VM's configuration.
	for key, want := range map[string]string{"hbr_filter.gid": "vSphere Replication", "hbr_filter.pause": ""} {
		f := newFake(t)
		vm, _ := f.webVM("vm-1", "poweredOn")
		vm.more = flag(key, "GID-1f0a2b7c")
		if m, err := connect(t, f).Inventory("vm-1"); err != nil || m.SecondCopy != want {
			t.Errorf("%s: %+v %v", key, m, err)
		}
	}
	// The licence of a program that asks VMware for the id is written in that form.
	if m := (&inventory.Machine{OS: "Windows", HardwareID: inventory.VMwareHardwareID(written, 19)}); !m.HasUUID(written) || !m.HasUUID(turned) {
		t.Error("one of its two forms is not known")
	}
}
