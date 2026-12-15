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
	"fmt"
	"time"

	"hcimig/internal/trace"
)

// readerWaitMax: how long a copy waits for a reader started again before
// it says so and gives up.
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
	if src == nil || src.Kind != "agent" || src.online() || src.Via == "" || src.VMRef == "" {
		return "", ""
	}
	c, col, hn, what := m.readerHost(src)
	if c == nil || col == nil || hn == nil || !hn.online() || col.State != "ready" {
		return "", fmt.Sprintf("the reader of this VM runs on %s, which is not reporting in: start hcimig there", what)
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
		m.tr.Done("collector.attach", fmt.Sprintf("VM %s (%s) handed again to %s: its reader was not reporting in", src.VMRef, src.Name, what),
			trace.F{"vm": src.VMRef, "name": src.Name, "connection": c.Name, "collector": col.Name, "node_id": hn.ID, "reader": src.ID})
		m.save()
	}
	return fmt.Sprintf("the reader of %s is started on %s again", src.Name, what), ""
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
		return trace.Warn, off + ". Its new VM can be made all the same; nothing is copied to it until the reader reports in"
	case started != "":
		return trace.Info, started + ": it was not reporting in. The first copy can start when it reports in"
	case src.VMRef != "" && src.Via == "":
		return trace.Warn, "the reader of this VM, which this manager runs itself, is not reporting in: add the VM again from its connection (Add a machine) to start it. Its new VM can be made all the same; nothing is copied to it until the reader reports in"
	}
	return trace.Warn, fmt.Sprintf("the agent on this source is not reporting in (last seen %s): start it again on the source. Its new VM can be made all the same; nothing is copied to it until the agent reports in", src.LastSeen.UTC().Format("2006-01-02 15:04 MST"))
}

// readerWaitTick starts the copies that wait for a reader started again,
// once it reports in, and gives up after readerWaitMax. m.mu held.
func (m *Manager) readerWaitTick() {
	for _, j := range m.Jobs {
		if j.readerWait == nil || j.Paused || j.busy != "" {
			continue
		}
		switch j.State {
		case "ready", "synced", "failed":
		default:
			j.readerWait = nil
			continue
		}
		src := m.Nodes[j.SourceNode]
		if src != nil && src.online() {
			j.readerWait = nil
			if err := m.startPass(j, false); err != nil {
				m.jt(j).Event(trace.Warn, "source.reader", "the reader reported in, but the copy that waited for it could not start: "+err.Error(), nil)
			} else {
				j.logStep(trace.Info, "source.reader", trace.PhOK, "the reader reported in: the copy that waited for it starts", nil)
			}
			continue
		}
		if time.Since(*j.readerWait) < readerWaitMax {
			continue
		}
		j.readerWait = nil
		what := "its host or collector"
		if src != nil && src.Via != "" {
			_, _, _, what = m.readerHost(src)
		}
		j.Detail = fmt.Sprintf("the reader of this VM did not report in within %s of being started on %s again: look at hcimig there, then copy again", readerWaitMax, what)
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
			return fmt.Errorf("the reader of this VM, which this manager runs itself, is not reporting in: add the VM again from its connection (Add a machine) to start it")
		}
		return fmt.Errorf("the source agent is not reporting in; start it again on the source")
	case final:
		return fmt.Errorf("%s: the final copy can start when it reports in (usually within a minute)", started)
	}
	why := started + ": the copy starts when it reports in"
	if j.readerWait == nil {
		now := time.Now()
		j.readerWait = &now
		j.logStep(trace.Info, "source.reader", trace.PhStart, why, trace.F{"reader": src.ID, "via": src.Via})
	}
	j.Detail = why
	m.save()
	return nil
}
