package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every ctl command builds one set of flags: two flags with one name make
// the whole CLI panic before it does anything (seen on the lab: --group for
// the list filter and for the SCP VM group). Running real commands through
// ctlMain keeps the set sound; the second one sends an SCP target.
func TestCtlFlagsAndTarget(t *testing.T) {
	var target map[string]interface{}
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.URL.Path == "/api/machines":
			w.Write([]byte(`{"machines":[],"total":0,"all":0}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/jobs/j1/target":
			json.NewDecoder(r.Body).Decode(&target)
			w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/jobs/j1":
			w.Write([]byte(`{"id":"j1","name":"web01","state":"synced"}`))
		case r.URL.Path == "/api/state":
			w.Write([]byte(`{"options":{"version":"` + Version + `"},"jobs":[{"id":"j1","name":"web01"}]}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--manager", srv.URL, "--token-file", tok, "--json"}
	ctlMain(append(base, "machines", "--group", "problem"))
	ctlMain(append(base, "target", "j1", "--pool", "pool-a", "--tenant", "tenant-one", "--vm-group", "finance", "--network", "vpc:sub-1=192.0.2.50"))
	if target == nil {
		t.Fatalf("ctl target sent nothing; calls: %v", seen)
	}
	b, _ := json.Marshal(target)
	var flat struct {
		Target map[string]interface{} `json:"target"`
	}
	json.Unmarshal(b, &flat)
	tg := flat.Target
	if tg == nil {
		tg = target
	}
	if tg["pool"] != "pool-a" || tg["tenant"] != "tenant-one" || tg["group"] != "finance" {
		t.Fatalf("target sent: %s", b)
	}
}

// "create --set KEY=VALUE" sends the settings of a migration that have no
// flag of their own as the job's params, given once with commas or several
// times; without it no params are sent.
func TestCtlCreateSet(t *testing.T) {
	var bodies []map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/nodes":
			w.Write([]byte(`{"nodes":[{"id":"n1","name":"web01","kind":"agent","online":true}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/jobs":
			var b map[string]interface{}
			json.NewDecoder(r.Body).Decode(&b)
			bodies = append(bodies, b)
			w.Write([]byte(`{"id":"j9","name":"web01"}`))
		case r.URL.Path == "/api/state":
			w.Write([]byte(`{"options":{"version":"` + Version + `"},"jobs":[]}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--manager", srv.URL, "--token-file", tok, "--json"}
	ctlMain(append(base, "create", "--source", "web01", "--set", "guest_tools=off,fix_names=0", "--set", "drop_dead_shadow_storage=off"))
	ctlMain(append(base, "create", "--source", "web01"))
	ctlMain(append(base, "create", "--source", "web01", "--auto-start", "--wave", "w1", "--source-cards", "eno1,eno2"))
	if len(bodies) != 3 {
		t.Fatalf("create sent %d requests", len(bodies))
	}
	p, _ := bodies[0]["params"].(map[string]interface{})
	if len(p) != 3 || p["guest_tools"] != "off" || p["fix_names"] != "0" || p["drop_dead_shadow_storage"] != "off" {
		t.Errorf("params sent: %v", bodies[0]["params"])
	}
	if _, has := bodies[1]["params"]; has {
		t.Errorf("a create without --set sent params: %v", bodies[1]["params"])
	}
	// --auto-start and --wave were taken and dropped without a word (the
	// lab, 2026-12-14: the machine stayed "new").
	if _, has := bodies[1]["wave"]; has || bodies[1]["auto_start"] != false {
		t.Errorf("a create without --auto-start and --wave sent: %v, %v", bodies[1]["auto_start"], bodies[1]["wave"])
	}
	if _, has := bodies[1]["cards"]; has || fmt.Sprint(bodies[2]["cards"]) != "[eno1 eno2]" {
		t.Errorf("cards sent: %v without --source-cards, %v with it", bodies[1]["cards"], bodies[2]["cards"])
	}
	if bodies[2]["auto_start"] != true || bodies[2]["wave"] != "w1" {
		t.Errorf("--auto-start --wave w1 sent: %v, %v", bodies[2]["auto_start"], bodies[2]["wave"])
	}
	if _, err := setFlags([]string{"guest_tools"}); err == nil {
		t.Error("--set without a value was accepted")
	}
	if _, err := setFlags([]string{"a=1", "a=2"}); err == nil {
		t.Error("--set with one key twice was accepted")
	}
}

// "enroll hyperv 3" asks for a command that three hosts can use and prints the
// line for every node of a cluster; without a number it stays the one host's.
func TestCtlEnrollHyperV(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		if r.URL.Query().Get("hyperv_hosts") == "3" {
			w.Write([]byte(`{"hyperv":"GET-AND-RUN","hyperv_cluster":"ON-EVERY-NODE { GET-AND-RUN }","hyperv_code":{"id":"c1","expires":"2026-12-25T09:00:00Z","uses":1,"max_uses":3}}`))
			return
		}
		w.Write([]byte(`{"hyperv":"GET-AND-RUN","hyperv_old":"THE-LONG-ONE","hyperv_code":{"id":"c0","expires":"2026-12-25T09:00:00Z"}}`))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--manager", srv.URL, "--token-file", tok, "enroll", "hyperv"}
	three := stdoutOf(t, func() { ctlMain(append(append([]string{}, base...), "3")) })
	for _, want := range []string{"  GET-AND-RUN\n", "ON-EVERY-NODE { GET-AND-RUN }", "Works for 3 host(s) (1 of them done) until 2026-12-25"} {
		if !strings.Contains(three, want) {
			t.Errorf("for three hosts, no %q in:\n%s", want, three)
		}
	}
	one := stdoutOf(t, func() { ctlMain(base) })
	if !strings.Contains(one, "GET-AND-RUN") || !strings.Contains(one, "THE-LONG-ONE") || strings.Contains(one, "node") || strings.Contains(one, "Works for") {
		t.Errorf("for one host:\n%s", one)
	}
	if got := strings.Join(seen, ", "); got != "GET /api/enroll?hyperv_hosts=3, GET /api/enroll" {
		t.Errorf("asked: %s", got)
	}
}
