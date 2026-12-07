package trace

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The readable log on the machine: info and above with date and zone, the
// job and pass, secrets masked, nothing after the spool is closed.
func TestTextLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.log")
	l := New(Options{Node: "web01", Role: "source", Stderr: io.Discard, Text: path})
	l.Debugf("not in the readable log")
	l.With("job1", 2).Warnf("cannot reach the manager: password=hunter2xyz")
	l.SyncFiles(5 * time.Second)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, "not in the readable log") || strings.Contains(s, "hunter2xyz") || !strings.Contains(s, "warn  [job job1 pass 2] cannot reach the manager") {
		t.Fatalf("text log:\n%s", s)
	}
	if f := strings.Fields(s); len(f) < 3 || len(f[0]) != 10 || (f[2][0] != '+' && f[2][0] != '-') {
		t.Fatalf("no date and zone: %q", s)
	}
	l.CloseSpool()
	l.Infof("after the agent removed itself")
	if b2, _ := os.ReadFile(path); len(b2) != len(b) {
		t.Fatal("written after CloseSpool")
	}
}
