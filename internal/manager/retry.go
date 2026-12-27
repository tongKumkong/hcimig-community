package manager

// Automatic retry of a pass that failed because of the network (a WAN link
// that dropped, a relay that went away, a source briefly unreachable). Real
// errors (authentication, a disk too small, write or read errors, guest
// adaptation) are not retried. An order about the copy ends a pending retry
// (endsRetry).
//
// A cutover that does not get through is given up after a few tries: a person
// waits for it. A copy that belongs to none is not: it is tried every hour until
// it works (notThrough). Until 2026-12-27 a first copy, or a scheduled one, whose
// line was down for longer than its five tries stood still until a person started
// it again, on every machine of that site.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// defaultRetryBackoff: pauses before try 1..5.
var defaultRetryBackoff = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute}

const (
	hourlyAgain = time.Hour // how often a copy is tried that did not get through in those tries

	// cannotStart: what a try ended with that did not even begin (runRetry).
	cannotStart = "the source or the new VM is not reporting in (connection lost): "
)

// notThrough: the copy of j broke off again in all of its tries, which follow each other within
// minutes. It is tried every hour since then, until data gets through (dataSeen) or a person
// chooses something else. No copy of a cutover (scheduleRetry).
func (j *Job) notThrough() bool { return j.RetryNo > 0 && j.RetryMax == 0 && j.RetryWhy == "" }

// triesOn: j is tried again by itself, at a time or when its turn comes (backInLine).
func (j *Job) triesOn() bool { return j.RetryAt != nil || j.RetryNo > 0 && copyStands(j) }

// passesKept: how many copies the list of a machine holds.
const passesKept = 50

// dropOldest keeps the list of the copies of j at that. One that did not end well goes first:
// after two days of hourly tries nothing would know any more that the machine was ever copied.
// Never the one that begins, nor the one before it: its source may still be at that (resumeLost).
// m.mu held.
func (j *Job) dropOldest() {
	n := len(j.Passes)
	if n <= passesKept {
		return
	}
	for k := range j.Passes { // those of an earlier version have no number of their own
		if p := &j.Passes[k]; p.No == 0 {
			p.No = j.PassNo - n + k + 1
		}
	}
	for ; n > passesKept; n-- {
		i := 0
		for i < n-2 && j.Passes[i].OK {
			i++
		}
		if i == n-2 {
			i = 0
		}
		j.Passes = append(j.Passes[:i:i], j.Passes[i+1:]...)
	}
}

// goodBefore: a good copy of j was made before those that its list still holds. The others are dropped
// first (dropOldest), so there is none unless the list is full of good ones. m.mu held.
func (j *Job) goodBefore() bool {
	n, good := len(j.Passes), 0
	for i := range j.Passes {
		if j.Passes[i].OK {
			good++
		}
	}
	return n >= passesKept && good >= n-2 && j.Passes[0].No != 1
}

// Phrases of errors that are not the network's fault: they win over any
// network phrase in the same message.
var hardFailures = []string{
	"handshake refused", "does not know the token", "wrong token", "bad token",
	transfer.OtherSectors, "write errors", "too small", "not enough", "is only", "no destination disk is large enough", "but the destination only has",
	"finaliz", "adapting the guest", "no space", "permission denied", "access is denied", "mounted", "in use",
	"protocol version", "speaks protocol", "unsupported block size", "no source disks", "none of the selected disks",
	"the source is still busy", "started during", "could not be opened", "snapshot", "checkpoint", "vss", "freeze",
	"no relay is allowed", // (but lineDown)
	"login", "password", "certificate does not match",
	// The source platform fails at one place of a disk again and again
	// (cmd/hcimig/agent.go): its own words may say "unexpected EOF".
	"times in a row at the same place", "released by the freeze time limit",
	// A service chosen to be stopped before the final copy could not be
	// (cmd/hcimig/services.go): its name may hold "proxy" or "relay".
	"the final copy is not made",
}

// silentSCP: SCP's services restart, or the line to it is down
// (scp.NoAnswerError).
const silentSCP = "scp did not answer"

