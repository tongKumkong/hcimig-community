package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Before a cutover ctl says what the console's dialog says of the programs on the source:
// what somebody started by hand there is not on the new VM.
func TestCtlCutoverSaysWhatTheCheckSays(t *testing.T) {
	ordered := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/jobs/j1":
			w.Write([]byte(`{"id":"j1","name":"web01","state":"synced","source_after":"keep","start_destination":true,"see_to":"tape drive LTO-7"}`))
		case "/api/jobs/j1/cutover-check":
			w.Write([]byte(`{"job":"j1","can":true,"roles":[{"kind":"by-hand","note":"this works now but does not come back by itself after a restart: route to 198.51.100.0/24"},` +
				`{"kind":"attached","name":"tape","note":"the tape drive LTO-7 does not come along. Before the cutover, move its backup job to a machine that keeps the drive"},{"kind":"database"}],"start_by_hand":{"services":["Tomcat9","HotelLink"]},"scheduled":{"names":["night audit"],"n":1}}`))
		case "/api/jobs/j1/cutover":
			ordered = true
			w.Write([]byte(`{}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = w
	ctlMain([]string{"--manager", srv.URL, "--token-file", tok, "--json", "cutover", "j1", "--yes"})
	os.Stderr = was
	w.Close()
	b, _ := io.ReadAll(r)
	said := string(b)
	if !ordered || strings.Count(said, "LTO-7") != 1 || !strings.Contains(said, "note: web01: the tape drive LTO-7 does not come along. Before the cutover, move its backup job to") ||
		!strings.Contains(said, "note: web01: this works now but does not come back by itself after a restart: route to 198.51.100.0/24\n") ||
		!strings.Contains(said, `note: web01: the new VM also starts these services, which run on the source and are set to start by hand: Tomcat9, HotelLink (change: hcimig ctl act settings --ids j1 --arg '{"start_by_hand":false}' --yes)`) ||
		!strings.Contains(said, "note: the scheduled jobs of web01 then run on both (night audit): switch them off on one of the two\n") {
		t.Errorf("ordered %v, said\n%s", ordered, said)
	}
	off := map[string]interface{}{"job": "j1", "start_by_hand": map[string]interface{}{"services": []interface{}{"Tomcat9"}, "off": true}}
	if got := strings.Join(checkNotes("web01", off), "\n"); !strings.Contains(got, "the new VM does not start these services, which run on the source and are set to start by hand: Tomcat9") || !strings.Contains(got, `{"start_by_hand":true}`) {
		t.Errorf("switched off: %s", got)
	}
	added := map[string]interface{}{"disks_added": []interface{}{map[string]interface{}{"name": "Hard disk 3", "bytes": float64(500 << 30), "added_later": true}}}
	if got := strings.Join(checkNotes("web01", added), "\n"); !strings.HasPrefix(got, "note: web01: not copied: Hard disk 3 (500.0 GiB), added to the source after this machine was set up. To have it copied,") {
		t.Errorf("a disk that was added later: %s", got)
	}
}

// What a person can still act on is said when the cutover is typed without --yes, not after
// it was ordered: that the new VM runs an older boot image, or is left off, or that it is one of
// a group (the lab, 27 December: "restart it before the cutover" came with the cutover).
func TestCtlSaysItsNotesBeforeTheConfirmation(t *testing.T) {
	if at := os.Getenv("HCIMIG_TEST_CUTOVER"); at != "" {
		p := strings.SplitN(at, "|", 3)
		ctlMain([]string{"--manager", p[0], "--token-file", p[1], "cutover", p[2]})
		return // not reached: it ends the program
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			t.Errorf("ordered: %s", r.URL.Path)
		case r.URL.Path == "/api/jobs/j1":
			w.Write([]byte(`{"id":"j1","name":"web01","state":"synced","destination":"manual","source_after":"shutdown","vm_older":"2026.12.25.0823","app_group":"erp","source_found_off":{"at":"2026-12-27T01:00:00Z"}}`))
			return
		case r.URL.Path == "/api/jobs/j2":
			w.Write([]byte(`{"id":"j2","name":"web02","state":"synced","destination":"hci1","source_after":"shutdown","vm_older":"2026.12.25.0823"}`))
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for job, want := range map[string][]string{
		"j1": {"adapts the copied system. To use the manager's own, start it from a new download of its boot image before the cutover (", "web01 is in application group erp", "the source of web01 is switched off, so its new VM is left off too at the end of the cutover. To have it started then: hcimig ctl act settings --ids j1 --arg '{\"start_destination\":true}' --yes"},
		"j2": {"To use the manager's own, restart it before the cutover: hcimig ctl reimage web02 ("},
	} {
		c := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		c.Env = append(os.Environ(), "HCIMIG_TEST_CUTOVER="+srv.URL+"|"+tok+"|"+job)
		b, err := c.CombinedOutput()
		said := string(b)
		if err == nil || !strings.HasSuffix(strings.TrimSpace(said), "changes production: repeat with --yes to confirm") {
			t.Errorf("%s: %v\n%s", job, err, said)
		}
		for _, w := range want {
			if strings.Count(said, w) != 1 {
				t.Errorf("%s does not say once: %s\n%s", job, w, said)
			}
		}
	}
}
