package manager

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/trace"
)

// The readers the manager runs itself (a connection without a collector).
//
// One that ends by itself is started again after a pause that grows, as a
// collector does with its readers. Until 2026-12-24 it was not: a reader
// that crashed or was killed, or a manager that started while the vCenter
// was still down after a power cut, left its machines offline until a
// person signed in to the connection again or restarted the manager; in a
// cutover the source was off by then. Not with a sign-in the platform
// refused: trying it again and again locks the account out. The connection
// says so, and its readers come back when the platform takes a sign-in.

// How long such a reader waits: readerPauseMin, doubling up to
// readerPauseMax; one that ran for readerStable starts again from the first.
var (
	readerPauseMin = 5 * time.Second
	readerPauseMax = 5 * time.Minute
	readerStable   = 10 * time.Minute
)

func childKey(conn, vm string) string { return conn + "/" + vm }

// readerEnded: the process of ch is over. err: what waiting for it gave;
// last: the last line it wrote.
func (m *Manager) readerEnded(ch *child, err error, last string) {
	conns.mu.Lock()
	ch.done = true
	ch.err = trace.Redact(collector.EndWords(err, last))
	mine, renew, said := conns.children[childKey(ch.conn, ch.vm)] == ch && !ch.quit, ch.renew, ch.err
	conns.mu.Unlock()
	switch {
	case !mine: // no longer read, or the manager ends
		return
	case renew:
		m.ResumeLocal(ch.conn)
		return
	case strings.Contains(last, collector.RefusedMark):
		m.tr.Event(trace.Warn, "connection", fmt.Sprintf("agentless source for VM %s ended: %s", ch.vm, said), trace.F{"vm": ch.vm, "connection": ch.conn, "error": said})
		m.mu.Lock()
		c := m.Conns[ch.conn]
		newer := c != nil && c.password != "" && c.password != ch.password // signed in again meanwhile
		if c != nil && !newer {
			m.signInNote(c, &readerRefused{said})
		}
		m.mu.Unlock()
		if newer {
			m.ResumeLocal(ch.conn)
		}
		return
	}
	m.readerLater(ch)
}

// readerRefused: a reader's word that the platform refused the sign-in.
type readerRefused struct{ text string }

func (e *readerRefused) Error() string { return e.text }

// readerLater has the reader of ch started again after its pause.
func (m *Manager) readerLater(ch *child) {
	conns.mu.Lock()
	if time.Since(ch.started) >= readerStable {
		ch.tries = 0
	}
	pause := readerPauseMin
	for i := 0; i < ch.tries && pause < readerPauseMax; i++ {
		pause *= 2
	}
	if pause > readerPauseMax {
		pause = readerPauseMax
	}
	ch.tries++
	said, full, first := ch.err, ch.full, false
	if full && time.Since(conns.fullSaid) >= time.Hour {
		conns.fullSaid, first = time.Now(), true // said once for all that wait
	}
	conns.mu.Unlock()
	switch {
	case !full:
		m.tr.Event(trace.Warn, "connection", fmt.Sprintf("agentless source for VM %s ended (%s): it is started again in %s", ch.vm, said, pause.Round(time.Second)),
			trace.F{"vm": ch.vm, "connection": ch.conn, "error": said, "retry_in_s": int64(pause.Seconds())})
	case first:
		m.tr.Event(trace.Warn, "connection", "VMs wait to be read: "+said, trace.F{"vm": ch.vm, "connection": ch.conn, "error": said})
	}
	time.AfterFunc(pause, func() { m.readerAgain(ch) })
}

// readerAgain starts the reader of ch again, unless it is not wanted any
// more, runs again already, or has no sign-in to run with: then it comes
// back with the connection's next sign-in (ResumeLocal).
func (m *Manager) readerAgain(ch *child) {
	conns.mu.Lock()
	mine := conns.children[childKey(ch.conn, ch.vm)] == ch && !ch.quit
	conns.mu.Unlock()
	if !mine {
		return
	}
	m.mu.Lock()
	c := m.Conns[ch.conn]
	wanted := false
	if c != nil && c.password != "" && c.Refused == nil {
		for _, v := range c.Local {
			wanted = wanted || v.VM == ch.vm
		}
	}
	m.mu.Unlock()
	if !wanted {
		return
	}
	if err := m.attachVM(c, ch.vm, ch.name); err != nil && !errors.Is(err, errAlreadyAdded) {
		var full *noRoomError
		conns.mu.Lock()
		ch.err, ch.full = trace.Redact(err.Error()), errors.As(err, &full)
		conns.mu.Unlock()
		m.readerLater(ch)
	}
}

var errAlreadyAdded = errors.New("this VM is already added")

// StopChildren ends the agentless sources when the manager exits.
func StopChildren() {
	conns.mu.Lock()
	defer conns.mu.Unlock()
	for _, ch := range conns.children {
		ch.quit = true
		if !ch.done && ch.cmd.Process != nil {
			ch.cmd.Process.Signal(os.Interrupt)
		}
	}
}

// readerSays: why the reader of VM ref of c does not run, as its collector or
// the manager's own start of it says; "" when nothing is known. m.mu held.
func (m *Manager) readerSays(c *Connection, ref string) (why string) {
	conns.mu.Lock()
	if ch := conns.children[childKey(c.Name, ref)]; ch != nil {
		why = ch.err
	}
	conns.mu.Unlock()
	if _, n := m.collectorOf(m.curConn(c)); n != nil {
		for _, s := range collectorStatus(n).VMs {
			if s.VM == ref {
				why = s.Error
			}
		}
	}
	return why
}

// readerKilled: the words for a reader of n that the system killed a short
// while ago ("" when it did not end that way): for the copy it ran, which
// otherwise only says that the connection was lost. Only these words are
// taken from the reader's end, never its last line: what a copy says
// decides whether it is tried again (retry.go). m.mu held.
func (m *Manager) readerKilled(n *Node) string {
	c := m.Conns[n.Conn]
	if c == nil || n.VMRef == "" {
		return ""
	}
	said := ""
	conns.mu.Lock()
	if ch := conns.children[childKey(c.Name, n.VMRef)]; ch != nil {
		said = ch.err
		if said == "" {
			said = ch.lastErr
		}
	}
	conns.mu.Unlock()
	if _, col := m.collectorOf(c); col != nil {
		for _, s := range collectorStatus(col).VMs {
			if s.VM == n.VMRef {
				said = s.LastError
			}
		}
	}
	if strings.HasPrefix(said, collector.KilledWords) {
		return collector.KilledWords
	}
	return ""
}
