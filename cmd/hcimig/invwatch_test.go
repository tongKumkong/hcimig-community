package main

import (
	"errors"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/scp"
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

// A look that nobody asked for may be the light one of the platform; the one
// that the manager asks for is whole.
func TestInvWatchLightLook(t *testing.T) {
	whole, light := 0, 0
	count := func(n *int) func() (*inventory.Machine, error) {
		return func() (*inventory.Machine, error) { *n++; return &inventory.Machine{Hostname: "db1"}, nil }
	}
	w := &invWatch{take: count(&whole), look: count(&light)}
	at := time.Unix(1_800_000_000, 0)
	w.registered(&inventory.Machine{Hostname: "db1"}, at)
	at = at.Add(invEvery)
	if w.due(at); whole != 0 || light != 1 {
		t.Fatalf("not asked: %d whole, %d light", whole, light)
	}
	w.now()
	if m, _ := w.due(at); m == nil || whole != 1 || light != 1 {
		t.Fatalf("asked: %d whole, %d light", whole, light)
	}
}

// The readers of one connection share a pace: a thousand VMs at rest are one look in ten
// seconds, not three in one, also when all of their readers started at once, and each of
// them still looks. (The lab, 2026-12-27: an SCP takes one to three seconds for a look.)
func TestReadersShareThePlatform(t *testing.T) {
	const n, every = 1000, 10000 * time.Second // the manager's word for so many (restpace.go)
	t0, looks := time.Unix(1_800_000_000, 0), 0
	cur := &inventory.Machine{Hostname: "vm", Disks: []inventory.Disk{{Name: "disk0", Size: 1 << 30}}}
	ws, by := make([]*invWatch, n), make([]int, n)
	for i := range ws {
		i := i
		ws[i] = &invWatch{take: func() (*inventory.Machine, error) { looks++; by[i]++; return cur, nil }}
		ws[i].registered(cur, t0)
		ws[i].pace(every)
	}
	most := 0
	for at := time.Duration(0); at < 24*time.Hour; at += 10 * time.Minute {
		was := looks
		for p := time.Duration(0); p < 10*time.Minute; p += 20 * time.Second { // its polls
			for _, w := range ws {
				w.due(t0.Add(at + p))
			}
		}
		if looks-was > most {
			most = looks - was
		}
		if at == 0 && looks > 2*30 {
			t.Errorf("%d looks in the first ten minutes after their start", looks)
		}
	}
	if day := 24 * 360; looks > day || looks < day*9/10 {
		t.Errorf("%d looks in a day, one in ten seconds are %d", looks, day)
	}
	if most > 100 { // 60 of them, as they fall
		t.Errorf("%d looks in ten minutes", most)
	}
	for i, k := range by {
		if k < 7 {
			t.Fatalf("reader %d looked %d times in a day", i, k)
		}
	}
	// One that is asked looks at once; a copy that was refused for the disks waits for the
	// word that they fit, and few machines are in that state.
	w, at := ws[0], t0.Add(24*time.Hour)
	was := looks
	w.now()
	if m, _ := w.due(at); m == nil || looks != was+1 {
		t.Errorf("asked: %d looks", looks-was)
	}
	w.diskSetRefused()
	if m, _ := w.due(at.Add(time.Second)); m == nil || looks != was+2 {
		t.Errorf("right after the refusal: %d looks", looks-was)
	}
	if w.due(at.Add(time.Second + invEvery)); looks != was+3 {
		t.Errorf("five minutes after it: %d looks", looks-was)
	}
	// An older manager says nothing of it.
	w.copyStarts()
	w.pace(0)
	if w.due(at.Add(time.Second + 2*invEvery)); looks != was+4 {
		t.Errorf("with an older manager: %d looks", looks-was)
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

// A look the platform refuses the sign-in for is the last one: every
// further look would be one more failure on the account all readers of the
// connection share. What it said goes to the manager once; a busy reader is
// not ended for a new sign-in, an idle one is.
func TestRefusedLookIsTheLastOne(t *testing.T) {
	takes := 0
	var fail error
	w := &invWatch{
		take: func() (*inventory.Machine, error) { takes++; return &inventory.Machine{Hostname: "db1"}, fail },
		idle: func() bool { return true },
	}
	t0 := time.Unix(1_800_000_000, 0)
	w.registered(&inventory.Machine{Hostname: "db1"}, t0)
	// A server that does not answer is no refusal: looked at again.
	fail = errors.New("connection reset")
	at := t0.Add(invEvery)
	w.due(at)
	if w.signInRefused() != "" || takes != 1 {
		t.Fatalf("a network fault was taken for a refusal: %q", w.signInRefused())
	}
	fail = &scp.SignInRefused{Err: errors.New("SCP refused the sign-in of user \"svc\"")}
	for i := 1; i <= 288; i++ { // a day of looks
		w.due(at.Add(time.Duration(i) * invEvery))
	}
	if takes != 2 {
		t.Fatalf("%d sign-ins in a day after the refusal, want the one that was refused", takes-1)
	}
	if w.signInRefused() == "" {
		t.Fatal("the manager is not told")
	}
	w.signInSaid()
	w.now() // even when the manager asks for a look
	if w.due(at.Add(1000 * invEvery)); takes != 2 || w.signInRefused() != "" {
		t.Fatalf("looked again (%d) or said again", takes)
	}
	// Told by the manager because another reader was refused.
	other := &invWatch{take: func() (*inventory.Machine, error) { t.Fatal("a held reader looked"); return nil, nil }}
	other.registered(&inventory.Machine{}, t0)
	other.hold()
	other.due(t0.Add(10 * invEvery))
}

func TestNewSignInWaitsForTheCopy(t *testing.T) {
	old := readerExit
	defer func() { readerExit = old }()
	ended := 0
	readerExit = func(int) { ended++ }
	c, st := &mgrClient{}, &agentBusy{running: true}
	renewIfIdle(c, st, &passSource{})
	st.renew = true
	if renewIfIdle(c, st, &passSource{}); ended != 0 {
		t.Fatal("a running copy was ended for a new sign-in")
	}
	st.running = false
	if renewIfIdle(c, st, &passSource{}); ended != 1 {
		t.Fatal("not started again once the copy was over")
	}
}

// A look that takes long (a busy disk) keeps no poll waiting: an order may be there. What
// it saw goes with a later one; what the manager asked for is waited for longer.
func TestASlowLookKeepsNoOrderWaiting(t *testing.T) {
	most, asked := lookMost, askedMost
	defer func() { lookMost, askedMost = most, asked }()
	lookMost, askedMost = 20*time.Millisecond, 5*time.Second
	go1, changed := make(chan struct{}), &inventory.Machine{Hostname: "db1", Notes: []string{"changed"}}
	idle, takes := true, 0
	w := &invWatch{take: func() (*inventory.Machine, error) { takes++; <-go1; c := *changed; return &c, nil }, idle: func() bool { return idle }}
	at := time.Unix(1_800_000_000, 0)
	w.registered(&inventory.Machine{Hostname: "db1"}, at)
	at = at.Add(invEvery)
	for i := 0; i < 3; i++ {
		t0 := time.Now()
		if m, _ := w.due(at); m != nil || time.Since(t0) > 2*time.Second {
			t.Fatalf("poll %d waited %s for a look under way: %v", i+1, time.Since(t0), m)
		}
	}
	close(go1)
	<-w.run.done
	m, b := w.due(at)
	if m == nil || len(m.Notes) != 1 || takes != 1 {
		t.Fatalf("what the look saw did not go with the next poll: %v after %d looks", m, takes)
	}
	w.delivered(b)
	if m, _ := w.due(at.Add(time.Second)); m != nil || takes != 1 {
		t.Fatalf("looked again at once: %v, %d looks", m, takes)
	}

	// Asked for by the manager: waited for.
	go1 = make(chan struct{})
	w.now()
	go func(c chan struct{}) { time.Sleep(100 * time.Millisecond); close(c) }(go1)
	if m, _ := w.due(at.Add(2 * time.Second)); m == nil || takes != 2 {
		t.Fatalf("the look the manager asked for did not go with this poll (%d looks)", takes)
	}

	// A copy begins during a look: it waits for its end, nothing of it is sent
	// meanwhile, and the machine is looked at again after the copy.
	go1, lookMost = make(chan struct{}), time.Millisecond
	at = at.Add(3 * invEvery)
	w.due(at)
	idle = false
	settled := make(chan struct{})
	go func() { w.settle(); close(settled) }()
	select {
	case <-settled:
		t.Fatal("the copy began while the look still ran")
	case <-time.After(50 * time.Millisecond):
	}
	close(go1)
	<-settled
	if m, _ := w.due(at); m != nil {
		t.Fatal("sent during the copy")
	}
	idle, lookMost = true, 5*time.Second
	changed = &inventory.Machine{Hostname: "db1", Notes: []string{"changed during the copy"}}
	if m, _ := w.due(at.Add(time.Second)); m == nil || m.Notes[0] != changed.Notes[0] || takes != 4 {
		t.Fatalf("not looked at after the copy (%d looks): %v", takes, m)
	}

	// After a final copy the next order takes this machine off: no look of its own accord.
	w.next = time.Time{}
	w.finalOver()
	if m, _ := w.due(time.Now()); m != nil || takes != 4 {
		t.Fatalf("looked right after the final copy (%d looks)", takes)
	}
}
