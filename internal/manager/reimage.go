package manager

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/dest/scpdest"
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

// RecordLost is Job.RecordLost: when the record the next copy would have gone
// by was lost. It is the new VM's record of what is on its disks, and Reimage
// says whether hcimig restarted it from the boot image or something else did
// (its platform, a person); or it is the source's (Source).
type RecordLost struct {
	At      time.Time `json:"at"`
	Reimage bool      `json:"reimage,omitempty"`
	// Source: it is not the new VM's record of its disks that is gone, but
	// the record of what was written that the agent on the source held in
	// its memory (agentrecord.go).
	Source bool `json:"source,omitempty"`
	// Moved (with Source): the VM is on another Hyper-V host, and the record
	// stayed on the old one (vmmoved.go).
	Moved bool `json:"moved,omitempty"`
	// Stray: a copy that this manager did not order wrote to the new VM
	// (notordered.go).
	Stray bool `json:"stray,omitempty"`
	// Copy: the manager started a copy by itself to make the record again
	// (receiverRun). A person's pause stops it or takes it out of its line;
	// resume starts it again (the lab, release 144: after pause and resume
	// that copy was gone, and the record still said it was started).
	Copy bool `json:"copy,omitempty"`
}

// copyWords: the copy that the manager starts by itself (Copy).
func (r *RecordLost) copyWords() string {
	if r.Stray {
		return "the copy that puts the new VM's disks right"
	}
	return "the copy that makes the new VM's record of its disks again"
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

// recordLostWords: why there is no record the next copy could go by, in
// words ("" when none was lost).
func recordLostWords(j *Job) string {
	r := j.RecordLost
	if r == nil {
		return ""
	}
	if r.Stray {
		return "a copy that this manager did not order wrote to the new VM (seen at " + r.At.Format("15:04 MST") + "; the source was set back to a snapshot with its memory, a copy of it was started, or it had stood still for long)"
	}
	if r.Moved {
		return "the record of what was written since the last copy stayed on the Hyper-V host the VM was on before (it was found on another one at " + r.At.Format("15:04 MST") + ")"
	}
	if r.Source {
		return "the agent on the source has no record any more of what was written since the last copy (since " + r.At.Format("15:04 MST") + ": its program was started anew, or the record was ended there)"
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

// vmOlderText: the final copy of a new VM of the older build v begins. byHand: a person starts
// the VMs of its destination.
func vmOlderText(j *Job, v, mv string, byHand bool) string {
	how := fmt.Sprintf("restart the new VM from the current image before a cutover (hcimig ctl reimage %s; the next copy then compares the disks once in full)", j.Name)
	if byHand {
		how = "start the VM from a new download of its boot image before a cutover (the next copy then compares the disks once in full)"
	}
	return fmt.Sprintf("the new VM still runs the boot image of build %s, this manager is build %s: the older one adapts the copied system. To use the current one, %s", v, mv, how)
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
		return fmt.Errorf("the new VM cannot be restarted now: this machine is %s", stateWords(j.State))
	}
	if j.busy != "" {
		return errBusy(j.busy)
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	ri, ok := drv.(dest.Reimager)
	if !ok || drv.Manual() {
		return errors.New("hcimig does not operate this destination: download its boot image again on the machine's page and start the VM from it on the platform. What was copied stays, and the next copy compares everything once")
	}
	if sd, ok := drv.(*scpdest.Driver); ok && j.Target != nil {
		placed := make([]bool, len(j.Target.Cards))
		for i, c := range j.Target.Cards {
			placed[i] = c.Network != ""
		}
		sd.ForCopies(placed)
	}
	m.traceDriver(drv, j)
	from := m.receiverOlder(j)
	j.reimagedFor, j.CopyNet = m.cfg.Version, copyNetOf(m.Dests[j.Destination])
	text := fmt.Sprintf("the new VM %q is restarted from the current boot image (%s)", j.VM.Name, why)
	if from != "" {
		text += fmt.Sprintf(": it runs build %s, this manager is build %s", from, m.cfg.Version)
	}
	j.logStep(trace.Info, "provision.reimage", trace.PhStart, text, trace.F{"vmid": j.VM.ID, "from": from, "to": m.cfg.Version})
	rcv := m.Nodes[j.Receiver]
	j.VM.OwnDisk = false
	// Whatever address it has afterwards, it is this VM (newvmback.go): on
	// disk first, for a manager that is stopped meanwhile.
	silent, back := m.newVMSilent(j), j.NewVMBack
	j.NewVMBack = &NewVMBack{At: time.Now().UTC()}
	m.durable(j)
	vm, said := ownCopy(j.VM)
	err = m.platform(j, "restarting the new VM from the current boot image", func() error {
		if err := m.cardsBack(j, drv); err != nil {
			return err
		}
		return ri.Reimage(vm)
	})
	if said(); err != nil {
		j.NewVMBack = back
		j.logStep(trace.Warn, "provision.reimage", trace.PhFail, "the new VM could not be restarted from the current boot image: "+err.Error(), nil)
		return fmt.Errorf("the new VM could not be restarted from the current boot image: %w", err)
	}
	j.VMCardsOff = nil
	if m.uuidWay(j) == "switch" {
		j.UUIDLeft = "" // the next cutover gives it the id, or says why not
	}
	if rcv != nil {
		rcv.switchedOff() // what reported in until now no longer runs
	}
	j.NewVMBack = &NewVMBack{At: time.Now().UTC()}
	if silent {
		j.Claimed = nil // most likely this VM; another one is noticed when both report
	}
	m.newJobToken(j, "its new VM was restarted from the current boot image")
	if td, ok := drv.(dest.ToolsDropper); ok && td.ReimageDropsTools() && j.VM != nil {
		m.toolsLost(j)
	}
	j.logStep(trace.Info, "provision.reimage", trace.PhOK, "the new VM was restarted from the current boot image; it reports in by itself", nil)
	j.GivenUpSwitched, j.ImageAgain, j.ImageTries = false, nil, 0
	if hadGoodCopy(j) {
		// Its record of what is on its disks went with the restart: a
		// cutover now compares everything first, with the source on.
		if j.Memo = nil; j.strayWrote() == nil {
			j.RecordLost = &RecordLost{At: time.Now().UTC(), Reimage: true}
		}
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
