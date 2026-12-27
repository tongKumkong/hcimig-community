package main

// Stopping a pass on the manager's command ("abort"). The pass ends the way
// a broken connection ends it: the data connection is closed, the transfer
// returns, and runPass releases the source exactly as at a normal end
// (snapshot or checkpoint removed, filesystems thawed, shadow copies
// released). Nothing is retried. The agent keeps polling and serving
// commands the whole time: passes run in their own goroutine.
//
// Once the guest adaptation of a final pass has begun, the pass is not
// stopped: the source has sent everything, and interrupting the destination
// half-way could leave a system that starts on neither side.

import (
	"errors"
	"net"
	"sync"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// errStopped is the error of a pass the operator stopped.
var errStopped = errors.New("stopped by the operator")

// abortGrace: how long a stopped pass may take to end by itself before the
// source is released anyway (a read that hangs does not see the closed
// connection).
var abortGrace = 20 * time.Second

// openGrace: how long a stopped pass may still be opening its source (a
// shadow copy, a snapshot or a checkpoint in the making: the platform's
// call does not take a stop) before the agent is freed without it. Until
// then nothing new is started on this source: a second shadow copy beside
// one still being made is what a stop must not cause.
var openGrace = 10 * time.Minute

// passCtl is the handle of one running pass. All methods accept nil (a pass
// started without a manager cannot be stopped this way).
type passCtl struct {
	job        string
	pass       int
	mu         sync.Mutex
	aborted    bool
	finalizing bool
	detached   bool // the pass hung after an abort; it was released and reported without it
	conn       net.Conn
	pc         *proto.Conn // the session on conn, once it is authenticated: told why it ends (transfer.SayStop)
	paused     bool        // the stop is the manager's pause (Command.Paused): goes on later, not a person's stop
	person     bool        // the stop is a person's pause (Command.PersonPause): goes on when it is resumed
	holdPause  bool        // a final copy ordered to keep the pause after it (hold.go)
	services   bool        // the chosen services are being stopped right now (serviceshere.go)
	ways       []string    // where this copy may reach the new VM: its addresses, and relay, where the job may use it (otherWay)
	relay      string
	release    func()
	wake       chan struct{} // closed on abort: interrupts waits
	turn       chan struct{} // a final copy ahead of its turn in an application group (settling.go): closed when that comes; nil: none is waited for
	turnSince  time.Time
	turnStep   *trace.Span   // the wait for it
	done       chan struct{} // closed when the pass goroutine ended
}

func newPassCtl(job string, pass int) *passCtl {
	return &passCtl{job: job, pass: pass, wake: make(chan struct{}), done: make(chan struct{})}
}

func (p *passCtl) holdsPause() bool { return p != nil && p.holdPause }

func (p *passCtl) stopped() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.aborted
}

// setConn remembers the data connection (nil: none now). It says false when
// the pass was stopped meanwhile: the caller closes c and ends.
func (p *passCtl) setConn(c net.Conn) bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.aborted && c != nil {
		return false
	}
	p.conn = c
	if c == nil {
		p.pc = nil
	}
	return true
}

// setProto remembers the authenticated session on the data connection.
func (p *passCtl) setProto(pc *proto.Conn) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.pc = pc
	p.mu.Unlock()
}

// pausedStop: the stop is the manager's pause, not a person's.
func (p *passCtl) pausedStop() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.paused
}

// personPausedStop: the stop is a person's pause, not a stop.
func (p *passCtl) personPausedStop() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.person
}

// stopEndLine: the source's line for a pass that ended on the manager's
// stop. The lab, release 144: a copy the manager paused (a planned pause, a
// pace probe, a cutover's turn) ended "pass stopped by the operator" on the
// source while the manager said it was paused and goes on later; a person's
// pause did the same until the manager said which it was (PersonPause).
func stopEndLine(p *passCtl) string {
	if p.pausedStop() {
		return "pass paused by the manager; the source was released, and the copy goes on later"
	}
	if p.personPausedStop() {
		return "pass paused by the operator; the source was released, and the copy goes on when it is resumed"
	}
	return "pass stopped by the operator; the source was released"
}

// sayStopWait: how long telling the new VM why the session ends may take
// before the connection is closed anyway.
const sayStopWait = 2 * time.Second

