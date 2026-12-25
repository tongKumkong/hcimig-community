package manager

// A cutover that comes too late does not go on by itself.
//
// A cutover begins with an ordinary copy when there is much to bring over
// (the catch-up, or the compare of everything: startCutoverPass), and the
// final copy, for which the source is paused or shut down, follows when that
// copy ends. That copy can take hours: a source that lost its record is
// compared whole, a link is slow, the manager's own host was away. Until
// 2026-12-24 only the first step asked whether the planned time still held:
// a cutover planned for Friday night whose copy ended on Monday morning shut
// production down on Monday morning. Now the same rule is asked until the
// final copy starts:
//
//   - a planned cutover: not later than cutoverPlanGrace after its time, and
//     not after the window of its wave (planTooLate);
//   - one a person started: not later than cutoverUntil, and not after the
//     window of its wave when it was started inside it.
//
// The copy itself goes on (what it brings over is kept, and the next cutover
// is short); the cutover is noted as not started (Job.PlanMissed), which the
// pages show and the notifications tell, as soon as its time is over and not
// only when the copy ends. Nothing was done to the source by then.

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
)

// copyBeforeMax: how long the copy before a cutover may take, for one that a
// person started, when nothing longer was said (the same as for a group:
// groupCopiesBeforeMax).
const copyBeforeMax = 3 * time.Hour

// cutoverUntil: until when the final copy of a cutover a person started now
// follows by itself, given what was said its copy before takes: half as much
// again and an hour, at least copyBeforeMax. A compare that was said to take
// a day may take a day.
func cutoverUntil(now time.Time, expected time.Duration) time.Time {
	d := expected*3/2 + time.Hour
	if d < copyBeforeMax {
		d = copyBeforeMax
	}
	return now.Add(d)
}

// cutoverAsked: a cutover starts now, by a person or for its planned time.
// m.mu held.
func (j *Job) cutoverAsked(now time.Time) {
	j.noCutoverAfter()
	j.CutoverAsked, j.PlanMissed, j.FinalTries, j.FinalWhy = &now, nil, 0, ""
	if j.CutoverPlan != nil {
		at := *j.CutoverPlan
		j.CutoverFor = &at
	}
}

// copyComesFirst: the cutover that was asked for begins with the copy that
// was just started (expected: about how long it takes, 0 = not known); the
// final copy follows by itself while its time holds. m.mu held.
func (j *Job) copyComesFirst(now time.Time, expected time.Duration) {
	j.ThenCutover = true
	if j.CutoverFor == nil {
		at := cutoverUntil(now, expected)
		j.CutoverUntil = &at
	}
}

// noCutoverAfter: the running copy is not followed by a cutover (any more).
func (j *Job) noCutoverAfter() {
	j.ThenCutover, j.CutoverFor, j.CutoverUntil = false, nil, nil
}

// windowPassed: something of j that began at from, inside the cutover window
// of its wave, goes on after that window. m.mu held.
func (m *Manager) windowPassed(j *Job, from, now time.Time) bool {
	w := m.Waves[j.Wave]
	return w != nil && w.WindowEnd != nil && !from.After(*w.WindowEnd) && (w.WindowStart == nil || !from.Before(*w.WindowStart)) && now.After(*w.WindowEnd)
}

// finalUntil: until when the final copy of a cutover that is on its way may
// start by itself, and what is said when that is over; zero: any time. m.mu
// held.
func (m *Manager) finalUntil(j *Job) (until time.Time, why string) {
	limit := func(t time.Time, w string) {
		if until.IsZero() || t.Before(until) {
			until, why = t, w
		}
	}
	w := m.Waves[j.Wave]
	window := func(from time.Time) {
		if w != nil && w.WindowEnd != nil && !from.After(*w.WindowEnd) {
			limit(*w.WindowEnd, "the copy before it was not finished in time: the cutover window of wave "+j.Wave+" is over")
		}
	}
	if at := j.CutoverFor; at != nil {
		limit(at.Add(cutoverPlanGrace), "the copy before it was not finished "+cutoverPlanGrace.String()+" after that time")
		window(*at)
		return until, why
	}
	if a := j.CutoverAsked; a != nil && (w == nil || w.WindowStart == nil || !a.Before(*w.WindowStart)) {
		window(*a)
	}
	if u := j.CutoverUntil; u != nil {
		took := "the time that was said"
		if j.CutoverAsked != nil {
			took = roundMin(u.Sub(*j.CutoverAsked))
		}
		limit(*u, "the copy before it was not finished after "+took)
	}
	return until, why
}

// lateWhy: why the final copy of a cutover that is on its way must not start
// by itself any more ("" = it may). m.mu held.
func (m *Manager) lateWhy(j *Job, now time.Time) string {
	if !j.ThenCutover {
		return ""
	}
	if until, why := m.finalUntil(j); !until.IsZero() && now.After(until) {
		return why
	}
	return ""
}

