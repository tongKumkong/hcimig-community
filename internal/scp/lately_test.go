package scp

import (
	"testing"
	"time"
)

// What the client keeps of a VM's record is gone by only for as long as no order of its own
// can have changed the VM.
func TestTheRecordOfAVMIsKeptUntilAnOrder(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	f.mu.Lock()
	f.server(acmpID)["advance_param"] = map[string]interface{}{"bios": map[string]interface{}{"bios_type": "BIOS"}, "boot_order": "cd"}
	f.mu.Unlock()
	know := func(when string, want bool) {
		t.Helper()
		if s, ok := c.Known(acmpID, time.Minute); ok != want || ok && s.ID != acmpID {
			t.Errorf("%s: %v %+v, want %v", when, ok, s, want)
		}
	}
	off := func(when string, want bool) {
		t.Helper()
		if got := c.SeenOff(acmpID, time.Minute); got != want {
			t.Errorf("%s: seen off %v, want %v", when, got, want)
		}
	}
	know("nothing was asked", false)
	off("nothing was asked", false)
	if _, err := c.Server(cx, acmpID); err != nil {
		t.Fatal(err)
	}
	know("after a look", true)
	off("after a look", true)
	if _, ok := c.Known(acmpID, 0); ok || c.SeenOff(acmpID, 0) {
		t.Error("too old, and gone by")
	}
	// An edit: its result is read back, and only that is known then. The VM is off as before.
	if _, err := c.Place(cx, acmpID, "grp-one-default", nil); err != nil {
		t.Fatal(err)
	}
	know("after an edit", false)
	off("after an edit", true)
	if _, err := c.SwitchToDisk(cx, acmpID, SwitchOptions{}); err != nil {
		t.Fatal(err)
	}
	know("after an edit that is read back", true)
	n := len(f.callsMatching("GET /janus/20220725/servers/" + acmpID))
	if _, err := c.SwitchToDisk(cx, acmpID, SwitchOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := len(f.callsMatching("GET /janus/20220725/servers/"+acmpID)) - n; got != 1 {
		t.Errorf("a second edit asked for the record %d times, want once, after it", got)
	}
	// A look that an order overtakes says nothing of the VM after it.
	c.lately.mu.Lock()
	before := *c.lately.vms[acmpID]
	c.lately.mu.Unlock()
	if err := c.Start(cx, acmpID); err != nil {
		t.Fatal(err)
	}
	know("after a start", false)
	off("after a start", false)
	c.lately.mu.Lock()
	if e := c.lately.vms[acmpID]; e.orders < before.orders+2 {
		t.Errorf("the start counts %d orders before it and %d after it: sent and ended are two", before.orders, e.orders)
	}
	c.lately.mu.Unlock()
}
