package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// reportManager answers like a manager with two machines of one wave: a point open on
// both, one open on one, one that somebody marked.
type reportManager struct {
	*httptest.Server
	token string
	calls []string
	body  map[string]interface{}
	old   bool // it has no Excel file, and no plan
}

const openAnswer = `{"machines":3,"cut_over":2,"not_finished":1,"checked":0,"look":1,"pending":1,"open":3,"done":1,"points":[
	{"id":"look.addr","kind":"look","text":"Look at its address","open":1,"done":0,"machines":[{"id":"j1","name":"web01","why":"198.51.100.7 instead of 198.51.100.6"}]},
	{"id":"licence.service:Acme, Inc. License","kind":"todo","text":"Move the licence","sub":"The licence service is bound to the machine.","open":2,"done":0,"machines":[{"id":"j1","name":"web01"},{"id":"j2","name":"db01"}]},
	{"id":"bitlocker","kind":"todo","text":"Turn BitLocker on","open":0,"done":1,"machines":[{"id":"j2","name":"db01","done":"2026-01-02T03:04:05Z","by":"somchai","note":"key kept in the safe"}]}]}`

func newReportManager(t *testing.T) *reportManager {
	m := &reportManager{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.calls = append(m.calls, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.URL.Path == "/api/jobs/j1":
			w.Write([]byte(`{"id":"j1","name":"web01","state":"done"}`))
		case r.URL.Path == "/api/migration-report/open":
			w.Write([]byte(openAnswer))
		case r.URL.Path == "/api/migration-report/marks":
			m.body = nil
			json.NewDecoder(r.Body).Decode(&m.body)
			w.Write([]byte(`{"points":3,"machines":2,"refused":[]}`))
		case r.URL.Path == "/api/migration-report" && r.URL.Query().Get("format") == "xlsx" && !m.old:
			w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
			w.Header().Set("Content-Disposition", `attachment; filename="hcimig-report-2026-01-02-0304.xlsx"`)
			w.Write([]byte("PK"))
		case r.URL.Path == "/api/migration-report":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.URL.Query().Get("format") == "plan" && !m.old {
				w.Header().Set("Content-Disposition", `attachment; filename="hcimig-plan-2026-01-02-0304.html"`)
			}
			w.Write([]byte(`<!DOCTYPE html><p>report</p>`))
		default:
			w.Write([]byte(`{"options":{"version":"` + Version + `"},"jobs":[]}`))
		}
	}))
	t.Cleanup(m.Close)
	m.token = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(m.token, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *reportManager) run(t *testing.T, args ...string) string {
	t.Helper()
	m.calls = nil
	stdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	out := make(chan string)
	go func() { b, _ := io.ReadAll(r); out <- string(b) }()
	ctlMain(append([]string{"--manager", m.URL, "--token-file", m.token}, args...))
	w.Close()
	os.Stdout = stdout
	return <-out
}

// asked: the query of the last call of this path.
func (m *reportManager) asked(t *testing.T, path string) url.Values {
	t.Helper()
	for i := len(m.calls) - 1; i >= 0; i-- {
		if u, err := url.Parse(strings.SplitN(m.calls[i], " ", 2)[1]); err == nil && u.Path == path {
			return u.Query()
		}
	}
	t.Fatalf("%s was not called: %v", path, m.calls)
	return nil
}

