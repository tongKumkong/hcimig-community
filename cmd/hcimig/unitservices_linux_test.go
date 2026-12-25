package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The same with a real systemd: a service with a socket that would start it
// again and a second service that needs it. Only in a container made for it
// (HCIMIG_TEST_SYSTEMD=1, systemd as its first process).
func TestUnitsOfARealSystemd(t *testing.T) {
	if os.Getenv("HCIMIG_TEST_SYSTEMD") == "" {
		t.Skip("needs a container with systemd")
	}
	for name, text := range map[string]string{
		"hcimigtest-db.service":   "[Service]\nExecStart=/bin/sh -c 'trap \"echo closed >/run/hcimigtest-db; exit 0\" TERM; echo open >/run/hcimigtest-db; while :; do sleep 0.1; done'\n",
		"hcimigtest-db.socket":    "[Socket]\nListenStream=/run/hcimigtest-db.sock\n",
		"hcimigtest-app.service":  "[Unit]\nRequires=hcimigtest-db.service\nAfter=hcimigtest-db.service\n[Service]\nExecStart=/bin/sleep 1000\n",
		"hcimigtest-hard.service": "[Service]\nTimeoutStopSec=1\nExecStart=/bin/sh -c 'trap \"\" TERM; while :; do sleep 0.1; done'\n",
	} {
		if err := os.WriteFile(filepath.Join("/run/systemd/system", name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sys := func(args ...string) string {
		out, _ := exec.Command("systemctl", args...).CombinedOutput()
		return strings.TrimSpace(string(out))
	}
	sys("daemon-reload")
	sys("start", "hcimigtest-db.socket")
	if s := sys("start", "hcimigtest-app.service", "hcimigtest-hard.service"); s != "" {
		t.Fatal(s)
	}
	defer sys("stop", "hcimigtest-db.socket", "hcimigtest-app.service", "hcimigtest-db.service", "hcimigtest-hard.service")
	var note []string
	ctl := linuxServices{root: "/", run: runSystem, note: func(s string) { note = append(note, s) }}
	st := svcFile{filepath.Join(t.TempDir(), "stopped-services.json")}
	got, err := stopServicesFor(svcLog(), ctl, st, "job1", []string{"hcimigtest-db", "hcimigtest-hard"}, time.Minute, nil)
	if want := []string{"hcimigtest-db.socket", "hcimigtest-app.service", "hcimigtest-db.service", "hcimigtest-hard.service"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("stopped %v, %v", got, err)
	}
	if b, _ := os.ReadFile("/run/hcimigtest-db"); strings.TrimSpace(string(b)) != "closed" {
		t.Fatalf("the service had no time to close: %q", b)
	}
	if len(note) != 1 || !strings.Contains(note[0], "hcimigtest-hard.service") {
		t.Fatalf("notes %v", note)
	}
	word := startServicesBack(svcLog(), ctl, st, "job1", "the cutover did not happen")
	if word == nil || len(word.Failed) != 0 || len(word.Started) != 4 {
		t.Fatalf("%+v", word)
	}
	for _, n := range got {
		if s := sys("is-active", n); s != "active" {
			t.Errorf("%s is %s", n, s)
		}
	}
	// What must not be stopped here.
	for _, n := range []string{"dbus", "systemd-journald"} {
		if _, err := stopServicesFor(svcLog(), ctl, st, "job1", []string{n}, time.Minute, nil); err == nil {
			t.Errorf("%s was stopped", n)
		}
	}
	if r, _ := st.load(); r != nil {
		t.Fatalf("left on the record: %+v", r)
	}
}
