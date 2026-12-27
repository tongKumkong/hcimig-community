package manager

// Times without copies ("no copies" in Times and speed, times.go), and the start time of
// a first copy.
//
// At many sites the night belongs to the backups, and at some the day to the
// people who share a line. A copy that runs all night holds its snapshot beside
// the backup's: both are merged in the morning, some backup products read the
// whole VM again at their next backup, and where only one of the two can be at
// a VM, one waits for the other.
//
// In these hours no copy begins by itself, and one that runs when they begin is
// paused at a block. Each keeps its place in the line and goes on by itself
// after them. Not held back:
//
//   - a cutover, with the copies it needs (forCutover);
//   - the last copy before a planned cutover, from when on it has to run to be through by
//     then (aheadAt), where the time after these hours is too short for it. Whoever has no
//     copies by day means the day of a cutover too: the machine's other copies wait;
//   - a copy that a person has start at once (AheadOfLine, Pass.AtOnce);
//   - a copy that ends within minutes.
//
// One that would still run at the time of a planned cutover does not begin after them either: the
// cutover comes first, and copies what is missing (copyTooLate).
//
// A copy that would have to read too much again after a pause (readsAgain) would never end
// if it were paused every night. It stays, and all but stands still until they are over
// (stands). One whose program cannot do that goes on.
//
// The first copy of a machine can have a start time (FirstCopyAt). Until then it waits in
// the same way. Its new VM is made and started at once: what is wrong with a room, a network or
// a boot is seen while somebody is there, not at night. A cutover planned for soon after it does
// not change that: a person gave both times.
//
// What the copies met on their sources says which hours would do (hoursSeen).

