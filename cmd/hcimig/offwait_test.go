package main

import (
	"errors"
	"sync"
	"testing"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// justShut is a platform that has no doubt: its shutdown ends with f.
func justShut(f func() error) func(stillFunc) (string, error) {
	return func(stillFunc) (string, error) { return "", f() }
}

// shutJob is shutFirst for the order of a manager that knows of no longer wait.
func shutJob(lt *trace.Logger, src *passSource, job string) (did, wasOff bool, err error) {
	did, wasOff, _, err = shutFirst(lt, newOffWait(src, manager.Command{Job: job}, nil))
	return did, wasOff, err
}

// quickOff makes the minutes of a wait to tenths of a second.
func quickOff(t *testing.T) {
	a, b, c, d, e, f := offUsual, offLookEvery, offJudged, goesOffLook, goesOffFor, goesOffMost
	offUsual, offLookEvery, offJudged = 150*time.Millisecond, 10*time.Millisecond, 100*time.Millisecond
	goesOffLook, goesOffFor, goesOffMost = 2*time.Millisecond, 100*time.Millisecond, time.Hour
	t.Cleanup(func() { offUsual, offLookEvery, offJudged, goesOffLook, goesOffFor, goesOffMost = a, b, c, d, e, f })
}

// slowGuest is a source VM that was told to shut down and takes its time. Its
// platform cuts its power when still leaves that to it, as vSphere and Prism are
// used.
type slowGuest struct {
	mu    sync.Mutex
	on    bool
	load  platform.Load
	mute  error // its platform does not say whether it is on
	tools bool  // it can be asked
	asked int
	cuts  int
	said  []manager.OffWait
	src   *passSource
}

func (g *slowGuest) set(f func()) { g.mu.Lock(); f(); g.mu.Unlock() }

// after has something happen to it a while after the test began.
func (g *slowGuest) after(d time.Duration, f func()) { time.AfterFunc(d, func() { g.set(f) }) }

func (g *slowGuest) source() *passSource {
	cut := func(why string) string { g.set(func() { g.on = false; g.cuts++ }); return why }
	g.src = &passSource{name: "db1", platform: "vmware",
		isOff: func() (bool, error) { g.mu.Lock(); defer g.mu.Unlock(); return !g.on, g.mute },
		load:  func() (platform.Load, error) { g.mu.Lock(); defer g.mu.Unlock(); return g.load, nil },
		cut: func() (did bool, _ error) {
			if g.set(func() { did = g.on }); did {
				cut("")
				time.Sleep(20 * time.Millisecond) // the platform's answer comes after it is off
			}
			return did, nil
		},
		report: func(r manager.Report) {
			g.set(func() { g.said = append(g.said, *r.OffWait) })
		},
		shutdown: func(still stillFunc) (string, error) {
			g.set(func() { g.asked++ })
			if !g.tools {
				return cut(platform.CutUnasked), nil
			}
			if gone, err := still(); gone || err != nil {
				return "", err
			}
			return cut(platform.CutLate), nil
		}}
	return g.src
}

var (
	updating = platform.Load{CPUs: 0.9, Of: 4, Writes: 85}
	hanging  = platform.Load{CPUs: 0.01, Of: 4, Writes: 0}
)

// Windows installs its updates while it shuts down. A guest that had its ten
// minutes and works keeps its power; one that does nothing, or of which nothing
// is known, loses it as before.
func TestASourceThatWorksKeepsItsPower(t *testing.T) {
	quickOff(t)
	for _, c := range []struct {
		name  string
		cmd   manager.Command
		guest *slowGuest
		do    func(g *slowGuest, stop func())
		cut   string // why its power was cut
		err   error
		asked int
		still bool // it is on at the end
	}{
		{name: "it works, and goes off by itself", cmd: manager.Command{OffWait: -1}, guest: &slowGuest{tools: true, load: updating}, asked: 1,
			do: func(g *slowGuest, _ func()) { g.after(400*time.Millisecond, func() { g.on = false }) }},
		{name: "it hangs", cmd: manager.Command{OffWait: -1}, guest: &slowGuest{tools: true, load: hanging}, asked: 1, cut: platform.CutLate},
		{name: "it worked, and hangs now", cmd: manager.Command{OffWait: -1}, guest: &slowGuest{tools: true, load: updating}, asked: 1, cut: platform.CutLate,
			do: func(g *slowGuest, _ func()) { g.after(200*time.Millisecond, func() { g.load = hanging }) }},
		{name: "its platform shows nothing of its work", cmd: manager.Command{OffWait: -1}, guest: &slowGuest{tools: true, load: platform.NoLoad}, asked: 1, cut: platform.CutLate},
		{name: "a manager from before", guest: &slowGuest{tools: true, load: updating}, asked: 1, cut: platform.CutLate},
		{name: "the time of the cutover is over", cmd: manager.Command{OffWait: 1}, guest: &slowGuest{tools: true, load: updating}, asked: 1, err: errOffOver, still: true},
		{name: "the cutover is stopped", cmd: manager.Command{OffWait: -1}, guest: &slowGuest{tools: true, load: updating}, asked: 1, err: errStopped, still: true,
			do: func(_ *slowGuest, stop func()) { time.AfterFunc(50*time.Millisecond, stop) }},
		{name: "its platform does not answer any more", cmd: manager.Command{OffWait: -1}, guest: &slowGuest{tools: true, load: updating}, asked: 1, err: errOffSilent, still: true,
			do: func(g *slowGuest, _ func()) {
				g.after(50*time.Millisecond, func() { g.mute = errors.New("no answer") })
			}},
		// Told for an earlier try. Its guest tools have ended in the shutdown: asked
		// again it would look like one that cannot be asked, and lose its power.
		{name: "told before, and at it", cmd: manager.Command{OffWait: -1, OffTold: 1500}, guest: &slowGuest{load: updating},
			do: func(g *slowGuest, _ func()) { g.after(300*time.Millisecond, func() { g.on = false }) }},
		{name: "told before, and a person has its power cut", cmd: manager.Command{OffWait: -1, OffTold: 1500}, guest: &slowGuest{load: updating}, cut: platform.CutOrdered,
			do: func(g *slowGuest, _ func()) {
				time.AfterFunc(200*time.Millisecond, func() { cutPower(g.src, manager.Command{Job: "j1"}) })
			}},
		{name: "told before, and it hangs", cmd: manager.Command{OffWait: -1, OffTold: 1500}, guest: &slowGuest{load: hanging}, asked: 1, cut: platform.CutLate},
		{name: "never told, and it cannot be asked", cmd: manager.Command{OffWait: -1}, guest: &slowGuest{load: updating}, asked: 1, cut: platform.CutUnasked},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := c.guest
			g.on = true
			var mu sync.Mutex
			stopped := false
			if c.do != nil {
				c.do(g, func() { mu.Lock(); stopped = true; mu.Unlock() })
			}
			c.cmd.Job = "j1"
			w := newOffWait(g.source(), c.cmd, func() bool { mu.Lock(); defer mu.Unlock(); return stopped })
			cut, err := w.shutDown(tl().With("j1", 3).Step("power.source-off", nil))
			why := ""
			if cut != nil {
				why = cut.Why
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if why != c.cut || !errors.Is(err, c.err) || g.asked != c.asked || g.on != c.still || (g.cuts > 0) != (c.cut != "") {
				t.Fatalf("cut %q, %v; asked %d times, on %v, its power cut %d times", why, err, g.asked, g.on, g.cuts)
			}
			if c.cmd.OffTold > 0 && cut != nil && cut.After < 1500 {
				t.Fatalf("cut %d s after it was told", cut.After)
			}
			if n := len(g.said); (n == 0) != (c.cmd.OffWait == 0) && g.tools {
				t.Fatalf("the manager heard of it %d times", n)
			}
			if n := len(g.said); c.name == "it works, and goes off by itself" && !g.said[n-1].Works {
				t.Fatalf("the manager heard: %+v", g.said[n-1])
			}
		})
	}
}

