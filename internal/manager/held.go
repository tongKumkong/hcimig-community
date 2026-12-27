package manager

// A copy that waits for something other than the network, and is tried again
// by itself: free space on the source datastore (spacefloor.go), the end of
// another program's work on the source (transfer.HeldText), the source
// itself, whose snapshot or shadow copy went away while it was read
// (transfer.SourceGoneError), an SCP that does not answer for its VM, or a VM
// that is on another Hyper-V host now (vmmoved.go).
//
// A backup's snapshot on a VM, or a backup that is making its shadow copy,
// is no failure: it passes. Until 2026-12-24 such a copy ended with an error
// and waited for a person, and with a backup every night a site had such
// machines every morning. Now it waits, and it becomes a failure only when
// the other program has not finished within a night's backup window.
//
// A cutover waits too, for an hour at most: its reader looks for the other
// program before it does anything to the source, so the source serves while
// the cutover waits. When the source went off already, nothing waits: it is
// put back (srcback.go).

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// retryWait is one such kind of wait (Job.RetryWhy).
type retryWait struct {
	why     string // Job.RetryWhy
	step    string // Job.FailedStep
	waits   string // starts the machine's line; "waits:" reads as a machine that waits, not as one that failed
	backoff func(final bool) []time.Duration
	// always: an ordinary copy is never given up for it; the last of its waits
	// is repeated.
	always bool
	// off: the tries of a final copy whose source went off for it already,
	// and serves nobody while it waits; none: it is put back at once.
	off   []time.Duration
	still string // the last try ended: still so
	again string // ... and what a person does then
	over  string // the try that worked
	// notFinal: why a cutover is not tried again by itself.
	notFinal string
	// unheard: what the copy waits for, when a try could not even start.
	unheard string
}

// retryWhyHeld: another program was at work on the source.
const retryWhyHeld = "held"

const heldWaits = "waits: another program is at work on the source"

// mergeSays is the same wait when what is at work is Hyper-V itself
// (transfer.MergeText): nobody has to look for a backup that is not there.
const mergeSays = "Hyper-V is still merging a checkpoint of this VM"

// heldBackoff: the waits before the tries of a copy, together 11 hours (a
// night's backup window); heldFinalBackoff: those of a cutover, together an
// hour. First values.
var (
	heldBackoff      = []time.Duration{5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, time.Hour, 2 * time.Hour, 2 * time.Hour, 4 * time.Hour}
	heldFinalBackoff = []time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute, 10 * time.Minute, 10 * time.Minute, 10 * time.Minute, 10 * time.Minute}
)

// soonerEvery: how often the copy that a planned cutover waits for is tried.
const soonerEvery = 5 * time.Minute

// trySooner: the time of a planned cutover has come, and the machine's copy
// waits for something on its source that passes (a backup, for one), or for
// its next try after it did not get through (notThrough). Its own
// tries can be hours apart by then, and the plan is dropped after an hour
// (cutoverPlanGrace), also when what the copy waited for was over long before.
// m.mu held.
func (m *Manager) trySooner(j *Job) {
	if j.State != "failed" || waitOf(j.RetryWhy) == nil && !j.notThrough() || j.RetryFinal || j.RetryAt == nil {
		return
	}
	at := m.now()
	if t := j.soonerAt.Add(soonerEvery); at.Before(t) {
		at = t
	}
	if !j.RetryAt.After(at) {
		return
	}
	j.nextTryAt(at)
	j.soonerAt = at
	if j.RetryNo > 1 && !j.notThrough() {
		j.RetryNo-- // a try made sooner does not shorten the copy's own wait
	}
}

// nextTryAt puts the next try of j forward to at, in its line too. m.mu held.
func (j *Job) nextTryAt(at time.Time) {
	j.Detail = strings.Replace(j.Detail, "trying again at "+clockAt(*j.RetryAt), "trying again at "+clockAt(at), 1)
	j.RetryAt = &at
}

var heldWait = &retryWait{
	why: retryWhyHeld, step: "source.held", waits: heldWaits, backoff: func(final bool) []time.Duration {
		if final {
			return heldFinalBackoff
		}
		return heldBackoff
	},
	still:    "something is still at work on the source",
	again:    "try again when it has finished",
	over:     "the source is free again",
	notFinal: "not tried again by itself: the source went off for this cutover, and it does not stay off while something else is at work on it. Cut over again when that has finished",
	unheard:  transfer.HeldText,
}

// retryWhyGone: what the source is read from went away under a copy: a
// snapshot or shadow copy that was removed or that Windows dropped, a disk
// that did not answer for a minute. The next copy opens the source anew and
// goes on where this one stopped, when the source's record says what was
// written since. Until 2026-12-24 such a copy waited for a person, although
// the manual said that it is tried again.
const retryWhyGone = "gone"

const goneWaits = "waits: the source is opened anew"

var goneWait = &retryWait{
	why: retryWhyGone, step: "source.gone", waits: goneWaits, backoff: func(final bool) []time.Duration {
		if final {
			return []time.Duration{15 * time.Second, time.Minute, 5 * time.Minute}
		}
		return []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour}
	},
	off:     []time.Duration{15 * time.Second, time.Minute},
	still:   "what the source is read from went away again",
	again:   "look at what removes snapshots, checkpoints or shadow copies on the source (a backup, a clean-up, a storage area that is full), or at its storage, then try again",
	over:    "the source was opened anew and read to the end",
	unheard: "the source has to be opened anew",
}