// Phrases of network trouble.
var netFailures = []string{
	silentSCP,
	"connection reset", "broken pipe", "i/o timeout", "timeout", "timed out", "connection refused", "no route to host",
	"network is unreachable", "host is unreachable", "connection closed", "unexpected eof", "eof", "use of closed network connection",
	"connection aborted", "forcibly closed", "relay", "proxy", "giving up after", "cannot reach the destination vm",
	"stopped reporting", "tls handshake", "disconnected", "no such host", "temporary failure in name resolution",
	"connection lost", // a due retry that could not start yet (runRetry)
	// Not the network, but running it again is the cure: the reader has
	// stopped trusting the source platform's list and reads everything.
	"list of unused disk areas is wrong",
	notBegunWords, endedThere,
}

// networkFailure classifies a pass error: true when retrying later can help.
func networkFailure(errText string) bool {
	l := strings.ToLower(errText)
	if l == "" {
		return false
	}
	if strings.Contains(l, "handshake refused: unknown job") {
		// The new VM answers and has no orders for this job: it was
		// restarted and the manager has not taken it back yet (up to 90
		// seconds, maybeRestarted). The lab, 2026-12-15: the source called
		// in that minute and the copy ended for good.
		return true
	}
	if transfer.IsPausedLost(errText) {
		// The connection was lost while the source's writes were paused,
		// and the reader let them go on rather than wait (agent
		// pausewin.go): a new final copy, with a new pause, is the cure.
		return true
	}
	if transfer.IsNotOrdered(errText) {
		// The source was still at a copy that is over for the new VM (it was set
		// back, passover.go): what it needs is a new copy.
		return true
	}
	if transfer.IsFinalText(errText) {
		// A refusal no try changes until a person does something (the
		// source's disks changed, a disk does not fit): the job waits with
		// it, and the next scheduled copy or "copy now" tries again
		// (transfer/final.go). An older reader's "giving up after 21
		// attempts" around it is not a lost connection either.
		return false
	}
	// Where nobody answered, "snapshot" is only the name of the call.
	silent := strings.Contains(l, "dial tcp") || strings.Contains(l, silentSCP)
	for _, h := range hardFailures {
		if strings.Contains(l, h) && !(silent && h == "snapshot") {
			return false
		}
	}
	for _, n := range netFailures {
		if strings.Contains(l, n) {
			return true
		}
	}
	return false
}

// saidStopped: how a program that reads a source ends its copy when it is told to stop itself
// (cmd/hcimig, errInterrupted): its machine is shut down or restarted, or its service is stopped.
// endedThere: what is said of that copy. It goes on when that program is back, like one whose
// source fell silent. Until 2026-12-27 it was a failure that no try mends: a server that was
// restarted in the middle of its first copy, for an update, stood with the problems, was told of,
// and was copied on only at the next time of its schedule or when a person started it.
const (
	saidStopped = "this program was told to stop while the copy ran"
	endedThere  = "the hcimig that reads the source was ended in the middle of the copy (its machine was shut down or restarted, or its service was stopped)"

	// stopGrace: a program that was told to stop is still heard for a moment, with its last lines.
	// One that is heard later runs on.
	stopGrace = time.Minute
)

func toldToStop(errText string) bool { return strings.Contains(errText, saidStopped) }

// noOtherWay: how a source ends a copy whose new VM it did not reach when the copy began, and that
// may not go through the manager (path "direct").
const noOtherWay = "no relay is allowed for this job"

// lineDown: j's copy ended with noOtherWay, and data went to its new VM before: the way is there, and
// is down. A line that breaks in the middle of a copy is tried again, so this is too. Until
// 2026-12-27 the first try after such a break ended the tries, and a machine set to "Direct only"
// stood as failed until the next time of its schedule, or until a person started it. Where nothing
// ever went that way a person has to do something first (open the port, or let the copy go through
// the manager), and it is said at once.
func (j *Job) lineDown(errText string) bool {
	return j.MovedAt != nil && strings.Contains(errText, noOtherWay)
}

func (m *Manager) retryMax() int { return len(m.retryBackoff) }

