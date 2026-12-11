package manager

// The Hyper-V host service updates itself (2026-12-11), as an agent does
// (agentupdate.go), not as a collector (a collector's VM is built again
// from an ISO; the host service is a program on the customer's host).
//
// Two steps, so that the host's readers are never stopped under a copy:
//
//  1. At the host's poll, when it runs as the service, says it can
//     (KnowsSelfUpdate), runs an older build than the manager, automatic
//     updates are on (the collectors' option, NoCollectorAutoUpdate) and
//     nothing needs the host (hostKeep), it is told "update". It downloads
//     the manager's build for its Windows (/dl/auto, checked against the
//     checksum sent with it) and checks that the program runs; nothing
//     is stopped yet.
//  2. It then asks (install report "update-ready") whether it may stop its
//     readers now. The manager looks again (hostKeep): a copy or a cutover
//     that started meanwhile wins and the update is put off. On "go" the
//     manager holds new copies through the host (hostUpdateGate; a cutover
//     becomes planned and starts when the host is back), and the host stops
//     its readers the way a service stop does (each removes its
//     checkpoint), puts the new program in place, has its task started
//     again and ends. Its readers come back by themselves (reconcileCollector
//     sends them again to the service that registers).
//
// A failed try leaves the old service running; the host says why once
// ("update-failed"), and the manager tries again an hour later, three times
// at most per manager version. A host whose build cannot do this (older
// than KnowsSelfUpdate, or run in a window) is updated by running the
// install command again: its row and its connection's check say so.

import (
	"fmt"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/trace"
)

// KnowsSelfUpdate: a Hyper-V host service that updates itself
// (RegisterReq.Knows).
const KnowsSelfUpdate = "self-update"

// hostManualUpdate: what a host's row and its connection's check say when
// its build is older and cannot update itself.
const hostManualUpdate = "run the install command again on the host: this build is older than the manager and cannot update itself"

// hostOlder: n is a Hyper-V host agent on an older build than the manager
// (release versions only).
func (m *Manager) hostOlder(n *Node) bool {
	mv := m.cfg.Version
	return n != nil && n.Kind == "hyperv-host" && buildVersion.MatchString(mv) && buildVersion.MatchString(n.Version) && n.Version < mv
}

// hostSelfUpdates: the host runs as the service and its build updates itself.
func hostSelfUpdates(n *Node) bool {
	return n.Service && contains(n.Knows, KnowsSelfUpdate)
}

// hostColName: the name its readers give as Via (the connection's
// collector entry). m.mu held.
func (m *Manager) hostColName(n *Node) string {
	for _, c := range m.Conns {
		if c.Kind == "hyperv" && c.Collector != nil && c.Collector.NodeID == n.ID {
			return c.Collector.Name
		}
	}
	return n.Name
}

// hostKeep: why the host service must not stop its readers now ("": it
// may). A copy or a cutover through it, one about to start, one planned
// soon, a copy the manager lost sight of that may still run, and a held
// cutover whose source the host must bring back if it is given up. m.mu
// held.
func (m *Manager) hostKeep(n *Node) string {
	via := m.hostColName(n)
	now := time.Now()
	for _, j := range m.Jobs {
		s := m.Nodes[j.SourceNode]
		if s == nil || s.Via != via || j.State == "done" {
			continue
		}
		switch {
		case j.State == "cutover" || j.ThenCutover:
			return "the cutover of " + j.Name + " runs"
		case j.State == "syncing":
			return "a copy of " + j.Name + " runs through it"
		case j.CutoverPlan != nil && j.CutoverPlan.Before(now.Add(cutoverSoonWindow)):
			return fmt.Sprintf("the cutover of %s is planned for %s", j.Name, clockAt(*j.CutoverPlan))
		case cutoverHeld(j) && j.SrcOffFinal != "" && !j.SrcWasOff:
			return "the cutover of " + j.Name + " waits, and the host brings its source back if it is given up"
		case j.State == "failed" && j.LostPass != 0 && j.RetryAt != nil:
			return "a copy of " + j.Name + " may still run through it (the manager lost sight of it)"
		}
		for _, c := range s.queue {
			if c.Cmd == "sync" {
				return "a copy of " + j.Name + " is about to start"
			}
		}
	}
	return ""
}

// autoUpdateHost asks an older Hyper-V host service that can to update
// itself, when nothing needs it. Called at its poll. m.mu held.
func (m *Manager) autoUpdateHost(n *Node) {
	if n.Kind != "hyperv-host" || !m.hostOlder(n) || !hostSelfUpdates(n) || m.Options.NoCollectorAutoUpdate {
		return
	}
	u := n.Updating
	if u != nil && u.To == m.cfg.Version {
		if u.Tries >= agentUpdateTries || time.Since(u.At) < agentUpdateGap || u.committed {
			return
		}
	}
	if why := m.hostKeep(n); why != "" {
		return
	}
	if u != nil && u.To == m.cfg.Version {
		if u.Error == "" && u.PutOff == "" {
			u.Error = "the last try did not end on the new version (the host's log says why)"
		}
	} else {
		u = &AgentUpdate{From: n.Version, To: m.cfg.Version}
		n.Updating = u
	}
	u.At, u.Tries, u.PutOff = time.Now(), u.Tries+1, ""
	m.enqueue(n, Command{Cmd: "update", Options: map[string]string{"version": m.cfg.Version}})
	m.tr.Event(trace.Info, "hyperv-host.update", fmt.Sprintf("the Hyper-V host service on %s runs %s, the manager %s, and nothing runs through it: it was asked to update itself (try %d of %d); it downloads the new program first and stops its readers only when the manager says so",
		n.Name, n.Version, m.cfg.Version, u.Tries, agentUpdateTries), trace.F{"node": n.Name, "node_id": n.ID, "from": n.Version, "to": m.cfg.Version, "try": u.Tries})
	m.save()
}

