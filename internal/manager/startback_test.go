package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// takeDriver: a platform that may carry out a start long after it was asked for
// (dest.StartTaker).
type takeDriver struct {
	*groupDriver
	take func() error
}

func (d *takeDriver) TakeStartBack(vm *dest.VM) error {
	d.note("off " + vm.Name)
	return d.take()
}

// A start that the platform did not answer for may still be to come while it shows
// the new VM as off. Whoever gives such a cutover up, the new VM is ordered off
// before its source is told to start: never both machines at once.
func TestTheNewVMIsOrderedOffBeforeItsSourceStarts(t *testing.T) {
	defer func(w, e time.Duration) { srcLookWait, startLookEvery = w, e }(srcLookWait, startLookEvery)
	srcLookWait, startLookEvery = 20*time.Millisecond, 0
	// rig: the first fails orders to stay off are not taken.
	rig := func(t *testing.T, fails int) *again {
		a := refusedStart(t)
		a.drv.power["db"] = "stopped"
		n := 0
		drv := &takeDriver{groupDriver: a.drv, take: func() error {
			a.with(func(*Manager) {
				for _, c := range a.src.queue {
					if c.Cmd == "start-source" {
						t.Error("the source was told to start before the new VM was ordered off")
					}
				}
			})
			if n++; n <= fails {
				return errors.New("SCP did not answer POST /stop")
			}
			return nil
		}}
		dest.Register("group-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
		return a
	}
	offs := func(a *again) int { return len(a.drv.did("off")) }
	t.Run("a person gives it up", func(t *testing.T) {
		a := rig(t, 0)
		a.do("stop", "")
		if got := a.takes(); got != "start-source" || offs(a) != 1 {
			t.Fatalf("orders to the source: %q, ordered off %d times", got, offs(a))
		}
	})
	t.Run("a person removes the machine", func(t *testing.T) {
		a := rig(t, 0)
		if a.do("delete", ""); offs(a) != 1 {
			t.Fatalf("ordered off %d times", offs(a))
		}
	})
	t.Run("the platform does not take the order", func(t *testing.T) {
		a := rig(t, 9)
		if err := a.m.Action("db", "stop", ""); err == nil || !strings.Contains(err.Error(), "did not take the order that the new VM stays off") || !strings.Contains(err.Error(), "Look on the platform") || a.takes() != "" {
			t.Fatalf("the source is told all the same: %v", err)
		}
		a.do("stop", "") // the person looked
		if got := a.takes(); got != "start-source" {
			t.Fatalf("orders to the source: %q", got)
		}
	})
	t.Run("the manager stopped while it started", func(t *testing.T) {
		a := rig(t, 1)
		a.with(func(*Manager) {
			old := time.Now().Add(-2 * startTakes)
			a.j.StartRefused, a.j.StartOrdered, a.j.Detail = "", &old, startUnknownText
		})
		got, silent := "", false
		for i := 0; i < 500 && got == ""; i++ {
			a.with(func(m *Manager) {
				m.startLookTick()
				silent = silent || strings.Contains(a.j.Detail, "did not take the order that the new VM stays off")
			})
			got = a.takes()
			time.Sleep(2 * time.Millisecond)
		}
		if got != "start-source" || offs(a) != 2 || !silent {
			t.Fatalf("orders to the source: %q, ordered off %d times, said why it waited: %v", got, offs(a), silent)
		}
	})
	t.Run("the person looked after the manager had stopped", func(t *testing.T) {
		a := rig(t, 9)
		a.with(func(*Manager) {
			old := time.Now()
			a.j.StartRefused, a.j.StartOrdered, a.j.Detail = "", &old, startUnknownText
		})
		a.do("stop", "")
		if got := a.takes(); got != "start-source" || offs(a) != 1 {
			t.Fatalf("orders to the source: %q, ordered off %d times", got, offs(a))
		}
	})
}

// The cutover waits for a person because the platform did not answer for the start,
// and somebody starts the source on its own platform. The start may still be to come,
// beside it: the new VM is ordered off until the platform has taken that, and never
// again after it. While the source is off nothing is ordered: a start that comes late
// then is what was asked for.
func TestALateStartBesideASourceThatSomebodyStarted(t *testing.T) {
	defer func(w, e time.Duration) { srcLookWait, startLookEvery = w, e }(srcLookWait, startLookEvery)
	srcLookWait, startLookEvery = 20*time.Millisecond, 0
	a := refusedStart(t)
	a.drv.power["db"] = "stopped"
	n := 0
	drv := &takeDriver{groupDriver: a.drv, take: func() error {
		if n++; n <= 3 {
			return errors.New("SCP did not answer POST /stop")
		}
		return nil
	}}
	dest.Register("group-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	rounds := func(enough func() bool) {
		for i, ok := 0, false; i < 500 && !ok; i++ {
			a.with(func(m *Manager) {
				m.startBackTick()
				ok = enough()
			})
			time.Sleep(time.Millisecond)
		}
	}
	left := 20
	rounds(func() bool { left--; return left == 0 })
	if n := len(a.drv.did("off")); n != 0 {
		t.Fatalf("the source is off, and the new VM was ordered off %d times", n)
	}
	a.with(func(m *Manager) {
		a.j.VM.OwnDisk = false // as a restart from the image leaves it that failed
		m.srcSeenOn(a.j, &SourceLook{On: true, State: "poweredOn", At: time.Now()})
	})
	rounds(func() bool { return a.j.StartBack })
	left = 20
	rounds(func() bool { left--; return left == 0 })
	a.with(func(*Manager) {
		all := strings.Join(a.j.Log, "\n")
		if off, said := len(a.drv.did("off")), strings.Count(all, "It is asked again until it takes the order"); off != 4 || said != 1 || !strings.Contains(all, "the new VM was ordered off") {
			t.Errorf("ordered off %d times, said %d times that it is asked again:\n%s", off, said, all)
		}
		if a.j.StartRefused == "" || a.j.State != "failed" {
			t.Errorf("the cutover no longer waits for a person: %s %q", a.j.State, a.j.Detail)
		}
	})
}

// The platform refused the start, and a person started the new VM there: it is in use when
// its source is started, too, by the old host for example. It is not powered off for that.
func TestANewVMThatRunsIsNotPoweredOffForItsSource(t *testing.T) {
	defer func(w, e time.Duration) { srcLookWait, startLookEvery = w, e }(srcLookWait, startLookEvery)
	srcLookWait, startLookEvery = 20*time.Millisecond, 0
	a := refusedStart(t)
	drv := &takeDriver{groupDriver: a.drv, take: func() error { return nil }}
	dest.Register("group-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	a.with(func(m *Manager) {
		a.drv.power["db"] = "running"
		m.srcSeenOn(a.j, &SourceLook{On: true, State: "poweredOn", At: time.Now()})
	})
	for i := 0; i < 50; i++ {
		a.with(func(m *Manager) { m.startBackTick() })
		time.Sleep(time.Millisecond)
	}
	a.with(func(*Manager) {
		if n, said := len(a.drv.did("off")), strings.Count(strings.Join(a.j.Log, "\n"), bothRun); n != 0 || said != 1 || a.j.Detail != bothRun || !cutoverHeld(a.j) {
			t.Errorf("powered off %d times, said %d times that both run; %s, %q", n, said, a.j.State, a.j.Detail)
		}
	})
	// The way out that it names: the cutover is over, and Go back powers the new VM off.
	if err := a.m.Action("db", "stop", ""); err == nil || !strings.Contains(err.Error(), "choose Go back") {
		t.Errorf("stopped: %v", err)
	}
	if st, d := a.state(); st != "done" || len(a.drv.did("off")) != 0 || a.takes() != "" {
		t.Errorf("after the stop: %s %q", st, d)
	}
}

