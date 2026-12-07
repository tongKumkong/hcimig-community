package manager

// Stopping a running copy ("Stop this copy", hcimig ctl stop). The pass is
// closed as "stopped by the operator" — not a failure, nothing is retried —
// and the job is usable again in the state it had before the pass (ready or
// synced). Blocks already written stay on the destination VM, so the next
// copy sends only the rest.
//
// On the wire: the source gets "abort" (it closes its data connection and
// removes its snapshot / checkpoint / freeze exactly as at a normal end, then
// reports the pass as stopped and keeps serving), the destination VM gets
// "drop" (it closes the session, unless it is adapting the guest). When the
// source does not confirm within stopWait (30 s), the manager closes the
// pass anyway and says so in the trail.
//
// Once the guest adaptation of a cutover has started, it cannot be stopped:
// a half-adapted system may not start on either side.

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"hcimig/internal/trace"
)

// StopState: the operator asked to stop pass Pass at At.
type StopState struct {
	At   time.Time `json:"at"`
	Pass int       `json:"pass"`
}

// StoppedByOperator is the error text of a pass the operator stopped.
const StoppedByOperator = "stopped by the operator"

// PausedByManager is the error text of a pass the manager paused: a try
// with one more copy at once from a host that did not stay (pace.go). The
// copy waits its turn again and goes on from what it wrote.
const PausedByManager = "paused by the manager"

// errAdapting is the refusal once the guest adaptation has started.
var errAdapting = errors.New("the copy cannot be stopped now: the new VM is adapting the copied system to start on HCI, and interrupting that could leave a system that starts on neither side; it takes a few minutes")

// adapting: the cutover's last copy is in and the guest adaptation runs
// (the source said "finalizing", or the destination VM did). m.mu held.
func (m *Manager) adapting(j *Job) bool {
	if j.State != "cutover" {
		return false
	}
	if j.Progress != nil && j.Progress.Phase == "finalizing" {
		return true
	}
	if rcv := m.Nodes[j.Receiver]; rcv != nil && len(rcv.Status) > 0 {
		var st struct {
			Phase string `json:"phase"`
		}
		if json.Unmarshal(rcv.Status, &st) == nil && st.Phase == "finalizing" {
			return true
		}
	}
	return false
}

// stateBeforePass: what the job was before the running pass started (the
// pass itself is the last entry of Passes).
func stateBeforePass(j *Job) string {
	for i := 0; i < len(j.Passes)-1; i++ {
		if p := j.Passes[i]; p.OK && !p.Final {
			return "synced"
		}
	}
	return "ready"
}

// stopPass asks the source and the destination VM to end the running pass.
// m.mu held.
func (m *Manager) stopPass(j *Job, retryWasPending bool) error {
	if j.State != "syncing" && j.State != "cutover" {
		if retryWasPending {
			return nil // a pending automatic retry was the only thing running: cancelled
		}
		return errors.New("no copy is running on this machine")
	}
	if j.Stopping != nil {
		return nil // already asked
	}
	if m.adapting(j) {
		m.jt(j).Event(trace.Info, "pass.stop", "stop refused: the guest adaptation has started and cannot be interrupted", trace.F{"reason": "adapting"})
		return errAdapting
	}
	pass := j.PassNo
	j.Stopping = &StopState{At: m.now(), Pass: pass}
	j.Detail = "stopping: waiting for the source to confirm"
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	f := trace.F{"final": j.final, "wait_s": int64(m.stopWait.Seconds())}
	if src != nil {
		m.enqueue(src, Command{Cmd: "abort", Job: j.ID, Pass: pass})
		f["source"] = src.Name
	}
	// The destination VM drops the session at once during an ordinary copy.
	// During the cutover's last copy it is told only if the source does not
	// answer: the source alone knows for sure whether the guest adaptation
	// has begun (the destination drops nothing once it has).
	final := j.final
	if rcv != nil {
		f["receiver"] = rcv.Name
		if !final {
			m.enqueue(rcv, Command{Cmd: "drop", Job: j.ID, Pass: pass})
		}
	}
	who := "stop asked by the operator"
	if j.pacePaused != "" {
		who = "paused by the manager (" + j.pacePaused + ")"
		f["paused"] = true
	}
	j.logStep(trace.Info, "pass.stop", trace.PhStart, fmt.Sprintf("%s: the source ends pass %d and releases what it holds, the destination VM drops the session", who, pass), f)
	id, wait, rcvID := j.ID, m.stopWait, j.Receiver
	time.AfterFunc(wait, func() {
		m.mu.Lock()
		if j := m.Jobs[id]; j != nil && j.Stopping != nil && j.Stopping.Pass == pass {
			if r := m.Nodes[rcvID]; r != nil && final {
				m.enqueue(r, Command{Cmd: "drop", Job: id, Pass: pass})
			}
			m.passStopped(j, false, "")
			m.save()
		}
		m.mu.Unlock()
		m.nudge()
	})
	return nil
}

