package manager

import (
	"io"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// pauseWorld: a machine with its agent and its new VM, bound and ready, that no
// copy was made of yet.
type pauseWorld struct {
	t   *testing.T
	m   *Manager
	j   *Job
	src *Node
}

func newPauseWorld(t *testing.T) *pauseWorld {
	t.Helper()
	m, j, src, _ := retryRig(t)
	m.stopWait = time.Hour // a stop is ended by the test, not by a timer
	return &pauseWorld{t, m, j, src}
}

func (w *pauseWorld) act(actions ...string) {
	w.t.Helper()
	for _, a := range actions {
		if err := w.m.Action(w.j.ID, a, ""); err != nil {
			w.t.Fatalf("%s: %v", a, err)
		}
	}
}

// sourceEnded: the source says that it ended the copy it was told to end.
func (w *pauseWorld) sourceEnded() {
	w.t.Helper()
	if err := w.m.report(w.src.ID, w.src.Secret, &Report{Job: w.j.ID, Pass: w.j.PassNo, Done: true, Stopped: true, Error: StoppedByOperator}); err != nil {
		w.t.Fatal(err)
	}
}

// restart: the manager is started anew; silent: no machine has reported in yet.
func (w *pauseWorld) restart(silent bool) {
	w.t.Helper()
	w.m.Close()
	m, err := New(Config{DataDir: w.m.cfg.DataDir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: w.t.TempDir(), LogOut: io.Discard})
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(m.Close)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopWait = time.Hour
	w.m, w.j, w.src = m, m.Jobs[w.j.ID], m.Nodes[w.src.ID]
	seen := time.Now()
	if silent {
		seen = seen.Add(-time.Hour)
	}
	w.src.LastSeen, m.Nodes[w.j.Receiver].LastSeen = seen, seen
}

// want: the job's state and how many copies began, now and after two more rounds
// of the scheduler.
func (w *pauseWorld) want(what, state string, copies int) {
	w.t.Helper()
	for round := 0; round < 3; round++ {
		w.m.mu.Lock()
		s, n, d, l := w.j.State, w.j.PassNo, w.j.Detail, logOf(w.j)
		w.m.mu.Unlock()
		if s != state || n != copies {
			w.t.Fatalf("%s, round %d: %s after %d copies, want %s after %d; detail %q\n%s", what, round, s, n, state, copies, d, l)
		}
		w.m.schedulerTick()
	}
}

// A person starts the first copy of a machine, pauses it and resumes it: the
// copy goes on, wherever the pause met it. On the lab, 2026-12-25, nothing was
// copied and the machine stayed "ready".
func TestAPausedCopyGoesOnWhenItIsResumed(t *testing.T) {
	for _, c := range []struct {
		name string
		run  func(w *pauseWorld)
	}{
		{"the source had ended it", func(w *pauseWorld) {
			w.act("sync", "pause")
			w.sourceEnded()
			w.want("paused", "ready", 1)
			w.act("resume")
		}},
		{"the source had not ended it yet", func(w *pauseWorld) {
			w.act("sync", "pause", "resume")
			w.want("the source still ends it", "syncing", 1)
			w.sourceEnded()
			w.m.schedulerTick()
			if l := logOf(w.j); !strings.Contains(l, "copy paused by the operator") || strings.Contains(l, "stopped by the operator") {
				w.t.Fatalf("a pause that was over before the source had ended the copy is said as a stop:\n%s", l)
			}
		}},
		{"it waited for its next automatic try", func(w *pauseWorld) {
			w.act("sync")
			w.m.mu.Lock()
			w.m.passDone(w.j, nil, "giving up after 21 attempts: connection reset by peer")
			tries := w.j.RetryAt != nil
			w.m.mu.Unlock()
			w.act("pause")
			if !tries || w.j.RetryAt != nil {
				w.t.Fatalf("not the case that is meant: tried again before the pause: %v, after it: %v", tries, w.j.RetryAt)
			}
			w.act("resume")
		}},
		{"the manager was started anew after the pause", func(w *pauseWorld) {
			w.act("sync", "pause")
			w.sourceEnded()
			w.restart(false)
			w.want("paused over the restart", "ready", 1)
			w.act("resume")
		}},
		{"the manager was started anew before the source had ended it", func(w *pauseWorld) {
			w.act("sync", "pause")
			w.restart(false)
			w.act("resume")
			w.want("the source still ends it", "ready", 1)
			w.sourceEnded()
		}},
		{"it was resumed, then the manager was started anew before the source had ended it", func(w *pauseWorld) {
			w.act("sync", "pause", "resume")
			w.restart(false)
			w.want("the source still ends it", "ready", 1)
			w.sourceEnded()
		}},
		{"no machine had reported in to the new manager yet", func(w *pauseWorld) {
			w.act("sync", "pause")
			w.sourceEnded()
			w.restart(true)
			w.act("resume")
			w.want("nobody reports in", "ready", 1)
			w.m.mu.Lock()
			w.src.LastSeen = time.Now()
			w.m.mu.Unlock()
			w.want("only the source reports in", "ready", 1)
			w.m.mu.Lock()
			w.m.Nodes[w.j.Receiver].LastSeen = time.Now()
			w.m.mu.Unlock()
			w.m.schedulerTick()
		}},
		{"paused by a release that did not write down that a copy goes on", func(w *pauseWorld) {
			w.act("sync", "pause")
			w.sourceEnded()
			w.m.mu.Lock()
			w.j.PausedCopy = false
			w.m.save()
			w.m.mu.Unlock()
			w.restart(false)
			w.act("resume")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newPauseWorld(t)
			c.run(w)
			w.want("resumed", "syncing", 2)
			if e := earlierPass(w.j); w.j.Passes[0].PersonPaused && (e == nil && w.j.Passes[0].Compared > 0) {
				t.Fatalf("the source is not told that this copy was paused")
			}
		})
	}
}

// What a person asked of the copy they paused still holds when it goes on: every
// block is compared, the change tracking is reset (once).
func TestAPausedCopyKeepsWhatWasAskedOfIt(t *testing.T) {
	w := newPauseWorld(t)
	w.act("verify", "pause")
	w.sourceEnded()
	if l := logOf(w.j); strings.Contains(l, "it is not run again by itself") {
		t.Fatalf("the paused compare is said to be over:\n%s", l)
	}
	w.act("resume")
	w.want("the compare goes on", "syncing", 2)
	if p := w.j.Passes[1]; !p.Rehash || !w.j.RehashAsked {
		t.Fatalf("it is not the compare that was asked for: %+v, asked %v", p, w.j.RehashAsked)
	}

	for _, said := range []string{"", "done"} {
		w := newPauseWorld(t)
		w.m.mu.Lock()
		w.src.Machine = &inventory.Machine{Hostname: "web01", Platform: "vmware"}
		w.m.mu.Unlock()
		w.act("reset-tracking", "pause")
		if err := w.m.report(w.src.ID, w.src.Secret, &Report{Job: w.j.ID, Pass: 1, Done: true, Stopped: true, Error: StoppedByOperator, TrackingReset: said}); err != nil {
			t.Fatal(err)
		}
		w.act("resume")
		w.want("the copy goes on", "syncing", 2)
		if c := lastCmd(w.m, w.src); c.Cmd != "sync" || c.ResetTracking != (said == "") {
			t.Fatalf("the source said %q of the reset; the copy that goes on: %s, resets %v", said, c.Cmd, c.ResetTracking)
		}
	}
}

// A copy that waited its turn when its machine was paused waits its turn again.
func TestAPausedCopyIsBackInItsLine(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	m.Options.CopiesPerHost = 1
	busy, j := w.job("busy", "esx01"), w.job("g1", "esx01")
	w.start(busy)
	w.start(j)
	waited := j.QueuedAt != nil
	m.mu.Unlock()
	for _, a := range []string{"pause", "resume"} {
		if err := m.Action(j.ID, a, ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if !waited || (j.QueuedAt != nil) != (a == "resume") || j.PassNo != 0 {
			t.Errorf("after %s: waited before %v, in the line %v, copies %d\n%s", a, waited, j.QueuedAt != nil, j.PassNo, logOf(j))
		}
		m.mu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	busy.State = "synced"
	m.queueTick()
	if j.State != "syncing" || j.PassNo != 1 {
		t.Fatalf("its turn came: %s after %d copies\n%s", j.State, j.PassNo, logOf(j))
	}
}

// A copy that the schedule started and a person paused goes on once: the next
// one is counted from its end.
func TestAPausedScheduledCopyRunsOnce(t *testing.T) {
	w := newPauseWorld(t)
	w.m.mu.Lock()
	w.j.IntervalMin, w.j.NextSync = 60, time.Now().Add(-time.Second)
	w.m.mu.Unlock()
	w.m.schedulerTick()
	w.want("the schedule started it", "syncing", 1)
	w.act("pause")
	w.sourceEnded()
	w.m.mu.Lock()
	w.j.NextSync = time.Now().Add(-time.Hour) // the pause took longer than the interval
	w.m.mu.Unlock()
	w.want("paused", "ready", 1)
	w.act("resume")
	w.want("resumed", "syncing", 2)
	w.m.mu.Lock()
	w.m.passDone(w.j, nil, "")
	next := time.Until(w.j.NextSync)
	w.m.mu.Unlock()
	w.want("the copy ended", "synced", 2)
	if next < 50*time.Minute {
		t.Fatalf("the next copy is planned in %s", next)
	}
}

// What was over before the pause, or was given up, is not started by the resume;
// and a resume ends no automatic try of a machine that was not paused (a whole
// wave is resumed at once).
func TestWhatAResumeDoesNotStart(t *testing.T) {
	for _, c := range []struct {
		name   string
		acts   []string
		copies int
	}{
		{"nothing was under way", []string{"pause", "resume"}, 0},
		{"the copy was stopped, then the machine paused", []string{"sync", "stop", "ended", "pause", "resume"}, 1},
		{"it was paused while its stop was under way", []string{"sync", "stop", "pause", "ended", "resume"}, 1},
		{"it was paused, and stopped before the source had ended it", []string{"sync", "pause", "stop", "ended", "resume"}, 1},
		{"it was paused, and stopped after the source had ended it", []string{"sync", "pause", "ended", "stop", "resume"}, 1},
		{"it was resumed, and stopped before the source had ended it", []string{"sync", "pause", "resume", "stop", "ended"}, 1},
		{"it went on, and was stopped then", []string{"sync", "pause", "ended", "resume", "stop", "ended", "pause", "resume"}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newPauseWorld(t)
			for _, a := range c.acts {
				if a == "ended" {
					w.sourceEnded()
				} else {
					w.act(a)
				}
			}
			w.want("resumed", "ready", c.copies)
		})
	}

	w := newPauseWorld(t)
	w.act("sync")
	w.m.mu.Lock()
	w.m.passDone(w.j, nil, "giving up after 21 attempts: connection reset by peer")
	w.m.mu.Unlock()
	w.act("resume")
	if w.j.RetryAt == nil || w.j.State != "failed" {
		t.Fatalf("the resume of a machine that was not paused ended its automatic tries: %s, tried again at %v", w.j.State, w.j.RetryAt)
	}
}

// The copy before a cutover goes on after a pause, the cutover does not follow
// it: a person asks for it again.
func TestThePausedCopyBeforeACutoverGoesOnAlone(t *testing.T) {
	m, j, src := lateRig(t)
	m.stopWait = time.Hour
	m.mu.Lock()
	m.cutoverPlanTick()
	before := j.State == "syncing" && j.ThenCutover
	m.mu.Unlock()
	w := &pauseWorld{t, m, j, src}
	w.act("pause")
	w.sourceEnded()
	w.act("resume")
	w.want("resumed", "syncing", 3)
	if !before || j.ThenCutover || j.CutoverPlan != nil {
		t.Fatalf("a cutover followed the copy before the pause: %v, now: %v, planned: %v", before, j.ThenCutover, j.CutoverPlan)
	}
}

// A copy that a person orders ends the pause, whichever copy it is. A compare of
// a paused machine that had to wait its turn never began.
func TestACopyThatIsOrderedEndsThePause(t *testing.T) {
	for _, a := range []string{"sync", "start", "verify"} {
		w := newPauseWorld(t)
		w.act("pause", a)
		w.want(a, "syncing", 1)
		if w.j.Paused {
			t.Errorf("%s: the machine is still paused", a)
		}
	}
}

// The wave of the machine runs as many copies as it may: the copy that goes on
// says so, and begins when there is room.
func TestAPausedCopyKeepsToTheLimitOfItsWave(t *testing.T) {
	w := newPauseWorld(t)
	// room: whether another machine of the wave is not copying just now.
	room := func(there bool) {
		w.m.mu.Lock()
		defer w.m.mu.Unlock()
		w.j.Wave, w.m.Waves = "w-a", map[string]*Wave{"w-a": {Name: "w-a", MaxCopies: 1}}
		if w.m.Jobs["other"] = (&Job{ID: "other", Name: "other", Wave: "w-a", State: "syncing"}); there {
			delete(w.m.Jobs, "other")
		}
	}
	w.act("sync", "pause")
	w.sourceEnded()
	room(false)
	w.act("resume")
	w.m.schedulerTick()
	if w.j.State != "ready" || !strings.Contains(w.j.Detail, "waits its turn: wave w-a takes 1 at once; place 1 of 1 in its line") {
		t.Fatalf("no room in its wave: %s %q", w.j.State, w.j.Detail)
	}
	w.act("pause")
	if strings.HasPrefix(w.j.Detail, "waits") {
		t.Errorf("paused, and its line says %q", w.j.Detail)
	}
	w.act("resume")
	room(true)
	w.m.schedulerTick()
	w.want("there is room", "syncing", 2)
	w.act("pause")
	w.sourceEnded()
	room(false)
	w.act("resume", "stop")
	if strings.HasPrefix(w.j.Detail, "waits") {
		t.Errorf("stopped, and its line says %q", w.j.Detail)
	}
	room(true)
	w.m.schedulerTick()
	w.want("stopped while it waited", "ready", 2)
}

// A person stops a copy that has not begun: it is taken back with what was asked
// of it, and the schedule does not start it at the next round.
func TestAStopTakesBackACopyThatWaits(t *testing.T) {
	for _, acts := range [][]string{{"stop"}, {"pause", "stop", "resume"}, {"pause", "sync", "stop"}} {
		t.Run(strings.Join(acts, ","), func(t *testing.T) {
			w := newPaceWorld(t)
			m := w.m
			m.mu.Lock()
			m.Options.CopiesPerHost = 1
			busy, j := w.job("busy", "esx01"), w.job("g1", "esx01")
			j.IntervalMin, j.NextSync = 60, w.now.Add(-time.Minute)
			w.start(busy)
			m.mu.Unlock()
			for _, a := range append([]string{"verify"}, acts...) {
				if err := m.Action(j.ID, a, ""); err != nil {
					t.Fatalf("%s: %v", a, err)
				}
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			busy.State = "synced"
			m.queueTick()
			if j.QueuedAt != nil || j.PausedCopy || j.PassNo != 0 || j.State != "ready" || strings.HasPrefix(j.Detail, "waits") {
				t.Fatalf("in the line %v, goes on %v, %s after %d copies, detail %q\n%s", j.QueuedAt != nil, j.PausedCopy, j.State, j.PassNo, j.Detail, logOf(j))
			}
			if j.RehashAsked || j.RehashNext || j.NextSync.Before(w.now.Add(50*time.Minute)) {
				t.Errorf("the compare is still asked for: %v %v; the next copy starts at %s", j.RehashAsked, j.RehashNext, j.NextSync)
			}
		})
	}
}
