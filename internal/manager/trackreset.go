package manager

// A source platform whose record of writes does not answer.
//
// A site, 2026-12-23 (vCenter 6.0, a running VM): VMware gave change ids and
// refused every question about them with FileFault. Each copy compared the
// whole disk, and so did the final copy of the cutover ordered 90 seconds
// after a full compare, which nobody had been told. The reader now tests the
// record in the copy itself (transfer.ChangeProber), the job keeps the
// answer (TrackingFail), and the forecast, the machine's page and the
// cutover's dialog say it before the cutover. Repairing it changes the
// source VM (changed-block tracking off and on, a snapshot in between) and
// makes the next backup that uses it read the whole disks, so only a person
// orders it: the job action reset-tracking.

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// TrackingFail is Job.TrackingFail.
type TrackingFail struct {
	At   time.Time `json:"at"`
	Pass int       `json:"pass"`
	// Count: copies in a row the platform had no answer for.
	Count int `json:"count"`
	// Dead: the next copy will have no answer either: the platform refused
	// a question about that copy's own point too, or so many copies in a row
	// had none (deadAfter).
	Dead  bool   `json:"dead"`
	Error string `json:"error"`
	// Doubt: the record answers, and is known to leave writes out after what
	// happened to this machine (transfer.RecordDoubt.Kind); Error says what.
	Doubt string `json:"doubt,omitempty"`
}

// trackingDead: every copy of j, the final one too, compares whole disks
// because the platform's record does not answer.
func (j *Job) trackingDead() bool { return j.TrackingFail != nil && j.TrackingFail.Dead }

// deadAfter: after so many copies in a row that had no answer the next one is
// not expected to have one. hcimig's own agent on the machine begins its record
// anew with the copy that found writes missing in it, and one loss there costs a
// mirror set two such copies (the writes that were under way at the first).
func deadAfter(src *Node) int {
	if agentInside(src) {
		return 3
	}
	return 2
}

// noteTracking keeps what a copy that ended well learned of the platform's
// record of writes. m.mu held.
func (m *Manager) noteTracking(j *Job, res *transfer.SendResult) {
	if res.TrackingReset != "" || j.ResetTracking {
		switch res.TrackingReset {
		case "done":
			j.logStep(trace.Info, "source.tracking-reset", trace.PhOK, "VMware's changed-block tracking of the source VM was switched off and on again, as ordered. This copy compared the whole disks; the next one asks the new record", nil)
		case "":
			j.logStep(trace.Warn, "source.tracking-reset", trace.PhFail, "the reader of this source did not say that it reset the change tracking: it may be older than this manager. Update it, then order the reset again", nil)
		default:
			j.logStep(trace.Warn, "source.tracking-reset", trace.PhFail, "the change tracking was not reset: "+res.TrackingReset, nil)
		}
		j.ResetTracking = false
	}
	why, dead, doubt := "", false, ""
	for _, d := range res.Disks {
		if doubt == "" {
			doubt = d.RecordDoubt
		}
		if d.RecordDead != "" {
			dead = true
		}
		if why == "" {
			why = d.RecordUnanswered
		}
		if why == "" {
			why = d.RecordDead
		}
	}
	if doubt != "" && (why == "" || j.NoMemo || m.recordTrust(j).Mode == RecordOff) {
		return // this copy, or every one, goes without the record: what is known of it stands
	}
	if why == "" {
		if j.trackingDead() && j.TrackingFail.Doubt != "" {
			j.logStep(trace.Info, "source.tracking-dead", trace.PhOK, "the platform's record of writes was started anew and is trusted again: the next copy reads only what was written", nil)
		} else if j.trackingDead() {
			j.logStep(trace.Info, "source.tracking-dead", trace.PhOK, "the platform's record of writes answers again: the next copy reads only what was written", nil)
		}
		j.TrackingFail = nil
		return
	}
	n := 1
	if j.TrackingFail != nil && res.TrackingReset != "done" {
		n += j.TrackingFail.Count
	}
	j.TrackingFail = &TrackingFail{At: time.Now().UTC(), Pass: j.PassNo, Count: n, Dead: dead || n >= deadAfter(m.Nodes[j.SourceNode]), Error: why}
	j.TrackingFail.Doubt = doubt
	if j.trackingDead() {
		j.logStep(trace.Warn, "source.tracking-dead", "", trackingDeadWords(j)+trackingResetWords(m.Nodes[j.SourceNode]), trace.F{"error": why, "copies": n})
	}
}

// resetSaid is the reader's word on an ordered reset from a copy that did not
// end well. It is over, and the next copy does not order it once more. (On the
// lab, 2026-12-25, the copy failed after the reset: every later one would have
// switched the tracking off and on again.) m.mu held.
func (m *Manager) resetSaid(j *Job, how string) {
	if !j.ResetTracking {
		return
	}
	j.ResetTracking = false
	if how != "done" {
		j.logStep(trace.Warn, "source.tracking-reset", trace.PhFail, "the change tracking was not reset: "+how, nil)
		return
	}
	// What the last good copy left names the tracking that is gone.
	j.Memo, j.TrackingFail = nil, nil
	j.logStep(trace.Info, "source.tracking-reset", trace.PhOK, "VMware's changed-block tracking of the source VM was switched off and on again, as ordered, and then the copy did not end well. The tracking is not reset once more: the next copy compares the whole disks, those after it ask the new record", nil)
}

// trackingResetWords: what a person can do about it. Only VMware's tracking
// can be reset (orderTrackingReset): nothing for another platform.
func trackingResetWords(src *Node) string {
	if recordKind(src) != "vmware" {
		return ""
	}
	return ". Resetting the tracking (\"Reset change tracking\" on the machine's page, or `hcimig ctl reset-tracking`) may repair it: that changes the source VM's tracking setting while it runs, and the next backup that uses the tracking reads the whole disks once"
}

func trackingDeadWords(j *Job) string {
	if j.TrackingFail.Doubt != "" {
		return "the source platform's record of writes is not trusted (" + j.TrackingFail.Error + "): every copy, and the final copy of a cutover, compares the whole disks until that record is started anew"
	}
	return "the source platform does not answer what was written since a copy (" + j.TrackingFail.Error + "): every copy, and the final copy of a cutover, compares the whole disks"
}

// orderTrackingReset is the job action reset-tracking: a copy that starts
// now, has the tracking started anew first, and compares everything while
// the source keeps running. m.mu held.
func (m *Manager) orderTrackingReset(j *Job) error {
	src := m.Nodes[j.SourceNode]
	switch {
	case j.State == "cutover" || j.State == "done":
		return errors.New("the cutover has started or is over")
	case recordKind(src) != "vmware":
		return errors.New("only the change tracking of a VMware VM that is read through vSphere can be reset")
	case m.Options.NoChangeTracking:
		return errors.New("\"Turn on change tracking (CBT) on VMware and SCP VMs\" is off in Settings: switch it on first")
	case j.NoMemo:
		return errors.New("this source's record was once caught missing writes, so no copy of this machine goes by it: a reset would change nothing")
	case src.Version != "" && versionOlder(src.Version, m.cfg.Version):
		return fmt.Errorf("the reader of this source is older (%s) than the manager (%s) and may not know this order: update it first", src.Version, m.cfg.Version)
	}
	was := j.ResetTracking
	j.ResetTracking = true
	if err := m.orderCopy(j); err != nil {
		j.ResetTracking = was
		return err
	}
	j.logStep(trace.Info, "source.tracking-reset", trace.PhStart, "a person ordered the change tracking of the source VM to be reset: this copy switches it off and on again (the VM keeps running), then compares the whole disks", nil)
	return nil
}
