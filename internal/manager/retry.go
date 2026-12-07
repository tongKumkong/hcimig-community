package manager

// Automatic retry of a pass that failed because of the network (a WAN link
// that dropped, a relay that went away, a source briefly unreachable). Real
// errors (authentication, a disk too small, write or read errors, guest
// adaptation) are not retried. An operator action cancels pending retries.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// defaultRetryBackoff: pauses before try 1..5.
var defaultRetryBackoff = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute}

// Phrases of errors that are not the network's fault: they win over any
// network phrase in the same message.
var hardFailures = []string{
	"handshake refused", "does not know the token", "wrong token", "bad token", "unknown job",
	"write errors", "too small", "not enough", "is only", "no destination disk is large enough", "but the destination only has",
	"finaliz", "adapting the guest", "no space", "permission denied", "access is denied", "mounted", "in use",
	"protocol version", "speaks protocol", "unsupported block size", "no source disks", "none of the selected disks",
	"the source is still busy", "started during", "could not be opened", "snapshot", "checkpoint", "vss", "freeze",
	"no relay is allowed", "login", "password", "certificate does not match",
	// The source platform fails at one place of a disk again and again
	// (cmd/hcimig/agent.go): its own words may say "unexpected EOF".
	"times in a row at the same place", "released by the freeze time limit",
}

// Phrases of network trouble.
var netFailures = []string{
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
	for _, h := range hardFailures {
		if strings.Contains(l, h) {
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

// scheduleRetry runs after a failed pass. m.mu held.
func (m *Manager) scheduleRetry(j *Job, final bool, errText string) {
	lt := m.jt(j)
	if !networkFailure(errText) {
		if j.RetryNo > 0 {
			lt.Event(trace.Info, "pass.retry", "automatic retries stop: this failure is not a network problem", trace.F{"error": errText, "tries": j.RetryNo})
		} else {
			lt.Event(trace.Debug, "pass.retry", "not retried automatically: not a network problem", trace.F{"error": errText})
		}
		j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 0, 0, nil, false
		return
	}
	if j.RetryNo >= m.retryMax() {
		lt.Event(trace.Warn, "pass.retry", fmt.Sprintf("connection lost again; gave up after %d automatic tries", j.RetryNo), trace.F{"tries": j.RetryNo, "error": errText})
		j.Detail = errText + fmt.Sprintf(" (gave up after %d automatic tries; run it again when the link is back)", j.RetryNo)
		j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 0, 0, nil, false
		return
	}
	next := j.RetryNo + 1
	wait := m.retryBackoff[next-1]
	at := m.now().Add(wait)
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = next, m.retryMax(), &at, final
	j.Detail = fmt.Sprintf("connection lost — trying again at %s (%d of %d)", clockAt(at), next, m.retryMax())
	j.addLog(j.Detail)
	lt.Log(trace.Event{Level: trace.Warn, Step: "pass.retry", Ph: trace.PhStart, Msg: j.Detail,
		F: trace.F{"try": next, "of": m.retryMax(), "at": at.UTC(), "wait_s": int64(wait.Seconds()), "final": final, "error": errText}})
}

// runRetry starts a due retry. m.mu held.
func (m *Manager) runRetry(j *Job) {
	if j.RetryAt == nil || m.now().Before(*j.RetryAt) {
		return
	}
	if j.State != "failed" {
		j.RetryAt = nil
		return
	}
	n := j.RetryNo
	lt := m.jt(j)
	j.skipTurn = true
	err := m.startPass(j, j.RetryFinal)
	j.skipTurn = false
	if err != nil {
		// The source or the destination VM is not reachable yet: that try
		// is spent, the next one waits longer.
		lt.Event(trace.Warn, "pass.retry", fmt.Sprintf("automatic try %d of %d could not start: %v", n, m.retryMax(), err), trace.F{"try": n, "reason": err.Error()})
		j.RetryAt = nil
		m.scheduleRetry(j, j.RetryFinal, "the source or destination VM is not reporting (connection lost): "+err.Error())
		m.save()
		return
	}
	j.Passes[len(j.Passes)-1].Retry = n
	lt.Log(trace.Event{Level: trace.Info, Step: "pass.retry", Ph: trace.PhOK, Msg: fmt.Sprintf("automatic try %d of %d started (pass %d)", n, m.retryMax(), j.PassNo),
		F: trace.F{"try": n, "of": m.retryMax(), "final": j.RetryFinal, "pass": j.PassNo}})
	m.save()
}

// retryDone clears retry state after a pass succeeded. m.mu held.
func (m *Manager) retryDone(j *Job) {
	if j.RetryNo > 0 {
		m.jt(j).Event(trace.Info, "pass.retry", fmt.Sprintf("the connection is back: automatic try %d succeeded", j.RetryNo), trace.F{"try": j.RetryNo})
	}
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 0, 0, nil, false
}

// cancelRetry: any operator action on the job stops pending retries. m.mu held.
func (m *Manager) cancelRetry(j *Job, action string) {
	if j.RetryAt == nil && j.RetryNo == 0 {
		return
	}
	pending := j.RetryAt != nil
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 0, 0, nil, false
	if pending {
		j.ThenCutover = false // the operator chose something else
		if strings.HasPrefix(j.Detail, "connection lost") {
			j.Detail = "automatic retries stopped by the operator"
		}
		m.jt(j).Log(trace.Event{Level: trace.Info, Step: "pass.retry", Ph: trace.PhSkip, Msg: "automatic retries cancelled: the operator chose " + action, F: trace.F{"action": action}})
	}
}
