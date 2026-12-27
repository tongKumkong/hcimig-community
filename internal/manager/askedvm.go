package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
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
	// Denied: the platform answered the order with an error of its own and did
	// not show the VM (dest.ErrNotShown). It is looked for once more, not
	// waited for.
	Denied bool `json:"denied,omitempty"`

	// Of this run of the manager only. here: it was asked for in it. next: when
	// it is looked for again. said, since: how far the platform said it is, and
	// since when.
	here        bool
	next, since time.Time
	said        string
}

var (
	// createAway: how long the creations on a platform that does not answer
	// wait before one of them asks again.
	createAway = time.Minute
	// askedShows, askedMade: how long after the order a platform may need until
	// it shows the VM (longer where it says so: dest.SlowToShow), and until the
	// VM is complete (large disks take longer: dest.DiskTime). Where the platform
	// says how far it is, askedMade counts from its last step on. It is looked
	// for every askedLook at first, later once in createAway.
	askedShows = time.Minute
	askedMade  = 10 * time.Minute
	askedLook  = 5 * time.Second
)

// errMaking: the platform is still making the new VM it was asked for, or does
// not show it yet. No failure: it is looked for again (autoStartTick), and used
// when it is complete.
type errMaking struct{ msg string }

func (e errMaking) Error() string { return e.msg }

// noteAsked is VMSpec.Asked for j's new VM: called by the driver, without
// m.mu, before an order goes out (v has no ID yet) and once the platform
// named the VM. It returns when the note of an order is on disk.
func (m *Manager) noteAsked(j *Job) func(dest.VM) {
	asked := AskedVM{Destination: j.Destination, Spec: specCopy(j.Spec), Made: *m.madeWith(j), here: true}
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

// findAsked looks once for the VM j's last creation asked for. A VM: it is there
// and complete, and it is j's new VM. nil: there is none, and one may be made. An
// error: the platform does not say, the VM cannot be used as it is, or, when it is
// wanted (toUse), it is still being made (errMaking). m.mu held; released during
// the platform call.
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
	var vm *dest.VM
	var whole bool
	asked, disks := a.VM, len(a.Spec.DiskMB)
	err := m.platform(j, "looking for the new VM asked for before", func() (e error) {
		vm, whole, e = finder.FindAsked(&asked, disks)
		return
	})
	still, failed := errors.Is(err, dest.ErrStillMaking), errors.Is(err, dest.ErrNotMade)
	if err != nil && !still && !failed || still && vm == nil && !toUse {
		return nil, &provisionError{step: "provision.create", what: "looking for the new VM asked for before", err: err}
	}
	if toUse && !failed && (still || !whole) {
		if wait := m.stillMade(j, drv, vm, whole, err); wait != nil {
			return nil, wait
		}
	}
	j.AskedVM = nil
	now := m.madeWith(j)
	pe := &provisionError{step: "provision.create", what: "creating the VM failed", err: err}
	switch {
	case failed && vm == nil && toUse:
		return nil, pe
	case vm == nil:
		if toUse && !a.Denied { // else it was said when the creation failed
			j.logStep(trace.Info, "provision.create", "", fmt.Sprintf("%s does not have the VM that was asked for at %s: it is asked for again", word, clockAt(a.At)), nil)
		}
		return nil, nil
	case failed:
	case !whole || !reflect.DeepEqual(a.Spec, specCopy(j.Spec)) || a.Made.Storage != now.Storage || !reflect.DeepEqual(a.Made.Networks, now.Networks):
		pe.err = errors.New("its last creation did not end, or was for other settings than the machine has now")
	default:
		j.logStep(trace.Info, "provision.create", trace.PhOK, fmt.Sprintf("the VM asked for at %s was made, although its creation was not seen to end: it is used (id %s)", clockAt(a.At), vm.ID), trace.F{"vmid": vm.ID})
		return vm, nil
	}
	j.HalfMadeVM = vm.ID
	pe.half = m.halfMadeText(j, vm.ID)
	return nil, pe
}

