package main

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type pauseFake struct {
	mu       sync.Mutex
	released int
	expired  error
}

func (f *pauseFake) release() { f.mu.Lock(); f.released++; f.mu.Unlock() }
func (f *pauseFake) held() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.expired
}
func (f *pauseFake) n() int { f.mu.Lock(); defer f.mu.Unlock(); return f.released }

func parkFake(t *testing.T) *pauseFake {
	t.Helper()
	f := &pauseFake{}
	parkPause(tl().With("job1", 7), "job1", 7, f.release, f.held)
	t.Cleanup(func() { takePause(nil) })
	return f
}

// The order of the steps is the point: the manager is told while the
// network is there, the cards go down while nothing can be written, the
// writes are released only then, and everything that writes (the network
// service's own state, the removal, the shutdown) comes after.
func TestOffWhilePausedOrder(t *testing.T) {
	for _, c := range []struct {
		then      string
		uninstall bool
		want      string
	}{
		{"shutdown", true, "cards say:shutdown down release stay persist:shutdown uninstall shutdown"},
		{"disconnect", true, "cards say:disconnect down release stay persist:disconnect uninstall"},
		{"shutdown", false, "cards say:shutdown down release stay persist:shutdown shutdown"},
		{"disconnect", false, "cards say:disconnect down release stay persist:disconnect"},
	} {
		var got []string
		var mu sync.Mutex
		add := func(s string) { mu.Lock(); got = append(got, s); mu.Unlock() }
		f := &pauseFake{}
		parkPause(tl().With("job1", 7), "job1", 7, func() { add("release"); f.release() }, f.held)
		do := pausedOff{
			cards:    func() ([]string, error) { add("cards"); return []string{"eth0", "eth1"}, nil },
			say:      func(then string, cards []string) error { add("say:" + then); return nil },
			down:     func(cards []string) []string { add("down"); return nil },
			stay:     func() error { add("stay"); return nil },
			persist:  func(then string) error { add("persist:" + then); return nil },
			shutdown: func() error { add("shutdown"); return nil },
		}
		if c.uninstall {
			do.uninstall = func() { add("uninstall") }
		}
		if !offWhilePaused(tl().With("job1", 7), c.then, do) {
			t.Fatalf("%s: not carried out", c.then)
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%s (uninstall %v): %s\nwant %s", c.then, c.uninstall, s, c.want)
		}
		if pauseIsKept("job1") || f.n() != 1 {
			t.Errorf("%s: still parked %v, released %d time(s)", c.then, pauseIsKept("job1"), f.n())
		}
	}
}

// Nothing parked: the caller goes its usual way and nothing is touched.
func TestOffWhilePausedNothingParked(t *testing.T) {
	takePause(nil)
	do := pausedOff{cards: func() ([]string, error) { t.Fatal("cards asked"); return nil, nil }}
	if offWhilePaused(tl(), "shutdown", do) {
		t.Fatal("carried out with nothing parked")
	}
}

// The pause cannot be used (it ran out, or no card is found): the writes
// are released, nothing is taken down here, the usual way follows.
func TestOffWhilePausedThatCannotBeKept(t *testing.T) {
	for name, set := range map[string]func(f *pauseFake, do *pausedOff){
		"the pause ran out": func(f *pauseFake, do *pausedOff) { f.expired = errors.New("thawed after 60 min") },
		"no card":           func(f *pauseFake, do *pausedOff) { do.cards = func() ([]string, error) { return nil, nil } },
		"cards unknown": func(f *pauseFake, do *pausedOff) {
			do.cards = func() ([]string, error) { return nil, errors.New("no /sys") }
		},
	} {
		f := parkFake(t)
		do := pausedOff{
			cards: func() ([]string, error) { return []string{"eth0"}, nil },
			say:   func(string, []string) error { t.Fatalf("%s: the manager was told", name); return nil },
			down:  func([]string) []string { t.Fatalf("%s: cards taken down", name); return nil },
		}
		set(f, &do)
		if offWhilePaused(tl(), "shutdown", do) {
			t.Fatalf("%s: carried out", name)
		}
		if f.n() != 1 || pauseIsKept("job1") {
			t.Fatalf("%s: released %d time(s), still parked %v", name, f.n(), pauseIsKept("job1"))
		}
	}
}

// A card that did not go down does not keep the machine paused.
func TestOffWhilePausedCardLeftUp(t *testing.T) {
	f := parkFake(t)
	persisted := false
	do := pausedOff{
		cards:    func() ([]string, error) { return []string{"eth0", "eth1"}, nil },
		say:      func(string, []string) error { return errors.New("manager not reached") },
		down:     func([]string) []string { return []string{"eth1"} },
		persist:  func(string) error { persisted = true; return nil },
		shutdown: func() error { return errors.New("refused") },
	}
	if !offWhilePaused(tl(), "shutdown", do) || f.n() != 1 || !persisted {
		t.Fatalf("released %d time(s), network service told %v", f.n(), persisted)
	}
}

// When a parked pause ends by itself.
func TestParkedPauseOverdue(t *testing.T) {
	f := &pauseFake{}
	now := time.Now()
	p := &heldPause{job: "job1", since: now, release: f.release, held: f.held}
	if why := p.overdue(now.Add(time.Minute), now.Add(30*time.Second)); why != "" {
		t.Fatalf("after a minute, manager heard 30 s ago: %q", why)
	}
	if why := p.overdue(now.Add(3*time.Minute), now.Add(30*time.Second)); !strings.Contains(why, "manager was not reached") {
		t.Fatalf("manager silent: %q", why)
	}
	if why := p.overdue(now.Add(pauseHoldMax+time.Second), now.Add(pauseHoldMax)); !strings.Contains(why, "no order") {
		t.Fatalf("no order: %q", why)
	}
	f.expired = errors.New("thawed after 60 min")
	if why := p.overdue(now.Add(time.Second), now); !strings.Contains(why, "had ended already") {
		t.Fatalf("ran out: %q", why)
	}
}