// poweredDriver: a giveUpDriver whose platform says whether the new VM runs.
type poweredDriver struct {
	giveUpDriver
	power *string // under mu; "silent": no answer once, and it runs
}

func (d poweredDriver) Power(*dest.VM) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if *d.power == "silent" {
		*d.power = "running"
		return "", errors.New("no answer in 30s")
	}
	return *d.power, nil
}

// A cutover waits for a person with its new VM switched and off, here because a hook did
// not agree, and somebody starts that VM on the platform. The cutover is not given up under
// it: that would power it off and start its source.
func TestAHeldCutoverIsNotGivenUpUnderANewVMThatRuns(t *testing.T) {
	c, power := newGiveUpCase(t), "running"
	dest.Register("giveup-test-"+t.Name(), func(map[string]string) (dest.Driver, error) {
		return poweredDriver{giveUpDriver{addrDriver: addrDriver{calls: &c.calls}, mu: &c.mu, n: &c.n}, &power}, nil
	})
	j, src, _ := c.held("vm", "shutdown", func(j *Job) { j.VM.OwnDisk, j.SrcOffFirst = true, true })
	told := func() (n int) {
		c.m.mu.Lock()
		defer c.m.mu.Unlock()
		for _, o := range src.queue {
			if o.Cmd == "start-source" {
				n++
			}
		}
		return n
	}
	for _, action := range []string{"stop", "reimage", "delete"} {
		if err := c.m.Action("vm", action, ""); err == nil || !strings.Contains(err.Error(), "Somebody started it on the platform") {
			t.Errorf("%s: %v", action, err)
		}
	}
	if c.m.mu.Lock(); !cutoverHeld(j) || c.m.Jobs["vm"] != j {
		t.Errorf("the cutover does not wait any more: %s %q", j.State, j.Detail)
	}
	c.m.mu.Unlock()
	if told() != 0 || c.reimaged() != 0 {
		t.Fatalf("the source was told to start %d times, the new VM restarted from the image %d times", told(), c.reimaged())
	}
	c.mu.Lock()
	power = "stopped"
	c.mu.Unlock()
	c.stop("vm")
	for end := time.Now().Add(5 * time.Second); c.reimaged() == 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if told() != 1 || c.reimaged() != 1 {
		t.Errorf("it is off: the source was told to start %d times, the new VM restarted from the image %d times", told(), c.reimaged())
	}

	// The platform did not answer that question, and does right before the restart.
	c.mu.Lock()
	power = "silent"
	c.mu.Unlock()
	c.held("vm2", "shutdown", func(j *Job) { j.VM.OwnDisk, j.SrcOffFirst = true, true })
	j = c.stop("vm2")
	const left = "somebody may work on it, and a restart would power it off"
	for end := time.Now().Add(5 * time.Second); c.reimaged() == 1 && !logHasLocked(c.m, j, left) && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if n := c.reimaged() - 1; n != 0 || !logHas(j, left) {
		t.Errorf("a new VM that runs was restarted from the image %d times:\n%s", n, strings.Join(j.Log, "\n"))
	}
}