// tryOf: "3 of 5"; of 0: a wait without an end (retryWait.always).
func tryOf(n, of int) string {
	if of == 0 {
		return fmt.Sprint(n)
	}
	return fmt.Sprintf("%d of %d", n, of)
}

// countOn: a final copy ended for the reason why (RetryWhy). The tries before a
// copy that came between count too (Job.FinalTries): that copy ends well each
// time, and the source would have one final copy after the other for hours. Not
// those of another kind: a wait for a backup is no broken connection.
// m.mu held.
func (j *Job) countOn(final bool, why string) {
	if final && j.FinalWhy == why && j.RetryNo < j.FinalTries {
		j.RetryNo = j.FinalTries
	}
}

// scheduleRetry runs after a failed pass. m.mu held.
func (m *Manager) scheduleRetry(j *Job, final bool, errText string) {
	lt := m.jt(j)
	if w := waitAsked(errText); w != nil {
		// Not the network and not a failure to look at now: the copy waits
		// for free space on its source datastore, or for another program
		// to finish with the source (held.go).
		if w == movedWait {
			m.askHostLists() // the next try has to know where the VM is
		}
		m.scheduleWait(j, w, final, errText)
		return
	}
	if j.RetryWhy != "" {
		j.RetryNo, j.RetryWhy = 0, "" // tries of another kind do not count here
	}
	if !networkFailure(errText) && !j.lineDown(errText) {
		if j.RetryNo > 0 {
			lt.Event(trace.Info, "pass.retry", "automatic retries stop: this failure is not a network problem", trace.F{"error": errText, "tries": j.RetryNo})
		} else {
			lt.Event(trace.Debug, "pass.retry", "not retried automatically: not a network problem", trace.F{"error": errText})
		}
		j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 0, 0, nil, false
		return
	}
	if m.pcAway(j, final) {
		m.scheduleWait(j, awayWait, final, errText)
		return
	}
	if errText == endedThere && !final && m.backInLine(j) {
		return // it is known to be away: no try is spent to find that out
	}
	// Hourly tries are for a copy that no cutover waits for, and that can begin at all.
	ends := final || m.forCutover(j) || strings.HasPrefix(errText, cannotStart)
	if j.notThrough() && (final || m.forCutover(j)) {
		j.RetryNo = 0 // those of the cutover are counted by themselves
	}
	j.countOn(final, "")
	if ends && j.RetryNo >= m.retryMax() {
		lt.Event(trace.Warn, "pass.retry", fmt.Sprintf("connection lost again; gave up after %d automatic tries", j.RetryNo), trace.F{"tries": j.RetryNo, "error": errText})
		j.Detail = errText + fmt.Sprintf(" (gave up after %d automatic tries; try again when the connection is back)", j.RetryNo)
		j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 0, 0, nil, false
		return
	}
	next, of := j.RetryNo+1, m.retryMax()
	wait := hourlyAgain + time.Duration(j.minuteOf(0))*10*time.Second // not all machines of a site at once
	if next <= of {
		wait = m.retryBackoff[next-1]
	} else {
		of = 0
	}
	at := m.now().Add(wait)
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = next, of, &at, final
	what := "connection lost"
	if strings.HasPrefix(errText, collector.KilledWords) {
		what = collector.KilledWords // it lost more than its connection (localreaders.go)
	} else if transfer.IsNotOrdered(errText) {
		what = "the source was still at an earlier copy"
	} else if errText == notBegunWords {
		what = "the program that reads the source was just starting" // (orderAnew)
	} else if errText == endedThere {
		what = endedThere
	}
	said := fmt.Sprintf("%s"+againAt+"%s (%s)", what, clockAt(at), tryOf(next, of))
	if of == 0 {
		said = fmt.Sprintf("%s"+againAt+"%s (try %d; it is not given up)", what, clockAt(at), next)
	}
	if j.Detail = said; of == 0 {
		j.Detail += ". " + errText // by now somebody looks for what is wrong
	}
	m.logEvent(j, said, trace.Event{Level: trace.Warn, Step: "pass.retry", Ph: trace.PhStart, Msg: said,
		F: trace.F{"try": next, "of": of, "at": at.UTC(), "wait_s": int64(wait.Seconds()), "final": final, "error": errText}})
}

