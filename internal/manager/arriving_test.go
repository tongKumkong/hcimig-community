package manager

import (
	"encoding/json"
	"testing"
	"time"

	"hcimig/internal/dest"
)

func TestSilentSourceWhoseDataArrivesIsNotGone(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t", Spec: &dest.VMSpec{Name: "j1"}}
	m.Jobs["j1"] = j
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	state := func() string {
		m.mu.Lock()
		src.LastSeen = time.Now().Add(-m.silentAfter - time.Second)
		m.mu.Unlock()
		m.schedulerTick()
		m.mu.Lock()
		defer m.mu.Unlock()
		return j.State
	}
	written := func(n string) {
		if _, err := m.poll("r", "b", json.RawMessage(`{"phase":"syncing","written":`+n+`}`), 0); err != nil {
			t.Fatal(err)
		}
	}
	written("1048576")
	if s := state(); s != "syncing" {
		t.Fatalf("data arrives: %s", s)
	}
	// The new VM reports on, and nothing more arrives.
	m.mu.Lock()
	rcv.movedAt = time.Now().Add(-m.silentAfter - time.Second)
	m.mu.Unlock()
	written("1048576")
	if s := state(); s != "failed" {
		t.Fatalf("nothing arrives any more: %s", s)
	}
}