// A person has the power of a source cut that works on and on.
func TestThePowerIsCutOnAPersonsOrder(t *testing.T) {
	quickOff(t)
	g := &slowGuest{on: true, tools: true, load: updating}
	src, cmd := g.source(), manager.Command{Job: "j1", Pass: 3, OffWait: -1, ShutdownFirst: true}
	cutPower(src, manager.Command{Job: "j1", Pass: 3}) // nothing waits for it to go off
	if g.cuts != 0 {
		t.Fatal("the power of a source was cut that is not shutting down")
	}
	others := 0
	time.AfterFunc(200*time.Millisecond, func() {
		cutPower(src, manager.Command{Job: "j2", Pass: 3}) // another one's
		g.set(func() { others = g.cuts })
		cutPower(src, manager.Command{Job: "j1", Pass: 3})
	})
	did, _, cut, err := shutFirst(tl().With("j1", 3), newOffWait(src, cmd, nil))
	if err != nil || !did || cut == nil || cut.Why != platform.CutOrdered || g.cuts != 1 || others != 0 {
		t.Fatalf("shut down %v, cut %+v, %v; %d times, %d by the order for another migration", did, cut, err, g.cuts, others)
	}
	// Ordered once more while the first one is carried out: cut once.
	g.set(func() { g.on, g.cuts = true, 0 })
	time.AfterFunc(100*time.Millisecond, func() {
		go cutPower(src, manager.Command{Job: "j1", Pass: 3})
		cutPower(src, manager.Command{Job: "j1", Pass: 3})
	})
	if did, _, cut, err = shutFirst(tl().With("j1", 3), newOffWait(src, cmd, nil)); err != nil || !did || cut == nil || cut.Why != platform.CutOrdered || g.cuts != 1 {
		t.Fatalf("ordered twice: shut down %v, cut %+v, %v; %d times", did, cut, err, g.cuts)
	}
	// It could not be cut: the manager hears why, and the wait goes on.
	g.set(func() { g.on, g.said = true, nil })
	src.cut = func() (bool, error) { return false, errors.New("no permission") }
	time.AfterFunc(100*time.Millisecond, func() { cutPower(src, manager.Command{Job: "j1", Pass: 3}) })
	g.after(300*time.Millisecond, func() { g.on = false })
	did, _, cut, err = shutFirst(tl().With("j1", 3), newOffWait(src, cmd, nil))
	failed := ""
	g.set(func() {
		for _, s := range g.said {
			failed += s.CutFailed
		}
	})
	if err != nil || !did || cut != nil || failed != "no permission" {
		t.Fatalf("shut down %v, cut %+v, %v; the manager heard %q", did, cut, err, failed)
	}
}