// A cutover is given up, its source runs again, and the new VM could not be restarted
// from the image: it still starts from its own disk. That is tried again, by a manager
// that was started again too, until it worked, unless it cannot work or the machine
// went on another way.
func TestTheRestartFromTheImageIsTriedAgain(t *testing.T) {
	c := newGiveUpCase(t)
	m := c.m
	failed := func(id string, err error) *Job {
		c.err = err
		c.held(id, "keep", nil)
		j := c.stop(id)
		for end := time.Now().Add(5 * time.Second); !logHasLocked(m, j, "could not be restarted from the hcimig image") && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		return j
	}
	// round: the tick after the time for the next try has come, until that is over.
	round := func(j *Job) {
		m.mu.Lock()
		if j.ImageAgain != nil {
			past := time.Now().Add(-time.Second)
			j.ImageAgain = &past
		}
		m.imageAgainTick()
		m.mu.Unlock()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			m.mu.Lock()
			over := j.ImageAgain == nil || j.ImageAgain.After(time.Now())
			m.mu.Unlock()
			if over {
				return
			}
		}
		t.Error("the next try did not come")
	}
	j := failed("vm", errors.New("the platform is busy"))
	m.mu.Lock()
	first := time.Until(*j.ImageAgain)
	m.imageAgainTick() // not yet
	if j.busy != "" || first > imageAgain[0] || first < imageAgain[0]/2 || !logHas(j, "hcimig tries that again at") {
		t.Errorf("the next try in %s, busy %q:\n%s", first, j.busy, strings.Join(j.Log, "\n"))
	}
	m.mu.Unlock()
	round(j)
	m.mu.Lock()
	if second := time.Until(*j.ImageAgain); second > imageAgain[1] || second < imageAgain[1]/2 || !j.GivenUpSwitched {
		t.Errorf("after the second failure the next try in %s, still switched: %v", second, j.GivenUpSwitched)
	}
	m.mu.Unlock()
	c.err = nil
	round(j)
	m.mu.Lock()
	if c.reimaged() != 1 || j.GivenUpSwitched || j.ImageAgain != nil || j.ImageTries != 0 {
		t.Errorf("restarted %d times, still switched %v, next try %v", c.reimaged(), j.GivenUpSwitched, j.ImageAgain)
	}
	m.mu.Unlock()

	gone := failed("gone", dest.ErrVMGone)
	m.mu.Lock()
	if gone.ImageAgain != nil || !gone.GivenUpSwitched || logHas(gone, "tries that again") {
		t.Errorf("a VM that is gone is asked for again at %v", gone.ImageAgain)
	}
	m.mu.Unlock()

	for id, way := range map[string]func(*Job){"made again": func(j *Job) { j.State = "provisioned" }, "removed": func(j *Job) { j.VM = nil }} {
		other := failed(id, errors.New("the platform is busy"))
		c.err = nil
		m.mu.Lock()
		way(other)
		m.mu.Unlock()
		round(other)
		m.mu.Lock()
		if c.reimaged() != 1 || other.ImageAgain != nil {
			t.Errorf("%s: restarted from the image all the same (%d), next try %v", id, c.reimaged(), other.ImageAgain)
		}
		m.mu.Unlock()
	}

	last := failed("last", errors.New("the platform is busy"))
	m.mu.Lock()
	last.ImageTries = imageTries
	m.mu.Unlock()
	if round(last); last.ImageAgain != nil {
		t.Error("it is tried for ever")
	}

	// A person has started it on the platform meanwhile, and may work on it.
	used, power := failed("used", errors.New("the platform is busy")), "running"
	c.err = nil
	dest.Register("giveup-test-"+t.Name(), func(map[string]string) (dest.Driver, error) {
		return poweredDriver{giveUpDriver{addrDriver: addrDriver{calls: &c.calls}, mu: &c.mu, n: &c.n, err: c.err}, &power}, nil
	})
	before := c.reimaged()
	round(used)
	m.mu.Lock()
	if c.reimaged() != before || used.ImageAgain == nil || !used.GivenUpSwitched || !logHas(used, "somebody may work on it, and a restart would power it off") {
		t.Errorf("restarted %d times while somebody may work on it, next try %v:\n%s", c.reimaged()-before, used.ImageAgain, strings.Join(used.Log, "\n"))
	}
	m.mu.Unlock()
	c.mu.Lock()
	power = "stopped"
	c.mu.Unlock()
	if round(used); c.reimaged() != before+1 {
		t.Error("it is off again, and was not restarted from the image")
	}

	// It runs the image, whose start was only not answered for.
	image := failed("image", errors.New("the platform is busy"))
	c.err = nil
	c.mu.Lock()
	power = "running"
	c.mu.Unlock()
	m.mu.Lock()
	m.Nodes[image.Receiver].LastSeen = time.Now()
	m.mu.Unlock()
	if round(image); c.reimaged() != before+2 || image.GivenUpSwitched {
		t.Errorf("a new VM that runs the image was restarted from it %d times", c.reimaged()-before-1)
	}
}
