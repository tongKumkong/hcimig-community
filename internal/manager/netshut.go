package manager

import (
	"fmt"
	"net"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// The network of a Windows source shut for its final copy.
//
// A Windows machine read by the agent inside it cannot have its writes
// paused, and it cannot be shut down before its final copy, because its agent
// would go with it. So it served on from its shadow copy until it was off:
// through the copy, the adaptation and the switch of the new VM to its own
// disk. What it confirmed to a client in those minutes is on no copy.
//
// Where a person chose that it is shut down or taken off the network at the
// cutover, its agent therefore shuts its network first (Command.ShutNet): for
// everything but hcimig, before the shadow copies are made, and until the
// machine is off (cmd/hcimig/netshut.go says how, and when it opens again by
// itself). Never for a source that is left running, and only where the job's
// setting net_shut says so (netShutWanted).
//
// This side orders it, lets the agent know the addresses it looks from (its
// looks at the source's address go on to say when the machine is off,
// srcgone.go), says "release-source" as soon as the job is not in its cutover
// any more, and records from when to when nobody was served.

const (
	// KnowsNetShut: the agent on this Windows can do it.
	KnowsNetShut = "net-shut"
	// KnowsDirectoryLast: with the network shut, it has the directory service of
	// a domain controller run on until the final copy has ended, and stops it
	// then (cmd/hcimig/directory.go).
	KnowsDirectoryLast = "directory-last"
)

// netShutAuto is what a job's setting net_shut comes to when nobody chose:
// "auto", or not set. The console, its demo, the notes and the record follow
// it; docs/changes.md and docs/changes.th.md say it in one sentence each
// (section 2.5; TestDocsSayWhatNetShutAutoIs).
const netShutAuto = true

// netShutWanted: the job's setting net_shut (auto, on, off), by which its
// source's network is shut for the final copy where that can be done. Without
// a choice of its own, shutdown_order=after counts too: the source is to go
// off after the cutover and to serve until then.
func netShutWanted(j *Job) bool {
	if j != nil {
		switch j.Params["net_shut"] {
		case "on":
			return true
		case "off":
			return false
		}
		if j.Params["shutdown_order"] == "after" {
			return false
		}
	}
	return netShutAuto
}

// netShutAsked: the agent of j's source is asked to shut its network for the final
// copy if the source is to go off at the cutover. The agent decides, at that moment.
func netShutAsked(j *Job, src *Node) bool {
	return netShutWanted(j) && agentInside(src) && src.Machine.Platform == "windows" && contains(src.Knows, KnowsNetShut)
}

// netShutReady: and by what the agent saw last it will do it. What is promised before
// a cutover goes by this: a machine whose disks come over the network serves on.
func netShutReady(j *Job, src *Node) bool {
	return netShutAsked(j, src) && src.Machine.NetStays == ""
}

// netShutFits: the final copy of j has its source's network shut, with after
// chosen for the source.
func netShutFits(j *Job, src *Node, after string) bool {
	return (after == "shutdown" || after == "disconnect") && netShutReady(j, src)
}

// netShutMissed: a person chose net_shut=on, the source goes off at the
// cutover, and its agent does not know how ("": nothing to say).
func netShutMissed(j *Job, src *Node) string {
	if j.Params["net_shut"] != "on" || j.after() == "keep" || !agentInside(src) || src.Machine.Platform != "windows" || contains(src.Knows, KnowsNetShut) {
		return ""
	}
	return "the source's network stays open during the final copy, although this machine's setting net_shut is on: the agent there is from a release that cannot shut it (hcimig updates an installed agent by itself). What the machine confirms to its clients after its shadow copy is not on the new VM"
}

// lookAddrs: the addresses this manager's looks at a source can come from.
func (m *Manager) lookAddrs() (out []string) {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.IsGlobalUnicast() {
			out = append(out, n.IP.String())
		}
	}
	return out
}

func netShutText(at time.Time) string {
	return "the source's network is shut for everything but hcimig since " + clockAt(at)
}