// One that was told long ago has had its time: it is judged as soon as enough of it
// was seen, and by what it did in the last minutes alone.
func TestWhatASourceDidBeforeDoesNotCount(t *testing.T) {
	quickOff(t)
	offUsual = 20 * time.Second
	g := &slowGuest{on: true, load: hanging}
	w := newOffWait(g.source(), manager.Command{Job: "j1", OffWait: -1, OffTold: 1500}, nil)
	began := time.Now()
	if _, err := w.shutDown(tl().With("j1", 3).Step("power.source-off", nil)); err != nil || g.asked != 1 {
		t.Fatalf("asked %d times, %v", g.asked, err)
	}
	if d := time.Since(began); d > offUsual/2 {
		t.Fatalf("judged only after %v", d)
	}
	w = newOffWait(g.src, w.cmd, nil)
	w.loads = []offLoad{{time.Now().Add(-6 * time.Minute), updating}, {time.Now().Add(-4 * time.Minute), hanging}}
	if w.look(5 * time.Minute); w.load().Works() || len(w.loads) != 2 {
		t.Fatalf("its work of six minutes ago counts: %+v", w.loads)
	}
}

// The final copy did not begin, because its source was still at its shutdown when
// the time was over. It is started again when it is off, however long that takes;
// a next cutover knows that it was told.
func TestAfterTheTimeIsOver(t *testing.T) {
	quickOff(t)
	g := &slowGuest{on: true, tools: true, load: updating}
	src, lt := g.source(), tl().With("j1", 3)
	started := 0
	src.start = func() error { g.set(func() { started++; g.on = true }); return nil }
	err := shutSourceFirst(nil, lt, src, manager.Command{Job: "j1", Pass: 3, OffWait: 1}, newPassCtl("j1", 3))
	if err == nil || err.Error() != "the source was still shutting down 0 min after it was told to, when the time of this cutover was over: the final copy did not begin" {
		t.Fatalf("%v", err)
	}
	if src.off.toldAt("j1").IsZero() || !src.off.toldAt("j2").IsZero() {
		t.Fatal("when it was told is not kept")
	}
	// Another order about its power comes while it is watched: the watch ends, and
	// nothing is said of the source.
	time.AfterFunc(300*time.Millisecond, func() { takePower(); srcPower.Unlock() })
	order := manager.Command{Job: "j1", Pass: 3, OffWait: -1}
	if err := startSourceAgain(&agentBusy{}, src, order); err != nil || started != 0 || src.off.toldAt("j1").IsZero() {
		t.Fatalf("started %d times, %v", started, err)
	}
	for powerWanted.Load() > 0 {
		time.Sleep(time.Millisecond)
	}
	// It works for longer than one that does nothing is watched.
	g.after(400*time.Millisecond, func() { g.on = false })
	if err := startSourceAgain(&agentBusy{}, src, order); err != nil || started != 1 {
		t.Fatalf("started %d times, %v", started, err)
	}
	// One that does nothing never took the order.
	g.set(func() { g.load = hanging })
	if err := startSourceAgain(&agentBusy{}, src, order); err != nil || started != 1 || g.cuts != 0 {
		t.Fatalf("started %d times, its power cut %d times, %v", started, g.cuts, err)
	}
}

// A platform that never cuts a guest's power by itself: one that was asked may be
// at it when the platform gives up, and is waited for; one that was not asked runs
// on.
func TestAPlatformThatGaveUp(t *testing.T) {
	late, looked := errors.New("the VM is still Running after the shutdown request"), 0
	still := func(off bool, err error) stillFunc {
		return func() (bool, error) { looked++; return off, err }
	}
	for _, c := range []struct {
		err   error
		still stillFunc
		off   bool
		want  error
		looks int
	}{
		{nil, still(true, nil), false, nil, 0},
		{platform.NotAsked{Err: late}, still(true, nil), false, late, 0},
		{late, still(true, nil), true, nil, 1},
		{late, still(false, errOffOver), false, errOffOver, 1},
		{late, still(false, nil), false, late, 1},
	} {
		looked = 0
		if off, err := askedLate(c.err, c.still); off != c.off || !errors.Is(err, c.want) || looked != c.looks {
			t.Errorf("%v: off %v, %v, looked %d times", c.err, off, err, looked)
		}
	}
}
