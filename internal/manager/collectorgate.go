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
	// A Hyper-V host service that is replacing its program (hostupdate.go).
	if why := m.hostUpdateGate(src); why != "" {
		if !cutover && j.collWait == nil {
			now := time.Now()
			j.collWait = &now
			m.jt(j).Event(trace.Info, "copy.wait-collector", "this copy waits: "+why, nil)
		}
		return why
	}
	c, col := m.readerCollector(src)
	if col != nil && !cutover {
		if s := collectorPendingGate(c, col, j); s != "" {
			return s
		}
	}
	u := updating(col)
	if u == nil {
		j.collWait = nil
		return ""
	}
	if u.committed {
		return fmt.Sprintf("the collector %s of %s is being replaced by its update (step %s): the copy starts by itself when it reports in again", col.Name, c.Name, u.Step)
	}
	if u.putOff != "" {
		j.collWait = nil
		return "" // it will not touch the collector: copies go on the old one
	}
	if cutover {
		if u.putOff == "" {
			u.putOff = "the cutover of " + j.Name + " was asked for"
			m.jt(j).Event(trace.Info, "collector.update", fmt.Sprintf("the update of collector %s is put off: a cutover goes first", col.Name), trace.F{"collector": col.Name})
		}
		j.collWait = nil
		return ""
	}
	now := time.Now()
	if j.collWait == nil {
		j.collWait = &now
		m.jt(j).Event(trace.Info, "copy.wait-collector", fmt.Sprintf("this copy waits: the collector %s of %s is being updated; it starts after the update, at the latest at %s on the old collector",
			col.Name, c.Name, now.Add(collectorWaitMax).Format("15:04")), trace.F{"collector": col.Name, "until": now.Add(collectorWaitMax).UTC()})
	}
	if now.Sub(*j.collWait) >= collectorWaitMax {
		if u.putOff == "" {
			u.putOff = fmt.Sprintf("a copy of %s waited %s for it", j.Name, collectorWaitMax)
		}
		j.collWait = nil
		return ""
	}
	return fmt.Sprintf("waits: the collector %s of %s is being updated (step %s); the copy starts after it, at the latest at %s on the old collector",
		col.Name, c.Name, u.Step, j.collWait.Add(collectorWaitMax).Format("15:04"))
}

// collectorKeep: why the collector must stay as it is now ("": it may be
// replaced). m.mu held.
func (m *Manager) collectorKeep(col *Collector, interrupt bool) string {
	if u := col.Update; u != nil && u.putOff != "" {
		return u.putOff
	}
	now := time.Now()
	for _, j := range m.Jobs {
		s := m.Nodes[j.SourceNode]
		if s == nil || s.Via != col.Name || j.State == "done" {
			continue
		}
		switch {
		case j.State == "cutover" || j.ThenCutover:
			return "the cutover of " + j.Name + " runs"
		case j.State == "syncing" && !interrupt:
			return "a copy of " + j.Name + " runs through it"
		case j.CutoverPlan != nil && j.CutoverPlan.Before(now.Add(cutoverSoonWindow)):
			return fmt.Sprintf("the cutover of %s is planned for %s", j.Name, j.CutoverPlan.Format("15:04"))
		}
	}
	return ""
}

// collectorWaitTick starts the copies that waited for an update once it is
// over or their time is up. m.mu held.
func (m *Manager) collectorWaitTick() {
	for _, j := range m.Jobs {
		if j.collWait == nil || j.Paused || j.busy != "" {
			continue
		}
		switch j.State {
		case "ready", "synced", "failed":
		default:
			j.collWait = nil
			continue
		}
		src := m.Nodes[j.SourceNode]
		if m.collectorGate(j, src, false) != "" {
			continue
		}
		if err := m.startPass(j, false); err != nil {
			m.jt(j).Event(trace.Warn, "copy.wait-collector", "the copy that waited for the collector could not start: "+err.Error(), nil)
		}
	}
}

// errCollectorGate: a cutover that must wait for its collector's update.
type errCollectorGate string

func (e errCollectorGate) Error() string { return string(e) }