// setRelease remembers how to release the opened source. False: the pass
// was stopped while the source was being opened (release it now).
func (p *passCtl) setRelease(f func()) bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.release = f
	return !p.aborted
}

// markFinalizing: the last data is in and the destination adapts the guest
// from now on; a stop that comes later is refused. False when the pass was
// stopped just before (the transfer then fails on the closed connection).
func (p *passCtl) markFinalizing() bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.aborted {
		return false
	}
	p.finalizing = true
	return true
}

// abort stops the pass: no new connection, the current one closed.
func (p *passCtl) abort() (bool, string) { return p.abortWhy(false) }

// abortWhy is abort; paused: the manager pauses the copy to go on later.
// The new VM is told which before the connection closes (transfer.SayStop),
// so that it records a stop or a pause and not a broken connection (the
// lab, release 144: "disk.write FAILED after 20m24s" for a planned pause).
func (p *passCtl) abortWhy(paused bool) (bool, string) { return p.abortFor(paused, false) }

// abortFor is abortWhy; person: a person paused the copy (it goes on when
// it is resumed), said as such to the new VM and in the source's lines.
func (p *passCtl) abortFor(paused, person bool) (bool, string) {
	p.mu.Lock()
	if p.finalizing {
		p.mu.Unlock()
		return false, "the destination VM is already adapting the guest; that step cannot be interrupted"
	}
	if !p.aborted {
		p.aborted = true
		p.paused = paused
		p.person = person && !paused
		close(p.wake)
	}
	c, pc, why := p.conn, p.pc, transfer.StoppedStep
	switch {
	case p.paused:
		why = transfer.PausedStep
	case p.person:
		why = transfer.PersonPausedStep
	}
	p.mu.Unlock()
	if c != nil {
		if pc != nil {
			c.SetWriteDeadline(time.Now().Add(sayStopWait))
			transfer.SayStopAs(pc, why)
		}
		c.Close()
	}
	return true, ""
}

// forceRelease runs the source's cleanup when the pass did not end by
// itself after an abort. The cleanup runs once (runPass guards it).
func (p *passCtl) forceRelease() bool {
	p.mu.Lock()
	f := p.release
	p.detached = true
	p.mu.Unlock()
	if f != nil {
		f()
	}
	return f != nil
}

// opening: the pass has not registered how to release its source yet, so
// the source is still being opened and there is nothing to release. Or its
// services are being stopped (services): no other copy begins beside that,
// and they are started again when it has ended.
func (p *passCtl) opening() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.release == nil || p.services
}

func (p *passCtl) servicesStop(on bool) {
	p.mu.Lock()
	p.services = on
	p.mu.Unlock()
}

func (p *passCtl) servicesStopping() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.services
}

// stopOutcome waits for a stopped pass and says how it ended: "ended" (by
// itself: it released its source and reports itself), "released" (it hung
// in a read; its source was released here), or "unopened" (it still hung in
// opening its source after openGrace: there was nothing to release; what
// the opening still makes is released when it returns, by setRelease).
// stillOpening is called once when the wait goes on because the source is
// being opened, or services are being stopped. A stop used to say "the source was released anyway" 20 s
// after it was asked while a shadow copy was still being made, with nothing
// released yet, and the agent took the next copy beside it (the lab,
// 2026-12-05).
func stopOutcome(p *passCtl, grace, open time.Duration, stillOpening func()) string {
	select {
	case <-p.done:
		return "ended"
	case <-time.After(grace):
	}
	if p.opening() {
		if stillOpening != nil {
			stillOpening()
		}
		select {
		case <-p.done:
			return "ended"
		case <-time.After(open):
		}
	}
	// It reads no more and releases the source itself: a merge of its checkpoint's
	// files can take minutes, and has limits of its own. Once more after that: the
	// copy says then how it ended, and what is left on the source.
	for free := releasesNow(); free; {
		free = releasesNow()
		select {
		case <-p.done:
			return "ended"
		case <-time.After(grace):
		}
	}
	if p.forceRelease() {
		return "released"
	}
	return "unopened"
}

func (p *passCtl) isDetached() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.detached
}

// sleep waits d; false when the pass was stopped meanwhile.
func (p *passCtl) sleep(d time.Duration) bool {
	if p == nil {
		time.Sleep(d)
		return true
	}
	select {
	case <-p.wake:
		return false
	case <-time.After(d):
		return true
	}
}
