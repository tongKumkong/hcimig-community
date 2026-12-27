package manager

// The copies before a final copy, while the source keeps serving. The one
// place that decides whether a final copy can start: for a cutover of one
// machine, for the machines of an application group, and for what the Cut
// over dialog says.
//
// A copy holds what the disk was when it began; what is written while it runs
// is still to come. So a final copy, for which the source is paused or off,
// brings over what was written since the START of the copy before it. After a
// copy of six hours that is six hours of writes, also when it ended a minute
// ago. A round before the final copy takes only the part of that time that the
// source needs to write what is read in a second, so each is shorter than the
// one before, and one to three of them leave a few seconds, whatever the size
// of the disks. Until 2026-12-24 the rule asked for the age of the last copy's
// end and made one round, however long that took: a machine of 2 TiB that
// writes 10 MiB/s was off for up to 39 minutes instead of half a minute.

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const (
	// roundLeft: more than this left for the final copy to read, and another
	// round comes first.
	roundLeft = 30 * time.Second
	// roundsMax: so many rounds of one cutover at most. With writes at half
	// the speed they are copied at, the fifth leaves a thirtieth.
	roundsMax = 5
	// roundPays: a round must take less than this part of the time whose
	// writes it brings over, or what it leaves is about what it found.
	roundPays = 2.0 / 3
	// spanTrusted: how much a machine writes in some time says how much it
	// writes in a part of it, down to this fraction. In twenty hours a
	// database writes the same places many times over, which are copied
	// once: by those hours, twenty minutes of it look like nothing.
	spanTrusted = 3
)

// roundNext is what comes next in a cutover asked for at some moment.
type roundNext struct {
	// what: "compare" (every block, the source's record is not relied on),
	// "catch-up" (what was written since the last copy) or "" (the final
	// copy).
	what  string
	no    int           // the number of that copy in this cutover, 1 the first
	takes time.Duration // about how long it takes; 0: not known
	since time.Duration // since the start of the last copy
	left  time.Duration // about how long a final copy started now reads what was written since; -1: not known
	tried bool          // a cutover was tried since the last copy: the next one also compares what that one wrote
	first bool          // no copy has ended well yet: the first one comes before the cutover
	disks bool          // disks that no copy has yet are to be copied: they come first (emptydisks.go)
	still bool          // the last copy was read while Windows ran: this one is from shadow copies (readlive.go)
	// stop: why the rounds end although more than roundLeft is left:
	// "no-gain", "count", "time" ("": they do not).
	stop string
}

// from: ", from shadow copies" where the copy before was not read from them.
func (n roundNext) from() string {
	if n.still {
		return ", from shadow copies this time"
	}
	return ""
}

// nextRound decides it for a cutover of j asked for at asked, whose final copy
// may start until until (zero: any time). m.mu held.
func (m *Manager) nextRound(j *Job, asked, until, now time.Time) roundNext {
	made, compared := 0, false
	for i := range j.Passes {
		if p := &j.Passes[i]; p.OK && !p.Final && !p.Start.Before(asked) {
			made++
			compared = compared || p.CompareAll
		}
	}
	last, n := lastCopy(j), roundNext{no: made + 1, left: -1}
	if need, dur := m.compareFirst(j); need && (!compared || m.lastLeftNoRecord(j)) {
		n.what, n.takes = "compare", dur
		return n
	}
	if last == nil && j.Params["catch_up"] != "off" && m.srcServes(j) {
		// Everything is still to be brought over. The final copy would do it with
		// the source paused, off the network or off for all that time: more than a
		// day for a large file server (the lab, 2026-12-25).
		n.what, n.first = "catch-up", true
		return n
	}
	if comesFirst(j) && m.srcServes(j) {
		n.what, n.disks, n.since, n.takes = "catch-up", true, now.Sub(last.Start), toComeTime(j)
		return n
	}
	if f := forecast(j); j.Params["catch_up"] == "off" || f == nil || f.Reads != "written" || last == nil {
		// Switched off for this machine; or a source that was not written
		// to, which is short already, or one that cannot say what changed
		// and would only be read in full twice.
		return n
	}
	n.since = now.Sub(last.Start)
	if attemptSince(j) {
		n.what, n.tried, n.takes = "catch-up", true, m.compareNow(j)
		return n
	}
	n.takes, n.left = m.catchUpNow(j, n.since), writtenTime(j, n.since)
	if last.Shadow == passLive && (until.IsZero() || !now.Add(n.takes).After(until)) {
		n.what, n.still = "catch-up", true
		return n
	}
	if made == 0 && n.since > catchUpAfter {
		n.what = "catch-up" // what the copies before it wrote says little of today
		return n
	}
	switch {
	case n.left <= roundLeft && (n.since <= catchUpAfter || n.left >= 0 && copySpan(j, last) <= spanTrusted*n.since):
		return n
	case !pays(j, last):
		n.stop = "no-gain"
	case made >= roundsMax:
		n.stop = "count"
	case !until.IsZero() && now.Add(n.takes).After(until):
		n.stop = "time"
	}
	if n.stop == "" {
		n.what = "catch-up"
	}
	return n
}

