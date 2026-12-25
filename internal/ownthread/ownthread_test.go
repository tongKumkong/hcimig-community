package ownthread

import (
	"runtime"
	"testing"
	"time"
)

var atStart = runtime.GOMAXPROCS(0) // before any test had a thread of its own

// Each thread of its own brings a processor of Go's scheduler with it, for as
// long as its work lasts.
func TestBringsAProcessor(t *testing.T) {
	given := func(when string) {
		t.Helper()
		for i := 0; runtime.GOMAXPROCS(0) != atStart; i++ {
			if i > 5000 {
				t.Fatalf("%d processors %s, want %d", runtime.GOMAXPROCS(0), when, atStart)
			}
			time.Sleep(time.Millisecond)
		}
	}
	given("before the work") // the thread of the test before this one may still be ending
	end := make(chan struct{})
	for i := 1; i <= 2; i++ {
		Go(func() { <-end })
		if n := runtime.GOMAXPROCS(0); n != atStart+i {
			t.Errorf("%d processors with %d threads, want %d", n, i, atStart+i)
		}
	}
	close(end)
	given("after the work")
}
