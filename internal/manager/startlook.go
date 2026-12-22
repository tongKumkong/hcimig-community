package manager

import (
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
// started, and what was done to the source is taken back as before. Until
// the platform has answered nothing is done to either machine.

// startLookEvery: how often the platform is asked until it answers.
var startLookEvery = 20 * time.Second

// orderStart puts the order to start j's new VM on disk before it is given.
// Called without m.mu, inside the platform call.
func (m *Manager) orderStart(j *Job) {
	m.mu.Lock()
	now := time.Now().UTC()
	j.StartOrdered = &now
	m.save()
	gen := m.gen
	m.mu.Unlock()
	m.flushWait(gen)
}

// startUnknown: the manager came back and does not know whether j's new VM
// runs.
func startUnknown(j *Job) bool { return j.StartOrdered != nil && j.State == "failed" }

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
			switch {
			case err != nil:
				m.startNotSaid(j, err.Error())
			case s == "running" || strings.HasPrefix(s, "running/"):
				j.StartOrdered = nil
				j.SourceHold, j.HookHold = nil, nil
				j.logStep(trace.Info, "power.dest-on", trace.PhOK, "the platform says that the new VM runs: its start was taken before the manager stopped. The cutover is complete, and the source stays as the cutover left it", trace.F{"vmid": vm.ID})
				m.cutoverDone(j, drv, true)
				m.save()
			case s == "stopped":
				j.StartOrdered = nil
				j.Detail = "the manager stopped while the new VM was being started, and the platform says it is off: it was not started. " + sentenceStart(m.srcUntouchedNow(j, "nothing was done to the source"))
				j.logStep(trace.Warn, "power.dest-on", trace.PhFail, j.Detail, trace.F{"vmid": vm.ID})
				m.save()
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
	j.Detail = startUnknownText + " (" + clip(trace.Redact(why), 300) + "). Look on the platform: if the new VM is off, give the cutover up (Stop) and the source is put back"
	j.logStep(trace.Warn, "power.dest-on", trace.PhSkip, j.Detail, nil)
	m.save()
}
