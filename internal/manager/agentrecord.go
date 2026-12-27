package manager

// The record of what was written that an agent holds in its memory.
//
// An agent inside its machine (Windows: an ETW session; Linux: a tracing
// instance) knows what was written since the last copy only as long as its
// program runs without a break. Any new start of it, a restart of the
// machine, or another program that ends the session, and the next copy reads
// and compares every disk. The copy itself always knew that: its tokens
// name the session, and one of another session is refused. The manager did
// not: the forecast went on promising a cutover of minutes, the compare was
// not started ahead of a planned cutover, and the final copy of a large file
// server read for days with its source waiting for it.
//
// So the agent says with its enrolment and its polls which session it has,
// and the manager compares it with the one the last good copy left. When
// it is another one, or none, the job notes that the record is lost
// (Job.RecordLost): the forecast, the dialogs, the start of planned cutovers
// and a cutover asked for now go by it, as after a restart of the new VM.
// An agent from before this says nothing: a new enrolment of it is a new
// start of its program.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// memoSession: the session of the record the last good copy left, from its
// tokens ("" when it left none that lives in an agent's memory).
func memoSession(mm *transfer.PassMemo) string {
	if mm == nil {
		return ""
	}
	for _, c := range mm.Changes {
		if i := strings.Index(c, "|sess="); i >= 0 {
			id := c[i+len("|sess="):]
			for k, r := range id {
				if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
					return id[:k]
				}
			}
			return id
		}
	}
	return ""
}

// recordInAgent: the machine whose next copy goes by the record n's program
// holds in its memory; nil: none does. m.mu held.
func (m *Manager) recordInAgent(n *Node) *Job {
	j := m.Jobs[n.JobID]
	if j == nil || j.SourceNode != n.ID || j.State == "done" || j.NoMemo || j.RecordLost != nil || memoSession(j.Memo) == "" || m.recordTrust(j).Mode == RecordOff {
		return nil
	}
	return j
}

// recordSaid takes the session an agent named with a poll. A poll that was
// sent before the copy began that started the session can be heard after it:
// one word is not taken, the same one twice in a row is. m.mu held.
func (m *Manager) recordSaid(n *Node, sess *string) {
	if sess == nil {
		return
	}
	if n.record == nil || *n.record != *sess {
		n.record, n.recordHeard = sess, 0
	}
	if n.recordHeard < 2 {
		if n.recordHeard++; n.recordHeard == 2 {
			m.recordNow(n, *sess)
		}
	}
	m.oldRecord(n)
}

// CmdRecordOff: the agent of a Linux with a kernel before 3.10 is to end its record
// of what is written there.
const CmdRecordOff = "record-off"

// oldRecordOn: n is a Linux with a kernel before 3.10 (platform.LinuxOld), and its agent
// may record what is written there: for its migration, unless that is switched off.
// m.mu held.
func (m *Manager) oldRecordOn(n *Node) bool {
	if recordKind(n) != platform.LinuxOld {
		return false
	}
	j := m.Jobs[n.JobID]
	return j != nil && j.SourceNode == n.ID && j.State != "done" && m.recordTrust(j).Mode != RecordOff
}

// oldRecord brings such a machine in line with that setting: what its agent records, and
// what is known beforehand of its final copy (onemoment.go). Looked at after each copy,
// with each poll and when a mode is chosen, but not during a copy: that goes by the
// record to its end. m.mu held.
func (m *Manager) oldRecord(n *Node) {
	if recordKind(n) != platform.LinuxOld {
		return
	}
	j, on := m.Jobs[n.JobID], m.oldRecordOn(n)
	if j != nil && (j.State == "syncing" || j.State == "cutover") {
		return
	}
	if j != nil && j.SourceNode == n.ID && j.State != "done" {
		switch note := j.OneMoment; {
		case on && note != nil && note.Off:
			if j.OneMoment = nil; memoReads(j.Memo) == "all" {
				j.NoRecord = 1 // a cutover asked for now makes that copy first (norecord.go)
			}
			j.logStep(trace.Info, "source.moment", trace.PhOK, "what is written on this machine is recorded from its next copy on: from then on its final copy can be of one point in time", nil)
			m.save()
		case !on && len(j.SrcDisks) > 0 && (note == nil || len(note.Disks) == 0):
			said := &SourceMoment{}
			for _, d := range j.SrcDisks {
				said.Unrecorded = append(said.Unrecorded, d.Name)
			}
			m.noteMoment(j, said)
			m.save()
		}
	}
	if !on && n.record != nil && *n.record != "" && n.runs != nil && n.runs.Job == "" && !n.ordered(CmdRecordOff) {
		m.enqueue(n, Command{Cmd: CmdRecordOff})
	}
}

// recordModeSet: a mode was chosen that may be the one of n's machine. m.mu held.
func (m *Manager) recordModeSet(n *Node) {
	m.oldRecord(n)
	if n.recordHeard == 2 {
		m.recordNow(n, *n.record) // nobody compared it while the mode was off
	}
}

// recordNow: n's program holds the record of session sess now ("": none).
// m.mu held.
func (m *Manager) recordNow(n *Node, sess string) {
	j := m.recordInAgent(n)
	if j == nil || memoSession(j.Memo) == sess || n.Machine != nil && n.Machine.BootImage {
		return
	}
	m.recordGone(j, n, false)
}

// recordGone notes that the record of what was written on j's source n since
// the last good copy is gone; moved: it stayed on the Hyper-V host the VM was
// on before (vmmoved.go). m.mu held.
func (m *Manager) recordGone(j *Job, n *Node, moved bool) {
	j.Memo, j.RecordLost = nil, &RecordLost{At: time.Now().UTC(), Source: true, Moved: moved}
	dur := m.compareNow(j)
	msg := recordLostWords(j) + ". The next copy reads and compares every disk once (about " + roundMin(dur) + "; what is on the new VM already is not sent again). A cutover asked for before it makes that copy first, while the source keeps running"
	lvl := trace.Info
	if plan := m.plannedAt(j); plan != nil {
		if end := time.Now().Add(dur); dur > 0 && end.After(*plan) {
			// The one case for a person: nothing hcimig does makes it in time.
			lvl = trace.Warn
			msg += fmt.Sprintf(". The cutover planned for %s will not start in time: that copy starts now and ends at about %s. Plan the cutover for later", plan.Format("2006-01-02 15:04 MST"), end.Format("2006-01-02 15:04 MST"))
		} else {
			msg += ". For the cutover planned for " + plan.Format("2006-01-02 15:04 MST") + " it is started ahead by itself"
		}
	}
	j.logStep(lvl, "source.record-lost", trace.PhOK, msg, trace.F{"source": n.Name, "expected_s": int64(dur.Seconds())})
	m.cmpStarts = nil
	m.save()
}
