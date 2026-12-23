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
	"hcimig/internal/transfer"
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
		m.enqueue(src, Command{Cmd: "abort", Job: j.ID, Pass: pass, Paused: j.pacePaused != "", PersonPause: j.personPause && j.pacePaused == ""})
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
			m.enqueue(rcv, Command{Cmd: "drop", Job: j.ID, Pass: pass, Paused: j.pacePaused != "", PersonPause: j.personPause && j.pacePaused == ""})
		}
	}
	who := "stop asked by the operator"
	if j.personPause {
		// The lab, 2026-12-11: a person's pause was said as a stop.
		who = "pause asked by the operator (nothing starts by itself until it is resumed)"
		f["person_pause"] = true
	}
	if j.pacePaused != "" {
		who = "paused by the manager (" + j.pacePaused + ")"
		f["paused"] = true
	}
	j.logStep(trace.Info, "pass.stop", trace.PhStart, fmt.Sprintf("%s: the source ends pass %d and releases what it holds, the destination VM drops the session", who, pass), f)
	id, wait, rcvID, person := j.ID, m.stopWait, j.Receiver, j.personPause && j.pacePaused == ""
	time.AfterFunc(wait, func() {
		m.mu.Lock()
		if j := m.Jobs[id]; j != nil && j.Stopping != nil && j.Stopping.Pass == pass {
			if r := m.Nodes[rcvID]; r != nil && final {
				m.enqueue(r, Command{Cmd: "drop", Job: id, Pass: pass, PersonPause: person})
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
	personPause := j.personPause && paused == ""
	j.personPause = false
	ended := "stopped" // how the operator ended the copy, in its lines
	if personPause {
		ended = "paused"
		p.PersonPaused = true
	}
	if paused == "" || p.Final {
		j.yieldTo, j.yieldKey = "", ""
	}
	if paused != "" && !p.Final {
		p.Error, p.Paused = PausedByManager, true
	} else {
		paused = ""
	}
	if prog := j.Progress; prog != nil {
		p.Compared, p.Changed, p.Wire = prog.TotalDone, prog.SentBytes, prog.WireBytes
	}
	j.Progress, j.Stopping, j.LinkTrouble = nil, nil, nil
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
	j.ThenCutover = false // a stopped catch-up copy is not followed by the cutover
	j.State = stateBeforePass(j)
	j.FailedStep = ""
	if p.Final {
		j.Detail = "the cutover was stopped before the guest adaptation: nothing was switched; " + m.srcUntouchedNow(j, "the source keeps running") + "; blocks already copied are kept"
	} else if p.CompareAll {
		_, next := pausedGoesOn(p, m.readerGoesOn(j))
		j.Detail = "the copy was " + ended + " by the operator; blocks already copied are kept: " + next
	} else {
		j.Detail = "the copy was " + ended + " by the operator; blocks already copied are kept: the next copy reads again what the source wrote since the last good copy (all of it where the source keeps no record of its writes) and sends only what the new VM does not have yet"
	}
	if j.ResetTracking && paused == "" {
		j.ResetTracking = false
		j.logStep(trace.Info, "source.tracking-reset", trace.PhSkip, "the copy that resets the source's change tracking was stopped: the reset is not ordered again by itself (the steps of that copy say whether it was done already)", nil)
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
		now := m.now()
		j.WaitFrom = &now // it waits from now, whatever its place (Job.WaitFrom)
		if k, busy := m.blockedBy(j, m.Nodes[j.SourceNode]); k != "" {
			j.queueKey, j.QueueFor = k, gateLabel(k)
			if len(busy) > 0 {
				j.QueuedBehind = busy[0].Name
			}
		}
		// How it goes on: from what changed since the last good copy, or,
		// for a copy that compared every block, with every block compared
		// again (pausedGoesOn).
		goesOn, next := pausedGoesOn(p, m.readerGoesOn(j))
		j.Detail = "paused by the manager: " + paused + ". It waits its turn and " + goesOn
		f["paused"] = true
		if p.CompareAll {
			f["compare_again"] = true
		}
		lvl, how := trace.Info, "the source confirmed and released what it held for the copy (a snapshot, checkpoint or freeze, where it took one)"
		if !confirmed {
			lvl, how = trace.Warn, fmt.Sprintf("the source did not confirm within %s; the pass is closed on the manager anyway", m.stopWait)
		}
		if j.yieldTo != "" {
			// Gave way to a cutover's final copy (cutoverfirst.go): it waits
			// for that copy, not for a number at once.
			j.queueKey, j.QueueFor, j.QueuedBehind = j.yieldKey, "the cutover of "+j.yieldTo, j.yieldTo
			j.Detail = paused + ". This copy was paused and goes on by itself when that final copy is over; it " + goesOn
			f["cutover"] = j.yieldTo
			j.logStep(lvl, "copy.pace", trace.PhSkip, fmt.Sprintf("this copy %s: it was paused at a block boundary (%s). What it wrote is kept; it goes on by itself when that final copy is over, and %s", paused, how, next), f)
			lt.Log(trace.Event{Level: trace.Info, Step: "pass.done", Ph: trace.PhSkip, Msg: "pass " + PausedByManager + " (blocks already copied are kept)", DurMS: int64(p.Seconds * 1000), F: f})
			return
		}
		j.logStep(lvl, "copy.pace", trace.PhSkip, fmt.Sprintf("this copy was paused: %s. The number of copies at once from this host goes back by one; this one waits its turn and %s (%s)", paused, goesOn, how), f)
		lt.Log(trace.Event{Level: trace.Info, Step: "pass.done", Ph: trace.PhSkip, Msg: "pass " + PausedByManager + " (blocks already copied are kept)", DurMS: int64(p.Seconds * 1000), F: f})
		return
	}
	if confirmed {
		if note != "" {
			f["source_said"] = note
		}
		j.logStep(trace.Info, "pass.stop", trace.PhOK, "copy "+ended+" by the operator; the source confirmed and released what it held for the copy (a snapshot, checkpoint or freeze, where it took one)", f)
	} else {
		j.logStep(trace.Warn, "pass.stop", trace.PhOK, fmt.Sprintf("the source did not confirm the stop within %s; the pass is closed on the manager anyway (check the source: its next copy starts once it is free)", m.stopWait), f)
	}
	lt.Log(trace.Event{Level: trace.Info, Step: "pass.done", Ph: trace.PhSkip, Msg: "pass " + ended + " by the operator (blocks already copied are kept)", DurMS: int64(p.Seconds * 1000), F: f})
	if r := j.RecordLost; r != nil && r.Copy && !j.Paused && !p.Final {
		// A person's stop (not a pause, which resume undoes): the copy the
		// manager started by itself to make the record again is over.
		r.Copy = false
		j.logStep(trace.Info, "destination.restarted", trace.PhSkip, "the copy that was to make the new VM's record of its disks again was stopped and is not started again by itself: run a copy before the cutover, or the cutover compares everything first, with the source on", nil)
	}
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

// KnowsGoOn: the reader keeps what a pass that did not end had compared,
// for the job's next pass (pausedGoesOn).
const KnowsGoOn = "go-on"

// readerGoesOn: j's reader knows KnowsGoOn. m.mu held.
func (m *Manager) readerGoesOn(j *Job) bool {
	n := m.Nodes[j.SourceNode]
	return n != nil && contains(n.Knows, KnowsGoOn)
}

// pausedGoesOn says how a copy paused by the manager goes on: goesOn for
// the machine's detail, next for the record.
//
// A copy that compared every block (after the new VM was restarted from
// the boot image and lost its record of what is on its disks, a verify,
// the compare before a cutover, a first copy) keeps nothing of what it
// compared: no record of "compared equal up to here" is kept on either
// side, and the blocks compared so far may have changed on the source since
// (it runs). The lab, release 143: a compare of 60 GiB paused by a pace try
// said "goes on from the blocks already copied" and compared all 60 GiB
// again.
//
// A reader that knows KnowsGoOn keeps what such a pass compared, in its
// memory (transfer.Unfinished): the next pass does not read it again where
// the source provably still holds it (a powered-off VM in the same state,
// or the platform's record of writes names what changed since); elsewhere
// it compares from the first block and its first lines say why. keeps:
// the reader knows it. An older reader compares every block again.
func pausedGoesOn(p *Pass, keeps bool) (goesOn, next string) {
	if p.CompareAll && keeps {
		return "goes on from what it compared where the source has provably not changed since (a powered-off VM in the same state, or the platform's record of writes names what changed); otherwise it compares every block again, and its first lines say which",
			"its next pass goes on from what this one compared where the source has provably not changed since (a powered-off VM in the same state, or the platform's record of writes names what changed: that is read again); where that cannot be proven (a running source without such a record, or its reader was restarted) it compares every block again, and its first lines say which; it sends only what the new VM does not have yet"
	}
	if p.CompareAll {
		return "compares every block again when it goes on (its reader is older than this manager and keeps no record of what a paused compare compared); what is already on the new VM is not sent again",
			"its next pass compares every block again (this one compared everything, and its reader is older than this manager: it keeps no record of what a paused compare compared); it sends only what the new VM does not have yet"
	}
	return "goes on from the blocks already copied",
		"its next pass reads what was written since the last good copy (all of it where the source keeps no record of its writes) and sends only what the new VM does not have yet"
}

// earlierPass: what the order of j's next pass says of its last pass when
// that one ended unfinished after it had compared something
// (Command.Earlier); nil otherwise. m.mu held.
func earlierPass(j *Job) *transfer.EarlierPass {
	n := len(j.Passes)
	if n == 0 {
		return nil
	}
	lp := j.Passes[n-1]
	if lp.OK || lp.Compared <= 0 {
		return nil
	}
	e := &transfer.EarlierPass{At: lp.Start.Add(time.Duration(lp.Seconds * float64(time.Second))).UTC(), How: "broke off"}
	switch {
	case lp.Paused, lp.PersonPaused:
		e.How = "paused"
	case lp.Stopped:
		e.How = "stopped"
	}
	return e
}
