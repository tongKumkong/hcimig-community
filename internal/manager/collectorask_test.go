package manager

import (
	"strings"
	"testing"
	"time"
)

// askSetup: gateSetup without the automatic update, a second machine read
// through the same collector, and the collector's connection.
func askSetup(t *testing.T) (*esxFake, *Manager, *Connection, *Job, *Job) {
	f, m, _, j := gateSetup(t)
	m.mu.Lock()
	m.Options.NoCollectorAutoUpdate = true
	var c *Connection
	for _, x := range m.Conns {
		if x.Collector != nil {
			c = x
		}
	}
	via := c.Collector.Name
	m.mu.Unlock()
	src2, err := m.register(&RegisterReq{Kind: "agent", Name: "db02", Version: newBuild, Via: via, Machine: agentMachine("db02", "00:50:56:00:00:22")}, "192.0.2.22")
	if err != nil {
		t.Fatal(err)
	}
	j2, _ := readyJob(t, m, src2, &Job{Name: "db02"})
	m.mu.Lock()
	j2.State, j2.Passes = "synced", []Pass{{Start: time.Now().Add(-time.Minute), Seconds: 30, OK: true}}
	m.mu.Unlock()
	return f, m, c, j, j2
}

// A person's update while a copy runs through the collector: refused with
// the machines named; with wait it is pending, new copies through the
// collector wait, and it starts by itself when the copy ended.
func TestCollectorUpdateAskedWhileCopying(t *testing.T) {
	_, m, c, j, j2 := askSetup(t)
	m.mu.Lock()
	j.State = "syncing"
	m.mu.Unlock()
	_, err := m.updateCollectorAsk(c, false, false)
	if err == nil || err.Error() != "1 copy runs through this collector (web01): it is updated when they end; say --force to interrupt them now" {
		t.Fatalf("refusal: %v", err)
	}
	if _, err := m.removeCollectorAsk(c, false, false); err == nil || !strings.Contains(err.Error(), "(web01): it is removed when they end") {
		t.Fatalf("remove refusal: %v", err)
	}
	pending, err := m.updateCollectorAsk(c, false, true)
	m.mu.Lock()
	p, u := c.Collector.Pending, c.Collector.Update
	m.mu.Unlock()
	if err != nil || !pending || p == nil || p.Action != "update" || u != nil {
		t.Fatalf("wait: %v %v %+v %+v", pending, err, p, u)
	}
	// A new copy through it waits meanwhile.
	if err := m.Action(j2.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	st, det := j2.State, j2.Detail
	m.mu.Unlock()
	if st == "syncing" || !strings.Contains(det, "is to be updated when the copies through it end") {
		t.Fatalf("a new copy started while the update waited: %s %q", st, det)
	}
	// The running copy ends: the update starts.
	m.mu.Lock()
	j.State = "synced"
	m.collectorPendingTick()
	p, u = c.Collector.Pending, c.Collector.Update
	m.mu.Unlock()
	if p != nil || u == nil || u.State != "running" {
		t.Fatalf("after the copy ended: pending %+v update %+v", p, u)
	}
}

// Force goes ahead over a running copy, never over a cutover planned
// within 30 minutes; a removal waits like an update.
func TestCollectorForceAndCutover(t *testing.T) {
	_, m, c, j, j2 := askSetup(t)
	m.mu.Lock()
	at := time.Now().Add(10 * time.Minute)
	j2.CutoverPlan = &at
	j.State = "syncing"
	m.mu.Unlock()
	if _, err := m.updateCollectorAsk(c, true, false); err == nil || !strings.Contains(err.Error(), "a cutover goes first; say --wait") {
		t.Fatalf("force over a planned cutover: %v", err)
	}
	if pending, err := m.removeCollectorAsk(c, false, true); err != nil || !pending {
		t.Fatalf("remove --wait: %v %v", pending, err)
	}
	m.mu.Lock()
	j2.CutoverPlan = nil
	c.Collector.Pending = nil
	m.mu.Unlock()
	if pending, err := m.updateCollectorAsk(c, true, false); err != nil || pending {
		t.Fatalf("force: %v %v", pending, err)
	}
	m.mu.Lock()
	u := c.Collector.Update
	m.mu.Unlock()
	if u == nil || !u.interrupt {
		t.Fatalf("force did not start the update: %+v", u)
	}
}
