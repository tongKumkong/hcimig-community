package main

import (
	"bytes"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// closedPort: an address where nothing listens (the new VM's receiver is
// gone): every connection is refused at once.
func closedPort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := l.Addr().String()
	l.Close()
	return a
}

// The lab, 2026-12-11: a final copy whose connection was refused kept the
// Linux source's writes paused while it tried 20 times over a quarter of
// an hour. Now: one short window, then the writes go on, the manager is told
// why, and the final copy ends as failed with a reason the manager knows.
func TestPausedSourceDoesNotWaitOnRetries(t *testing.T) {
	defer func(a, b time.Duration) { pausedReconnect, pausedRetryStep = a, b }(pausedReconnect, pausedRetryStep)
	pausedReconnect, pausedRetryStep = 400*time.Millisecond, 50*time.Millisecond
	var said bytes.Buffer
	lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said})
	var released int32
	pz := newPauseWatch(func() { atomic.AddInt32(&released, 1) })
	start := time.Now()
	_, err := sendWithRetryCtl(lt, closedPort(t), "j1", "tok", &inventory.Machine{}, nil, transfer.SendOptions{Final: true}, 20, lt.Step("pass.copy", nil), nil, pz, nil)
	took := time.Since(start)
	if err == nil || !transfer.IsPausedLost(err.Error()) {
		t.Fatalf("the final copy ends with %v", err)
	}
	if took > 5*time.Second {
		t.Fatalf("the writes stayed paused for %s: the retries were waited for", took)
	}
	if atomic.LoadInt32(&released) != 1 || pz.paused() || !pz.wasReleased() {
		t.Fatalf("released %d times, paused %v", released, pz.paused())
	}
	out := said.String()
	if !strings.Contains(out, "is tried again for 400ms at most") || !strings.Contains(out, "this machine's writes go on now") {
		t.Fatalf("what the agent said:\n%s", out)
	}
}

// Every disk stored already (the pause kept until the source is off the
// network): the writes go on and the copy is not failed for it.
func TestPausedLostAfterEveryDiskStoredLetsGoAndGoesOn(t *testing.T) {
	var said bytes.Buffer
	lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said})
	var released int32
	pz := newPauseWatch(func() { atomic.AddInt32(&released, 1) })
	if err := pz.letGo(lt, nil, true); err != nil {
		t.Fatal(err)
	}
	if released != 1 || pz.paused() || !strings.Contains(said.String(), "the pause is NOT kept") {
		t.Fatalf("released %d, paused %v:\n%s", released, pz.paused(), said.String())
	}
	var nilWatch *pauseWatch
	if nilWatch.paused() || nilWatch.wasReleased() {
		t.Fatal("no pause: nothing is paused")
	}
}
