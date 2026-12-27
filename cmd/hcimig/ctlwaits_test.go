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

// The lab, 2026-12-25: "cutover started" was printed for a cutover that only
// waited, jobs showed nothing of it, and stop did not say what it took back.
func TestCtlSaysThatACutoverWaitsAndWhatStopTookBack(t *testing.T) {
	const waits = `"cutover_waits":"the new VM still reads its new disks through","cutover_ordered":"2026-01-02T03:04:05Z"`
	job := `{"id":"j1","name":"db01","state":"synced","detail":"the copy before",` + waits + `}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/jobs/j1/cutover":
			w.Write([]byte(`{"ok":true,` + waits + `,"until":"2026-01-02T06:04:05Z"}`))
		case "POST /api/jobs/j1/stop":
			job = `{"id":"j1","name":"db01","state":"synced","detail":"in sync"}`
			w.Write([]byte(`{"ok":true,"took_back":["cutover"],"said":"the cutover ordered at 03:04 UTC is taken back"}`))
		case "POST /api/machines/act":
			w.Write([]byte(`{"done":[{"id":"j1","name":"db01","note":"the cutover ordered at 03:04 UTC is taken back"},{"id":"j2","name":"web01","note":"unchanged"}],"refused":[]}`))
		case "GET /api/jobs/j3":
			w.Write([]byte(`{"id":"j3","name":"db02","state":"synced"}`))
		case "POST /api/jobs/j3/cutover":
			w.Write([]byte(`{"ok":true,"cutover_waits":"db01, which stands in for db02, is being cut over","cutover_waits_for":{"job":"j1","name":"db01"}}`))
		case "POST /api/jobs/j3/sync", "POST /api/jobs/j3/verify":
			w.Write([]byte(`{"ok":true,"copy_waits":"the source is not reporting in"}`))
		case "POST /api/app-groups/shop/cutover":
			w.Write([]byte(`{"cutover_waits":"db01, which stands in for db02, is being cut over","until":"2026-01-02T06:04:05Z"}`))
		case "GET /api/jobs/j1":
			w.Write([]byte(job))
		case "GET /api/machines":
			w.Write([]byte(`{"total":1,"machines":[{"kind":"job","status":"synced",` + job[1:] + `]}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	says := func(args ...string) string {
		t.Helper()
		stdout := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...))
		os.Stdout = stdout
		w.Close()
		b, _ := io.ReadAll(r)
		return string(b)
	}
	for _, c := range []struct {
		args []string
		want []string
		not  string
	}{
		{[]string{"cutover", "j1", "--yes"}, []string{"ordered: the cutover of db01 has not begun. It waits: the new VM still reads its new disks through. It starts by itself as soon as that is over, until ", "hcimig ctl stop db01 takes it back"}, "cutover started"},
		{[]string{"cutover", "j3", "--yes"}, []string{"It waits: db01, which stands in for db02, is being cut over. It starts by itself as soon as that is over\n", `act settings --ids j3 --arg '{"pair_wait":false}' --yes does not wait`}, "cutover started"},
		{[]string{"sync", "j3"}, []string{"the copy is ordered and has not begun. It waits: the source is not reporting in. It starts by itself when that is over\n", "hcimig ctl stop j3 takes it back"}, "starts now"},
		{[]string{"verify", "j3"}, []string{"the copy is ordered and has not begun. It waits: the source is not reporting in. It starts by itself when that is over\n"}, "started"},
		{[]string{"app-group", "cutover", "shop", "--yes"}, []string{"the cutover of application group shop has not begun. It waits: db01, which stands in for db02, is being cut over. It starts by itself as soon as that is over, until ", "app-group cutover shop --at-once --yes"}, "started: final copies"},
		{[]string{"jobs"}, []string{"CUTOVER WAITS (ordered at "}, ""},
		{[]string{"act", "stop", "--ids", "j1,j2", "--yes"}, []string{"stop: done on 2, refused on 0", "db01 j1", "is taken back", "nothing to stop on 1 of them"}, "unchanged"},
		{[]string{"stop", "j1"}, []string{"the cutover ordered at ", " is taken back\n", "\ndb01: in sync"}, ""},
	} {
		got := says(c.args...)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("ctl %s does not say %q:\n%s", strings.Join(c.args, " "), w, got)
			}
		}
		if c.not != "" && strings.Contains(got, c.not) {
			t.Errorf("ctl %s says %q:\n%s", strings.Join(c.args, " "), c.not, got)
		}
	}
}

// While a copy waits, for its turn or for a machine that is away, the state is the one from before
// it: "sync" and then "wait --state synced" is not over at once, and "failed" is no end.
func TestCtlWaitsForACopyThatWaits(t *testing.T) {
	for _, c := range []struct {
		state, waits, want string
		there, failed      bool
	}{
		{"synced", "", "synced", true, false},
		{"done", "", "synced", true, false},
		{"syncing", "", "synced", false, false},
		{"failed", "", "synced", false, true},
		{"failed", "", "failed", true, true},
		{"synced", "queued_at", "synced", false, false},
		{"synced", "source_wait", "synced", false, false},
		{"failed", "collector_wait", "synced", false, false},
		{"failed", "reader_wait", "synced", false, false},
	} {
		j := map[string]interface{}{"state": c.state}
		if c.waits != "" {
			j[c.waits] = "2026-01-02T03:04:05Z"
		}
		if there, failed := isThere(j, c.want); there != c.there || failed != c.failed {
			t.Errorf("%s, %s set, waits for %s: there %v, failed %v", c.state, c.waits, c.want, there, failed)
		}
	}
}

