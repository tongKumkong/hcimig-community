package vmware

// Another program at work on the VM.
//
// A source with a nightly backup is met while that backup works, and what
// stands in the way then goes away by itself: the copy waits and is tried
// again (transfer.HeldText, the manager's held.go) instead of ending. This
// file knows what it looks like in vSphere: a task that runs on the VM, a
// call that a backup product has switched off meanwhile, disks whose removed
// snapshot is still being merged.

import (
	"context"
	"fmt"
	"strings"

	"hcimig/internal/transfer"
)

// workWords: the tasks that stand in the way, by a part of the operation's
// name ("RemoveSnapshot_Task") or of its description id ("vm.Snapshot.remove")
// in lower case. files: it changes which files the VM's disks are made of, so
// nothing is read beside it, not even of a VM that is off; the others only
// keep a snapshot from being taken. Any other task is no reason to wait: were
// it one, vSphere says so when the snapshot is taken.
var workWords = []struct {
	part  string
	files bool
	words string
}{
	{"createsnapshot", true, "a snapshot of it is being taken"},
	{"removeallsnapshots", true, "its snapshots are being removed and their files merged"},
	{"removesnapshot", true, "a snapshot of it is being removed and its files merged"},
	{"snapshot.remove", true, "a snapshot of it is being removed and its files merged"},
	{"consolidate", true, "its disk files are being merged"},
	{"revert", true, "it is being set back to a snapshot"},
	{"relocate", true, "it is being moved to other storage"},
	{"migrate", false, "it is being moved to another host"},
	{"vmotion", false, "it is being moved to another host"},
	{"clone", false, "it is being cloned"},
	{"export", false, "it is being exported"},
}

// atWork says what vSphere is doing with the VM right now, "" for nothing
// that stands in the way. files: only what changes its disk files counts.
func (c *Client) atWork(ctx context.Context, v *vmInfo, files bool) string {
	var words []string
	for _, task := range v.Tasks {
		p, err := c.props(ctx, task, "info")
		if err != nil {
			continue // over by now, and forgotten
		}
		info := p["info"]
		if st := info.str("state"); st != "running" && st != "queued" {
			continue
		}
		name := strings.ToLower(info.str("name") + " " + info.str("descriptionId"))
		for _, w := range workWords {
			if !strings.Contains(name, w.part) {
				continue
			}
			if w.files || !files {
				by := ""
				if u := info.str("reason", "userName"); u != "" {
					by = fmt.Sprintf(" (started by %q)", u)
				}
				words = append(words, w.words+by)
			}
			break
		}
	}
	return strings.Join(words, "; ")
}

// held is the error for a VM that somebody else is at work on.
func held(vm, doing string) error {
	return fmt.Errorf("vmware: %s: VM %q: %s. Nothing was read", transfer.HeldText, vm, doing)
}

// busyFault puts the faults by which vSphere says "not now" into the words
// that the manager waits for; every other error stays as it is.
func busyFault(vm, what string, err error) error {
	switch {
	case IsFault(err, "TaskInProgress"):
		what += " while another task runs on the VM"
	case IsFault(err, "ConcurrentAccess"):
		what += " while something else changes the VM"
	case IsFault(err, "MethodDisabled"):
		what += " now: the call is switched off for this VM, as a backup product does it while it works"
	default:
		return err
	}
	return fmt.Errorf("%w (%w)", held(vm, what), err)
}
