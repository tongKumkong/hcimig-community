package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// The lab sequence of release 142 (lane linux, group g142) replayed on a
// fake clock: a member's copy before the cutover loses its data link, its
// reader retries every 60 s (20 attempts), the new VM's receiver ends its
// session; the group's hold time is 3 minutes. The scheduler's parts run
// every 15 s as they do on a manager (passWatchTick, the automatic tries,
// the group's step).
type replay struct {
	*groupFix
	b     *Job
	clk   time.Time
	t0    time.Time
	seq   uint64
	done  int64 // what b's reader has copied so far
	tick  time.Duration
	heldF time.Time // when the group was first seen held
}

func newReplay(t *testing.T) *replay {
	r := &replay{groupFix: newGroupFix(t), tick: 15 * time.Second}
	groupHoldAfter = 3 * time.Minute
	r.add("a", "shop", 1, "keep", "linux", "")
	r.b = r.add("b", "shop", 2, "keep", "linux", "")
	// The fake clock runs an hour behind the real one: what a node says
	// is never taken as later than the manager's real clock.
	r.clk = time.Now().Add(-time.Hour).Truncate(time.Second)
	r.t0 = r.clk
	r.with(func(m *Manager) {
		m.now = func() time.Time { return r.clk }
		now := r.clk
		m.Nodes["s-b"].JobID = "b"
		r.b.State, r.b.Detail, r.b.PassNo = "syncing", "copying", 2
		r.b.Passes = append(r.b.Passes, Pass{Start: now})
		g := m.AppGroups["shop"]
		g.Cut = &GroupCut{Phase: "copies-before", Asked: now, By: "anna", Tiers: 2, Members: map[string]*GroupMember{
			"a": {Tier: 1, CopyAsked: &now, CaughtUp: true}, "b": {Tier: 2, CopyAsked: &now}}}
		m.groupStep(g)
	})
	return r
}

// report: b's reader reports its progress (moved: it copied more).
func (r *replay) report(moved bool) {
	r.t.Helper()
	if moved {
		r.done += 64 << 20
	}
	var pass int
	r.with(func(m *Manager) { pass = r.b.PassNo })
	if err := r.m.report("s-b", "ss-b", &Report{Job: "b", Pass: pass, Progress: &transfer.Progress{Disks: 1, TotalSize: 10 << 30, TotalDone: r.done, SentBytes: r.done, Phase: "syncing"}}); err != nil {
		r.t.Fatal(err)
	}
}

