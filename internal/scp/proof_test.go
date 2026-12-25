package scp

import (
	"context"
	"testing"
	"time"
)

// SCP names a VM before it makes it: its record proves the creation only when
// the VM is off and has all that it was asked with.
func TestVMMadeOnlyWhenWhole(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	spec := ConfigSpec{DiskMB: []int64{20480}, Cards: []ConfigCard{{}}, CDs: []CDPath{{}}}
	p := c.vmMade(acmpID, spec)
	if p.still != c.settled() {
		t.Errorf("looked at after %s", p.still)
	}
	rec := f.server(acmpID)
	look := func() bool {
		t.Helper()
		there, seen, err := p.look(ctx(t))
		if err != nil || seen == "" {
			t.Fatalf("%q, %v", seen, err)
		}
		return there
	}
	if !look() {
		t.Fatal("a VM that is made was not taken as made")
	}
	for field, half := range map[string]interface{}{"status": "creating", "disks": []interface{}{}, "networks": []interface{}{},
		"cdroms": []interface{}{map[string]interface{}{"id": "ide2"}}} {
		f.mu.Lock()
		was := rec[field]
		rec[field] = half
		f.mu.Unlock()
		if want := field == "cdroms"; look() != want { // one drive was asked for, one is there
			t.Errorf("%s = %v: made is not %v", field, half, want)
		}
		f.mu.Lock()
		rec[field] = was
		f.mu.Unlock()
	}
	spec.CDs = append(spec.CDs, CDPath{})
	if p = c.vmMade(acmpID, spec); look() {
		t.Error("a VM with one of its two CD drives was taken as made")
	}
	if c.vmMade("", spec) != nil {
		t.Error("a VM that SCP did not name can be looked at")
	}
}

func TestCardsAre(t *testing.T) {
	net := Card{VIFID: "net0", MAC: "00:50:56:AA:BB:01", Model: "virtio", Connected: true, SwitchID: "dvs"}
	sub := Card{VIFID: "net0", MAC: "00:50:56:AA:BB:01", Model: "virtio", Connected: true, VPCID: "vpc", SubnetID: "sub", IP: "192.0.2.5"}
	with := func(c Card, f func(*Card)) Card { f(&c); return c }
	for _, k := range []struct {
		name       string
		have, want Card
		same       bool
	}{
		{"as asked", net, net, true},
		{"another way to write a MAC", with(net, func(c *Card) { c.MAC = "00-50-56-aa-bb-01" }), net, true},
		{"the old MAC", with(net, func(c *Card) { c.MAC = "FE:FC:FE:00:00:01" }), net, false},
		{"the old model", with(net, func(c *Card) { c.Model = "e1000" }), net, false},
		{"another card", with(net, func(c *Card) { c.VIFID = "net1" }), net, false},
		{"still connected", net, with(net, func(c *Card) { c.Connected = false }), false},
		{"still on the switch", net, sub, false},
		{"on the subnet", sub, sub, true},
		{"on the subnet, SCP leaves the VPC and the address out", with(sub, func(c *Card) { c.VPCID, c.IP = "", "" }), sub, true},
		{"on another subnet", with(sub, func(c *Card) { c.SubnetID = "sub2" }), sub, false},
		{"with another address", with(sub, func(c *Card) { c.IP = "192.0.2.9" }), sub, false},
	} {
		if got := cardsAre(Server{Cards: []Card{k.have}}, []Card{k.want}); got != k.same {
			t.Errorf("%s: %v", k.name, got)
		}
	}
}

// A task that works decides alone: what SCP shows is not even looked at.
func TestATaskThatWorksDecides(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	c.leaves.Store(true)
	f.mu.Lock()
	f.tasks["works"], f.tasks["stays"] = &fakeTask{left: 3, status: "finish", desc: "Modified"}, &fakeTask{status: "waiting"}
	f.mu.Unlock()
	looked := 0
	p := &proof{still: time.Minute, look: func(context.Context) (bool, string, error) { looked++; return true, "", nil }}
	if said, err := c.follow(ctx(t), "works", p); err != nil || said != "Modified" || looked != 0 || p.held {
		t.Errorf("%q, %v, %d looks", said, err, looked)
	}
	// It is also seen that this SCP ends its tasks, and that it does not.
	if c.leaves.Load() || c.editStill() != c.settled() {
		t.Error("an SCP whose task ended is still taken for one that leaves them")
	}
	p.still = 0
	if _, err := c.follow(ctx(t), "stays", p); err != nil || !p.held || !c.leaves.Load() || c.editStill() != c.soon() {
		t.Errorf("%v, held %v, leaves %v", err, p.held, c.leaves.Load())
	}
}