// A copy that the manager paused to make room did not fail, and its line does not say so.
func TestCtlDoesNotCallAPauseAFailure(t *testing.T) {
	const paused = "paused by the manager: with 2 copies at once host esx1 delivered 13 MB/s in total (62 MB/s with 1)"
	got := inLineWords(map[string]interface{}{"queue_pos": 1.0, "queue_len": 1.0, "queue_for": "host esx1", "detail": paused})
	if want := "waits its turn at host esx1: place 1 of 1 in its line; the copy before it was " + paused; got != want {
		t.Errorf("says %q, want %q", got, want)
	}
}

// A copy that waits its turn says so also where the copy before it failed. The lab, 2026-12-27: "ctl
// jobs" showed "queued" and beside it only what the last copy had ended with.
func TestCtlSaysThePlaceInTheLineBesideTheLastFailure(t *testing.T) {
	const failed = "cannot reach the destination VM at 192.0.2.7:7443 and no relay is allowed for this job"
	job := func(more string) string {
		return `{"id":"j1","name":"db01","state":"failed","failed_step":"connect","detail":"` + failed + `"` + more + `}`
	}
	now := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/jobs/j1":
			w.Write([]byte(job(now)))
		case "/api/machines":
			w.Write([]byte(`{"total":1,"machines":[{"kind":"job","status":"queued",` + job(now)[1:] + `]}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	says := func(args ...string) string {
		return stdoutOf(t, func() { ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...)) })
	}
	for _, c := range []struct{ more, jobs, one string }{
		{`,"queued_at":"2026-01-02T03:04:05Z","queue_pos":2,"queue_len":3,"queue_for":"host esx1"`,
			"waits its turn at host esx1: place 2 of 3 in its line; the copy before it failed: " + failed, "the copy before it stopped at: connect"},
		{"", "queued       manual     " + failed, "   stopped at: connect"},
	} {
		now = c.more
		if got := says("jobs"); !strings.Contains(got, c.jobs) {
			t.Errorf("jobs says\n%swants %q", got, c.jobs)
		}
		if got := says("job", "j1"); !strings.Contains(got, c.one) {
			t.Errorf("job says\n%swants %q", got, c.one)
		}
	}
}

// A running copy whose source does not reach the new VM: "ctl jobs" and "ctl job" say so, not what
// the copy before it did ("last copy: 0.0 GiB changed of 0.0 GiB compared").
func TestCtlSaysThatALineIsDown(t *testing.T) {
	const line = "the source has not reached 192.0.2.7:7443, where its data goes, since 11:21 UTC; it tries again by itself (attempt 5 of 20 at 11:26 UTC)"
	const job = `"id":"j1","name":"db01","state":"syncing","passes":[{"ok":false,"seconds":4,"error":"x","compared":0,"changed":0},{"ok":false,"seconds":0}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/jobs/j1":
			w.Write([]byte(`{` + job + `,"heard":{"text":"` + line + `","line_down":"2026-01-02T11:21:00Z","line_to":"192.0.2.7:7443"}}`))
		case "/api/machines":
			w.Write([]byte(`{"total":1,"machines":[{"kind":"job","status":"copying","detail":"` + line + `",` + job + `}]}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"jobs"}, {"job", "j1"}} {
		got := stdoutOf(t, func() { ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...)) })
		if !strings.Contains(got, "the source has not reached 192.0.2.7:7443, where its data goes, since ") || strings.Contains(got, "last copy:") {
			t.Errorf("%v says\n%s", args, got)
		}
	}
}

// A copy that runs: how far it is and how long it still takes, in the list and for one machine. Not
// nothing, and not what a copy that broke off had compared (lab, 2026-12-27).
func TestCtlJobsSaysHowFarACopyIs(t *testing.T) {
	const job = `"id":"j1","name":"db01","state":"syncing","left_s":6000,"passes":[{"ok":false,"seconds":40,"error":"x","compared":7000000000,"changed":200000000},{"ok":false,"seconds":0}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/jobs/j1":
			w.Write([]byte(`{` + job + `,"progress":{"phase":"syncing","total_done":36,"total_size":100}}`))
		case "/api/machines":
			w.Write([]byte(`{"total":2,"machines":[{"kind":"job","status":"copying-first","phase":"syncing","percent":36,` + job + `},
				{"kind":"job","status":"synced","id":"j2","name":"db02","state":"synced","last_pass":"2026-01-02T03:04:05Z"}]}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"jobs"}, {"job", "j1"}} {
		got := stdoutOf(t, func() { ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...)) })
		if !strings.Contains(got, "manual     syncing 36 %, about 1 h 40 min left") || strings.Contains(got, "last copy:") || args[0] == "jobs" && !strings.Contains(got, "manual     last copy began "+localWhen("2026-01-02T03:04:05Z")) {
			t.Errorf("%v says\n%s", args, got)
		}
	}
}
