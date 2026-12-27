package manager

// A copy that is to start by itself, of a machine that does not report in at the moment.
//
// Servers are restarted on a patch night, a site has no line for two minutes or for a night,
// a collector is updated: such a machine comes back, and nobody thinks of its copy then. A copy
// that waits its turn keeps its place in the line meanwhile, and the next one goes. (Until
// 2026-12-27 only that of a PC did (away.go). Two minutes without a line took all servers of a
// site out of their lines, and each had to be started again by a person.) One that a person
// asked for, or that is to start by itself for another reason, waits as well (waitsOn), and one
// that broke off because its machine fell silent goes back to its place in the line without
// spending a try on it (backInLine). However long it takes: no person is needed for it.
//
// Not where waiting brings nobody back: a new VM that still starts from its own disk, a
// connection that was removed, a VM that was put back. Its page says what to do (startPass).
// Nor for a cutover: what is in its way is said at once.

import (
	"strings"
	"time"

	"hcimig/internal/trace"
)

// Why a machine is not there, as a part of a line. The whole sentence, with what to look at,
// stands where a copy is refused for it.
const (
	sourceSilent = "the source is not reporting in"
	vmSilent     = "the new VM is not reporting in"
	readerSilent = "the reader of this VM is not reporting in"
	lookThere    = ": check that it is on and that hcimig runs there"

	placeKept = "; it keeps its place in the line"
	whenBack  = ", and its copy starts when it is back"
	afterThat = ", and its copy starts after that"

	startsBack  = "this copy starts by itself when it is back"
	startsAfter = "this copy starts by itself after that"
	startsThere = "this copy starts by itself when it reports in. If it was ended by hand, start it again there" // (Node.left)
)

// notThere: an ordinary copy of j cannot start now, because its source or its new VM does not
// report in. m.mu held.
func (m *Manager) notThere(j *Job) bool { return !m.bothReport(j) && !m.forCutover(j) }

// silentWhy: which side of j is not there, and why, for an ordinary copy that waits for it
// (notThere). "": waiting brings nobody back, or nobody is waited for. asks: only a person can
// bring it back, and why says how. A reader is started again by this (readerBack). m.mu held.
func (m *Manager) silentWhy(j *Job) (why string, asks bool) {
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	switch {
	case !m.notThere(j) || j.Claimed != nil || src.putBack():
		return "", false
	case !rcv.online() && (j.GivenUpSwitched || m.switchedBeforeHold(j)):
		return "", false
	case src.online():
		return vmSilent, false
	case aPC(src):
		return strings.TrimPrefix(awayWaits, "waits: "), false
	case src.left() != "":
		return src.left(), false
	case src.VMRef == "":
		return sourceSilent, false
	}
	started, off := m.readerBack(src)
	if started == "" && off == "" {
		off = m.ownReaderOff(src)
	}
	switch {
	case off == readerNoConn:
		return "", false
	case started != "":
		return started, false
	case strings.HasSuffix(off, lookThere):
		return strings.TrimSuffix(off, lookThere), false
	case strings.HasPrefix(off, readerSilent):
		return readerSilent, false
	}
	return off, true
}

// whyAway is silentWhy for a copy that waits and is looked at again and again: asked once a
// minute, because the list of a reader's host is read for it. m.mu held.
func (m *Manager) whyAway(j *Job) (why string, asks bool) {
	if !m.notThere(j) {
		j.awayAt, j.awayWhy, j.awayAsks = time.Time{}, "", false
	} else if now := m.now(); now.Sub(j.awayAt) >= time.Minute {
		j.awayAt = now
		j.awayWhy, j.awayAsks = m.silentWhy(j)
	}
	return j.awayWhy, j.awayAsks
}

// inLineAway is the line of a copy that keeps its place while its machine is away; "" when it
// is not, or when it is not waited for. m.mu held.
func (m *Manager) inLineAway(j *Job) string {
	why, asks := m.whyAway(j)
	switch {
	case why == "":
		return ""
	case asks:
		return "waits: " + why + placeKept + afterThat
	}
	return "waits: " + why + placeKept + whenBack
}

// orderCopy starts the copy of j that a person asked for. While its machine is away the copy
// waits for it: nobody has to come back only to press a button. What a person has to do first is
// said at once, and so is that the source of a cutover that waits does not report. m.mu held.
func (m *Manager) orderCopy(j *Job) error {
	err := m.startPass(j, false)
	if err == nil {
		return nil
	}
	switch {
	case j.State != "ready" && j.State != "synced" && j.State != "failed", cutoverHeld(j):
		return err
	}
	j.awayAt = time.Time{} // asked now
	if _, asks := m.whyAway(j); asks || !m.waitsOn(j) {
		return err
	}
	m.lostOver(j, "sync") // no cutover is wanted any more, as when it starts at once
	return nil
}

// waitsOn: a copy of j could not start. When that is because its machine is away, it waits until
// it is back, however long that takes; false: it does not start by itself. m.mu held.
func (m *Manager) waitsOn(j *Job) bool {
	why, asks := m.whyAway(j)
	switch {
	case why == "":
		return false
	case j.QueuedAt != nil:
		if _, in := m.noCopies(j, m.now()); !in {
			j.Detail = m.inLineAway(j) // its place (queueTick), and no longer a time without copies
		}
	case asks:
		m.waitForSource(j, why, startsAfter)
	case why == m.Nodes[j.SourceNode].left():
		m.waitForSource(j, why, startsThere)
	default:
		m.waitForSource(j, why, startsBack)
	}
	return true
}

// backInLine: the next try of the copy of j is due, and its machine is away. No try is spent on
// that: the copy goes to the place in the line that it had, and starts when the machine is back.
// One that is tried every hour goes to the end: it holds its place in the host for as long as it
// does not get through. m.mu held.
func (m *Manager) backInLine(j *Job) bool {
	j.awayAt = time.Time{}
	line := m.inLineAway(j)
	if line == "" || j.RetryFinal {
		return false
	}
	at, now := m.now(), m.now()
	if n := len(j.Passes); n > 0 && !j.notThrough() {
		at = j.Passes[n-1].Start
	}
	j.AheadOfLine = j.AheadOfLine || m.againAtOnce(j)
	j.QueuedAt, j.WaitFrom, j.RetryAt = &at, &now, nil
	j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = "", "", 0, 0, ""
	j.Detail = line
	m.logEvent(j, line, trace.Event{Level: trace.Info, Step: "pass.retry", Ph: trace.PhStart, Msg: line, F: trace.F{"try": j.RetryNo}})
	m.save()
	return true
}

// mayGoOn: the source of j is back from a silence in which the manager lost sight of its copy, and
// its program may still be at it: it says so in a moment (resumeLost), and none starts beside it
// until then. Not when that program was started anew since, or says itself that it runs none.
// m.mu held.
func (m *Manager) mayGoOn(j *Job) bool {
	src, n := m.Nodes[j.SourceNode], len(j.Passes)
	switch {
	case j.State != "failed" || j.LostPass == 0 || j.LostPass != j.PassNo || n == 0 || src == nil || !src.online(),
		src.startedAt.After(j.Passes[n-1].Start), src.runs != nil && src.runs.Job == "" && src.runsSaid >= 2:
		return false
	}
	return !src.wasOn || m.now().Sub(src.backAt) < awayGrace
}
