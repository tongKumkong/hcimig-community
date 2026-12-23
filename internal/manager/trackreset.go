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
	// a question about that copy's own point too, or two copies in a row.
	Dead  bool   `json:"dead"`
	Error string `json:"error"`
}

// trackingDead: every copy of j, the final one too, compares whole disks
// because the platform's record does not answer.
func (j *Job) trackingDead() bool { return j.TrackingFail != nil && j.TrackingFail.Dead }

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
	why, dead := "", false
	for _, d := range res.Disks {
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
	if why == "" {
		if j.trackingDead() {
			j.logStep(trace.Info, "source.tracking-dead", trace.PhOK, "the platform's record of writes answers again: the next copy reads only what was written", nil)
		}
		j.TrackingFail = nil
		return
	}
	n := 1
	if j.TrackingFail != nil && res.TrackingReset != "done" {
		n += j.TrackingFail.Count
	}
	j.TrackingFail = &TrackingFail{At: time.Now().UTC(), Pass: j.PassNo, Count: n, Dead: dead || n >= 2, Error: why}
	if j.trackingDead() {
		j.logStep(trace.Warn, "source.tracking-dead", "", trackingDeadWords(j)+". "+trackingResetWords, trace.F{"error": why, "copies": n})
	}
}

const trackingResetWords = "Resetting the tracking (\"Reset change tracking\" on the machine's page, or `hcimig ctl reset-tracking`) may repair it: that changes the source VM's tracking setting while it runs, and the next backup that uses the tracking reads the whole disks once"

func trackingDeadWords(j *Job) string {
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
		return errors.New("\"Let VMware record which disk areas change\" is off in Settings: switch it on first")
	case j.NoMemo:
		return errors.New("this source's record was once caught missing writes, so no copy of this machine goes by it: a reset would change nothing")
	case src.Version != "" && versionOlder(src.Version, m.cfg.Version):
		return fmt.Errorf("the reader of this source is older (%s) than the manager (%s) and may not know this order: update it first", src.Version, m.cfg.Version)
	}
	was := j.ResetTracking
	j.ResetTracking = true
	if err := m.startPass(j, false); err != nil {
		j.ResetTracking = was
		return err
	}
	j.logStep(trace.Info, "source.tracking-reset", trace.PhStart, "a person ordered the change tracking of the source VM to be reset: this copy switches it off and on again (the VM keeps running), then compares the whole disks", nil)
	return nil
}
