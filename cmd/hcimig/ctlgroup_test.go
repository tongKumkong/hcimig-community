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
	run("app-group", "cutover", "erp-shop", "--yes")
	run("app-group", "retry", "erp-shop")
	run("app-group", "start-good", "erp-shop", "--yes")
	run("app-group", "give-up", "erp-shop", "--yes")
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
		"POST /api/app-groups/erp-shop/cutover", "POST /api/app-groups/erp-shop/retry", "POST /api/app-groups/erp-shop/start-good", "POST /api/app-groups/erp-shop/give-up"} {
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
	if b := bodies["POST /api/app-groups/erp-shop/plan"]; b["at"] != nil {
		t.Errorf("plan off sent %v", b)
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
