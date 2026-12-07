package main

import (
	"errors"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// The agent looks at its machine again while it waits, and says so only
// when something differs from what the manager has.
func TestInvWatch(t *testing.T) {
	cur := &inventory.Machine{Hostname: "db1", Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30}}, Notes: []string{"md RAID set md0 (raid1, 2 of 2 members: sdb1, sdc1; state clean)"}}
	var takes int
	var fail error
	idle := true
	w := &invWatch{
		take: func() (*inventory.Machine, error) { takes++; c := *cur; return &c, fail },
		idle: func() bool { return idle },
	}
	t0 := time.Unix(1_800_000_000, 0)
	if m, _ := w.due(t0); m != nil || takes != 0 {
		t.Fatalf("before the registration nothing is sent (%v, %d looks)", m, takes)
	}
	w.registered(cur, t0)
	if m, _ := w.due(t0.Add(invEvery - time.Second)); m != nil || takes != 0 {
		t.Fatalf("looked before it was time (%d looks)", takes)
	}
	// Time to look, nothing changed: looked, not sent.
	if m, _ := w.due(t0.Add(invEvery)); m != nil || takes != 1 {
		t.Fatalf("unchanged inventory sent, or not looked at (%v, %d looks)", m, takes)
	}
	// A set lost a member: sent at the next look, and again until delivered.
	cur = &inventory.Machine{Hostname: "db1", Disks: cur.Disks, Notes: []string{"md RAID set md0 (raid1, 1 of 2 members: sdb1; faulty: sdc1; state clean)"}}
	if m, _ := w.due(t0.Add(invEvery + time.Minute)); m != nil {
		t.Fatal("looked again before the next time")
	}
	at := t0.Add(2 * invEvery)
	m, b := w.due(at)
	if m == nil || len(m.Notes) != 1 || m.Notes[0] != cur.Notes[0] {
		t.Fatalf("the changed inventory was not handed over: %+v", m)
	}
	at = at.Add(invEvery)
	if m2, _ := w.due(at); m2 == nil {
		t.Fatal("an inventory the manager did not get must be offered again")
	}
	w.delivered(b)
	at = at.Add(invEvery)
	if m, _ := w.due(at); m != nil {
		t.Fatal("sent again after the manager took it")
	}
	// While a copy runs the machine is not looked at.
	idle = false
	n := takes
	at = at.Add(invEvery)
	if m, _ := w.due(at); m != nil || takes != n {
		t.Fatalf("looked while a copy ran (%d looks)", takes-n)
	}
	idle = true
	// A look that fails changes nothing and is tried again later.
	fail = errors.New("cannot list the disks")
	if m, _ := w.due(at); m != nil || takes != n+1 {
		t.Fatalf("failed look: %v, %d looks", m, takes-n)
	}
	fail = nil
	if m, _ := w.due(at.Add(time.Second)); m != nil || takes != n+1 {
		t.Fatal("tried again at once after a failure")
	}
}

func TestOwnDisks(t *testing.T) {
	if !ownDisks(&agentFlags{}) {
		t.Fatal("an agent in the machine itself reads its own disks")
	}
	for name, a := range map[string]*agentFlags{
		"image files": {images: multi{"/x.img"}}, "vSphere": {vsphere: "https://vc"}, "Hyper-V": {hyperv: true},
		"Nutanix": {nutanix: "https://pc"}, "SCP": {scp: "https://scp"}, "collector": {via: "c1"},
	} {
		if ownDisks(a) {
			t.Errorf("%s: not this machine's own disks", name)
		}
	}
}
