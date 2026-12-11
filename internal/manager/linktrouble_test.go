package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// linkFix: a group whose member b runs its copy before the cutover and
// whose reader only says, through its own log, that it cannot reach the
// new VM (the lab, release 141: 7443 blocked on one member).
type linkFix struct {
	*groupFix
	b   *Job
	seq uint64
}

func newLinkFix(t *testing.T, holdAfter time.Duration) *linkFix {
	f := &linkFix{groupFix: newGroupFix(t)}
	groupHoldAfter = holdAfter
	f.add("a", "shop", 1, "keep", "linux", "")
	f.b = f.add("b", "shop", 2, "keep", "linux", "")
	f.with(func(m *Manager) {
		now := time.Now()
		m.Nodes["s-b"].JobID = "b" // the agent's own job: its lines are taken
		f.b.State, f.b.Detail, f.b.PassNo = "syncing", "copying", 2
		f.b.Passes = append(f.b.Passes, Pass{Start: now})
		g := m.AppGroups["shop"]
		g.Cut = &GroupCut{Phase: "copies-before", Asked: now, By: "anna", Tiers: 2, Members: map[string]*GroupMember{
			"a": {Tier: 1, CopyAsked: &now, CaughtUp: true}, "b": {Tier: 2, CopyAsked: &now}}}
		m.groupStep(g)
	})
	return f
}

// say sends one line of b's reader to the manager, as its log shipper does.
func (f *linkFix) say(level, msg string, fields trace.F) {
	f.t.Helper()
	f.seq++
	e := trace.Event{T: time.Now().UTC(), Seq: f.seq, Job: "b", Pass: f.b.PassNo, Step: "connect", Level: level, Msg: msg, F: fields}
	raw, _ := json.Marshal(e)
	if _, err := f.m.ingest("s-b", "ss-b", &trace.Batch{Stream: "b-1", FromSeq: f.seq, Events: []json.RawMessage{raw}}, len(raw)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *linkFix) retrying(attempt int) {
	f.say(trace.Warn, "connection to 10.0.9.33:7443 lost or refused; retrying in 2s (attempt 1 of 20)",
		trace.F{"target": "10.0.9.33:7443", "attempt": attempt, "of": 20, "error": "dial tcp 10.0.9.33:7443: i/o timeout"})
}

func (f *linkFix) notes() (s string) {
	f.with(func(m *Manager) { s = strings.Join(m.groupCutNotes(m.AppGroups["shop"].Cut), " | ") })
	return s
}

// L1 (G4 on release 141): a member whose copy before the cutover only says
// that it retries is named at once, and holds the group after the group's
// hold time without waiting for the copy to give up.
func TestGroupCopyBeforeRetryNamedAndHeld(t *testing.T) {
	f := newLinkFix(t, 150*time.Millisecond)
	if got := f.phase("shop"); got != "copies-before" {
		t.Fatalf("before any word: %s", got)
	}
	f.retrying(1)
	n := f.notes()
	if !strings.Contains(n, "b: its copy before the cutover cannot reach the new VM, retrying since") || !strings.Contains(n, "attempt 1 of 20") || !strings.Contains(n, "i/o timeout") {
		t.Fatalf("the group's notes after the first warning: %q", n)
	}
	if got := f.phase("shop"); got != "copies-before" {
		t.Fatalf("held before the hold time: %s", got)
	}
	f.retrying(2)
	if n := f.notes(); !strings.Contains(n, "attempt 2 of 20") {
		t.Fatalf("the attempt is not followed: %q", n)
	}
	time.Sleep(170 * time.Millisecond)
	f.tick()
	if got := f.phase("shop"); got != "copies-before held:copy-stuck" {
		t.Fatalf("after the hold time with no progress: %s", got)
	}
	f.with(func(m *Manager) {
		h := m.AppGroups["shop"].Cut.Hold
		if h.Job != "b" || !strings.Contains(h.Text, "cannot reach the new VM") || !strings.Contains(h.Text, "no progress for") || strings.Join(h.Choices, ",") != "retry,start-good,give-up" {
			t.Fatalf("the hold: %+v", h)
		}
	})

	// Try again: its copy still tries by itself; it gets the hold time again.
	if code, out := f.post("/api/app-groups/shop/retry", ""); code != 200 {
		t.Fatalf("retry: %d %v", code, out["_raw"])
	}
	f.retrying(3)
	f.tick()
	if got := f.phase("shop"); got != "copies-before" {
		t.Fatalf("held again at once after try again: %s", got)
	}
	f.with(func(m *Manager) {
		d := m.AppGroups["shop"].Cut.Decisions
		if len(d) != 1 || !strings.Contains(d[0], "try again: b (its copy still tries by itself") {
			t.Fatalf("decisions: %v", d)
		}
	})
	// It gets through again: named no more.
	f.say(trace.Info, "reconnected to 10.0.9.33:7443 after 3 attempt(s); blocks already delivered are not sent again", trace.F{"attempt": 3})
	if n := f.notes(); strings.Contains(n, "cannot reach") {
		t.Fatalf("still named after it reconnected: %q", n)
	}
	time.Sleep(170 * time.Millisecond)
	f.tick()
	if got := f.phase("shop"); got != "copies-before" {
		t.Fatalf("held although it got through again: %s", got)
	}
}

// Go on without it: the member whose copy cannot reach its new VM is left
// out and the others go on to their final copies.
func TestGroupCopyBeforeRetryLeftOut(t *testing.T) {
	f := newLinkFix(t, 50*time.Millisecond)
	f.retrying(1)
	time.Sleep(70 * time.Millisecond)
	f.tick()
	if got := f.phase("shop"); got != "copies-before held:copy-stuck" {
		t.Fatalf("not held: %s", got)
	}
	// b's copy is on its automatic try 1 of 5 (it runs, nothing pending).
	f.with(func(m *Manager) { f.b.RetryNo, f.b.RetryMax = 1, 5 })
	if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
		t.Fatalf("start-good: %d %v", code, out["_raw"])
	}
	f.with(func(m *Manager) {
		c := m.AppGroups["shop"].Cut
		if !strings.Contains(c.Members["b"].Out, "could not reach the new VM") || c.Phase == "copies-before" {
			t.Fatalf("b out %q, phase %s", c.Members["b"].Out, c.Phase)
		}
		// Its copy goes on as its own: the count of tries is not set back
		// (the lab, release 143: "1 of 5" twice).
		if f.b.RetryNo != 1 {
			t.Fatalf("the left-out member's count of automatic tries was set back: %d", f.b.RetryNo)
		}
	})
	if f.finals("a") != 1 {
		t.Fatalf("a's final copy was not started: %s", f.phase("shop"))
	}
}

// A copy that gives up while the group is held for it keeps the group
// held, now as a failed copy.
func TestGroupCopyStuckThenFailedStaysHeld(t *testing.T) {
	f := newLinkFix(t, 50*time.Millisecond)
	f.retrying(1)
	time.Sleep(70 * time.Millisecond)
	f.tick()
	f.with(func(m *Manager) {
		later := time.Now().Add(10 * time.Minute)
		f.b.State, f.b.Detail, f.b.RetryAt = "failed", "connection to 10.0.9.33:7443 lost or refused after 20 attempts", &later
	})
	f.tick()
	if got := f.phase("shop"); got != "copies-before held:copy-failed" {
		t.Fatalf("after the copy gave up: %s", got)
	}
}
