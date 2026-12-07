package main

import (
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

// The source VM is started again only when nothing reads its disks any
// more: a copy that still runs here is ended first, one that is at the
// guest adaptation keeps the source off, and a shutdown that is still going
// on is waited for.
func TestStartSourceAgain(t *testing.T) {
	trace.SetDefault(trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard}))
	old := abortGrace
	abortGrace = 200 * time.Millisecond
	defer func() { abortGrace = old }()
	cmd := manager.Command{Cmd: "start-source", Job: "j1", Pass: 3}
	var started int32
	src := &passSource{name: "vm", platform: "vmware", start: func() error { atomic.AddInt32(&started, 1); return nil }}

	// Nothing runs: started.
	if err := startSourceAgain(&agentBusy{}, src, cmd); err != nil || atomic.LoadInt32(&started) != 1 {
		t.Fatalf("idle: err %v, started %d", err, started)
	}
	// A copy still runs: it is told to stop, and the start waits for its end.
	st := &agentBusy{}
	ctl := newPassCtl("j1", 3)
	st.running, st.ctl = true, ctl
	var endedAt, startedAt atomic.Int64
	src.start = func() error { startedAt.Store(time.Now().UnixNano()); return nil }
	go func() {
		for !ctl.stopped() {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond) // releasing the source
		endedAt.Store(time.Now().UnixNano())
		close(ctl.done)
	}()
	if err := startSourceAgain(st, src, cmd); err != nil || endedAt.Load() == 0 || startedAt.Load() < endedAt.Load() {
		t.Fatalf("with a running copy: err %v, copy ended %d, source started %d", err, endedAt.Load(), startedAt.Load())
	}
	// A copy that hangs: released after the grace time, then started.
	st = &agentBusy{}
	hung := newPassCtl("j1", 3)
	st.running, st.ctl = true, hung
	var released int32
	hung.setRelease(func() { atomic.AddInt32(&released, 1) })
	if err := startSourceAgain(st, src, cmd); err != nil || atomic.LoadInt32(&released) != 1 || st.running {
		t.Fatalf("with a hanging copy: err %v, released %d, still busy %v", err, released, st.running)
	}
	// At the guest adaptation: the cutover is happening, the source stays off.
	st = &agentBusy{}
	fin := newPassCtl("j1", 3)
	fin.markFinalizing()
	st.running, st.ctl = true, fin
	n := startedAt.Load()
	if err := startSourceAgain(st, src, cmd); err == nil || !strings.Contains(err.Error(), "NOT started") || startedAt.Load() != n {
		t.Fatalf("at the adaptation: err %v, started again %v", err, startedAt.Load() != n)
	}
	// A shutdown of it still going on: the start comes after it.
	var order []string
	src.start = func() error { order = append(order, "start"); return nil }
	srcPower.Lock()
	go func() {
		time.Sleep(80 * time.Millisecond)
		order = append(order, "shutdown ended")
		srcPower.Unlock()
	}()
	if err := startSourceAgain(&agentBusy{}, src, cmd); err != nil || strings.Join(order, ", ") != "shutdown ended, start" {
		t.Fatalf("during a shutdown: err %v, order %v", err, order)
	}
	// It cannot be started: said in capitals; a platform without the call says so.
	src.start = func() error { return errors.New("vmware: no permission") }
	if err := startSourceAgain(&agentBusy{}, src, cmd); err == nil || !strings.Contains(err.Error(), "THE SOURCE IS STILL OFF") {
		t.Fatalf("a failed start: %v", err)
	}
	if err := startSourceAgain(&agentBusy{}, &passSource{name: "vm", platform: "hyperv"}, cmd); err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Fatalf("a platform without the call: %v", err)
	}
}

// Shutting the source down before the final copy: counted as done by this
// program only when it was running. A source that was off already is not
// shut down, and so is not started again if the cutover does not happen.
func TestShutFirstLeavesASourceThatWasOff(t *testing.T) {
	lt := tl().With("j1", 3)
	shut := 0
	src := &passSource{shutdown: func() error { shut++; return nil }, isOff: func() (bool, error) { return true, nil }}
	if shutFirst(lt, src) || shut != 0 {
		t.Fatalf("a source that was off: counted as shut down by this program, shutdown called %d time(s)", shut)
	}
	src.isOff = func() (bool, error) { return false, nil }
	if !shutFirst(lt, src) || shut != 1 {
		t.Fatalf("a running source: not shut down (calls: %d)", shut)
	}
	// The platform cannot say: as before, it is shut down and counted.
	src.isOff = func() (bool, error) { return false, errors.New("no answer") }
	if !shutFirst(lt, src) || shut != 2 {
		t.Fatalf("power state not known: calls %d", shut)
	}
	src.isOff = nil
	if !shutFirst(lt, src) || shut != 3 {
		t.Fatalf("a platform without the question: calls %d", shut)
	}
	src.shutdown = func() error { return errors.New("refused") }
	if shutFirst(lt, src) {
		t.Fatal("a shutdown that failed is counted as done")
	}
}