// netShutSaid takes the word in a report of j's running final copy: how long
// the source's network has been shut. m.mu held.
func (m *Manager) netShutSaid(j *Job, r *Report) {
	switch {
	case r.Pass != 0 && r.Pass != j.PassNo:
	case r.NetShutMS > 0 && j.SrcNetShut == nil:
		at := time.Now().Add(-time.Duration(r.NetShutMS) * time.Millisecond).UTC()
		j.SrcNetShut = &at
		if j.State == "cutover" && j.Detail == finalRunning {
			j.Detail += "; " + netShutText(at)
		}
		for _, r := range rolesOf(j) {
			if r.Kind == inventory.RoleVMHost {
				j.logStep(trace.Warn, "source.net-shut", trace.PhOK, "the virtual machines that this source runs itself ("+inventory.RoleLabel(r)+"; when it last reported: "+r.Evidence+") are not held by that: those that still run serve on, and what they write from now on is not on the new VM", nil)
			}
		}
		m.save()
	case r.NetShutMS == 0 && r.Done && j.SrcNetShut != nil:
		m.netOpened(j, time.Now())
		m.save()
	}
}

// netOpened: the source is back on its network since at. m.mu held.
func (m *Manager) netOpened(j *Job, at time.Time) {
	j.SrcNetShut, j.SrcNetKeep, j.SrcNetStays = nil, false, false
	j.finalAlone()
	if at = at.UTC(); j.FinalMoment != nil && j.FinalLetGo == nil {
		j.FinalLetGo = &at
	}
}

// netOpenEvent takes the agent's step source.net-open: it says itself why.
// Reports whether the job changed. m.mu held.
func (m *Manager) netOpenEvent(j *Job, e *trace.Event) bool {
	if e.Step != "source.net-open" || e.Role != "source" || j.SrcNetShut == nil {
		return false
	}
	if e.Pass != j.PassNo && e.When().Before(*j.SrcNetShut) {
		return false // of an earlier time it was shut
	}
	if j.SrcNetKeep && !j.srcOffAt.IsZero() {
		return false // it had said that it goes off: its cards are down, or it is
	}
	m.netOpened(j, e.When())
	return true
}

// takeNetShut is asked when the source gets its order at the end of the
// cutover: since when is its network shut (zero: it is not)? m.mu held.
func (m *Manager) takeNetShut(j *Job, src *Node, off bool) time.Time {
	switch {
	case j.SrcNetShut == nil:
		return time.Time{}
	case !off: // cannot be chosen so (netShutFits); the source is not left shut
		j.SrcNetShut = nil
		if src != nil {
			m.enqueue(src, Command{Cmd: "release-source", Job: j.ID, Pass: j.PassNo})
		}
		return time.Time{}
	}
	j.SrcNetKeep, j.SrcNetStays = true, false
	return *j.SrcNetShut
}

// netEnds: j's source is told to shut down, and nothing says that its network
// stays shut to the end. Windows ends hcimig on its way down before the
// services, and the shares after everything else: they were served for eight
// seconds more on the lab, 2026-12-25. m.mu held.
func netEnds(j *Job) bool { return j.after() == "shutdown" && !j.SrcNetStays }

// netShutHow is added to the order a source with its network shut gets.
func netShutHow(since time.Time) string {
	return fmt.Sprintf(", with its network shut until then as it has been since %s", clockAt(since))
}

// netShutTick opens the network of sources that was shut for a cutover that
// is over without having taken them off. m.mu held.
func (m *Manager) netShutTick() {
	for _, j := range m.Jobs {
		if j.SrcNetShut == nil || j.SrcNetKeep || j.State == "cutover" {
			continue
		}
		j.SrcNetShut = nil
		if src := m.Nodes[j.SourceNode]; src != nil {
			m.enqueue(src, Command{Cmd: "release-source", Job: j.ID, Pass: j.PassNo})
			j.logStep(trace.Info, "source.net-open", trace.PhStart, "the cutover did not take the source off the network: the source, whose network was still shut for that, is told to open it "+
				"(it does so by itself when it does not reach this manager for 2 minutes)", trace.F{"source": src.Name})
		}
		m.save()
	}
}
