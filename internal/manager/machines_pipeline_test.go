package manager

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// The Pipeline fields of /api/machines rows and the queued / paused filters.
func TestMachinesPipelineFields(t *testing.T) {
	m, srv := testManager(t)
	now := time.Now()
	next := now.Add(30 * time.Minute)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	add := func(id, state string, f func(*Job)) {
		n := &Node{ID: "n-" + id, Kind: "agent", Name: "src-" + id, LastSeen: now, JobID: id}
		m.Nodes[n.ID] = n
		j := &Job{ID: id, Name: "vm-" + id, SourceNode: n.ID, Destination: "hci-a", State: state, Created: now}
		f(j)
		m.Jobs[id] = j
	}
	add("p1", "ready", func(j *Job) {
		at := now
		j.QueuedAt, j.QueueFor, j.QueuePos, j.QueueLen, j.QueuedBehind = &at, "host:esx-a", 2, 5, "vm-p9"
	})
	add("p2", "synced", func(j *Job) {
		j.IntervalMin, j.NextSync, j.Paused = 60, next, true
		j.logStep("info", "copy.disk", "", "a step", nil)
	})
	add("p3", "ready", func(j *Job) {})
	m.mu.Unlock()

	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	type res struct {
		Total    int                      `json:"total"`
		Machines []map[string]interface{} `json:"machines"`
		Facets   map[string][]facetCount  `json:"facets"`
	}
	q := func(p string) res {
		t.Helper()
		r, body := get(t, srv.URL+"/api/machines?"+p, hdr)
		if r.StatusCode != 200 {
			t.Fatalf("%s: %d %s", p, r.StatusCode, body)
		}
		var x res
		json.Unmarshal([]byte(body), &x)
		return x
	}
	x := q("queued=1")
	if x.Total != 1 || x.Machines[0]["id"] != "p1" || x.Machines[0]["queue_for"] != "host:esx-a" ||
		x.Machines[0]["queue_pos"].(float64) != 2 || x.Machines[0]["queue_len"].(float64) != 5 || x.Machines[0]["queued_behind"] != "vm-p9" {
		t.Fatalf("queued %+v", x.Machines)
	}
	x = q("paused=yes")
	if x.Total != 1 || x.Machines[0]["id"] != "p2" || x.Machines[0]["interval_min"].(float64) != 60 ||
		x.Machines[0]["next_sync"] == nil || x.Machines[0]["step"] != "copy.disk" || x.Machines[0]["paused"] != true {
		t.Fatalf("paused %+v", x.Machines)
	}
	x = q("paused=no&queued=no")
	if x.Total != 1 || x.Machines[0]["id"] != "p3" {
		t.Fatalf("neither %+v", x.Machines)
	}
	// The machines that wait for a person: as many as the start page counts.
	var turns struct{ Turns map[string]int }
	if _, body := get(t, srv.URL+"/api/summary", hdr); json.Unmarshal([]byte(body), &turns) != nil || turns.Turns["you"] == 0 || turns.Turns["you"] == 3 {
		t.Fatalf("turns %+v", turns)
	}
	if a, b := q("yours=yes"), q("yours=no"); a.Total != turns.Turns["you"] || a.Total+b.Total != 3 || a.Machines[0]["turn"] != "you" || b.Machines[0]["turn"] == "you" {
		t.Fatalf("yours: %d of 3, not %d; %+v", a.Total, turns.Turns["you"], turns)
	}
	for _, f := range x.Facets["queued"] {
		if f.Value == "yes" && f.Count != 1 {
			t.Fatalf("queued facet %+v", x.Facets["queued"])
		}
	}
	if _, ok := q("").Machines[0]["queue_for"]; ok && q("").Machines[0]["id"] != "p1" {
		t.Fatal("queue_for on a row that does not wait")
	}
	// A machine with a test VM (a test start that was not ended) is found
	// by the filter "test", and Today's counts say how many there are.
	if x = q("test=yes"); x.Total != 0 {
		t.Fatalf("test=yes without a test VM: %+v", x.Machines)
	}
	m.mu.Lock()
	m.Jobs["p2"].Test = &TestRun{State: "running", VM: &dest.VM{ID: "9", Name: "vm-p2-test"}, Started: now}
	m.save()
	atomic.StoreInt32(&m.mc.stale, 1) // the list is built again
	m.mu.Unlock()
	if x = q("test=yes"); x.Total != 1 || x.Machines[0]["id"] != "p2" || x.Machines[0]["test"] != "running" {
		t.Fatalf("test=yes: %+v", x.Machines)
	}
	if x = q("test=no"); x.Total != 2 {
		t.Fatalf("test=no: %d machines, want 2", x.Total)
	}
	// Cut over and started, the platform has not seen the system start:
	// found by "unseen" once the wait is longer than toolsWait, not before.
	m.mu.Lock()
	early, late := now.Add(-toolsWait/2), now.Add(-2*toolsWait)
	m.Jobs["p1"].State, m.Jobs["p1"].Tools, m.Jobs["p1"].ToolsSince = "done", "waiting", &early
	m.Jobs["p3"].State, m.Jobs["p3"].Tools, m.Jobs["p3"].ToolsSince = "done", "waiting", &late
	m.save()
	atomic.StoreInt32(&m.mc.stale, 1)
	m.mu.Unlock()
	if x = q("unseen=yes"); x.Total != 1 || x.Machines[0]["id"] != "p3" || x.Machines[0]["unseen"] != true {
		t.Fatalf("unseen=yes: %+v", x.Machines)
	}
	if x = q("unseen=no"); x.Total != 2 {
		t.Fatalf("unseen=no: %d machines, want 2", x.Total)
	}
	m.mu.Lock()
	seen := now
	m.Jobs["p3"].Tools, m.Jobs["p3"].ToolsSeen = "running", &seen
	m.save()
	atomic.StoreInt32(&m.mc.stale, 1)
	m.mu.Unlock()
	if x = q("unseen=yes"); x.Total != 0 {
		t.Fatalf("unseen=yes after the platform saw it: %+v", x.Machines)
	}
	m.mu.Lock()
	m.Jobs["p3"].Tools, m.Jobs["p3"].ToolsSeen = "waiting", nil
	m.save()
	atomic.StoreInt32(&m.mc.stale, 1)
	m.mu.Unlock()
	r, body := get(t, srv.URL+"/api/summary", hdr)
	var sum struct {
		Tests  int `json:"test_vms"`
		Unseen int `json:"unseen_vms"`
	}
	json.Unmarshal([]byte(body), &sum)
	if r.StatusCode != 200 || sum.Tests != 1 || sum.Unseen != 1 {
		t.Fatalf("summary: %d, test_vms %d (want 1), unseen_vms %d (want 1)", r.StatusCode, sum.Tests, sum.Unseen)
	}
	// "Copying now" counts the copies that run, not one that waits its turn.
	m.mu.Lock()
	m.Jobs["p1"].State, m.Jobs["p2"].State, m.Jobs["p2"].Paused = "ready", "syncing", false
	m.save()
	atomic.StoreInt32(&m.mc.stale, 1)
	m.mu.Unlock()
	_, body = get(t, srv.URL+"/api/summary", hdr)
	var runs struct {
		Copying int `json:"copying"`
	}
	json.Unmarshal([]byte(body), &runs)
	if runs.Copying != 1 || q("queued=1").Total != 1 {
		t.Fatalf("summary: copying %d (want 1), %d queued (want 1)", runs.Copying, q("queued=1").Total)
	}
}
