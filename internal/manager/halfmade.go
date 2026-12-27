package manager

import (
	"errors"
	"fmt"
	"strings"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// A new VM whose creation failed half way (Job.HalfMadeVM): the platform
// gave it an id and then reported a failure, and may have kept it. Nothing
// was copied into it. It is not deleted by itself: a person asks (action
// "remove-half-made"), and until then the VM is not created again, so that
// a second VM of the same name is never made next to it.

// halfMark is in the job's detail while a half-made VM is on record.
const halfMark = " may have kept a half-made VM"

// platformWord: the platform as people call it.
func platformWord(driver string) string {
	switch driver {
	case "hci":
		return "HCI"
	case "scp":
		return "SCP"
	}
	return "the platform"
}

func (m *Manager) driverName(j *Job) string {
	if d := m.Dests[j.Destination]; d != nil {
		return d.Driver
	}
	return ""
}

// takesCores is the number of cores that destination name gives a system that has n:
// HCI and SCP take 1 or an even number (dest.EvenCores).
func (m *Manager) takesCores(name string, n int) int {
	if d := m.Dests[name]; d != nil && (d.Driver == "hci" || d.Driver == "scp") {
		return dest.EvenCores(n)
	}
	return n
}

// evenCores gives the new VM of j a number of cores that its platform takes, and
// returns what is to be said of it; "" when it had one. m.mu held.
func (m *Manager) evenCores(j *Job) string {
	if j.Spec == nil {
		return ""
	}
	was := j.Spec.CPUs
	if j.Spec.CPUs = m.takesCores(j.Destination, was); j.Spec.CPUs == was {
		return ""
	}
	return fmt.Sprintf("the new VM gets %d CPU instead of %d: %s takes only 1 or an even number", j.Spec.CPUs, was, platformWord(m.driverName(j)))
}

func specName(j *Job) string {
	if j.Spec != nil && j.Spec.Name != "" {
		return j.Spec.Name
	}
	return j.Name
}

// removeHalfMade deletes the half-made VM of j on its platform, or (arg
// "gone") takes the person's word that it is no longer there. m.mu held.
func (m *Manager) removeHalfMade(j *Job, arg string) error {
	id, name := j.HalfMadeVM, specName(j)
	if id == "" || j.VM != nil {
		return errors.New("this machine has no half-made VM on record")
	}
	where := platformWord(m.driverName(j))
	said := ""
	switch arg {
	case "gone":
		said = fmt.Sprintf("the half-made VM (id %s, named %q) is no longer on %s, as a person confirmed: nothing was deleted by hcimig", id, name, where)
	case "":
		drv, err := m.driverFor(j)
		if err != nil {
			return err
		}
		hr, ok := drv.(dest.HalfMadeRemover)
		if !ok {
			return fmt.Errorf("hcimig cannot delete a VM on this destination: delete VM %s (%q) there by hand, then say it is gone (remove-half-made with gone)", id, name)
		}
		var gone bool
		err = m.platform(j, "deleting the half-made VM", func() (e error) { gone, e = hr.RemoveHalfMade(id, name); return })
		if m.Jobs[j.ID] != j {
			return nil // removed meanwhile
		}
		if err != nil {
			j.logStep(trace.Warn, "provision.remove", trace.PhFail, fmt.Sprintf("the half-made VM (id %s, named %q) was not deleted on %s: %v", id, name, where, err), trace.F{"vmid": id})
			m.save()
			return fmt.Errorf("the half-made VM was not deleted: %v", err)
		}
		if gone {
			said = fmt.Sprintf("%s has no VM with id %s any more: the half-made VM is gone, nothing was deleted", where, id)
		} else {
			said = fmt.Sprintf("the half-made VM (id %s, named %q) was deleted on %s, with its empty disks", id, name, where)
		}
	default:
		return errors.New(`remove-half-made: no argument, or "gone" when it was deleted by hand`)
	}
	j.HalfMadeVM = ""
	if i := strings.Index(j.Detail, ". "+where+halfMark); i >= 0 {
		j.Detail = j.Detail[:i]
	}
	j.logStep(trace.Info, "provision.remove", trace.PhOK, said+". The new VM can be created again", trace.F{"vmid": id, "gone": arg == "gone"})
	m.save()
	return nil
}