// cutoverNeedsTry: the cutover of j that was to follow its copy is taken back when no try of
// that copy is left, nor a place in a line. It would follow the next copy that ends well instead:
// one of its schedule, or one that a person orders hours later. m.mu held.
func (m *Manager) cutoverNeedsTry(j *Job) {
	if !j.ThenCutover || j.RetryAt != nil || j.QueuedAt != nil {
		return
	}
	j.noCutoverAfter()
	j.logStep(trace.Warn, "cutover.catch-up", trace.PhFail, "the copy before the cutover failed, so the cutover did not start: the source was not paused and nothing was switched. Choose Cut over again when the cause is removed", nil)
}

// runRetry starts a due retry. m.mu held.
func (m *Manager) runRetry(j *Job) {
	if j.RetryAt == nil || j.RetryWhy == retryWhyAway && !m.pcBack(j) || m.now().Before(*j.RetryAt) {
		return
	}
	if j.State != "failed" {
		j.RetryAt = nil
		return
	}
	if j.RetryWhy == "" && (!m.pcAway(j, j.RetryFinal) && m.backInLine(j) || !j.RetryFinal && m.fellAgain(j)) {
		return
	}
	n, of, hourly := j.RetryNo, j.RetryMax, j.notThrough()
	lt := m.jt(j)
	w := waitOf(j.RetryWhy)
	j.skipTurn = !hourly // a copy that is not tried at once any more takes its turn like any other
	var err error
	if !m.retryFromTheCopy(j) {
		err = m.startPass(j, j.RetryFinal)
	}
	j.skipTurn = false
	if err != nil {
		// The source or the destination VM is not reachable yet: that try
		// is spent, the next one waits longer.
		lt.Event(trace.Warn, "pass.retry", fmt.Sprintf("automatic try %s could not start: %v", tryOf(n, of), err), trace.F{"try": n, "reason": err.Error()})
		j.RetryAt = nil
		if w != nil && w != awayWait {
			// The reader or the new VM is not reporting now: the wait goes
			// on with its own, longer steps.
			m.scheduleWait(j, w, j.RetryFinal, w.unheard+", and the try that was due could not start: "+err.Error())
			m.cutoverNeedsTry(j)
			m.save()
			return
		}
		m.scheduleRetry(j, j.RetryFinal, cannotStart+err.Error())
		m.cutoverNeedsTry(j)
		m.save()
		return
	}
	if j.State == "failed" {
		// Nothing started: the copy waits for its collector or for an
		// agent that is updating itself (startPass says so in the job's
		// detail), and the try stays due. The lab, release 145's start:
		// "automatic try 1 of 5 started (pass 1)" every 15 s for a copy
		// that waited, and the last pass's record got the try's number.
		if hourly && j.QueuedAt != nil {
			j.RetryAt = nil // its line starts it (queueTick)
			if strings.Contains(j.Detail, againAt) {
				j.Detail = "" // that time is over: its place is said there
			}
			m.save()
		}
		return
	}
	lt.Log(trace.Event{Level: trace.Info, Step: "pass.retry", Ph: trace.PhOK, Msg: fmt.Sprintf("automatic try %s started (copy %d)", tryOf(n, of), j.PassNo),
		F: trace.F{"try": n, "of": of, "final": j.RetryFinal, "pass": j.PassNo}})
	m.save()
}

// retryDone clears retry state after a pass succeeded. m.mu held.
func (m *Manager) retryDone(j *Job) {
	if w := waitOf(j.RetryWhy); j.RetryNo > 0 && w != nil {
		m.jt(j).Event(trace.Info, "pass.retry", fmt.Sprintf("%s: automatic try %d succeeded", w.over, j.RetryNo), trace.F{"try": j.RetryNo, "why": w.why})
	} else if j.RetryNo > 0 {
		m.jt(j).Event(trace.Info, "pass.retry", fmt.Sprintf("the connection is back: automatic try %d succeeded", j.RetryNo), trace.F{"try": j.RetryNo})
	}
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
}

