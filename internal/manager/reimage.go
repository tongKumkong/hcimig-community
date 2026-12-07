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
	if td, ok := drv.(dest.ToolsDropper); ok && td.ReimageDropsTools() && j.VM != nil {
		j.VM.NoTools = true // said on the machine's page before the cutover
	}
	j.logStep(trace.Info, "provision.reimage", trace.PhOK, "the new VM was restarted from the current boot image; it reports in by itself", nil)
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
