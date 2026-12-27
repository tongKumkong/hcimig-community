package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hcimig ctl start-from-copy sends the word only when --yes says so (without it the
// manager answers what the order would do), and hcimig ctl job says when it can be
// given, and as of when the new VM is or would be.
func TestCtlStartFromCopy(t *testing.T) {
	var call, job string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			call = r.URL.Path + "|" + r.URL.Query().Get("arg")
			w.Write([]byte(`{"ok":true}`))
			return
		}
		w.Write([]byte(job))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	said := func(args ...string) string {
		stdout := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		out := make(chan string)
		go func() { b, _ := io.ReadAll(r); out <- string(b) }()
		ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...))
		w.Close()
		os.Stdout = stdout
		return <-out
	}
	job = `{"id":"j1","name":"erp","state":"synced","last_copy":{"data_at":"2026-01-02T03:04:05Z","data_to":"2026-01-02T04:04:05Z"}}`
	for _, x := range []struct {
		args []string
		word string
	}{
		{[]string{"start-from-copy", "j1", "--yes"}, "yes"},
		{[]string{"start-from-copy", "j1", "--yes", "--arg", "mixed"}, "mixed"},
		{[]string{"start-from-copy", "j1", "--arg", "mixed"}, ""},
		{[]string{"start-from-copy", "j1"}, ""},
	} {
		s := said(x.args...)
		if call != "/api/jobs/j1/start-from-copy|"+x.word || !strings.Contains(s, "Keep the old machine off the network: the two are the same machine\n") {
			t.Fatalf("%v: %q: %s", x.args, call, s)
		}
	}
	if s := said("job", "j1"); !strings.Contains(s, "if the source is gone for good: hcimig ctl start-from-copy erp starts the new VM as the source was between 2026-01-0") || strings.Contains(s, "started from the last copy") {
		t.Fatalf("a source that is silent: %s", s)
	}
	job = `{"id":"j1","name":"erp","state":"done","from_copy":{"at":"2026-01-03T03:04:05Z","by":"somchai","data_at":"2026-01-02T03:04:05Z","gone":true}}`
	if s := said("job", "j1"); !strings.Contains(s, "started from the last copy, without a final one: the new VM holds the source as it was at 2026-01-0") || strings.Contains(s, "if the source is gone") {
		t.Fatalf("started from it: %s", s)
	}
}
