package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// A destination VM that is restarted between copies loses its record of what
// is on its disks: the next copy compares everything. The manager sees the
// restart in the receiver's reports (a new run id), forgets the job's memo
// (so the cutover forecast no longer promises a short cutover) and starts
// the comparing copy at once instead of leaving it to the cutover. A first
// report, the same run again, and a job that has not copied anything start
// nothing.
func TestRestartedDestinationIsCaughtUp(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	memo := &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}}
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t", Spec: &dest.VMSpec{Name: "j1"}}
	m.Jobs["j1"] = j
	m.mu.Unlock()

	report := func(run string) {
		t.Helper()
		st, _ := json.Marshal(transfer.Status{Phase: "idle", Run: run})
		if _, err := m.poll("r", "b", st, time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	queued := func(n *Node) (cmds []string) {
		for _, c := range n.queue {
			cmds = append(cmds, c.Cmd)
		}
		n.queue = nil
		return
	}
	lastLog := func() string {
		if len(j.Log) == 0 {
			return ""
		}
		return j.Log[len(j.Log)-1]
	}

	// The first report of a run, before any copy: noted, nothing else.
	report("run-1")
	m.mu.Lock()
	if rcv.Run != "run-1" || j.State != "ready" {
		t.Fatalf("first report: run %q, state %q", rcv.Run, j.State)
	}
	// One copy finished.
	j.State, j.PassNo, j.Memo = "synced", 1, memo
	j.Passes = []Pass{{OK: true, Seconds: 600}}
	queued(src)
	m.mu.Unlock()

	// The same run reports again and again: the memo stays.
	report("run-1")
	m.mu.Lock()
	if j.Memo == nil || j.State != "synced" || len(queued(src)) != 0 {
		t.Fatalf("same run: memo %v, state %q", j.Memo, j.State)
	}
	if f := forecast(j); f == nil || f.Reads != "unchanged" {
		t.Fatalf("forecast before the restart: %+v", f)
	}
	m.mu.Unlock()

	// The VM was restarted: the memo is void and a copy starts by itself.
	report("run-2")
	m.mu.Lock()
	if j.Memo != nil || j.State != "syncing" || j.PassNo != 2 {
		t.Fatalf("after the restart: memo %v, state %q, pass %d", j.Memo, j.State, j.PassNo)
	}
	got := queued(src)
	if len(got) != 1 || got[0] != "sync" {
		t.Fatalf("commands for the source after the restart: %v, want one sync", got)
	}
	if !strings.Contains(lastLog(), "was restarted") && !strings.Contains(strings.Join(j.Log, "\n"), "was restarted") {
		t.Fatalf("the job's log does not say why a copy started:\n%s", strings.Join(j.Log, "\n"))
	}
	// A restart with the source away: said, nothing started.
	j.State, j.Memo = "synced", memo
	src.LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	report("run-3")
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Memo != nil || j.State != "synced" || len(queued(src)) != 0 {
		t.Fatalf("restart with the source away: memo %v, state %q", j.Memo, j.State)
	}
	if f := forecast(j); f == nil || f.Reads != "all" {
		t.Fatalf("forecast after the restart: %+v, want everything compared", f)
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "could not be started now") {
		t.Fatalf("the job's log does not say that a copy is needed:\n%s", strings.Join(j.Log, "\n"))
	}
}
