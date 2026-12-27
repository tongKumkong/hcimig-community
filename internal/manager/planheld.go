package manager

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
)

// A cutover is planned while a person is there, and starts when nobody is. What
// would refuse it is said when the plan is made (the action cutover-at, a group's
// list of what is not ready) and when its time has come. What comes up between
// the two, with a later copy or a newer look at the source, is said here as soon
// as it is known: the night is not lost for a word that was missing since noon.

const causePlanHeld = "plan-held"

// planHold: why the cutover planned for j, its own or its application group's,
// would not start as the machine is now, by what only a person settles ("":
// nothing is planned, or nothing is in the way): on the machine's page, or on the
// card of its destination's connection (platLocked). m.mu held.
func (m *Manager) planHold(j *Job) string {
	if j.State == "done" || j.State == "cutover" || j.ThenCutover || j.Paused || j.Claimed != nil {
		return ""
	}
	if at := m.plannedAt(j); at == nil || at.IsZero() {
		return ""
	}
	if why := m.toDecide(j); why != "" {
		return why
	}
	return m.platLocked(j)
}

// decides: j is copied, no cutover is planned for it, and one ordered now would be
// refused until a person has decided something on its page. The list calls it ready,
// and says this beside it: known before the evening of the cutover, not then. Where one
// is planned the row says that this one will not start (planHeld). m.mu held.
func (m *Manager) decides(j *Job) bool {
	return j.State == "synced" && j.PlanHeld == "" && m.toDecide(j) != ""
}

// planHeldLook keeps Job.PlanHeld and says in the record when that begins and
// ends: once, also when every copy after it says the same with another time.
// m.mu held.
func (m *Manager) planHeldLook(j *Job) {
	why, was := m.planHold(j), j.PlanHeld
	if why == was {
		return
	}
	j.PlanHeld, j.PlanHeldCard = why, ""
	if why != "" && why == m.platLocked(j) {
		j.PlanHeldCard = m.connOf(j).Name
	}
	if at := m.plannedAt(j); at != nil && !sameWait(why, was) {
		when, all := at.Format("2006-01-02 15:04 MST"), ""
		if j.CutoverPlan == nil {
			when, all = when+" with application group "+j.AppGroup, ", and so for no machine of the group"
		}
		if why != "" {
			j.logStep(trace.Warn, "cutover.plan", trace.PhSkip, fmt.Sprintf("the cutover planned for %s will not start as this machine is now%s: %s. The plan stays: it starts at its time if that is settled before",
				when, all, why), trace.F{"at": *at, "why": why})
		} else {
			j.logStep(trace.Info, "cutover.plan", trace.PhOK, "nothing keeps the cutover planned for "+when+" from starting any more", trace.F{"at": *at})
		}
	}
	m.save()
}

// readOnceMore: the time of j's planned cutover (at) has come, and only parts of
// the source that its last copy could not read are in the way. A storage that
// was away for a moment gives them now: one more copy tries, while the source
// keeps running, and where it reads all of them the cutover goes on by itself.
// Once for each planned time, and not where a copy reads the whole disks. m.mu
// held.
func (m *Manager) readOnceMore(j *Job, at time.Time) bool {
	if u := j.Unreadable; u == nil || u.Accepted || j.State != "synced" || j.Paused || j.Claimed != nil || j.readAgain.Equal(at) || m.cutoverHold(j) != "" {
		return false
	}
	if f := forecast(j); f == nil || f.Reads == "all" {
		return false
	}
	j.readAgain = at
	return m.startPass(j, false) == nil
}

// planHeld makes r the row of a machine whose planned cutover would be refused
// for why: a person's turn, with the time by which.
func (r *machineRow) planHeld(why string) {
	r.Group, r.Turn, r.Cause, r.Why = "problem", "you", causePlanHeld, firstSentence(why, reasonLen)
	if r.CutoverPlan != nil {
		why = "planned for " + r.CutoverPlan.Format("2006-01-02 15:04 MST") + ": " + why
	}
	r.Detail = truncRunes(why, 300)
}
