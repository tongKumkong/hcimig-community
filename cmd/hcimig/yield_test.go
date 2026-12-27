package main

import (
	"testing"

	"hcimig/internal/proto"
)

// Which passes give way to the machine's own programs at the disk: those that
// read a machine at work. Not a final pass, which its applications wait for,
// not a machine whose copies run at normal priority, and nothing that reads
// from outside or on a machine started from the boot image. The link to the new
// VM is another matter: others need it wherever the copy is read.
func TestWhichPassYields(t *testing.T) {
	for _, c := range []struct {
		name string
		a    agentFlags
		boot bool
		want bool
		link proto.Manner
	}{
		{name: "this machine", want: true, link: proto.GiveWay},
		{name: "a Hyper-V host", a: agentFlags{hyperv: true}, want: true, link: proto.GiveWay},
		{name: "a final pass", a: agentFlags{final: true}, link: proto.GiveHalf},
		{name: "normal priority chosen", a: agentFlags{normalPrio: true}, link: proto.TakeAll},
		{name: "a final pass, normal priority chosen", a: agentFlags{final: true, normalPrio: true}, link: proto.TakeAll},
		{name: "writes are paused for the copy", a: agentFlags{freeze: true}, link: proto.GiveHalf},
		{name: "started from the boot image", boot: true, link: proto.GiveWay},
		{name: "a VMware VM", a: agentFlags{vsphere: "192.0.2.10"}, link: proto.GiveWay},
		{name: "a VMware VM, normal priority chosen", a: agentFlags{vsphere: "192.0.2.10", normalPrio: true}, link: proto.TakeAll},
		{name: "a Nutanix VM", a: agentFlags{nutanix: "192.0.2.10"}, link: proto.GiveWay},
		{name: "an SCP VM", a: agentFlags{scp: "192.0.2.10"}, link: proto.GiveWay},
		{name: "image files", a: agentFlags{images: multi{"disk.img"}}, link: proto.GiveWay},
	} {
		if c.boot {
			t.Setenv("HCIMIG_BOOT_IMAGE", "1")
		} else {
			t.Setenv("HCIMIG_BOOT_IMAGE", "")
		}
		o := c.a.sendOptions(nil)
		if o.Yield != c.want {
			t.Errorf("%s: gives way %v, want %v", c.name, o.Yield, c.want)
		}
		if o.Line != c.link {
			t.Errorf("%s: shares the link as %d, want %d", c.name, o.Line, c.link)
		}
	}
}
