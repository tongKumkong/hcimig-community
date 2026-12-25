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
//     on the lab;
//   - the reader says with its polls that it runs no copy (orders.go), or
//     was started anew while the new VM adapted the guest: the end of the
//     pass will never be reported.
//
// Not a copy that is stored on the new VM whole: its reader gives the source
// free and says after that how it ended (freesSource).
//
// Meanwhile the job says what was last heard (Job.Heard): the last advance
// of the reader and, once it happened, the end of the new VM's session.
//
// The pass ends as failed with the plain cause; since nothing that cannot
// be undone happens before the guest adaptation, the automatic tries of
// retry.go start it again (bounded, each logged). A final pass is tried the
// same way (resumed), and the job says so. While the receiver adapts the
// guest, nothing here acts; when it is through and nobody reports the pass,
// the same final pass is ordered again and the new VM answers at once that
// it has finished it.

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
	Freeing      bool       `json:"freeing,omitempty"`      // all of it is on the new VM, the source is given free (freesSource)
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
	if j.RetryNo > 0 && j.RetryAt == nil && (j.RetryWhy == "" || j.RetryWhy == retryWhySilent) {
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

// freesMost: a source that is still being given free after this long counts as
// one whose reader stands still.
const freesMost = 6 * time.Hour

// freesSource: all of j's running copy is stored on the new VM, and its reader
// gives the source free. Removing a snapshot can take a platform long, and the
// end of the copy is reported after it. The lab, 2026-12-25: SCP's task for one
// disk's port stood still, and a copy that was complete was called lost after two
// minutes, and again at each try; its cutover never came. In a final copy the
// new VM has adapted the system by then as well. m.mu held.
func (m *Manager) freesSource(j *Job, now time.Time) bool {
	p := j.Progress
	if p == nil || j.progPass != j.PassNo || now.Sub(j.progAt) > freesMost {
		return false
	}
	st, ok := m.receiverStatus(j)
	if !ok || !st.Updated.After(j.Passes[len(j.Passes)-1].Start) {
		return false
	}
	return p.Phase == "done" && st.Phase == "idle" && st.LastError == "" || p.Phase == "finalizing" && st.Phase == "finalized"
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
	if now.Sub(last) < j.silenceLimit() || m.freesSource(j, now) {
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
		if why := m.passOrphaned(j, now); why != "" {
			m.orderAgain(j, why)
			continue
		}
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
	if !passRunning(j) || now.Before(j.srcShutUntil) {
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
	if m.freesSource(j, now) {
		if j.Heard == nil || !j.Heard.Freeing {
			j.Heard = &PassHeard{SourceAt: last, Freeing: true, Text: "all of this copy is on the new VM since " + m.shownClock(last) + "; the source is being given free (its snapshot is removed), and the copy ends after that"}
		}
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
	if p := j.Progress; p != nil && p.Phase == "opening" && p.Opening != "" && !h.SessionOver {
		j.Heard = nil // its line says what the source's opening waits for
		return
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
	if j == nil || j.SourceNode != n.ID {
		return
	}
	if l := j.SourceLeft; l != nil {
		l.asked = time.Time{} // an order the old program had is gone with it
	}
	if a := j.LeftAgain; a != nil {
		a.asked = time.Time{}
	}
	if !passRunning(j) {
		return
	}
	if st, ok := m.receiverStatus(j); ok && (st.Phase == "finalizing" || st.Phase == "finalized") {
		// The new VM finishes the pass, or has done so, and the program that
		// would report it is gone: asked for again when the new VM is
		// through (passOrphaned).
		j.readerNew = m.now()
		return
	}
	why := ""
	if k := m.readerKilled(n); k != "" {
		why = k + ". "
	}
	m.endDeadPass(j, why+"the reader was restarted while the copy ran (it reported in again from "+remote+"), so that copy is gone (connection lost)")
}

// orphanWait: how long after the new VM finished a pass its reader, enrolled
// again meanwhile, may still report the end of it (a program from before
// NodeRuns that kept running and only had to sign in again).
const orphanWait = time.Minute

// passOrphaned: why nobody will report the end of j's running pass (""
// when its reader still may): the reader says twice in a row that it runs
// no copy, or its program was started anew while the new VM adapted the
// guest. While the new VM is still at that, nothing is done: it is asked
// for its answer when it is through. m.mu held.
func (m *Manager) passOrphaned(j *Job, now time.Time) string {
	n := m.Nodes[j.SourceNode]
	if !passRunning(j) || j.Passes[len(j.Passes)-1].Seconds > 0 || n == nil || !n.online() || n.ordered("sync") {
		return "" // (Seconds: its end was reported, the rest of a cutover runs)
	}
	none := n.runs != nil && n.runs.Job == "" && n.runsSaid >= 2
	if !none && (j.readerNew.IsZero() || n.runs != nil) {
		return ""
	}
	if st, ok := m.receiverStatus(j); ok && st.Phase == "finalizing" && m.Nodes[j.Receiver].online() {
		if !j.readerNew.IsZero() {
			j.readerNew = now
		}
		return ""
	}
	if !none && now.Sub(j.readerNew) < orphanWait {
		return ""
	}
	if !j.readerNew.IsZero() {
		return "the reader was started anew while the new VM finished this copy, so nobody reported its end (connection lost)"
	}
	return "the reader says that it runs no copy, and did not report how this one ended (connection lost)"
}

// orderAgain ends a pass that nobody runs any more and has it ordered again
// at once: its reader is there and free. A final copy keeps its number: a
// new VM that finished it already answers so. m.mu held.
func (m *Manager) orderAgain(j *Job, why string) {
	lost := j.PassNo
	m.endDeadPass(j, why)
	j.LostPass = lost
	if j.RetryAt != nil && j.RetryNo == 1 {
		now := m.now()
		j.RetryAt = &now
	}
	m.save()
}

func (m *Manager) endDeadPass(j *Job, why string) {
	final := j.final || j.State == "cutover"
	m.jt(j).Event(trace.Warn, "pass.lost", "the manager ends the copy: "+why, trace.F{"pass": j.PassNo, "final": final})
	m.passDone(j, nil, why)
	if final && j.RetryAt != nil {
		j.logStep(trace.Warn, "cutover.retry", trace.PhStart, fmt.Sprintf("the final copy is started again by itself at %s: nothing was switched and the copied system was not adapted yet",
			clockAt(*j.RetryAt)), nil)
	}
	m.save()
}
