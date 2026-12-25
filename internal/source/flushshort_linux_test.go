package source

import (
	"sync/atomic"
	"testing"
	"time"
)

// A pause begins with writing out what the system holds, and every program
// waits for that: a flush that took long is followed by another, one that is
// under way is waited for, and one that never ends holds the copy only for the
// time given.
func TestFlushShortBeforeAPause(t *testing.T) {
	was := syncAll
	defer func() { syncAll = was }()
	// A flush that hangs starts whenever its thread gets on, so what a flush
	// does is changed behind the function, not the function.
	var does atomic.Value
	syncAll = func() { does.Load().(func())() }
	var n int32
	takes := []time.Duration{1100 * time.Millisecond, 0}
	does.Store(func() {
		if k := int(atomic.AddInt32(&n, 1)); k <= len(takes) {
			time.Sleep(takes[k-1])
		}
	})
	if !flushShort(20*time.Second) || atomic.LoadInt32(&n) != 2 {
		t.Fatalf("after a long flush: %d in all", atomic.LoadInt32(&n))
	}
	end, hangs := make(chan struct{}), make(chan struct{})
	does.Store(func() { close(hangs); <-end })
	if syncFor(10 * time.Millisecond) {
		t.Fatal("a flush that hangs has ended")
	}
	<-hangs
	t0 := time.Now()
	if flushShort(200*time.Millisecond) || time.Since(t0) > 5*time.Second {
		t.Fatalf("a flush that never ends: gone on after %s", time.Since(t0))
	}
	atomic.StoreInt32(&n, 0)
	does.Store(func() { atomic.AddInt32(&n, 1) })
	time.AfterFunc(100*time.Millisecond, func() { close(end) })
	if !flushShort(20*time.Second) || atomic.LoadInt32(&n) != 1 {
		t.Fatalf("beside one that still ran: %d of its own", atomic.LoadInt32(&n))
	}
}
