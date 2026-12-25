package manager

// Removing what hcimig left behind: the agent on a source machine (after the
// cutover, or when asked), its copy inside the migrated VM (removed during
// the guest adaptation, see finalize.sh), the host agent on a Hyper-V host
// and a collector's ISO file on the VMware datastore (see collector.go).
//
// Only what the program itself reported is removed (inventory.AgentFiles):
// its own executable, its log spool and the directories it made. Nothing is
// found by pattern. A node that cannot be reached is never a silent
// leftover: its state says so and carries the one command to run by hand.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// UninstallResult is what a node reports after removing hcimig from its
// machine (Report.Uninstall), just before it exits.
type UninstallResult struct {
	// State: removed (everything it created is gone, or will be once the
	// process has exited), partial (something was left; see Left), refused
	// (nothing was removed, Detail says why), after-off (it removes itself
	// once the machine is off the network, where it cannot report any more:
	// a source whose writes were kept paused until then, pausehold.go).
	State    string   `json:"state"`
	Removed  []string `json:"removed,omitempty"`
	NotFound []string `json:"not_found,omitempty"`
	Left     []string `json:"left,omitempty"` // "path: why"
	// Program: what happened to the executable: removed | after-exit (a
	// helper deletes it once the process has ended, Windows) | at-restart
	// (deleted at the next restart, Windows) | not-found | left.
	Program  string `json:"program,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Shutdown string `json:"shutdown,omitempty"` // requested | failed: <why> (the shutdown, or the network cards when that was asked instead)
	// Then is "disconnect" when what was asked after the removal was to
	// disable the network cards, not to shut down (Shutdown and ShutdownIn
	// then speak of that).
	Then string `json:"then,omitempty"`
	// ShutdownIn: in how many seconds the machine switches itself off, when
	// Shutdown is "requested" (0: an agent older than this field).
	ShutdownIn int `json:"shutdown_in_s,omitempty"`
	// NetStays: its network, shut for the final copy, stays so until Windows is
	// down (netshut.go).
	NetStays bool `json:"net_stays,omitempty"`
}

// Removal is removing hcimig from one node's machine (Node.Removal).
type Removal struct {
	// State: removing (asked, no answer yet) | removed | partial | refused |
	// unreachable (the node was not reporting: Command must be run by hand).
	State   string           `json:"state"`
	Job     string           `json:"job,omitempty"`    // asked at the cutover of this job
	Forget  bool             `json:"forget,omitempty"` // forget the node once it reports
	Asked   bool             `json:"asked,omitempty"`  // a person's order, not a cutover's
	At      time.Time        `json:"at"`
	Detail  string           `json:"detail,omitempty"`
	Result  *UninstallResult `json:"result,omitempty"`
	Command string           `json:"command,omitempty"` // the same removal, run by hand on that machine
}

// GuestCleanup is what the guest adaptation removed of the agent's copy
// inside the new VM (Job.Guest), read from finalize.sh's output.
type GuestCleanup struct {
	// State: removed | nothing (none of the files was in the copy) |
	// partial (something was refused or skipped) | not-run (the guest
	// adaptation did not reach that step) | kept (the job keeps the agent).
	State    string   `json:"state"`
	Removed  []string `json:"removed,omitempty"`
	NotFound []string `json:"not_found,omitempty"`
	Refused  []string `json:"refused,omitempty"`
	Skipped  []string `json:"skipped,omitempty"`
}

// removalWait is how long a node that was asked to remove itself may stay
// silent before the console says it could not be reached.
var removalWait = 3 * time.Minute

// HostAgentTask is the startup task of the Hyper-V host agent's service.
const HostAgentTask = "hcimig-hyperv-host"

// ManualCommand is the command that removes the same files by hand on the
// machine: the program itself, run with --uninstall, told where its spool is.
func ManualCommand(af *inventory.AgentFiles) string {
	if af == nil || af.Program == "" {
		return ""
	}
	if af.OS == "windows" {
		q := proto.PSQuote
		verb := "agent"
		for _, t := range af.Tasks {
			// The Hyper-V host agent's service (cmd/hcimig/hosttask.go): its
			// own removal stops the service and its readers first, and
			// takes its task and node file. "agent --uninstall" knows
			// neither. A host agent that ran in a window has no task.
			if strings.EqualFold(t, HostAgentTask) {
				verb = "hyperv-host"
			}
		}
		c := "& " + q(af.Program) + " " + verb + " --uninstall"
		if af.Spool != "" && verb == "agent" { // the host agent finds its own spool
			c += " --log-spool " + q(af.Spool)
		}
		return c
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	c := "sudo " + q(af.Program) + " agent --uninstall"
	if af.Spool != "" {
		c += " --log-spool " + q(af.Spool)
	}
	return c
}

func cleanupStep(n *Node) string {
	if n.Kind == "hyperv-host" {
		return "cleanup.host-agent"
	}
	return "cleanup.agent"
}

// startUninstall asks a node to remove hcimig from its machine. j is the job
// whose cutover asks for it (nil: on demand); shutdown: the source shuts
// down afterwards; forget: the node is forgotten once it reports. m.mu held.
func (m *Manager) startUninstall(n *Node, j *Job, then string, forget bool) {
	shutdown := then == "shutdown" // then: "shutdown" or "disconnect" after the removal, or ""
	lt, jobID, pass := m.tr, "", 0
	if j != nil {
		lt, jobID, pass = m.jt(j), j.ID, j.PassNo
	}
	r := &Removal{State: "removing", Job: jobID, Forget: forget, At: m.now(), Command: ManualCommand(n.AgentFiles)}
	n.Removal, n.removalTold = r, 0
	// Sent even when the node is silent: it gets it if it comes back
	// without enrolling again.
	m.enqueue(n, Command{Cmd: "uninstall", Job: jobID, Pass: pass, Shutdown: shutdown, Disconnect: then == "disconnect"})
	f := trace.F{"node": n.Name, "node_id": n.ID, "shutdown": shutdown, "disconnect": then == "disconnect", "forget": forget}
	if n.AgentFiles != nil {
		f["program"], f["spool"], f["dirs"] = n.AgentFiles.Program, n.AgentFiles.Spool, n.AgentFiles.Dirs
	}
	what := "the hcimig agent"
	if n.Kind == "hyperv-host" {
		what = "the hcimig host agent"
	}
	if !n.online() {
		r.State = "unreachable"
		r.Detail = fmt.Sprintf("%s is not reporting in, so %s could not be removed from it", n.Name, what)
		f["command"] = r.Command
		lt.Log(trace.Event{Level: trace.Warn, Step: cleanupStep(n), Ph: trace.PhSkip, Msg: r.Detail + "; run this on it: " + r.Command, F: f, InJobLog: j != nil})
		if j != nil {
			j.addLog(r.Detail + "; run this on it: " + r.Command)
		}
		return
	}
	lt.Log(trace.Event{Level: trace.Info, Step: cleanupStep(n), Ph: trace.PhStart, Msg: fmt.Sprintf("%s on %s told to remove itself", what, n.Name), F: f})
	if j != nil {
		j.addLog(fmt.Sprintf("%s on %s told to remove itself", what, n.Name))
	}
}

// removalTries is how often a node that goes on reporting is told to remove
// itself before a person has to look.
const removalTries = 3

// removalAgain tells n once more to remove hcimig from its machine: it reports
// in, so it is still there, although it was told to go. The order waits in the
// manager's memory, which a restart empties, and an answer can be lost. The order
// to switch the machine off that may have come with it is not repeated: a person
// may have started that machine again since. Called at its poll. m.mu held.
func (m *Manager) removalAgain(n *Node) {
	r := n.Removal
	if r == nil || r.State != "removing" && r.State != "unreachable" || m.removing(n) || n.ordered("uninstall") {
		return
	}
	if j := m.jobOfSource(n.ID); j != nil {
		own := r.Job == j.ID
		// Its cutover is not over, or what failed came after its final copy: a
		// person may still start the new VM from that.
		open := svcWaits(j) || j.State == "failed" && finalOver(j) && !j.Passes[len(j.Passes)-1].GivenUp && !wentBackNow(j)
		switch {
		case own && (open || r.Asked && j.State == "syncing"):
			return // that decides about it, or its copy ends first
		case !own || !r.Asked:
			// Its cutover did not happen, or a migration was set up with it since:
			// it is still needed.
			n.Removal = nil
			m.save()
			return
		}
	}
	lt, pass := m.tr, 0
	if j := m.Jobs[r.Job]; j != nil {
		lt, pass = m.jt(j), j.PassNo
	}
	f := trace.F{"node": n.Name, "node_id": n.ID, "try": n.removalTold + 1}
	if n.removalTold >= removalTries {
		r.State, r.Detail = "refused", fmt.Sprintf("it was told %d times to remove itself, did not say that it did, and still reports", n.removalTold)
		f["command"] = r.Command
		lt.Log(trace.Event{Level: trace.Warn, Step: cleanupStep(n), Ph: trace.PhFail, Msg: fmt.Sprintf("%s did not remove hcimig: %s. Run this on it: %s", n.Name, r.Detail, r.Command), Err: "no answer", F: f})
		m.save()
		return
	}
	n.removalTold++
	r.State, r.Detail, r.At = "removing", "", m.now()
	m.enqueue(n, Command{Cmd: "uninstall", Job: r.Job, Pass: pass})
	lt.Log(trace.Event{Level: trace.Info, Step: cleanupStep(n), Ph: trace.PhStart, Msg: n.Name + " reports in, and nothing confirmed that hcimig was removed from it: it is told again to remove itself", F: f})
	m.save()
}

// removedByHand is the detail of a removal that a person ran on the machine.
const removedByHand = "by hand, on that machine"

// notRemoved takes back a removal by hand of a source that asks for work after
// it. The command ends the agent before it reports: this one runs on another
// machine, and the word came from a copy of its disks (a clone, a test VM, the
// new VM), which has its id and secret. Called at its poll. m.mu held.
func (m *Manager) notRemoved(n *Node) {
	if r := n.Removal; r == nil || r.Result == nil || r.Result.Detail != removedByHand {
		return
	}
	n.Removal = nil
	msg := fmt.Sprintf("hcimig still runs on %s and reports in: it was removed by hand on a machine with a copy of its disks (a clone, a test VM, the new VM), or the removal did not end it. Nothing changes for this source", n.Name)
	e := trace.Event{Level: trace.Info, Step: cleanupStep(n), Ph: trace.PhSkip, Msg: msg, F: trace.F{"node": n.Name, "node_id": n.ID}}
	if j := m.Jobs[n.JobID]; j != nil {
		m.logEvent(j, msg, e)
	} else {
		m.tr.Log(e)
	}
	m.save()
}

// uninstalled records a node's report that it removed itself. m.mu held.
func (m *Manager) uninstalled(n *Node, res *UninstallResult) {
	n.given = nil // the answer with that order arrived: not again for a program installed later
	r := n.Removal
	if r == nil {
		r = &Removal{Job: n.JobID, At: m.now(), Command: ManualCommand(n.AgentFiles)}
		n.Removal = r
	}
	r.Result = res
	switch res.State {
	case "removed", "partial", "refused", "after-off":
		r.State = res.State
	default:
		r.State = "partial"
	}
	r.Detail = res.Detail
	from := n.Name
	if r.State == "removed" || r.State == "partial" {
		n.offAt, n.wasOn = time.Now(), false // it ends now; the next lines say so
		if res.Detail != "" {
			from += " (" + res.Detail + ")"
		}
	}
	lt := m.tr
	j := m.Jobs[r.Job]
	if j == nil {
		j = m.Jobs[n.JobID]
	}
	if j != nil {
		lt = m.jt(j)
	}
	f := trace.F{"node": n.Name, "node_id": n.ID, "state": res.State, "removed": res.Removed, "not_found": res.NotFound, "left": res.Left,
		"program": res.Program, "shutdown": res.Shutdown}
	msg := "hcimig removed from " + from
	switch r.State {
	case "removed":
		if res.Program == "after-exit" {
			msg += " (its program file is deleted once the agent has exited, or when that machine next starts)"
		} else if res.Program == "at-restart" {
			msg += " (its program file is deleted at the next restart of that machine)"
		}
		lt.Log(trace.Event{Level: trace.Info, Step: cleanupStep(n), Ph: trace.PhOK, Msg: msg, F: f})
	case "after-off":
		msg = fmt.Sprintf("hcimig removes itself from %s once that machine is off the network, where it cannot report any more: what it removed is in that machine's own log, not here. "+
			"If the machine is ever connected again and hcimig still reports from it, remove it from here; by hand: %s", n.Name, r.Command)
		f["command"] = r.Command
		lt.Log(trace.Event{Level: trace.Info, Step: cleanupStep(n), Ph: trace.PhOK, Msg: msg, F: f})
	case "partial":
		msg = fmt.Sprintf("hcimig removed from %s, but not everything: %s", from, strings.Join(res.Left, "; "))
		lt.Log(trace.Event{Level: trace.Warn, Step: cleanupStep(n), Ph: trace.PhOK, Msg: msg, F: f, InJobLog: j != nil})
	default:
		msg = fmt.Sprintf("%s did not remove hcimig: %s", n.Name, res.Detail)
		lt.Log(trace.Event{Level: trace.Warn, Step: cleanupStep(n), Ph: trace.PhFail, Msg: msg, Err: res.Detail, F: f, InJobLog: j != nil})
	}
	if j != nil {
		j.addLog(msg)
		// The agent asked its computer to shut down after the removal:
		// the cutover waits for this word before it starts the new VM.
		switch {
		case res.Shutdown == "requested":
			j.SrcNetStays = res.NetStays
			m.sourceSaid(j, true, time.Duration(res.ShutdownIn)*time.Second)
		case strings.HasPrefix(res.Shutdown, "failed"):
			m.sourceSaid(j, false, 0)
		}
	}
	if r.State == "refused" {
		return
	}
	if n.Kind == "hyperv-host" {
		m.forgetHost(n)
		return
	}
	if r.Forget && (n.JobID == "" || m.Jobs[n.JobID] == nil) {
		delete(m.Nodes, n.ID)
	}
}

// removed: hcimig said that it was removed from n's machine, and did not
// report from it since. m.mu held.
func (n *Node) removed() bool {
	return n.Removal != nil && (n.Removal.State == "removed" || n.Removal.State == "partial") && !n.online()
}

// forgetHost forgets a Hyper-V host agent and its connection. m.mu held.
func (m *Manager) forgetHost(n *Node) {
	// The migrations it was reading for are told: they cannot go on until
	// the host's service is installed again (hypervEnrolled then gives
	// them their reader back).
	for _, j := range m.Jobs {
		if s := m.Nodes[j.SourceNode]; s != nil && s.Via == n.Name && s.VMRef != "" && j.State != "done" {
			j.addLog(fmt.Sprintf("hcimig was removed from the Hyper-V host %s, which reads this migration's VM: nothing can be copied until its host service is installed there again (Add a machine > Hyper-V VM, the command for the host); its reader then comes back by itself", n.Name))
		}
	}
	for name, c := range m.Conns {
		if c.Kind == "hyperv" && c.Collector != nil && (c.Collector.NodeID == n.ID || c.Collector.Name == n.Name) {
			delete(m.Conns, name)
			m.forgetListing(name)
		}
	}
	delete(m.Nodes, n.ID)
}

// checkRemovals marks nodes that were asked to remove themselves and went
// silent instead. m.mu held (scheduler).
func (m *Manager) checkRemovals() {
	for _, n := range m.Nodes {
		r := n.Removal
		if r == nil || r.State != "removing" || n.online() || m.now().Sub(r.At) < removalWait {
			continue
		}
		r.State = "unreachable"
		r.Detail = fmt.Sprintf("%s stopped reporting before it confirmed that hcimig was removed", n.Name)
		said := r.Detail + "; to be sure, run this on it: " + r.Command
		e := trace.Event{Level: trace.Warn, Step: cleanupStep(n), Ph: trace.PhFail, Msg: said, Err: "no answer", F: trace.F{"node": n.Name, "node_id": n.ID, "command": r.Command}}
		if j := m.Jobs[r.Job]; j != nil {
			m.logEvent(j, said, e)
		} else {
			m.tr.Log(e)
		}
		if n.Kind == "hyperv-host" {
			m.forgetHost(n)
		}
		m.save()
	}
}

// UninstallNode removes the agent from a source machine on demand (the
// console's Remove agent, hcimig ctl node uninstall). forget: also forget
// the node once it has removed itself (a source that was never set up).
// On error, cmd is the command to run by hand when that is the way out.
func (m *Manager) UninstallNode(id string, forget bool) (cmd string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil {
		return "", notFoundErr{errors.New("no such node")}
	}
	if n.Kind == "hyperv-host" {
		return "", errors.New("a Hyper-V host is removed under Add a machine > Hyper-V VM (Remove on the host)")
	}
	if n.Kind != "agent" {
		return "", fmt.Errorf("nothing of hcimig is installed by a %s node", n.Kind)
	}
	if n.AgentFiles == nil {
		return "", errors.New("nothing was installed on this machine: it is read without an agent (or the agent is too old to remove itself)")
	}
	j := m.Jobs[n.JobID]
	if forget && j != nil {
		return "", errors.New("this source belongs to a migration; remove the agent from the machine page")
	}
	if j != nil && (j.State == "syncing" || j.State == "cutover") {
		return "", fmt.Errorf("a copy of %s is running; remove the agent after it has finished", j.Name)
	}
	if n.Removal != nil && n.Removal.State == "removing" && n.online() {
		return "", errors.New("the agent is already removing itself")
	}
	if !n.online() {
		return ManualCommand(n.AgentFiles), fmt.Errorf("the agent on %s is not reporting in: run this on that machine instead: %s", n.Name, ManualCommand(n.AgentFiles))
	}
	m.startUninstall(n, j, "", forget)
	n.Removal.Asked = true
	m.save()
	return "", nil
}

// removeHost removes the hcimig host agent from a Hyper-V host: its readers
// stop (each removes its checkpoint), then it removes itself and the host is
// forgotten. A host that is not reporting is forgotten at once; the command
// to run on it by hand is returned. m.mu held.
func (m *Manager) removeHost(c *Connection) (manual string, pending bool, err error) {
	col, n := m.collectorOf(c)
	name := c.Name
	if col != nil && col.Name != "" {
		name = col.Name
	}
	for _, j := range m.Jobs {
		if s := m.Nodes[j.SourceNode]; s != nil && s.Via == name && (j.State == "syncing" || j.State == "cutover") {
			return "", false, fmt.Errorf("a copy of %s is running through the host agent on %s; remove it after the copy has finished", j.Name, name)
		}
	}
	if n != nil && n.online() {
		if m.removing(n) || n.ordered("uninstall") {
			return "", true, nil
		}
		m.enqueue(n, Command{Cmd: "detach", Connection: c.Name})
		if col != nil {
			col.VMs, col.State = nil, "removing"
		}
		m.startUninstall(n, nil, "", true)
		return "", true, nil
	}
	f := trace.F{"host": name, "connection": c.Name}
	if n != nil {
		manual = ManualCommand(n.AgentFiles)
		f["command"] = manual
		delete(m.Nodes, n.ID)
	}
	delete(m.Conns, c.Name)
	m.forgetListing(c.Name)
	msg := fmt.Sprintf("Hyper-V host %s forgotten; its host agent was not reporting", name)
	if manual != "" {
		msg += "; close its window on the host and run: " + manual
	}
	m.tr.Log(trace.Event{Level: trace.Warn, Step: "cleanup.host-agent", Ph: trace.PhSkip, Msg: msg, F: f})
	return manual, false, nil
}

// agentCleanupOptions tells the guest adaptation (final pass) which files of
// the agent's copy to remove from the new VM: exactly what the agent reported.
func agentCleanupOptions(j *Job, src *Node, o map[string]string) {
	if j.KeepAgent || src == nil || src.AgentFiles == nil || !src.AgentFiles.InGuest {
		o["agent_cleanup"] = "0"
		return
	}
	af := src.AgentFiles
	var lines []string
	add := func(kind, p string) {
		if p != "" && !strings.ContainsAny(p, "\t\n\r") {
			lines = append(lines, kind+"\t"+p)
		}
	}
	add("program", af.Program)
	add("spool", af.Spool)
	for _, d := range af.Dirs {
		add("dir", d)
	}
	for _, u := range af.Units {
		add("unit", u)
	}
	add("rcline", af.RCLocal)
	for _, t := range af.Tasks {
		add("task", t)
	}
	o["agent_cleanup"] = "1"
	o["agent_os"] = af.OS
	o["agent_system_drive"] = af.SystemDrive
	o["agent_paths"] = strings.Join(lines, "\n")
}

// guestCleanup reads what finalize.sh says it removed of the agent's copy:
//
//	[finalize] agent cleanup: removed|not found|refused|skipped <path>[: why]
//	[finalize] RESULT agent-cleanup removed=N not-found=N refused=N skipped=N
func guestCleanup(j *Job, src *Node, log string) *GuestCleanup {
	if src == nil || src.AgentFiles == nil || !src.AgentFiles.InGuest {
		return nil // nothing of hcimig was on the disks that were copied
	}
	if j.KeepAgent {
		return &GuestCleanup{State: "kept"}
	}
	g := &GuestCleanup{State: "not-run"}
	seen := false
	for _, l := range strings.Split(log, "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "[finalize]"))
		if strings.HasPrefix(l, "WARN: ") {
			l = strings.TrimPrefix(l, "WARN: ")
		}
		if strings.HasPrefix(l, "RESULT agent-cleanup") {
			seen = true
			continue
		}
		rest := strings.TrimPrefix(l, "agent cleanup: ")
		if rest == l {
			continue
		}
		for _, k := range []struct {
			p   string
			dst *[]string
		}{{"removed ", &g.Removed}, {"not found ", &g.NotFound}, {"refused ", &g.Refused}, {"skipped ", &g.Skipped}} {
			if strings.HasPrefix(rest, k.p) {
				*k.dst = append(*k.dst, strings.TrimPrefix(rest, k.p))
				break
			}
		}
	}
	switch {
	case !seen:
	case len(g.Refused) > 0 || len(g.Skipped) > 0:
		g.State = "partial"
	case len(g.Removed) > 0:
		g.State = "removed"
	default:
		g.State = "nothing"
	}
	return g
}
