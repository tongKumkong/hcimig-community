package manager

// A copy that left no record, and a final copy much longer than was said.
//
// A copy after the first reads what the source names as written since the
// copy before. A copy can end well and leave nothing for the next one to go
// by: a merge on the Hyper-V host took too long and its change ids are gone,
// another product's checkpoint was in the way, an agent's trace could not be
// kept. The cutover after such a copy went straight to its final copy, which
// then compared every disk with the source paused or shut down: 13 hours for
// 4 TiB, at night for a planned one, and nobody had been told. Two rules:
//
//   - The last copy left none, the one before it did (Job.NoRecord 1): a
//     cutover begins with an ordinary copy, as after a cutover that did not
//     happen. It is no extra reading (the same compare, while the source
//     serves), and it mostly leaves a record.
//   - That copy left none either, or the record was lost in another way: the
//     final copy starts by itself only when the person who ordered or planned
//     the cutover was told that it compares whole disks (Job.CutoverSaid).
//     Else a person decides (Job.PlanMissed): the page and the dialog say how
//     long it takes, and Cut over then goes ahead that way at once.

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// What a person was told of the final copy when they ordered or planned a
// cutover (Job.CutoverSaid).
const (
	saidShort = "short" // it reads what was written since the copy before
	saidWhole = "whole" // it compares the whole disks
)

// memoReads: what a copy that goes by mm reads (CutoverForecast.Reads).
func memoReads(mm *transfer.PassMemo) string {
	if mm == nil || len(mm.Tokens) == 0 {
		return "all"
	}
	reads := "written"
	for i, tok := range mm.Tokens {
		switch {
		case i < len(mm.Changes) && mm.Changes[i] != "":
		case tok != "":
			if reads == "written" {
				reads = "unchanged"
			}
		default:
			return "all"
		}
	}
	return reads
}

// keepsRecord: j's source is one that names what was written between two
// copies, as far as is known, and copies go by it. m.mu held.
func (m *Manager) keepsRecord(j *Job) bool {
	if j.NoMemo || j.trackingDead() || m.recordTrust(j).Mode == RecordOff {
		return false
	}
	s := m.shortCutover(m.Nodes[j.SourceNode], nil)
	return s != nil && s.Short
}

// noteRecordLeft: a copy that is not a final one ended well: did it leave a
// record? m.mu held.
func (m *Manager) noteRecordLeft(j *Job) {
	if memoReads(j.Memo) != "all" || !m.keepsRecord(j) {
		j.NoRecord = 0
		return
	}
	j.NoRecord++
	switch j.NoRecord {
	case 1:
		j.logStep(trace.Info, "source.no-record", trace.PhOK, lastNoRecordWords+": the next copy compares every disk (about "+roundMin(m.compareNow(j))+"). A cutover asked for before it makes that copy first, "+m.srcMeanwhile(j), nil)
	case 2:
		lvl, msg := trace.Info, "a second copy left no record of what is written from then on (the copy's log says why): until one does, the final copy of a cutover compares every disk "+m.finalHeld(j)+", about "+roundMin(compareTime(j))
		if at := m.plannedAt(j); at != nil && m.longFinal(j) != "" {
			// It can still be put right, or planned for a longer window.
			lvl = trace.Warn
			msg += ". The cutover planned for " + at.Format("2006-01-02 15:04 MST") + " will not start by itself unless a copy before it leaves a record: choose Cut over then to go ahead that way, or plan it again with that time in mind"
		}
		j.logStep(lvl, "source.no-record", trace.PhOK, msg, nil)
	}
}

// lastNoRecordWords: why there is no record after one such copy.
const lastNoRecordWords = "the last copy left no record of what is written from then on (its log says why)"

// lastLeftNoRecord: the last good copy left no record and the one before it
// did, or was the first: one more copy mostly leaves one. m.mu held.
func (m *Manager) lastLeftNoRecord(j *Job) bool {
	return j.NoRecord == 1 && j.RecordLost == nil && m.keepsRecord(j)
}

