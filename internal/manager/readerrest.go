package manager

// The reader of a machine whose migration is finished.
//
// A VM that is read through its platform has a reader: a program of its own on
// the manager, the collector or the Hyper-V host, with its own sign-in at the
// platform. It ran until a person removed the machine: after a wave of 300 the
// 300 programs waited on (23 MiB each) for nothing, and the next wave found the
// collector full.
//
// Now it ends readerRestAfter after its migration, when nothing is left to do
// on the source. The machine stays in the list. When its migration is not
// finished any more (a person goes back), it gets a new one, or its source is
// to be shut down after all (oldoff.go), its reader is started again, as for a VM
// that is added.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/trace"
)

const (
	// readerRestAfter: how long a reader stays after the migration's end, and
	// after its own start: who adds a finished machine again has this long to
	// set it up.
	readerRestAfter = time.Hour
	// readerWakeAgain: one that was started again and does not report is
	// started once more after this.
	readerWakeAgain = 2 * time.Minute
	// readerEnds: one that still reports so long after the order to end did
	// not get it.
	readerEnds = 2 * time.Minute
)

// readerRestTick ends the readers nobody needs and starts those again that are
// needed after all. m.mu held.
func (m *Manager) readerRestTick() {
	now := m.now()
	var open map[string]bool // sources with a migration that is not finished
	for _, n := range m.Nodes {
		if n.Kind != "agent" || n.VMRef == "" || n.AgentFiles != nil {
			continue
		}
		c, j := m.Conns[n.Conn], m.Jobs[n.JobID]
		if c == nil || c.Kind == "hci" || n.Rest == nil && (j == nil || j.State != "done") {
			continue
		}
		if open == nil {
			open = map[string]bool{}
			for _, o := range m.Jobs {
				if o.State != "done" {
					open[o.SourceNode] = true
				}
			}
		}
		switch over := j != nil && j.State == "done" && !open[n.ID] && !j.Old.atWork(); {
		case n.Rest != nil && !over && n.LastSeen.Sub(*n.Rest) > readerEnds:
			// The order to end it was lost (the manager was started again
			// just then): it still runs, and would not report anew.
			n.Rest = nil
		case n.Rest != nil && !over:
			m.readerWake(c, n, now)
		case n.Rest == nil && over && j.busy == "" && (j.SCP == nil || j.SCP.State == "done") && j.SourceLeft == nil && j.LeftAgain == nil &&
			now.Sub(doneAt(j)) >= readerRestAfter && (n.restSoon || now.Sub(n.startedAt) >= readerRestAfter):
			m.readerRest(c, n, j, now)
		}
	}
}

// readerRest ends the reader of n. m.mu held.
func (m *Manager) readerRest(c *Connection, n *Node, j *Job, now time.Time) {
	if col, hn := m.collectorOf(c); col != nil && n.Via == col.Name && (hn == nil || !hn.online()) {
		return // nobody there to end it: when its collector or host reports
	}
	at := now.UTC()
	n.Rest, n.woken, n.wokenErr, n.restSoon = &at, time.Time{}, "", false
	m.endReader(c, n.VMRef)
	j.logStep(trace.Info, "source.reader-end", trace.PhOK, fmt.Sprintf("the migration is finished and nothing is left to do on the source: its reader was ended, which gives its memory and its sign-in at %s back. It is started again by itself when it is needed", c.Name),
		trace.F{"vm": n.VMRef, "connection": c.Name, "via": n.Via})
	m.save()
}

// readerWake has the reader of n started again. It is there when it reports
// (register). m.mu held.
func (m *Manager) readerWake(c *Connection, n *Node, now time.Time) {
	if c.Kind == "hyperv" {
		// The VM may have moved while nobody read it.
		if m.followVM(n); m.Conns[n.Conn] != nil {
			c = m.Conns[n.Conn]
		}
	}
	if m.readAs(n) {
		return
	}
	again := readerWakeAgain
	if strings.Contains(m.readerSays(c, n.VMRef), collector.GoneMark) {
		again = readerGoneMax
	}
	if now.Sub(n.woken) < again || c.Kind != "hyperv" && (c.password == "" || c.Refused != nil) {
		return // without a sign-in: as soon as the connection has one
	}
	if n.woken.IsZero() {
		m.tr.Event(trace.Info, "source.reader", fmt.Sprintf("the reader of %s, which was ended after its migration, is needed again: it is started", n.Name),
			trace.F{"vm": n.VMRef, "connection": c.Name})
	}
	n.woken = now
	ref, name := n.VMRef, n.Name
	go func() {
		err := m.attachVM(c, ref, name)
		m.mu.Lock()
		defer m.mu.Unlock()
		if err == nil || errors.Is(err, errAlreadyAdded) {
			n.wokenErr = ""
			return
		}
		if said := trace.Redact(err.Error()); n.wokenErr != said {
			n.wokenErr = said
			m.tr.Event(trace.Warn, "source.reader", fmt.Sprintf("the reader of %s could not be started again: %s. hcimig tries again by itself", name, said),
				trace.F{"vm": ref, "connection": c.Name, "error": said})
		}
	}()
}

