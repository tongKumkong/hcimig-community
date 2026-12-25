package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// Copies from one platform host take turns: the second machine of a host
// waits and starts by itself when the first is done; a machine of another
// host, or one whose source names no host, starts at once; a cutover never
// waits; the number at once can be raised in Settings.
func TestCopiesFromOneHostTakeTurns(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	job := func(id, host string) *Job {
		m.Nodes["s-"+id] = &Node{ID: "s-" + id, Kind: "agent", Name: id, LastSeen: time.Now(), wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Platform: "vmware", Host: host, Hostname: id}}
		m.Nodes["r-"+id] = &Node{ID: "r-" + id, Kind: "receiver", Name: "vm-" + id, LastSeen: time.Now(), IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		j := &Job{ID: id, Name: id, SourceNode: "s-" + id, Receiver: "r-" + id, State: "ready", Destination: "manual", Path: "auto", Token: "t",
			VM: &dest.VM{Name: id}, Spec: &dest.VMSpec{Name: id}}
		m.Jobs[id] = j
		return j
	}
	a, b, c, d := job("a", "esx01"), job("b", "esx01"), job("c", "esx02"), job("d", "")
	e := job("e", "esx01")
	start := func(j *Job) {
		t.Helper()
		if err := m.startPass(j, false); err != nil {
			t.Fatalf("%s: %v", j.ID, err)
		}
	}
	start(a)
	start(b)
	start(c)
	start(d)
	if a.State != "syncing" || c.State != "syncing" || d.State != "syncing" {
		t.Fatalf("a, c and d copy at once: %s %s %s", a.State, c.State, d.State)
	}
	if b.State != "ready" || b.QueuedAt == nil || b.QueuedBehind != "a" || b.PassNo != 0 {
		t.Fatalf("b waits its turn behind a: state %s queued %v behind %q pass %d", b.State, b.QueuedAt, b.QueuedBehind, b.PassNo)
	}
	if !strings.Contains(strings.Join(b.Log, "\n"), "waits its turn") {
		t.Fatalf("the record says why: %v", b.Log)
	}
	// The answer of the order says that it waits, where and for what.
	place := func(id string) string {
		m.mu.Unlock()
		defer m.mu.Lock()
		out := map[string]interface{}{}
		m.sayInLine(id, out)
		return fmt.Sprint(out)
	}
	if got := place("b"); got != "map[queue_for:host esx01 queue_len:1 queue_pos:1 queued:true]" {
		t.Fatalf("the answer for b: %s", got)
	}
	if got := place("a"); got != "map[]" {
		t.Fatalf("a copies: %s", got)
	}
	// Asked again while waiting: still one entry, the same place in the line.
	at := *b.QueuedAt
	start(b)
	if !b.QueuedAt.Equal(at) {
		t.Fatal("asking again must not move it back in the line")
	}
	m.queueTick()
	if b.State != "ready" {
		t.Fatal("b must not start while a copies")
	}
	// A cutover of another machine of the host does not wait.
	e.State = "synced"
	if err := m.startPass(e, true); err != nil || e.State != "cutover" || e.QueuedAt != nil {
		t.Fatalf("a cutover never waits: %v %s", err, e.State)
	}
	// a and e finish: b's turn comes by itself.
	m.passDone(a, &transfer.SendResult{}, "")
	m.queueTick()
	if b.State != "ready" {
		t.Fatalf("e still reads from the host: b waits (%s)", b.State)
	}
	e.State = "done"
	m.queueTick()
	if b.State != "syncing" || b.QueuedAt != nil || b.QueuedBehind != "" {
		t.Fatalf("b starts when the host is free: %s %v", b.State, b.QueuedAt)
	}
	// Two at once when Settings says so.
	m.passDone(b, &transfer.SendResult{}, "")
	m.passDone(c, &transfer.SendResult{}, "")
	m.Options.CopiesPerHost = 2
	a.State, b.State = "synced", "synced"
	start(a)
	start(b)
	if a.State != "syncing" || b.State != "syncing" {
		t.Fatalf("two at once: %s %s", a.State, b.State)
	}
	// Each reader is told how many read from its host, for its part of the
	// host's memory for readers; a final copy, and a source whose host is not
	// known, are not.
	copies := func(j *Job) int {
		q := m.Nodes[j.SourceNode].queue
		for i := len(q) - 1; i >= 0; i-- {
			if q[i].Cmd == "sync" {
				return q[i].HostCopies
			}
		}
		t.Fatalf("%s was sent no order to copy", j.ID)
		return 0
	}
	if copies(a) != 1 || copies(b) != 2 || copies(c) != 1 || copies(d) != 0 || copies(e) != 0 {
		t.Fatalf("copies from the host said with the order: a %d b %d c %d d %d e %d", copies(a), copies(b), copies(c), copies(d), copies(e))
	}
	// A waiting copy whose source went away gives up its turn.
	f := job("f", "esx01")
	start(f)
	if f.QueuedAt == nil {
		t.Fatal("f waits behind two")
	}
	m.Nodes["s-f"].LastSeen = time.Now().Add(-time.Hour)
	m.passDone(a, &transfer.SendResult{}, "")
	m.queueTick()
	if f.QueuedAt != nil || f.State != "ready" || !strings.Contains(strings.Join(f.Log, "\n"), "could not be started") {
		t.Fatalf("f gives up its turn and says so: %v %s %v", f.QueuedAt, f.State, f.Log)
	}
}
