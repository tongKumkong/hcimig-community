package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// A PC that goes to sleep while its copy waits its turn keeps its place: the next
// one goes, and its copy starts when it is back. (The lab, 25 December 2026: "the
// copy that waited its turn could not be started", and nothing started it again.)
func TestAPCAsleepInTheLineKeepsItsPlace(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	add := func(id string, os string) *Job {
		m.Nodes["s"+id] = &Node{ID: "s" + id, Kind: "agent", Name: "src" + id, LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: "pc" + id, Platform: "windows", OS: os, Disks: []inventory.Disk{{Name: "disk0", Size: 1 << 30}}}}
		m.Nodes["r"+id] = &Node{ID: "r" + id, Kind: "receiver", Name: "vm" + id, LastSeen: time.Now().Add(time.Hour), Secret: "b", JobID: id, IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		m.Jobs[id] = &Job{ID: id, Name: id, SourceNode: "s" + id, Receiver: "r" + id, State: "ready", Destination: "manual", Path: "auto", Token: "t",
			VM: &dest.VM{ID: id, Name: id}, Spec: &dest.VMSpec{Name: id}}
		return m.Jobs[id]
	}
	m.Options.CopiesPerDatastoreMax = 1
	first, pc, server := add("1", "Windows 11 Pro"), add("2", "Windows 11 Pro"), add("3", "Windows Server 2019 Standard")
	for _, j := range []*Job{first, pc, server} {
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
	}
	if first.State != "syncing" || pc.QueuedAt == nil || server.QueuedAt == nil {
		t.Fatalf("not the case that is meant: %s, %v, %v", first.State, pc.QueuedAt, server.QueuedAt)
	}
	gone := time.Now().Add(-m.silentAfter - time.Minute)
	m.Nodes["s2"].LastSeen = gone
	m.queueTick()
	if pc.QueuedAt == nil || pc.Detail != awayInLine || pc.QueuePos != 1 || !strings.HasPrefix(server.Detail, "waits its turn") || server.QueuePos != 2 {
		t.Fatalf("asleep: in the line %v, place %d: %s; the one behind it, place %d: %s", pc.QueuedAt, pc.QueuePos, pc.Detail, server.QueuePos, server.Detail)
	}
	first.State = "synced"
	if m.queueTick(); server.State != "syncing" || pc.QueuedAt == nil || pc.State != "ready" {
		t.Fatalf("the place is free: the one behind it is %s, the PC's copy %s, in the line %v", server.State, pc.State, pc.QueuedAt)
	}
	m.Nodes["s2"].LastSeen = time.Now()
	if m.queueTick(); pc.QueuedAt == nil || !strings.HasPrefix(pc.Detail, "waits its turn") {
		t.Fatalf("back, and no place is free: %s", pc.Detail)
	}
	m.Nodes["s2"].LastSeen, server.State = gone, "synced"
	pc.queueKey = "" // a new manager
	if m.queueTick(); pc.QueuedAt == nil || pc.State != "ready" || pc.Detail != awayInLine {
		t.Fatalf("away again: %s, %v: %s", pc.State, pc.QueuedAt, pc.Detail)
	}
	m.Nodes["s2"].LastSeen = time.Now()
	if m.queueTick(); pc.State != "syncing" || pc.QueuedAt != nil {
		t.Fatalf("back, and a place is free: %s: %s", pc.State, pc.Detail)
	}
	// A server that does not answer is no PC that sleeps.
	server.State, first.State = "synced", "synced"
	if err := m.startPass(server, false); err != nil || server.QueuedAt == nil {
		t.Fatalf("%v, %v", err, server.QueuedAt)
	}
	m.Nodes["s3"].LastSeen = gone
	if m.queueTick(); server.QueuedAt != nil {
		t.Fatal("a server that is gone keeps a place")
	}
}

// A PC that goes to sleep in the middle of a copy is waited for, a night or a
// weekend, and the copy goes on when it is back. A server, a cutover and the
// copy right before one keep the few tries of a lost connection.
func TestCopyWaitsForAPCThatIsAsleep(t *testing.T) {
	asleep := func(os string, then bool) (*Manager, *Job, *Node) {
		m, _ := collectorManager(t, t.TempDir())
		m.mu.Lock()
		src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: "pc", Platform: "windows", OS: os, Disks: []inventory.Disk{{Name: "disk0", Size: 1 << 30}}}}
		m.Nodes["s"] = src
		m.Nodes["r"] = &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now().Add(time.Hour), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t", Spec: &dest.VMSpec{Name: "j1"}}
		m.Jobs["j1"] = j
		err := m.startPass(j, false)
		j.ThenCutover = then
		src.queue = nil
		src.LastSeen = time.Now().Add(-m.silentAfter - time.Second)
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		m.schedulerTick()
		return m, j, src
	}
	due := func(j *Job) { at := time.Now().Add(-time.Second); j.RetryAt = &at }

	m, j, src := asleep("Windows 11 Pro", false)
	waits := func(when string) {
		t.Helper()
		row := m.jobRow(j, m.rowContext())
		if j.State != "failed" || j.RetryWhy != retryWhyAway || j.RetryNo != 1 || !strings.HasPrefix(j.Detail, awayWaits) || strings.Contains(j.Detail, "check that it is on") || row.Turn != "auto" || row.Cause != "retrying:source.away" {
			t.Fatalf("%s: %s, waits for %q, try %d: %s; in the list: %s, %s", when, j.State, j.RetryWhy, j.RetryNo, j.Detail, row.Turn, row.Cause)
		}
	}
	m.mu.Lock()
	waits("asleep")
	due(j)
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	if waits("the whole night"); j.PassNo != 1 || !j.RetryAt.After(time.Now()) {
		t.Fatalf("a try was spent on a PC that sleeps: pass %d, next at %s", j.PassNo, j.RetryAt)
	}
	src.LastSeen = time.Now()
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	if j.State != "failed" || time.Until(*j.RetryAt) > awayGrace {
		t.Fatalf("back again: %s, goes on at %s", j.State, j.RetryAt)
	}
	due(j)
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	if j.State != "syncing" || j.PassNo != 2 {
		t.Fatalf("the copy did not go on: %s, pass %d: %s", j.State, j.PassNo, j.Detail)
	}
	src.queue, src.LastSeen = nil, time.Now().Add(-m.silentAfter-time.Second)
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	waits("asleep the next evening too")
	m.mu.Unlock()

	for what, c := range map[string]struct {
		os   string
		then bool
	}{"a server": {"Windows Server 2019 Standard", false}, "the copy before a cutover": {"Windows 11 Pro", true}} {
		m, j, _ := asleep(c.os, c.then)
		m.mu.Lock()
		if j.State != "failed" || j.RetryWhy != "" || j.RetryMax != m.retryMax() {
			t.Errorf("%s: %s, waits for %q, %d tries: %s", what, j.State, j.RetryWhy, j.RetryMax, j.Detail)
		}
		m.mu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pcAway(j, true) {
		t.Error("a cutover waits for a PC until the next morning")
	}
}