// readAs: the VM of n, whose reader was ended, is read already as another source: it was
// added once more under another name, for example after it was renamed on its platform. A
// VM has one reader, so that of n would never report in, and a migration of n waited for
// it for ever (the lab, 27 December). It goes on with the source that is read. When that
// one has a migration of its own, this is said. m.mu held.
func (m *Manager) readAs(n *Node) bool {
	var o *Node
	for _, x := range m.Nodes {
		if x != n && x.Kind == "agent" && x.Conn == n.Conn && x.VMRef == n.VMRef && x.Rest == nil && x.online() && (o == nil || x.ID < o.ID) {
			o = x
		}
	}
	if o == nil {
		return false
	}
	j := m.jobOfSource(n.ID)
	if j == nil {
		return true // nothing waits for it
	}
	if its := m.jobOfSource(o.ID); its != nil {
		n.wokenErr = fmt.Sprintf("this VM is read as %q for another migration, %q. Finish or delete that one first", o.Name, its.Name)
		return true
	}
	n.JobID, n.wokenErr = "", ""
	for _, d := range m.Jobs { // its last finished one, as before j
		if d.SourceNode == n.ID && d.State == "done" && (n.JobID == "" || doneAt(d).After(doneAt(m.Jobs[n.JobID]))) {
			n.JobID = d.ID
		}
	}
	j.SourceNode, o.JobID = o.ID, j.ID
	j.logStep(trace.Info, "source.reader", trace.PhOK, fmt.Sprintf("this VM is read already as %q, the name under which it was added once more: this migration goes on with that source", o.Name),
		trace.F{"node_id": o.ID, "was": n.ID, "vm": n.VMRef, "connection": n.Conn})
	m.save()
	return true
}

// noRoomError: the manager has no memory for one more reader of its own.
type noRoomError struct{ why string }

func (e *noRoomError) Error() string { return e.why }

// readerRoom looks at this computer's memory; tests replace it, with conns.mu
// held.
var readerRoom = collector.NoRoom

// readerRan: VM ref of c had a reader that reported in. It is started again
// whatever memory is free: a manager that was updated reads what it read
// before, a reader that ended by itself in a cutover comes back, and a person
// who goes back gets the source started. Not one that was ended with its
// migration and that no migration needs: the finished machines of a wave can be
// removed from the list all at once, and the copies of the next wave need the
// memory. m.mu held.
func (m *Manager) readerRan(c *Connection, ref string) bool {
	for _, n := range m.Nodes {
		if n.Conn == c.Name && n.Kind == "agent" && strings.EqualFold(n.VMRef, ref) && (n.Rest == nil || m.jobOfSource(n.ID) != nil) {
			return true
		}
	}
	return false
}

// readersFull: why the manager starts no further reader now (nil: it can).
// The first one always is.
func readersFull() error {
	conns.mu.Lock()
	running, fresh := 0, 0
	for _, ch := range conns.children {
		if !ch.done {
			running++
			if time.Since(ch.started) < collector.RoomSettles {
				fresh++
			}
		}
	}
	room := readerRoom
	conns.mu.Unlock()
	if running == 0 {
		return nil
	}
	if why := room(fresh, "the manager"); why != "" {
		return &noRoomError{why}
	}
	return nil
}

// readerWaits: a VM the manager reads itself finds no memory for its reader.
// The connection's card says so, and it is tried again (readerLater).
func (m *Manager) readerWaits(c *Connection, ref, name string, why error) {
	ch := &child{conn: c.Name, vm: ref, name: name, started: time.Now(), password: c.password, done: true, full: true, err: why.Error()}
	conns.mu.Lock()
	if conns.children == nil {
		conns.children = map[string]*child{}
	}
	conns.children[childKey(c.Name, ref)] = ch
	conns.mu.Unlock()
	m.readerLater(ch)
}
