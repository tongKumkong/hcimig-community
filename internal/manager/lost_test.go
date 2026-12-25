package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// A source that does not report for a few minutes during a copy (the link
// between the sites was down) is given up by the manager, but the source
// itself goes on with the same copy when the link returns. The manager then
// takes the copy back instead of showing "failed" for a copy that runs:
//   - a report on the pass that was given up makes the job "copying" again
//     and drops the planned automatic tries;
//   - when an automatic try already started a new pass and the source
//     refuses it ("still busy with the previous pass"), the new pass is
//     withdrawn and the old one counts again.
//
// In both cases the end of the old pass finishes the job normally. A source
// that really is gone gets its automatic try as before.
func TestCopyThatOutlivedAnOutageIsTakenBack(t *testing.T) {
	setup := func() (*Manager, *Job, *Node) {
		m, _ := collectorManager(t, t.TempDir())
		m.mu.Lock()
		defer m.mu.Unlock()
		src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1)}
		rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		m.Nodes["s"], m.Nodes["r"] = src, rcv
		j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t", Spec: &dest.VMSpec{Name: "j1"}}
		m.Jobs["j1"] = j
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		src.queue = nil
		// The link goes down: nothing from the source for longer than allowed.
		src.LastSeen = time.Now().Add(-m.silentAfter - time.Second)
		m.mu.Unlock()
		m.schedulerTick()
		m.mu.Lock()
		if j.State != "failed" || j.LostPass != 1 || j.RetryAt == nil {
			t.Fatalf("after the silence: state %q, lost pass %d, retry planned %v", j.State, j.LostPass, j.RetryAt != nil)
		}
		return m, j, src
	}
	report := func(m *Manager, r Report) {
		t.Helper()
		if err := m.report("s", "a", &r); err != nil {
			t.Fatal(err)
		}
	}
	finish := func(m *Manager, j *Job) {
		t.Helper()
		report(m, Report{Job: "j1", Pass: 1, Done: true, Result: &transfer.SendResult{}})
		m.mu.Lock()
		defer m.mu.Unlock()
		if j.State != "synced" || len(j.Passes) != 1 || !j.Passes[0].OK || j.Passes[0].Error != "" || j.PassNo != 1 || j.LostPass != 0 {
			t.Fatalf("after the old pass ended: state %q, passes %+v, pass number %d", j.State, j.Passes, j.PassNo)
		}
		if !strings.Contains(strings.Join(j.Log, "\n"), "goes on where it was") {
			t.Fatalf("the job's log does not say that the copy was taken back:\n%s", strings.Join(j.Log, "\n"))
		}
	}

	// 1. The source reports progress on the pass that was given up.
	m, j, _ := setup()
	report(m, Report{Job: "j1", Pass: 1, Progress: &transfer.Progress{}})
	m.mu.Lock()
	// The try spent still counts until the copy moves data (K1, release
	// 142: the count stayed at "1 of 5" over many such rounds).
	if j.State != "syncing" || j.RetryAt != nil || j.RetryNo != 1 || j.Detail != "" || j.Passes[0].Error != "" {
		t.Fatalf("after its report: state %q (%s), retry planned %v, pass %+v", j.State, j.Detail, j.RetryAt != nil, j.Passes[0])
	}
	m.mu.Unlock()
	finish(m, j)

	// 2. The automatic try came first and the source refused it.
	m, j, src := setup()
	m.mu.Lock()
	src.LastSeen = time.Now()
	at := time.Now().Add(-time.Second)
	j.RetryAt = &at
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	if j.State != "syncing" || j.PassNo != 2 || len(j.Passes) != 2 {
		t.Fatalf("after the automatic try: state %q, pass %d, %d pass records", j.State, j.PassNo, len(j.Passes))
	}
	m.mu.Unlock()
	// The answer now says with what and since when (H2): still that answer.
	report(m, Report{Job: "j1", Pass: 2, Done: true, Error: SourceBusy + ": that copy runs since 02:14:15 UTC (2m19s)"})
	m.mu.Lock()
	if j.State != "syncing" || j.PassNo != 1 || len(j.Passes) != 1 || j.RetryAt != nil {
		t.Fatalf("after the refusal: state %q (%s), pass %d, %d pass records", j.State, j.Detail, j.PassNo, len(j.Passes))
	}
	m.mu.Unlock()
	finish(m, j)

	// 3. The old pass ends with an error after all: it stays failed.
	m, j, _ = setup()
	report(m, Report{Job: "j1", Pass: 1, Done: true, Error: "the source disk could not be read"})
	m.mu.Lock()
	if j.State != "failed" {
		t.Fatalf("an old pass that ended with an error: state %q", j.State)
	}
	m.mu.Unlock()

	// 4. A refusal without a pass that was given up: nothing was read for the
	// order, so it is withdrawn and the copy waits until the source is free
	// (sourcewait.go). It used to be a failure that nothing tried again.
	m, j, src = setup()
	m.mu.Lock()
	j.LostPass = 0
	src.LastSeen = time.Now()
	at = time.Now().Add(-time.Second)
	j.RetryAt = &at
	m.mu.Unlock()
	m.schedulerTick()
	report(m, Report{Job: "j1", Pass: 2, Done: true, Error: SourceBusy})
	m.mu.Lock()
	state, pass, waits, detail := j.State, j.PassNo, j.SourceWait != nil, j.Detail
	m.mu.Unlock()
	if state != "ready" || pass != 1 || !waits || !strings.Contains(detail, "still busy with an earlier copy; this copy starts by itself") {
		t.Fatalf("a refusal with nothing to take back: state %q, pass %d, waits %v (%q)", state, pass, waits, detail)
	}
}
