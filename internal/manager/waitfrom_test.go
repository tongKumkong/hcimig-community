package manager

import (
	"strings"
	"testing"
	"time"
)

// Q3, the lab, release 144: "its turn came after 37m28s" for a copy the
// manager had paused after 20 minutes of running: it keeps its old place
// in the line (QueuedAt: when it started), and the wait was counted from
// there. Only the waiting counts.
func TestTurnCameCountsOnlyTheWaiting(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 1
	a, b := w.job("a", "esx01"), w.job("b", "esx01")
	b.Passes = []Pass{{OK: true}}
	b.paceQueued = w.now // its place in the line: when it started
	w.start(b)
	w.now = w.now.Add(20 * time.Minute) // it runs 20 minutes
	b.pacePaused = "with 2 copies at once host esx01 answered 7.1 times slower than with one"
	if err := m.stopPass(b, false); err != nil {
		t.Fatal(err)
	}
	m.passStopped(b, true, "")
	if b.QueuedAt == nil || b.WaitFrom == nil {
		t.Fatalf("the paused copy is not back in the line: %+v %+v", b.QueuedAt, b.WaitFrom)
	}
	w.start(a) // the host's one copy now
	w.now = w.now.Add(5 * time.Minute)
	a.State = "synced" // a is over
	m.queueTick()
	if b.State != "syncing" {
		t.Fatalf("the paused copy did not start again: %s %q", b.State, b.Detail)
	}
	l := logOf(b)
	if !strings.Contains(l, "its turn came after 5m0s") {
		t.Fatalf("the wait is not 5 minutes:\n%s", l)
	}
	if b.WaitFrom != nil {
		t.Fatalf("WaitFrom kept after the start")
	}
}
