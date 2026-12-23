package manager

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// A new VM runs the boot image it was started from. When the manager is
// updated afterwards, the VM still runs the older build, and its last step
// at cutover (the adaptation of the copied system, finalize.sh) is the
// older one. reimage restarts such a VM from the manager's current image.
//
// What it costs: the VM's own record of what is on its disks is in its
// memory and goes with the restart, so the next copy compares the disks
// once in full (nothing is copied twice). The manager starts that copy by
// itself when the VM reports in again (see the "destination.restarted"
// step). A VM that no copy has been started for loses nothing: such a VM
// is restarted by the manager without being asked (reimageTick). One whose
// first copy was cut short is not: what it has of that copy would be
// compared again from the start.

// RecordLost is Job.RecordLost: when the new VM lost its record of what is
// on its disks, and whether hcimig restarted it from the boot image
// (reimage) or something else did (its platform, a person).
type RecordLost struct {
	At      time.Time `json:"at"`
	Reimage bool      `json:"reimage,omitempty"`
	// Copy: the manager started a copy by itself to make the record again
	// (receiverRun). A person's pause stops it or takes it out of its line;
	// resume starts it again (the lab, release 144: after pause and resume
	// that copy was gone, and the record still said it was started).
	Copy bool `json:"copy,omitempty"`
}

// owedCopyAgain starts again, after a person's resume, the copy the manager
// had started by itself to make the new VM's record again (RecordLost.Copy)
// when the pause stopped it or took it out of its line. m.mu held.
func (m *Manager) owedCopyAgain(j *Job) {
	r := j.RecordLost
	if r == nil || !r.Copy || j.busy != "" || j.QueuedAt != nil || j.State != "synced" && j.State != "ready" {
		return
	}
	if err := m.startPass(j, false); err != nil {
		j.logStep(trace.Warn, "destination.restarted", trace.PhFail, "the copy that makes the new VM's record of its disks again (it was paused) could not be started again: "+err.Error()+". Run a copy before the cutover, or the cutover compares everything first, with the source on", nil)
		return
	}
	what := "started again"
	if j.QueuedAt != nil {
		what = "back in the line: it waits its turn and then starts by itself"
	}
	j.logStep(trace.Info, "destination.restarted", trace.PhOK, "resumed: the copy that makes the new VM's record of its disks again (the pause stopped it) is "+what, nil)
}

// hadGoodCopy: a copy onto the new VM ended well (not a final one).
func hadGoodCopy(j *Job) bool {
	for _, p := range j.Passes {
		if p.OK && !p.Final {
			return true
		}
	}
	return false
}

// recordLost notes that the new VM's record is gone, keeping an earlier
// note (reimage notes it before the VM reports in again). m.mu held.
func (m *Manager) recordLost(j *Job) {
	if j.RecordLost == nil {
		j.RecordLost = &RecordLost{At: time.Now().UTC()}
	}
}

// recordLostWords: why the new VM has no record, in words ("" when it has
// one).
func recordLostWords(j *Job) string {
	r := j.RecordLost
	if r == nil {
		return ""
	}
	how := "the new VM was restarted"
	if r.Reimage {
		how = "the new VM was restarted from the boot image"
	}
	return how + " at " + r.At.Format("15:04 MST") + " and has no record of what is on its disks since then"
}

// noRecordWhy: why a pass ordered as c goes without the record of the last
// good copy ("" when it has one, or for a first copy). m.mu held.
func (m *Manager) noRecordWhy(j *Job, c *Command) string {
	if c.Last != nil || !hadGoodCopy(j) {
		return ""
	}
	switch {
	case j.RecordLost != nil:
		return recordLostWords(j)
	case j.NoMemo:
		return "this source's report of what changed was once proven wrong, so no copy of this machine goes by it"
	case m.recordTrust(j).Mode == RecordOff:
		return "the source's record of what changed is switched off for this machine"
	case c.ResetTracking:
		return "the source's change tracking is reset before this copy, as ordered: its record starts anew"
	case c.Rehash:
		return "the new VM's disks were read again (a verify)"
	case j.FinalLeftNoRecord && attemptSince(j):
		return attemptNoRecordWords
	}
	return "the last good copy left no record this copy could go by"
}

// receiverOlder reports the build the job's new VM runs when it is older
// than the manager's ("" when it is not, or not known). m.mu held.
func (m *Manager) receiverOlder(j *Job) string {
	n := m.Nodes[j.Receiver]
	if n == nil || n.Version == "" || !versionOlder(n.Version, m.cfg.Version) {
		return ""
	}
	return n.Version
}

