package manager

// Before the first source of a group goes off, every machine's reader is asked
// whether a final copy could begin now.
//
// A cutover of one machine asks that right before its source goes off: a
// backup that is at work on the VM refuses the copy, and the source must not
// be off for nothing. In a group the web servers go off first and the database
// last. A backup that began on the database after its copy was found when the
// shop was down already, and somebody had to choose at night between waiting,
// going on without the database and giving up. Now the group waits before that,
// with every source serving, and goes on by itself when the backup has ended.
//
// A Windows machine's own agent is asked as well: another program's shadow copy
// stands in the way of its final copy in the same way.
//
// A reader that has no such check, does not answer or cannot ask its platform
// is not waited for: its final copy says it then, as before.

import (
	"fmt"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// groupReadyAgain: a reader whose machine is held is asked again this long
// after its last answer; an answer younger than this holds for the start of
// the final copies.
const groupReadyAgain = time.Minute

// groupHeldCopies: so many copies of a machine that were refused for another
// program count as this wait in one cutover of its group; a reader whose answer
// does not know of a program that its copies meet leaves it to their own tries.
const groupHeldCopies = 3

const groupHeldText = "another program is at work on it, so no source of the group is switched off yet; the group goes on by itself when that has finished"

// groupReadersWait asks them, and reports whether the final copies of the
// group wait: for an answer, or for another program to finish. m.mu held.
func (m *Manager) groupReadersWait(g *AppGroup, now time.Time) bool {
	wait := false
	for _, id := range m.groupActive(g.Cut) {
		wait = m.groupReaderWaits(g, m.Jobs[id], g.Cut.Members[id], now) || wait
		if !g.Cut.active() {
			return true
		}
	}
	return wait
}

// groupReader is who can say whether a final copy of j could begin now: what
// asks its platform, or a Windows machine's own agent. nil: nobody. m.mu held.
func (m *Manager) groupReader(j *Job) *Node {
	src, _ := m.srcLookable(j)
	if n := m.Nodes[j.SourceNode]; src == nil && n != nil && n.online() && contains(n.Knows, KnowsFinalLook) {
		src = n
	}
	return src
}

// groupReaderWaits does it for one machine of the group. m.mu held.
func (m *Manager) groupReaderWaits(g *AppGroup, j *Job, mem *GroupMember, now time.Time) bool {
	src := m.groupReader(j)
	if src == nil {
		mem.Held = ""
		return false
	}
	switch {
	case !mem.readySaid.IsZero() && now.Sub(mem.readySaid) < groupReadyAgain:
	case mem.readyID != "" && now.Sub(mem.readyAsked) < srcLookWait:
		return true // the answer is on its way
	case mem.readyID != "":
		// No answer: not waited for. Another question follows only
		// when the group is still here after a minute.
		mem.readyID, mem.readySaid, mem.Held = "", now, ""
	default:
		opts := map[string]string{"id": proto.NewToken()[:12], "final": "1"}
		if shutdownFirst(j, src) {
			opts["off"] = "1"
		}
		mem.readyID, mem.readyAsked = opts["id"], now
		m.enqueue(src, Command{Cmd: CmdSourceLook, Job: j.ID, Pass: j.PassNo, Options: opts, NeedShadow: needShadow(j)})
		return true
	}
	if mem.Held != "" && now.After(m.groupFinalUntil(g.Cut, j)) {
		m.groupNotStarted(g, fmt.Sprintf("another program was still at work on %s when the final copies had to begin: %s", j.Name, truncRunes(mem.Held, 300)))
	}
	return mem.Held != ""
}

// groupHeldBy: another program is at work on a machine of the group, as far as
// is known. No copies are made then: one of that machine would be refused, and
// the others' rounds are for the time right before the first source goes off.
// m.mu held.
func (m *Manager) groupHeldBy(c *GroupCut) bool {
	for _, id := range m.groupActive(c) {
		if c.Members[id].Held != "" {
			return true
		}
	}
	return false
}

// groupCopyHeld: the copy of a machine before its group's cutover was refused
// because another program is at work on it. That is the same wait, no failure:
// its reader is asked every minute, and the copy is made when the program has
// finished. The copy's own tries come at waits that grow to hours: with them the
// group was held for a person after half an hour, and went on up to an hour
// after the backup. m.mu held.
func (m *Manager) groupCopyHeld(g *AppGroup, j *Job, mem *GroupMember, now time.Time) bool {
	if j.State != "failed" || j.RetryWhy != retryWhyHeld || j.RetryAt == nil || mem.heldCopies >= groupHeldCopies {
		return false
	}
	if m.groupReader(j) == nil {
		return false
	}
	mem.heldCopies++
	mem.Held, mem.readyID, mem.readySaid = j.Passes[len(j.Passes)-1].Error, "", now
	mem.CopyAsked, mem.CopyFailed = nil, nil
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
	j.State, j.Detail, j.FailedStep = "synced", "", "" // the group's page names the machine and the program
	j.logStep(trace.Info, "group.wait-source", trace.PhStart, fmt.Sprintf("the copy before the cutover of application group %s could not begin: another program is at work on this machine. No source of the group is switched off yet: the reader is asked again every minute, and the group goes on by itself", g.Name), trace.F{"app_group": g.Name})
	m.groupLog(g, trace.Info, trace.PhStart, j.Name+": "+groupHeldText+": "+truncRunes(mem.Held, 300), trace.F{"job": j.ID})
	return true
}

// groupReaderSaid takes an answer to that question. Reports whether it was
// one. m.mu held.
func (m *Manager) groupReaderSaid(j *Job, l *SourceLook) bool {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() {
		return false
	}
	mem := g.Cut.Members[j.ID]
	if mem == nil || mem.readyID == "" || l.ID != mem.readyID {
		return false
	}
	now := m.now()
	mem.readyID, mem.readySaid = "", now
	if src, _ := m.srcLookable(j); l.Err == "" {
		m.notePower(src, !l.On, now) // nil, an agent in the machine: no platform said it
	}
	was := mem.Held
	mem.Held = ""
	switch {
	case g.Cut.Phase != "copies-before" || mem.Out != "":
		return true
	case transfer.IsHeld(l.Refuses):
		mem.Held = l.Refuses
		if was == "" {
			j.logStep(trace.Info, "group.wait-source", trace.PhStart, fmt.Sprintf("the final copies of application group %s wait, and no source of it is switched off yet: %s. This machine's reader is asked again every minute, and the group goes on by itself", g.Name, l.Refuses), trace.F{"app_group": g.Name})
			m.groupLog(g, trace.Info, trace.PhStart, j.Name+": "+groupHeldText+": "+truncRunes(l.Refuses, 300), trace.F{"job": j.ID})
		}
	case l.Refuses != "":
		m.groupNotStarted(g, fmt.Sprintf("the final copy of %s could not begin: %s", j.Name, truncRunes(l.Refuses, 400)))
		return true
	case was != "":
		j.logStep(trace.Info, "group.wait-source", trace.PhOK, fmt.Sprintf("the other program has finished with this machine: application group %s goes on", g.Name), trace.F{"app_group": g.Name})
	}
	m.groupPoke(j)
	return true
}