// runsAgain: the last good copy read a machine that was switched off, and it has been
// seen running since. That copy noted that nothing is written on it, which holds for as
// long as it is off: the next one compares every disk. m.mu held.
func (m *Manager) runsAgain(j *Job) bool {
	if memoReads(j.Memo) != "unchanged" || j.NoMemo || !canBeFoundOff(m.Nodes[j.SourceNode]) {
		return false
	}
	off, known := m.srcPower(j)
	return known && !off
}

// runsAgainWords: why there is no record then.
const runsAgainWords = "the source was switched off at the last copy and runs now: what was written since it was started is not recorded"

// recordComesBack: the next copy compares everything and leaves a record
// again, as far as is known. m.mu held.
func (m *Manager) recordComesBack(j *Job) bool {
	return j.RecordLost != nil || m.attemptLeftNoRecord(j) || m.lastLeftNoRecord(j) || m.runsAgain(j) && m.keepsRecord(j)
}

// cutoverSaid notes what the page says of the final copy to the person who
// orders or plans j's cutover now: the forecast, or before the first copy
// what is known of the source. m.mu held.
func (m *Manager) cutoverSaid(j *Job) {
	whole := !m.keepsRecord(j)
	if hadGoodCopy(j) {
		whole = (whole || memoReads(j.Memo) == "all" || m.runsAgain(j)) && !m.recordComesBack(j)
	}
	if j.CutoverSaid = saidShort; whole {
		j.CutoverSaid = saidWhole
	}
}

// groupSaid: cutoverSaid for every machine of an application group. m.mu held.
func (m *Manager) groupSaid(js []*Job) {
	for _, j := range js {
		if j.State != "done" {
			m.cutoverSaid(j)
		}
	}
}

// longFinal: why the final copy of j's cutover must not start by itself: it
// would compare whole disks for longer than a cutover should take, and that
// was not said when the cutover was ordered. "": it may. m.mu held.
func (m *Manager) longFinal(j *Job) string {
	if j.CutoverSaid != saidShort {
		return ""
	}
	f := m.forecastFor(j)
	if f == nil || f.Reads != "all" || f.CompareFirst {
		return ""
	}
	d := compareTime(j)
	if d > 0 && d+cutoverOverhead <= CutoverTarget {
		return ""
	}
	return fmt.Sprintf("its final copy would compare the whole disks %s, about %s, which was not known when the cutover was ordered (%s)", m.finalHeld(j), roundMin(d), f.Why)
}

// heldLong drops a cutover whose final copy must not start by itself
// (longFinal), and reports whether it did. at: when it was planned for or
// asked. m.mu held.
func (m *Manager) heldLong(j *Job, now time.Time) bool {
	why := m.longFinal(j)
	if why == "" {
		return false
	}
	pm := &PlanMiss{Why: why, When: now.UTC(), At: now}
	words := ""
	switch {
	case j.CutoverPlan != nil:
		pm.At, words = *j.CutoverPlan, j.planWords()
	case j.CutoverFor != nil:
		pm.At = *j.CutoverFor
		words = "the cutover planned for " + pm.At.Format("2006-01-02 15:04 MST")
	default:
		if pm.Asked = true; j.CutoverAsked != nil {
			pm.At = *j.CutoverAsked
		}
		words = "the cutover started at " + pm.At.Format("2006-01-02 15:04 MST")
	}
	j.noCutoverAfter()
	j.CutoverPlan, j.PlanWait, j.PlanMissed = nil, "", pm
	j.logStep(trace.Warn, "cutover.plan", trace.PhFail, words+" does not go on to its final copy by itself: "+why+". The source keeps running, nothing was done to it and nothing was switched. Choose Cut over to go ahead that way now, or plan it for a time that is long enough",
		trace.F{"at": pm.At, "why": why, "asked": pm.Asked})
	m.save()
	return true
}

