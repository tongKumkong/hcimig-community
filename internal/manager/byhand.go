package manager

import (
	"fmt"
	"strings"

	"hcimig/internal/inventory"
)

// byHandShort: how many the Cut over dialog names; the machine's check before
// starting names them all.
const byHandShort = 5

// byHandList: what runs on the source now and is not there after its next
// start, and so not on the new VM, each with what to do about it.
func byHandList(left []inventory.ByHand, most int) string {
	var l []string
	for i, h := range left {
		if i == most {
			l = append(l, fmt.Sprintf("%d more", len(left)-most))
			break
		}
		l = append(l, h.What+": "+h.Fix)
	}
	return strings.Join(l, "; ")
}

// notMountedLine: what /etc/fstab mounts at every start and is not mounted now, "" for
// nothing. The adaptation lets the new VM start without it: there is nothing to do.
func notMountedLine(mach *inventory.Machine) string {
	if len(mach.NotMounted) == 0 {
		return ""
	}
	return "/etc/fstab mounts something at every start at " + strings.Join(mach.NotMounted, ", ") + ", and nothing is mounted there now. " +
		"On the new VM that line gets the option nofail, so that its start does not stop there. If you need what belongs there, mount it before the final copy"
}

// byHandLine is the sentence round that list, "" when there is nothing.
func byHandLine(left []inventory.ByHand, most int) string {
	if len(left) == 0 {
		return ""
	}
	return "this works now but does not come back by itself after a restart, so the new VM will not have it: " + byHandList(left, most) +
		". Set it up for good before the final copy, or do it on the new VM. hcimig changes nothing of it"
}
