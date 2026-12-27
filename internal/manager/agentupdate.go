package manager

import (
	"errors"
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
//
// An agent inside its machine keeps the record of what was written since
// the last copy in its memory (agentrecord.go), and a new program starts
// without it: the next copy reads and compares every disk, which takes days
// for a large file server. So an agent whose machine's copies go by that
// record is not asked by itself. Its update is made when it costs nothing:
// for a copy that reads everything anyway, or after the cutover; or when a
// person orders it (updateAgentNow). Copies run on the older agent until
// then.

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
	// host (hostupdate.go), an agent's for its record of what was written
	// (recordInAgent); committed: the manager told a host service to stop
	// its readers and put the new program in place (at committedAt).
	PutOff string `json:"put_off,omitempty"`
	// CostS: about how many seconds the copy after an agent's update takes,
	// which reads everything (0: not known). Set with PutOff.
	CostS       int64 `json:"cost_s,omitempty"`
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

// agentPassBusy: a copy runs from this agent, or one is about to start, or
// one that was stopped still ends there. Or services that were stopped on its
// machine for a final copy are not back: to start them can take minutes, and
// an agent that ended for its update in the middle of that left the rest of
// them stopped until the new one had asked (a manager that was updated while
// a cutover did not happen, 2026-12-25). m.mu held.
func (m *Manager) agentPassBusy(n *Node) bool {
	if n.ordered("sync", "uninstall", "start-services") {
		return true
	}
	if o := n.svcOrder; o.cmd == "start-services" && m.now().Sub(o.at) < svcAskMost {
		return true // for a migration that is not in hcimig any more
	}
	for _, j := range m.Jobs {
		if j.SourceNode == n.ID && (j.State == "syncing" || j.State == "cutover") {
			return true
		}
		if j.SourceNode == n.ID && j.State == "failed" && j.LostPass != 0 && (j.RetryAt != nil && !j.notThrough() || m.mayGoOn(j)) {
			// A copy the manager lost sight of (its own restart, a link
			// that was down) may still run on the agent: its report takes
			// it up again in a moment, or the try that is planned starts
			// one. The lab, release 145's start: an agent in the middle of
			// a first copy was asked to update itself.
			return true
		}
		if j.SourceNode == n.ID && (m.cutoverSoon(j) != nil || len(j.SrcServices) > 0 && j.State != "done") {
			return true // its cutover waits or is near, or its services come back: that goes first
		}
	}
	// It may still end a copy that was stopped: asked now, it says "not
	// now", and the try is spent (sourcewait.go).
	return m.removing(n) || m.sourceEnding(n)
}

// removing: n was told to remove itself and may still be at it. An agent that
// reports longer after that was not removed: it refused, or its machine was off
// the network when it was told. m.mu held.
func (m *Manager) removing(n *Node) bool {
	return n.Removal != nil && m.now().Sub(n.Removal.At) < removalWait
}

// autoUpdateAgent asks an older agent that runs as the service to update
// itself, when no copy runs from it and nothing is lost by it. Called at its
// poll. m.mu held.
func (m *Manager) autoUpdateAgent(n *Node) {
	if !n.Service || !m.agentOlder(n) || m.Options.NoAgentAutoUpdate {
		return
	}
	if j := m.recordInAgent(n); j != nil {
		m.updateWaits(n, j)
		return
	}
	if !m.agentPassBusy(n) {
		m.askAgentUpdate(n, false)
	}
}

// updateWaits notes that n's update waits because the copies of j go by the
// record n's program holds. m.mu held.
func (m *Manager) updateWaits(n *Node, j *Job) {
	u := n.Updating
	if u != nil && u.To == m.cfg.Version && (u.PutOff != "" || u.Tries > 0) {
		return // said already, or a try was made (a person ordered it): how that went stays shown
	}
	dur := m.compareNow(j)
	n.Updating = &AgentUpdate{At: time.Now(), From: n.Version, To: m.cfg.Version, CostS: int64(dur.Seconds()),
		PutOff: "the copies of " + j.Name + " go by the record of what was written that this agent holds in its memory: a new program starts without it"}
	m.tr.Event(trace.Info, "agent.update", fmt.Sprintf("the agent %s runs %s, the manager %s: its update waits, because %s, and the next copy would read and compare every disk (about %s). It is made for a copy that reads everything anyway, or after the cutover, or when a person orders it",
		n.Name, n.Version, m.cfg.Version, n.Updating.PutOff, roundMin(dur)), trace.F{"node": n.Name, "node_id": n.ID, "from": n.Version, "to": m.cfg.Version, "waits": true})
	m.save()
}

// updateBeforeFullCopy: a copy of n's machine that reads everything in any
// case is about to start: an update that waits, or is due, costs nothing
// now, and the copy waits for it (agentUpdateGate). m.mu held.
func (m *Manager) updateBeforeFullCopy(n *Node) {
	if n.Service && m.agentOlder(n) && !m.Options.NoAgentAutoUpdate && !m.agentPassBusy(n) {
		m.askAgentUpdate(n, false)
	}
}

// updateAgentNow is the job action update-agent: a person orders the update
// that waits, or does not want to wait for the next try. m.mu held.
func (m *Manager) updateAgentNow(j *Job) error {
	n := m.Nodes[j.SourceNode]
	switch {
	case n == nil || n.Kind != "agent" || !n.Service:
		return errors.New("this machine is not read by an hcimig agent that runs as its service: nothing here updates itself on an order. An agent in a terminal is updated by its install command, a reader with the program that runs it")
	case !m.agentOlder(n):
		return fmt.Errorf("the agent on %s is not older than this manager (%s)", n.Name, orUnknown(n.Version))
	case !n.online():
		return fmt.Errorf("the agent on %s does not report now: it can be updated when it does", n.Name)
	case m.agentPassBusy(n):
		return errors.New("not now: a copy runs from this agent or is about to start, the cutover of its machine runs or is near, or services on it are being started again. Nothing was changed")
	}
	if why, _ := m.agentUpdateGate(n); why != "" {
		return errors.New(why)
	}
	line := "a person ordered the update of the agent from " + n.Version + " to " + m.cfg.Version
	if m.recordInAgent(n) != nil {
		line += ": its record of what was written ends with it, so the next copy reads and compares every disk (about " + roundMin(m.compareNow(j)) + "; what is on the new VM already is not sent again), and so does a cutover before that copy, with the source running"
	}
	m.askAgentUpdate(n, true)
	j.logStep(trace.Info, "agent.update", trace.PhStart, line, trace.F{"from": n.Version, "to": m.cfg.Version})
	return nil
}

// askAgentUpdate orders the update: agentUpdateTries times per version, an
// hour apart (now: at once and in any case). m.mu held.
func (m *Manager) askAgentUpdate(n *Node, now bool) {
	u := n.Updating
	if u != nil && u.To == m.cfg.Version && u.PutOff == "" && !now {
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
	if time.Since(u.At) < agentUpdateWait && u.Error == "" && u.PutOff == "" {
		u.Error = "it reported in again on " + n.Version
	}
}

// agentUpdateGate: a copy or a cutover from an agent that is updating itself
// waits for it (at most agentUpdateWait): it would refuse the order. why is
// "" when it may start; then: when a copy does. m.mu held.
func (m *Manager) agentUpdateGate(src *Node) (why, then string) {
	u := src.Updating
	if u == nil || u.Error != "" || u.PutOff != "" || !m.agentOlder(src) || time.Since(u.At) >= agentUpdateWait {
		return "", ""
	}
	return fmt.Sprintf("the agent on %s is updating itself to %s (since %s)", src.Name, u.To, clockAt(u.At)),
		fmt.Sprintf("the copy starts when it is back, at the latest at %s on the old agent", clockAt(u.At.Add(agentUpdateWait)))
}

// agentOlderText: what a job says when its copy starts on an older agent.
func agentOlderText(src *Node, mv string) string {
	if src.Machine != nil && src.Machine.BootImage {
		// No agent and no install command there: the machine runs the
		// image it was started from (the lab, 2026-12-05: told to run an
		// install command that refuses that system).
		return fmt.Sprintf("%s was started from an older hcimig boot image than this manager (%s, the manager %s): the copy runs on it. Nothing has to be done while it works. To bring it up to date, start the machine from the current boot image again", src.Name, src.Version, mv)
	}
	if src.Via != "" {
		// A reader started by a collector or a Hyper-V host service runs
		// that program: it is brought up to date with it (hostupdate.go,
		// collectorupdate.go), not on the source machine.
		return fmt.Sprintf("the reader of %s runs the program of %s, which is older than the manager (%s, the manager %s): the copy runs on it; it comes up to date when %s is updated (by itself when no copy runs through it, or by running its install command again)", src.Name, src.Via, src.Version, mv, src.Via)
	}
	return fmt.Sprintf("the agent on %s is older than the manager (%s, the manager %s): the copy runs on it; it updates itself when it runs as the service and nothing is lost by it (its page says when), otherwise run the install command again on that machine", src.Name, src.Version, mv)
}
