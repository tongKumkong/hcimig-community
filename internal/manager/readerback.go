package manager

// The reader of a VM read through a Hyper-V host or a collector, when it
// does not report in.
//
// Such a reader is started by its host or collector, which keeps it
// running while the VM is on its list. The list is given back to a host
// only when it enrols as a new host, and only for migrations that are not
// finished (kinds.go). A VM whose reader was not given back could be set
// up again without a word, got a new VM on the destination, and was never
// copied to: "copy now" answered "the source agent is not reporting in;
// start it again on the source", where nothing is to be started (the lab,
// 2026-12-11: a Hyper-V guest whose reader had been offline for 3 days
// while its host reported in).
//
// Now, when a job is set up for such a VM, a copy is asked of it, or a
// batch finds it already there, the manager asks its host or collector to
// start the reader (the attach a VM added in the console gets), and the
// copy starts when the reader reports in. When the host or collector does
// not report in either, that is what is said, naming it.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/trace"
)

// readerWaitMax: how long a copy waits for a reader started again before
// it says so.
var readerWaitMax = 15 * time.Minute

// readerHost: the connection, collector (or Hyper-V host) and its node of
// a source read through one (Via), and how it is named in a sentence.
// col and hn nil: not known (any more). m.mu held.
func (m *Manager) readerHost(src *Node) (c *Connection, col *Collector, hn *Node, what string) {
	c, col = m.readerCollector(src)
	if c == nil {
		c = m.sourceConn("", src.Via)
	}
	if c != nil && col == nil {
		col = c.Collector
	}
	name := src.Via
	if col != nil {
		_, hn = m.collectorOf(c)
		name = col.Name
	}
	what = fmt.Sprintf("the collector %q", name)
	if (c != nil && c.Kind == "hyperv") || (hn != nil && hn.Kind == "hyperv-host") {
		what = fmt.Sprintf("the Hyper-V host %q", name)
	}
	return c, col, hn, what
}

// readerBack is for a source whose reader does not report in. Read through
// a host or collector that reports in, that one is asked to start it again
// and started is the line for the record; when the host or collector does
// not report in either, hostOff says so and what to do. Both "" for a
// source that reports in, or that is not read through one. m.mu held.
func (m *Manager) readerBack(src *Node) (started, hostOff string) {
	if src != nil && src.putBack() {
		return "", putBackSaid(src)
	}
	if src != nil && src.VMRef != "" && !src.online() && m.Conns[src.Conn] != nil {
		if why := m.readerSays(m.Conns[src.Conn], src.VMRef); strings.HasPrefix(why, collector.NoRoomWords) {
			return "", "the reader of this VM does not run: " + why
		}
	}
	if src != nil && src.Rest != nil {
		// Ended with its finished migration: readerRestTick starts it again.
		c := m.Conns[src.Conn]
		switch {
		case c == nil:
			return "", readerNoConn
		case c.Kind != "hyperv" && (c.password == "" || c.Refused != nil):
			return "", fmt.Sprintf(readerNoSignIn, c.Name)
		case src.wokenErr != "":
			return "", "the reader of this VM could not be started again: " + src.wokenErr
		}
		return fmt.Sprintf("the reader of %s, which was ended after its last migration, is started again", src.Name), ""
	}
	if src == nil || src.Kind != "agent" || src.online() || src.VMRef == "" {
		return "", ""
	}
	if src.Via == "" {
		m.goneSooner(src)
		return "", ""
	}
	m.followVM(src)
	c, col, hn, what := m.readerHost(src)
	if c == nil || col == nil || hn == nil || !hn.online() || col.State != "ready" {
		return "", fmt.Sprintf("the reader of this VM runs on %s, which is not reporting in"+lookThere, what)
	}
	if c.needsPin() {
		return "", c.pinText()
	}
	if !col.wants(src.VMRef) {
		col.VMs = append(col.VMs, CollectorVM{VM: src.VMRef, Name: src.Name})
	}
	if col.sent == nil {
		col.sent = map[string]time.Time{}
	}
	if time.Since(col.sent[src.VMRef]) >= 2*time.Minute {
		col.sent[src.VMRef] = time.Now()
		m.enqueue(hn, Command{Cmd: "attach", Attach: m.attachSpec(c, src.VMRef, src.Name)})
		m.tr.Done("collector.attach", fmt.Sprintf("%[3]s is asked again to read VM %[1]s (%[2]s): its reader was not reporting in", src.VMRef, src.Name, what),
			trace.F{"vm": src.VMRef, "name": src.Name, "connection": c.Name, "collector": col.Name, "node_id": hn.ID, "reader": src.ID})
		m.save()
	}
	return fmt.Sprintf("the reader of %s is started on %s again", src.Name, what), ""
}

