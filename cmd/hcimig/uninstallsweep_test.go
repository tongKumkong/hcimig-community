package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

// spoolAt makes a log spool with the files an agent writes into it.
func spoolAt(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"events.jsonl", "state.json", "agent.log"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// L3 (G6 on release 141): the service's spool under /tmp/hcimig and the
// install run's under /root/.cache/hcimig. A removal (at a cutover, or by
// hand) takes both, and their folders, and says so; a folder with a file
// hcimig did not write is kept and named with why.
func TestUninstallTakesEverySpoolOfThisMachine(t *testing.T) {
	root := t.TempDir()
	tmpH := filepath.Join(root, "tmp", "hcimig")
	cacheH := filepath.Join(root, "root", ".cache", "hcimig")
	userH := filepath.Join(root, "home", "noi", ".cache", "hcimig")
	svcSpool := spoolAt(t, filepath.Join(tmpH, "log-spool-b012b5aa838a"))
	installSpool := spoolAt(t, filepath.Join(cacheH, "log-spool-0123456789ab"))
	sudoSpool := spoolAt(t, filepath.Join(userH, "log-spool-aaaaaaaaaaaa"))
	foreign := filepath.Join(userH, "notes.txt")
	os.WriteFile(foreign, []byte("mine"), 0o600)
	prog := filepath.Join(root, "usr", "local", "sbin", "hcimig")
	os.MkdirAll(filepath.Dir(prog), 0o700)
	os.WriteFile(prog, []byte("x"), 0o700)

	defer func(f func(bool) ([]string, []string)) { serviceRemover = f }(serviceRemover)
	serviceRemover = func(bool) ([]string, []string) { return nil, nil }
	af := &inventory.AgentFiles{OS: "linux", Program: prog, Spool: svcSpool, Dirs: []string{tmpH}, InGuest: true}
	u := &uninstaller{files: af, removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent", sweep: []string{tmpH, cacheH, userH}}
	res := u.run()
	for _, p := range []string{svcSpool, installSpool, sudoSpool, tmpH, cacheH} {
		if exists(p) {
			t.Errorf("still there: %s", p)
		}
	}
	if !exists(foreign) || !exists(userH) {
		t.Fatal("a file hcimig did not write, or its folder, was removed")
	}
	left := strings.Join(res.Left, "\n")
	if res.State != "partial" || !strings.Contains(left, userH+": not empty, kept (notes.txt)") {
		t.Fatalf("state %s, left:\n%s", res.State, left)
	}
	if line := resultLine(res); !strings.HasPrefix(line, "result: partial (") || !strings.Contains(line, "1 LEFT") {
		t.Fatalf("result line: %q", line)
	}
	os.Remove(foreign)
	if line := resultLine(&manager.UninstallResult{State: "removed", Removed: []string{"a", "b"}}); line != "result: removed (2 removed, nothing of hcimig's left)" {
		t.Fatalf("result line: %q", line)
	}
}

// A removal by hand stops the agent the service runs before it takes the
// spools: that agent's last lines, written as it ends, must not make its
// spool's folder again (the lab: "interrupted (terminated), cleaning up"
// in /tmp/hcimig/log-spool-* after "result: removed").
func TestUninstallStopsTheServiceBeforeTheSpools(t *testing.T) {
	root := t.TempDir()
	tmpH := filepath.Join(root, "tmp", "hcimig")
	svcSpool := spoolAt(t, filepath.Join(tmpH, "log-spool-b012b5aa838a"))
	prog := filepath.Join(root, "hcimig")
	os.WriteFile(prog, []byte("x"), 0o700)
	defer func(f func(bool) ([]string, []string)) { serviceRemover = f }(serviceRemover)
	serviceRemover = func(bool) ([]string, []string) {
		// The service's agent, stopped: it writes its last line as it ends.
		os.MkdirAll(svcSpool, 0o700)
		os.WriteFile(filepath.Join(svcSpool, "agent.log"), []byte("interrupted (terminated), cleaning up\n"), 0o600)
		return []string{"service hcimig-agent (stopped)"}, nil
	}
	af := &inventory.AgentFiles{OS: "linux", Program: prog, Dirs: []string{tmpH}, InGuest: true}
	u := &uninstaller{files: af, removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent", byHand: true, extraSpools: []string{svcSpool}}
	res := u.run()
	if exists(svcSpool) || exists(tmpH) || res.State != "removed" {
		t.Fatalf("state %s; spool there %v; left %v", res.State, exists(svcSpool), res.Left)
	}
}

// The process's own readable log, closed for good with its spool, does not
// make the folder again with a line that was on its way.
func TestShutLogDoesNotComeBack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hcimig", "log-spool-x")
	r := &trace.RotFile{Path: filepath.Join(dir, "agent.log"), MaxBytes: 1 << 20, Keep: 2}
	if _, err := r.Write([]byte("before\n")); err != nil {
		t.Fatal(err)
	}
	r.Shut()
	os.RemoveAll(filepath.Dir(dir))
	if _, err := r.Write([]byte("after\n")); err == nil {
		t.Fatal("a write after Shut went through")
	}
	if exists(dir) {
		t.Fatal("the folder came back")
	}
}

// The install run keeps a log in the folders of whoever ran it. It goes with the
// run when the service has reached the manager, and its folder when nothing else
// is in it; until then the person is told where it lies. (W1, 2026-12-25: it was
// still in C:\Users\hcimig\AppData\Local\hcimig on a source after its cutover.)
func TestInstallRunTakesItsOwnLogAway(t *testing.T) {
	old := trace.Default()
	defer trace.SetDefault(old)
	home := filepath.Join(t.TempDir(), "home", "noi", ".cache")
	mine := filepath.Join(home, "hcimig", "log-spool-0123456789ab")
	said := func() (n int) {
		for _, e := range tl().Recent(100) {
			if e.Step == "log.file" || strings.Contains(e.Msg, "keeps a readable log") {
				n++
			}
		}
		return n
	}
	startTrace("source", "src-1", &logOptions{spoolMB: 64, passing: true}, mine)
	tl().Event(trace.Info, "test.line", "a line of the install run", nil)
	tl().SyncFiles(2 * time.Second)
	if !exists(filepath.Join(mine, "agent.log")) {
		t.Fatal("the install run has no log while it runs")
	}
	if said() != 0 {
		t.Fatal("the install run sent the person to a log that goes with it")
	}
	if sayLog(); said() != 1 {
		t.Fatal("asked to, it does not name its log")
	}
	if d := installLog(&logOptions{}); d != mine {
		t.Fatalf("the install run's own log: %q, not %q", d, mine)
	}
	if d := installLog(&logOptions{spoolDir: mine}); d != "" {
		t.Fatalf("a folder that was chosen for the service too would be removed: %q", d)
	}
	other := spoolAt(t, filepath.Join(home, "hcimig", "log-spool-ffffffffffff"))
	dropInstallLog(installLog(&logOptions{}))
	if exists(mine) || !exists(other) {
		t.Fatalf("own log there: %v, another run's log there: %v", exists(mine), exists(other))
	}
	os.RemoveAll(other)
	startTrace("source", "src-1", &logOptions{spoolMB: 64, passing: true}, mine)
	dropInstallLog(installLog(&logOptions{}))
	if exists(filepath.Join(home, "hcimig")) || !exists(home) {
		t.Fatal("the empty hcimig folder stayed, or more than it went")
	}
	dropInstallLog("") // nothing of its own: nothing happens

	startTrace("source", "src-1", &logOptions{spoolMB: 64}, mine)
	if said() != 1 {
		t.Fatal("a run that stays does not name its log")
	}
	tl().CloseSpool() // Windows deletes no file that is open
}

// A folder for the log that cannot be used is said by an agent that stays, not by
// an install run: with sudo on Ubuntu 18.04 it is the person's, and all is well.
func TestInstallRunSaysNothingOfALogItCannotKeep(t *testing.T) {
	old, stderr := trace.Default(), os.Stderr
	defer func() { trace.SetDefault(old); os.Stderr = stderr }()
	dir := t.TempDir()
	taken := filepath.Join(dir, "log-spool-0123456789ab") // a file where the folder should be
	if err := os.WriteFile(taken, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, passing := range []bool{true, false} {
		f, err := os.Create(filepath.Join(dir, "said"))
		if err != nil {
			t.Fatal(err)
		}
		os.Stderr = f
		startTrace("source", "src-1", &logOptions{spoolMB: 64, passing: passing}, taken)
		os.Stderr = stderr
		f.Close()
		b, _ := os.ReadFile(filepath.Join(dir, "said"))
		if said := strings.Contains(string(b), "cannot be used"); said == passing {
			t.Errorf("install run %v: said %q", passing, b)
		}
		if p := tl().TextPath(); p != "" {
			t.Errorf("install run %v: its readable log would be %s", passing, p)
		}
	}
}

// On Windows a removal also finds the logs that install runs of earlier versions
// left in people's profiles. A reader's log, and what hcimig did not write, stay.
func TestRemovalFindsInstallLogsInProfiles(t *testing.T) {
	root := realFolder(t.TempDir())
	users := filepath.Join(root, "Users")
	of := func(who string) string { return filepath.Join(users, who, "AppData", "Local", "hcimig") }
	anna := spoolAt(t, filepath.Join(of("anna"), "log-spool-0123456789ab"))
	bert := spoolAt(t, filepath.Join(of("bert"), "log-spool-aaaaaaaaaaaa"))
	os.WriteFile(filepath.Join(of("bert"), "notes.txt"), []byte("mine"), 0o600)
	carl := spoolAt(t, filepath.Join(of("carl"), "log-spool-bbbbbbbbbbbb"))
	os.WriteFile(filepath.Join(carl, readerMark), []byte("host\n"), 0o600)
	dora := spoolAt(t, filepath.Join(of("dora"), "log-spool-cccccccccccc"))
	os.WriteFile(filepath.Join(dora, "report.docx"), []byte("mine"), 0o600)
	os.MkdirAll(filepath.Join(users, "emil"), 0o700)
	os.WriteFile(filepath.Join(users, "desktop.ini"), nil, 0o600)
	prog := filepath.Join(root, "Program Files", "hcimig", "hcimig")
	os.MkdirAll(filepath.Dir(prog), 0o700)
	os.WriteFile(prog, []byte("x"), 0o700)

	defer func(f func(bool) ([]string, []string), p func() string) { serviceRemover, peopleFolder = f, p }(serviceRemover, peopleFolder)
	serviceRemover = func(bool) ([]string, []string) { return nil, nil }
	peopleFolder = func() string { return users }
	af := &inventory.AgentFiles{OS: "windows", Program: prog, InGuest: true}
	res := (&uninstaller{files: af, removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent", sweep: []string{filepath.Join(root, "none", "hcimig")}}).run()
	if exists(of("anna")) || exists(bert) || !exists(filepath.Join(of("bert"), "notes.txt")) {
		t.Fatalf("anna's folder there: %v, bert's log there: %v, bert's own file there: %v", exists(of("anna")), exists(bert), exists(filepath.Join(of("bert"), "notes.txt")))
	}
	if !exists(filepath.Join(carl, "agent.log")) {
		t.Fatal("the log of a reader of a host agent was removed")
	}
	if !exists(filepath.Join(dora, "report.docx")) {
		t.Fatal("a file that hcimig did not write was removed")
	}
	if got := strings.Join(res.Removed, "\n"); !strings.Contains(got, anna) || !strings.Contains(got, bert) || strings.Contains(got, carl) {
		t.Fatalf("removed:\n%s", got)
	}
	if len(res.Left) != 1 || !strings.HasPrefix(res.Left[0], dora+": ") {
		t.Fatalf("left: %q", res.Left)
	}

	// Without a removal's sweep (a program that is no agent here) nobody's folder is looked at.
	eva := spoolAt(t, filepath.Join(of("eva"), "log-spool-dddddddddddd"))
	os.WriteFile(prog, []byte("x"), 0o700)
	(&uninstaller{files: af, removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent"}).run()
	if !exists(eva) {
		t.Fatal("a removal without a sweep went through people's folders")
	}
}
