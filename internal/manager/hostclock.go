package manager

// The clock of a source VM's host, asked about before the first copy.
//
// VMware Tools can set the clock of a running VM to its ESXi host's time when
// a snapshot is taken and again when it is removed, and every copy of a running
// VM does both (vmware/hostclock.go). So the reader compares that clock with
// its own before the first copy does anything (Command.AskClock). When they are
// apart, the copy ends there (Report.HostClock) and waits for a person: Copy
// again looks again, accept-clock lets it go on as it is. The word is for the
// machine: after it, and after the first good copy, the reader has a line for
// each copy's record and holds nothing.

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/trace"
)

// stepClock: the step at which a first copy waits for a person because of it.
const stepClock = "source.clock"

// HostClock is what the clock of a VM's host said, and what the reader's own
// said at the same moment.
type HostClock struct {
	Host     string    `json:"host"`
	HostTime time.Time `json:"host_time"`
	OurTime  time.Time `json:"our_time"`
	// AcceptedAt, AcceptedBy: a person's word to copy all the same.
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	AcceptedBy string     `json:"accepted_by,omitempty"`
}

func (h *HostClock) accepted() bool { return h != nil && h.AcceptedAt != nil }

// asksClock: the reader of j's next copy, which is not a final one, asks
// before it has a snapshot taken under a wrong clock. m.mu held.
func asksClock(j *Job, src *Node) bool {
	return recordKind(src) == "vmware" && !hadGoodCopy(j) && !j.HostClock.accepted()
}

// clockWaits: j's first copy waits for a person's word on that clock.
func clockWaits(j *Job) bool {
	return j.State == "failed" && j.FailedStep == stepClock && j.HostClock != nil && !j.HostClock.accepted()
}

// hostClockSaid takes the reader's word that a copy did not begin for it, and
// names the step also when the reader's own record of it was lost. m.mu held.
func (m *Manager) hostClockSaid(j *Job, r *Report) {
	if r.HostClock == nil || r.Error == "" {
		return
	}
	j.HostClock = &HostClock{Host: r.HostClock.Host, HostTime: r.HostClock.HostTime, OurTime: r.HostClock.OurTime}
	j.FailedStep = stepClock
}

// acceptClock is the job action accept-clock: a person has seen the two times,
// and the copy starts. Who it was is added by the route (noteCutoverBy). m.mu
// held.
func (m *Manager) acceptClock(j *Job) error {
	if !clockWaits(j) {
		return errors.New("this machine's first copy does not wait for a word on the clock of its host")
	}
	h, now := j.HostClock, time.Now().UTC()
	h.AcceptedAt = &now
	if err := m.startPass(j, false); err != nil {
		h.AcceptedAt = nil
		return err
	}
	j.Paused = false
	off, way := h.HostTime.Sub(h.OurTime), "ahead of"
	if off < 0 {
		off, way = -off, "behind"
	}
	j.logStep(trace.Warn, stepClock, trace.PhOK, fmt.Sprintf("a person chose to copy although the clock of the VM's host %s is %s %s the reader's: VMware Tools can set the clock of the VM to its host's time when the snapshot is taken and again when it is removed", h.Host, roundMin(off), way),
		trace.F{"host": h.Host, "host_time": h.HostTime, "our_time": h.OurTime})
	return nil
}
