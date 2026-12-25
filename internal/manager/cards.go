package manager

// The network cards of the new VM.
//
// It gets one card for each card the source works with. A reader that knows
// its system says which ones that are not (inventory.NIC.Left: ports without
// a cable, a VPN's adapter); a person may choose otherwise when the machine is
// set up. Job.CardsLeft names those without a card, and jobMachine leaves them
// out, so that the source's cards and the new VM's are always paired by their
// order: in the plan, for the MAC addresses, and in the adaptation, which is
// told the same list (transfer.OptCardsLeft).

import (
	"fmt"
	"strings"

	"hcimig/internal/inventory"
)

// cardsLeftOf: the cards a new VM of mc gets none for unless a person says so.
func cardsLeftOf(mc *inventory.Machine) (left []string) {
	for _, n := range mc.NICs {
		if n.Left != "" {
			left = append(left, n.Key())
		}
	}
	if len(left) == len(mc.NICs) {
		return nil
	}
	return left
}

// chooseCards sets j.CardsLeft and takes those cards out of mach. line is what
// the job's record says of it ("" when every card stays).
func chooseCards(j *Job, mach *inventory.Machine) (line string, err error) {
	j.CardsLeft = nil
	if len(j.Cards) == 0 {
		j.CardsLeft = cardsLeftOf(mach)
	} else {
		took := map[int]bool{}
		for _, want := range j.Cards {
			found := false
			for i, n := range mach.NICs {
				if strings.EqualFold(want, n.Name) || strings.EqualFold(want, n.Key()) {
					took[i], found = true, true
				}
			}
			if !found {
				var have []string
				for _, n := range mach.NICs {
					have = append(have, n.Name)
				}
				return "", fmt.Errorf("cards: the source has no network card %q (it has: %s)", want, strings.Join(have, ", "))
			}
		}
		for i, n := range mach.NICs {
			if !took[i] {
				j.CardsLeft = append(j.CardsLeft, n.Key())
			}
		}
	}
	if len(j.CardsLeft) == 0 {
		return "", nil
	}
	all := len(mach.NICs)
	out := map[string]bool{}
	for _, k := range j.CardsLeft {
		out[k] = true
	}
	var in, no []string
	for _, n := range mach.NICs {
		switch why := n.Left; {
		case !out[n.Key()]:
			in = append(in, n.Name)
		case len(j.Cards) > 0:
			no = append(no, n.Name)
		default:
			no = append(no, n.Name+" ("+why+")")
		}
	}
	*mach = *mach.WithoutCards(j.CardsLeft)
	if len(j.Cards) > 0 {
		return fmt.Sprintf("as chosen, the new VM gets %d network card(s) for the source's %d: %s. None for: %s", len(in), all, strings.Join(in, ", "), strings.Join(no, ", ")), nil
	}
	return fmt.Sprintf("the new VM gets %d network card(s), for those of the source's %d that it works with: %s. None for: %s. To give one of these a card as well, remove this machine and set it up again with that card ticked (Advanced options)",
		len(in), all, strings.Join(in, ", "), strings.Join(no, ", ")), nil
}

// cardsLeft is j.CardsLeft for mc, what the source says of its cards now. It may
// name one more than at the set-up: a VPN's adapter that Windows lists only while
// it is connected, or a card that was left out and has another name or address by
// now (Wi-Fi makes one up). Every card behind it would be paired with the wrong
// card of the new VM. So when there are too many, and just as many of them need
// none by the reader's word, those are left out as well.
func cardsLeft(j *Job, mc *inventory.Machine) []string {
	if j.Spec == nil {
		return j.CardsLeft
	}
	stay, more := 0, []string(nil)
	for _, n := range mc.NICs {
		if contains(j.CardsLeft, n.Key()) {
			continue
		}
		if stay++; n.Left != "" {
			more = append(more, n.Key())
		}
	}
	if len(more) == 0 || stay-len(more) != len(j.Spec.NICs) {
		return j.CardsLeft
	}
	return append(more, j.CardsLeft...)
}

// cardNets is o, the source's origin, with the networks of the cards the new
// VM has one for: a card's network is found by its place (cardsFor).
func cardNets(j *Job, n *Node, o *Origin) *Origin {
	if o == nil || n == nil || n.Machine == nil || len(o.Networks) != len(n.Machine.NICs) {
		return o
	}
	left := cardsLeft(j, n.Machine)
	if len(left) == 0 {
		return o
	}
	c := o.clone()
	c.Networks = nil
	for i, k := range n.Machine.NICs {
		if !contains(left, k.Key()) {
			c.Networks = append(c.Networks, o.Networks[i])
		}
	}
	return c
}

// cardsRule: what Sangfor says of Windows after a migration to its platform:
// with more network cards times cores than GB of memory the VM may stay at a
// black screen. "" when j's new VM keeps the rule, or it is not for it. Small
// VMs that break it are common, so it is said and stops nothing. m.mu held.
func (m *Manager) cardsRule(j *Job) string {
	if d := m.driverName(j); d == "" || d == "manual" || !specWindows(j) {
		return ""
	}
	cards, cores, gb := int64(len(j.Spec.NICs)), int64(j.Spec.CPUs), (j.Spec.MemoryMB+1023)/1024
	if cards*cores <= gb {
		return ""
	}
	return fmt.Sprintf("Sangfor's rule for Windows is not more network cards times cores than GB of memory (%d x %d is more than %d)", cards, cores, gb)
}
