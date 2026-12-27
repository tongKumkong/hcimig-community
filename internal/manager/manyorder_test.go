package manager

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
)

// An order on many machines counts the running copies ten times a second, not for each
// machine: the copies it starts itself count at once all the same, for the hosts, the
// datastores and the wave.
func TestManyOrdersKeepToTheGates(t *testing.T) {
	m := newScaleManager(t, t.TempDir())
	scaleFill(m, 120)
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	m.mu.Lock()
	m.Waves = map[string]*Wave{"w": {Name: "w", MaxCopies: 2}}
	var ids []string
	n := 0
	for id, j := range m.Jobs {
		ids = append(ids, id)
		if j.State == "syncing" {
			j.State = "synced"
		}
		if n++; n%2 == 0 {
			m.Nodes[j.SourceNode].Machine.Host = "esx-one"
		} else {
			j.Wave = "w"
		}
	}
	m.mu.Unlock()

	body, _ := json.Marshal(map[string]interface{}{"action": "verify", "ids": ids})
	code, out := apiDo(t, m, "POST", srv.URL+"/api/machines/act", string(body))
	var res ActResult
	json.Unmarshal(out, &res)
	if code != 200 || len(res.Done) < 40 {
		t.Fatalf("%d, %d done: %.300s", code, len(res.Done), out)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	after := m.buildRunIdx()
	if w, h := len(after["@wave:w"]), len(after["vmware/esx-one"])+len(after["linux/esx-one"]); w != 2 || h == 0 {
		t.Fatalf("%d copies of the wave run and %d of the host, of %d", w, h, len(after[totalKey]))
	}
	for k, js := range after {
		if limit := m.gateLimit(k); len(js) > limit {
			t.Errorf("%s takes %d at once, %d run", gateLabel(k), limit, len(js))
		}
	}
	if m.many != nil {
		t.Errorf("the order is over, and its count stays: %+v", m.many)
	}
}

// Removed by one order, or alone: no node belongs to a machine that is gone, also not one
// that an earlier new VM left.
func TestRemovedMachinesFreeTheirNodes(t *testing.T) {
	m := newScaleManager(t, t.TempDir())
	scaleFill(m, 60)
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	m.mu.Lock()
	var ids []string
	for id := range m.Jobs {
		ids = append(ids, id)
		m.Nodes["old-"+id] = &Node{ID: "old-" + id, Kind: "receiver", Name: "old-" + id, JobID: id}
	}
	m.mu.Unlock()
	look := func(when string, gone int) {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		if n := len(ids) - len(m.Jobs); n < gone {
			t.Fatalf("%s: %d removed", when, n)
		}
		for _, n := range m.Nodes {
			if n.JobID != "" && m.Jobs[n.JobID] == nil {
				t.Fatalf("%s: %s still belongs to a machine that is gone", when, n.Name)
			}
		}
	}
	one := ""
	for _, id := range ids {
		if m.Action(id, "delete", "") == nil {
			one = id
			break
		}
	}
	if one == "" {
		t.Fatal("no machine could be removed")
	}
	look("one alone", 1)
	body, _ := json.Marshal(map[string]interface{}{"action": "remove", "ids": ids})
	if code, out := apiDo(t, m, "POST", srv.URL+"/api/machines/act", string(body)); code != 200 {
		t.Fatalf("%d %.300s", code, out)
	}
	look("all by one order", 40)
}

// "10 copies at a time": also when all machines of a wave are started at once, for their
// first copies. The others stand in a line that says for what. Final copies do not count,
// and one that a person starts ahead of the line goes.
func TestStartedWaveKeepsToItsCopies(t *testing.T) {
	m := newScaleManager(t, t.TempDir())
	scaleFill(m, 60)
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	m.mu.Lock()
	m.Waves = map[string]*Wave{"w": {Name: "w", MaxCopies: 3}}
	var cut *Job
	n := 0
	for _, j := range m.Jobs {
		if m.Nodes[j.Receiver] == nil || j.State == "done" {
			continue
		}
		j.Wave, j.State, j.Passes, j.AutoStart = "w", "ready", nil, false
		m.Nodes[j.SourceNode].Via, m.Nodes[j.SourceNode].Machine.Host = "", "" // nothing else holds them
		if n++; n == 1 {
			cut, j.State = j, "cutover"
		}
	}
	m.mu.Unlock()
	if code, out := apiDo(t, m, "POST", srv.URL+"/api/waves/w/start-copies", "{}"); code != 200 {
		t.Fatalf("%d %.300s", code, out)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queueTick()
	var runs, waits int
	var next *Job
	for _, j := range m.Jobs {
		switch {
		case j == cut || j.Wave != "w":
		case j.State == "syncing":
			runs++
		case j.QueuedAt != nil:
			waits++
			if j.QueuePos == 1 {
				next = j
			}
			if j.QueueFor != "wave w" {
				t.Fatalf("%s waits for %q", j.Name, j.QueueFor)
			}
		}
	}
	if runs != 3 || waits != n-4 || next == nil {
		t.Fatalf("of %d machines %d copy and %d wait", n, runs, waits)
	}
	if want := fmt.Sprintf("waits its turn: wave w takes 3 at once; place 1 of %d in its line", waits); next.Detail != want {
		t.Errorf("%q, not %q", next.Detail, want)
	}
	next.AheadOfLine = true
	m.queueTick()
	if next.State != "syncing" {
		t.Errorf("ahead of the line, and it is %s: %s", next.State, next.Detail)
	}
	// Without the number there is no line.
	m.Waves["w"].MaxCopies = 0
	m.queueTick()
	for _, j := range m.Jobs {
		if j.QueueFor == "wave w" {
			t.Fatalf("%s still waits for the wave: %s", j.Name, j.Detail)
		}
	}
}