// pays: after j's last good copy, one more would leave clearly less than that
// one did: it took clearly less time than what it brought over took to be
// written. True where no copy says so yet. m.mu held.
func pays(j *Job, last *Pass) bool {
	before := copyBefore(j, last)
	switch {
	case before == nil || last.CompareAll:
		return true // it read everything: its time says nothing of the writes
	case recordFailed(last):
		return !recordFailed(before) // once is the end of a record, twice is how this source is
	}
	return last.Seconds < roundPays*copySpan(j, last).Seconds()
}

// recordFailed: p was to go by the source's record and read everything all
// the same.
func recordFailed(p *Pass) bool {
	return !p.CompareAll && !p.Unchanged && p.NotRead == 0 && p.Compared > 0
}

// copySpan: the time whose writes p, a good copy of j, brought over; 0: p is
// the first one.
func copySpan(j *Job, p *Pass) time.Duration {
	before := copyBefore(j, p)
	if before == nil {
		return 0
	}
	return p.Start.Sub(before.Start)
}

// copyBefore: the good copy before p, not a final one; nil: p is the first.
func copyBefore(j *Job, p *Pass) (before *Pass) {
	for i := range j.Passes {
		q := &j.Passes[i]
		if q == p {
			break
		}
		if q.OK && !q.Final {
			before = q
		}
	}
	return before
}

// lastCopy: j's last good copy, not a final one; nil: there is none.
func lastCopy(j *Job) *Pass { return copyBefore(j, nil) }

// writtenTime: about how long it takes to read and bring over what j's source
// writes in span, by how much it wrote before its last copy and by the most
// that a copy of it brought over in a second. Without the time it takes to
// open the source, which no round makes shorter. -1: no copy says it.
func writtenTime(j *Job, span time.Duration) time.Duration {
	n, speed := writtenIn(j, span), 0.0
	if n <= 0 {
		return time.Duration(n)
	}
	for i := range j.Passes {
		if p := &j.Passes[i]; p.OK && !p.Final && p.Seconds > 0 {
			if s := float64(broughtOver(p)) / p.Seconds; s > speed {
				speed = s
			}
		}
	}
	if speed == 0 {
		return -1
	}
	return time.Duration(n / speed * float64(time.Second))
}

// writtenIn: about how many bytes a copy of j brings over of what its source writes in span, by
// how much it wrote before its last copy. -1: no copy says it.
func writtenIn(j *Job, span time.Duration) float64 {
	last := lastCopy(j)
	if last == nil {
		return -1
	}
	before := copySpan(j, last)
	if before <= 0 {
		return -1
	}
	return span.Seconds() / before.Seconds() * float64(broughtOver(last))
}

// broughtOver: how much p read because it had been written, or sent.
func broughtOver(p *Pass) int64 {
	if p.Written > p.Changed {
		return p.Written
	}
	return p.Changed
}

