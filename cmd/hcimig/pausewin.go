package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// A paused source never waits on a retry (the lab, 2026-12-11).
//
// A final copy of a Linux machine read by its own agent pauses every write
// on it (its file systems are frozen) for as long as the copy reads. When
// the data connection to the new VM was refused or lost then, the copy
// used to try again as at any other time: twenty attempts over about a
// quarter of an hour, with the writes paused all along (a `touch` on / hung
// for 4 min 46 s on the lab, until a person gave the cutover up; without a
// person the thaw guard's limit, up to an hour, would have ended it).
//
// Now a lost connection while the writes are paused gets one short window
// to come back (pausedReconnect). It is told to the manager at once. When
// the window passes without a working connection:
//   - the copy had not stored every disk yet: the writes are let go on at
//     once and this final copy ends as failed (nothing is adapted). The
//     manager treats it as a final copy that lost its connection: it tries
//     again by its own rules, and each new try is a new final copy with a
//     new pause;
//   - every disk was stored already and the pause was kept on purpose (the
//     pause held until the source is off the network): the writes are let
//     go on, the manager is told the pause is not kept, and the copy goes
//     on fetching the new VM's answer as before (it reads nothing more).
//
// The window counts from when the new VM was last heard on the connection
// (its pings come every 15 s, its answers more often), not from when this
// side noticed the loss: while the writes are paused the connection is
// watched tightly (proto.Conn.Tighten: pings every 5 s, a call that makes
// no progress for 20 s fails, on Linux the kernel gives up on data not
// acknowledged for 10 s), so the loss is noticed within about 20 s, and
// the writes go on at most about 30 s after the link went silent, not 30 s
// after a 60 s idle time (the lab, release 141: 1 min 44 s).
//
// Only the new VM's own answer ends a window, not a connection: a relay takes
// each one and passes the handshake, and gives up after 20 s when no new VM is
// there. Until 2026-12-24 every such try began a window anew, and the writes
// stayed paused through all twenty.
//
// No pause starts without a link (connectfirst.go): a final copy that
// pauses the writes connects to the new VM and passes the handshake (a
// round trip) first, and pauses only then.
//
// Why 30 s: long enough for a link that drops for a moment, a switch port
// that flaps, a connection reset that is answered by a new one at once (the
// reconnects seen on the lab came back within seconds or not at all), and
// short enough that the programs on the source wait no longer than a final
// copy of a busy machine pauses them anyway. A database's clients wait 30 s
// or more on a commit before they give up; a quarter of an hour they do not.

// pausedReconnect: how long a lost connection may take to come back while
// the source's writes are paused.
var pausedReconnect = 30 * time.Second

// pausedRetryStep: the pause between two attempts in that window.
var pausedRetryStep = 2 * time.Second

// pausedLostText starts the error of a final copy ended so; the manager
// knows it by transfer.PausedLostText.
const pausedLostText = transfer.PausedLostText

// pauseWatch: this pass paused the source's writes, and whether they still
// are. nil: nothing is paused for this pass.
type pauseWatch struct {
	mu       sync.Mutex
	since    time.Time
	released bool
	release  func() // lets the writes go on (the pass's own release; harmless twice)
	lostAt   time.Time
	told     bool
	conn     *proto.Conn // the data connection in use (watched tightly while paused)
}

// writesPaused counts the pauses of this machine's writes that are in place
// now, also one kept after its copy (hold.go).
var writesPaused int32

// writesArePaused: nothing may wait for a write to this machine's disks now.
func writesArePaused() bool { return atomic.LoadInt32(&writesPaused) > 0 }

func newPauseWatch(release func()) *pauseWatch {
	p := &pauseWatch{release: release, released: true}
	p.begin()
	return p
}

// begin notes that the writes are paused from now on. The pause of a final
// copy comes at its end where the writes are recorded until then
// (settling.go): until then the watch only knows the connection.
func (p *pauseWatch) begin() {
	p.mu.Lock()
	if p.released {
		atomic.AddInt32(&writesPaused, 1)
	}
	p.released, p.since, p.lostAt, p.told = false, time.Now(), time.Time{}, false
	c := p.conn
	p.mu.Unlock()
	if c != nil {
		c.Tighten()
	}
}

// paused: the writes are still paused by this pass.
func (p *pauseWatch) paused() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.released
}

