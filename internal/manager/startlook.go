package manager

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// A new VM whose start was ordered right before the manager stopped.
//
// The end of a cutover is one order to the platform ("start the new VM")
// and then the note that it is done. A manager that was stopped between the
// two (a crash, a power cut, an update) found the cutover unfinished when
// it came back, called it failed, and started a source again that had been
// shut down before the final copy, beside the new VM that ran
// (2026-12-22). Now the order is on disk before it is given
// (Job.StartOrdered), and a manager that finds one asks the platform first:
// a new VM that runs ends the cutover well; one that is off was not
// started, and what was done to the source is taken back (giveUpStart), or
// the cutover waits for a person: it did before, or hcimig cannot put the
// source back, or an application group goes on with it (backByItself). Until
// the platform has answered nothing is done to either machine.

var (
	// startLookEvery: how often the platform is asked until it answers.
	startLookEvery = 20 * time.Second
	// startTakes: how long after the order to start it a new VM that is off
	// may still be on its way up: the platform may only be at it. As long as
	// the destinations themselves wait for a VM they started.
	startTakes = 3 * time.Minute
	// startAgain: the pauses before a platform that refused the start of a
	// new VM, or did not answer, is asked again: the source is off by then.
	startAgain = []time.Duration{5 * time.Second, 20 * time.Second, 40 * time.Second}
	// giveUpAgain: how long a person's "give up" that could not ask the
	// platform makes the next one their word that they looked (refusedRuns).
	giveUpAgain = 10 * time.Minute
)

// orderStart puts the order to start j's new VM on disk before it is given.
// It waits a while for a disk that cannot be written to; an error: the new VM
// is not to be started. Called without m.mu, inside the platform call.
func (m *Manager) orderStart(j *Job) error {
	m.mu.Lock()
	if err := m.servicesLast(j); err != nil {
		m.mu.Unlock()
		return err
	}
	now := time.Now().UTC()
	j.StartOrdered = &now
	m.save()
	gen, cardsOff := m.gen, j.VMCardsOff != nil
	m.mu.Unlock()
	if err := m.startOnDisk(gen); err != nil {
		return fmt.Errorf("%w: the new VM is not started, because a manager that is started again now would not know that it runs", err)
	}
	if !cardsOff { // (with its cards disconnected nobody hears it: looked at before they are connected, connectNew)
		m.strangerLook(j, false)
	}
	return nil
}

// vmRuns reads the platform's word on a VM's power (dest.PowerReporter); HCI
// says "running/<what>" of one it is busy with.
func vmRuns(s string) bool { return s == "running" || strings.HasPrefix(s, "running/") }

// startUnknown: the manager came back and does not know whether j's new VM
// runs.
func startUnknown(j *Job) bool { return j.StartOrdered != nil && j.State == "failed" }

// startNew gives the order to start j's new VM at the end of its cutover, and
// gives it again when the platform refused it (dest.Starter: nothing to do for
// one that runs), unless its source is at work again by then, or stop says no: one
// order can take minutes. Called without m.mu, inside the platform call.
func (m *Manager) startNew(j *Job, st dest.Starter, stop func() bool) error {
	if err := m.orderStart(j); err != nil {
		return err
	}
	for _, d := range startAgain {
		err := st.Start(j.VM)
		if err == nil || errors.Is(err, dest.ErrVMGone) || signInRefused(err) || m.closedNow() {
			return err
		}
		m.locked(func() {
			j.logStep(trace.Warn, "power.dest-on", "", "the platform did not start the new VM ("+clip(trace.Redact(err.Error()), 300)+"): it is asked again in "+d.String(), nil)
		})
		time.Sleep(d)
		if stop() || m.srcCameBack(j) {
			return err
		}
	}
	return st.Start(j.VM)
}

// startRefused: j's cutover stopped at its very last step: the source is as
// the cutover left it, and the platform did not start the new VM. It waits
// for a person, who has the new VM started or gives the cutover up
// (cutoverHeld). m.mu held.
func (m *Manager) startRefused(j *Job, err error) {
	var ran servicesRanError
	if errors.As(err, &ran) && j.CutSrc == "" {
		m.servicesFailed(j, ran.Error()) // not the platform's doing
		return
	}
	j.State, j.StartRefused, j.StartBack = "failed", clip(trace.Redact(err.Error()), 500), false
	if ran != "" {
		// Its source was told to go off before that was known: neither machine
		// may be at work now, and a person says which one is to be.
		state := sentenceStart(m.heldSrcState(j))
		j.Detail = ran.Error() + ". " + state
		j.addLog(state)
		j.failStep("source.services")
		return
	}
	next := "Start it here once more; if it runs by then, hcimig finds that out. " + sentenceStart(m.heldSrcState(j))
	if j.SrcStarted != nil {
		next = sentenceStart(m.heldSrcState(j)) + ". " + ranNext(j, m.Nodes[j.SourceNode])
	}
	j.Detail = "the new VM is ready but could not be started: " + err.Error() + ". " + next
	j.addLog(j.Detail)
	j.failStep("power.dest-on")
}

