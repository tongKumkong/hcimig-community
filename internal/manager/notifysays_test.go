package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// saysRig: a manager with one destination that is told everything, and what it was told.
func saysRig(t *testing.T) (m *Manager, told func() []string) {
	h := newHookSrv(t)
	m, _, _ = notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	t.Cleanup(func() { notifyRetry = old })
	return m, func() (l []string) {
		m.testRound()
		for _, x := range h.msgs(t) {
			l = append(l, x.Text)
		}
		h.reset()
		return l
	}
}

// saysMachine: a machine of that wave whose source reports.
func saysMachine(m *Manager, id, state, wave string) (*Job, *Node) {
	n := &Node{ID: "s" + id, Kind: "agent", Name: "src-" + id, LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	m.Nodes[n.ID] = n
	j := &Job{ID: id, Name: id, SourceNode: n.ID, State: state, Destination: "manual", Wave: wave, Spec: &dest.VMSpec{Name: id},
		Passes: []Pass{{OK: true, Start: time.Now().Add(-2 * time.Hour), Seconds: 5}}}
	m.Jobs[id] = j
	return j, n
}

// All machines of a wave but one are cut over, and that one waits for its cutover. Each time
// its source was silent for a moment, "Nothing in it goes on by itself" was sent.
func TestWaveIsNotOverWhileItsLastMachineIsSilentForAMoment(t *testing.T) {
	m, told := saysRig(t)
	m.mu.Lock()
	m.Waves = map[string]*Wave{"W1": {Name: "W1"}}
	saysMachine(m, "a", "done", "W1")
	b, _ := saysMachine(m, "b", "synced", "W1")
	c, src := saysMachine(m, "c", "synced", "W1")
	m.mu.Unlock()
	told()
	set := func(do func()) []string {
		m.mu.Lock()
		do()
		m.save()
		m.mu.Unlock()
		return told()
	}
	is := func(what string, got []string, want string) {
		t.Helper()
		if s := strings.Join(got, "\n"); s != want {
			t.Errorf("%s:\n got %q\nwant %q", what, s, want)
		}
	}
	set(func() { b.State = "done" })
	for i := 0; i < 2; i++ {
		is("silent", set(func() { src.LastSeen = time.Now().Add(-3 * time.Minute) }), "")
		is("back", set(func() { src.LastSeen = time.Now().Add(time.Hour) }), "")
	}
	// It fails: nothing in the wave goes on by itself now, and that is told once.
	l := set(func() { c.State, c.FailedStep, c.Detail = "failed", "copy", "the copy failed" })
	if s := strings.Join(l, "\n"); !strings.Contains(s, "Wave W1: 2 of 3 machines are cut over, 1 needs you. Nothing in it goes on by itself") {
		t.Errorf("one failed for good: %q", s)
	}
	set(func() { c.State, c.FailedStep, c.Detail = "synced", "", "" })
	if s := strings.Join(set(func() { c.State, c.FailedStep, c.Detail = "failed", "copy", "the copy failed" }), "\n"); strings.Contains(s, "Wave W1") {
		t.Errorf("told again with nothing new: %q", s)
	}
	if s := strings.Join(set(func() { c.State, c.FailedStep, c.Detail = "done", "", "" }), "\n"); !strings.Contains(s, "Wave W1 is finished: all 3 machines are cut over") {
		t.Errorf("the last one is cut over: %q", s)
	}
}

// A person pressed Cut over, and it had to wait until its hour was over. "Its planned cutover
// did not start" had people look for a plan that nobody had made.
func TestCutoverOrderedForNowIsNotToldAsPlanned(t *testing.T) {
	m, told := saysRig(t)
	at := time.Now().Add(-61 * time.Minute)
	m.mu.Lock()
	j, src := saysMachine(m, "a", "synced", "")
	j.waitsToCutOver(at, "the source is not reporting in")
	m.mu.Unlock()
	told()
	m.mu.Lock()
	src.LastSeen = time.Now().Add(-time.Hour)
	m.cutoverPlanTick()
	src.LastSeen = time.Now().Add(time.Hour)
	missed := j.PlanMissed
	m.save()
	m.mu.Unlock()
	if missed == nil {
		t.Fatal("it was not dropped")
	}
	if s := strings.Join(told(), "\n"); !strings.HasPrefix(s, "a: its cutover did not start: ") || strings.Contains(s, "planned") {
		t.Errorf("told: %q", s)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !logHas(j, "the cutover ordered at ") || logHas(j, "the cutover planned for ") {
		t.Errorf("the record: %v", j.Log)
	}
}

// hcimig knew that the cutover would not start as things were, and told those who prepare for
// the outage when it would be finished.
func TestMessageBeforeACutoverThatWillNotStart(t *testing.T) {
	const why = "4.0 KiB of its source could not be read: accept that, or have them read again"
	held := func(js ...*Job) func(m *Manager) {
		return func(m *Manager) {
			for _, j := range js {
				j.PlanHeld = why + "."
			}
		}
	}
	f := newNearRig(t)
	a := f.machine("alpha", "esx-a", 30)
	f.with(func(m *Manager) { a.Wave = "" })
	f.look("12:00")
	f.plan("22:00", a)
	f.with(held(a))
	ms := f.look("21:30")
	if got := texts(ms); got != "alpha: its cutover is planned for 22:00 (UTC), but will not start as things are now: "+why {
		t.Errorf("one machine: %s", got)
	} else if c := ms[0].Cutover; c.Held != 1 || c.Finish != nil || ms[0].Detail != why {
		t.Errorf("its fields: %+v, %q", c, ms[0].Detail)
	}

	f = newNearRig(t)
	a, b := f.machine("alpha", "esx-a", 30), f.machine("beta", "esx-b", 30)
	f.look("12:00")
	f.plan("22:00", a, b)
	f.with(held(b))
	if got := texts(f.look("21:30")); !strings.HasPrefix(got, "Wave night: the cutover of 2 machines is planned for 22:00 (UTC). 1 of them will not start as things are now: "+why+" (beta). It is expected to be finished at about ") {
		t.Errorf("one of two: %s", got)
	}

	// One that is paused: nothing else says that it will not start.
	f = newNearRig(t)
	a = f.machine("alpha", "esx-a", 30)
	f.with(func(m *Manager) { a.Wave = "" })
	f.look("12:00")
	f.plan("22:00", a)
	f.with(func(m *Manager) { a.Paused = true })
	f.says("a paused machine", "21:30", "alpha: its cutover is planned for 22:00 (UTC), but will not start as things are now: it is paused: nothing starts by itself until it is resumed")
}

// The same of a machine that is not there: half an hour before, somebody can still switch it on
// (lab, 2026-12-27: the source was off, and the message only named the time).
func TestMessageBeforeACutoverWhoseMachineIsSilent(t *testing.T) {
	away := func(f *nearRig, node string) {
		f.with(func(m *Manager) { m.Nodes[node].LastSeen = time.Now().Add(-time.Hour) })
	}
	f := newNearRig(t)
	a := f.machine("alpha", "esx-a", 30)
	f.with(func(m *Manager) { a.Wave = "" })
	f.look("12:00")
	f.plan("22:00", a)
	if v := f.m.planNeedsOf(a); v != nil {
		t.Errorf("both report in, and it needs %+v", v)
	}
	away(f, a.SourceNode)
	ms := f.look("21:30")
	if got := texts(ms); got != "alpha: its cutover is planned for 22:00 (UTC), but its source is not reporting in. It starts only when that one does, at the latest at 23:00" {
		t.Errorf("one machine: %s", got)
	} else if c := ms[0].Cutover; c.Silent != 1 || c.Held != 0 || c.Finish != nil {
		t.Errorf("its fields: %+v", c)
	}
	if v := f.m.aheadViewOf(a).PlanNeeds; v == nil || v.Side != needsSource || !v.Until.Equal(f.clock("23:00")) {
		t.Errorf("its page is told %+v", v)
	}
	f.plan("22:05", a)
	f.look("21:31")
	if got := texts(f.look("21:36")); got != "alpha: its cutover, planned for 22:00, is moved to 22:05 (UTC), but its source is not reporting in. It starts only when that one does, at the latest at 23:05" {
		t.Errorf("its time is changed: %s", got)
	}

	f = newNearRig(t)
	a, b, c := f.machine("alpha", "esx-a", 30), f.machine("beta", "esx-b", 30), f.machine("gamma", "esx-c", 30)
	f.look("12:00")
	f.plan("22:00", a, b, c)
	away(f, b.SourceNode)
	away(f, c.Receiver)
	if got := texts(f.look("21:30")); !strings.HasPrefix(got, "Wave night: the cutover of 3 machines is planned for 22:00 (UTC). The source of beta and the new VM of gamma are not reporting in. "+
		"Each of these starts only when its own does, at the latest at 23:00. It is expected to be finished at about ") {
		t.Errorf("two of three: %s", got)
	}

	f = newNearRig(t)
	a, b = f.inGroup(f.machine("web", "esx-a", 30), "shop", 2), f.inGroup(f.machine("db", "esx-b", 30), "shop", 1)
	f.look("12:00")
	f.with(func(m *Manager) { at := f.clock("22:00"); m.AppGroups["shop"].Plan = &at })
	away(f, b.SourceNode)
	if got := texts(f.look("21:30")); !strings.HasSuffix(got, "is planned for 22:00 (UTC), but the source of db is not reporting in. The group starts only when that one does, at the latest at 23:00") {
		t.Errorf("a group: %s", got)
	}
	if v := f.m.planNeedsOf(a); v != nil {
		t.Errorf("web reports in, and needs %+v", v)
	}

	// A copy that runs beyond its time: the cutover starts after it, or not at all.
	runs := func(f *nearRig, j *Job, left time.Duration) {
		f.with(func(m *Manager) {
			at := f.clock("21:30")
			j.State, j.Progress = "syncing", &transfer.Progress{Phase: "syncing", TotalSize: 1000 + int64(left.Seconds()), TotalDone: 1000}
			j.leftAt = []leftSample{{at: at.Add(-time.Minute), done: 940}, {at: at, done: 1000}}
		})
	}
	for left, says := range map[time.Duration]string{
		20 * time.Minute:  ". It is expected to be finished at about ",
		50 * time.Minute:  ", but the copy that runs takes until about 22:20. The cutover starts after it",
		130 * time.Minute: ", but the copy that runs takes until about 23:45. The cutover does not start by itself after 23:00: plan another time",
	} {
		f = newNearRig(t)
		a = f.machine("alpha", "esx-a", 30)
		f.with(func(m *Manager) { a.Wave = "" })
		f.look("12:00")
		f.plan("22:00", a)
		runs(f, a, left)
		ms := f.look("21:30")
		if got := texts(ms); !strings.HasPrefix(got, "alpha: its cutover is planned for 22:00 (UTC)"+says) {
			t.Errorf("a copy that takes %s more: %s", left, got)
		} else if c := ms[0].Cutover; (c.Copying == 1) != (left > 30*time.Minute) || c.Silent != 0 || c.Finish != nil && c.Copying > 0 {
			t.Errorf("its fields: %+v", c)
		}
		if v := f.m.planNeedsOf(a); (v == nil) != (left < 30*time.Minute) || v != nil && (v.Side != needsCopy || v.late() != (left > 2*time.Hour)) {
			t.Errorf("a copy that takes %s more: its page is told %+v", left, v)
		}
	}
	// Its last copy failed: it waits for one that ends well.
	broke := func(j *Job) { j.State, j.Progress = "failed", nil }
	f = newNearRig(t)
	a = f.machine("alpha", "esx-a", 30)
	f.with(func(m *Manager) { a.Wave = "" })
	f.look("12:00")
	f.plan("22:00", a)
	f.with(func(m *Manager) { broke(a) })
	ms = f.look("21:30")
	if got := texts(ms); !strings.HasPrefix(got, "alpha: its cutover is planned for 22:00 (UTC), but its last copy failed. It starts only after one that ends well, at the latest at 23:00") {
		t.Errorf("a copy that failed: %s", got)
	} else if c := ms[0].Cutover; c.Failed != 1 || c.Silent+c.Copying != 0 || c.Finish != nil {
		t.Errorf("its fields: %+v", c)
	}
	f = newNearRig(t)
	a, b = f.machine("alpha", "esx-a", 30), f.machine("beta", "esx-b", 30)
	f.look("12:00")
	f.plan("22:00", a, b)
	f.with(func(m *Manager) { broke(a); broke(b) })
	if got := texts(f.look("21:30")); !strings.Contains(got, ". The last copies of alpha, beta failed. Each of these starts only after one that ends well, at the latest at 23:00") {
		t.Errorf("two copies that failed: %s", got)
	}
	f = newNearRig(t)
	a, b, c = f.machine("alpha", "esx-a", 30), f.machine("beta", "esx-b", 30), f.machine("gamma", "esx-c", 30)
	f.look("12:00")
	f.plan("22:00", a, b, c)
	away(f, a.SourceNode)
	runs(f, b, 50*time.Minute)
	runs(f, c, 130*time.Minute)
	if got := texts(f.look("21:30")); got != "Wave night: the cutover of 3 machines is planned for 22:00 (UTC). The source of alpha is not reporting in. That machine starts only when it does, at the latest at 23:00. "+
		"The copy of beta that runs takes until about 22:20. That machine starts after it. The copy of gamma that runs takes until about 23:45. That machine does not start by itself after 23:00: plan another time. Machines: alpha, beta, gamma" {
		t.Errorf("each for a reason of its own: %s", got)
	}

	// A time after the window of its wave is not over with that window (planTooLate).
	f = newNearRig(t)
	a = f.machine("alpha", "esx-a", 30)
	f.plan("05:00", a)
	if _, _, _, by := f.m.inTheWay(a); !by.Equal(f.clock("06:00")) {
		t.Errorf("a time after the window: until %s", by)
	}
}
