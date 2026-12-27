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
//
// The final copy of a VM that is read through its platform connects beside
// the opening (connectBeside): there the VM is off by then.

// dataLink: a data connection made and authenticated before the source
// was opened, or while it was.
type dataLink struct {
	c    net.Conn
	pc   *proto.Conn
	took time.Duration // to make it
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

// refusedLink: the new VM answered and did not take the token or the job.
// Trying again does not help.
type refusedLink struct{ error }

// connectOnce makes one attempt to connect to the new VM and pass the
// handshake. errStopped: the pass was stopped meanwhile; errInterrupted:
// this program was.
func connectOnce(target, job, token string, ctl *passCtl) (*dataLink, error) {
	start := time.Now()
	c, fp, err := dataDial(target, preDialFor)
	if err != nil {
		return nil, err
	}
	if !ctl.setConn(c) {
		c.Close()
		return nil, errStopped
	}
	if !passConn(c) {
		c.Close()
		ctl.setConn(nil)
		return nil, errInterrupted
	}
	pc := proto.NewConn(c)
	if err := proto.ClientHandshake(pc, proto.RoleSender, job, token, fp); err != nil {
		c.Close()
		passConnDone(c)
		ctl.setConn(nil)
		return nil, refusedLink{fmt.Errorf("handshake with %s: %v", target, err)}
	}
	return &dataLink{c: c, pc: pc, took: time.Since(start)}, nil
}

// wayTries: after so many tries in a row that brought nothing across, a copy looks for another
// way to the new VM: a minute after a line began to swallow everything.
const wayTries = 3

// otherWay is another way than target to the new VM: another address of it, or the manager's
// relay where the job may use it. Only one over which the new VM itself answers: a relay takes
// the connection also while that is away. (A copy kept to the way it had begun with for all its
// tries, up to 21 minutes: trial, 2026-12-27.)
func (p *passCtl) otherWay(target, job, token string) (l *dataLink, way, mode string) {
	if p == nil {
		return nil, "", ""
	}
	for _, w := range p.ways {
		if w == target {
			continue
		}
		mode := "relay"
		if w != p.relay {
			mode = "direct"
			c, err := (&net.Dialer{Timeout: 4 * time.Second}).Dial("tcp", w)
			if err != nil {
				continue
			}
			c.Close()
		}
		switch l, err := connectOnce(w, job, token, p); err {
		case nil:
			return l, w, mode
		case errStopped, errInterrupted:
			return nil, "", ""
		}
	}
	return nil, "", ""
}

// wayBackAfter: a copy that goes through the manager's relay only because nothing got through to
// the new VM itself looks so long after that whether it can be reached again. A new VM that
// started again was mostly met at the relay first, and terabytes went through the manager from
// then on. wayBackMost: the longest pause, for a line that takes connections and nothing else.
var (
	wayBackAfter = 5 * time.Minute
	wayBackMost  = time.Hour
)

// wayBackError ends a try through the relay: the new VM can be reached at addr again.
type wayBackError struct{ addr string }

func (e wayBackError) Error() string { return "the new VM can be reached at " + e.addr + " again" }

// GoesOn: no failure (transfer.GoesOn).
func (e wayBackError) GoesOn() string { return e.Error() + "; the copy goes on in a moment" }

// wentBack is the record's word on that.
func wentBack(addr string) string {
	return "the new VM answers at " + addr + " again: the copy goes on there, no longer through the manager relay"
}

// direct: an address of the new VM at which it takes a connection now, "" for none.
func (p *passCtl) direct() string {
	for _, w := range p.ways {
		if w == p.relay {
			continue
		}
		if c, _, err := dataDial(w, 4*time.Second); err == nil {
			c.Close()
			return w
		}
	}
	return ""
}

// watchBack is what a copy through the relay is watched by (SendOptions.Watch, was: what it had):
// it looks for the new VM itself every so often, and ends the try when it is found.
func (p *passCtl) watchBack(was func() error, every time.Duration) func() error {
	next, looking, found := time.Now().Add(every), false, make(chan string, 1)
	return func() error {
		if was != nil {
			if err := was(); err != nil {
				return err
			}
		}
		select {
		case w := <-found:
			if looking, next = false, time.Now().Add(every); w != "" {
				return wayBackError{w}
			}
		default:
			if !looking && time.Now().After(next) {
				looking = true
				go func() { found <- p.direct() }()
			}
		}
		return nil
	}
}

// connectBeside makes that one attempt while the source is opened. The
// channel gives the connection, or nil: then the copy connects as any other
// does, and says what is wrong. It is closed after that.
func connectBeside(target, job, token string, ctl *passCtl) <-chan *dataLink {
	link := make(chan *dataLink, 1)
	go func() {
		l, _ := connectOnce(target, job, token, ctl)
		link <- l
		close(link)
	}()
	return link
}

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
		l, err := connectOnce(target, job, token, ctl)
		switch err.(type) {
		case nil:
		case refusedLink:
			cs.Set("attempts", attempt+1)
			return nil, cs.End(err)
		default:
			if err == errStopped {
				if !cs.Ended() {
					cs.Skip("the pass was stopped by the operator before it connected; " + not)
				}
				return nil, err
			}
			if err == errInterrupted {
				if !cs.Ended() {
					cs.End(err)
				}
				return nil, err
			}
			lastErr = err
			continue
		}
		mode, _ := cs.Fields()["mode"].(string)
		cs.Set("attempts", attempt+1)
		cs.Set("connected_to", target)
		cs.Set("handshake_ms", l.took.Milliseconds())
		cs.Set("before_pause", true)
		cs.EndMsg(nil, fmt.Sprintf("connected to %s (%s); the new VM answered, so %s", target, mode, then))
		return l, nil
	}
	err := fmt.Errorf("giving up after %d attempts (the first and %d retries) to reach the new VM: %v. %s", retries+1, retries, lastErr, strings.ToUpper(not[:1])+not[1:])
	if !cs.Ended() {
		cs.Set("attempts", retries+1)
		cs.End(err)
	}
	return nil, err
}
