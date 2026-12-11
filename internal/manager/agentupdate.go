package manager

import (
	"fmt"
	"regexp"
	"time"

	"hcimig/internal/trace"
)

// Agents update themselves (round 11 addendum 2, M), like collectors: an
// agent that runs as the service (cmd/hcimig/service.go) and reports an
// older build than the manager is told, between copies and never during
// one, to fetch the manager's build. It downloads it from the manager it
// enrolled with, over the same pinned connection, checks that the new
// program runs, replaces itself and starts again; the manager sees the new
// version when it reports in again.

// AgentUpdate is the self-update of an agent the manager asked for.
type AgentUpdate struct {
	At    time.Time `json:"at"`
	From  string    `json:"from"`
	To    string    `json:"to"`
	Tries int       `json:"tries"`
	// Error: why the last try did not end on the new version (the agent's
	// report, or "it reported in again on <from>").
	Error string `json:"error,omitempty"`
	// PutOff: a Hyper-V host service's update waits for what needs the
	// host (hostupdate.go); committed: the manager told it to stop its
	// readers and put the new program in place (at committedAt).
	PutOff      string `json:"put_off,omitempty"`
	committed   bool
	committedAt time.Time
}

const (
	// agentUpdateWait: how long a pass waits for an update under way
	// before it starts on the old agent anyway.
	agentUpdateWait = 10 * time.Minute
	// agentUpdateTries: tries per manager version, an hour apart; then the
	// node shows the error and the manager stops asking.
	agentUpdateTries = 3
	agentUpdateGap   = time.Hour
)

var buildVersion = regexp.MustCompile(`^\d{4}\.\d{2}\.\d{2}\.\d{4}$`)

// agentOlder: the node runs a build older than this manager's. Only
// release versions are compared (development builds never are).
func (m *Manager) agentOlder(n *Node) bool {
	mv := m.cfg.Version
	return n != nil && n.Kind == "agent" && buildVersion.MatchString(mv) && buildVersion.MatchString(n.Version) && n.Version < mv
}

// agentPassBusy: a copy runs from this agent, or one is about to start.
// m.mu held.
func (m *Manager) agentPassBusy(n *Node) bool {
	for _, c := range n.queue {
		if c.Cmd == "sync" || c.Cmd == "uninstall" {
			return true
		}
	}
	for _, j := range m.Jobs {
		if j.SourceNode == n.ID && (j.State == "syncing" || j.State == "cutover") {
			return true
		}
		if j.SourceNode == n.ID && j.State == "failed" && j.LostPass != 0 && j.RetryAt != nil {
			// A copy the manager lost sight of (its own restart, a link
			// that was down) may still run on the agent: its report takes
			// it up again in a moment, or the try that is planned starts
			// one. The lab, release 145's start: an agent in the middle of
			// a first copy was asked to update itself.
			return true
		}
	}
	return n.Removal != nil
}

// autoUpdateAgent asks an older agent that runs as the service to update
// itself, when no copy runs from it. Called at its poll. m.mu held.
func (m *Manager) autoUpdateAgent(n *Node) {
	if !n.Service || !m.agentOlder(n) || m.agentPassBusy(n) || m.Options.NoAgentAutoUpdate {
		return
	}
	u := n.Updating
	if u != nil && u.To == m.cfg.Version {
		if u.Tries >= agentUpdateTries || time.Since(u.At) < agentUpdateGap {
			return
		}
		if u.Error == "" {
			u.Error = "the last try did not end on the new version (the agent's log says why)"
		}
	} else {
		u = &AgentUpdate{From: n.Version, To: m.cfg.Version}
		n.Updating = u
	}
	u.At, u.Tries = time.Now(), u.Tries+1
	m.enqueue(n, Command{Cmd: "update", Options: map[string]string{"version": m.cfg.Version}})
	m.tr.Event(trace.Info, "agent.update", fmt.Sprintf("the agent %s runs %s, the manager %s: it was asked to update itself (try %d of %d)", n.Name, n.Version, m.cfg.Version, u.Tries, agentUpdateTries),
		trace.F{"node": n.Name, "node_id": n.ID, "from": n.Version, "to": m.cfg.Version, "try": u.Tries})
	m.save()
}

// agentUpdated: at an agent's registration, the end of an update. m.mu held.
func (m *Manager) agentUpdated(n *Node) {
	u := n.Updating
	if u == nil {
		return
	}
	if n.Kind == "hyperv-host" {
		if !m.hostOlder(n) {
			m.tr.Event(trace.Info, "hyperv-host.updated", fmt.Sprintf("the Hyper-V host service on %s updated itself from %s to %s; its readers are started again", n.Name, u.From, n.Version),
				trace.F{"node": n.Name, "node_id": n.ID, "from": u.From, "to": n.Version})
			n.Updating = nil
			return
		}
		if u.committed && u.Error == "" {
			u.Error = "it reported in again on " + n.Version
		}
		u.committed = false
		return
	}
	if !m.agentOlder(n) {
		m.tr.Event(trace.Info, "agent.updated", fmt.Sprintf("the agent %s updated itself from %s to %s", n.Name, u.From, n.Version),
			trace.F{"node": n.Name, "node_id": n.ID, "from": u.From, "to": n.Version})
		n.Updating = nil
		return
	}
	if time.Since(u.At) < agentUpdateWait && u.Error == "" {
		u.Error = "it reported in again on " + n.Version
	}
}

// agentUpdateGate: a copy from an agent that is updating itself waits for
// it (at most agentUpdateWait); "" when it may start. m.mu held.
func (m *Manager) agentUpdateGate(src *Node) string {
	u := src.Updating
	if u == nil || u.Error != "" || !m.agentOlder(src) || time.Since(u.At) >= agentUpdateWait {
		return ""
	}
	return fmt.Sprintf("waits: the agent on %s is updating itself to %s (since %s); the copy starts when it is back, at the latest at %s on the old agent",
		src.Name, u.To, clockAt(u.At), clockAt(u.At.Add(agentUpdateWait)))
}

// agentOlderText: what a job says when its copy starts on an older agent.
func agentOlderText(src *Node, mv string) string {
	if src.Machine != nil && src.Machine.BootImage {
		// No agent and no install command there: the machine runs the
		// image it was started from (the lab, 2026-12-05: told to run an
		// install command that refuses that system).
		return fmt.Sprintf("%s was started from an older hcimig boot image than this manager (%s, the manager %s): the copy runs on it. To bring it up to date, restart the machine from the current source boot ISO; nothing has to be done while this one works", src.Name, src.Version, mv)
	}
	if src.Via != "" {
		// A reader started by a collector or a Hyper-V host service runs
		// that program: it is brought up to date with it (hostupdate.go,
		// collectorupdate.go), not on the source machine.
		return fmt.Sprintf("the reader of %s runs the program of %s, which is older than the manager (%s, the manager %s): the copy runs on it; it comes up to date when %s is updated (by itself when no copy runs through it, or by running its install command again)", src.Name, src.Via, src.Version, mv, src.Via)
	}
	return fmt.Sprintf("the agent on %s is older than the manager (%s, the manager %s): the copy runs on it; it updates itself between copies when it runs as the service, otherwise run the install command again on that machine", src.Name, src.Version, mv)
}