import (
	"math"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// timesWait is what a copy waits for that waits for a time in which it may run
// (Job.QueueFor).
const timesWait = "a time for its copies"

// hoursNear: a copy that ends so soon after they began goes on.
const hoursNear = 10 * time.Minute

// noCopy is a time in which a machine's copies wait.
type noCopy struct {
	from  time.Time // a copy that began before is paused
	until time.Time // zero: no time is left that all of by let it have
	by    []timesBy // who keeps it back until then; none: the first copy has a start time
	ahead time.Time // before until: from then on its planned cutover needs this copy; zero: not before
	plan  time.Time // its cutover, planned for too soon after until for a copy that begins then (copyTooLate)
}

// ends: when the copy that waits starts by itself; zero: never.
func (n noCopy) ends() time.Time {
	switch {
	case !n.plan.IsZero():
		return time.Time{}
	case !n.ahead.IsZero():
		return n.ahead
	}
	return n.until
}

// noCopies: whether the copy that j makes now, or next, would wait at t. m.mu held.
func (m *Manager) noCopies(j *Job, t time.Time) (n noCopy, in bool) {
	c, plan := m.timesAt(j, t), m.plannedAt(j)
	starts := j.FirstCopyAt != nil && len(j.Passes) == 0 && t.Before(*j.FirstCopyAt) && (plan == nil || plan.After(*j.FirstCopyAt))
	if len(c.none) == 0 && !starts || m.goesFirst(j) {
		return n, false
	}
	n.from = c.noneFrom
	if starts {
		t = *j.FirstCopyAt
	}
	n.until, n.by = m.copiesAgain(j, t)
	if at, ok := m.aheadAt(j); ok && (n.until.IsZero() || at.Before(n.until)) {
		switch {
		case at.After(t):
			n.ahead = at
		case starts:
			n.until, n.by = t, nil // a person gave both times: only the hours do not hold it
		default:
			return noCopy{}, false
		}
	}
	if at := n.ends(); !at.IsZero() {
		if plan := m.copyTooLate(j, at); plan != nil {
			n.plan = *plan
		}
	}
	return n, true
}

// queueUntil: until when j's copy waits for a time in which it may run; nil: it does not, or
// there is none. m.mu held.
func (m *Manager) queueUntil(j *Job) *time.Time {
	if j.QueuedAt == nil || j.QueueFor != timesWait {
		return nil
	}
	if n, in := m.noCopies(j, m.now()); in {
		if at := n.ends(); !at.IsZero() {
			return &at
		}
	}
	return nil
}

// whyNow says why no copy of j runs now. m.mu held.
func (n noCopy) why(m *Manager, j *Job) string {
	switch now := m.now(); {
	case n.until.IsZero():
		return "no time is left for copies of this machine: Times and speed of " + whoSays(n.by) + " leave it none together. Change one of them"
	case len(n.by) == 0:
		return "its first copy is to start at " + dayClock(n.until, now)
	default:
		return "no copies until " + dayClock(n.until, now) + " (Times and speed of " + whoSays(n.by) + ")"
	}
}

// noCopyWait is the line of a machine whose copy waits. m.mu held.
func (m *Manager) noCopyWait(j *Job, n noCopy) string {
	if !n.plan.IsZero() {
		return cutoverFirst(n.plan, m.now())
	}
	k, then := len(j.Passes), ""
	switch goesOn := k > 0 && j.Passes[k-1].Paused; {
	case n.ends().IsZero():
	case goesOn && !n.ahead.IsZero():
		then = "; this copy goes on by itself at " + dayClock(n.ahead, m.now()) + ", in time for its planned cutover, and what it copied is kept"
	case goesOn:
		then = "; this copy goes on by itself then, and what it copied is kept"
	case !n.ahead.IsZero():
		then = "; this copy starts by itself at " + dayClock(n.ahead, m.now()) + ", in time for its planned cutover"
	default:
		then = "; this copy starts by itself then"
	}
	return "waits: " + n.why(m, j) + then
}

// hoursTurn makes a copy that is due at a time without copies wait, and reports whether
// it does. m.mu held.
func (m *Manager) hoursTurn(j *Job) bool {
	n, in := m.noCopies(j, m.now())
	if !in {
		return false
	}
	if k := len(j.Passes); j.skipTurn && k > 0 && j.Passes[k-1].wantedIn(n) {
		return false // its next try
	}
	first := j.QueuedAt == nil || j.QueueFor != timesWait
	if j.QueuedAt == nil {
		j.intoLine(m.now())
	}
	j.waitsForTime()
	if line := m.noCopyWait(j, n); first || j.Detail != line {
		j.Detail = line
		if first {
			j.logStep(trace.Info, "copy.hours", trace.PhStart, "this copy "+line, trace.F{"until": n.ends().UTC(), "by": n.by})
		}
		m.save()
	}
	return true
}

// waitsForTime: the copy of j that waits is in no line.
func (j *Job) waitsForTime() {
	j.QueueFor, j.QueuedBehind, j.queueKey, j.QueuePos, j.QueueLen, j.yieldTo = timesWait, "", "", 0, 0, ""
}

// cutoverFirst is the line of a machine whose copy waits for the cutover that is planned for it.
func cutoverFirst(plan, now time.Time) string {
	return "waits: its cutover is planned for " + dayClock(plan, now) + ", and this copy would not be over by then; the cutover copies what is missing"
}

// cutoverTurn: the copy of j waited for the end of a time without copies, or in a line, and not
// enough time is left for it before its planned cutover. It waits for that. m.mu held.
func (m *Manager) cutoverTurn(j *Job) bool {
	plan := m.copyTooLate(j, m.now())
	if plan == nil {
		return false
	}
	j.waitsForTime()
	if line := cutoverFirst(*plan, m.now()); j.Detail != line {
		j.Detail = line
		j.logStep(trace.Info, "copy.hours", trace.PhSkip, "this copy "+line, trace.F{"planned": plan.UTC()})
		m.save()
	}
	return true
}

// startsThen: the first copy of j starts by itself at the time that a person gave it, also where
// none had been ordered. m.mu held.
func (m *Manager) startsThen(j *Job) bool {
	return j.FirstCopyAt != nil && len(j.Passes) == 0 && j.State == "ready" && !copyStands(j) && m.hoursTurn(j)
}

// wantedIn: a person had p start in n, which does not hold it then. A copy that began in it for
// another reason did so for a cutover, and what holds it now is that this cutover is off.
func (p *Pass) wantedIn(n noCopy) bool { return p.AtOnce && !p.Start.Before(n.from) }

// againAtOnce: what a person said of the last copy of j holds for its next try as well. A time
// without copies that began after that copy holds the next try like any other. m.mu held.
func (m *Manager) againAtOnce(j *Job) bool {
	k := len(j.Passes)
	return k > 0 && j.Passes[k-1].wantedIn(noCopy{from: m.timesAt(j, m.now()).noneFrom})
}

// heldNow: no copies of j are wanted now, and that is for the one that runs. m.mu held.
func (m *Manager) heldNow(j *Job, now time.Time) (n noCopy, held bool) {
	if j.State != "syncing" || !running(j) || len(j.Passes) == 0 {
		return n, false
	}
	n, in := m.noCopies(j, now)
	if !in || j.Passes[len(j.Passes)-1].wantedIn(n) || m.freesSource(j, now) {
		return n, false
	}
	return n, !j.nearEnd(now)
}

// nearEnd: the copy of j that runs has no more than hoursNear to go. When everything has been
// compared, and only the new VM's storage still writes, no time can be said (leftS), and a copy
// that had run on for that reason was paused at its very end. m.mu held.
func (j *Job) nearEnd(now time.Time) bool {
	if left := j.leftS(now); left > 0 {
		return left <= int64(hoursNear.Seconds())
	}
	p := j.Progress
	return p != nil && j.progPass == j.PassNo && p.TotalSize > 0 && p.TotalDone >= p.TotalSize
}

// hoursTick pauses the copies that run when their time without copies begins. The last copy
// before a planned cutover goes on in it as soon as it has to (aheadAt). m.mu held.
func (m *Manager) hoursTick() {
	now := m.now()
	for _, j := range m.Jobs {
		if j.State != "syncing" || j.Stopping != nil {
			continue
		}
		m.goesAhead(j, j.PassNo)
		n, held := m.heldNow(j, now)
		if !held || j.hoursOn == j.PassNo {
			continue
		}
		p := &j.Passes[len(j.Passes)-1]
		after, until := time.Duration(math.MaxInt64), "then" // so long it could run after a pause
		switch {
		case !n.plan.IsZero(): // it is not wanted any more: its cutover comes first
		case !n.ahead.IsZero():
			after, until = m.plannedAt(j).Sub(n.ahead), dayClock(n.ahead, now)+", in time for its planned cutover"
		case !n.until.IsZero():
			after = m.copiesFor(j, n.until)
		}
		if again := m.readsAgain(j, p); again > after/2 {
			j.hoursOn = j.PassNo
			goes := "stays, and all but stands still until " + until
			if !m.takesSpeed(j) {
				goes = "goes on to its end all the same"
			}
			j.logStep(trace.Info, "copy.hours", trace.PhSkip, n.why(m, j)+"; this copy "+goes+": after a pause it would have to read again what it has read so far, and that takes too long", trace.F{"until": n.ends().UTC(), "again_s": int64(again.Seconds())})
			continue
		}
		j.paceQueued, j.pacePaused, j.hoursTo = p.Start, n.why(m, j), true // (passStopped)
		if err := m.stopPass(j); err != nil {
			j.pacePaused, j.hoursTo = "", false
			continue
		}
		m.save()
	}
}

// readsAgain: when the running copy p of j is paused, the next one reads for about so
// long until it is where this one is now. Not at all where the reader keeps what it
// compared and the source says what was written since (transfer.Unfinished). Else as
// long as this one has run without its sending: what the new VM holds is not sent
// again. Over a slow line that is little, in one building nearly all of it.
// m.mu held.
func (m *Manager) readsAgain(j *Job, p *Pass) time.Duration {
	if !p.Audit && m.goesOnThere(j) {
		return 0
	}
	ran := m.now().Sub(p.Start)
	if g := j.Progress; g != nil && g.WorkMS() > 0 {
		ran = time.Duration(float64(ran) * float64(g.WorkMS()-g.SendMS) / float64(g.WorkMS()))
	}
	return ran
}

// goesOnThere: a copy of j that was paused is not read again up to there. m.mu held.
func (m *Manager) goesOnThere(j *Job) bool {
	s := m.shortCutover(m.Nodes[j.SourceNode], j)
	return m.readerGoesOn(j) && s != nil && s.Short && s.Record == RecordTrusted
}

// ---------------------------------------------------------------------------
// The hours that would do

// HoursSeen: in these hours the copies found another program at work on their
// sources, as a backup is, on more than one day (transfer.IsHeld).
type HoursSeen struct {
	Connection string `json:"connection,omitempty"`
	Machines   int    `json:"machines"`
	Days       int    `json:"days"`
	From       string `json:"from"`
	To         string `json:"to"`
}

const (
	seenSlot = 30 * time.Minute
	// seenMost: what lasts longer is no nightly backup but, for one, a snapshot
	// that a person made and forgot.
	seenMost = 12 * time.Hour
	// seenApart: longer than any wait between two tries (heldBackoff).
	seenApart = 5 * time.Hour
)

// heldSpan: from its first to its last try, a copy of j found another program at
// work.
type heldSpan struct {
	j        *Job
	from, to time.Time
}

// heldSpans: those of j.
func heldSpans(j *Job) (out []heldSpan) {
	on := false
	for i := range j.Passes {
		p := &j.Passes[i]
		if !transfer.IsHeld(p.Error) || strings.Contains(p.Error, transfer.MergeText) {
			on = false
			continue
		}
		end := p.Start.Add(time.Duration(p.Seconds * float64(time.Second)))
		if on && p.Start.Sub(out[len(out)-1].to) < seenApart {
			out[len(out)-1].to = end
			continue
		}
		out, on = append(out, heldSpan{j, p.Start, end}), true
	}
	return out
}

// hoursSeen: the hours that would keep the copies out of the way of what they met,
// per connection that has none yet, in the zone l. m.mu held.
func (m *Manager) hoursSeen(l *time.Location) []HoursSeen {
	spans, conns := map[string][]heldSpan{}, map[string]bool{}
	for _, j := range m.Jobs {
		conn := connOf(j)
		conns[conn] = true
		for _, s := range heldSpans(j) {
			if s.to.Sub(s.from) <= seenMost {
				spans[conn] = append(spans[conn], s)
			}
		}
	}
	out := []HoursSeen{}
	for conn, met := range spans {
		s := seenHours(met, l)
		if s == nil || m.keepsFree(conn) {
			continue
		}
		if len(conns) > 1 { // else it is every source
			s.Connection = conn
		}
		out = append(out, *s)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Connection < out[b].Connection })
	return out
}

