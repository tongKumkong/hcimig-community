package manager

// A pass whose reader is gone is ended by the manager, and started again
// (seen on the lab: the reader was restarted during a cutover's final
// pass, the new VM's receiver timed out and waited for a sender, and the
// job said "final pass running" for 16 minutes until a person stopped it).
//
// Signals, for a pass that runs:
//   - the reader enrolls again (its program started anew: the pass it ran
//     is gone with it);
//   - the new VM's receiver says its session ended (failed, or idle again)
//     after the pass started, and the reader has made no progress for an
//     adaptive time (4 times the longest pause between its advances in this
//     pass, 2 to 15 minutes). Round 11 addendum 2 (O): "progress" is a
//     report whose numbers moved; a reader reports every 2 s also when it is
//     stuck, and counting those kept a dead pass "syncing" for 35 minutes
//     on the lab.
//
// Meanwhile the job says what was last heard (Job.Heard): the last advance
// of the reader and, once it happened, the end of the new VM's session.
//
// The pass ends as failed with the plain cause; since nothing that cannot
// be undone happens before the guest adaptation, the automatic tries of
// retry.go start it again (bounded, each logged). A final pass is tried the
// same way (resumed), and the job says so. Once the receiver adapts the
// guest, nothing here acts.

import (
	"encoding/json"
	"fmt"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

var (
	passSilenceMin = 2 * time.Minute
	passSilenceMax = 15 * time.Minute
)

// progressAdvanced: p moved on from what was last reported (not a report
// with the same numbers again).
func progressAdvanced(prev, p *transfer.Progress) bool {
	if prev == nil || p == nil {
		return p != nil
	}
	return p.Disk != prev.Disk || p.TotalDone != prev.TotalDone || p.SentBytes != prev.SentBytes ||
		p.WireBytes != prev.WireBytes || p.ReadBytes != prev.ReadBytes || p.Scanned != prev.Scanned || p.Phase != prev.Phase
}

// PassHeard is what the manager last heard of a running pass that stands
// still, for the job's page: the reader's last advance and, once it
// happened, the end of the new VM's session.
type PassHeard struct {
	SourceAt     time.Time  `json:"source_at"`
	SessionEnded *time.Time `json:"session_ended,omitempty"`
	SessionError string     `json:"session_error,omitempty"`
	Text         string     `json:"text"`
	SessionOver  bool       `json:"session_over,omitempty"` // the new VM's session ended: a problem
}

// dataMoved: p says that more of the disks was read, compared or sent
// than prev did, within one pass (a new pass's first report, a phase that
// changes, the same numbers again: not that).
func dataMoved(prev, p *transfer.Progress) bool {
	if prev == nil || p == nil {
		return false
	}
	if p.Disk != prev.Disk {
		return p.Disk > prev.Disk
	}
	return p.TotalDone > prev.TotalDone || p.SentBytes > prev.SentBytes || p.WireBytes > prev.WireBytes ||
		p.ReadBytes > prev.ReadBytes || p.Scanned > prev.Scanned
}

// dataSeen: the running copy moved data. It gets through again: what said
// it could not (LinkTrouble) is over, and the automatic tries spent on it
// start from the first again. m.mu held.
func (m *Manager) dataSeen(j *Job, now time.Time) {
	at := now.UTC()
	j.MovedAt, j.LinkTrouble = &at, nil
	if j.RetryNo > 0 && j.RetryAt == nil && j.RetryWhy == "" {
		m.retryDone(j)
	}
}

// progressSeen notes a progress report of the running pass that moved on.
// m.mu held.
func (j *Job) progressSeen(now time.Time) {
	j.Heard = nil
	if !j.progAt.IsZero() {
		if gap := now.Sub(j.progAt); gap > j.progGap {
			j.progGap = gap
		}
	}
	j.progAt = now
}

func (j *Job) silenceLimit() time.Duration {
	l := 4 * j.progGap
	if l < passSilenceMin {
		l = passSilenceMin
	}
	if l > passSilenceMax {
		l = passSilenceMax
	}
	return l
}

func passRunning(j *Job) bool {
	return (j.State == "syncing" || j.State == "cutover") && j.Stopping == nil && j.busy == "" && len(j.Passes) > 0 && j.GroupWait == nil
}

// adapting: the receiver is adapting the guest or has done it. m.mu held.
func (m *Manager) receiverStatus(j *Job) (transfer.Status, bool) {
	var st transfer.Status
	rcv := m.Nodes[j.Receiver]
	if rcv == nil || len(rcv.Status) == 0 || json.Unmarshal(rcv.Status, &st) != nil {
		return st, false
	}
	return st, true
}

// passDeadCause: why the running pass of j is over although no end was
// reported ("" when nothing says so). m.mu held.
func (m *Manager) passDeadCause(j *Job, now time.Time) string {
	if !passRunning(j) || now.Before(j.srcShutUntil) {
		return ""
	}
	st, ok := m.receiverStatus(j)
	if !ok || (st.Phase != "failed" && st.Phase != "idle") {
		return ""
	}
	start := j.Passes[len(j.Passes)-1].Start
	if !st.Updated.After(start) {
		return "" // what the receiver says is older than this pass
	}
	last := start
	if j.progAt.After(last) {
		last = j.progAt
	}
	if now.Sub(last) < j.silenceLimit() {
		return ""
	}
	if m.readerRetrying(j, now) {
		// The reader is trying to reach the new VM again by itself, and
		// says so: the retry is its own while its attempts keep coming
		// (the lab, release 142: ended here every 75 s while the reader
		// was at attempts 3..20, which lifted the group's hold). When it
		// gives up it ends the pass itself; when its word stops too, the
		// silence above ends it.
		return ""
	}
	why := fmt.Sprintf("the copy stopped: the new VM ended its session (%s) and the reader has sent nothing for %s", orText(st.LastError, st.Phase), now.Sub(last).Round(time.Second))
	if st.LastError == "" || networkFailure(st.LastError) {
		why += " (connection lost)"
	}
	return why
}

// passWatchTick ends the passes that are dead, and says on the others
// that stand still what was last heard. m.mu held.
func (m *Manager) passWatchTick() {
	now := m.now()
	for _, j := range m.Jobs {
		if why := m.passDeadCause(j, now); why != "" {
			// The source may still be at it (a link that came back): its
			// next report on this pass takes the pass up again
			// (resumeLost), as after a source that stopped reporting.
			// Seen on the lab, 2026-12-05: without the mark the source's
			// reports were ignored and the job showed the wrong cause.
			lost := j.PassNo
			m.endDeadPass(j, why)
			j.LostPass = lost
			m.save()
			continue
		}
		m.passHeard(j, now)
	}
}

// passHeardAfter: a pass that has not moved for this long says so.
var passHeardAfter = time.Minute

// passHeard sets Job.Heard on a running pass that stands still. m.mu held.
func (m *Manager) passHeard(j *Job, now time.Time) {
	if !passRunning(j) {
		j.Heard = nil
		return
	}
	last := j.Passes[len(j.Passes)-1].Start
	if j.progAt.After(last) {
		last = j.progAt
	}
	if now.Sub(last) < passHeardAfter {
		j.Heard = nil
		return
	}
	h := &PassHeard{SourceAt: last}
	what := "no progress from the source since " + m.shownClock(last)
	if j.progAt.IsZero() || j.progAt.Before(j.Passes[len(j.Passes)-1].Start) {
		what = "no progress from the source since the copy started at " + m.shownClock(last)
	}
	if st, ok := m.receiverStatus(j); ok && (st.Phase == "failed" || st.Phase == "idle") && st.Updated.After(j.Passes[len(j.Passes)-1].Start) {
		at := st.Updated
		h.SessionEnded, h.SessionError, h.SessionOver = &at, st.LastError, true
		what += fmt.Sprintf("; the new VM's session ended at %s with %s", m.shownClock(at), orText(st.LastError, "no error"))
		if m.readerRetrying(j, now) {
			what += fmt.Sprintf("; the reader tries to reach it again by itself (%s), so the copy is left to it while its attempts keep coming", m.readerAttemptText(j))
		} else {
			what += fmt.Sprintf("; the copy is ended and tried again by itself at about %s", m.shownClock(last.Add(j.silenceLimit())))
		}
	}
	h.Text = what
	if j.Heard == nil || j.Heard.Text != h.Text {
		j.Heard = h
	}
}

// shownClock: a time of day as the job log shows it.
func (m *Manager) shownClock(t time.Time) string { return clockAt(t) }

// readerEnrolled: n enrolled again; a pass it ran is gone. m.mu held.
func (m *Manager) readerEnrolled(n *Node, remote string) {
	j := m.Jobs[n.JobID]
	if j == nil || j.SourceNode != n.ID || !passRunning(j) {
		return
	}
	if st, ok := m.receiverStatus(j); ok && (st.Phase == "finalizing" || st.Phase == "finalized") {
		return // the guest is being adapted: its own report ends the pass
	}
	m.endDeadPass(j, "the reader was restarted while the pass ran (it enrolled again from "+remote+"), so the pass it ran is gone (connection lost)")
}

func (m *Manager) endDeadPass(j *Job, why string) {
	final := j.final || j.State == "cutover"
	m.jt(j).Event(trace.Warn, "pass.lost", "the manager ends the pass: "+why, trace.F{"pass": j.PassNo, "final": final})
	m.passDone(j, nil, why)
	if final && j.RetryAt != nil {
		j.logStep(trace.Warn, "cutover.retry", trace.PhStart, fmt.Sprintf("the cutover's final pass is started again by itself at %s: nothing was switched, the guest was not adapted yet",
			clockAt(*j.RetryAt)), nil)
	}
	m.save()
}
