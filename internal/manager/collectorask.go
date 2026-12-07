package manager

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// A person's update or removal of a collector (round 7).
//
// The automatic update already waited for the copies of the collector's
// readers (collectorgate.go). One asked by a person did not: on the lab a
// collector was replaced 40 s into a copy through it, because the CLI's
// --yes also meant "interrupt". Now both the update and the removal asked
// by a person, while copies run through the collector, a cutover runs or
// one is planned within 30 minutes:
//
//   - are refused with a sentence that names the machines;
//   - with wait, are kept as pending and done by the manager as soon as
//     nothing holds them back; new copies of that collector are held
//     meanwhile, for at most collectorWaitMax after the request (then they
//     start on the collector as it is, and the request keeps waiting);
//   - with force, go ahead over running copies (they fail, are retried by
//     themselves once the collector is back); never over a cutover that
//     runs or is planned within 30 minutes.

// CollectorPending: an update or removal asked with wait.
type CollectorPending struct {
	Action string    `json:"action"` // update | remove
	Asked  time.Time `json:"asked"`
	// Why: what it waits for now, in words ("" once nothing does).
	Why string `json:"why,omitempty"`
}

// errCollectorBusy: copies run through the collector (refused without
// wait or force).
type errCollectorBusy struct {
	jobs   []string
	action string // updated | removed
}

func (e errCollectorBusy) Error() string {
	n := len(e.jobs)
	names := e.jobs
	more := ""
	if len(names) > 10 {
		names, more = names[:10], fmt.Sprintf(" and %d more", n-10)
	}
	copies := "copies run"
	if n == 1 {
		copies = "copy runs"
	}
	return fmt.Sprintf("%d %s through this collector (%s%s): it is %s when they end; say --force to interrupt them now",
		n, copies, strings.Join(names, ", "), more, e.action)
}

// collectorCopies: the machines whose copy runs through the collector now,
// by name. m.mu held.
func (m *Manager) collectorCopies(col *Collector) []string {
	var out []string
	for _, j := range m.Jobs {
		if s := m.Nodes[j.SourceNode]; s != nil && s.Via == col.Name && j.State == "syncing" {
			out = append(out, j.Name)
		}
	}
	sort.Strings(out)
	return out
}

// collectorHold: why a person's update or removal must not happen now,
// and whether force may override it (copies only). m.mu held.
func (m *Manager) collectorHold(col *Collector, action string) (why string, forceable bool, err error) {
	if k := m.collectorKeep(col, true); k != "" {
		return "not now: " + k + ", and a cutover goes first", false,
			fmt.Errorf("not now: %s, and a cutover goes first; say --wait to have it %s after that", k, action)
	}
	if cs := m.collectorCopies(col); len(cs) > 0 {
		e := errCollectorBusy{cs, action}
		return fmt.Sprintf("%d copies run through it (%s)", len(cs), strings.Join(cs, ", ")), true, e
	}
	return "", true, nil
}

// askCollector decides a person's update or removal: go (nil, false),
// pending (nil, true) or refused (err). m.mu held.
func (m *Manager) askCollector(c *Connection, col *Collector, action string, force, wait bool) (pending bool, err error) {
	why, forceable, herr := m.collectorHold(col, map[string]string{"update": "updated", "remove": "removed"}[action])
	if herr == nil || force && forceable {
		col.Pending = nil
		return false, nil
	}
	if !wait {
		return false, herr
	}
	if col.Pending == nil || col.Pending.Action != action {
		col.Pending = &CollectorPending{Action: action, Asked: time.Now()}
	}
	col.Pending.Why = why
	m.tr.Event(trace.Info, "collector."+action, fmt.Sprintf("the %s of collector %s waits: %s; it is done by itself when they end (new copies through it wait until %s at the latest)",
		action, col.Name, why, col.Pending.Asked.Add(collectorWaitMax).Format("15:04")), trace.F{"collector": col.Name, "connection": c.Name})
	m.save()
	return true, nil
}

// collectorPendingTick does the pending updates and removals whose way is
// clear. m.mu held.
func (m *Manager) collectorPendingTick() {
	for _, c := range m.Conns {
		col := c.Collector
		if col == nil || col.Pending == nil {
			continue
		}
		p := col.Pending
		why, _, herr := m.collectorHold(col, map[string]string{"update": "updated", "remove": "removed"}[p.Action])
		if herr != nil {
			if why != p.Why {
				p.Why = why
				m.save()
			}
			continue
		}
		col.Pending = nil
		m.save()
		switch p.Action {
		case "update":
			if c.password == "" || col.Update != nil && col.Update.State == "running" {
				m.tr.Event(trace.Warn, "collector.update", "the update of collector "+col.Name+" that waited cannot start now: "+map[bool]string{true: noPasswordText, false: "an update runs already"}[c.password == ""], trace.F{"collector": col.Name})
				continue
			}
			n := m.Nodes[col.NodeID]
			m.tr.Event(trace.Info, "collector.update", "the copies through collector "+col.Name+" ended: its update starts now", trace.F{"collector": col.Name, "connection": c.Name})
			m.startUpdateLocked(c, col, n, false)
		case "remove":
			if col.VMRef != "" && c.password == "" {
				m.tr.Event(trace.Warn, "collector.remove", "the removal of collector "+col.Name+" that waited cannot start now: "+noPasswordText, trace.F{"collector": col.Name})
				continue
			}
			m.tr.Event(trace.Info, "collector.remove", "the copies through collector "+col.Name+" ended: it is removed now", trace.F{"collector": col.Name, "connection": c.Name})
			col.State, col.Step, col.Detail, col.Late = "removing", "stopping-readers", "", false
			go m.runRemove(c, col, m.Nodes[col.NodeID])
		}
	}
}

// collectorPendingGate: a copy through a collector with a pending update
// or removal waits, for at most collectorWaitMax after the request. m.mu
// held.
func collectorPendingGate(c *Connection, col *Collector, j *Job) string {
	p := col.Pending
	if p == nil {
		return ""
	}
	until := p.Asked.Add(collectorWaitMax)
	if !time.Now().Before(until) {
		return ""
	}
	if j.collWait == nil {
		now := time.Now()
		j.collWait = &now
	}
	what := map[string]string{"update": "updated", "remove": "removed"}[p.Action]
	return fmt.Sprintf("waits: the collector %s of %s is to be %s when the copies through it end; this copy starts at the latest at %s",
		col.Name, c.Name, what, until.Format("15:04"))
}
