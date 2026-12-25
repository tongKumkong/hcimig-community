package main

import (
	"fmt"
	"net"
	"strings"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// No pause without a link (the lab, release 141). A final copy of a Linux
// machine read by its own agent pauses the machine's writes (its file
// systems are frozen) when it opens the source, and used to connect to the
// new VM only after that. With the link down, the manager's automatic try
// of a final copy that had lost its connection froze the source again: its
// direct dial failed, it chose the relay, froze, and then waited on the
// relay's dial while the writes stood still (49 s on the lab).
//
// Now a pass whose opening pauses the writes connects first, in this order:
// connect (the direct address or the relay the manager's order chose),
// handshake (the token check, a round trip with the new VM's receiver),
// pause (open the source), copy. While no connection gets through, its
// attempts are those of any copy (they wait longer each time), and the
// writes are not touched. The first attempt of the copy then uses that
// connection; the receiver waits for the copy's first word for as long as
// the opening takes.
//
// Every path that pauses goes through here: a final copy, the manager's
// automatic try of one (a new final copy), one sent through the relay, the
// final copies of an application group. A Windows machine's shadow copy and
// a snapshot of a VM do not pause the system: they are not changed. A final
// copy that has services stopped for it or the network shut before it goes
// the same way.

// dataLink: a data connection made and authenticated before the source
// was opened.
type dataLink struct {
	c    net.Conn
	pc   *proto.Conn
	used bool
}

// closeUnused closes a link the copy did not take (the source could not be
// opened, the pass was stopped).
func (l *dataLink) closeUnused(ctl *passCtl) {
	if l == nil || l.used {
		return
	}
	l.used = true
	l.c.Close()
	passConnDone(l.c)
	ctl.setConn(nil)
}

// preDialFor: how long one attempt to connect before the pause may take.
var preDialFor = 20 * time.Second

// What waits for the first connection to the new VM.
const (
	beforePause    = "pause"
	beforeServices = "services" // the chosen services are stopped, and nothing is paused
	beforeNetwork  = "network"  // the network of this Windows is shut, and that alone
)

// connectBeforePause connects to the new VM and passes the handshake, with
// the attempts of an ordinary copy, before anything is paused. cs is the
// pass's connect step: ended here. what: what waits for the connection.
func connectBeforePause(lt *trace.Logger, target, job, token string, retries int, cs *trace.Span, ctl *passCtl, what string) (*dataLink, error) {
	waits, not, only, then := "this machine's writes are paused", "this machine's writes were not paused", "This machine's writes are not paused: they are paused only when the new VM has answered", "this machine's writes can be paused for the copy"
	switch what {
	case beforeServices:
		waits, not, only, then = "the chosen services are stopped", "no service was stopped", "The chosen services run: they are stopped only when the new VM has answered", "the chosen services can be stopped for the copy"
	case beforeNetwork:
		waits, not, only, then = "this machine's network is shut", "this machine's network was not shut", "This machine serves on: its network is shut only when the new VM has answered", "this machine's network is shut now, right before the copy"
	}
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if ctl.stopped() {
			if !cs.Ended() {
				cs.Skip("the pass was stopped by the operator before it connected; " + not)
			}
			return nil, errStopped
		}
		if interrupting() {
			if !cs.Ended() {
				cs.End(errInterrupted)
			}
			return nil, errInterrupted
		}
		if attempt > 0 {
			wait := time.Duration(attempt) * retryStep
			if wait > time.Minute {
				wait = time.Minute
			}
			logf("retrying in %s (attempt %d of %d), before %s: %v", wait, attempt, retries, waits, lastErr)
			lt.Event(trace.Warn, "connect", fmt.Sprintf("connection to %s lost or refused; retrying in %s (attempt %d of %d). %s", target, wait, attempt, retries, only),
				trace.F{"target": target, "attempt": attempt, "of": retries, "wait_s": int64(wait / time.Second), "error": lastErr.Error(), "before_pause": true})
			if !ctl.sleep(wait) {
				if !cs.Ended() {
					cs.Skip("the pass was stopped by the operator before it connected; " + not)
				}
				return nil, errStopped
			}
		}
		start := time.Now()
		c, fp, err := dataDial(target, preDialFor)
		if err != nil {
			lastErr = err
			continue
		}
		if !ctl.setConn(c) {
			c.Close()
			if !cs.Ended() {
				cs.Skip("the pass was stopped by the operator before it connected; " + not)
			}
			return nil, errStopped
		}
		if !passConn(c) {
			c.Close()
			ctl.setConn(nil)
			if !cs.Ended() {
				cs.End(errInterrupted)
			}
			return nil, errInterrupted
		}
		pc := proto.NewConn(c)
		if err := proto.ClientHandshake(pc, proto.RoleSender, job, token, fp); err != nil {
			c.Close()
			passConnDone(c)
			ctl.setConn(nil)
			cs.Set("attempts", attempt+1)
			return nil, cs.End(fmt.Errorf("handshake with %s: %v", target, err)) // wrong token or job: retrying will not help
		}
		mode, _ := cs.Fields()["mode"].(string)
		cs.Set("attempts", attempt+1)
		cs.Set("connected_to", target)
		cs.Set("handshake_ms", time.Since(start).Milliseconds())
		cs.Set("before_pause", true)
		cs.EndMsg(nil, fmt.Sprintf("connected to %s (%s); the new VM answered, so %s", target, mode, then))
		return &dataLink{c: c, pc: pc}, nil
	}
	err := fmt.Errorf("giving up after %d attempts (the first and %d retries) to reach the new VM: %v. %s", retries+1, retries, lastErr, strings.ToUpper(not[:1])+not[1:])
	if !cs.Ended() {
		cs.Set("attempts", retries+1)
		cs.End(err)
	}
	return nil, err
}