// say: one line of b's reader, as its log shipper sends it.
func (r *replay) say(level, msg string, fields trace.F) {
	r.t.Helper()
	r.seq++
	var pass int
	r.with(func(m *Manager) { pass = r.b.PassNo })
	e := trace.Event{T: r.clk.UTC(), Seq: r.seq, Job: "b", Pass: pass, Step: "connect", Level: level, Msg: msg, F: fields}
	raw, _ := json.Marshal(e)
	if _, err := r.m.ingest("s-b", "ss-b", &trace.Batch{Stream: "b-1", FromSeq: r.seq, Events: []json.RawMessage{raw}}, len(raw)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *replay) retrying(attempt int, wait time.Duration) {
	r.say(trace.Warn, fmt.Sprintf("connection to 10.0.5.128:7443 lost or refused; retrying in %s (attempt %d of 20)", wait, attempt),
		trace.F{"target": "10.0.5.128:7443", "attempt": attempt, "of": 20, "wait_s": int64(wait / time.Second), "error": "dial tcp 10.0.5.128:7443: i/o timeout"})
}

// sessionEnded: b's new VM says its session ended (the block cut an open
// data session: the receiver's read timed out).
func (r *replay) sessionEnded() {
	r.with(func(m *Manager) {
		m.Nodes["r-b"].Status, _ = json.Marshal(transfer.Status{Phase: "failed", LastError: "read tcp 10.0.5.128:7443->10.0.5.242:49502: i/o timeout", Updated: r.clk})
	})
}

// step: the scheduler's parts, then the clock moves on by one tick.
func (r *replay) step() {
	r.with(func(m *Manager) {
		for _, n := range m.Nodes {
			n.LastSeen = time.Now()
		}
		m.passWatchTick()
		for _, j := range m.Jobs {
			if j.RetryAt != nil && j.State == "failed" {
				m.runRetry(j)
			}
		}
		m.appGroupTick()
		if c := m.AppGroups["shop"].Cut; c.Hold != nil && r.heldF.IsZero() {
			r.heldF = r.clk
		}
	})
	r.clk = r.clk.Add(r.tick)
}

func (r *replay) state() (state, hold string, retryNo int, lt bool) {
	r.with(func(m *Manager) {
		state, retryNo, lt = r.b.State, r.b.RetryNo, r.b.LinkTrouble != nil
		if h := m.AppGroups["shop"].Cut.Hold; h != nil {
			hold = h.Why
		}
	})
	return
}

// K1, the open session cut: the reader retries for 20 minutes; the manager
// leaves the retry to it (no pass.lost, no automatic try of its own), the
// group is held 3 minutes after the last progress, within one tick, and
// stays held; link_trouble stays.
func TestReplayOpenSessionCutHeldAtHoldTime(t *testing.T) {
	r := newReplay(t)
	lastMoved := r.clk
	for r.clk.Sub(r.t0) < 20*time.Second { // copying
		r.report(true)
		lastMoved = r.clk
		r.step()
	}
	r.sessionEnded()
	attempt, nextWarn := 0, r.clk.Add(10*time.Second)
	for r.clk.Sub(r.t0) < 21*time.Minute {
		if attempt < 20 && !r.clk.Before(nextWarn) {
			attempt++
			r.retrying(attempt, time.Minute)
			nextWarn = r.clk.Add(time.Minute)
		}
		r.report(false) // the reader reports every few seconds, numbers unchanged
		r.step()
		state, hold, retryNo, lt := r.state()
		if state != "syncing" || retryNo != 0 {
			r.with(func(m *Manager) { t.Logf("%s", strings.Join(r.b.Log, "\n")) })
			t.Fatalf("at %s: the manager took the retry from the reader: state %s, automatic try %d", r.clk.Sub(r.t0), state, retryNo)
		}
		if attempt > 0 && !lt {
			t.Fatalf("at %s: link_trouble lost while the reader retries", r.clk.Sub(r.t0))
		}
		if !r.heldF.IsZero() && hold != "copy-stuck" {
			t.Fatalf("at %s: the hold was lifted (%q) without progress or a person", r.clk.Sub(r.t0), hold)
		}
	}
	if r.heldF.IsZero() {
		t.Fatal("never held")
	}
	if d := r.heldF.Sub(lastMoved); d < 3*time.Minute || d > 3*time.Minute+r.tick {
		t.Fatalf("held %s after the last progress, want 3 min (+ one tick of %s)", d, r.tick)
	}
	r.with(func(m *Manager) {
		if strings.Contains(strings.Join(r.b.Log, "\n"), "pass.lost") {
			t.Fatalf("the pass was ended as lost:\n%s", strings.Join(r.b.Log, "\n"))
		}
		if h := r.b.Heard; h == nil || !strings.Contains(h.Text, "tries to reach it again by itself (attempt 20 of 20") {
			t.Fatalf("what the job says it heard: %+v", h)
		}
	})

	// The reader's word stops (20 attempts spent, the program silent): the
	// existing rule ends the pass; the group stays held, as a failed copy.
	for i := 0; i < 20; i++ {
		r.report(false)
		r.step()
	}
	state, hold, retryNo, _ := r.state()
	if state != "failed" && retryNo == 0 {
		t.Fatalf("a pass whose reader fell silent is kept alive: %s, try %d", state, retryNo)
	}
	if hold != "copy-stuck" && hold != "copy-failed" {
		t.Fatalf("the hold was lifted after the pass ended: %q", hold)
	}
}

// K1, the copy that never connected (the dial fails from the start): held
// 3 minutes after the order, within one tick.
func TestReplayNeverConnectedHeldAtHoldTime(t *testing.T) {
	r := newReplay(t)
	attempt, nextWarn := 0, r.clk.Add(5*time.Second)
	for r.clk.Sub(r.t0) < 8*time.Minute {
		if !r.clk.Before(nextWarn) {
			attempt++
			r.retrying(attempt, time.Minute)
			nextWarn = r.clk.Add(time.Minute)
		}
		r.step()
		if _, hold, _, _ := r.state(); !r.heldF.IsZero() && hold != "copy-stuck" {
			t.Fatalf("at %s: hold %q", r.clk.Sub(r.t0), hold)
		}
	}
	if d := r.heldF.Sub(r.t0); r.heldF.IsZero() || d < 3*time.Minute || d > 3*time.Minute+r.tick {
		t.Fatalf("held %s after the order (held: %v), want 3 min (+ one tick)", d, !r.heldF.IsZero())
	}
}

// A short blip: the session is cut, the reader retries once and gets
// through again, data moves: never held, link_trouble gone.
func TestReplayShortBlipNotHeld(t *testing.T) {
	r := newReplay(t)
	for r.clk.Sub(r.t0) < time.Minute {
		r.report(true)
		r.step()
	}
	r.sessionEnded()
	r.retrying(1, 5*time.Second)
	r.step()
	r.step()
	r.say(trace.Info, "reconnected to 10.0.5.128:7443 after 1 attempt(s); blocks already delivered are not sent again", trace.F{"attempt": 1})
	for r.clk.Sub(r.t0) < 10*time.Minute {
		r.report(true)
		r.step()
	}
	state, hold, _, lt := r.state()
	if !r.heldF.IsZero() || hold != "" || state != "syncing" || lt {
		t.Fatalf("a blip that passed: held at %v (%q), %s, link trouble %v", r.heldF, hold, state, lt)
	}
}

// The hold stays when the manager's own automatic try starts a pass
// (after the reader gave up) and is over when that pass moves data.
func TestReplayHoldStaysOverManagerRetry(t *testing.T) {
	r := newReplay(t)
	attempt, nextWarn := 0, r.clk
	for r.clk.Sub(r.t0) < 4*time.Minute {
		if !r.clk.Before(nextWarn) {
			attempt++
			r.retrying(attempt, time.Minute)
			nextWarn = r.clk.Add(time.Minute)
		}
		r.step()
	}
	if _, hold, _, _ := r.state(); hold != "copy-stuck" {
		t.Fatalf("not held: %q", hold)
	}
	// The reader gives up: its pass ends failed; the manager tries again.
	var pass int
	r.with(func(m *Manager) { pass = r.b.PassNo })
	if err := r.m.report("s-b", "ss-b", &Report{Job: "b", Pass: pass, Done: true, Error: "connection to 10.0.5.128:7443 lost or refused: giving up after 20 attempts: dial tcp: i/o timeout"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ { // past the first automatic try (1 min)
		r.step()
	}
	state, hold, retryNo, lt := r.state()
	if state != "syncing" || retryNo != 1 {
		t.Fatalf("the automatic try did not start: %s, try %d", state, retryNo)
	}
	if hold != "copy-failed" && hold != "copy-stuck" {
		t.Fatalf("the manager's automatic try lifted the hold: %q", hold)
	}
	if !lt {
		t.Fatal("link_trouble cleared by the manager's automatic try")
	}
	// The new pass moves data: the hold is over, the tries count anew.
	r.report(false)
	r.step()
	r.report(true)
	r.report(true)
	r.step()
	state, hold, retryNo, lt = r.state()
	if hold != "" || lt || retryNo != 0 {
		t.Fatalf("after real progress: hold %q, link trouble %v, try %d", hold, lt, retryNo)
	}
}

// The automatic tries count up over passes that are lost and taken up
// again (the lab: "automatic try 1 of 5" each round).
func TestRetryCountSurvivesResumedPass(t *testing.T) {
	m, j, _, rcv := watchSetup(t, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	for round := 1; round <= 3; round++ {
		j.Passes[len(j.Passes)-1].Start = time.Now().Add(-10 * time.Minute)
		j.progAt = time.Time{}
		rcvSays(rcv, "failed", "read tcp: i/o timeout")
		m.passWatchTick()
		if j.State != "failed" || j.RetryNo != round {
			t.Fatalf("round %d: %s, try %d (%q)", round, j.State, j.RetryNo, j.Detail)
		}
		if !m.resumeLost(j, &Report{Pass: j.PassNo}) || j.State != "syncing" {
			t.Fatalf("round %d: not taken up: %s", round, j.State)
		}
		rcv.Status = nil
	}
}

// How long a reader's warning keeps the retry its own: twice the pause it
// announced plus a minute; an older reader's pause is read from its words;
// a warning of an earlier pass does not count.
func TestReaderRetryingWindow(t *testing.T) {
	m := &Manager{}
	now := time.Now()
	j := &Job{PassNo: 3, LinkTrouble: &LinkTrouble{Last: now, Pass: 3, WaitS: 5}}
	if !m.readerRetrying(j, now.Add(69*time.Second)) || m.readerRetrying(j, now.Add(71*time.Second)) {
		t.Fatal("5 s pause: fresh for 70 s")
	}
	j.LinkTrouble.WaitS = 0
	if !m.readerRetrying(j, now.Add(179*time.Second)) || m.readerRetrying(j, now.Add(181*time.Second)) {
		t.Fatal("no pause said: fresh for 3 min")
	}
	j.LinkTrouble.Pass = 2
	if m.readerRetrying(j, now) {
		t.Fatal("a warning of an earlier pass counted")
	}
	f := newReplay(t)
	f.say(trace.Warn, "connection to 10.0.5.128:7443 lost or refused; retrying in 30s (attempt 6 of 20)", trace.F{"attempt": 6, "of": 20})
	f.with(func(m *Manager) {
		if lt := f.b.LinkTrouble; lt == nil || lt.WaitS != 30 || lt.Pass != f.b.PassNo {
			t.Fatalf("an older reader's pause: %+v", lt)
		}
	})
}
