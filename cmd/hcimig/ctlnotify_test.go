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

// hcimig ctl notify / hooks through ctlMain against a fake manager: what
// each command sends. An address and a secret are read from a file and go
// only into the request.
func TestCtlNotifyAndHooksSendTheRightBody(t *testing.T) {
	var mu sync.Mutex
	bodies := map[string]map[string]interface{}{}
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		var b map[string]interface{}
		if r.Body != nil && json.NewDecoder(r.Body).Decode(&b) == nil {
			bodies[key] = b
		}
		mu.Unlock()
		switch key {
		case "GET /api/notifications":
			w.Write([]byte(`{"destinations":[{"id":"nd1","name":"ops chat","kind":"webhook","where":"https://chat.example.invalid/…oken","events":[],"last":null}],"settings":{"gather_seconds":30,"per_hour":30,"offline_minutes":10}}`))
		case "POST /api/notifications/nd1/test":
			w.Write([]byte(`{"ok":true,"error":""}`))
		case "POST /api/hooks/test":
			w.Write([]byte(`{"ok":true,"status":200,"answer":"","error":"","took_ms":12,"where":"https://automation.example.invalid/…hook"}`))
		case "GET /api/state", "GET /api/jobs/j1":
			w.Write([]byte(`{"jobs":[{"id":"j1","name":"web01"}],"id":"j1","name":"web01"}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	file := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	tok := file("token", "t")
	urlFile, secretFile, pwFile := file("url", "https://chat.example.invalid/services/SECRETTOKEN"), file("secret", "the-shared-secret"), file("pw", "smtp-pass-word")
	stdout := os.Stdout
	devnull, _ := os.Open(os.DevNull)
	os.Stdout = devnull
	defer func() { os.Stdout = stdout; devnull.Close() }()
	base := []string{"--manager", srv.URL, "--token-file", tok, "--json"}
	run := func(args ...string) { ctlMain(append(append([]string{}, base...), args...)) }
	take := func(key string) map[string]interface{} {
		mu.Lock()
		defer mu.Unlock()
		b := bodies[key]
		delete(bodies, key)
		return b
	}

	run("notify")
	run("notify", "add-webhook", "--name", "ops chat", "--url-file", urlFile, "--secret-file", secretFile, "--events", "problem,cutover-done")
	d, _ := take("POST /api/notifications")["destination"].(map[string]interface{})
	if d["kind"] != "webhook" || d["name"] != "ops chat" || d["url"] != "https://chat.example.invalid/services/SECRETTOKEN" || d["secret"] != "the-shared-secret" ||
		len(d["events"].([]interface{})) != 2 || d["off"] != nil {
		t.Fatalf("add-webhook sent %v", d)
	}
	run("notify", "add-email", "--name", "ops mail", "--host", "relay.example.invalid", "--user", "hcimig", "--password-file", pwFile, "--from", "hcimig@example.invalid", "--to", "ops@example.invalid,night@example.invalid")
	d, _ = take("POST /api/notifications")["destination"].(map[string]interface{})
	if d["kind"] != "email" || d["host"] != "relay.example.invalid" || d["password"] != "smtp-pass-word" || len(d["to"].([]interface{})) != 2 || d["port"] != nil || d["tls"] != nil {
		t.Fatalf("add-email sent %v", d)
	}
	run("notify", "add-line", "--name", "night shift", "--line-token-file", file("line", "tok/EN+of-the-channel="), "--to", "U0123456789abcdef0123456789abcdef,Cfedcba9876543210fedcba9876543210")
	d, _ = take("POST /api/notifications")["destination"].(map[string]interface{})
	if d["kind"] != "line" || d["token"] != "tok/EN+of-the-channel=" || len(d["to"].([]interface{})) != 2 || d["events"] != nil {
		t.Fatalf("add-line sent %v", d)
	}
	// Changing one sends only what was given, by its id.
	run("notify", "set", "ops chat", "--off", "--events", "")
	d, _ = take("POST /api/notifications")["destination"].(map[string]interface{})
	if d["id"] != "nd1" || d["off"] != true || d["url"] != nil || d["name"] != nil || len(d["events"].([]interface{})) != 0 {
		t.Fatalf("set sent %v", d)
	}
	for want, events := range map[string][]interface{}{"everything": {}, "everything ": {"problem", "cutover-start"}, "problem": {"problem"}} {
		if got := tellsOf(map[string]interface{}{"events": events}, []string{"problem", "cutover-start"}); got != strings.TrimSpace(want) {
			t.Fatalf("%v is said as %q", events, got)
		}
	}
	run("notify", "limits", "--per-hour", "12")
	if s, _ := take("POST /api/notifications")["settings"].(map[string]interface{}); len(s) != 1 || s["per_hour"] != float64(12) {
		t.Fatalf("limits sent %v", s)
	}
	run("notify", "test", "nd1")
	run("notify", "remove", "ops chat")

	run("hooks")
	run("hooks", "set", "before-start", "--url-file", urlFile, "--secret-file", secretFile, "--timeout", "45", "--on-silent", "go")
	h := take("POST /api/hooks")
	if h["scope"] != "global" || h["name"] != "" || h["point"] != "before-start" || h["url"] != "https://chat.example.invalid/services/SECRETTOKEN" || h["secret"] != "the-shared-secret" ||
		h["timeout_seconds"] != float64(45) || h["on_silent"] != "go" || h["off"] != false {
		t.Fatalf("hooks set sent %v", h)
	}
	run("hooks", "none", "before-cutover", "--wave", "night-1")
	if h = take("POST /api/hooks"); h["scope"] != "wave" || h["name"] != "night-1" || h["off"] != true || h["url"] != nil {
		t.Fatalf("hooks none sent %v", h)
	}
	run("hooks", "test", "after-cutover", "--wave", "night-1")
	if h = take("POST /api/hooks/test"); h["scope"] != "wave" || h["point"] != "after-cutover" {
		t.Fatalf("hooks test sent %v", h)
	}
	run("hooks", "remove", "before-start", "--wave", "night 1")
	os.Stdout = stdout
	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(calls, "\n")
	for _, want := range []string{"POST /api/notifications/nd1/test", "DELETE /api/notifications/nd1", "GET /api/hooks", "DELETE /api/hooks?name=night+1&point=before-start&scope=wave"} {
		if !strings.Contains(all, want) {
			t.Fatalf("no call %q among:\n%s", want, all)
		}
	}
}

// Of LINE it is said what is known: that it took the test, and its own count of the month, as long as
// that month lasts.
func TestCtlNotifyOnLINE(t *testing.T) {
	d := map[string]interface{}{"name": "night shift", "kind": "line", "to": []interface{}{"U0123456789abcdef0123456789abcdef"}}
	if s := testReached(d); !strings.HasPrefix(s, "LINE took the test message for night shift. ") || !strings.Contains(s, "add the account as a friend") {
		t.Error(s)
	}
	d["to"] = []interface{}{"Cfedcba9876543210fedcba9876543210"}
	if s := testReached(d); s != "the test message reached night shift" {
		t.Error(s)
	}
	if s := lineMonth(d); s != "" {
		t.Error(s)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	d["month"] = map[string]interface{}{"at": now, "used": 41.0, "limit": 300.0}
	if s := lineMonth(d); s != "; LINE counts 41 of 300 messages this month" {
		t.Error(s)
	}
	d["month"] = map[string]interface{}{"at": now, "used": 41.0, "limit": nil}
	if s := lineMonth(d); s != "; LINE counts 41 messages this month" {
		t.Error(s)
	}
	d["month"] = map[string]interface{}{"at": "2026-01-31T10:00:00Z", "used": 300.0, "limit": 300.0}
	if s := lineMonth(d); s != "" {
		t.Error("the count of another month: " + s)
	}
}
