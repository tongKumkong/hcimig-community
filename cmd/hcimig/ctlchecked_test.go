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

// hcimig ctl mark-checked sends the note as it was typed, and hcimig ctl job
// says who looked at the new VM, when, and the note.
func TestCtlMarkChecked(t *testing.T) {
	var call, left string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			call = r.URL.Path + " " + r.URL.Query().Get("arg")
			w.Write([]byte(`{"ok":true}`))
			return
		}
		w.Write([]byte(`{"id":"j1","name":"web01","state":"done","check":{"state":"checked","person":{"by":"somchai","at":"2026-01-02T03:04:05Z","note":"address typed in & tested"` + left + `},
			"rows":[{"key":"cards","state":"look","text":"its fixed IP settings were not given back"}]}}`))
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
	if s := said("mark-checked", "j1", "--arg", "address typed in & tested"); call != "/api/jobs/j1/mark-checked address typed in & tested" || !strings.Contains(s, "with your name") {
		t.Fatalf("%q: %s", call, s)
	}
	s := said("job", "j1")
	for _, x := range []string{"check: Migrated, checked\n", "somchai looked at the new VM (", ") and says that it is in order: address typed in & tested\n", "its fixed IP settings were not given back"} {
		if !strings.Contains(s, x) {
			t.Fatalf("%q is not said: %s", x, s)
		}
	}
	// Only the start was ticked: what else the report found is open, and nobody said otherwise.
	left = `,"left":["role"]`
	if s = said("job", "j1"); !strings.Contains(s, "somchai says that the new VM was started (") || !strings.Contains(s, "): address typed in & tested\n") || strings.Contains(s, "in order") {
		t.Fatalf("a word on the start alone: %s", s)
	}
}
