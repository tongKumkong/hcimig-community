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
		{[]string{"jobs"}, []string{"CUTOVER WAITS (ordered at "}, ""},
		{[]string{"act", "stop", "--ids", "j1,j2", "--yes"}, []string{"stop: done on 2, refused on 0", "db01 j1", "is taken back", "nothing to stop on 1 of them"}, "unchanged"},
		{[]string{"stop", "j1"}, []string{"the cutover ordered at ", " is taken back\n", "db01 is synced: in sync"}, ""},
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