// endsRetry: the orders that end a pending automatic retry: they start a copy, the
// cutover or the new VM themselves, or nothing is to start by itself any more. Every
// other order leaves it as it is, whatever is chosen for the machine while it waits
// for its line. (A resume finds none: a paused machine has no retry, and one that was
// not paused is resumed with its whole wave.)
var endsRetry = map[string]bool{"sync": true, "start": true, "verify": true, "reset-tracking": true, "cutover": true, "provision": true,
	"bind": true, "claim-recreate": true, "boot": true, "source-off": true, "start-vm": true, "go-back": true,
	"stop": true, "stop-retry": true, "pause": true, "delete": true}

const (
	againAt      = " — trying again at " // in a machine's line, before the time of the next try
	restartedOn  = "the manager restarted during this copy — it goes on by itself at "
	retryEnded   = "it is not tried again by itself any more: a person chose something else"
	pausedDetail = "paused: nothing starts by itself until it is resumed"
	planPaused   = "it is " + pausedDetail // why a planned cutover does not start
)

// beforeOrder: what an order on j takes back at once, its automatic retry, its pause
// or the time its cutover was planned for, stands again (back) when the order is
// refused. Until 2026-12-26 "Try again" on a machine whose source did not report yet
// was refused, and the machine was not tried again by itself any more either: it stood
// still when the source was back. And "cut over now" that was refused left nothing of
// the cutover planned for that night. m.mu held, by back too.
func (m *Manager) beforeOrder(j *Job) (back func(action string, why error)) {
	no, max, at, final, kind := j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy
	then, forAt, until := j.ThenCutover, j.CutoverFor, j.CutoverUntil
	state, step, detail, paused := j.State, j.FailedStep, j.Detail, j.Paused
	plan, wait := j.CutoverPlan, j.PlanWait
	return func(action string, why error) {
		if m.Jobs[j.ID] != j || j.State != state || j.FailedStep != step {
			return // it was begun, and what became of it is said
		}
		if action == "cutover" && plan != nil && j.CutoverPlan == nil {
			j.CutoverPlan, j.PlanWait = plan, wait
			j.logStep(trace.Info, "cutover.plan", trace.PhStart, "that order was refused ("+why.Error()+"): "+j.planWords()+" stands", trace.F{"at": *plan})
			defer m.save()
		}
		switch {
		case no == j.RetryNo && at == j.RetryAt && paused == j.Paused:
			return
		case paused && !j.Paused:
			j.Paused = true
			if j.Detail == "" {
				j.Detail = detail
			}
			j.logStep(trace.Info, "job.option", trace.PhOK, "that order was refused ("+why.Error()+"): the machine stays paused", trace.F{"action": action})
		case j.RetryNo == 0 && j.RetryAt == nil:
			j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = no, max, at, final, kind
			if at == nil && !copyStands(j) { // the try is running: only its number
				break
			}
			j.ThenCutover, j.CutoverFor, j.CutoverUntil = then, forAt, until
			if j.Detail == retryEnded {
				j.Detail = detail
			}
			when, f := "now", trace.F{"action": action}
			if at == nil {
				when = "in its turn"
			} else if f["at"] = at.UTC(); at.After(m.now()) {
				when = "at " + clockAt(*at)
			}
			j.logStep(trace.Info, "pass.retry", trace.PhStart, "that order was refused ("+why.Error()+"): the machine is tried again by itself as before, "+when, f)
		}
		m.save()
	}
}

// cancelRetry: something else is to happen with the job (action), or nothing more
// by itself: a pending retry ends. m.mu held.
func (m *Manager) cancelRetry(j *Job, action string) {
	if j.RetryAt == nil && j.RetryNo == 0 {
		return
	}
	pending := j.triesOn()
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
	if pending {
		j.noCutoverAfter() // the operator chose something else
		if strings.Contains(j.Detail, againAt) || strings.HasPrefix(j.Detail, restartedOn) || waitLine(j.Detail) {
			j.Detail = retryEnded
		}
		m.jt(j).Log(trace.Event{Level: trace.Info, Step: "pass.retry", Ph: trace.PhSkip, Msg: "it is not tried again by itself any more: a person chose " + action, F: trace.F{"action": action}})
	}
}
