//go:build !windows

package trace

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A disk that does not take writes (the source's file systems are frozen
// during the final copy) must not stop the one who logs: the agent that is
// to thaw them logs while they are frozen. A named pipe nobody reads
// stands for such a disk: opening it for writing waits, as a write to a
// frozen file system does.
func TestTextLogNeverStopsTheCaller(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.log")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skip("no named pipes here: ", err)
	}
	// A short queue, so that a few hundred lines overflow it: the test must
	// not depend on how fast this computer logs.
	defer func(n int) { textQueueLen = n }(textQueueLen)
	textQueueLen = 64
	sp, err := OpenSpool(filepath.Join(dir, "spool"), 0)
	if err != nil {
		t.Fatal(err)
	}
	l := New(Options{Node: "web01", Role: "source", Stderr: io.Discard, Text: path, Spool: sp})
	done := make(chan struct{})
	go func() {
		for i := 0; i < 500; i++ { // more than the queue holds
			l.Warnf("line %d while the disk does not take writes", i)
		}
		l.Acked(l.LastSeq())
		l.SyncFiles(50 * time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Minute): // only "never": a slow computer is not a failure
		t.Fatal("logging waited on a disk that does not take writes")
	}
	// The "thaw": someone reads the pipe; the lines that waited arrive, and
	// the log says that some are missing.
	r, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 1<<20)
		n, _ := io.ReadAtLeast(r, buf, 200)
		got <- buf[:n]
	}()
	select {
	case b := <-got:
		if len(b) == 0 {
			t.Fatal("nothing arrived after the disk took writes again")
		}
	case <-time.After(3 * time.Minute):
		t.Fatal("the waiting lines were not written after the disk took writes again")
	}
}
