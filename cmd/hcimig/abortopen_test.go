package main

import (
	"testing"
	"time"
)

// A stop that comes while the source is being opened (a shadow copy in the
// making) waits for the opening instead of saying "released" with nothing
// released, and the release happens when the opening returns.
func TestStopWhileTheSourceIsBeingOpened(t *testing.T) {
	// 1. The opening returns within the longer wait: the pass ends itself.
	p := newPassCtl("j", 1)
	p.abort()
	said, released := 0, 0
	waiting := make(chan struct{})
	go func() {
		<-waiting // the shadow copy is made while the stop waits for it
		if !p.setRelease(func() { released++ }) {
			released++ // runPass releases at once (closeOnce)
		}
		close(p.done)
	}()
	if got := stopOutcome(p, 20*time.Millisecond, time.Minute, func() { said++; close(waiting) }); got != "ended" || said != 1 || released != 1 || p.isDetached() {
		t.Fatalf("opening that returns: %q, said %d, released %d, detached %v", got, said, released, p.isDetached())
	}
	// 2. A read that hangs after the source was opened: released here, at
	// the first limit, without the longer wait.
	q := newPassCtl("j", 2)
	n := 0
	q.setRelease(func() { n++ })
	q.abort()
	t0 := time.Now()
	if got := stopOutcome(q, 20*time.Millisecond, time.Hour, func() { t.Error("not opening") }); got != "released" || n != 1 || !q.isDetached() || time.Since(t0) > 5*time.Second {
		t.Fatalf("hanging read: %q, released %d", got, n)
	}
	// 3. The opening never returns: said so, nothing claimed released.
	r := newPassCtl("j", 3)
	r.abort()
	if got := stopOutcome(r, 10*time.Millisecond, 30*time.Millisecond, nil); got != "unopened" || !r.isDetached() {
		t.Fatalf("opening that hangs: %q", got)
	}
	// ... and when it returns after all, what it made is released.
	if r.setRelease(func() {}) {
		t.Fatal("a pass stopped while opening must release at once when the opening returns")
	}
	// 4. A pass that ends by itself in time.
	s := newPassCtl("j", 4)
	s.abort()
	close(s.done)
	if got := stopOutcome(s, time.Hour, time.Hour, nil); got != "ended" {
		t.Fatalf("ended: %q", got)
	}
}

// A copy that was stopped and releases its source itself is not one that hangs,
// however long that takes: a real Hyper-V host merged a checkpoint of 2.7 GB for
// 23 s (2026-12-26), the record warned that the copy "did not end within 20s",
// and what the copy itself had to say at its end was never sent.
func TestStoppedCopyMayReleaseItsSourceForLong(t *testing.T) {
	const grace = 50 * time.Millisecond
	stop := func(f func(p *passCtl)) (string, *passCtl) {
		p := newPassCtl("j", 1)
		p.setRelease(func() {})
		p.abort()
		releasing(true)
		defer releasing(false)
		go f(p)
		return stopOutcome(p, grace, time.Hour, func() { t.Error("not opening") }), p
	}
	// It merges for several times the limit, and says so then.
	if got, p := stop(func(p *passCtl) {
		time.Sleep(5 * grace)
		releasing(false)
		time.Sleep(grace / 2) // its report goes out
		close(p.done)
	}); got != "ended" || p.isDetached() {
		t.Errorf("a release that takes its time: %q, reported without the copy: %v", got, p.isDetached())
	}
	// Released, and the copy still does not end: a read that hangs.
	if got, p := stop(func(p *passCtl) { time.Sleep(2 * grace); releasing(false) }); got != "released" || !p.isDetached() {
		t.Errorf("a read that hangs after the release: %q", got)
	}
}
