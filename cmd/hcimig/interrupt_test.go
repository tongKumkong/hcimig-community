package main

import (
	"net"
	"testing"
	"time"
)

// resetLivePasses puts the process-wide record back (tests only).
func resetLivePasses() {
	livePasses.Lock()
	livePasses.stopping, livePasses.conns, livePasses.running, livePasses.idle = false, nil, 0, nil
	livePasses.Unlock()
}

// A stop of the program closes the data connections of running copies and
// waits for them to end before it goes on to the cleanups; afterwards no
// copy connects again.
func TestInterruptCutsCopiesOffBeforeTheCleanups(t *testing.T) {
	resetLivePasses()
	defer resetLivePasses()
	a, b := net.Pipe()
	defer b.Close()
	end := passBegin()
	if !passConn(a) {
		t.Fatal("a connection was refused although nothing is stopping")
	}
	ended := make(chan time.Time, 1)
	go func() {
		// The copy: it ends when its connection is closed under it.
		buf := make([]byte, 1)
		a.Read(buf)
		time.Sleep(50 * time.Millisecond) // lets go of its source
		ended <- time.Now()
		end()
	}()
	if n := interruptPasses(5 * time.Second); n != 0 {
		t.Fatalf("%d copies still ran after the wait", n)
	}
	back := time.Now()
	select {
	case at := <-ended:
		if at.After(back) {
			t.Fatal("the cleanups would have started before the copy ended")
		}
	default:
		t.Fatal("interruptPasses came back while the copy still ran")
	}
	if !interrupting() {
		t.Fatal("not marked as stopping")
	}
	c, d := net.Pipe()
	defer c.Close()
	defer d.Close()
	if passConn(c) {
		t.Fatal("a copy may connect again while the program stops")
	}
	// Nothing running: no wait.
	t0 := time.Now()
	if n := interruptPasses(5 * time.Second); n != 0 || time.Since(t0) > time.Second {
		t.Fatalf("a second call waited (%s) or counted %d", time.Since(t0), n)
	}
}

// A copy that hangs (a read that never returns) does not hold the stop
// for ever: the wait ends and says how many still run.
func TestInterruptDoesNotWaitForEverForAHangingCopy(t *testing.T) {
	resetLivePasses()
	defer resetLivePasses()
	end := passBegin()
	defer end()
	t0 := time.Now()
	if n := interruptPasses(200 * time.Millisecond); n != 1 {
		t.Fatalf("%d", n)
	}
	if d := time.Since(t0); d < 150*time.Millisecond || d > 3*time.Second {
		t.Fatalf("waited %s", d)
	}
}
