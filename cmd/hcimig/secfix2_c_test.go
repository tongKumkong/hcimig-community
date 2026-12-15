package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"hcimig/internal/trace"
)

// serviceEnv gives the test the environment systemd gives the service: no
// home and no cache folder; tmp stands in for /tmp.
func serviceEnv(t *testing.T) (tmp string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the Linux service's spool")
	}
	tmp = t.TempDir()
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TMPDIR", tmp)
	old := trace.Default()
	t.Cleanup(func() {
		trace.Default().CloseSpool()
		trace.SetDefault(old)
	})
	return tmp
}

// foreign makes dir look like a folder another user made before hcimig
// did: owned by another user when the test runs as root, else open for
// every user to write to.
func foreign(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if os.Geteuid() == 0 {
			if err := os.Chown(d, 4242, 4242); err != nil {
				t.Fatal(err)
			}
			os.Chmod(d, 0o755)
		} else {
			os.Chmod(d, 0o777)
		}
	}
}

// plant puts what another user would into a spool folder: links at the
// names the spool writes, pointing at files it must not touch, and a forged
// event.
func plant(t *testing.T, dir, victims string) (state, log string) {
	t.Helper()
	state, log = filepath.Join(victims, "victim-state"), filepath.Join(victims, "victim-log")
	for _, v := range []string{state, log} {
		if err := os.WriteFile(v, []byte("PROTECTED\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for n, v := range map[string]string{"state.json.tmp": state, "agent.log": log} {
		if err := os.Symlink(v, filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(`{"seq":7,"level":"info","msg":"FORGED-EVENT"}`+"\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	return state, log
}

func untouched(t *testing.T, files ...string) {
	t.Helper()
	for _, f := range files {
		b, err := os.ReadFile(f)
		st, serr := os.Stat(f)
		if err != nil || serr != nil || string(b) != "PROTECTED\n" || st.Mode().Perm() != 0o644 {
			t.Fatalf("%s was changed: %q %v", f, b, st.Mode().Perm())
		}
	}
}

// The service (it has a node file) keeps its spool beside the node file,
// in a folder of its own user, never in the temporary folder; a run
// without a node file keeps it in its user's cache folder as before.
func TestServiceSpoolBesideNodeFile(t *testing.T) {
	tmp := serviceEnv(t)
	nodeDir := filepath.Join(t.TempDir(), "hcimig")
	a := agentFlags{manager: "https://192.0.2.10:8443#sha256=00", name: "src-1", nodeFile: filepath.Join(nodeDir, "node.json")}
	dir := a.spoolDir()
	if filepath.Dir(dir) != nodeDir || !strings.HasPrefix(filepath.Base(dir), "log-spool-") {
		t.Fatalf("the service's spool: %s", dir)
	}
	if old := a.oldSpoolDir(); old != filepath.Join(tmp, "hcimig", filepath.Base(dir)) {
		t.Fatalf("where an earlier version kept it: %s", old)
	}
	fg := agentFlags{manager: a.manager, name: a.name}
	if d := fg.spoolDir(); filepath.Base(d) != filepath.Base(dir) || filepath.Dir(d) != filepath.Join(tmp, "hcimig") {
		t.Fatalf("a run without a node file: %s", d)
	}
	if fg.oldSpoolDir() != "" {
		t.Fatal("a run without a node file has no earlier place")
	}
	home := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	if d := fg.spoolDir(); filepath.Dir(d) != filepath.Join(home, ".cache", "hcimig") {
		t.Fatalf("a run with a cache folder: %s", d)
	}
	// It starts there, and the folder is the user's own (0700).
	startTrace("source", "src-1", &logOptions{spoolMB: 64}, dir)
	if trace.Default().SpoolDir() != dir {
		t.Fatalf("the spool was not opened in %s", dir)
	}
	if st, err := os.Lstat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("spool folder: %v %v", st.Mode(), err)
	}
}

// A spool folder another user made before hcimig did (the predictable
// /tmp/hcimig of a run without a home) is not used: nothing in it is
// written, followed or read, and the log stays in memory.
func TestSpoolInForeignFolderIsRefused(t *testing.T) {
	tmp := serviceEnv(t)
	a := agentFlags{manager: "https://192.0.2.10:8443#sha256=00", name: "src-1"}
	dir := a.spoolDir()
	if !strings.HasPrefix(dir, tmp) {
		t.Fatalf("spool %s not under the temporary folder", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	victims := t.TempDir()
	state, log := plant(t, dir, victims)
	foreign(t, filepath.Join(tmp, "hcimig"), dir)

	startTrace("source", "src-1", &logOptions{spoolMB: 64}, dir)
	l := trace.Default()
	l.Event(trace.Info, "test.line", "AGENT-LINE", nil)
	l.SyncFiles(2 * 1e9)
	if l.SpoolDir() != "" {
		t.Fatalf("a foreign folder was used as the spool: %s", l.SpoolDir())
	}
	untouched(t, state, log)
	for _, e := range l.Recent(100) {
		if strings.Contains(e.Msg, "FORGED") {
			t.Fatal("a planted event was taken in")
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "state.json")); err == nil {
		t.Fatal("a state file was written into the foreign folder")
	}
	// The run itself goes on; a private folder works as before.
	ok := filepath.Join(t.TempDir(), "hcimig", "log-spool-0123456789ab")
	startTrace("source", "src-1", &logOptions{spoolMB: 64}, ok)
	if trace.Default().SpoolDir() != ok {
		t.Fatal("a private spool folder was not used")
	}
}

// A service updated from a version that kept its spool under /tmp takes
// the events waiting there along to its new spool and removes the old
// folders; an old spool in a folder another user made is left as it is
// and nothing in it is read or followed.
func TestOldServiceSpoolMoves(t *testing.T) {
	tmp := serviceEnv(t)
	nodeDir := filepath.Join(t.TempDir(), "hcimig")
	if err := os.MkdirAll(nodeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	a := agentFlags{manager: "https://192.0.2.10:8443#sha256=00", name: "src-1", nodeFile: filepath.Join(nodeDir, "node.json")}
	old, spool := a.oldSpoolDir(), a.spoolDir()

	// The earlier version's spool: three events, the manager has the first.
	sp, err := trace.OpenSpool(old, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = sp
	ev := `{"seq":1,"level":"info","msg":"one"}` + "\n" + `{"seq":2,"level":"info","msg":"two"}` + "\n" + `{"seq":3,"level":"info","msg":"three"}` + "\n"
	os.WriteFile(filepath.Join(old, "events.jsonl"), []byte(ev), 0o600)
	os.WriteFile(filepath.Join(old, "state.json"), []byte(`{"stream":"s-old","acked":1}`), 0o600)
	os.WriteFile(filepath.Join(old, "agent.log"), []byte("an earlier line\n"), 0o600)

	done := moveOldSpool(a.oldSpoolDir(), spool)
	startTrace("source", "src-1", &logOptions{spoolMB: 64}, spool)
	done()
	if trace.Default().SpoolDir() != spool {
		t.Fatalf("spool: %s", trace.Default().SpoolDir())
	}
	if _, err := os.Lstat(old); err == nil {
		t.Fatal("the old spool folder is still there")
	}
	if _, err := os.Lstat(filepath.Join(tmp, "hcimig")); err == nil {
		t.Fatal("the empty old hcimig folder is still there")
	}
	var two, three, moved bool
	for _, e := range trace.Default().Recent(100) {
		two = two || e.Msg == "two"
		three = three || e.Msg == "three"
		moved = moved || e.Step == "log.spool" && strings.Contains(e.Msg, "moved from") && fmt.Sprint(e.F["pending"]) == "2"
	}
	if !two || !three || !moved {
		t.Fatalf("events waiting in the old spool: two %v three %v, moved said %v", two, three, moved)
	}
	if b, err := os.ReadFile(filepath.Join(spool, "agent.log")); err != nil || !strings.Contains(string(b), "an earlier line") {
		t.Fatalf("the readable log did not move: %q %v", b, err)
	}
	trace.Default().CloseSpool()

	// An old spool in a foreign folder: left, nothing followed.
	b := agentFlags{manager: a.manager, name: "src-2", nodeFile: a.nodeFile}
	old2, spool2 := b.oldSpoolDir(), b.spoolDir()
	if err := os.MkdirAll(old2, 0o755); err != nil {
		t.Fatal(err)
	}
	state, log := plant(t, old2, t.TempDir())
	foreign(t, filepath.Join(tmp, "hcimig"), old2)
	done = moveOldSpool(old2, spool2)
	startTrace("source", "src-2", &logOptions{spoolMB: 64}, spool2)
	done()
	untouched(t, state, log)
	if _, err := os.Lstat(filepath.Join(old2, "events.jsonl")); err != nil {
		t.Fatal("the foreign folder was changed")
	}
	left := false
	for _, e := range trace.Default().Recent(100) {
		if strings.Contains(e.Msg, "FORGED") {
			t.Fatal("a planted event was taken in")
		}
		left = left || e.Step == "log.spool" && strings.Contains(e.Msg, "left as it is")
	}
	if !left || trace.Default().SpoolDir() != spool2 {
		t.Fatalf("left said %v, spool %s", left, trace.Default().SpoolDir())
	}
}
