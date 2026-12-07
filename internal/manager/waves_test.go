package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWaves(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	for _, id := range []string{"w1", "w2", "w3", "w4"} {
		mapNode(m, id, "fin-"+id, &Origin{Site: "local", Folder: "Web"})
	}
	m.mu.Unlock()
	start := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	end := start.Add(2 * time.Hour)
	body, _ := json.Marshal(map[string]interface{}{"name": "w-fin", "note": "finance", "interval_min": 30, "window_start": start, "window_end": end,
		"max_copies": 1, "limit_mbps": 200, "target": map[string]string{"destination": "hci-b"}})
	if code, b := apiPost(t, m, srv.URL+"/api/waves", string(body)); code != 200 {
		t.Fatalf("create: %d %s", code, b)
	}
	if code, _ := apiPost(t, m, srv.URL+"/api/waves", string(body)); code != 409 {
		t.Fatalf("twice: %d", code)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/waves", `{"name":"bad","target":{"destination":"nope"}}`); code != 400 || !strings.Contains(string(b), "wave's target") {
		t.Fatalf("bad target: %d %s", code, b)
	}
	// The wave's target is the default; a rule still wins per machine.
	m.mu.Lock()
	m.Mappings = &Mappings{Version: 1, Rules: []*MappingRule{{Name: "w4", Match: MappingMatch{Name: "fin-w4"}, Target: Target{Destination: "hci-a"}}}}
	m.mu.Unlock()
	j1, err := m.CreateJob(&Job{SourceNode: "w1", Wave: "w-fin"})
	if err != nil || j1.Destination != "hci-b" || j1.Target.Rule != "the wave's target" || j1.IntervalMin != 30 || j1.SourceAfter != "keep" {
		t.Fatalf("wave default: %v %+v", err, j1)
	}
	// The wave's speed is a ceiling worked out at each copy, not a copy of
	// the number in the machine.
	m.mu.Lock()
	if lim := m.limitFor(m.Jobs[j1.ID]); lim != 200 || m.Jobs[j1.ID].LimitMbps != 0 {
		t.Fatalf("the wave's ceiling: %d, own %d", lim, m.Jobs[j1.ID].LimitMbps)
	}
	m.mu.Unlock()
	j4, err := m.CreateJob(&Job{SourceNode: "w4", Wave: "w-fin"})
	if err != nil || j4.Destination != "hci-a" {
		t.Fatalf("rule over wave: %v %+v", err, j4)
	}
	if _, err := m.CreateJob(&Job{SourceNode: "w2", Wave: "nope"}); err == nil {
		t.Fatal("unknown wave")
	}
	j2, _ := m.CreateJob(&Job{SourceNode: "w2", Destination: "hci-a"})
	// Add a machine; it is in one wave at most.
	if code, b := apiPost(t, m, srv.URL+"/api/waves", `{"name":"w-other"}`); code != 200 {
		t.Fatalf("second wave: %s", b)
	}
	code, b := apiPost(t, m, srv.URL+"/api/waves/w-other/add", `{"ids":["`+j2.ID+`","`+j1.ID+`"]}`)
	if code != 200 || !strings.Contains(string(b), "already in wave w-fin") || !strings.Contains(string(b), `"done":["`+j2.ID+`"]`) {
		t.Fatalf("add: %s", b)
	}
	// Derived state and counts.
	m.mu.Lock()
	st, c := m.waveState("w-fin")
	m.mu.Unlock()
	if st != "planned" || c.Machines != 2 || c.New != 2 {
		t.Fatalf("planned: %s %+v", st, c)
	}
	m.mu.Lock()
	j1.State, j1.Passes = "syncing", []Pass{{}}
	st, _ = m.waveState("w-fin")
	// Own limit: one copy at a time.
	room := m.waveRoom(j4)
	j1.State = "synced"
	j4.State, j4.Passes = "synced", []Pass{{}}
	st2, _ := m.waveState("w-fin")
	m.mu.Unlock()
	if st != "copying" || room || st2 != "ready" {
		t.Fatalf("copying %s room %v ready %s", st, room, st2)
	}
	// Plan the cutover in the window; pause and resume.
	code, b = apiPost(t, m, srv.URL+"/api/waves/w-fin/plan-cutover", `{}`)
	m.mu.Lock()
	planned := j1.CutoverPlan != nil && j1.CutoverPlan.Equal(start) && j4.CutoverPlan != nil
	m.mu.Unlock()
	if code != 200 || !planned {
		t.Fatalf("plan: %d %s", code, b)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/waves/w-fin/plan-cutover", `{"at":"`+end.Add(time.Hour).Format(time.RFC3339)+`"}`); code != 400 {
		t.Fatalf("after the window: %d %s", code, b)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/waves/w-fin/pause", `{}`); code != 200 || !j1.Paused {
		t.Fatalf("pause: %s", b)
	}
	apiPost(t, m, srv.URL+"/api/waves/w-fin/resume", `{}`)
	code, b = apiDo(t, m, "GET", srv.URL+"/api/waves", "")
	if code != 200 || !strings.Contains(string(b), `"state":"ready"`) || !strings.Contains(string(b), `"machines":2`) {
		t.Fatalf("list: %s", b)
	}
	// The summary names the coming window.
	_, b = apiDo(t, m, "GET", srv.URL+"/api/summary", "")
	if !strings.Contains(string(b), `"name":"w-fin"`) {
		t.Fatalf("summary: %s", b)
	}
	// A window that is over drops the plan.
	m.mu.Lock()
	past := time.Now().Add(-time.Minute)
	m.Waves["w-fin"].WindowEnd = &past
	at := time.Now().Add(-time.Second)
	j1.CutoverPlan = &at
	m.cutoverPlanTick()
	dropped := j1.CutoverPlan == nil && strings.Contains(strings.Join(j1.Log, "\n"), "window of wave w-fin is over")
	m.mu.Unlock()
	if !dropped {
		t.Fatalf("window over: %v\n%s", j1.CutoverPlan, strings.Join(j1.Log, "\n"))
	}
	// Act: set-wave.
	code, b = apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"set-wave","arg":"","ids":["`+j2.ID+`"]}`)
	if code != 200 || j2.Wave != "" {
		t.Fatalf("set-wave: %d %s", code, b)
	}
}

// A wave's window is moved, or a machine is taken out of its wave: the
// cutover planned for the old night is cancelled and each machine's record
// says so. A time that lies in the new window too stays.
func TestMovedWaveWindowCancelsItsPlannedCutovers(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	for _, id := range []string{"p1", "p2", "p3"} {
		mapNode(m, id, "erp-"+id, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	start := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	end := start.Add(4 * time.Hour)
	wave := func(s, e time.Time) string {
		b, _ := json.Marshal(map[string]interface{}{"name": "w-erp", "window_start": s, "window_end": e})
		return string(b)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/waves", wave(start, end)); code != 200 {
		t.Fatalf("create: %d %s", code, b)
	}
	var js []*Job
	for _, id := range []string{"p1", "p2", "p3"} {
		j, err := m.CreateJob(&Job{SourceNode: id, Destination: "hci-a", Wave: "w-erp"})
		if err != nil {
			t.Fatal(err)
		}
		js = append(js, j)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/waves/w-erp/plan-cutover", `{}`); code != 200 {
		t.Fatalf("plan: %d %s", code, b)
	}
	m.mu.Lock()
	late := start.Add(3 * time.Hour) // the third is planned late in the window
	js[2].CutoverPlan = &late
	planned := js[0].CutoverPlan != nil && js[1].CutoverPlan != nil
	m.mu.Unlock()
	if !planned {
		t.Fatal("the wave's cutover was not planned")
	}
	// One machine leaves the wave: its plan goes with it.
	if code, b := apiPost(t, m, srv.URL+"/api/waves/w-erp/remove", `{"ids":["`+js[0].ID+`"]}`); code != 200 {
		t.Fatalf("remove: %d %s", code, b)
	}
	m.mu.Lock()
	out := js[0].Wave == "" && js[0].CutoverPlan == nil && strings.Contains(strings.Join(js[0].Log, "\n"), "taken out of wave w-erp")
	m.mu.Unlock()
	if !out {
		t.Fatalf("leaving the wave kept its planned cutover: %v\n%s", js[0].CutoverPlan, strings.Join(js[0].Log, "\n"))
	}
	// The window opens two hours later: the plan at the old start is outside
	// it and is cancelled; the one three hours in is still inside and stays.
	code, b := apiDo(t, m, "PUT", srv.URL+"/api/waves/w-erp", wave(start.Add(2*time.Hour), end.Add(2*time.Hour)))
	if code != 200 || !strings.Contains(string(b), `"plans_cancelled":1`) {
		t.Fatalf("moved window: %d %s", code, b)
	}
	m.mu.Lock()
	ok := js[1].CutoverPlan == nil && strings.Contains(strings.Join(js[1].Log, "\n"), "window of wave w-erp was changed") && js[2].CutoverPlan != nil && js[2].CutoverPlan.Equal(late)
	m.mu.Unlock()
	if !ok {
		t.Fatalf("after the move: %v %v\n%s", js[1].CutoverPlan, js[2].CutoverPlan, strings.Join(js[1].Log, "\n"))
	}
	// Saved again as it is: nothing more is cancelled, and nothing is said.
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/waves/w-erp", wave(start.Add(2*time.Hour), end.Add(2*time.Hour))); code != 200 || strings.Contains(string(b), "plans_cancelled") {
		t.Fatalf("same window again: %d %s", code, b)
	}
}
