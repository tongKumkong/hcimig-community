package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// ctl trail prints a long trail from its first event, page by page: the
// start of a job is never left out.
func TestCtlTrailFromTheStart(t *testing.T) {
	base := time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC)
	var evs []trace.Event
	for i := 0; i < 7; i++ {
		evs = append(evs, trace.Event{RT: base.Add(time.Duration(i) * time.Second), T: base, Seq: uint64(i + 1), Level: "info", Msg: "event-" + string(rune('a'+i))})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/jobs/j1/trail" {
			http.NotFound(w, r)
			return
		}
		// As the manager: without since the newest page; with since the
		// first page after it. Pages of 3 here.
		var out []trace.Event
		more := false
		if s := r.URL.Query().Get("since"); s == "" {
			out, more = evs[len(evs)-3:], true
		} else {
			at, _ := time.Parse(time.RFC3339Nano, s)
			for _, e := range evs {
				if e.RT.After(at) {
					if len(out) == 3 {
						more = true
						break
					}
					out = append(out, e)
				}
			}
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"events": out, "more": more})
	}))
	defer srv.Close()
	c := &ctl{base: srv.URL, hc: srv.Client()}
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	oldErr := os.Stderr
	os.Stderr, _ = os.Open(os.DevNull)
	c.trail("j1", "info", "", false)
	w.Close()
	os.Stdout, os.Stderr = old, oldErr
	b, _ := io.ReadAll(r)
	for i := 0; i < 7; i++ {
		if !strings.Contains(string(b), "event-"+string(rune('a'+i))) {
			t.Fatalf("event %d missing from:\n%s", i, b)
		}
	}
}

func TestCtlJobHelpers(t *testing.T) {
	ps := []interface{}{
		map[string]interface{}{"ok": true, "seconds": 120.0, "changed": 1.0, "compared": 2.0},
		map[string]interface{}{"seconds": 0.0, "compared": 0.0}, // running
	}
	if p := lastFinishedPass(ps); p == nil || p["compared"] != 2.0 {
		t.Fatalf("last finished pass: %v", p)
	}
	if lastFinishedPass(ps[1:]) != nil {
		t.Fatal("a running pass is not a finished one")
	}
	utc := time.UTC
	got := logLineLocal("12-03 02:26:09 job created", utc, "2026-12-03T02:26:09Z")
	want := time.Date(2026, 12, 3, 2, 26, 9, 0, utc).Local().Format("2006-01-02 15:04:05") + " job created"
	if got != want {
		t.Fatalf("log line: %q, want %q", got, want)
	}
	// Past the new year: the next year.
	got = logLineLocal("01-02 00:00:01 later", utc, "2026-12-30T10:00:00Z")
	if !strings.HasPrefix(got, time.Date(2027, 1, 2, 0, 0, 1, 0, utc).Local().Format("2006")) {
		t.Fatalf("new year: %q", got)
	}
	if logLineLocal("not a dated line", utc, "2026-12-03T02:26:09Z") != "not a dated line" {
		t.Fatal("other lines are printed as they are")
	}
}

func TestCtlLogLineWithZone(t *testing.T) {
	got := logLineLocal("2026-12-03 09:26:09 +07:00 job created", time.UTC, "2026-12-03T02:26:09Z")
	want := time.Date(2026, 12, 3, 2, 26, 9, 0, time.UTC).Local().Format("2006-01-02 15:04:05") + " job created"
	if got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}
