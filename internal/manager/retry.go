package manager

// Automatic retry of a pass that failed because of the network (a WAN link
// that dropped, a relay that went away, a source briefly unreachable). Real
// errors (authentication, a disk too small, write or read errors, guest
// adaptation) are not retried. An operator action cancels pending retries.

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

// Phrases of errors that are not the network's fault: they win over any
// network phrase in the same message.
var hardFailures = []string{
	"handshake refused", "does not know the token", "wrong token", "bad token",
	transfer.OtherSectors, "write errors", "too small", "not enough", "is only", "no destination disk is large enough", "but the destination only has",
	"finaliz", "adapting the guest", "no space", "permission denied", "access is denied", "mounted", "in use",
	"protocol version", "speaks protocol", "unsupported block size", "no source disks", "none of the selected disks",
	"the source is still busy", "started during", "could not be opened", "snapshot", "checkpoint", "vss", "freeze",
	"no relay is allowed", "login", "password", "certificate does not match",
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
	if !networkFailure(errText) {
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
	j.countOn(final, "")
	if j.RetryNo >= m.retryMax() {
		lt.Event(trace.Warn, "pass.retry", fmt.Sprintf("connection lost again; gave up after %d automatic tries", j.RetryNo), trace.F{"tries": j.RetryNo, "error": errText})
		j.Detail = errText + fmt.Sprintf(" (gave up after %d automatic tries; try again when the connection is back)", j.RetryNo)
		j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 0, 0, nil, false
		return
	}
	next := j.RetryNo + 1
	wait := m.retryBackoff[next-1]
	at := m.now().Add(wait)
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = next, m.retryMax(), &at, final
	what := "connection lost"
	if strings.HasPrefix(errText, collector.KilledWords) {
		what = collector.KilledWords // it lost more than its connection (localreaders.go)
	} else if transfer.IsNotOrdered(errText) {
		what = "the source was still at an earlier copy"
	}
	j.Detail = fmt.Sprintf("%s — trying again at %s (%d of %d)", what, clockAt(at), next, m.retryMax())
	m.logEvent(j, j.Detail, trace.Event{Level: trace.Warn, Step: "pass.retry", Ph: trace.PhStart, Msg: j.Detail,
		F: trace.F{"try": next, "of": m.retryMax(), "at": at.UTC(), "wait_s": int64(wait.Seconds()), "final": final, "error": errText}})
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
	n := j.RetryNo
	lt := m.jt(j)
	of := m.retryMax()
	w := waitOf(j.RetryWhy)
	if w != nil {
		of = j.RetryMax
	}
	j.skipTurn = true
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
			m.save()
			return
		}
		m.scheduleRetry(j, j.RetryFinal, "the source or the new VM is not reporting in (connection lost): "+err.Error())
		m.save()
		return
	}
	if j.State == "failed" {
		// Nothing started: the copy waits for its collector or for an
		// agent that is updating itself (startPass says so in the job's
		// detail), and the try stays due. The lab, release 145's start:
		// "automatic try 1 of 5 started (pass 1)" every 15 s for a copy
		// that waited, and the last pass's record got the try's number.
		return
	}
	j.Passes[len(j.Passes)-1].Retry = n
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

// cancelRetry: any operator action on the job stops pending retries. m.mu held.
func (m *Manager) cancelRetry(j *Job, action string) {
	if j.RetryAt == nil && j.RetryNo == 0 {
		return
	}
	pending := j.RetryAt != nil
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
	if pending {
		j.noCutoverAfter() // the operator chose something else
		if strings.HasPrefix(j.Detail, "connection lost") || waitLine(j.Detail) {
			j.Detail = "it is not tried again by itself any more: a person chose something else"
		}
		m.jt(j).Log(trace.Event{Level: trace.Info, Step: "pass.retry", Ph: trace.PhSkip, Msg: "it is not tried again by itself any more: a person chose " + action, F: trace.F{"action": action}})
	}
}
