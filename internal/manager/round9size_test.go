package manager

import (
	"fmt"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// Round 9, size at 20,000 machines: /api/state?ids= sends only those jobs'
// nodes; a job's nodes carry addresses, inventory and status; /api/nodes
// pages, searches and counts; a batch and an operation send only what
// changed since a cursor; one connection on its own.
func TestRound9Sizes(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	now := time.Now()
	m.mu.Lock()
	for i := 1; i <= 2; i++ {
		s, r, id := fmt.Sprintf("s%d", i), fmt.Sprintf("r%d", i), fmt.Sprintf("j%d", i)
		m.Nodes[s] = &Node{ID: s, Kind: "agent", Name: "src-" + s, LastSeen: now, Secret: "a", JobID: id, IPs: []string{"192.0.2.1"},
			Machine: &inventory.Machine{Platform: "linux", OS: "Linux"}, Status: []byte(`{"x":1}`), wake: make(chan struct{}, 1)}
		m.Nodes[r] = &Node{ID: r, Kind: "receiver", Name: "vm-" + r, LastSeen: now, Secret: "b", JobID: id, wake: make(chan struct{}, 1)}
		m.Jobs[id] = &Job{ID: id, Name: id, SourceNode: s, Receiver: r, State: "synced", Destination: "manual", Token: "t", Spec: &dest.VMSpec{Name: id}, Created: now}
	}
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("f%d", i)
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: fmt.Sprintf("free-%d", i), LastSeen: now, Secret: "c", IPs: []string{fmt.Sprintf("198.51.100.%d", i)}, wake: make(chan struct{}, 1)}
	}
	m.mu.Unlock()

	_, st := api(t, m, srv, "GET", "/api/state?slim=1&ids=j1", nil)
	if nodes := st["nodes"].([]interface{}); len(nodes) != 2 {
		t.Fatalf("ids=j1: %d nodes, want its own 2", len(nodes))
	}
	_, jv := api(t, m, srv, "GET", "/api/jobs/j1", nil)
	var src map[string]interface{}
	for _, n := range jv["nodes"].([]interface{}) {
		if nm := n.(map[string]interface{}); nm["id"] == "s1" {
			src = nm
		}
	}
	if src == nil || src["ips"] == nil || src["machine"] == nil || src["status"] == nil {
		t.Fatalf("the job's source node: %v", src)
	}

	_, nv := api(t, m, srv, "GET", "/api/nodes?free=1&limit=2", nil)
	if len(nv["nodes"].([]interface{})) != 2 || nv["total"] != float64(3) {
		t.Fatalf("free nodes, a page of 2: %v", nv)
	}
	_, nv = api(t, m, srv, "GET", "/api/nodes?free=1&q=198.51.100.2", nil)
	if len(nv["nodes"].([]interface{})) != 1 || nv["total"] != float64(1) {
		t.Fatalf("free nodes, search: %v", nv)
	}
	_, nv = api(t, m, srv, "GET", "/api/nodes?free=1&count=1", nil)
	if nv["nodes"] != nil || nv["total"] != float64(3) {
		t.Fatalf("free nodes, count: %v", nv)
	}
	// One node whole: the setup page reads its machine (system, size,
	// disks) from here when the list was the short one. Never its secret.
	m.mu.Lock()
	m.Nodes["f0"].Machine = &inventory.Machine{Platform: "vmware", OS: "Ubuntu", CPUs: 4, MemoryMB: 8192, Disks: []inventory.Disk{{Name: "Hard disk 1", Size: 1 << 30, Boot: true}}}
	m.mu.Unlock()
	code, one := api(t, m, srv, "GET", "/api/nodes/f0", nil)
	mach, _ := one["machine"].(map[string]interface{})
	if code != 200 || mach == nil || mach["cpus"] != float64(4) || len(mach["disks"].([]interface{})) != 1 || one["online"] != true || one["secret"] != nil {
		t.Fatalf("one node: %d %v", code, one)
	}
	if code, _ := api(t, m, srv, "GET", "/api/nodes/nope", nil); code != 404 {
		t.Fatalf("an unknown node: %d", code)
	}

	// An operation: done and refused since a cursor.
	op := &ActOp{Done: []actItem{{ID: "a"}, {ID: "b"}}, Refused: []actItem{{ID: "c"}}}
	v := op.viewSince("")
	if v.Cursor != "2.1" || len(v.Done) != 2 || v.ChangedOnly {
		t.Fatalf("operation, whole: %+v", v)
	}
	op.Done = append(op.Done, actItem{ID: "d"})
	v = op.viewSince("2.1")
	if len(v.Done) != 1 || v.Done[0].ID != "d" || len(v.Refused) != 0 || v.DoneCount != 3 || v.Cursor != "3.1" {
		t.Fatalf("operation since 2.1: %+v", v)
	}

	// A batch: the items changed since a cursor.
	b := &Batch{Items: []BatchItem{{Ref: "vm-1", State: "waiting"}, {Ref: "vm-2", State: "waiting"}}}
	whole := b.view(true)
	b.Items[1].State = "added"
	part := b.viewSince(whole.Cursor)
	if len(part.Items) != 1 || part.Items[0].Ref != "vm-2" || !part.Changed || part.Cursor <= whole.Cursor {
		t.Fatalf("batch since %d: %+v", whole.Cursor, part)
	}
	if again := b.viewSince(part.Cursor); len(again.Items) != 0 {
		t.Fatalf("batch, nothing changed: %+v", again.Items)
	}

	// One rule for "starts by itself": a VM a person still has to create
	// waits for that person.
	if waveStarted(&Job{State: "new", AutoStart: true}, true) || !waveStarted(&Job{State: "new", AutoStart: true}, false) || !waveStarted(&Job{State: "ready", AutoStart: true}, true) {
		t.Fatal("waveStarted")
	}
	m.mu.Lock()
	m.Jobs["j2"].State, m.Jobs["j2"].AutoStart = "ready", true
	row := m.jobRow(m.Jobs["j2"], m.rowContext())
	m.mu.Unlock()
	if row.Status != "scheduled-first" || row.Turn != "auto" {
		t.Fatalf("a ready machine saved with start: status %s, turn %s", row.Status, row.Turn)
	}

	// One connection.
	m.mu.Lock()
	m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere", URL: "https://192.0.2.50/sdk"}
	m.mu.Unlock()
	if code, cv := api(t, m, srv, "GET", "/api/connections/vc-a", nil); code != 200 || cv["name"] != "vc-a" {
		t.Fatalf("one connection: %d %v", code, cv)
	}
}
