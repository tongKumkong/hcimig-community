package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// A new VM that was asked for and whose creation nobody saw the end of: the
// platform did not answer, or this manager ended in the middle of it. The
// platform may have made it. It is written down before the order goes out
// (AskedVM) and looked for before another one is asked for: a second VM is
// never made beside the first.

// AskedVM is what the platform was asked for.
type AskedVM struct {
	dest.VM
	At          time.Time    `json:"at"`
	Destination string       `json:"destination"`
	Spec        *dest.VMSpec `json:"spec"`
	// Made: the datastore and the networks it was asked for with.
	Made MadeWith `json:"made"`
}

var (
	// createAway: how long the creations on a platform that does not answer
	// wait before one of them asks again.
	createAway = time.Minute
	// askedShows, askedMade: how long after the order a platform may need
	// until it shows the VM, and until the VM is complete (large disks take
	// longer: dest.DiskTime). A platform may need more until it shows it
	// (dest.SlowToShow). A manager that ended in the middle of a creation
	// is back within seconds and looks every askedLook until then.
	askedShows = time.Minute
	askedMade  = 10 * time.Minute
	askedLook  = 5 * time.Second
)

// noteAsked is VMSpec.Asked for j's new VM: called by the driver, without
// m.mu, before an order goes out (v has no ID yet) and once the platform
// named the VM. It returns when the note of an order is on disk.
func (m *Manager) noteAsked(j *Job) func(dest.VM) {
	asked := AskedVM{Destination: j.Destination, Spec: specCopy(j.Spec), Made: *m.madeWith(j)}
	return func(v dest.VM) {
		m.mu.Lock()
		order := v.ID == ""
		if order {
			asked.At = time.Now().UTC()
		}
		a := asked
		a.VM = v
		j.AskedVM = &a
		m.save()
		gen := m.gen
		m.mu.Unlock()
		if order {
			m.flushWait(gen)
		}
	}
}

// findAsked looks for the VM j's last creation asked for. A VM: it is there
// and complete, and it is j's new VM. nil: there is none, and one may be
// made. An error: the platform does not say, or the VM cannot be used as it
// is. toUse: the VM is wanted, and one that is still being made is waited for.
// m.mu held; released during the platform call.
func (m *Manager) findAsked(j *Job, drv dest.Driver, toUse bool) (*dest.VM, error) {
	a := j.AskedVM
	if a == nil || j.VM != nil {
		return nil, nil
	}
	word := platformWord(m.driverName(j))
	finder, ok := drv.(dest.AskedFinder)
	if !ok || a.Destination != j.Destination {
		j.AskedVM = nil
		j.logStep(trace.Warn, "provision.create", "", fmt.Sprintf("a VM named %q was asked for on destination %s at %s and nobody saw whether it was made: look for it there, and delete it if it is not wanted", a.Name, a.Destination, a.At.UTC().Format("2006-01-02 15:04 UTC")), nil)
		return nil, nil
	}
	shows := askedShows
	if s, ok := drv.(dest.SlowToShow); ok && toUse {
		shows = s.ShowsWithin() // a person who removes the machine does not wait for that
	}
	var vm *dest.VM
	var whole bool
	asked, disks, at := a.VM, len(a.Spec.DiskMB), a.At
	line := j.autoRunning
	err := m.platform(j, "looking for the new VM asked for before", func() (e error) {
		for {
			if vm, whole, e = finder.FindAsked(&asked, disks); e != nil || whole || vm != nil && !toUse {
				return
			}
			// The platform may still be at it.
			may := shows
			if vm != nil {
				may = askedMade + dest.DiskTime(a.Spec.DiskMB)
			}
			age := time.Since(at)
			if age < 0 || age >= may {
				return
			}
			if vm == nil && line && age >= askedShows {
				return errNotShown{word, at, at.Add(may)} // the others in the line do not wait for it
			}
			time.Sleep(askedLook)
		}
	})
	var late errNotShown
	if errors.As(err, &late) {
		return nil, late
	}
	if err != nil {
		return nil, &provisionError{step: "provision.create", what: "looking for the new VM asked for before", err: err}
	}
	j.AskedVM = nil
	now := m.madeWith(j)
	switch {
	case vm == nil:
		j.logStep(trace.Info, "provision.create", "", fmt.Sprintf("%s does not have the VM that was asked for at %s: it is asked for again", word, clockAt(a.At)), nil)
		return nil, nil
	case !whole || !reflect.DeepEqual(a.Spec, specCopy(j.Spec)) || a.Made.Storage != now.Storage || !reflect.DeepEqual(a.Made.Networks, now.Networks):
		j.HalfMadeVM = vm.ID
		pe := &provisionError{step: "provision.create", what: "creating the VM failed", err: errors.New("its last creation did not end, or was for other settings than the machine has now")}
		pe.half = m.halfMadeText(j, vm.ID)
		return nil, pe
	}
	j.logStep(trace.Info, "provision.create", trace.PhOK, fmt.Sprintf("the VM asked for at %s was made, although its creation was not seen to end: it is used (id %s)", clockAt(a.At), vm.ID), trace.F{"vmid": vm.ID})
	return vm, nil
}

// specCopy is a copy of s as it is stored, sharing nothing with it.
func specCopy(s *dest.VMSpec) *dest.VMSpec {
	c := &dest.VMSpec{}
	b, _ := json.Marshal(s)
	json.Unmarshal(b, c)
	return c
}

// halfMadeText says where the VM of a failed creation may be, and what to do.
func (m *Manager) halfMadeText(j *Job, id string) string {
	return fmt.Sprintf("%s%s (id %s, named %q): delete it before the VM is created again (Delete the half-made VM on the machine's page; action remove-half-made)", platformWord(m.driverName(j)), halfMark, id, j.Spec.Name)
}

// silentWaits: how the Detail of a machine whose creation got no answer
// begins.
const silentWaits = "waits until "

// errNotShown: the platform answers and does not show the new VM it was asked
// for, which it may do until then (dest.SlowToShow).
type errNotShown struct {
	word      string
	at, until time.Time
}

func (e errNotShown) Error() string {
	return fmt.Sprintf("%s%s shows the new VM it was asked for at %s. It may need until %s, and only then is another one asked for. Nothing has failed: this goes on by itself",
		silentWaits, e.word, e.at.Local().Format("15:04"), e.until.Local().Format("15:04"))
}

// notShown: j's creation is looked at again in a minute; the line goes on
// meanwhile. m.mu held.
func (m *Manager) notShown(j *Job, e errNotShown) {
	j.lookAgain = time.Now().Add(createAway)
	if j.Detail != e.Error() {
		j.Detail = e.Error()
		j.logStep(trace.Info, "provision.create", trace.PhSkip, j.Detail, nil)
	}
}

// destSilent: the creation of j's VM ended because its platform does not
// answer. That is no failure of the machine: it goes on by itself, and the
// whole line of that platform waits with it instead of failing one machine
// after the other. m.mu held.
func (m *Manager) destSilent(j *Job, cp *createPace, err error) {
	cp.silentUntil = time.Now().Add(createAway)
	cp.limit, cp.good = 1, 0 // one at a time finds out whether it answers
	why := err.Error()
	var pe *provisionError
	if errors.As(err, &pe) {
		why = pe.err.Error()
	}
	detail := fmt.Sprintf("%s%s answers (%s): %s. Nothing has failed: the new VM is created by itself once it does", silentWaits, platformWord(m.driverName(j)), j.Destination, why)
	if j.Detail != detail {
		j.Detail = detail
		j.logStep(trace.Warn, "provision.create", trace.PhSkip, detail, nil)
	}
}
