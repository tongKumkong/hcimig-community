package trace

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An agent that removes itself closes its spool first: nothing is written to
// the directory afterwards (so it can be deleted), events stay in memory.
func TestCloseSpoolStopsWriting(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "log-spool-test")
	sp, err := OpenSpool(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	l := quiet(Options{Spool: sp})
	l.Infof("before")
	l.SyncFiles(5 * time.Second)
	if l.SpoolDir() != dir {
		t.Fatalf("spool dir %q", l.SpoolDir())
	}
	if got := l.CloseSpool(); got != dir {
		t.Fatalf("CloseSpool returned %q", got)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		l.Infof("after %d", i)
	}
	l.Acked(l.LastSeq()) // an acknowledgement would write state.json
	l.SyncFiles(5 * time.Second)
	time.Sleep(1200 * time.Millisecond) // a delayed state write would happen by now
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the closed spool's directory came back: %v", err)
	}
	if l.LastSeq() < 21 {
		t.Fatalf("events after closing: last seq %d", l.LastSeq())
	}
	var none *Logger
	if none.CloseSpool() != "" || quiet(Options{}).CloseSpool() != "" {
		t.Fatal("no spool: empty")
	}
}
