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

// Readers of a VM through its platform look at it again too, also when a
// collector started them (the lab, 2026-12-10: a disk added to the VM was
// never known to its vSphere reader); image files do not change by
// themselves.
func TestPlatformReadersLookAgain(t *testing.T) {
	for name, a := range map[string]*agentFlags{
		"vSphere by a collector": {vsphere: "https://vc", via: "c1"}, "vSphere by hand": {vsphere: "https://vc"},
		"Hyper-V": {hyperv: true, via: "c1"}, "Nutanix": {nutanix: "https://pc", via: "c1"}, "SCP": {scp: "https://scp", via: "c1"},
	} {
		if !platformReader(a) {
			t.Errorf("%s: does not look at its VM again", name)
		}
	}
	if platformReader(&agentFlags{images: multi{"/x.img"}}) || platformReader(&agentFlags{}) {
		t.Error("image files or the machine's own disks taken for a platform reader")
	}
}

// F4: the manager asks for a look before it makes a job: the next poll
// carries the inventory at once, also when nothing changed.
func TestInvWatchAskedNow(t *testing.T) {
	cur := &inventory.Machine{Hostname: "vm1", Disks: []inventory.Disk{{Name: "disk0", Size: 1 << 30}}}
	takes := 0
	w := &invWatch{take: func() (*inventory.Machine, error) { takes++; c := *cur; return &c, nil }}
	t0 := time.Unix(1_800_000_000, 0)
	w.registered(cur, t0)
	w.now()
	m, b := w.due(t0.Add(time.Second))
	if m == nil || takes != 1 {
		t.Fatalf("asked: nothing sent (%d looks)", takes)
	}
	w.delivered(b)
	if m, _ := w.due(t0.Add(2 * time.Second)); m != nil {
		t.Fatal("asked once, answered once")
	}
}

// N1, the lab 2026-12-11 (release 142): after a copy refused for its disks
// the set seen then goes to the manager at once, and every look after it,
// changed or not, until the next copy: a disk added and removed between two
// looks reads as "no change" otherwise and the job is never told that the
// disks fit again. A healthy reader sends nothing more than before.
func TestInvWatchAfterADiskSetRefusal(t *testing.T) {
	two := []inventory.Disk{{Name: "Hard disk SCSI 0:0", Size: 40 << 30}, {Name: "Hard disk SCSI 0:1", Size: 64 << 20}}
	three := append(append([]inventory.Disk{}, two...), inventory.Disk{Name: "Hard disk SCSI 0:2", Size: 1 << 30})
	cur := &inventory.Machine{Hostname: "deb", Disks: two}
	w := &invWatch{take: func() (*inventory.Machine, error) { c := *cur; return &c, nil }}
	t0 := time.Unix(1_800_000_000, 0)
	w.registered(cur, t0)
	// Healthy, unchanged: nothing at each look.
	at := t0
	for i := 0; i < 3; i++ {
		at = at.Add(invEvery)
		if m, _ := w.due(at); m != nil {
			t.Fatalf("look %d: an unchanged inventory was sent", i)
		}
	}
	// A disk added, the copy refused before the next look: sent at once.
	cur = &inventory.Machine{Hostname: "deb", Disks: three}
	at = at.Add(time.Minute)
	w.diskSetRefused()
	m, b := w.due(at)
	if m == nil || len(m.Disks) != 3 {
		t.Fatalf("the refused set was not sent at once: %+v", m)
	}
	w.delivered(b)
	// Removed again; and later unchanged: each look is sent.
	cur = &inventory.Machine{Hostname: "deb", Disks: two}
	at = at.Add(invEvery)
	if m, b = w.due(at); m == nil || len(m.Disks) != 2 {
		t.Fatalf("the look after the removal: %+v", m)
	}
	w.delivered(b)
	at = at.Add(invEvery)
	if m, b = w.due(at); m == nil {
		t.Fatal("an unchanged look after a refusal was not sent")
	}
	w.delivered(b)
	// Not more often than the looks.
	if m, _ := w.due(at.Add(time.Minute)); m != nil {
		t.Fatal("sent between two looks")
	}
	// A copy starts: as before.
	w.copyStarts()
	at = at.Add(invEvery)
	if m, _ := w.due(at); m != nil {
		t.Fatal("an unchanged inventory was sent after the next copy started")
	}
}
