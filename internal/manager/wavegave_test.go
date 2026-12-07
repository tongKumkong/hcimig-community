package manager

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// What a machine has from its wave follows the wave when the wave is
// changed, ends when the machine leaves it, and never overrides what a
// person chose for the machine itself.
func TestWaveSettingsFollowTheWave(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	for _, id := range []string{"a", "b", "c"} {
		mapNode(m, id, "vm-"+id, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	if code, b := apiPost(t, m, srv.URL+"/api/waves", `{"name":"night","interval_min":30,"limit_mbps":200,"source_after":"keep"}`); code != 200 {
		t.Fatalf("create: %s", b)
	}
	ja, err := m.CreateJob(&Job{SourceNode: "a", Destination: "d", Wave: "night"})
	if err != nil {
		t.Fatal(err)
	}
	// b: a person chose for the machine itself.
	jb, err := m.CreateJob(&Job{SourceNode: "b", Destination: "d", Wave: "night", SourceAfter: "disconnect", IntervalMin: 5, LimitMbps: 50})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	a, b := m.Jobs[ja.ID], m.Jobs[jb.ID]
	if !a.gave("interval") || !a.gave("source_after") || a.SourceAfter != "keep" || a.IntervalMin != 30 || m.limitFor(a) != 200 {
		t.Fatalf("a after joining: %+v", a)
	}
	if b.gave("interval") || b.gave("source_after") || b.SourceAfter != "disconnect" || b.IntervalMin != 5 || m.limitFor(b) != 50 {
		t.Fatalf("b keeps its own: %+v", b)
	}
	m.mu.Unlock()

	// The wave is changed: a follows, b keeps its own, and the answer says so.
	code, out := apiDo(t, m, http.MethodPut, srv.URL+"/api/waves/night", `{"interval_min":60,"limit_mbps":100,"source_after":"shutdown"}`)
	if code != 200 {
		t.Fatalf("change: %d %s", code, out)
	}
	var res struct {
		Applied waveApplied `json:"applied"`
	}
	json.Unmarshal(out, &res)
	if res.Applied.SourceAfter != 1 || res.Applied.Interval != 1 || res.Applied.OwnSourceAfter != 1 || res.Applied.OwnInterval != 1 {
		t.Fatalf("applied: %+v (%s)", res.Applied, out)
	}
	m.mu.Lock()
	if a.SourceAfter != "shutdown" || !a.ShutdownSrc || a.IntervalMin != 60 || m.limitFor(a) != 100 {
		t.Fatalf("a did not follow the wave: %+v", a)
	}
	if b.SourceAfter != "disconnect" || b.IntervalMin != 5 || m.limitFor(b) != 50 {
		t.Fatalf("b was changed: %+v", b)
	}
	said := false
	for _, l := range a.Log {
		if strings.Contains(l, "the source at cutover: shut down (the choice of wave night; it was: left running, on the network)") {
			said = true
		}
	}
	if !said {
		t.Fatalf("a's record does not say what changed: %+v", a.Log)
	}
	m.mu.Unlock()

	// A person chooses for a: the wave no longer changes it.
	if err := m.Action(ja.ID, "source-after", "keep"); err != nil {
		t.Fatal(err)
	}
	if code, out := apiDo(t, m, http.MethodPut, srv.URL+"/api/waves/night", `{"interval_min":60,"limit_mbps":100,"source_after":"disconnect"}`); code != 200 || !strings.Contains(string(out), `"source_after":0`) {
		t.Fatalf("change 2: %d %s", code, out)
	}
	m.mu.Lock()
	if a.SourceAfter != "keep" || a.gave("source_after") {
		t.Fatalf("a's own choice was overridden: %+v", a)
	}
	m.mu.Unlock()
	// The choice taken back: the wave's holds again.
	if err := m.Action(ja.ID, "source-after", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if a.SourceAfter != "disconnect" || !a.gave("source_after") {
		t.Fatalf("taking the choice back did not give the wave's: %+v", a)
	}
	m.mu.Unlock()

	// The detail says how many keep their own.
	code, out = apiDo(t, m, http.MethodGet, srv.URL+"/api/waves/night", "")
	if code != 200 || !strings.Contains(string(out), `"own_interval":1`) || !strings.Contains(string(out), `"own_source_after":0`) {
		t.Fatalf("own: %d %s", code, out)
	}

	// a leaves the wave: nothing is done to its source any more, the
	// wave's ceiling ends, it goes on copying at its interval.
	if code, out := apiPost(t, m, srv.URL+"/api/waves/night/remove", `{"ids":["`+ja.ID+`"]}`); code != 200 || !strings.Contains(string(out), `"done":["`+ja.ID+`"]`) {
		t.Fatalf("remove: %d %s", code, out)
	}
	m.mu.Lock()
	if a.Wave != "" || a.SourceAfter != "" || a.ShutdownSrc || len(a.WaveGave) != 0 || m.limitFor(a) != 0 || a.IntervalMin != 60 {
		t.Fatalf("a after leaving: %+v", a)
	}
	m.mu.Unlock()

	// A cutover that has started is not touched by a change of the wave.
	jc, err := m.CreateJob(&Job{SourceNode: "c", Destination: "d", Wave: "night"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	c := m.Jobs[jc.ID]
	c.State = "cutover"
	m.mu.Unlock()
	apiDo(t, m, http.MethodPut, srv.URL+"/api/waves/night", `{"source_after":"shutdown"}`)
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.SourceAfter != "disconnect" {
		t.Fatalf("a machine in its cutover was changed: %+v", c.SourceAfter)
	}
}

func TestRenameAWave(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m, "a", "vm-a", &Origin{Site: "local"})
	m.mu.Unlock()
	apiPost(t, m, srv.URL+"/api/waves", `{"name":"wave 1","limit_mbps":80}`)
	apiPost(t, m, srv.URL+"/api/waves", `{"name":"other"}`)
	j, err := m.CreateJob(&Job{SourceNode: "a", Destination: "d", Wave: "wave 1"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Accounts = map[string]*Account{"op": {Name: "op", Role: "operator", Scope: Scope{Waves: []string{"wave 1"}}}}
	m.mu.Unlock()
	if code, out := apiPost(t, m, srv.URL+"/api/waves/wave%201/rename", `{"to":"other"}`); code != 409 {
		t.Fatalf("a taken name: %d %s", code, out)
	}
	if code, out := apiPost(t, m, srv.URL+"/api/waves/wave%201/rename", `{"to":"a/b"}`); code != 400 {
		t.Fatalf("a bad name: %d %s", code, out)
	}
	if code, out := apiPost(t, m, srv.URL+"/api/waves/nope/rename", `{"to":"x"}`); code != 404 {
		t.Fatalf("no such wave: %d %s", code, out)
	}
	code, out := apiPost(t, m, srv.URL+"/api/waves/wave%201/rename", `{"to":"Finance night"}`)
	if code != 200 || !strings.Contains(string(out), `"machines":1`) {
		t.Fatalf("rename: %d %s", code, out)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.Waves["Finance night"]
	if w == nil || w.Name != "Finance night" || w.LimitMbps != 80 || m.Waves["wave 1"] != nil {
		t.Fatalf("the wave: %+v", m.Waves)
	}
	if got := m.Jobs[j.ID]; got.Wave != "Finance night" || m.limitFor(got) != 80 {
		t.Fatalf("its machine: %+v", got.Wave)
	}
	if s := m.Accounts["op"].Scope.Waves; len(s) != 1 || s[0] != "Finance night" {
		t.Fatalf("the account limited to it: %v", s)
	}
}
