package main

import "testing"

// Which passes give way to the machine's own programs at the disk: those that
// read a machine at work. Not a final pass, which its applications wait for,
// not a machine whose copies run at normal priority, and nothing that reads
// from outside or on a machine started from the boot image.
func TestWhichPassYields(t *testing.T) {
	for _, c := range []struct {
		name string
		a    agentFlags
		boot bool
		want bool
	}{
		{name: "this machine", want: true},
		{name: "a Hyper-V host", a: agentFlags{hyperv: true}, want: true},
		{name: "a final pass", a: agentFlags{final: true}},
		{name: "normal priority chosen", a: agentFlags{normalPrio: true}},
		{name: "writes are paused for the copy", a: agentFlags{freeze: true}},
		{name: "started from the boot image", boot: true},
		{name: "a VMware VM", a: agentFlags{vsphere: "192.0.2.10"}},
		{name: "a Nutanix VM", a: agentFlags{nutanix: "192.0.2.10"}},
		{name: "an SCP VM", a: agentFlags{scp: "192.0.2.10"}},
		{name: "image files", a: agentFlags{images: multi{"disk.img"}}},
	} {
		if c.boot {
			t.Setenv("HCIMIG_BOOT_IMAGE", "1")
		} else {
			t.Setenv("HCIMIG_BOOT_IMAGE", "")
		}
		if got := c.a.sendOptions(nil).Yield; got != c.want {
			t.Errorf("%s: gives way %v, want %v", c.name, got, c.want)
		}
	}
}
