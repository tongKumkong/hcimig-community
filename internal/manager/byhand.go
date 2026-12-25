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
func byHandList(mach *inventory.Machine, most int) string {
	var l []string
	for i, h := range mach.ByHand {
		if i == most {
			l = append(l, fmt.Sprintf("%d more", len(mach.ByHand)-most))
			break
		}
		l = append(l, h.What+": "+h.Fix)
	}
	return strings.Join(l, "; ")
}

// byHandLine is the sentence round that list, "" when there is nothing.
func byHandLine(mach *inventory.Machine, most int) string {
	if len(mach.ByHand) == 0 {
		return ""
	}
	return "this runs now but does not start by itself after a restart, so it will not run on the new VM: " + byHandList(mach, most) +
		". Make it start with the system before the final copy, or start it on the new VM. hcimig changes nothing of it"
}
