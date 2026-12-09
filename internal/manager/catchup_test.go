package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// The final pass of a cutover runs with the source paused or shut down:
// what it has to bring over is outage. A source whose platform names what
// was written since the last copy is therefore brought up to date first,
// while it keeps running, when the last copy is not fresh; the final pass
// follows by itself. Sources that gain nothing from it (not written to, or
// unable to say what changed), a fresh copy, and a job with catch_up=off go
// straight to the final pass. A catch-up that fails or is stopped is not
// followed by the cutover.
func TestCutoverCatchesUpFirst(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	m.mu.Unlock()
	tracked := &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}, Changes: []string{"52 aa/7"}}
	quiet := &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}}
	var j *Job
	fresh := func(memo *transfer.PassMemo, age time.Duration, params map[string]string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		// A trusted record (trust.go): a checked one compares everything
		// before the cutover instead (trust_test.go).
		if params == nil {
			params = map[string]string{}
		}
		params["change_record"] = RecordTrusted
		j = &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t",
			Spec: &dest.VMSpec{Name: "j1"}, Memo: memo, PassNo: 1, Params: params,
			Passes: []Pass{{OK: true, Start: time.Now().Add(-age - 100*time.Second), Seconds: 100}}}
		m.Jobs["j1"] = j
		src.queue, rcv.queue = nil, nil
	}
	sent := func() (final []bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, c := range src.queue {
			if c.Cmd == "sync" {
				final = append(final, c.Final)
			}
		}
		src.queue = nil
		return
	}
	one := func(what string, got []bool, want bool) {
		t.Helper()
		if len(got) != 1 || got[0] != want {
			t.Fatalf("%s: sync commands (final?) %v, want one with final=%v", what, got, want)
		}
	}
	state := func() (string, bool) { m.mu.Lock(); defer m.mu.Unlock(); return j.State, j.ThenCutover }

	// 1. Tracked source, last copy 20 minutes old: a catch-up first, then
	//    the final pass by itself.
	fresh(tracked, 20*time.Minute, nil)
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	one("old copy", sent(), false)
	if st, then := state(); st != "syncing" || !then {
		t.Fatalf("during the catch-up: state %q, then-cutover %v", st, then)
	}
	// Asked again while that copy runs: refused, and nothing is changed
	// for it. The cutover on its way stays, and no command goes out.
	m.mu.Lock()
	asked := *j.CutoverAsked
	m.mu.Unlock()
	if err := m.Action("j1", "cutover", ""); err == nil || !strings.Contains(err.Error(), "already on its way") {
		t.Fatalf("a second cutover during the catch-up: %v", err)
	}
	m.mu.Lock()
	same := j.CutoverAsked != nil && j.CutoverAsked.Equal(asked)
	m.mu.Unlock()
	if st, then := state(); st != "syncing" || !then || !same || len(sent()) != 0 {
		t.Fatalf("after the refused cutover: state %q, then-cutover %v, asked-at unchanged %v", st, then, same)
	}
	m.mu.Lock()
	m.passDone(j, &transfer.SendResult{Memo: tracked}, "")
	m.mu.Unlock()
	one("after the catch-up", sent(), true)
	if st, then := state(); st != "cutover" || then {
		t.Fatalf("after the catch-up: state %q, then-cutover %v", st, then)
	}
	m.mu.Lock()
	if log := strings.Join(j.Log, "\n"); !strings.Contains(log, "while the source keeps running") {
		t.Fatalf("the job's log does not explain the catch-up:\n%s", log)
	}
	m.mu.Unlock()

	// 2. The same with a fresh copy: straight to the final pass.
	fresh(tracked, 2*time.Minute, nil)
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	one("fresh copy", sent(), true)

	// 2b. A fresh copy, but a cutover was tried after it and did not
	//     happen: its final copy and the adaptation changed the new VM's
	//     disks, so the next copy compares everything. That copy is made
	//     first, while the source runs (a source that is shut down before
	//     the final copy would otherwise be off for all of it).
	fresh(tracked, 2*time.Minute, nil)
	m.mu.Lock()
	j.Passes = append(j.Passes, Pass{Start: time.Now().Add(-time.Minute), Final: true, Seconds: 40})
	m.mu.Unlock()
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	one("after a cutover that did not happen", sent(), false)
	m.mu.Lock()
	if log := strings.Join(j.Log, "\n"); !strings.Contains(log, "a cutover was tried before and did not happen") {
		t.Fatalf("the job's log does not say why a copy comes first:\n%s", log)
	}
	m.passDone(j, &transfer.SendResult{Memo: tracked}, "")
	m.mu.Unlock()
	one("then the final copy", sent(), true)
	if st, then := state(); st != "cutover" || then {
		t.Fatalf("after that copy: state %q, then-cutover %v", st, then)
	}

	// 3. A source that only knows "not written since": no catch-up.
	fresh(quiet, 3*time.Hour, nil)
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	one("untouched source", sent(), true)

	// 4. A source without any report: no catch-up (it would compare
	//    everything twice).
	fresh(nil, 3*time.Hour, nil)
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	one("source without a report", sent(), true)

	// 5. Switched off for the job.
	fresh(tracked, 3*time.Hour, map[string]string{"catch_up": "off"})
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	one("catch_up=off", sent(), true)

	// 6. The catch-up fails: no cutover follows, and the record says so.
	fresh(tracked, time.Hour, nil)
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	one("before the failure", sent(), false)
	m.mu.Lock()
	m.passDone(j, nil, "the source disk could not be opened")
	m.mu.Unlock()
	if got := sent(); len(got) != 0 {
		t.Fatalf("after a failed catch-up: sync commands %v, want none", got)
	}
	if st, then := state(); st != "failed" || then {
		t.Fatalf("after a failed catch-up: state %q, then-cutover %v", st, then)
	}
	m.mu.Lock()
	if log := strings.Join(j.Log, "\n"); !strings.Contains(log, "the cutover did not start") {
		t.Fatalf("the job's log does not say that the cutover did not start:\n%s", log)
	}
	// A later ordinary copy is not followed by a cutover nobody asked for.
	j.State = "synced"
	m.mu.Unlock()
	if err := m.Action("j1", "sync", ""); err != nil {
		t.Fatal(err)
	}
	sent()
	m.mu.Lock()
	m.passDone(j, &transfer.SendResult{Memo: tracked}, "")
	m.mu.Unlock()
	if got := sent(); len(got) != 0 {
		t.Fatalf("an ordinary copy after a failed catch-up was followed by: %v", got)
	}
}

// A pass that took longer than the interval stretches the wait before the
// next scheduled one to its own length (a source read in full each pass
// keeps its storage busy at most half of the time).
func TestSyncWaitAtLeastThePass(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	mk := func(interval int, took time.Duration) time.Duration {
		j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "syncing", Destination: "manual", Path: "auto",
			Spec: &dest.VMSpec{Name: "j1"}, PassNo: 1, IntervalMin: interval,
			Passes: []Pass{{Start: time.Now().Add(-took)}}}
		m.Jobs["j1"] = j
		m.passDone(j, &transfer.SendResult{}, "")
		return time.Until(j.NextSync)
	}
	if w := mk(30, 2*time.Minute); w < 29*time.Minute || w > 31*time.Minute {
		t.Fatalf("short pass: next in %s, want the 30 min interval", w)
	}
	if w := mk(30, 90*time.Minute); w < 89*time.Minute || w > 91*time.Minute {
		t.Fatalf("90 min pass: next in %s, want 90 min", w)
	}
}