// copyOnceMore: the copy before a cutover left no record, and the one before
// it did: one more copy, while the source runs, comes before the final copy.
// The time the cutover has stays what it was (lateWhy). Reports whether it
// was started. m.mu held.
func (m *Manager) copyOnceMore(j *Job) bool {
	if !m.lastLeftNoRecord(j) {
		return false
	}
	j.AuditNext = true
	if err := m.startPass(j, false); err != nil {
		j.AuditNext = false
		return false
	}
	j.logStep(trace.Info, "cutover.compare-first", trace.PhStart, lastNoRecordWords+": the final copy would compare every disk "+m.finalHeld(j)+". One more copy does it first (about "+roundMin(m.compareNow(j))+"), "+m.srcMeanwhile(j)+"; the final copy follows by itself while the time of this cutover lasts", nil)
	return true
}

// retryFromTheCopy: a final copy that broke off is due again, and the record
// it went by was lost meanwhile (the agent or the new VM was started anew, the
// VM moved to another host): it would compare every disk with the source
// waiting. Or it waited for another program, and what the source wrote in that
// time is to come (heldStale). While the source serves, the cutover begins again
// as one asked for now, with that copy first; not when the source went off for
// it, or may have. Reports whether it did (or whether that copy waits for its
// source). m.mu held.
func (m *Manager) retryFromTheCopy(j *Job) bool {
	lost, since := j.RecordLost != nil, m.heldStale(j)
	if !j.RetryFinal || !lost && since == 0 || j.SrcOffFirst || j.SrcNetOffFirst || j.SrcOffOrder != nil && !j.SrcOffOrder.RanOn {
		return false
	}
	if st, ok := m.receiverStatus(j); ok && (st.Finalized || st.Phase == "finalizing") {
		return false // it has that final copy already, and says so
	}
	why, dur := recordLostWords(j), m.compareNow(j)
	j.AuditNext, j.ThenCutover = lost, true
	if err := m.startPass(j, false); err != nil {
		j.AuditNext, j.ThenCutover = false, false
		return false
	}
	j.FinalTries, j.FinalWhy = j.RetryNo, j.RetryWhy
	if j.CutoverFor == nil && j.CutoverUntil == nil {
		from := m.now()
		if j.CutoverAsked != nil {
			from = *j.CutoverAsked
		}
		until := cutoverUntil(from, 0)
		j.CutoverUntil = &until
	}
	if j.State != "syncing" {
		return true // it waits for its source, as the final copy would have
	}
	if !lost {
		j.logStep(trace.Info, "cutover.catch-up", trace.PhStart, fmt.Sprintf("the cutover waited until the source was free, and the last copy began %s ago: what was written since then is copied first, %s. The final copy follows by itself and has only the last moments to bring over",
			since.Round(time.Second), m.srcMeanwhile(j)), trace.F{"last_copy_age_s": int64(since.Seconds())})
		return true
	}
	j.logStep(trace.Info, "cutover.compare-first", trace.PhStart, "the final copy broke off, and "+why+": tried again as it was, it would compare every disk "+m.finalHeld(j)+". A copy does it first (about "+roundMin(dur)+"), "+m.srcMeanwhile(j)+"; the final copy follows by itself while the time of this cutover lasts", nil)
	return true
}

// heldStale: j's final copy waited for another program, and the last copy began
// so long ago that a cutover asked for now would copy once more first, which
// can end in this cutover's time; how long ago, or 0. In a group whose first
// sources are off only final copies are made. m.mu held.
func (m *Manager) heldStale(j *Job) time.Duration {
	last, f := lastCopy(j), forecast(j)
	if j.RetryWhy != retryWhyHeld || m.groupHolding(j) != nil || j.Params["catch_up"] == "off" || last == nil || f == nil || f.Reads != "written" {
		return 0
	}
	now := m.now()
	since := now.Sub(last.Start)
	if until, _ := m.finalUntil(j); since <= catchUpAfter || !until.IsZero() && now.Add(catchUpTime(j, since)).After(until) {
		return 0
	}
	return since
}