// hostUpdateReady answers a host that has the new program and asks
// whether it may stop its readers now. m.mu held.
func (m *Manager) hostUpdateReady(n *Node, version string) map[string]interface{} {
	u := n.Updating
	f := trace.F{"node": n.Name, "node_id": n.ID, "to": version}
	if n.Kind != "hyperv-host" || u == nil || u.To != version || version != m.cfg.Version {
		return map[string]interface{}{"go": false, "why": "the manager did not ask for this update (or asks for another version now)"}
	}
	if m.Options.NoCollectorAutoUpdate {
		return map[string]interface{}{"go": false, "why": "automatic updates were switched off meanwhile"}
	}
	if why := m.hostKeep(n); why != "" {
		// Put off: not a failed try; asked again later.
		u.PutOff, u.Tries = why, u.Tries-1
		u.At = time.Now().Add(-agentUpdateGap + collectorPutOffFor)
		f["why"] = why
		m.tr.Event(trace.Info, "hyperv-host.update", fmt.Sprintf("the update of the Hyper-V host service on %s is put off: %s; the old service goes on, and it is asked again later", n.Name, why), f)
		m.save()
		return map[string]interface{}{"go": false, "why": why}
	}
	u.committed, u.committedAt, u.Error, u.PutOff = true, time.Now(), "", ""
	m.tr.Event(trace.Info, "hyperv-host.update", fmt.Sprintf("the Hyper-V host service on %s has the new program (%s): it stops its readers (each removes its checkpoint first), puts it in place and starts again; copies through it wait until it is back", n.Name, version), f)
	m.save()
	return map[string]interface{}{"go": true}
}

// hostUpdateGate: why a copy through a Hyper-V host service that is
// replacing its program waits ("": it may start). m.mu held.
func (m *Manager) hostUpdateGate(src *Node) string {
	if src == nil || src.Via == "" {
		return ""
	}
	for _, c := range m.Conns {
		if c.Kind != "hyperv" || c.Collector == nil || c.Collector.Name != src.Via {
			continue
		}
		n := m.Nodes[c.Collector.NodeID]
		if n == nil || n.Updating == nil {
			return ""
		}
		u := n.Updating
		if !u.committed || u.Error != "" || !m.hostOlder(n) || time.Since(u.committedAt) >= agentUpdateWait {
			return ""
		}
		return fmt.Sprintf("the Hyper-V host service on %s is updating itself to %s (since %s): the copy starts by itself when it is back", n.Name, u.To, clockAt(u.committedAt))
	}
	return ""
}

// hostBuildCheck: the connection's check says when the host's build is
// older and cannot update itself. m.mu held.
func (m *Manager) hostBuildCheck(c *Connection, n *Node) bool {
	manual := m.hostOlder(n) && !hostSelfUpdates(n)
	if c.Check == nil {
		if !manual {
			return false
		}
		// No check of the host's own yet: this line alone (the host's
		// check, when it comes, takes its place and this is added again).
		c.Check = &compat.Report{Kind: "hyperv", Target: c.Name}
	}
	old := c.Check.Get("host-build")
	if !manual {
		if old == nil {
			return false
		}
		var keep []compat.Check
		for _, x := range c.Check.Checks {
			if x.ID != "host-build" {
				keep = append(keep, x)
			}
		}
		c.Check.Checks = keep
		c.Check.Finish()
		return true
	}
	chk := compat.Check{ID: "host-build", Title: "hcimig on the host", Status: compat.Warn,
		Detail: fmt.Sprintf("the host service runs hcimig %s, the manager %s", n.Version, m.cfg.Version), Fix: hostManualUpdate}
	if old != nil && old.Status == chk.Status && old.Detail == chk.Detail {
		return false
	}
	c.Check.Set(chk)
	return true
}

// hostUpdateView: the host's update for its connection's card ("" none).
func (m *Manager) hostUpdateView(n *Node) map[string]interface{} {
	if n == nil || !m.hostOlder(n) {
		return nil
	}
	if !hostSelfUpdates(n) {
		return map[string]interface{}{"state": "manual", "from": n.Version, "to": m.cfg.Version, "text": hostManualUpdate}
	}
	u := n.Updating
	switch {
	case u == nil:
		return nil
	case u.Error != "":
		return map[string]interface{}{"state": "failed", "from": u.From, "to": u.To, "error": u.Error, "tries": u.Tries}
	case u.PutOff != "":
		return map[string]interface{}{"state": "put-off", "from": u.From, "to": u.To, "why": u.PutOff}
	}
	return map[string]interface{}{"state": "updating", "from": u.From, "to": u.To, "since": u.At}
}
