package manager

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// A new VM that must not come up beside its source.
//
// A platform may still carry out a start that it did not answer for
// (dest.StartTaker). Where hcimig starts the source again, the new VM is ordered
// off before that (newVMOff). A platform that is out of order leaves two more
// ways: somebody starts the source while the cutover waits for a person
// (startBackTick), and the restart of the new VM from the boot image fails after
// the cutover was given up, so that its own disk still comes first
// (imageAgainTick). Neither powers off a new VM that runs by then: a person may have
// started it on the platform, and people may work on it.

// startBackTick orders the new VM off whose start the platform did not answer for,
// and whose source was started, or connected again, outside hcimig meanwhile
// (srcSeenOn): it is not started from that copy any more. Asked until the platform
// has taken the order, or says that the new VM runs already. m.mu held.
func (m *Manager) startBackTick() {
	due := func(j *Job) bool {
		return cutoverHeld(j) && j.StartRefused != "" && j.SrcStarted != nil && !j.StartBack && j.busy == "" && !j.startAsking
	}
	for _, j := range m.Jobs {
		if !due(j) || time.Since(j.startAskedAt) < startLookEvery {
			continue
		}
		id := j.ID
		go func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			j := m.Jobs[id]
			if j == nil || !due(j) {
				return
			}
			runs := false
			drv, err := m.driverFor(j)
			if err == nil {
				runs, err = m.newVMRuns(j, drv)
			}
			if err == nil && !runs {
				err = m.newVMOff(j, drv)
			}
			j.startAskedAt = time.Now()
			if err != nil {
				if why := err.Error(); why != j.startWhy {
					j.startWhy = why
					j.logStep(trace.Warn, "power.dest-off", trace.PhFail, "the source runs again, and the platform may still start the new VM from the order it did not answer for: "+why+". It is asked again until it takes the order. Look on the platform: the new VM is to stay off", nil)
					m.save()
				}
				return
			}
			j.StartBack = true
			if runs {
				j.Detail = bothRun
				j.logStep(trace.Warn, "power.dest-off", trace.PhSkip, bothRun, nil)
			} else {
				j.logStep(trace.Info, "power.dest-off", trace.PhOK, "the source runs again, and the platform might still have started the new VM from the order it did not answer for: the new VM was ordered off", nil)
			}
			m.save()
		}()
	}
}

const bothRun = "the new VM runs, and so does its source: the platform started the new VM after all. hcimig powers neither off, because people may work on either. To keep the new VM, shut the source down, then start the new VM here (hcimig finds that it runs). To keep the source, give this cutover up, then choose Go back, which powers the new VM off"

// newVMUsed: why j's new VM, which a given-up cutover left on its own disk, is not
// restarted by hcimig itself now (nil: it can be). One that runs may have
// been started on the platform by a person. The hcimig image reports here when it is
// what runs, and one that hcimig started with its network cards disconnected serves
// nobody. m.mu held; released for the platform.
func (m *Manager) newVMUsed(j *Job) error {
	if rcv := m.Nodes[j.Receiver]; j.VM == nil || j.VMCardsOff != nil || rcv != nil && rcv.online() {
		return nil
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	pr, ok := drv.(dest.PowerReporter)
	if !ok {
		return nil
	}
	runs := false
	if err := m.platform(j, "asking whether the new VM runs", func() error {
		s, err := pr.Power(j.VM)
		runs = vmRuns(s)
		return err
	}); err != nil {
		return fmt.Errorf("the platform does not say whether it runs: %w", err)
	}
	if runs {
		return errors.New("the platform says that it runs, and not from the hcimig image: somebody may work on it, and a restart would power it off. If nobody does, power it off there, because its source may run with the same address")
	}
	return nil
}

// imageAgain: the pauses before the restart from the image is tried again after a
// given-up cutover; the last one goes on until imageTries.
var imageAgain = append(append([]time.Duration{}, defaultRetryBackoff...), 30*time.Minute, time.Hour)

const imageTries = 30 // a day

// givenUpImage restarts the new VM of a given-up cutover from the boot image, unless
// somebody uses it by now, and sees to it that this is tried again where it fails.
// step, f: the record's step and fields for that line. m.mu held; released
// during the platform calls.
func (m *Manager) givenUpImage(j *Job, why, step string, f trace.F) {
	err := m.newVMUsed(j)
	if err == nil {
		err = m.reimage(j, why)
	}
	if err == nil {
		m.save()
		return
	}
	next := restartFirst
	if j.ImageAgain = nil; m.imageCanAgain(j, err) {
		n := j.ImageTries
		if n >= len(imageAgain) {
			n = len(imageAgain) - 1
		}
		at := time.Now().Add(imageAgain[n]).UTC()
		j.ImageAgain, j.ImageTries = &at, j.ImageTries+1
		next = fmt.Sprintf("hcimig tries that again at %s. Before it has worked no copy reaches the new VM. %s", clockAt(at), restartFirst)
	}
	j.logStep(trace.Warn, step, trace.PhFail, "the new VM could not be restarted from the hcimig image ("+err.Error()+"): it stays switched to its own disk, and hcimig does not start it. "+next, f)
	m.save()
}

// imageCanAgain: a restart from the image that failed with err may work later
// without a person. m.mu held.
func (m *Manager) imageCanAgain(j *Job, err error) bool {
	if j.ImageTries >= imageTries || errors.Is(err, dest.ErrVMGone) || signInRefused(err) {
		return false
	}
	drv, derr := m.driverFor(j)
	if derr != nil {
		return false
	}
	_, can := drv.(dest.Reimager)
	return can && !drv.Manual()
}

// imageAgainTick is that try, and the first one where a source's poll ended the
// cutover (servicesRun); one new VM per round. m.mu held.
func (m *Manager) imageAgainTick() {
	for _, j := range m.Jobs {
		if j.ImageAgain == nil {
			continue
		}
		if !j.GivenUpSwitched || j.State != "failed" || j.VM == nil {
			j.ImageAgain, j.ImageTries = nil, 0 // the machine went on another way
			continue
		}
		if j.busy != "" || j.Paused || time.Now().Before(*j.ImageAgain) {
			continue
		}
		id := j.ID
		go func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if j := m.Jobs[id]; j != nil && j.ImageAgain != nil && j.GivenUpSwitched && j.State == "failed" && j.busy == "" {
				m.givenUpImage(j, "its cutover did not happen", "cutover.held", nil)
			}
		}()
		return
	}
}
