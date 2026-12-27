package manager

// Final copies ahead of their turn.
//
// The final copies of an application group take their moments tier by tier,
// the database last (appgroupcut.go). Where the moment is the beginning of the
// copy (a snapshot, a shadow copy), the next tier's copies follow within
// seconds. A running Linux machine read by its own agent takes it at the end
// (onemoment.go): one tier after the other would add up the times of their
// copies, and the group would stand still for the sum.
//
// So such a machine's final copy starts at once, whatever its tier, with the
// word that it has to wait (Command.MomentWait). It sends the disks, then what
// is written meanwhile, and takes its moment when every tier in front has its
// own (CmdMomentGo): what is left by then is read in a second or two. A
// machine that cannot do that is started at its tier's turn, as before.
//
// A machine that has had its turn stands still, or is off, until the last one
// has had its own. So no turn is given, and no machine of the second kind is
// started, before every copy that runs ahead has sent its disks (groupSends).

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
)

const (
	// CmdMomentGo: it is the turn of a final copy that waits for it.
	CmdMomentGo = "moment-go"
	// KnowsMomentGo is how an agent says that it knows the two
	// (RegisterReq.Knows).
	KnowsMomentGo = "moment-go"
	// KnowsLateStop: it stops the services chosen for a final copy at the
	// end of it, and not before their machine's turn (stopsLate).
	KnowsLateStop = "late-stop"
	// turnAgain: an order that no agent has answered is given again.
	turnAgain = 10 * time.Second
	// turnWaits is said while such a copy waits.
	turnWaits = finalRunning + "; it waits for its turn in the application group"
)

// canRunAhead: this machine's final copy can start before its tier's turn.
// Not where its agent stops services before the copy: they would stand still
// for as long as it waits. m.mu held.
func (m *Manager) canRunAhead(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	return liveLinux(src) && contains(src.Knows, KnowsMomentGo) && !shutdownFirst(j, src) && !disconnectFirst(j, src) &&
		(len(stopServices(j)) == 0 || contains(src.Knows, KnowsLateStop)) &&
		(j.OneMoment == nil || len(j.OneMoment.Disks) == 0) // its writes are recorded: the moment can wait for the end
}

// turnsBegan: a machine of the group has had its turn: its writes may be paused, or
// its source off.
func (c *GroupCut) turnsBegan() bool {
	for _, mem := range c.Members {
		if mem.Turn != nil || mem.FinalAsked != nil && !mem.Ahead {
			return true
		}
	}
	return false
}

// groupSends starts the final copies that can run ahead of their turn, before the first
// turn is given, and reports whether that has to wait for one of them. m.mu held.
func (m *Manager) groupSends(g *AppGroup, now time.Time) (wait bool) {
	c, ids := g.Cut, m.groupActive(g.Cut)
	if len(ids) < 2 || c.turnsBegan() {
		return false
	}
	ahead := false
	for _, id := range ids {
		j, mem := m.Jobs[id], c.Members[id]
		if mem.FinalAsked == nil && m.canRunAhead(j) {
			m.groupStartFinal(g, j, mem)
		}
		ahead = ahead || mem.Ahead
		wait = m.stillSends(j, mem, now) || wait
	}
	if ahead && !wait {
		m.groupLog(g, trace.Info, trace.PhOK, fmt.Sprintf("the final copies that wait for their turn have sent their disks, while every source kept working. It is tier %d's turn", c.Tier), nil)
	}
	return wait
}

// stillSends: the final copy of j runs ahead of its turn and has not sent its disks yet.
// One that has moved nothing for the group's hold time is not waited for. m.mu held.
func (m *Manager) stillSends(j *Job, mem *GroupMember, now time.Time) bool {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !mem.Ahead || mem.Turn != nil || mem.TurnWaits == j.PassNo || j.GroupWait != nil || memberFailed(mem, j) {
		return false
	}
	from := *mem.FinalAsked
	if j.MovedAt != nil && j.MovedAt.After(from) {
		from = *j.MovedAt
	}
	return now.Sub(from) < holdAfter(g)
}

// groupAhead: the final copy of j that is ordered now has to wait for its
// turn. m.mu held.
func (m *Manager) groupAhead(j *Job) bool {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() {
		return false
	}
	mem := g.Cut.Members[j.ID]
	return mem != nil && mem.Out == "" && mem.Ahead && mem.Turn == nil
}

// groupTurn: it is this machine's tier's turn. A final copy that waits for it
// is told, until its agent has answered. m.mu held.
func (m *Manager) groupTurn(j *Job, mem *GroupMember, now time.Time) {
	if !mem.Ahead {
		return
	}
	if mem.Turn == nil {
		mem.Turn = &now
	}
	src := m.Nodes[j.SourceNode]
	if mem.TurnHeard == j.PassNo || mem.Moment != nil || j.State != "cutover" || src == nil || now.Sub(mem.turnSent) < turnAgain {
		return
	}
	if src.ordered(CmdMomentGo) {
		return
	}
	mem.turnSent = now
	m.enqueue(src, Command{Cmd: CmdMomentGo, Job: j.ID, Pass: j.PassNo})
}

// groupTurnSaid: the agent began to wait: its copy has sent the disks. Or it heard that
// it is its turn. Only the good end of its step says that: "I wait" is a line of the step
// as well, and a copy that broke off while it waited has heard nothing. (The lab, 25 December
// 2026: the second of three tiers was ready first, its "I wait" counted as the
// answer, it was never told, and the group stood until it was held.) m.mu held.
func (m *Manager) groupTurnSaid(j *Job, ph string) bool {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() || g.Cut.Members[j.ID] == nil || j.State != "cutover" {
		return false
	}
	mem := g.Cut.Members[j.ID]
	switch {
	case ph == trace.PhStart && mem.TurnHeard != j.PassNo && mem.TurnWaits != j.PassNo:
		mem.TurnWaits = j.PassNo
		if j.Detail == finalRunning {
			j.Detail = turnWaits
		}
		m.groupPoke(j)
		return true
	case ph == trace.PhOK && mem.TurnHeard != j.PassNo:
		mem.TurnHeard = j.PassNo
		if j.Detail == turnWaits {
			j.Detail = finalRunning
		}
		return true
	}
	return false
}
