package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/manager"
)

// fakeInstallManager answers /api/node/install: "wait" says seen after
// seenAfter asks (never when < 0); mode "down" answers 502 to everything
// after begin, "hang" holds every answer until the test ends.
type fakeInstallManager struct {
	mu        sync.Mutex
	seenAfter int
	waits     int
	mode      string
	got       []manager.InstallReport
	release   chan struct{}
}

func (f *fakeInstallManager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/node/install" || r.Header.Get("X-Hcimig-Node") != "n1:s1" {
		http.Error(w, `{"error":"no"}`, 401)
		return
	}
	var in manager.InstallReport
	json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	f.got = append(f.got, in)
	mode := f.mode
	f.mu.Unlock()
	if mode == "hang" {
		<-f.release
		return
	}
	if mode == "refused" && in.Phase != "begin" {
		http.Error(w, `{"error":"unknown node: enroll again"}`, 401)
		return
	}
	if mode == "down" && in.Phase != "begin" {
		http.Error(w, `{"error":"bad gateway"}`, 502)
		return
	}
	switch in.Phase {
	case "wait":
		f.mu.Lock()
		f.waits++
		seen := f.seenAfter >= 0 && f.waits > f.seenAfter
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]interface{}{"seen": seen, "after_seconds": 7})
	default:
		w.Write([]byte(`{"ok":true}`))
	}
}

func (f *fakeInstallManager) phases() (out []string, done *manager.InstallReport) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.got {
		if len(out) == 0 || out[len(out)-1] != f.got[i].Phase {
			out = append(out, f.got[i].Phase)
		}
		if f.got[i].Phase == "done" {
			done = &f.got[i]
		}
	}
	return out, done
}

func installTest(t *testing.T, fm *fakeInstallManager, install func() error) (installOutcome, string, *manager.InstallReport, []string) {
	t.Helper()
	oldPoll, oldSlow, oldMax, oldTO := installWaitPoll, installWaitSlow, installWaitMax, installReportTO
	installWaitPoll, installWaitSlow, installWaitMax, installReportTO = 5*time.Millisecond, 60*time.Millisecond, 400*time.Millisecond, 300*time.Millisecond
	defer func() {
		installWaitPoll, installWaitSlow, installWaitMax, installReportTO = oldPoll, oldSlow, oldMax, oldTO
	}()
	fm.release = make(chan struct{})
	srv := httptest.NewServer(fm)
	defer srv.Close()
	defer close(fm.release)
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
	var out bytes.Buffer
	evidence := 0
	f := &installFlow{c: c, how: "systemd", program: "/usr/local/sbin/hcimig", install: install, out: &out,
		evidence: func(string) string { evidence++; return "status: failed\n" },
		env:      func() map[string]string { return map[string]string{"os_id": "rocky"} }}
	o := f.run()
	ph, done := fm.phases()
	if o.State == "installed" && evidence != 0 {
		t.Errorf("evidence gathered for a good install")
	}
	return o, out.String(), done, ph
}

func TestInstallSeenQuickly(t *testing.T) {
	fm := &fakeInstallManager{seenAfter: 0}
	o, out, done, ph := installTest(t, fm, func() error { return nil })
	if o.State != "installed" || o.Seconds != 7 || out != "" {
		t.Fatalf("outcome %+v, printed %q", o, out)
	}
	if strings.Join(ph, ",") != "begin,wait,done" || done.Outcome != "installed" || done.Env["os_id"] != "rocky" || done.Evidence != "" || done.How != "systemd" {
		t.Fatalf("phases %v, done %+v", ph, done)
	}
}

// Late (longer than usual): one "still waiting" line, then installed.
func TestInstallSeenLate(t *testing.T) {
	fm := &fakeInstallManager{seenAfter: 25}
	o, out, done, _ := installTest(t, fm, func() error { return nil })
	if o.State != "installed" || done == nil || done.Outcome != "installed" {
		t.Fatalf("outcome %+v", o)
	}
	if strings.Count(out, "still waiting for the service to reach the manager") != 1 {
		t.Fatalf("printed %q", out)
	}
}

// Never seen while the manager answers: not installed, evidence sent.
func TestInstallNeverSeen(t *testing.T) {
	fm := &fakeInstallManager{seenAfter: -1}
	o, _, done, _ := installTest(t, fm, func() error { return nil })
	if o.State != "not-seen" || done == nil || done.Outcome != "not-seen" || !strings.Contains(done.Evidence, "status: failed") || !strings.Contains(done.Reason, "did not register") {
		t.Fatalf("outcome %+v, done %+v", o, done)
	}
}