// retryWhySilent: the SCP that a source is read through did not answer
// (silentSCP): it is overloaded, its services restart, or the line to it is
// down. That is nothing about the machine, so no ordinary copy is given up for
// it. Until 2026-12-25 the machine waited for a person after five tries, half an
// hour, and with an SCP that was busy for a night so did every machine on it. A
// cutover keeps the tries it has for a lost connection.
const retryWhySilent = "silent"

const scpSilentWaits = "waits: SCP does not answer"

var silentWait = &retryWait{
	why: retryWhySilent, step: "source.silent", waits: scpSilentWaits, always: true, backoff: func(final bool) []time.Duration {
		if final {
			return defaultRetryBackoff
		}
		return append(append([]time.Duration{}, defaultRetryBackoff...), 30*time.Minute, time.Hour)
	},
	off:     defaultRetryBackoff,
	still:   "SCP still does not answer",
	again:   "cut over again when its console answers",
	over:    "SCP answers again",
	unheard: "SCP did not answer",
}

// waitOf: the kind of wait a pending try belongs to; nil: the network.
func waitOf(why string) *retryWait {
	switch why {
	case retryWhySilent:
		return silentWait
	case retryWhySpace:
		return spaceWait
	case retryWhyHeld:
		return heldWait
	case retryWhyGone:
		return goneWait
	case retryWhyRecord:
		return recordWait
	case retryWhyMoved:
		return movedWait
	case retryWhyAway:
		return awayWait
	}
	return nil
}

// waitStep: the kind of wait whose step this is; "": none.
func waitStep(step string) string {
	for _, w := range []*retryWait{spaceWait, heldWait, goneWait, silentWait, recordWait, movedWait, awayWait} {
		if w.step == step {
			return w.why
		}
	}
	return ""
}

// waitAsked: the kind of wait a copy's error asks for; nil: none.
func waitAsked(errText string) *retryWait {
	switch {
	case spaceShort(errText):
		return spaceWait
	case transfer.IsHeld(errText):
		return heldWait
	case transfer.IsMoved(errText):
		return movedWait
	case transfer.IsSourceGoneText(errText):
		return goneWait
	case transfer.IsRecordLostText(errText):
		return recordWait
	case strings.Contains(strings.ToLower(errText), silentSCP) && networkFailure(errText):
		return silentWait
	}
	return nil
}

// mergeLine: the job's line says that it waits for Hyper-V's merge.
func mergeLine(detail string) bool { return strings.HasPrefix(detail, "waits: "+mergeSays) }

// waitLine: the job's line says that it waits for one of these.
func waitLine(detail string) bool {
	return strings.HasPrefix(detail, spaceWaits) || strings.HasPrefix(detail, heldWaits) || mergeLine(detail) || strings.HasPrefix(detail, goneWaits) || strings.HasPrefix(detail, scpSilentWaits) || strings.HasPrefix(detail, recordWaits) || strings.HasPrefix(detail, movedWaits) || strings.HasPrefix(detail, awayWaits)
}

// scheduleWait runs after a copy that ended with the reason w. m.mu held.
func (m *Manager) scheduleWait(j *Job, w *retryWait, final bool, errText string) {
	lt := m.jt(j)
	j.FailedStep = w.step
	cut := final || j.ThenCutover // the copy a person asked for right before a cutover counts as one
	steps := w.backoff(cut)
	if final && (j.SrcOffFirst || j.SrcNetOffFirst || len(j.SrcSvcStopped) > 0) {
		steps = w.off // nothing serves while it waits
	}
	if len(steps) == 0 {
		j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
		lt.Event(trace.Warn, "pass.retry", w.notFinal, trace.F{"final": final, "error": errText})
		return
	}
	if j.RetryWhy != w.why || j.RetryFinal != final && !j.ThenCutover || w == awayWait {
		j.RetryNo = 0 // tries of another kind do not count here, nor any for a PC that is away
	}
	j.countOn(final, w.why)
	of := len(steps)
	if w.always && !cut {
		of = 0
	}
	if j.RetryNo >= len(steps) && of > 0 {
		lt.Event(trace.Warn, "pass.retry", fmt.Sprintf("%s; gave up after %d automatic tries", w.still, j.RetryNo), trace.F{"tries": j.RetryNo, "error": errText})
		j.Detail = errText + fmt.Sprintf(" (gave up after %d automatic tries; %s)", j.RetryNo, w.again)
		j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
		return
	}
	next := j.RetryNo + 1
	wait := steps[len(steps)-1]
	if next < len(steps) {
		wait = steps[next-1]
	}
	at := m.now().Add(wait)
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = next, of, &at, final, w.why
	waits := w.waits
	if w == heldWait && strings.Contains(errText, transfer.MergeText) {
		waits = "waits: " + mergeSays
	}
	said := fmt.Sprintf("%s"+againAt+"%s (%s)", waits, clockAt(at), tryOf(next, of))
	if of == 0 {
		said = fmt.Sprintf("%s"+againAt+"%s (try %d; it is not given up)", waits, clockAt(at), next)
	}
	j.Detail = said + ". " + errText
	if w == awayWait {
		said = awayWaits + "; the copy goes on by itself when it is back"
		j.Detail = said
	}
	m.logEvent(j, j.Detail, trace.Event{Level: trace.Warn, Step: "pass.retry", Ph: trace.PhStart, Msg: said,
		F: trace.F{"try": next, "of": of, "at": at.UTC(), "wait_s": int64(wait.Seconds()), "why": w.why, "final": final, "error": errText}})
}
