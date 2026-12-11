package manager

import (
	"testing"
	"time"

	"hcimig/internal/dest"
)

// One problem is told once: a job that failed before the watch began is
// not told when its source, offline meanwhile, reports again and the row's
// cause turns back to the failure (the lab, 2026-12-10: a job failed on
// 12-05 was sent as machine.failed 39 s after its reader enrolled again).
// Once the machine is fine again, its next failure is news.
func TestNotifyOldProblemIsNotNewWhenItsCauseChanges(t *testing.T) {
	h := newHookSrv(t)
	m, _, _ := notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	defer func() { notifyRetry = old }()
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(-48 * time.Hour), wake: make(chan struct{}, 1)}
	m.Nodes["s"] = src
	j := &Job{ID: "a", Name: "a", SourceNode: "s", State: "failed", FailedStep: "finalize", Destination: "manual", Spec: &dest.VMSpec{Name: "a"},
		Passes: []Pass{{Start: time.Now().Add(-48 * time.Hour), Seconds: 5}}}
	m.Jobs["a"] = j
	m.save()
	m.mu.Unlock()
	now := time.Now()
	m.testWatch(now)
	m.notifyFlush()
	m.ntf.wg.Wait()
	// The source reports again: the row is the old failure again.
	m.mu.Lock()
	src.LastSeen = time.Now().Add(time.Hour)
	m.save()
	m.mu.Unlock()
	for i := 1; i <= 3; i++ {
		m.testWatch(now.Add(time.Duration(i) * 11 * time.Minute))
	}
	m.notifyFlush()
	m.ntf.wg.Wait()
	if msgs := h.msgs(t); len(msgs) != 0 {
		t.Fatalf("an old problem was told as new: %+v", msgs)
	}
	// A copy runs (the machine is fine), then fails anew: told.
	m.mu.Lock()
	j.State, j.FailedStep = "syncing", ""
	m.save()
	m.mu.Unlock()
	m.testWatch(now.Add(40 * time.Minute))
	m.mu.Lock()
	j.State, j.FailedStep = "failed", "pass.done"
	m.save()
	m.mu.Unlock()
	m.testRound()
	if msgs := h.msgs(t); len(msgs) != 1 || msgs[0].Kind != "machine.failed" {
		t.Fatalf("the new failure: %+v", msgs)
	}
}

// What is over when the gathered events are sent is not sent: a cutover
// held by the hook before the start, started by a person before the
// message went out, is told as cut over only (the lab, 2026-12-10: the
// "held" message came 15 s after the start, with "cutover.done").
func TestNotifyDoesNotSendAStateThatIsOver(t *testing.T) {
	h := newHookSrv(t)
	m, _, _ := notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	defer func() { notifyRetry = old }()
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	m.Nodes["s"] = src
	j := &Job{ID: "a", Name: "a", SourceNode: "s", State: "synced", Destination: "manual", Spec: &dest.VMSpec{Name: "a"},
		Passes: []Pass{{OK: true, Start: time.Now(), Seconds: 5}}}
	m.Jobs["a"] = j
	m.save()
	m.mu.Unlock()
	m.testRound()
	m.mu.Lock()
	j.State, j.FailedStep = "failed", "hook.before-start"
	m.save()
	m.mu.Unlock()
	m.testWatch(time.Now())
	m.ntf.mu.Lock()
	queued := len(m.ntf.queue)
	m.ntf.mu.Unlock()
	if queued != 1 {
		t.Fatalf("the hold was not gathered (%d)", queued)
	}
	m.mu.Lock()
	j.State, j.FailedStep = "done", ""
	m.save()
	m.mu.Unlock()
	m.testRound()
	msgs := h.msgs(t)
	if len(msgs) != 1 || msgs[0].Kind != "cutover.done" {
		t.Fatalf("sent: %+v", msgs)
	}
}
