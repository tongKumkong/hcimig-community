package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hcimig ctl old-off orders the source of a machine that is cut over to be shut down,
// of one or of many, and hcimig ctl job says what it does.
func TestCtlOldOff(t *testing.T) {
	var call, body, row string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/machines/act":
			b, _ := io.ReadAll(r.Body)
			body = string(b)
			w.Write([]byte(`{"action":"old-off","matched":3,"state":"done","done":[{"id":"j1","name":"web01"},{"id":"j2","name":"web02","note":"unchanged"},{"id":"j3","name":"web03","note":"unchanged"}],"refused":[]}`))
		case r.Method == "POST":
			call = r.URL.Path
			w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/api/machines":
			call = r.URL.RawQuery
			w.Write([]byte(`{"total":3,"page":1,"page_size":1000,"machines":[{"id":"j1","kind":"job","name":"web01","old":"on"},{"id":"j2","kind":"job","name":"web02","old":"on"},{"id":"j3","kind":"job","name":"web03","old":"on"}]}`))
		default:
			w.Write([]byte(`{"id":"j1","name":"web01","state":"done",` + row + `"check":{"state":"checked"}}`))
		}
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
	if s := said("old-off", "j1", "--yes"); call != "/api/jobs/j1/old-off" || !strings.Contains(s, "the source is being shut down") {
		t.Fatalf("%q: %s", call, s)
	}
	s := said("act", "old-off", "--wave", "w-pilot", "--old", "on", "--yes")
	var b struct {
		Action string              `json:"action"`
		Filter map[string][]string `json:"filter"`
		Expect int                 `json:"expect"`
	}
	if err := json.Unmarshal([]byte(body), &b); err != nil || b.Action != "old-off" || b.Expect != 3 || len(b.Filter["old"]) != 1 || b.Filter["old"][0] != "on" || b.Filter["wave"][0] != "w-pilot" {
		t.Fatalf("%v: %s", err, body)
	}
	if !strings.Contains(s, "done on 3, refused on 0") || !strings.Contains(s, "2 of them were off or being shut down already") {
		t.Fatal(s)
	}
	if s := said("machines", "--old", "on,net-off", "--csv"); !strings.Contains(call, "old=on&old=net-off") || !strings.HasSuffix(strings.SplitN(s, "\n", 2)[0], ",source_ref,old") {
		t.Fatalf("%q: %s", call, s)
	}
	for _, x := range []struct{ row, want string }{
		{`"old_now":{"state":"on","can_shut":true},`, "source: it runs. To shut it down: hcimig ctl old-off web01 --yes\n"},
		{`"old_now":{"state":"net-off","can_shut":true},`, "source: it runs without its network. To shut it down: hcimig ctl old-off web01 --yes\n"},
		{`"old_now":{"state":"on","cannot_shut":"the source does not run the hcimig image any more"},`, "source: it runs. It cannot be shut down from here: the source does not run the hcimig image any more\n"},
		{`"old_now":{"state":"going"},"old_vm":{"order":{"by":"somchai","at":"2026-01-02T03:04:05Z"}},`, "source: being shut down, as somchai ordered ("},
		{`"old_now":{"state":"off"},"old_vm":{"shut_at":"2026-01-02T03:04:05Z","shut_by":"somchai"},`, "source: shut down after the cutover, as somchai ordered ("},
		{`"old_now":{"state":"off"},"old_vm":{"seen_off":"2026-01-02T03:04:05Z"},`, "; hcimig did not shut it down\n"},
		{`"old_now":{"state":"off"},`, ""}, // since the cutover, as chosen
		{"", ""},                           // an older manager
	} {
		row = x.row
		if s := said("job", "j1"); x.want == "" && strings.Contains(s, "source: ") || !strings.Contains(s, x.want) {
			t.Errorf("%s: %s", x.row, s)
		}
	}
}