// passStopped closes a stopped pass: not a failure, no retry, the job is
// back where it was. confirmed: the source said so; note: what it said.
// m.mu held.
func (m *Manager) passStopped(j *Job, confirmed bool, note string) {
	if len(j.Passes) == 0 {
		j.Passes = append(j.Passes, Pass{Start: time.Now()})
	}
	p := &j.Passes[len(j.Passes)-1]
	p.Seconds = time.Since(p.Start).Seconds()
	p.OK, p.Error, p.Stopped = false, StoppedByOperator, true
	paused := j.pacePaused
	j.pacePaused = ""
	if paused != "" && !p.Final {
		p.Error, p.Paused = PausedByManager, true
	} else {
		paused = ""
	}
	if prog := j.Progress; prog != nil {
		p.Compared, p.Changed, p.Wire = prog.TotalDone, prog.SentBytes, prog.WireBytes
	}
	j.Progress, j.Stopping = nil, nil
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal = 0, 0, nil, false
	j.ThenCutover = false // a stopped catch-up copy is not followed by the cutover
	j.State = stateBeforePass(j)
	j.FailedStep = ""
	if p.Final {
		j.Detail = "the cutover was stopped before the guest adaptation: nothing was switched; " + srcUntouched(j, "the source keeps running") + "; blocks already copied are kept"
	} else {
		j.Detail = "the copy was stopped by the operator; blocks already copied are kept: the next copy reads the source from the start again and sends only what the new VM does not have yet"
	}
	if j.RehashAsked && p.Rehash && paused == "" {
		// A compare of everything that a person asked for and a person
		// stopped is over: it is not done again by the next copy or by
		// the cutover (seen on the lab, 2026-12-05: the cutover re-read
		// everything and gave another reason for it). One that the tool
		// itself needs (RehashNext set for another reason) stays.
		j.RehashNext, j.RehashAsked = false, false
		j.logStep(trace.Info, "copy.verify", trace.PhSkip, "the compare of every block that a person asked for was stopped before its end: it is not run again by itself (ask for it again when it is wanted)", nil)
	}
	if j.IntervalMin > 0 {
		j.NextSync = m.now().Add(time.Duration(j.IntervalMin) * time.Minute)
	}
	lt := m.jt(j)
	f := trace.F{"final": p.Final, "seconds": int64(p.Seconds), "state": j.State, "confirmed": confirmed}
	if paused != "" {
		// Back in the line, at the place it had: it starts by itself when
		// its host has room again.
		at := j.paceQueued
		if at.IsZero() {
			at = m.now()
		}
		j.QueuedAt = &at
		if k, busy := m.blockedBy(j, m.Nodes[j.SourceNode]); k != "" {
			j.queueKey, j.QueueFor = k, gateLabel(k)
			if len(busy) > 0 {
				j.QueuedBehind = busy[0].Name
			}
		}
		j.Detail = "paused by the manager: " + paused + ". It waits its turn and goes on from the blocks already copied"
		f["paused"] = true
		lvl, how := trace.Info, "the source confirmed and released what it held for the copy (a snapshot, checkpoint or freeze, where it took one)"
		if !confirmed {
			lvl, how = trace.Warn, fmt.Sprintf("the source did not confirm within %s; the pass is closed on the manager anyway", m.stopWait)
		}
		j.logStep(lvl, "copy.pace", trace.PhSkip, fmt.Sprintf("this copy was paused: %s. The number of copies at once from this host goes back by one; this one waits its turn and goes on from the blocks already copied (%s)", paused, how), f)
		lt.Log(trace.Event{Level: trace.Info, Step: "pass.done", Ph: trace.PhSkip, Msg: "pass " + PausedByManager + " (blocks already copied are kept)", DurMS: int64(p.Seconds * 1000), F: f})
		return
	}
	if confirmed {
		if note != "" {
			f["source_said"] = note
		}
		j.logStep(trace.Info, "pass.stop", trace.PhOK, "copy stopped by the operator; the source confirmed and released what it held for the copy (a snapshot, checkpoint or freeze, where it took one)", f)
	} else {
		j.logStep(trace.Warn, "pass.stop", trace.PhOK, fmt.Sprintf("the source did not confirm the stop within %s; the pass is closed on the manager anyway (check the source: its next copy starts once it is free)", m.stopWait), f)
	}
	lt.Log(trace.Event{Level: trace.Info, Step: "pass.done", Ph: trace.PhSkip, Msg: "pass " + StoppedByOperator + " (blocks already copied are kept)", DurMS: int64(p.Seconds * 1000), F: f})
}

// stopRefused: the source could not stop (the guest adaptation had begun).
// m.mu held.
func (m *Manager) stopRefused(j *Job, why string) {
	if j.Stopping == nil {
		return
	}
	j.Stopping = nil
	if j.State == "cutover" {
		j.Detail = "final pass running"
	} else {
		j.Detail = ""
	}
	j.logStep(trace.Info, "pass.stop", trace.PhSkip, "the source did not stop the pass: "+why, trace.F{"reason": why})
}