// The Excel file is asked for with --xlsx or by the name of the file; the filters of
// the list of machines are sent along (they were dropped without a word, and the report
// was of all machines).
func TestCtlReportFiles(t *testing.T) {
	m := newReportManager(t)
	dir := t.TempDir()
	x := filepath.Join(dir, "night.xlsx")
	if s := m.run(t, "report", "--wave", "w1", "--cluster", "cl-1", "--cut-over", "-o", x); !strings.Contains(s, "wrote "+x) || strings.Contains(s, "browser") {
		t.Fatalf("said: %s", s)
	}
	q := m.asked(t, "/api/migration-report")
	if q.Get("format") != "xlsx" || q.Get("wave") != "w1" || q.Get("cluster") != "cl-1" || q.Get("done") != "1" || q.Get("lang") != "en" || q.Get("tz") == "" {
		t.Fatalf("asked with %v", q)
	}
	if b, _ := os.ReadFile(x); string(b) != "PK" {
		t.Fatalf("the file holds %q", b)
	}
	here, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(here)
	m.run(t, "report", "j1", "--xlsx")
	if q := m.asked(t, "/api/migration-report"); q.Get("job") != "j1" || q.Get("format") != "xlsx" {
		t.Fatalf("asked with %v", q)
	}
	if _, err := os.Stat("hcimig-report-2026-01-02-0304.xlsx"); err != nil {
		t.Fatal(err)
	}
	// The page and the CSVs as before; no wave named: none is sent (an empty one would be
	// a filter of its own).
	m.run(t, "report", "-o", "a.html")
	if q := m.asked(t, "/api/migration-report"); q.Get("format") != "" || len(q["wave"]) != 0 || len(q["done"]) != 0 {
		t.Fatalf("asked with %v", q)
	}
	m.run(t, "report", "--cards", "-o", "c.csv")
	if q := m.asked(t, "/api/migration-report"); q.Get("format") != "csv" || q.Get("rows") != "cards" {
		t.Fatalf("asked with %v", q)
	}
	// The plan of what is still to be cut over, under the name the manager gives it.
	if s := m.run(t, "report", "--as-plan", "--wave", "w1", "--lang", "th"); !strings.Contains(s, "wrote hcimig-plan-2026-01-02-0304.html") || !strings.Contains(s, "browser") {
		t.Fatalf("said: %s", s)
	}
	if q := m.asked(t, "/api/migration-report"); q.Get("format") != "plan" || q.Get("wave") != "w1" || q.Get("lang") != "th" || q.Get("tz") == "" {
		t.Fatalf("asked with %v", q)
	}
}

// --open says what is open, on which machines, and what was marked by whom.
func TestCtlReportOpen(t *testing.T) {
	m := newReportManager(t)
	s := m.run(t, "report", "--open", "--wave", "w1")
	if q := m.asked(t, "/api/migration-report/open"); q.Get("wave") != "w1" || q.Get("lang") != "en" || q.Get("tz") == "" {
		t.Fatalf("asked with %v", q)
	}
	for _, x := range []string{"3 machines: 0 checked, 1 need a look, 1 not checked yet, 1 not finished\n", "3 points open, 1 marked as done\n",
		"Look at its address  [look.addr]\n", "198.51.100.7 instead of 198.51.100.6\n", "Move the licence  [licence.service:Acme, Inc. License]\n",
		"  The licence service is bound to the machine.\n", ", somchai: key kept in the safe\n", "hcimig ctl report --mark POINT (or all)"} {
		if !strings.Contains(s, x) {
			t.Errorf("%q is not said:\n%s", x, s)
		}
	}
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(m.run(t, "report", "--open", "--json")), &out); err != nil || num(out, "open") != 3 {
		t.Fatalf("--json: %v %v", out, err)
	}
}

// --mark sends the points whole (an id can hold a comma), with the number that was
// shown; --unmark counts what is marked.
func TestCtlReportMark(t *testing.T) {
	m := newReportManager(t)
	s := m.run(t, "report", "--mark", "licence.service:Acme, Inc. License", "--mark", "look.addr", "--note", "seen on site", "--wave", "w1", "--yes")
	if q := m.asked(t, "/api/migration-report/marks"); q.Get("wave") != "w1" || len(q) != 1 {
		t.Fatalf("asked with %v", q)
	}
	b := m.body
	if l, _ := b["points"].([]interface{}); len(l) != 2 || l[0] != "licence.service:Acme, Inc. License" || l[1] != "look.addr" || num(b, "expect") != 3 || b["note"] != "seen on site" || b["undo"] != false {
		t.Fatalf("sent %v", b)
	}
	if !strings.Contains(s, "marked as done: 3 points on 2 machines\n") {
		t.Fatalf("said: %s", s)
	}
	// One machine needs no --yes: its name is on the command line.
	m.run(t, "report", "j1", "--mark", "all")
	if q := m.asked(t, "/api/migration-report/marks"); q.Get("job") != "j1" {
		t.Fatalf("asked with %v", q)
	}
	if l, _ := m.body["points"].([]interface{}); len(l) != 1 || l[0] != "*" || num(m.body, "expect") != 3 {
		t.Fatalf("sent %v", m.body)
	}
	if s := m.run(t, "report", "--unmark", "bitlocker", "--yes"); num(m.body, "expect") != 1 || m.body["undo"] != true || !strings.Contains(s, "open again: 3 points") {
		t.Fatalf("sent %v, said %s", m.body, s)
	}
	// Nothing to do is said, and nothing is sent.
	if s := m.run(t, "report", "--mark", "bitlocker", "--yes"); !strings.Contains(s, "nothing is open there") || len(m.calls) != 1 {
		t.Fatalf("said %s after %v", s, m.calls)
	}
}
