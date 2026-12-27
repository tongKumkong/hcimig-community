package manager

import (
	"encoding/json"
	"sort"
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
	full, _ := m.fullGates(j4, m.Nodes[j4.SourceNode])
	room := len(full) == 0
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

// "Start the copies" of a wave is for machines that have something to
// start; the count the console shows says how many. Planning it plans every
// machine not cut over yet, or, asked so, only the ones in sync.
func TestWaveStartsAndPlansWhatItSays(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	kinds := []string{"new", "synced", "paused", "copying", "failed", "again", "cutover", "then", "done"}
	for _, k := range kinds {
		mapNode(m, k, "mix-"+k, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	start := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	body, _ := json.Marshal(map[string]interface{}{"name": "w-mix", "window_start": start, "window_end": start.Add(2 * time.Hour)})
	if code, b := apiPost(t, m, srv.URL+"/api/waves", string(body)); code != 200 {
		t.Fatalf("create: %d %s", code, b)
	}
	js := map[string]*Job{}
	for _, k := range kinds {
		j, err := m.CreateJob(&Job{SourceNode: k, Destination: "hci-a", Wave: "w-mix"})
		if err != nil {
			t.Fatal(err)
		}
		js[k] = j
	}
	again := time.Now().Add(time.Hour)
	m.mu.Lock()
	for k, st := range map[string]string{"synced": "synced", "paused": "synced", "copying": "syncing", "failed": "failed", "again": "failed", "cutover": "cutover", "then": "synced", "done": "done"} {
		js[k].State = st
	}
	js["paused"].Paused, js["again"].RetryAt, js["then"].ThenCutover = true, &again, true
	_, c := m.waveState("w-mix")
	m.mu.Unlock()
	name := map[string]string{}
	for k, j := range js {
		name[j.ID] = k
	}
	// asked: which machines the call acted on, done or refused, by name.
	asked := func(b []byte) string {
		var r struct {
			Done    []string
			Refused []struct{ ID string }
		}
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, id := range r.Done {
			out = append(out, name[id])
		}
		for _, x := range r.Refused {
			out = append(out, name[x.ID])
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	if c.ToStart != 3 || c.Machines != 9 || c.Done != 1 || c.CuttingOver != 2 {
		t.Fatalf("counts: %+v", c)
	}
	planned := func() string {
		m.mu.Lock()
		defer m.mu.Unlock()
		var out []string
		for k, j := range js {
			if j.CutoverPlan != nil {
				out = append(out, k)
			}
			j.CutoverPlan = nil
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	code, b := apiPost(t, m, srv.URL+"/api/waves/w-mix/plan-cutover", `{"only_ready":true}`)
	if got, plans := asked(b), planned(); code != 200 || got != "paused synced" || plans != got {
		t.Fatalf("only those in sync: %d asked %q planned %q", code, got, plans)
	}
	code, b = apiPost(t, m, srv.URL+"/api/waves/w-mix/plan-cutover", `{}`)
	if got, plans := asked(b), planned(); code != 200 || got != "again copying failed new paused synced" || plans != got {
		t.Fatalf("the whole wave: %d asked %q planned %q", code, got, plans)
	}
	// One whose cutover has started takes no plan: it would only be dropped.
	if err := m.Action(js["then"].ID, "cutover-at", start.Format(time.RFC3339)); err == nil {
		t.Fatal("a cutover was planned for a machine whose cutover goes on")
	}
	code, b = apiPost(t, m, srv.URL+"/api/waves/w-mix/start-copies", `{}`)
	if got := asked(b); code != 200 || got != "failed new paused" {
		t.Fatalf("start the copies: %d asked %q\n%s", code, got, b)
	}
}

// One in sync whose source or new VM does not report in is a problem in the
// list of machines, and the counts of its wave say the same; "only those that
// are ready" passes over it. Its copies are not started again for that.
func TestWaveCountsASilentMachineAsTheListDoes(t *testing.T) {
	m, srv := testManager(t)
	start := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	kinds := []string{"both", "source", "vm", "copying"}
	for _, k := range kinds {
		mapNode(m, k, "sil-"+k, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	body, _ := json.Marshal(map[string]interface{}{"name": "w-sil", "window_start": start, "window_end": start.Add(2 * time.Hour)})
	if code, b := apiPost(t, m, srv.URL+"/api/waves", string(body)); code != 200 {
		t.Fatalf("create: %d %s", code, b)
	}
	js := map[string]*Job{}
	for _, k := range kinds {
		j, err := m.CreateJob(&Job{SourceNode: k, Destination: "hci-a", Wave: "w-sil"})
		if err != nil {
			t.Fatal(err)
		}
		js[k] = j
	}
	m.mu.Lock()
	for k, j := range js {
		j.State = "synced"
		rcv := &Node{ID: "rcv-" + k, Kind: "receiver", Name: "new-" + k, JobID: j.ID, LastSeen: time.Now(), wake: make(chan struct{}, 1)}
		m.Nodes[rcv.ID], j.Receiver = rcv, rcv.ID
	}
	js["copying"].State = "syncing"
	m.Nodes["source"].LastSeen = time.Now().Add(-10 * time.Minute)
	m.Nodes["rcv-vm"].LastSeen, m.Nodes["rcv-copying"].LastSeen = time.Now().Add(-10*time.Minute), time.Now().Add(-10*time.Minute)
	_, c := m.waveState("w-sil")
	all := m.waveCountsAll()["w-sil"]
	groups := map[string]int{}
	for _, j := range js {
		groups[m.jobRow(j, m.rowContext()).Group]++
	}
	m.mu.Unlock()
	if c.Ready != 1 || c.Problems != 2 || c.Copying != 1 || c.Machines != 4 || c.ToStart != 0 || c != all {
		t.Fatalf("counts: %+v\nall: %+v", c, all)
	}
	if groups["ready"] != c.Ready || groups["problem"] != c.Problems {
		t.Fatalf("the list says %v, the wave %+v", groups, c)
	}
	code, b := apiPost(t, m, srv.URL+"/api/waves/w-sil/plan-cutover", `{"only_ready":true}`)
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, j := range js {
		if (j.CutoverPlan != nil) != (k == "both") {
			t.Errorf("only those that are ready: %d, %s planned %v\n%s", code, k, j.CutoverPlan, b)
		}
	}
}

// A planned wave says so: how many of its machines have a time and the first
// of them, in the wave, in the summary's windows and in the rows, also of
// those planned with their application group; and one call takes it all back.
func TestWaveSaysItIsPlannedAndTakesItBack(t *testing.T) {
	m, srv := testManager(t)
	start := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	for _, k := range []string{"a", "b", "c", "d"} {
		mapNode(m, k, "plan-"+k, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	body, _ := json.Marshal(map[string]interface{}{"name": "w-plan", "window_start": start, "window_end": start.Add(2 * time.Hour)})
	if code, b := apiPost(t, m, srv.URL+"/api/waves", string(body)); code != 200 {
		t.Fatalf("create: %d %s", code, b)
	}
	js := map[string]*Job{}
	for _, k := range []string{"a", "b", "c", "d"} {
		j, err := m.CreateJob(&Job{SourceNode: k, Destination: "hci-a", Wave: "w-plan"})
		if err != nil {
			t.Fatal(err)
		}
		js[k] = j
	}
	m.mu.Lock()
	js["a"].State, js["b"].State, js["c"].State, js["d"].State = "synced", "synced", "synced", "done"
	m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop"}}
	js["c"].AppGroup = "shop"
	m.mu.Unlock()
	look := func() (waveCounts, map[string]interface{}, int) {
		t.Helper()
		_, b := apiDo(t, m, "GET", srv.URL+"/api/summary", "")
		var s struct{ Waves []map[string]interface{} }
		if err := json.Unmarshal(b, &s); err != nil || len(s.Waves) != 1 {
			t.Fatalf("summary: %v %s", err, b)
		}
		_, b = apiDo(t, m, "GET", srv.URL+"/api/machines?wave=w-plan", "")
		m.mu.Lock()
		defer m.mu.Unlock()
		_, c := m.waveState("w-plan")
		return c, s.Waves[0], strings.Count(string(b), `"cutover_plan":"`+start.Format(time.RFC3339)+`"`)
	}
	if c, w, rows := look(); c.Planned != 0 || c.PlannedAt != nil || w["planned"] != 0.0 || w["to_plan"] != 3.0 || rows != 0 {
		t.Fatalf("before: %+v %v, %d rows", c, w, rows)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/waves/w-plan/plan-cutover", `{}`); code != 200 || !strings.Contains(string(b), `"refused":[]`) {
		t.Fatalf("plan: %d %s", code, b)
	}
	if c, w, rows := look(); c.Planned != 3 || c.PlannedAt == nil || !c.PlannedAt.Equal(start) || w["planned"] != 3.0 || w["planned_at"] != start.Format(time.RFC3339) || rows != 3 {
		t.Fatalf("planned: %+v %v, %d rows", c, w, rows)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/waves/w-plan/plan-cutover", `{"cancel":true}`); code != 200 || !strings.Contains(string(b), `"refused":[]`) || strings.Count(string(b), js["d"].ID) != 0 {
		t.Fatalf("take back: %d %s", code, b)
	}
	if c, _, rows := look(); c.Planned != 0 || rows != 0 || js["a"].CutoverPlan != nil || m.AppGroups["shop"].Plan != nil {
		t.Fatalf("taken back: %+v, %d rows", c, rows)
	}
	// A group with a machine outside the wave is not touched by the wave.
	m.mu.Lock()
	m.AppGroups["shop"].Plan, js["b"].AppGroup, js["b"].Wave = &start, "shop", ""
	m.mu.Unlock()
	if _, b := apiPost(t, m, srv.URL+"/api/waves/w-plan/plan-cutover", `{"cancel":true}`); !strings.Contains(string(b), "on the group's page") || m.AppGroups["shop"].Plan == nil {
		t.Fatalf("a group that reaches out of the wave: %s", b)
	}
}