// seenHours: the shortest stretch of the day that covers every half hour in which
// another program was at work on more than one day; nil: there is none, or it
// is longer than half the day.
func seenHours(spans []heldSpan, l *time.Location) *HoursSeen {
	const n = int(24 * time.Hour / seenSlot)
	slotsOf := func(s heldSpan) (slots []int) {
		for t := s.from; ; t = t.Add(seenSlot) {
			if t.After(s.to) {
				t = s.to
			}
			c := t.In(l)
			slots = append(slots, (c.Hour()*60+c.Minute())/int(seenSlot.Minutes()))
			if !t.Before(s.to) {
				return slots
			}
		}
	}
	days := make([]map[string]bool, n)
	for _, s := range spans {
		for _, i := range slotsOf(s) {
			if days[i] == nil {
				days[i] = map[string]bool{}
			}
			days[i][s.from.In(l).Format("2006-01-02")] = true
		}
	}
	// The longest gap between two such half hours is what is left of the day.
	first, last, gap := -1, -1, 0
	for i := 0; i < n; i++ {
		if len(days[i]) < 2 {
			continue
		}
		g := 1
		for len(days[(i+g)%n]) < 2 {
			g++
		}
		if g > gap || first < 0 {
			first, last, gap = (i+g)%n, i, g
		}
	}
	if first < 0 || time.Duration(n-gap+1)*seenSlot > seenMost {
		return nil
	}
	long := (last-first+n)%n + 1
	jobs, on := map[*Job]bool{}, map[string]bool{}
	for _, s := range spans {
		for _, i := range slotsOf(s) {
			if (i-first+n)%n < long {
				jobs[s.j], on[s.from.In(l).Format("2006-01-02")] = true, true
			}
		}
	}
	half := int(seenSlot.Minutes())
	return &HoursSeen{Machines: len(jobs), Days: len(on), From: clockText(first * half), To: clockText((last + 1) * half)}
}

// keepsFree: somebody has said already when the sources of conn are not to be copied.
// m.mu held.
func (m *Manager) keepsFree(conn string) bool {
	of := []*Times{m.Options.Times}
	if c := m.Conns[conn]; c != nil {
		of = append(of, c.Times)
	}
	for _, t := range of {
		if t == nil {
			continue
		}
		if t.Rest == doNone {
			return true
		}
		for i := range t.Rows {
			if t.Rows[i].Do == doNone {
				return true
			}
		}
	}
	return false
}