// lateCutover drops a cutover on its way whose time is over: says so, and
// reports whether it did. The copy that runs goes on. m.mu held.
func (m *Manager) lateCutover(j *Job, now time.Time) bool {
	why := m.lateWhy(j, now)
	if why == "" {
		return false
	}
	pm := &PlanMiss{Why: why, When: now.UTC()}
	words := "the cutover"
	switch {
	case j.CutoverFor != nil:
		pm.At = *j.CutoverFor
		words = "the cutover planned for " + pm.At.Format("2006-01-02 15:04 MST")
	case j.CutoverAsked != nil:
		pm.At, pm.Asked = *j.CutoverAsked, true
		words = "the cutover started at " + pm.At.Format("2006-01-02 15:04 MST")
	default:
		pm.At, pm.Asked = now, true
	}
	then := "The copy goes on, so the next cutover is short"
	if j.State != "syncing" {
		then = "What was copied is kept"
	}
	j.noCutoverAfter()
	j.CutoverPlan, j.PlanWait = nil, ""
	j.PlanMissed = pm
	j.logStep(trace.Warn, "cutover.plan", trace.PhFail, fmt.Sprintf("%s does not go on to its final copy by itself: %s. The source keeps running, nothing was done to it and nothing was switched. %s. Plan it again, or cut over now",
		words, why, then), trace.F{"at": pm.At, "why": why, "asked": pm.Asked})
	m.save()
	return true
}

// ---------------------------------------------------------------------------
// The copy before a planned cutover, ahead of its time.

// catchUpAheadAfter: a planned cutover whose last copy will have begun longer
// ago than this at its time gets a copy ahead of it, so that the copy at the
// planned time has minutes to bring over and not days.
const catchUpAheadAfter = time.Hour

// catchUpUnknown: how long that copy is taken to be when no copy so far
// says; it is not more than a copy that reads everything.
const catchUpUnknown = 30 * time.Minute

// catchUpAhead: whether j's planned cutover needs that copy, and about how
// long it takes (0: not known). m.mu held.
func (m *Manager) catchUpAhead(j *Job) (bool, time.Duration) {
	plan := m.plannedAt(j)
	if plan == nil || j.Params["catch_up"] == "off" {
		return false, 0
	}
	if j.QueuedAt == nil && j.IntervalMin > 0 && time.Duration(j.IntervalMin)*time.Minute <= catchUpAheadAfter {
		return false, 0 // copied often enough, as long as its copies do not stand in the line
	}
	f := forecast(j)
	if f == nil || f.Reads != "written" {
		return false, 0
	}
	last := lastCopy(j)
	if last == nil || plan.Sub(last.Start) <= catchUpAheadAfter {
		return false, 0
	}
	return true, catchUpTime(j, plan.Sub(last.Start))
}

// plannedAt: when j's cutover is planned: its own time, or that of its
// application group. m.mu held.
func (m *Manager) plannedAt(j *Job) *time.Time {
	if j.CutoverPlan != nil {
		return j.CutoverPlan
	}
	if g := m.AppGroups[j.AppGroup]; g != nil && !g.Cut.active() {
		return g.Plan
	}
	return nil
}

// catchUpTime: about how long a copy of what the source wrote in span takes:
// by its short copies so far (seconds per second between the starts of two
// copies), else catchUpUnknown; at most the time of a copy that reads
// everything.
func catchUpTime(j *Job, span time.Duration) time.Duration {
	all := compareTime(j)
	var prev *Pass
	var took, since time.Duration
	for i := range j.Passes {
		p := &j.Passes[i]
		if !p.OK || p.Final {
			continue
		}
		if prev != nil && p.NotRead > 0 {
			took += time.Duration(p.Seconds * float64(time.Second))
			since += p.Start.Sub(prev.Start)
		}
		prev = p
	}
	d := catchUpUnknown
	if since > 0 {
		d = time.Duration(float64(span) * float64(took) / float64(since))
	}
	if all > 0 && d > all {
		d = all
	}
	return d
}

// aheadDue: a copy that j makes now is one that its planned cutover needs: the
// time to begin the copy ahead of it has come (compareStarts), or the planned
// time itself (readOnceMore). It does not stand in the line, and neither does
// one that stood there before: with the line full of first copies the planned
// time came without it, and the cutover, which then has to make that copy
// itself, was given up an hour later. To another machine's final copy it does
// give way: that source is off, and here is time to spare. m.mu held.
func (m *Manager) aheadDue(j *Job) bool {
	plan := m.plannedAt(j)
	if plan == nil || lastCopy(j) == nil {
		return false
	}
	now := time.Now()
	at, ok := m.compareStarts()[j.ID]
	return !now.Before(*plan) || ok && !now.Before(at)
}

// copyAhead starts it for the cutover planned for plan. m.mu held.
func (m *Manager) copyAhead(j *Job, plan time.Time) {
	if copyStands(j) || j.RetryAt != nil {
		return // it is on its way
	}
	last := lastCopy(j)
	if last == nil {
		return
	}
	age := time.Since(last.Start)
	if err := m.startPass(j, false); err != nil {
		return // the next round tries again; the cutover makes the copy itself in any case
	}
	j.logStep(trace.Info, "cutover.catch-up", trace.PhStart, fmt.Sprintf("ahead of the cutover planned for %s, what the source wrote in the %s since its last copy began is copied now, %s: the cutover then has only the last minutes to bring over",
		plan.Format("2006-01-02 15:04 MST"), roundMin(age), m.srcMeanwhile(j)), trace.F{"planned": plan, "last_copy_age_s": int64(age.Seconds())})
	m.save()
}