// gone notes that the pass let the writes go on (its release ran): the
// connection is watched as usual again.
func (p *pauseWatch) gone() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if !p.released {
		atomic.AddInt32(&writesPaused, -1)
	}
	p.released = true
	c := p.conn
	p.mu.Unlock()
	if c != nil {
		c.Loosen()
	}
}

// use: pc is the data connection from now on; while the writes are paused
// it is watched tightly.
func (p *pauseWatch) use(pc *proto.Conn) {
	if p == nil || pc == nil {
		return
	}
	p.mu.Lock()
	p.conn = pc
	paused := !p.released
	p.mu.Unlock()
	if paused {
		pc.Tighten()
	}
}

// wasReleased: the writes were let go on before the pass ended.
func (p *pauseWatch) wasReleased() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.released
}

// lost is called after an attempt that did not get through while the writes
// are paused; brought: the attempt brought something new across (the
// window starts again); heard: when the new VM was last heard on the
// connection that was lost (zero: not known). The window counts from then,
// but not from before the pause. It says how long the next wait may be
// (left <= 0: the window is over).
func (p *pauseWatch) lost(lt *trace.Logger, target string, err error, brought bool, now, heard time.Time) (left time.Duration) {
	p.mu.Lock()
	if p.lostAt.IsZero() || brought {
		p.lostAt = now
		if !heard.IsZero() && heard.Before(now) {
			p.lostAt = heard
			if heard.Before(p.since) {
				p.lostAt = p.since
			}
		}
	}
	first := !p.told
	p.told = true
	since, lostAt := p.since, p.lostAt
	p.mu.Unlock()
	if first {
		lt.Event(trace.Warn, "connect", fmt.Sprintf("the connection to the new VM (%s) is refused or lost while this machine's writes are paused for the final copy (since %s): it is tried again for %s at most, counted from when the new VM was last heard (%s), then the writes are let go on and this final copy ends",
			target, since.UTC().Format("15:04:05 UTC"), pausedReconnect, lostAt.UTC().Format("15:04:05 UTC")), trace.F{"target": target, "error": errText(err), "paused_since": since.UTC(), "last_heard": lostAt.UTC(), "window_s": int(pausedReconnect.Seconds())})
	}
	return pausedReconnect - now.Sub(lostAt)
}

// withinWindow: d, but not beyond the end of the window (zero: none). Never 0,
// which would mean without a limit.
func withinWindow(d time.Duration, ends time.Time) time.Duration {
	if left := time.Until(ends); !ends.IsZero() && left < d {
		if left < time.Millisecond {
			left = time.Millisecond
		}
		return left
	}
	return d
}

// reached: the new VM answered an attempt; a later loss has its own window.
func (p *pauseWatch) reached() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.lostAt, p.told = time.Time{}, false
	p.mu.Unlock()
}

// letGo lets the writes go on now, says so, and returns the error the
// final copy ends with (stored: every disk was stored already; the copy
// then goes on only to fetch the answer and the error is nil).
func (p *pauseWatch) letGo(lt *trace.Logger, lastErr error, stored bool) error {
	p.mu.Lock()
	since := p.since
	p.mu.Unlock()
	paused := time.Since(since).Round(time.Second)
	if stored {
		lt.Event(trace.Warn, "source.thaw", fmt.Sprintf("this machine's writes go on now (paused for %s): the connection to the new VM did not come back within %s. Every disk was stored before; the pause is not kept until this machine is off the network, and what is written here from now on is not on the new VM if the cutover goes on",
			paused, pausedReconnect), trace.F{"paused_s": int(paused.Seconds()), "why": "connection lost while paused", "error": errText(lastErr)})
		p.release()
		p.gone()
		return nil
	}
	err := fmt.Errorf("%s (%s) and did not come back within %s: the writes were let go on after %s and this final copy ends, nothing is adapted. A new final copy pauses them again: %v",
		pausedLostText, since.UTC().Format("15:04:05 UTC"), pausedReconnect, paused, lastErr)
	lt.Event(trace.Warn, "source.thaw", fmt.Sprintf("this machine's writes go on now (paused for %s): the connection to the new VM did not come back within %s, so this final copy ends", paused, pausedReconnect),
		trace.F{"paused_s": int(paused.Seconds()), "why": "connection lost while paused", "error": errText(lastErr)})
	p.release()
	p.gone()
	return err
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