// showsIn: how long after the order the platform may need until it shows the VM.
func showsIn(drv dest.Driver, a *AskedVM) time.Duration {
	if a.Denied {
		return 0
	}
	if s, ok := drv.(dest.SlowToShow); ok && s.ShowsWithin() > askedShows {
		return s.ShowsWithin()
	}
	return askedShows
}

// stillMade: the VM j's last creation asked for (vm; nil: not shown yet) is not
// complete, or the platform says that it is still at it (err, with how far). An
// errMaking for as long as it is waited for. After that an error, when the platform
// is at it and gets no further, or nil: what there is of the VM counts. m.mu held.
func (m *Manager) stillMade(j *Job, drv dest.Driver, vm *dest.VM, whole bool, err error) error {
	a, word, now := j.AskedVM, platformWord(m.driverName(j)), time.Now()
	may, since := askedMade+dest.DiskTime(a.Spec.DiskMB), a.At
	var how []string
	if vm != nil {
		how = append(how, "id "+vm.ID)
	}
	if err != nil {
		if said := err.Error(); said != a.said {
			a.said, a.since = said, now
		}
		since = a.since
		how = append(how, a.said)
	}
	waits := fmt.Sprintf("%s%s has finished the new VM it was asked for at %s (%s). Nothing has failed: it is used when it is complete", silentWaits, word, clockAt(a.At), strings.Join(how, ", "))
	if vm == nil && err == nil {
		may = showsIn(drv, a)
		waits = fmt.Sprintf("%s%s shows the new VM it was asked for at %s. It may need until %s, and only then is another one asked for. Nothing has failed: this goes on by itself", silentWaits, word, clockAt(a.At), clockAt(a.At.Add(may)))
	}
	if age := now.Sub(since); age >= 0 && age < may {
		if a.next.IsZero() {
			line := waits
			if !a.here {
				line = "the manager was restarted while the new VM was being created, which goes on. It " + waits
			}
			j.logStep(trace.Info, "provision.create", trace.PhProgress, line, nil)
		}
		// Every few seconds at first, once a minute later.
		next := now.Sub(a.At) / 10
		if next > createAway {
			next = createAway
		}
		if next < askedLook {
			next = askedLook
		}
		a.next = now.Add(next)
		return errMaking{waits}
	}
	if err == nil || whole {
		return nil
	}
	a.said, a.next = "", time.Time{} // ordered again, it is waited for anew
	return &provisionError{step: "provision.create", what: "creating the VM failed",
		err: fmt.Errorf("%s has not finished the new VM: %w, and no further for %s. Look at that task in %s, and create the VM again when it has ended: what %s has made by then is used when it is complete", word, err, minutesOf(may), word, word)}
}

// newVMGone: j's new VM never reported in, and the platform does not have it any
// more (somebody deleted it there): j has none then. A platform that cannot say so
// counts as one that has it. m.mu held; released during the platform call.
func (m *Manager) newVMGone(j *Job, drv dest.Driver) bool {
	finder, ok := drv.(dest.AskedFinder)
	if !ok || j.VM.ID == "" {
		return false
	}
	vm := *j.VM
	var there *dest.VM
	err := m.platform(j, "looking for the new VM", func() (e error) {
		there, _, e = finder.FindAsked(&vm, len(j.Spec.DiskMB))
		return
	})
	if err != nil || there != nil {
		return false
	}
	j.logStep(trace.Warn, "provision.create", "", fmt.Sprintf("%s no longer has the new VM %q (id %s): another one is created", platformWord(m.driverName(j)), vm.Name, vm.ID), trace.F{"vmid": vm.ID})
	j.VM = nil
	return true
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
	then := "the new VM is created by itself once it does"
	if j.VM != nil {
		then = "the new VM is started by itself once it does"
	}
	detail := fmt.Sprintf("%s%s answers (%s): %s. Nothing has failed: %s", silentWaits, platformWord(m.driverName(j)), j.Destination, strings.TrimRight(why, ". "), then)
	if j.Detail != detail {
		j.Detail = detail
		j.logStep(trace.Warn, "provision.create", trace.PhSkip, detail, nil)
	}
}
