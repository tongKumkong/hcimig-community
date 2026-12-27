package manager

// What is to start by itself on a machine, and a person's Stop.
//
// Stop ended a copy that ran, or an automatic retry. A cutover that waited
// before its first step (for the new VM's disks to be read, for a collector or
// an agent that updated itself, for the source to be free) and a copy that
// waited its turn were answered "no copy is running on this machine", and began
// by themselves minutes later; only the action that drops a planned cutover took
// them back, which nobody finds. And a cutover that only waited was answered
// "started", while the list of machines said nothing of it (the lab,
// 2026-12-25). Now:
//
//   - the answer to the order, the machine's row, its state and the command line
//     say that a cutover is ordered and for what it waits (cutoverStands);
//   - Stop takes back all that would start by itself on the machine (takeBack)
//     and says what that was; a pause takes back what a person ordered for now.
//
// What a person gave a time to stays: a planned cutover until its time has come,
// and the schedule of the copies. The answer to Stop names a plan that stays.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// tookBack: what a person's Stop or pause took back on a machine, for the answer
// to it.
type tookBack struct {
	what  []string   // "cutover", "copy", "first-copy", "retry"
	said  string     // the same in words, with the plan that stays
	stays *time.Time // a planned cutover that stays
	group string     // it is the plan of this application group
}

// nothingToStop is the refusal of a Stop that has nothing to stop or to take back.
type nothingToStop string

func (e nothingToStop) Error() string { return string(e) }

// waitsToCutOver: the cutover that was ordered at now waits before its first
// step, because of why: a cutover planned for now, which cutoverPlanTick starts.
func (j *Job) waitsToCutOver(now time.Time, why string) {
	plan, ordered := now, now
	j.CutoverPlan, j.CutoverOrdered, j.PlanWait = &plan, &ordered, why
}

// orderedNow: the plan of j is a cutover ordered for now that waits, not one for
// a time that a person chose.
func (j *Job) orderedNow() bool {
	return j.CutoverPlan != nil && j.CutoverOrdered != nil && j.CutoverOrdered.Equal(*j.CutoverPlan)
}

// planDue: a cutover of j was ordered for now, or its planned time has come: it
// starts as soon as nothing is in its way. m.mu held.
func (m *Manager) planDue(j *Job) bool {
	return j.CutoverPlan != nil && (j.orderedNow() || !m.now().Before(*j.CutoverPlan))
}

// cutoverStands: a cutover of j was ordered, or its planned time has come, and it
// has not begun: why ("" when nothing has said it yet). It starts by itself.
// m.mu held.
func (m *Manager) cutoverStands(j *Job) (why string, stands bool) {
	switch j.State {
	case "ready", "synced", "failed":
	default:
		return "", false
	}
	if j.ThenCutover {
		if !copyStands(j) {
			return "", false
		}
		return "the copy before it waits: " + copyWaitsFor(j), true
	}
	if !m.planDue(j) {
		return "", false
	}
	return j.PlanWait, true
}

// copyWaitsFor: why a copy that was asked for has not begun (copyStands). m.mu
// held.
func copyWaitsFor(j *Job) string {
	if j.QueuedAt != nil && j.QueueFor != timesWait && !strings.Contains(j.Detail, placeKept) {
		at := ""
		if j.QueueFor != "" {
			at = " at " + j.QueueFor
		}
		if j.QueuePos > 0 {
			return fmt.Sprintf("its turn%s has not come, it is number %d of %d there", at, j.QueuePos, j.QueueLen)
		}
		return "its turn" + at + " has not come"
	}
	return waitWords(j.Detail)
}

// waitWords: for what something waits, from the line in which waitForSource,
// readerOff, collectorGate or copyGoesOn says it together with when the copy starts.
func waitWords(line string) string {
	why := strings.TrimPrefix(line, "waits: ")
	for _, then := range []string{"; this copy ", "; the copy ", ": the copy starts", placeKept} {
		if i := strings.Index(why, then); i > 0 {
			return why[:i]
		}
	}
	return why
}

