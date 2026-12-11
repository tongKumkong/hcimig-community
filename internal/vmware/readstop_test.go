package vmware

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// F3, the lab, release 145: after the manager paused a pass of a running
// VM, reads in flight kept retrying against the snapshot that was just
// removed ("HTTP 500 (retry 1..5)", then warnings that they gave up), 20 s
// after the pass was paused. The reads belong to the session: closed, they
// end at once and quietly.
func TestReadsEndWhenTheSessionIsClosed(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	c := &Client{retries: 5, backoff: 300 * time.Millisecond, readTimeout: 10 * time.Second, cfg: Config{Logf: func(f string, a ...interface{}) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, a...))
		mu.Unlock()
	}}}
	s := &Session{done: make(chan struct{})}

	// An attempt in flight when the session is closed: cancelled, no retry.
	go func() { time.Sleep(20 * time.Millisecond); s.Close() }()
	start := time.Now()
	calls := 0
	err := c.withRetryStop("reading bytes 0-8388607", s.done, func(ctx context.Context) (class, error) {
		calls++
		<-ctx.Done()
		return clsTransient, errors.New("HTTP 500 Internal Server Error")
	})
	took := time.Since(start)
	mu.Lock()
	said := strings.Join(lines, "\n")
	mu.Unlock()
	if !errors.Is(err, ErrClosed) || calls != 1 || took > 250*time.Millisecond || strings.Contains(said, "retry") {
		t.Fatalf("in flight: %v after %d calls in %s\n%s", err, calls, took, said)
	}

	// Waiting between two tries when it is closed: no further try.
	s2 := &Session{done: make(chan struct{})}
	calls = 0
	start = time.Now()
	err = c.withRetryStop("reading bytes 0-8388607", s2.done, func(ctx context.Context) (class, error) {
		calls++
		if calls == 1 {
			go func() { time.Sleep(20 * time.Millisecond); s2.Close() }()
		}
		return clsTransient, errors.New("HTTP 500 Internal Server Error")
	})
	if took := time.Since(start); !errors.Is(err, ErrClosed) || calls != 1 || took > 250*time.Millisecond {
		t.Fatalf("between tries: %v after %d calls in %s", err, calls, took)
	}

	// Without a session that ends, a failure is still retried and said.
	calls = 0
	c.backoff = time.Millisecond
	err = c.withRetryStop("reading bytes 0-8388607", nil, func(ctx context.Context) (class, error) {
		calls++
		return clsTransient, errors.New("HTTP 500 Internal Server Error")
	})
	if err == nil || errors.Is(err, ErrClosed) || calls != 6 || !strings.Contains(err.Error(), "giving up after 6 attempts") {
		t.Fatalf("no stop: %v after %d calls", err, calls)
	}
}
