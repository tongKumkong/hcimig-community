package manager

// An old machine that was left on, and goes on fetching what the new VM should fetch.
//
// Many servers are not called, they call: every few minutes for the shops' sales, a
// partner's files, the mail. A file or a message is there once, and whoever fetches it first
// has it. Left on beside the new VM, for a week, to be safe, the old machine takes its share;
// the numbers do not add up, and nobody looks for them on a machine that was moved.
//
// So its agent goes on noting whom it calls (talks.go), for as long as the new VM is looked
// at after a cutover, where the machine fetched by habit before. It is said when it was seen
// to do so in a full hour after the new VM had taken over, and goes when it stops, or when
// the old machine is off.

import (
	"net/netip"
	"time"

	"hcimig/internal/sockets"
	"hcimig/internal/trace"
)

// rowOldWorks: the old machine does not do the new VM's work as well. It is there only when
// it did.
const rowOldWorks = "old-works"

// fetches: those of the ports in takes at which whoever comes first has it: files, mail,
// messages. (A shared folder or a database may be kept open by a program that does nothing.)
var fetches = map[uint16]bool{
	21: true, 22: true, 990: true, 110: true, 143: true, 993: true, 995: true,
	1414: true, 1883: true, 5671: true, 5672: true, 8883: true, 9092: true, 61613: true, 61616: true,
}

// oldWorksAsked: the agent on the old machine of j is to go on noting whom it calls, also
// longer where it was found to fetch: that is to be seen to end. m.mu held.
func (m *Manager) oldWorksAsked(j *Job) bool {
	return j.OldFetches && m.oldOn(j) && (m.now().Sub(j.cutOverAt()) < usersFor || j.Check.row(rowOldWorks) != nil)
}

// oldWorks takes an hour from it. in: whom it called then.
func (m *Manager) oldWorks(job string, in *sockets.Talks, hour int64) {
	m.talkMu.Lock()
	t := m.readTalks(job)
	m.talkMu.Unlock()
	now := map[netip.AddrPort]bool{}
	for _, c := range in.Calls {
		now[c.To] = !c.Silent
	}
	l, by := t.worksWith(func(to netip.AddrPort) bool { return fetches[to.Port()] && now[to] })
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[job]
	if j == nil || j.Check == nil || !m.oldWorksAsked(j) || time.Unix(hour*3600, 0).Before(j.cutOverAt()) {
		return // (in the hour of the cutover it may have been before that)
	}
	if len(l) == 0 {
		m.oldWorksOver(j, "the old machine does not do that work any more")
		return
	}
	if j.Check.row(rowOldWorks) != nil {
		return // it is said
	}
	at := some(sayCalls(m.partnersNow(t.Site, j.ID), l, by))
	m.wayRow(j, rowOldWorks, rowLook, "the old machine still runs and works on with "+at+". What it takes there is missing on the new VM, and what it sends there comes twice. Shut it down, or stop those programs on it", false, nil)
}

// oldWorksTick: an old machine that is off does nothing. m.mu held.
func (m *Manager) oldWorksTick(j *Job) {
	if j.Check.row(rowOldWorks) != nil && (!m.oldOn(j) || !m.Nodes[j.SourceNode].online()) {
		m.oldWorksOver(j, "the old machine is off, or does not report any more")
	}
}

func (m *Manager) oldWorksOver(j *Job, why string) {
	if c := j.Check; c.drop(rowOldWorks) {
		c.Settled = withoutMark(c.Settled, rowOldWorks)
		j.logStep(trace.Info, "check."+rowOldWorks, trace.PhOK, why, nil)
		m.checkJudge(j, m.now())
		m.save()
	}
}