// sayCutover adds to the answer to an order to cut over that the cutover waits:
// for what, and until when it starts by itself.
func (m *Manager) sayCutover(id string, out map[string]interface{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil {
		return
	}
	why, stands := m.cutoverStands(j)
	if !stands {
		return
	}
	out["cutover_waits"] = why
	if w := m.orderViewOf(j).WaitsFor; w != nil {
		out["cutover_waits_for"] = w
	}
	if until := m.standsUntil(j); !until.IsZero() {
		out["until"] = until
	}
}

// standsUntil: until when the cutover that waits (cutoverStands) starts by
// itself. m.mu held.
func (m *Manager) standsUntil(j *Job) time.Time {
	if j.ThenCutover || j.CutoverPlan == nil {
		until, _ := m.finalUntil(j)
		return until
	}
	until := j.planUntil(*j.CutoverPlan)
	if w := m.Waves[j.Wave]; w != nil && w.WindowEnd != nil && !j.CutoverPlan.After(*w.WindowEnd) && w.WindowEnd.Before(until) {
		until = *w.WindowEnd // planTooLate
	}
	return until
}

// dropDue takes back the cutover of j that was ordered for now and waits or,
// with planned, one whose planned time has come: which it was ("": there was
// none), and for what it waited. m.mu held.
func (m *Manager) dropDue(j *Job, planned bool) (what, why string) {
	if !m.planDue(j) || !planned && !j.orderedNow() {
		return "", ""
	}
	what, why = j.planWords(), j.PlanWait
	j.CutoverPlan, j.CutoverOrdered, j.PlanWait = nil, nil, ""
	if !j.ThenCutover {
		j.CutoverUntil = nil // cutoverAfterDisks
	}
	return what, why
}

// planWords names the planned cutover of j by its time, or by when it was ordered.
func (j *Job) planWords() string {
	if j.orderedNow() {
		return "the cutover ordered at " + clockAt(*j.CutoverPlan)
	}
	return "the cutover planned for " + j.CutoverPlan.Format("2006-01-02 15:04 MST")
}

// followsWords names the cutover that was to follow the copy that waits ("":
// there is none).
func (j *Job) followsWords() string {
	switch {
	case !j.ThenCutover || !copyStands(j):
		return ""
	case j.CutoverAsked != nil:
		return "the cutover ordered at " + clockAt(*j.CutoverAsked)
	}
	return "the cutover"
}

// dropWaiting takes back the copy of j that was asked for and has not begun: it
// stands in a line, waits for something, or was to go on after a pause; and the
// cutover that was to follow it. Which they were ("": there was none), and for
// what the copy waited. m.mu held.
func (m *Manager) dropWaiting(j *Job) (copied, cutover, why string) {
	if !copyStands(j) && !j.PausedCopy {
		return "", "", ""
	}
	copied, cutover = "the copy that waited", j.followsWords()
	switch {
	case copyStands(j) || strings.HasPrefix(j.Detail, "waits: "):
		why = copyWaitsFor(j)
	case m.srcPutBack(j):
		copied = "the copy that was to go on when its source VM is added again"
	default:
		copied = "the copy that was to go on after the pause"
	}
	switch {
	case cutover != "":
		copied = "the copy that was to come before it"
	case j.RehashAsked:
		copied = "the compare of every block that a person asked for"
	}
	j.PausedCopy = false
	if j.noCopyStands() {
		j.Detail = ""
		if n := len(j.Passes); j.State == "failed" && n > 0 {
			j.Detail = j.Passes[n-1].Error // it broke off, and does not go on now
		}
	}
	j.WaitFrom = nil
	j.AuditNext = false // of its cutover, which orders that compare again
	return copied, cutover, why
}

// goesOnNoMore: a person stopped the copy that runs, also one that a pause, or
// the manager's own pace, was ending: it does not go on. m.mu held.
func (m *Manager) goesOnNoMore(j *Job) {
	j.PausedCopy, j.personPause, j.pacePaused = false, false, ""
	if j.Stopping != nil {
		j.Stopping.Paced = false
	}
	m.notByItself(j)
}

// notByItself: a person stopped the copy that was asked for, or took it back: it
// is not ordered again by itself, neither as the first one of a new VM (Save and
// start), nor by the schedule at once, nor ahead of a planned cutover, which makes
// it itself then (compareTick). m.mu held.
func (m *Manager) notByItself(j *Job) {
	j.AutoStart, j.FirstCopyAt, j.Creating = false, nil, nil
	if j.IntervalMin > 0 {
		m.nextCopy(j, m.now(), time.Duration(j.IntervalMin)*time.Minute)
	}
	if plan := m.plannedAt(j); plan != nil {
		at := *plan
		j.NotAhead = &at
	}
}

// notAhead: a person stopped the copy ahead of the cutover planned for at.
func (j *Job) notAhead(at time.Time) bool { return j.NotAhead != nil && j.NotAhead.Equal(at) }

// takeBack is a person's Stop on a machine that runs no copy: all that would
// start by itself is taken back. retry: an automatic try was due, or a copy
// whose source did not report was to be taken up again, and the caller ended
// that; cutAgain: it belonged to a cutover. m.mu held.
func (m *Manager) takeBack(j *Job, retry, cutAgain bool) error {
	t := &tookBack{}
	cut, why := m.dropDue(j, true)
	copied, follows, copyWhy := m.dropWaiting(j)
	cut, why = orText(cut, follows), orText(why, copyWhy)
	first := copied == "" && (j.ordered() || j.AutoStart && j.State == "provisioned")
	var said string
	switch {
	case cut != "" && copied != "":
		t.what, said = []string{"cutover", "copy"}, cut+" is taken back, with "+copied
	case cut != "":
		t.what, said = []string{"cutover"}, cut+" is taken back"
	case copied != "":
		t.what, said = []string{"copy"}, copied+" is taken back"
	case first && !j.AutoStart:
		t.what, said = []string{"creation"}, "the new VM is not created by itself any more"
	case first && j.State == "new":
		t.what, said = []string{"first-copy"}, "the new VM is not created and the first copy not started by itself any more"
	case first:
		t.what, said = []string{"first-copy"}, "the first copy does not start by itself any more when the new VM reports in"
	}
	if why != "" {
		said += ". It waited: " + why
	}
	if retry {
		t.what = append(t.what, "retry")
		if cutAgain && cut == "" {
			t.what = append(t.what, "cutover")
		}
		if said == "" {
			said = "the copy is not tried again by itself"
			if cutAgain {
				said = "the cutover is not tried again by itself"
			}
		}
	}
	stays := m.planStays(j, t)
	j.took = t
	if len(t.what) == 0 {
		return nothingToStop("no copy is running or waiting on this machine, and no cutover of it waits to begin" + stays)
	}
	m.notByItself(j)
	if copied != "" || retry {
		j.askedIsOver(true, false)
	}
	if cut != "" {
		said += ". " + sentenceStart(m.srcUntouchedNow(j, "nothing was done to the source"))
	}
	t.said = said + stays
	step := "copy.wait-source"
	switch {
	case cut != "":
		step = "cutover.plan"
	case first:
		step = "job.auto-start"
	case copied == "":
		m.save()
		return nil // a retry only: cancelRetry said it
	}
	// The machine's line: a copy that only waited leaves none, and why a
	// machine failed stays.
	if cut != "" && j.State != "failed" || first || copied != "" && j.State == "failed" {
		j.Detail = t.said
	}
	j.logStep(trace.Info, step, trace.PhSkip, "stopped by a person before it had begun: "+t.said, trace.F{"took_back": t.what})
	m.save()
	return nil
}

// takeWithCopy: a person stopped, or paused, the copy that runs on j. The cutover
// that was to follow it (follows) goes with it, and so does one that was ordered
// or, for Stop, whose planned time has come and that waited for this copy to end:
// it would begin the moment the copy is over. m.mu held.
func (m *Manager) takeWithCopy(j *Job, follows, stop bool) {
	t := &tookBack{}
	cut, _ := m.dropDue(j, stop)
	if follows {
		cut = orText(cut, "the cutover that was to follow this copy")
		j.noCutoverAfter()
	}
	stays := ""
	if stop {
		stays = m.planStays(j, t)
	}
	if cut != "" {
		t.what, t.said = []string{"cutover"}, cut+" is taken back with the copy. "+sentenceStart(m.srcUntouchedNow(j, "nothing was done to the source"))
	}
	t.said = strings.TrimPrefix(t.said+stays, ". ")
	j.took = t
	if t.said != "" {
		j.logStep(trace.Info, "cutover.plan", trace.PhSkip, t.said, trace.F{"took_back": t.what})
	}
}

// planStays: the cutover of j, or of its application group, that was planned for
// a time and that Stop leaves, as a sentence that follows another one ("": there
// is none). m.mu held.
func (m *Manager) planStays(j *Job, t *tookBack) string {
	plan := m.plannedAt(j)
	if plan == nil {
		return ""
	}
	at := *plan
	t.stays = &at
	when := at.Format("2006-01-02 15:04 MST")
	if j.CutoverPlan == nil {
		t.group = j.AppGroup
		return ". The cutover of its application group " + j.AppGroup + ", planned for " + when + ", stays: Cancel planned cutover on the group's page takes it back (hcimig ctl app-group plan " + j.AppGroup + " off)"
	}
	return ". Its cutover planned for " + when + " stays and starts by itself then: Cancel planned cutover takes it back (hcimig ctl plan " + j.Name + " off)"
}

// sayTookBack adds to the answer to Stop or pause what it took back, and the
// planned cutover that stays.
func (m *Manager) sayTookBack(id string, out map[string]interface{}) {
	t := m.tookBackOf(id)
	if t == nil {
		return
	}
	if len(t.what) > 0 {
		out["took_back"] = t.what
	}
	if t.stays != nil {
		out["plan_stays"] = *t.stays
	}
	if t.group != "" {
		out["plan_group"] = t.group
	}
	if t.said != "" {
		out["said"] = t.said
	}
}

// tookBackOf: what the last Stop or pause of a machine took back, once (nil:
// nothing was noted).
func (m *Manager) tookBackOf(id string) *tookBack {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil {
		return nil
	}
	t := j.took
	j.took = nil
	return t
}

// stopSaid: the same for one of many machines.
func (it *actItem) stopSaid(t *tookBack) {
	if t != nil {
		it.Note, it.TookBack, it.PlanStays = t.said, t.what, t.stays
	}
}

// pauseTakesBack: a machine that runs no copy is paused. A cutover that was
// ordered for now and waits, or that was to follow a copy that waits or is tried
// again (cutAgain), does not begin when the machine is resumed; the copy goes on
// then (copyGoesOn), and a planned cutover waits until then. m.mu held.
func (m *Manager) pauseTakesBack(j *Job, cutAgain bool) {
	cut, _ := m.dropDue(j, false)
	cut = orText(cut, j.followsWords())
	if cut == "" && cutAgain {
		cut = "the cutover that was to be tried again"
	}
	if cut == "" {
		return
	}
	said := cut + " is taken back by the pause. " + sentenceStart(m.srcUntouchedNow(j, "nothing was done to the source"))
	j.took = &tookBack{what: []string{"cutover"}, said: said}
	j.logStep(trace.Info, "cutover.plan", trace.PhSkip, said, trace.F{"took_back": j.took.what})
}

// orderView is what the machine's row, its state and its own answer say of a
// cutover that was ordered and has not begun.
type orderView struct {
	// CutoverWaits: for what it waits, before its first step; it starts by itself.
	CutoverWaits string `json:"cutover_waits,omitempty"`
	// CutoverOrdered: since when, where a person ordered it for now (cutover_plan
	// is the same time then, not one that was chosen).
	CutoverOrdered *time.Time `json:"cutover_ordered,omitempty"`
	// WaitsFor: the machine that it waits for because the two stand in for each
	// other (pairs.go).
	WaitsFor *PairWait `json:"cutover_waits_for,omitempty"`
}

// orderViewOf: m.mu held.
func (m *Manager) orderViewOf(j *Job) (v orderView) {
	why, stands := m.cutoverStands(j)
	if !stands {
		return v
	}
	v.CutoverWaits = why
	if w := j.PairWait; w != nil && w.why == why {
		v.WaitsFor = w
	}
	if j.orderedNow() {
		v.CutoverOrdered = j.CutoverOrdered
	} else if j.ThenCutover {
		v.CutoverOrdered = j.CutoverAsked
	}
	return v
}
