package manager

// One gate between a collector's update and the copies of its readers,
// both ways (seen on the lab: an update decided while nothing ran replaced
// the collector in the middle of a cutover's final pass).
//
//   - While an update of the collector is under way, no copy of its readers
//     starts: it waits ("the collector ... is being updated"). Before the
//     update has touched the collector VM, a copy that waited
//     collectorWaitMax starts on the old collector and the update is put
//     off; a cutover never waits for that: it puts the update off at once.
//   - The update does not touch the collector VM (its point of no return,
//     before "remove") while a copy of its readers runs, or a cutover of one
//     of them is asked for or planned within cutoverSoonWindow. It is put
//     off instead: the new ISO is deleted, the collector runs on as before,
//     and the automatic update tries again later.
//   - After the point of no return, copies and cutovers wait for the
//     collector to be back (or for the update to fail).

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
)

var (
	// collectorWaitMax: how long a copy waits for an update that has not
	// touched the collector VM yet.
	collectorWaitMax = 10 * time.Minute
	// cutoverSoonWindow: a cutover planned within this keeps the
	// collector as it is.
	cutoverSoonWindow = 30 * time.Minute
	// collectorPutOffFor: an update put off is not tried again by itself
	// before this.
	collectorPutOffFor = 15 * time.Minute
)

// readerCollector: the connection and collector a source reads through.
// m.mu held.
func (m *Manager) readerCollector(src *Node) (*Connection, *Collector) {
	if src == nil || src.Via == "" {
		return nil, nil
	}
	for _, c := range m.Conns {
		if c.Collector != nil && c.Collector.Name == src.Via {
			return c, c.Collector
		}
	}
	return nil, nil
}

func updating(col *Collector) *CollectorUpdate {
	if col == nil || col.Update == nil || col.Update.State != "running" {
		return nil
	}
	return col.Update
}

// collectorGate: why a pass of j must wait for its collector's update ("":
// it may start). A cutover (cutover) puts off an update that has not
// touched the collector yet. m.mu held.
func (m *Manager) collectorGate(j *Job, src *Node, cutover bool) string {
	// waits: until the reader's place is back (collectorWaitTick).
	waits := func(why string) string {
		if !cutover && j.CollectorWait == nil {
			now := time.Now()
			j.CollectorWait = &now
			m.jt(j).Event(trace.Info, "copy.wait-collector", "this copy waits: "+why, nil)
		}
		return why
	}
	// A Hyper-V host service that is replacing its program (hostupdate.go).
	if why := m.hostUpdateGate(src); why != "" {
		return waits(why)
	}
	c, col := m.readerCollector(src)
	if col != nil && !cutover {
		if s := collectorPendingGate(c, col, j); s != "" {
			return s
		}
	}
	u := updating(col)
	if u == nil {
		j.CollectorWait = nil
		return ""
	}
	if u.committed {
		return waits(fmt.Sprintf("the collector %s of %s is being replaced by its update: the copy starts by itself when it reports in again", col.Name, c.Name))
	}
	if u.putOff != "" {
		j.CollectorWait = nil
		return "" // it will not touch the collector: copies go on the old one
	}
	if cutover {
		if u.putOff == "" {
			u.putOff = "the cutover of " + j.Name + " was asked for"
			m.jt(j).Event(trace.Info, "collector.update", fmt.Sprintf("the update of collector %s is put off: a cutover goes first", col.Name), trace.F{"collector": col.Name})
		}
		j.CollectorWait = nil
		return ""
	}
	now := time.Now()
	if j.CollectorWait == nil {
		j.CollectorWait = &now
		m.jt(j).Event(trace.Info, "copy.wait-collector", fmt.Sprintf("this copy waits: the collector %s of %s is being updated; it starts after the update, at the latest at %s on the old collector",
			col.Name, c.Name, clockAt(now.Add(collectorWaitMax))), trace.F{"collector": col.Name, "until": now.Add(collectorWaitMax).UTC()})
	}
	if now.Sub(*j.CollectorWait) >= collectorWaitMax {
		if u.putOff == "" {
			u.putOff = fmt.Sprintf("a copy of %s waited %s for it", j.Name, collectorWaitMax)
		}
		j.CollectorWait = nil
		return ""
	}
	return fmt.Sprintf("waits: the collector %s of %s is being updated; the copy starts after it, at the latest at %s on the old collector",
		col.Name, c.Name, clockAt(j.CollectorWait.Add(collectorWaitMax)))
}

// collectorKeep: why the collector must stay as it is now ("": it may be
// replaced). m.mu held.
func (m *Manager) collectorKeep(col *Collector, interrupt bool) string {
	if u := col.Update; u != nil && u.putOff != "" {
		return u.putOff
	}
	for _, j := range m.Jobs {
		s := m.Nodes[j.SourceNode]
		if s == nil || s.Via != col.Name || j.State == "done" {
			continue
		}
		soon := m.cutoverSoon(j)
		switch {
		case j.State == "cutover" || m.forCutover(j): // also a machine of a group that waits for its tier
			return "the cutover of " + j.Name + " runs"
		case j.State == "syncing" && !interrupt:
			return "a copy of " + j.Name + " runs through it"
		case soon != nil:
			return fmt.Sprintf("the cutover of %s is planned for %s", j.Name, clockAt(*soon))
		}
	}
	return ""
}

// cutoverSoon: the time of the planned cutover of j, its own or that of its application
// group, when it is near or past: what can wait then waits (nil: none is). m.mu held.
func (m *Manager) cutoverSoon(j *Job) *time.Time {
	if at := m.plannedAt(j); at != nil && j.State != "done" && at.Before(time.Now().Add(cutoverSoonWindow)) {
		return at
	}
	return nil
}

// collectorWaitTick starts the copies that waited for an update once it is
// over or their time is up. m.mu held.
func (m *Manager) collectorWaitTick() {
	for _, j := range m.Jobs {
		if j.CollectorWait == nil || j.Paused || j.busy != "" {
			continue
		}
		switch j.State {
		case "ready", "synced", "failed":
		default:
			j.CollectorWait = nil
			continue
		}
		src, since := m.Nodes[j.SourceNode], *j.CollectorWait
		if m.collectorGate(j, src, false) != "" {
			continue
		}
		if src != nil && src.Via != "" && !src.online() && time.Since(since) < collectorWaitMax {
			if _, _, hn, _ := m.readerHost(src); hn == nil || !hn.online() {
				j.CollectorWait = &since // neither has reported in since the manager's restart
				continue
			}
		}
		if err := m.startWaited(j); err != nil && !m.waitsOn(j) {
			j.noCutoverAfter()
			j.Detail = "the copy that waited for the collector could not start: " + err.Error()
			j.logStep(trace.Warn, "copy.wait-collector", trace.PhFail, j.Detail, nil)
			m.save()
		}
	}
}

// errCollectorGate: a cutover that must wait for its collector's update.
type errCollectorGate string

func (e errCollectorGate) Error() string { return string(e) }
