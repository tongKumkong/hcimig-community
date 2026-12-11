package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