// Windows: the task did not start at once. The installer still waits for
// the manager (the task may start late) and never runs the agent itself.
func TestInstallTaskNotStartedThenSeen(t *testing.T) {
	fm := &fakeInstallManager{seenAfter: 3}
	o, _, _, _ := installTest(t, fm, func() error { return errTaskNotStarted })
	if o.State != "installed" {
		t.Fatalf("outcome %+v", o)
	}
	fm = &fakeInstallManager{seenAfter: -1}
	o, _, done, _ := installTest(t, fm, func() error { return errTaskNotStarted })
	if o.State != "not-seen" || !strings.Contains(done.Reason, "startup task") {
		t.Fatalf("outcome %+v", o)
	}
}

// The manager unreachable during the wait: "unconfirmed", never failed;
// the run ends although the reports fail.
func TestInstallManagerUnreachable(t *testing.T) {
	fm := &fakeInstallManager{seenAfter: 0, mode: "down"}
	o, _, _, _ := installTest(t, fm, func() error { return nil })
	if o.State != "unconfirmed" || !strings.Contains(o.Reason, "could not be asked") {
		t.Fatalf("outcome %+v", o)
	}
}

// The manager refuses the installer's identity (another enrolment of the
// machine replaced it; the lab, CentOS 6, 2026-12-05: the installer asked
// for its whole ten minutes): the wait ends after three refusals.
func TestInstallIdentityReplaced(t *testing.T) {
	fm := &fakeInstallManager{seenAfter: -1, mode: "refused"}
	t0 := time.Now()
	o, _, _, _ := installTest(t, fm, func() error { return nil })
	if o.State != "unconfirmed" || !strings.Contains(o.Reason, "no longer accepts this install's identity") {
		t.Fatalf("outcome %+v", o)
	}
	fm.mu.Lock()
	waits := 0
	for _, g := range fm.got {
		if g.Phase == "wait" {
			waits++
		}
	}
	fm.mu.Unlock()
	if waits != 3 || time.Since(t0) > 300*time.Millisecond {
		t.Errorf("%d wait(s) in %s, want 3 and no wait for the whole limit", waits, time.Since(t0))
	}
}

// A manager that holds every answer: each report is bounded, the run ends.
func TestInstallManagerHangs(t *testing.T) {
	fm := &fakeInstallManager{seenAfter: 0, mode: "hang"}
	t0 := time.Now()
	o, _, _, _ := installTest(t, fm, func() error { return nil })
	if o.State != "unconfirmed" || time.Since(t0) > 10*time.Second {
		t.Fatalf("outcome %+v after %s", o, time.Since(t0))
	}
}

// The service could not be installed: failed, no wait, the reason sent.
func TestInstallFailedNoWait(t *testing.T) {
	fm := &fakeInstallManager{seenAfter: 0}
	o, _, done, ph := installTest(t, fm, func() error { return errors.New("systemctl enable hcimig-agent: exit status 1") })
	if o.State != "failed" || strings.Contains(strings.Join(ph, ","), "wait") || done == nil || !strings.Contains(done.Reason, "systemctl enable") || done.Evidence == "" {
		t.Fatalf("outcome %+v, phases %v, done %+v", o, ph, done)
	}
}

func TestCapTextKeepsTheEnd(t *testing.T) {
	s := strings.Repeat("old line\n", 2000) + "the last line\n"
	c := capText(s, 1000)
	if len(c) > 1010 || !strings.HasSuffix(c, "the last line\n") || !strings.HasPrefix(c, "...\n") {
		t.Fatalf("%d %q", len(c), c[:40])
	}
}

// The installer's last words: a way back that runs as it stands in
// PowerShell, and whether the window may be closed.
func TestInstallersLastWords(t *testing.T) {
	const win = `C:\Program Files\hcimig\hcimig.exe`
	for _, c := range []struct {
		state, goos string
		exit        int
		has, not    string
	}{
		{"installed", "windows", 0, "It starts at boot. This window can be closed.\nTo remove it, in PowerShell as Administrator: & 'C:\\Program Files\\hcimig\\hcimig.exe' agent --uninstall\n", ""},
		{"unconfirmed", "windows", 0, "This window can be closed.\nTo remove it, in PowerShell as Administrator: & 'C:", ""},
		{"not-reached", "windows", 1, "(Task Scheduler, task " + serviceName + "), then run the install command again.\nTo remove it, in PowerShell as Administrator: & 'C:", "can be closed"},
		{"failed", "windows", -1, "it stops when the terminal closes", "can be closed"},
		{"installed", "linux", 0, "This window can be closed.\nTo remove it: /usr/local/sbin/hcimig agent --uninstall\n", ""},
	} {
		program := win
		if c.goos == "linux" {
			program = "/usr/local/sbin/hcimig"
		}
		text, exit := installText(installOutcome{State: c.state, Reason: "no answer", Seconds: 4}, program, c.goos)
		if exit != c.exit || !strings.Contains(text, c.has) || c.not != "" && strings.Contains(text, c.not) {
			t.Errorf("%s on %s: exit %d, %q", c.state, c.goos, exit, text)
		}
	}
}
