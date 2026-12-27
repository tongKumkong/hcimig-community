package manager

// Copies of a Windows machine that are read while Windows runs.
//
// Its agent reads every copy from a shadow copy set. On a file server of many
// terabytes that takes minutes at each copy before anything is read, and for as
// long as the copy runs it costs the machine memory and a copy of what was there
// before each write (the first copy: for days). Only a copy that a VM is to be
// started from needs it. Where the writes to the disks are recorded and that
// record is trusted, the other copies can be read while Windows runs: the next
// copy brings what they missed (source/readlive.go).
//
// Switched on in Settings (Options.WindowsLiveCopies; default off). Then these
// are still read from shadow copies:
//
//   - the final copy, always, and the last copy before it while the source still
//     serves, when there is time for one (nextRound): it finds out whether
//     Windows makes the shadow copies, which volumes get none, and whether the
//     record missed anything;
//   - one right after each long copy that was read while Windows ran, so that the
//     new VM holds a state of the machine that could be started, should the
//     source be lost (shadowDue);
//   - one a week at least, because only such a copy tests the record;
//   - the one that a person orders, and all of that machine for a day after it:
//     that is how they get a state for a test start, or to clone the new VM by
//     hand;
//   - every copy that compares because something is in doubt or the last one left
//     no record, and all of a machine whose record is not trusted, or whose
//     cutover makes no copy of its own first (catch_up=off).
//
// The agent decides by volume and disk, and says in each copy's note what it did
// (ShadowNote.ByRecord). One that does not know the order, or that cannot do it,
// makes the set as in every copy, and nothing here is different then.

import "time"

const (
	// passLive is Pass.Shadow of a copy that was ordered to be read while
	// Windows runs. It says so from the order on: when its reader never told how
	// it was read, that is what has to be taken for true.
	passLive = "live"

	shadowEvery = 7 * 24 * time.Hour
	shadowFor   = 24 * time.Hour
)

// readsLive: the copy of j that starts now is ordered to be read while Windows
// runs. m.mu held.
func (m *Manager) readsLive(j *Job, src *Node, final bool) bool {
	if final || !m.Options.WindowsLiveCopies || src == nil || !byWindowsAgent(src.Machine) || j.Params["catch_up"] == "off" ||
		m.recordTrust(j).Mode != RecordTrusted || j.NoMemo || j.NoRecord > 0 || j.RehashNext || j.strayWrote() != nil || shadowDue(j) {
		return false
	}
	if j.Memo == nil || j.RecordLost != nil {
		return true // it reads everything, for hours or days: on the way to a cutover too
	}
	if j.AuditNext || m.forCutover(j) || m.aheadDue(j) {
		return false
	}
	now := m.now()
	if j.ShadowAt == nil || now.Sub(*j.ShadowAt) >= shadowEvery {
		return false
	}
	// (Theirs can have waited its turn for longer than that day.)
	return j.ShadowAsked == nil || now.Sub(*j.ShadowAsked) >= shadowFor && j.ShadowAt.After(*j.ShadowAsked)
}

// shadowDue: j's last good copy was a long one read while Windows ran, and the
// one from shadow copies that belongs to it is still to be made.
func shadowDue(j *Job) bool {
	p := lastCopy(j)
	return p != nil && p.Shadow == passLive && j.ShadowAt == nil
}

// shadowNoted: p, a copy of j that is not a final one, ended well. m.mu held.
func (m *Manager) shadowNoted(j *Job, p *Pass) {
	switch {
	case !m.Options.WindowsLiveCopies || p.Shadow == "":
	case p.Shadow != passLive:
		at := p.Start
		j.ShadowAt = &at
	case p.CompareAll || recordFailed(p):
		j.ShadowAt = nil
	}
}

// shadowWanted: a person ordered a copy of j. m.mu held.
func (m *Manager) shadowWanted(j *Job) {
	if src := m.Nodes[j.SourceNode]; m.Options.WindowsLiveCopies && src != nil && byWindowsAgent(src.Machine) && lastCopy(j) != nil {
		now := m.now()
		j.ShadowAsked = &now
	}
}
