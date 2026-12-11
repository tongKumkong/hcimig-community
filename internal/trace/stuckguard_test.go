package trace

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

// blockingWriter stands for a journal that does not read while the file
// system it writes to is frozen: its writes wait until it is let go.
type blockingWriter struct {
	mu      sync.Mutex
	release chan struct{}
	got     bytes.Buffer
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	<-b.release
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.got.Write(p)
}

// A standard error that stops taking lines (the journal on a frozen file
// system) holds up a log call for stuckAfter at most once, and the calls
// after it not at all; when it takes lines again, the first one says how
// many are missing.
func TestStderrThatDoesNotTakeLinesDoesNotHoldUpLogging(t *testing.T) {
	defer func(d time.Duration) { stuckAfter = d }(stuckAfter)
	stuckAfter = 50 * time.Millisecond
	bw := &blockingWriter{release: make(chan struct{})}
	l := New(Options{Node: "web01", Role: "source"})
	l.c.stderr = &stuckGuard{w: bw}
	start := time.Now()
	for i := 0; i < 20; i++ {
		l.Warnf("line %d while standard error does not take lines", i)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("20 log calls took %s while standard error was stuck", took)
	}
	if l.LastSeq() < 20 {
		t.Fatalf("the lines are not in the buffer: last seq %d", l.LastSeq())
	}
	close(bw.release) // the thaw
	time.Sleep(100 * time.Millisecond)
	l.Warnf("after the thaw")
	time.Sleep(100 * time.Millisecond)
	bw.mu.Lock()
	out := bw.got.String()
	bw.mu.Unlock()
	if !strings.Contains(out, "line 0 ") || !strings.Contains(out, "19 line(s) are missing here") || !strings.Contains(out, "after the thaw") {
		t.Fatalf("standard error after the thaw:\n%s", out)
	}
}
