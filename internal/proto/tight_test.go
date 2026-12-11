package proto

import (
	"net"
	"testing"
	"time"
)

// While Tighten holds, a read that hears nothing fails after TightIdle (not
// after the ordinary idle time), pings go out every TightPingEvery, and
// Heard says when the other end last spoke; Loosen gives the ordinary
// limit back.
func TestTightenWatchesTheLinkClosely(t *testing.T) {
	defer func(a, b time.Duration) { TightIdle, TightPingEvery = a, b }(TightIdle, TightPingEvery)
	TightIdle, TightPingEvery = 150*time.Millisecond, 30*time.Millisecond
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	c := NewConn(a)
	pings := make(chan struct{}, 100)
	go func() {
		// The raw bytes: ReadFrame skips pings. A ping is a frame with no
		// payload, written and flushed on its own.
		buf := make([]byte, 64)
		for {
			if _, err := b.Read(buf); err != nil {
				return
			}
			pings <- struct{}{}
		}
	}()
	c.StartKeepalive(time.Hour, 10*time.Second)
	if !c.Heard().IsZero() {
		t.Fatal("heard before anything was read")
	}
	c.Tighten()
	start := time.Now()
	var v map[string]interface{}
	err := c.ReadJSON(&v)
	took := time.Since(start)
	if err == nil || took > 2*time.Second || took < TightIdle {
		t.Fatalf("a silent link while tight: %v after %s", err, took)
	}
	if n := len(pings); n < 2 {
		t.Fatalf("%d ping(s) in %s while tight (every %s)", n, took, TightPingEvery)
	}
	c.Loosen()
	if d := c.dl.limit(); d != 10*time.Second {
		t.Fatalf("after Loosen the limit is %s", d)
	}
}
