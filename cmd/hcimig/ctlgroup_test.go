package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// hcimig ctl app-group through ctlMain against a fake manager: each verb
// makes the call docs/api-reference.md "Application groups" describes, with the body it needs (a
// clash of flags would panic here, a wrong path or body is only seen when
// the command runs).
func TestCtlAppGroupSendsTheRightCalls(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	bodies := map[string]map[string]interface{}{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		mu.Lock()
		calls = append(calls, key)
		if r.Body != nil {
			var b map[string]interface{}
			if json.NewDecoder(r.Body).Decode(&b) == nil {
				bodies[key] = b
			}
		}
		mu.Unlock()
		switch key {
		case "GET /api/app-groups":
			w.Write([]byte(`{"groups":[{"name":"erp-shop","state":"ready","counts":{"machines":3,"tiers":2},"cutover":null}]}`))
		case "GET /api/app-groups/erp-shop":
			w.Write([]byte(`{"group":{"name":"erp-shop","note":""},"state":"ready","counts":{"machines":3,"tiers":2},
				"members":[{"id":"j1","name":"shop-db01","tier":1,"state":"synced","status":"","source_after":"shutdown"},
				{"id":"j2","name":"shop-web01","tier":2,"state":"synced","status":"","source_after":"keep"}],
				"sources":{"keep":1,"disconnect":0,"shutdown":1},"not_ready":[],"cutover":null}`))
		case "GET /api/jobs/j1", "GET /api/jobs/j2":
			w.Write([]byte(`{"id":"` + r.URL.Path[len("/api/jobs/"):] + `","name":"shop"}`))
		case "DELETE /api/app-groups/erp-shop":
			w.Write([]byte(`{"ok":true,"machines":3}`))
		default:
			w.Write([]byte(`{"action":"x","group":"erp-shop","done":["j1"],"refused":[]}`))
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	devnull, _ := os.Open(os.DevNull)
	os.Stdout = devnull
	defer func() { os.Stdout = stdout; devnull.Close() }()
	base := []string{"--manager", srv.URL, "--token-file", tok, "--json"}
	run := func(args ...string) { ctlMain(append(append([]string{}, base...), args...)) }

	run("app-group")
	run("app-group", "create", "erp-shop", "--note", "the shop")
	run("app-group", "add", "erp-shop", "j1", "j2", "--tier", "2")
	run("app-group", "tier", "erp-shop", "j2", "--tier", "3")
	run("app-group", "remove", "erp-shop", "j2")
	run("app-group", "show", "erp-shop")
	run("app-group", "plan", "erp-shop", "2030-01-02 22:00")
	run("app-group", "plan", "erp-shop", "off")
	run("app-group", "cutover", "erp-shop", "--at-once", "--yes")
	run("app-group", "retry", "erp-shop")
	run("app-group", "start-good", "erp-shop", "--yes")
	run("app-group", "give-up", "erp-shop", "--yes")
	run("app-group", "give-up", "erp-shop", "--yes", "--arg", "erp-shop domain-controller")
	run("app-group", "go-back", "erp-shop", "--yes", "--arg", "erp-shop")
	run("app-group", "delete", "erp-shop")
	os.Stdout = stdout

	mu.Lock()
	defer mu.Unlock()
	seen := map[string]bool{}
	for _, c := range calls {
		seen[c] = true
	}
	for _, want := range []string{"GET /api/app-groups", "POST /api/app-groups", "GET /api/app-groups/erp-shop", "DELETE /api/app-groups/erp-shop",
		"POST /api/app-groups/erp-shop/add", "POST /api/app-groups/erp-shop/set-tier", "POST /api/app-groups/erp-shop/remove", "POST /api/app-groups/erp-shop/plan",
		"POST /api/app-groups/erp-shop/cutover", "POST /api/app-groups/erp-shop/retry", "POST /api/app-groups/erp-shop/start-good", "POST /api/app-groups/erp-shop/give-up", "POST /api/app-groups/erp-shop/go-back"} {
		if !seen[want] {
			t.Errorf("not called: %s (calls: %v)", want, calls)
		}
	}
	if b := bodies["POST /api/app-groups"]; b["name"] != "erp-shop" || b["note"] != "the shop" {
		t.Errorf("create sent %v", b)
	}
	add := bodies["POST /api/app-groups/erp-shop/add"]
	if ids, _ := add["ids"].([]interface{}); len(ids) != 2 || ids[0] != "j1" || ids[1] != "j2" || add["tier"] != float64(2) {
		t.Errorf("add sent %v", add)
	}
	if b := bodies["POST /api/app-groups/erp-shop/set-tier"]; b["tier"] != float64(3) {
		t.Errorf("tier sent %v", b)
	}
	// The last plan call was "off": no time in it.
	if b := bodies["POST /api/app-groups/erp-shop/plan"]; b["at"] != nil || len(b) != 0 {
		t.Errorf("plan off sent %v", b)
	}
	if b := bodies["POST /api/app-groups/erp-shop/cutover"]; b["at_once"] != true {
		t.Errorf("cutover --at-once sent %v", b)
	}
	if b := bodies["POST /api/app-groups/erp-shop/give-up"]; b["confirm"] != "erp-shop domain-controller" {
		t.Errorf("give-up --arg sent %v", b)
	}
	if b := bodies["POST /api/app-groups/erp-shop/go-back"]; b["confirm"] != "erp-shop" {
		t.Errorf("go-back --arg sent %v", b)
	}
}

// A group whose machines stand in for each other is cut over in parts: what is left, and
// what it waits for.
func TestCtlSaysWhatIsLeftOfAGroupsCutover(t *testing.T) {
	if _, here := inZone(t, 7); !here {
		return
	}
	old := time.Local
	defer func() { time.Local = old }()
	time.Local = time.FixedZone("ICT", 7*3600)
	const part = `"cutover":{"phase":"done","active":%s,"machines":1,"ready":1,"started":1,"up":1,"later":["app1","db1"]}`
	const rest = `"cutover_plan":"2026-12-25T15:00:00Z","plan_by":"an admin","plan_wait":"app2, which stands in for app1, is not checked yet after its cutover"`
	for _, c := range []struct{ name, group, want string }{
		{"the first part runs", `{` + strings.Replace(part, "%s", "true", 1) + `}`, "1 of 1 ready, 1 started, 1 up; app1, db1 follow by themselves when these are checked"},
		{"the rest waits", `{` + strings.Replace(part, "%s", "false", 1) + `,` + rest + `}`, "; the rest, app1, db1: ordered at 2026-12-25 22:00, starts by itself (waits: app2, which stands in for app1, is not checked yet after its cutover)"},
		{"taken back", `{` + strings.Replace(part, "%s", "false", 1) + `}`, "; not cut over: app1, db1"},
		{"the whole group waits, as show has it", `{"cutover":null,"group":{` + rest + `}}`, "ordered at 2026-12-25 22:00, starts by itself (waits: app2, which stands in for app1,"},
	} {
		var g map[string]interface{}
		if err := json.Unmarshal([]byte(c.group), &g); err != nil {
			t.Fatal(err)
		}
		if got := groupCutLine(g); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q does not say %q", c.name, got, c.want)
		}
	}
}

// After a group went back: what is said to the person who ordered it, and the sources that they
// have to bring back themselves.
func TestCtlSaysWhatGoingBackWithAGroupLeaves(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/app-groups/erp-shop/go-back":
			w.Write([]byte(`{"action":"go-back","group":"erp-shop","cutover":{"phase":"going-back","active":true,"machines":2,"started":1,"up":1,"went_back":1}}`))
		case "GET /api/app-groups/erp-shop":
			w.Write([]byte(`{"group":{"name":"erp-shop"},"state":"went-back","counts":{"machines":2,"tiers":2},"members":[],"sources":{},"not_ready":[],"go_back":null,
				"bring_back":{"count":2,"names":["shop-db01"],"ids":["j1","j2"]},"cutover":{"phase":"went-back","active":false,"machines":2,"went_back":2,"tiers":2}}`))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	says := func(args ...string) string {
		return stdoutOf(t, func() { ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok, "app-group"}, args...)) })
	}
	if s := says("go-back", "erp-shop", "--yes", "--arg", "erp-shop"); s != "the group goes back: its new VMs are powered off, then the sources come back in start order\n" {
		t.Errorf("ordered: %q", s)
	}
	s := says("show", "erp-shop")
	for _, want := range []string{"application group erp-shop: went-back, 2 machine(s)", "cutover: went-back: 0 of 2 ready, 0 started, 0 up, 2 went back after it",
		"did not come back by themselves; hcimig ctl job <job> says what to do on each: shop-db01 and 1 more\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("show does not say %q:\n%s", want, s)
		}
	}
}