// cutoverGoesOn: a copy before the final copy of j's cutover has ended well:
// another round, or the final copy. m.mu held.
func (m *Manager) cutoverGoesOn(j *Job, p *Pass) {
	now := time.Now()
	if j.CutoverAsked == nil {
		// The manager was updated while this cutover was on its way, from a
		// release that did not note it: it began with this copy. Without a
		// moment to count from, its rounds would never end.
		asked := p.Start
		j.CutoverAsked = &asked
	}
	until, _ := m.finalUntil(j)
	n := m.nextRound(j, *j.CutoverAsked, until, now)
	if n.what == "catch-up" && m.groupHolding(j) != nil {
		n.what = "" // its application is down already: a round would add to that
	}
	if n.what != "" {
		j.AuditNext = j.AuditNext || n.what == "compare"
		j.cutoverNow = true // it does not wait its turn
		err := m.startPass(j, false)
		j.cutoverNow = false
		if err == nil {
			j.logStep(trace.Info, "cutover.catch-up", trace.PhStart, fmt.Sprintf("round %d before the final copy: the last one took %s and brought over %s. What the source wrote meanwhile%s is copied now as well%s, %s; the final copy then has less to bring over",
				n.no, time.Duration(p.Seconds*float64(time.Second)).Round(time.Second), transfer.Human(broughtOver(p)), leftWords(n.left), n.from(), m.srcMeanwhile(j)),
				trace.F{"round": n.no, "brought_over": broughtOver(p), "left_s": int64(n.left.Seconds())})
			return
		}
		j.AuditNext = false // the final copy says what is in the way, if it is still there
	}
	if why, step := m.waitsBefore(j); why != "" && m.cutoverWaitsBefore(j, now, why, step) == nil {
		return // another cutover has found it out since this one began
	}
	if why, left := m.disksWait(j); why != "" && m.srcServes(j) {
		// The final copy would wait for that, with the source paused or off.
		if u := cutoverUntil(now, left); j.CutoverFor == nil && j.CutoverUntil != nil && u.After(*j.CutoverUntil) {
			j.CutoverUntil = &u // as for one that is ordered now (cutoverAfterDisks)
		}
		if m.cutoverWaitsBefore(j, now, why, "cutover.plan") == nil {
			return
		}
	}
	j.ThenCutover, j.CutoverUntil = false, nil
	if err := m.startPass(j, true); err != nil {
		j.logStep(trace.Warn, "cutover.catch-up", trace.PhFail, "the copy before the cutover finished, but the final copy could not be started ("+err.Error()+"): the source was not paused and nothing was switched. Choose Cut over again", nil)
		return
	}
	msg := "the copy before the cutover is finished; the final copy starts now"
	if n.no > 2 {
		msg = fmt.Sprintf("the %d copies before the cutover are finished; the final copy starts now", n.no-1)
	}
	msg += leftWords(n.left)
	level := trace.Info
	switch n.stop {
	case "no-gain":
		level = trace.Warn
		msg += fmt.Sprintf(". Another round would not make the final copy shorter: the last one took %s, and this machine writes about as fast as its changes are copied. The final copy is short at an hour when it writes less",
			time.Duration(p.Seconds*float64(time.Second)).Round(time.Second))
	case "time":
		msg += ". Another round would not be over by " + clockAt(until) + ", when the final copy of this cutover must have begun"
	}
	j.logStep(level, "cutover.catch-up", trace.PhOK, msg, trace.F{"rounds": n.no - 1, "left_s": int64(n.left.Seconds()), "stop": n.stop})
}

// leftWords: " (about 26 s to copy)"; "" when not known or next to nothing.
func leftWords(left time.Duration) string {
	if left < time.Second {
		return ""
	}
	if left >= 2*time.Minute {
		return " (about " + roundMin(left) + " to copy)"
	}
	return fmt.Sprintf(" (about %d s to copy)", int(left.Seconds()+0.5))
}