// reimage restarts the job's new VM from the current boot image. m.mu held;
// released during the platform calls.
func (m *Manager) reimage(j *Job, why string) error {
	if j.VM == nil {
		return errors.New("this machine has no new VM yet")
	}
	switch j.State {
	case "provisioned", "ready", "synced", "failed":
	default:
		return fmt.Errorf("the new VM cannot be restarted while the job is %s", j.State)
	}
	if j.busy != "" {
		return errors.New("the new VM is busy: " + j.busy)
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	ri, ok := drv.(dest.Reimager)
	if !ok || drv.Manual() {
		return errors.New("hcimig does not operate this destination: restart the VM from the current hcimig ISO on the platform")
	}
	m.traceDriver(drv, j)
	from := m.receiverOlder(j)
	j.reimagedFor = m.cfg.Version
	j.logStep(trace.Info, "provision.reimage", trace.PhStart, fmt.Sprintf("the new VM %q is restarted from the current boot image (%s): it runs build %s, this manager is build %s",
		j.VM.Name, why, orUnknown(from), m.cfg.Version), trace.F{"vmid": j.VM.ID, "from": from, "to": m.cfg.Version})
	rcv := m.Nodes[j.Receiver]
	if err := m.platform(j, "restarting the new VM from the current boot image", func() error { return ri.Reimage(j.VM) }); err != nil {
		j.logStep(trace.Warn, "provision.reimage", trace.PhFail, "the new VM could not be restarted from the current boot image: "+err.Error(), nil)
		return fmt.Errorf("the new VM could not be restarted from the current boot image: %v", err)
	}
	if rcv != nil {
		rcv.switchedOff() // what reported in until now no longer runs
	}
	m.newJobToken(j, "its new VM was restarted from the current boot image")
	if td, ok := drv.(dest.ToolsDropper); ok && td.ReimageDropsTools() && j.VM != nil {
		j.VM.NoTools = true // said on the machine's page before the cutover
	}
	j.logStep(trace.Info, "provision.reimage", trace.PhOK, "the new VM was restarted from the current boot image; it reports in by itself", nil)
	j.GivenUpSwitched = false
	if hadGoodCopy(j) {
		// Its record of what is on its disks went with the restart: a
		// cutover now compares everything first, with the source on.
		j.Memo, j.RecordLost = nil, &RecordLost{At: time.Now().UTC(), Reimage: true}
	}
	m.backReimaged(j)
	if j.State == "failed" && j.Receiver == "" {
		// It never reported in (it could not be started from the image, or
		// it was started and stayed silent): it is waited for again, and
		// taken by itself when it reports in.
		now := time.Now()
		j.State, j.Detail, j.FailedStep, j.ProvisionedAt = "provisioned", "waiting for the new VM to boot and report in", "", &now
		m.save()
		for _, n := range m.Nodes {
			if n.Kind == "receiver" && n.JobID == "" && n.online() && j.Receiver == "" {
				m.matchReceiver(n)
			}
		}
		return nil
	}
	if j.State == "provisioned" {
		now := time.Now()
		j.ProvisionedAt = &now // the wait for its first report starts again
	}
	m.save()
	return nil
}

// reimageTick restarts, without being asked, a new VM that runs an older
// build and that no copy was ever started for: nothing is lost by it. Once
// per job and manager build, one VM per tick. m.mu held.
func (m *Manager) reimageTick() {
	for _, j := range m.Jobs {
		if (j.State != "ready" && j.State != "provisioned") || j.busy != "" || j.VM == nil || j.reimagedFor == m.cfg.Version || j.QueuedAt != nil {
			continue
		}
		rcv := m.Nodes[j.Receiver]
		if len(j.Passes) > 0 || j.PassNo > 0 || rcv == nil || !rcv.online() || m.receiverOlder(j) == "" {
			continue
		}
		drv, err := m.driverFor(j)
		if err != nil || drv.Manual() {
			continue
		}
		if _, ok := drv.(dest.Reimager); !ok {
			continue
		}
		id := j.ID
		j.reimagedFor = m.cfg.Version
		go func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if j := m.Jobs[id]; j != nil {
				j.reimagedFor = ""
				if err := m.reimage(j, "by itself: no copy was started yet, so nothing is lost"); err != nil {
					j.reimagedFor = m.cfg.Version // not again by itself
				}
			}
		}()
		return
	}
}