// "app-group show" names the machines that may be missing in the group, each with the
// connection that says so, and those only: not the monitoring, which is connected to all.
func TestCtlAppGroupNamesWhoMayBeMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/app-groups/back":
			w.Write([]byte(`{"group":{"name":"back"},"state":"going-back","counts":{"machines":1,"tiers":1},"members":[],"sources":{},"not_ready":[],"cutover":{"phase":"going-back","active":true}}`))
		case "/api/app-groups/old", "/api/app-groups/erp-shop":
			w.Write([]byte(`{"group":{"name":"` + filepath.Base(r.URL.Path) + `"},"state":"ready","counts":{"machines":1,"tiers":1},"members":[{"id":"j1","name":"shop-db01","tier":1,"state":"synced"}],"sources":{},"not_ready":[],"cutover":null}`))
		case "/api/app-groups/erp-shop/together", "/api/app-groups/back/together":
			w.Write([]byte(`{"machines":[{"id":"j2","name":"shop-app01","peer":"shop-db01","port":3306,"with":1,"others":0,"suggested":true},
				{"id":"j3","name":"shop-bus","peer":"shop-db01","called":true,"with":1,"others":1,"suggested":true},
				{"id":"j4","name":"monitor","peer":"shop-db01","port":9100,"with":1,"others":40,"suggested":false}]}`))
		default: // a manager of before
			w.WriteHeader(404)
			w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	show := func(name string) string {
		return stdoutOf(t, func() { ctlMain([]string{"--manager", srv.URL, "--token-file", tok, "app-group", "show", name}) })
	}
	s := show("erp-shop")
	if !strings.Contains(s, "in no group: shop-app01 (connects to shop-db01, port 3306), shop-bus (used by shop-db01)\n") || !strings.Contains(s, "app-group add erp-shop <job>") || strings.Contains(s, "monitor") {
		t.Errorf("printed:\n%s", s)
	}
	if s := show("old"); !strings.Contains(s, "shop-db01") || strings.Contains(s, "in no group") {
		t.Errorf("by a manager that does not know it:\n%s", s)
	}
	if s := show("back"); !strings.Contains(s, "going-back") || strings.Contains(s, "in no group") {
		t.Errorf("a group that goes back takes nobody in now:\n%s", s)
	}
}

// "ctl report --group G" asks for that group's report (the lab,
// 2026-12-11: it wrote the report of every machine).
func TestCtlReportOfOneGroup(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/app-groups/erp-shop":
			w.Write([]byte(`{"group":{"name":"erp-shop"},"state":"done"}`))
		default:
			w.Write([]byte(`<!DOCTYPE html><p>report</p>`))
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("t\n"), 0o600)
	stdout := os.Stdout
	devnull, _ := os.Open(os.DevNull)
	os.Stdout = devnull
	defer func() { os.Stdout = stdout; devnull.Close() }()
	out := filepath.Join(dir, "r.html")
	ctlMain([]string{"--manager", srv.URL, "--token-file", tok, "report", "--group", "erp-shop", "-o", out})
	mu.Lock()
	defer mu.Unlock()
	last := asked[len(asked)-1]
	if len(asked) != 2 || asked[0] != "GET /api/app-groups/erp-shop?" || !strings.Contains(last, "/api/migration-report?") || !strings.Contains(last, "app_group=erp-shop") || !strings.Contains(last, "tz=") {
		t.Fatalf("calls: %v", asked)
	}
}