// Why a VM whose reader does not report in is not read, and who is to do
// something about it.
const (
	readerNoConn   = "the connection this VM was read through has been removed from hcimig: add the connection and the VM again"
	readerNoSignIn = "this VM is not read, because hcimig has no sign-in that %s takes: sign in again on that connection's card"
	untilItReports = ". Its new VM can be made all the same; nothing is copied until it reports in"
)

// ownReaderOff: the same for a VM this manager reads itself (localreaders.go
// starts such a reader again until the platform refuses the sign-in).
// m.mu held.
func (m *Manager) ownReaderOff(src *Node) string {
	c := m.Conns[src.Conn]
	switch {
	case c == nil:
		return readerNoConn
	case c.password == "" || c.Refused != nil:
		return fmt.Sprintf(readerNoSignIn, c.Name)
	}
	return fmt.Sprintf(readerSilent+". hcimig starts it again by itself; if this lasts, the card of the connection %s says why", c.Name)
}

// readerOffNote: the line said when a job is set up for a source whose
// reader does not report in (before its new VM is made); "" when it
// reports in. m.mu held.
func (m *Manager) readerOffNote(src *Node) (level, msg string) {
	if src == nil || src.online() {
		return "", ""
	}
	started, off := m.readerBack(src)
	switch {
	case off != "":
		return trace.Warn, off + untilItReports
	case started != "":
		return trace.Info, started + ": it was not reporting in. The first copy can start when it reports in"
	case src.VMRef != "" && src.Via == "":
		return trace.Warn, m.ownReaderOff(src) + untilItReports
	}
	return trace.Warn, fmt.Sprintf("this source is not reporting in (last heard from %s): check that it is on and that hcimig runs on it", src.LastSeen.UTC().Format("2006-01-02 15:04 MST")) + untilItReports
}

// readerStarts ends the line of a copy that waits for its reader.
const readerStarts = ": the copy starts when it reports in"

// readerWaitTick starts the copies that wait for a reader started again,
// once it reports in. After readerWaitMax it is said what to look at, and one
// that a cutover waits for is given up; any other waits on (waitsOn). m.mu held.
func (m *Manager) readerWaitTick() {
	for _, j := range m.Jobs {
		if j.ReaderWait == nil || j.Paused || j.busy != "" {
			continue
		}
		switch j.State {
		case "ready", "synced", "failed":
		default:
			j.ReaderWait = nil
			continue
		}
		src := m.Nodes[j.SourceNode]
		if src != nil && src.online() {
			j.ReaderWait = nil
			if err := m.startWaited(j); err != nil && m.waitsOn(j) {
				// Its new VM is away now.
			} else if err != nil {
				j.noCutoverAfter()
				j.Detail = "the reader reported in, but the copy that waited for it could not start: " + err.Error()
				j.logStep(trace.Warn, "source.reader", trace.PhFail, j.Detail, nil)
				m.save()
			} else {
				line := "the reader reported in"
				if j.State == "syncing" { // or it waits in a line, which says for what
					line += ": the copy that waited for it starts"
				}
				j.logStep(trace.Info, "source.reader", trace.PhOK, line, nil)
			}
			continue
		}
		if time.Since(*j.ReaderWait) < readerWaitMax {
			continue
		}
		j.ReaderWait = nil
		what := "its host or collector"
		if src != nil && src.Via != "" {
			_, _, _, what = m.readerHost(src)
		}
		late := fmt.Sprintf("the reader of this VM did not report in within %s of being started on %s again: check that hcimig runs there", roundMin(readerWaitMax), what)
		if m.waitsOn(j) {
			j.logStep(trace.Warn, "source.reader", trace.PhFail, late+". Its copy starts by itself when it is back", nil)
			continue
		}
		again := "copy again"
		if j.ThenCutover {
			again = "cut over again: the cutover that was to follow that copy is not started" // nor after a copy asked for later
		}
		j.noCutoverAfter()
		j.Detail = late + ", then " + again
		j.logStep(trace.Warn, "source.reader", trace.PhFail, j.Detail, nil)
		m.save()
	}
}

// readerOff: why a copy of j cannot start because its source's reader
// does not report in, or nil when the copy waits for a reader started
// again (it starts when the reader reports in). m.mu held.
func (m *Manager) readerOff(j *Job, src *Node, final bool) error {
	started, off := m.readerBack(src)
	switch {
	case off != "":
		return fmt.Errorf("%s", off)
	case started == "":
		if src != nil && src.VMRef != "" && src.Via == "" {
			return errors.New(m.ownReaderOff(src))
		}
		return errors.New("the source is not reporting in: check that it is on and that hcimig runs on it")
	case final:
		return fmt.Errorf("%s: the final copy can start when it reports in (usually within a minute)", started)
	}
	why := started + readerStarts
	if j.ReaderWait == nil {
		now := time.Now()
		j.ReaderWait = &now
		j.logStep(trace.Info, "source.reader", trace.PhStart, why, trace.F{"reader": src.ID, "via": src.Via})
	}
	j.Detail = why
	m.save()
	return nil
}