// newVMRuns asks the platform whether j's new VM, switched to its own disk,
// runs; false for one that cannot be asked. m.mu held; released for the
// platform.
func (m *Manager) newVMRuns(j *Job, drv dest.Driver) (runs bool, err error) {
	pr, ok := drv.(dest.PowerReporter)
	if !ok || j.VM == nil || !j.VM.OwnDisk {
		return false, nil
	}
	err = m.platform(j, "asking whether the new VM runs", func() error {
		s, err := pr.Power(j.VM)
		runs = vmRuns(s)
		return err
	})
	return runs, err
}

// newVMOff orders j's new VM off before its source is started again: the platform
// may still carry out a start it did not answer for, and shows the VM as off until
// then. Also after a restart from the image that failed (VM.OwnDisk is false then):
// what the VM would start from is not known. m.mu held; released for the platform.
func (m *Manager) newVMOff(j *Job, drv dest.Driver) error {
	if j.VM == nil {
		return nil
	}
	off := func() error { return nil }
	switch d := drv.(type) {
	case dest.StartTaker:
		off = func() error { return d.TakeStartBack(j.VM) }
	case dest.Stopper:
		off = func() error { return d.Stop(j.VM) }
	}
	if err := m.platform(j, "making sure that the new VM stays off", off); err != nil {
		return fmt.Errorf("the platform did not take the order that the new VM stays off: %w", err)
	}
	return nil
}

// refusedRuns: a person gives up a cutover whose new VM the platform did not
// start (startRefused), removes such a machine, or wants its new VM restarted
// from the image. It may have taken the order all the same and only its
// answer was lost: given up then, the source would be started beside the new
// VM. So the platform is asked first, and a new VM that runs ends the cutover;
// one that is off is ordered off, because its start may still be to come.
// A platform that does not answer keeps nobody waiting: given up once more
// within giveUpAgain, a person has looked there. m.mu held; released for the
// platform.
func (m *Manager) refusedRuns(j *Job) error {
	if j.StartRefused == "" {
		if runs, _ := m.startedThere(j); !runs {
			return nil // also when the platform does not answer: this changes nothing
		}
		keep := "start it here"
		if handOverOpen(j) {
			keep = "choose Start outside the tenant"
		}
		return errors.New("nothing was given up: the new VM runs. Somebody started it on the platform, not hcimig, and giving up would power it off and start the source. To keep the new VM, " +
			keep + " (hcimig finds that it runs). To return to the source, power the new VM off on the platform, then ask for this once more")
	}
	runs := false
	drv, err := m.driverFor(j)
	if err == nil {
		runs, err = m.newVMRuns(j, drv)
	}
	if err == nil && !runs {
		err = m.newVMOff(j, drv)
	}
	switch {
	case runs:
		j.logStep(trace.Info, "power.dest-on", trace.PhOK, "the cutover was to be given up, and the platform says that the new VM runs, from its own disk: the cutover is complete, and the source stays as the cutover left it", trace.F{"vmid": j.VM.ID})
		m.cutoverDone(j, drv, true)
		m.save()
		return errors.New("nothing was given up: the platform started the new VM after all, so the cutover is complete. The source stays as the cutover left it. To return to the source, choose Go back on the machine's page")
	case err != nil && time.Since(j.giveUpAsked) > giveUpAgain:
		j.giveUpAsked = time.Now()
		return fmt.Errorf("nothing was given up: hcimig could not make sure that the new VM of %s is off (%w), and the source must not run beside it. Look on the platform; if the new VM is off, ask for this once more", j.Name, err)
	}
	return nil
}

// startedThere: whether j's new VM, switched to its own disk, runs although hcimig has
// not started it, or only with its network cards disconnected: its cutover waits for a
// hook, a source that is not known to be off, its hand-over to SCP or its application
// group. Somebody started it on the platform then, and people may work on it: given up,
// it would be powered off, and its source started. An error: the platform does not say.
// m.mu held; released for the platform.
func (m *Manager) startedThere(j *Job) (bool, error) {
	waits := cutoverHeld(j) && m.switchedBeforeHold(j) || handOverOpen(j) || j.GroupWait != nil && j.GroupWait.Switched
	if !waits || j.VMCardsOff != nil {
		return false, nil
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return false, err
	}
	return m.newVMRuns(j, drv)
}

// giveUpStart ends a cutover whose new VM was to be started and is off (lead:
// who says so): the source, which this cutover took off, is put back, and the
// new VM is restarted from the image, as for a cutover that waited for a
// person and is given up. m.mu held.
func (m *Manager) giveUpStart(j *Job, lvl, step, ph, lead string) {
	usual := m.srcNotTaken(j)
	j.StartOrdered = nil
	heldGivenUp(j)
	j.Detail = lead + ". " + m.heldSourceBack(j, usual) + ". " + givenUpVM
	j.logStep(lvl, step, ph, j.Detail, nil)
	m.givenUpReimage(j, "its cutover was given up after the new VM was switched to its own disk", "cutover.held", nil)
	m.save()
}

