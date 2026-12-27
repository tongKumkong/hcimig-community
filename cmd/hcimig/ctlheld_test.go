package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// hcimig ctl start-held through ctlMain against a fake manager: each choice
// for a cutover that waits makes the call its button on the page makes, also
// for a new VM that the platform did not start, and "connect" also for a
// finished machine whose cards are still disconnected.
func TestCtlStartHeldMakesTheCallsOfThePage(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			mu.Lock()
			calls = append(calls, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/")+"?"+r.URL.RawQuery, "?"))
			mu.Unlock()
		}
		switch r.URL.Path {
		case "/api/jobs/held":
			w.Write([]byte(`{"id":"held","name":"web01","state":"failed","detail":"the source is not confirmed off","source_hold":{"why":"silent","cards_off":true}}`))
		case "/api/jobs/refused":
			w.Write([]byte(`{"id":"refused","name":"db01","state":"failed","start_refused":"no memory left on the host"}`))
		case "/api/jobs/moved":
			w.Write([]byte(`{"id":"moved","name":"db02","state":"synced","claimed":{"from":"192.0.2.77"}}`))
		case "/api/jobs/site":
			w.Write([]byte(`{"id":"site","name":"pos01","state":"failed","source_elsewhere":{"from":"198.51.100.7","was":"203.0.113.9","ips":["192.168.1.20"]}}`))
		case "/api/jobs/slow":
			w.Write([]byte(`{"id":"slow","name":"fs01","state":"cutover","source_shutting":{"since":"2026-01-02T03:04:05Z","works":true,"then":"final-copy"}}`))
		case "/api/jobs/done":
			w.Write([]byte(`{"id":"done","name":"web02","state":"done","vm_cards_off":{"at":"2026-01-02T03:04:05Z","runs":true}}`))
		default:
			w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devnull
	defer func() { os.Stdout = stdout; devnull.Close() }()
	ctl := func(args ...string) {
		ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok, "--json"}, args...))
	}
	run := func(args ...string) { ctl(append([]string{"start-held"}, args...)...) }
	run("held", "look")
	run("held", "anyway", "--yes")
	run("held", "cards-off", "--yes")
	run("held", "connect", "--yes")
	run("held", "tell-again")
	run("done", "connect", "--yes")
	run("refused", "anyway", "--yes")
	// The choices for a new VM another machine claims to be.
	ctl("claimed", "moved", "take", "--yes")
	ctl("claimed", "moved", "keep")
	ctl("claimed", "moved", "recreate", "--yes")
	ctl("cut-power", "slow", "--yes")
	ctl("source-take", "site", "--yes")
	want := []string{"held/boot?arg=look", "held/boot", "held/boot?arg=cards-off", "held/connect-cards", "held/source-off", "done/connect-cards", "refused/boot",
		"moved/claim-take", "moved/claim-keep", "moved/claim-recreate", "slow/cut-power", "site/source-take"}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls %q\nwant  %q", calls, want)
	}
}
