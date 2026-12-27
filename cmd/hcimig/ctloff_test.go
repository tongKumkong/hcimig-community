package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The new VM of a machine that is switched off when it is added is left off too, unless
// --start-if-off is given: one machine, many of a connection, and those of a list. What
// stays off is said with its number, is listed with --left-off, and is started later
// with start-vm.
func TestCtlMachinesThatAreOff(t *testing.T) {
	var sent map[string]interface{}
	var asked, job string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			asked, sent = r.URL.Path, nil
			json.NewDecoder(r.Body).Decode(&sent)
			if s, ok := sent["setup"].(map[string]interface{}); ok {
				sent = s
			}
		}
		switch {
		case r.URL.Path == "/api/nodes":
			w.Write([]byte(`{"nodes":[{"id":"n1","name":"acc2009","kind":"agent","online":true}]}`))
		case r.Method == "POST" && r.URL.Path == "/api/jobs":
			w.Write([]byte(`{"id":"j1","name":"acc2009"}`))
		case r.Method == "POST" && r.URL.Path == "/api/jobs/batch":
			w.Write([]byte(`{"id":"b1","state":"done","progress":"3 of 3 added","added":3,"left_off":2}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/apply"), strings.HasSuffix(r.URL.Path, "/preview"):
			w.Write([]byte(`{"list":"l1","connection":"vc","counts":{"add":3},"off":2,"batch":"b1"}`))
		case r.URL.Path == "/api/jobs/batch/b1":
			w.Write([]byte(`{"id":"b1","state":"done","progress":"3 of 3 added","left_off":2}`))
		case r.URL.Path == "/api/machines":
			asked = r.URL.RawQuery
			w.Write([]byte(`{"total":0,"page":1,"machines":[]}`))
		case r.URL.Path == "/api/migration-report/open":
			w.Write([]byte(`{"machines":3,"cut_over":3,"not_finished":0,"checked":2,"look":0,"pending":0,"left_off":1,"open":0,"done":0,"points":[]}`))
		case r.URL.Path == "/api/state":
			w.Write([]byte(`{"options":{"version":"` + Version + `"},"jobs":[]}`))
		case r.Method == "POST":
			w.Write([]byte(`{"ok":true}`))
		default:
			w.Write([]byte(job))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--manager", srv.URL, "--token-file", tok}
	said := func(args ...string) string {
		return stdoutOf(t, func() { ctlMain(append(append([]string{}, base...), args...)) })
	}
	// refused: what a command says that wants a --yes, which it did not get.
	refused := func(args ...string) string {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCtlSaysWhatIsWrong$")
		cmd.Env = append(os.Environ(), "HCIMIG_TEST_CTL="+strings.Join(append(append([]string{}, base...), args...), " "))
		b, err := cmd.CombinedOutput()
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatalf("%v: %v\n%s", args, err, b)
		}
		return string(b)
	}

	list := func(args ...string) []string { return append([]string{"list", "apply", "l1", "vc", "--yes"}, args...) }
	for _, x := range []struct {
		args       []string
		start, off interface{} // what is sent; nil: no set-up of its own
		says       string
	}{
		{[]string{"create", "--source", "acc2009"}, true, true, ""},
		{[]string{"create", "--source", "acc2009", "--start-if-off"}, true, false, ""},
		{[]string{"create", "--source", "acc2009", "--no-start"}, false, true, ""},
		{[]string{"batch", "vc", "--refs", "vm-1,vm-2,vm-3", "--destination", "d"}, true, true, "switched off: 2 of them. Their new VMs are left off too at the end of the cutover"},
		{[]string{"batch", "vc", "--refs", "vm-1,vm-2,vm-3", "--destination", "d", "--start-if-off"}, true, false, ""},
		{list(), nil, nil, "switched off now: 2 of those to add. Their new VMs are left off too (--start-if-off with apply starts them)"},
		{list("--limit-mbps", "50"), true, true, "Their new VMs are left off too (--start-if-off with apply starts them)"},
		{list("--start-if-off"), true, false, "switched off now: 2 of those to add. Their new VMs are started all the same at the end of the cutover (--start-if-off)"},
		{list("--no-start"), false, true, ""},
	} {
		s := said(x.args...)
		if sent["start_destination"] != x.start || sent["off_stays_off"] != x.off {
			t.Errorf("%v sent start %v, off stays off %v", x.args, sent["start_destination"], sent["off_stays_off"])
		}
		if !strings.Contains(s, x.says) || x.says == "" && strings.Contains(s, "switched off now") {
			t.Errorf("%v says:\n%s", x.args, s)
		}
	}
	if s := refused("list", "apply", "l1", "vc", "--start-if-off"); !strings.Contains(s, "are started all the same") {
		t.Errorf("the preview with --start-if-off:\n%s", s)
	}

	said("machines", "--left-off")
	if !strings.Contains(asked, "left_off=yes") {
		t.Errorf("machines --left-off asked %q", asked)
	}
	if s := said("report", "--open"); !strings.Contains(s, "3 machines: 2 checked, 0 need a look, 0 not checked yet, 0 not finished, 1 left off as before\n") {
		t.Errorf("report --open:\n%s", s)
	}

	// Before the cutover it is said, and afterwards what it is.
	job = `{"id":"j1","name":"acc2009","state":"synced","source_node":"n1","source_off":true,"source_found_off":{"at":"2026-01-02T03:04:05Z"},"source_after":"keep","vm":{"id":"1"}}`
	stderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	said("cutover", "j1", "--yes")
	os.Stderr = stderr
	w.Close()
	b := make([]byte, 64<<10)
	n, _ := r.Read(b)
	if s := string(b[:n]); !strings.Contains(s, "note: the source of acc2009 is switched off, so its new VM is left off too at the end of the cutover. To have it started then: ") || !strings.Contains(s, "; to start it later: hcimig ctl start-vm acc2009 --yes\n") || strings.Contains(s, "keeps running") {
		t.Errorf("before the cutover:\n%s", s)
	}
	job = `{"id":"j1","name":"acc2009","state":"done","check":{"state":"off","left_off":true},"old_now":{"state":"on","can_shut":true}}`
	if s := said("job", "j1"); !strings.Contains(s, "check: Migrated, left off\n") {
		t.Errorf("job:\n%s", s)
	}
	if s := refused("old-off", "j1"); !strings.Contains(s, "Its new VM is off too: start it when the machine is needed (hcimig ctl start-vm acc2009).") {
		t.Errorf("old-off:\n%s", s)
	}
	if s := refused("start-vm", "j1"); !strings.Contains(s, "start-vm acc2009 starts its new VM. Its source: it runs. To shut it down: hcimig ctl old-off acc2009 --yes. Two machines with one name and one address must not run on one network.") {
		t.Errorf("start-vm:\n%s", s)
	}
	if s := said("start-vm", "j1", "--yes"); asked != "/api/jobs/j1/start-vm" || !strings.Contains(s, "the new VM is started (see: hcimig ctl job acc2009, its line check)") {
		t.Errorf("%q: %s", asked, s)
	}

	// A new VM that does not start: ordered, under way, what was found, and nothing once it is up.
	if s := refused("see-why", "j1"); !strings.Contains(s, "see-why acc2009 switches its new VM off for some minutes and starts it from the boot image, which reads its disks and writes nothing to them.") {
		t.Errorf("see-why:\n%s", s)
	}
	if s := said("see-why", "j1", "--yes"); asked != "/api/jobs/j1/see-why" || !strings.Contains(s, "what it finds is in: hcimig ctl job acc2009") {
		t.Errorf("%q: %s", asked, s)
	}
	if said("see-why-end", "j1"); asked != "/api/jobs/j1/see-why-end" {
		t.Errorf("%q", asked)
	}
	for _, x := range []struct{ up, look, want, not string }{
		{"look", `{"state":"looks","at":"2026-01-02T03:04:05Z","detail":"hcimig reads the new VM's disks. Nothing is written to them"}`, "Nothing is written to them\n     to end it: hcimig ctl see-why-end acc2009\n", ""},
		{"look", `{"state":"back","at":"2026-01-02T03:04:05Z","detail":"the new VM gets its own disk back and is started"}`, "and is started\n", "to end it"},
		{"look", `{"state":"over","end":"looked","since":"2026-01-02T03:04:05Z","found":[{"code":"update","text":"Windows had an update to finish at this start","do":"open the new VM's console"}],"log":"a\n1\n2\n3\n4\n5\n6\n7\n8\n9\nz\n","log_from":"Setup.log"}`,
			"  Windows had an update to finish at this start\n       what to do: open the new VM's console\n     the last lines of Setup.log:\n       1\n       2\n", " a\n"},
		{"look", `{"state":"over","end":"silent","why":"the new VM did not report from the boot image within 15 min","detail":"the new VM has its own disk back and was started"}`,
			"why the new VM does not start: hcimig could not look: the new VM did not report from the boot image within 15 min; the new VM has its own disk back and was started\n", ""},
		{"checked", `{"state":"over","end":"looked","found":[{"text":"Windows had an update to finish at this start"}]}`, "", "an update to finish"},
	} {
		job = `{"id":"j1","name":"acc2009","state":"done","check":{"state":"look","rows":[{"key":"up","state":"` + x.up + `","text":"t"}]},"no_start":` + strings.ReplaceAll(x.look, "\n", `\n`) + `}`
		if s := said("job", "j1"); !strings.Contains(s, x.want) || x.not != "" && strings.Contains(s, x.not) {
			t.Errorf("%s\nsays:\n%s", x.look, s)
		}
	}
}