// backByItself: j's source is off, or off the network, for this cutover, and
// comes back without a person when it is given up: its platform does it on the
// order of its reader. Not so a machine that shut itself down: given up, both
// would be off, and the final copy worth nothing. And not while an application
// group is cut over: the machines that it started count on this one. m.mu held.
func (m *Manager) backByItself(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	took := j.SrcOffFirst || j.SrcNetOffFirst || j.CutSrc == "off" || j.CutSrc == "net-off"
	return took && src != nil && !agentInside(src) && !m.groupKeepsSourceOff(j)
}

const startUnknownText = "the manager stopped while the new VM was being started: the platform is asked whether it runs. Nothing is done to the source and nothing is started before it answers"

// startLookTick asks the platforms about such new VMs. m.mu held.
func (m *Manager) startLookTick() {
	for _, j := range m.Jobs {
		if !startUnknown(j) || j.busy != "" || j.startAsking || time.Since(j.startAskedAt) < startLookEvery {
			continue
		}
		j.startAskedAt = time.Now()
		drv, err := m.driverFor(j)
		pr, can := drv.(dest.PowerReporter)
		if err != nil || !can || j.VM == nil {
			why := "hcimig cannot ask this destination"
			if err != nil {
				why = err.Error()
			}
			m.startNotSaid(j, why)
			continue
		}
		j.startAsking = true
		vm, id, order := *j.VM, j.ID, *j.StartOrdered
		go func() {
			s, err := pr.Power(&vm)
			m.mu.Lock()
			defer m.mu.Unlock()
			j := m.Jobs[id]
			if j == nil {
				return
			}
			j.startAsking = false
			if !startUnknown(j) || !j.StartOrdered.Equal(order) || j.busy != "" {
				return
			}
			runs := vmRuns(s)
			switch {
			case err != nil:
				m.startNotSaid(j, err.Error())
			case j.VMCardsOff != nil && heldForSource(j) && (runs || s == "stopped"):
				// Its start with its network cards disconnected (or their
				// connection) was under way: the cutover waits for its
				// source as before, and both can be asked for again.
				j.StartOrdered = nil
				j.VMCardsOff.Runs = runs
				j.Detail = m.heldDetail(j)
				j.logStep(trace.Info, "power.dest-on", trace.PhSkip, "the manager stopped while the new VM was being started with its network cards disconnected, and the platform says it is "+s+". The cutover keeps waiting for its source", trace.F{"vmid": vm.ID})
				m.save()
			case runs:
				j.StartOrdered = nil
				j.SourceHold, j.HookHold = nil, nil
				j.logStep(trace.Info, "power.dest-on", trace.PhOK, "the platform says that the new VM runs: its start was taken before the manager stopped. The cutover is complete, and the source stays as the cutover left it", trace.F{"vmid": vm.ID})
				m.cutoverDone(j, drv, true)
				m.save()
			case s == "stopped" && time.Since(order) < startTakes:
				m.startNotSaid(j, "the platform says that it is off, and may still be starting it: this is believed at "+clockAt(order.Add(startTakes)))
			case s == "stopped" && cutoverHeld(j):
				// A person, or the word on its source, had let it start: it
				// waits as before, and its line says so again.
				j.StartOrdered = nil
				j.logStep(trace.Warn, "power.dest-on", trace.PhFail, "the manager stopped while the new VM that waited was being started, and the platform says it is off: it was not started. The cutover waits as before", trace.F{"vmid": vm.ID})
				switch {
				case heldForSource(j), j.SourceHold != nil && j.SourceHold.Why == holdServices:
					j.Detail = m.heldDetail(j)
				case j.HookHold != nil:
					m.hookHeldState(j)
				case j.StartRefused != "":
					m.startRefused(j, errors.New("the manager stopped meanwhile, and the platform says that it is off"))
				}
				m.save()
			case s == "stopped" && !m.backByItself(j):
				j.StartOrdered = nil
				m.startRefused(j, errors.New("the manager stopped while it was being started, and the platform says that it is off"))
				m.save()
			case s == "stopped":
				if err := m.newVMOff(j, drv); err != nil {
					m.startNotSaid(j, err.Error())
					return
				}
				m.giveUpStart(j, trace.Warn, "power.dest-on", trace.PhFail, "the manager stopped while the new VM was being started, and the platform says it is off: it was not started")
			default:
				m.startNotSaid(j, fmt.Sprintf("the platform says the new VM is %q", s))
			}
		}()
	}
}

// startNotSaid: it is not known yet whether the new VM runs; said when the
// reason changes. m.mu held.
func (m *Manager) startNotSaid(j *Job, why string) {
	if j.startWhy == why {
		return
	}
	j.startWhy = why
	j.Detail = startUnknownText + " (" + clip(trace.Redact(why), 300) + "). Look on the platform: if the new VM is off there, give this cutover up, and the source is put back"
	j.logStep(trace.Warn, "power.dest-on", trace.PhSkip, j.Detail, nil)
	m.save()
}