// The watch releases a pause whose manager has gone silent, once; and a
// pause is handed over once.
func TestParkedPauseWatchAndTake(t *testing.T) {
	f := &pauseFake{}
	p := &heldPause{job: "job1", pass: 1, since: time.Now(), release: f.release, held: f.held, gone: make(chan struct{})}
	pauseKept.Lock()
	pauseKept.p = p
	pauseKept.Unlock()
	// The manager answered long ago.
	old := mgrContact
	mgrContact = time.Now().Add(-pauseNoContact - time.Second).UnixNano()
	defer func() { mgrContact = old }()
	done := make(chan struct{})
	go func() { p.watch(5 * time.Millisecond); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch did not end")
	}
	if f.n() != 1 || pauseIsKept("job1") || takePause(nil) != nil {
		t.Fatalf("released %d time(s), still parked %v", f.n(), pauseIsKept("job1"))
	}
	// Parked again and released by the manager's word; a second word finds nothing.
	f = parkFake(t)
	if !pauseIsKept("job1") || pauseIsKept("job2") {
		t.Fatal("not parked for its job")
	}
	if !releasePause(nil, "the manager said so", "info") || releasePause(nil, "again", "info") || f.n() != 1 {
		t.Fatalf("released %d time(s)", f.n())
	}
	// A new pause parked over an old one releases the old one.
	f1 := parkFake(t)
	f2 := parkFake(t)
	if f1.n() != 1 || f2.n() != 0 || !pauseIsKept("job1") {
		t.Fatalf("old released %d, new released %d", f1.n(), f2.n())
	}
}

// A manager that was away already as the copy ended: the two minutes count from
// its last word. They began anew at the end of the copy, and on the lab
// (2026-12-25) a database stood for 4 min 24 s after that word.
func TestAPauseCountsFromTheManagersLastWord(t *testing.T) {
	was := atomic.LoadInt64(&mgrContact)
	defer func() { managerAnswered(); atomic.StoreInt64(&mgrContact, was) }()
	for _, away := range []bool{false, true} {
		managerAnswered()
		atomic.StoreInt64(&mgrContact, time.Now().Add(-pauseNoContact-time.Second).UnixNano())
		if away {
			managerSilent()
		}
		parkFake(t)
		pauseKept.Lock()
		p := pauseKept.p
		pauseKept.Unlock()
		why := p.overdue(time.Now(), time.Unix(0, atomic.LoadInt64(&mgrContact)))
		if strings.Contains(why, "the manager was not reached for 2m0s") != away {
			t.Fatalf("away %v: %q", away, why)
		}
		takePause(nil)
	}
}

func TestCardsStayDown(t *testing.T) {
	if s := cardsStayDown("disconnect"); !strings.Contains(s, "nmcli networking off") {
		t.Fatalf("disconnect: %s", s)
	}
	s := cardsStayDown("shutdown")
	if strings.Contains(s, "networking off") || !strings.Contains(s, "device disconnect") || !strings.Contains(s, "ip link set dev") {
		t.Fatalf("shutdown must not switch networking off for good: %s", s)
	}
}

// A final copy that is to keep its pause, ordered again by the manager:
// the earlier result is only taken while the pause of that try still holds.
func TestHeldFinalPlan(t *testing.T) {
	// The pause is still kept: no second pause, the earlier result is fetched.
	if q, r, note := heldFinalPlan(true, true, true); q || !r || !strings.Contains(note, "still kept") {
		t.Fatalf("kept: quiesce %v, resume %v, %q", q, r, note)
	}
	// The pause is gone: the earlier result is refused, a new pause, a new copy.
	if q, r, note := heldFinalPlan(true, true, false); !q || r || !strings.Contains(note, "made again") {
		t.Fatalf("gone: quiesce %v, resume %v, %q", q, r, note)
	}
	// A first try: as ordered, nothing to say.
	if q, r, note := heldFinalPlan(true, false, false); !q || r || note != "" {
		t.Fatalf("first: quiesce %v, resume %v, %q", q, r, note)
	}
}

// A new node secret that comes while the writes are paused (the manager
// hands one out when a copy ended) is not written to the paused disk: the
// agent goes on answering, and takes it when the writes go on.
func TestNewSecretWaitsForThePause(t *testing.T) {
	p := filepath.Join(t.TempDir(), "node.json")
	if err := writeNodeState(p, &nodeState{Manager: "https://m:8443", ID: "id1", Secret: "old"}); err != nil {
		t.Fatal(err)
	}
	c := &mgrClient{base: "https://m:8443", id: "id1", secret: "old", nodeFile: p}
	pz := newPauseWatch(func() {})
	c.takeSecret("new")
	if ns, err := readNodeState(p); err != nil || ns.Secret != "old" || c.secret != "old" {
		t.Fatalf("taken during the pause: %+v %v, in use %q", ns, err, c.secret)
	}
	c.takeSecret("newer") // the last one handed out counts
	pz.gone()
	pz.gone() // harmless twice
	if writesArePaused() {
		t.Fatal("still counted as paused")
	}
	c.takeSecret("")
	if ns, err := readNodeState(p); err != nil || ns.Secret != "newer" || c.secret != "newer" || c.laterSecret != "" {
		t.Fatalf("after the pause: %+v %v, in use %q", ns, err, c.secret)
	}
}
