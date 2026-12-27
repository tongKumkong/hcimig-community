package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stdoutOf runs fn and returns what it printed.
func stdoutOf(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	fn()
	w.Close()
	os.Stdout = was
	return <-done
}

// hcimig ctl list from <connection>: the connection's VMs as hcimig's own
// list, written to a file to fill in (lab r139, ops 8: there was no way).
func TestCtlListFromConnection(t *testing.T) {
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Method + " " + r.URL.RequestURI()
		w.Header().Set("Content-Type", "text/csv")
		w.Write([]byte("name,ref\nweb-01,vm-1\n"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("t\n"), 0o600)
	out := filepath.Join(dir, "plan.csv")
	stdoutOf(t, func() {
		ctlMain([]string{"--manager", srv.URL, "--token-file", tok, "list", "from", "vc north", "-o", out})
	})
	if asked != "GET /api/connections/vc%20north/vms?format=csv" {
		t.Fatalf("asked %q", asked)
	}
	if b, _ := os.ReadFile(out); string(b) != "name,ref\nweb-01,vm-1\n" {
		t.Fatalf("written: %q", b)
	}
}

// A machine already added has no "decided" in a preview: no empty
// brackets after where it goes (lab r139, ops 8: "to scp-demo-vrc ()").
func TestPreviewLineWithoutDecided(t *testing.T) {
	o := map[string]interface{}{"list": "l1", "counts": map[string]interface{}{},
		"items": []interface{}{
			map[string]interface{}{"state": "update", "name": "web-01", "ref": "vm-1", "destination": "scp-demo-vrc", "wave": "W1"},
			map[string]interface{}{"state": "add", "name": "db-01", "ref": "vm-2", "destination": "hci-a", "decided": "the list"},
		}}
	s := stdoutOf(t, func() { printOutcome(o, false, nil) })
	if strings.Contains(s, "()") || !strings.Contains(s, "wave W1; to scp-demo-vrc") || !strings.Contains(s, "to hci-a (the list)") {
		t.Fatalf("printed:\n%s", s)
	}
}

// While an apply's batch runs, its progress is printed as such, not as a
// result: "0 of 1 added" read as if nothing had been added (lab r139, ops 8).
func TestListApplyProgressIsSaidAsProgress(t *testing.T) {
	defer func(d time.Duration) { ctlPollEvery = d }(ctlPollEvery)
	ctlPollEvery = time.Millisecond
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/apply"):
			w.Write([]byte(`{"list":"l1","connection":"vc","counts":{"add":1},"batch":"b1"}`))
		case r.URL.Path == "/api/jobs/batch/b1":
			polls++
			if polls == 1 {
				w.Write([]byte(`{"id":"b1","state":"running","progress":"0 of 1 added"}`))
				return
			}
			w.Write([]byte(`{"id":"b1","state":"done","progress":"1 of 1 added"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("t\n"), 0o600)
	s := stdoutOf(t, func() {
		ctlMain([]string{"--manager", srv.URL, "--token-file", tok, "list", "apply", "l1", "vc", "--yes"})
	})
	if !strings.Contains(s, "  so far: 0 of 1 added\n") || !strings.Contains(s, "batch b1 on vc: 1 of 1 added (done)") {
		t.Fatalf("printed:\n%s", s)
	}
	for _, l := range strings.Split(s, "\n") {
		if l == "0 of 1 added" {
			t.Fatalf("a progress line reads as a result:\n%s", s)
		}
	}
}
