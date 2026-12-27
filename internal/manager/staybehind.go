package manager

// Disks that stay behind.
//
// A machine can use disks that its reader sees and cannot copy: those of a
// Nutanix volume group (inventory.Machine.StayBehind), where database servers
// often keep their data. Every copy is complete without them, and the new VM
// would start without the disks its database is on. So the pre-check names
// them, and a cutover waits until a person says that they stay behind on
// purpose (accept-stay-behind yes: who and when are kept). The word is for the
// disks named then: when there is one more, it is asked for again.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// StayNote is Job.StayBehind: a person's word that these disks stay behind.
type StayNote struct {
	Disks      []string  `json:"disks"`
	AcceptedAt time.Time `json:"accepted_at"`
	AcceptedBy string    `json:"accepted_by,omitempty"`
}

// stayDisks: the disks of j's source that no copy has. m.mu held.
func (m *Manager) stayDisks(j *Job) []inventory.OtherDisk {
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil {
		return src.Machine.StayBehind
	}
	return nil
}

// stayWords: `2 disks, 1.2 TiB, on volume group "sql-data"`, one part for
// everything that holds some.
func stayWords(l []inventory.OtherDisk) string {
	var on []string
	n, size := map[string]int{}, map[string]int64{}
	for _, d := range l {
		if n[d.On] == 0 {
			on = append(on, d.On)
		}
		n[d.On]++
		size[d.On] += d.Size
	}
	for i, o := range on {
		s := fmt.Sprintf("%d %s", n[o], plural(n[o], "disk", "disks"))
		if size[o] > 0 {
			s += ", " + transfer.Human(size[o]) + ","
		}
		if o != "" {
			s += " on " + o
		}
		on[i] = strings.TrimSuffix(s, ",")
	}
	return strings.Join(on, " and ")
}

// stayWhy: what is wrong with leaving them, and the ways on.
func stayWhy(l []inventory.OtherDisk) string {
	return stayWords(l) + ": this machine uses them, and they cannot be copied the way it is read. The new VM would start without them. " +
		"To bring them along, migrate the machine with the agent inside it, which reads every disk its system has. " +
		"If the new VM does not need them, or gets their data another way, say that they stay behind on purpose (accept-stay-behind yes)"
}

// stayAccepted: a person's word covers every one of them.
func stayAccepted(n *StayNote, l []inventory.OtherDisk) bool {
	if n == nil {
		return false
	}
	for _, d := range l {
		if !contains(n.Disks, d.Name) {
			return false
		}
	}
	return true
}

// stayHold: why a cutover of j cannot start for its disks that stay behind
// ("" = nothing in the way). m.mu held.
func (m *Manager) stayHold(j *Job) string {
	l := m.stayDisks(j)
	if len(l) == 0 || stayAccepted(j.StayBehind, l) {
		return ""
	}
	return stayWhy(l)
}

// acceptStay is the job action accept-stay-behind: "yes", they stay behind on
// purpose, or "no" to take that back. Who said it is added by the route
// (noteCutoverBy). m.mu held.
func (m *Manager) acceptStay(j *Job, arg string) error {
	if j.State == "cutover" || j.State == "done" {
		return errors.New("the cutover has started or is over")
	}
	l := m.stayDisks(j)
	switch arg {
	case "yes":
		if len(l) == 0 {
			return errors.New("every disk this machine uses is copied: there is nothing to confirm")
		}
		n := &StayNote{AcceptedAt: time.Now().UTC()}
		for _, d := range l {
			n.Disks = append(n.Disks, d.Name)
		}
		j.StayBehind = n
		j.logStep(trace.Warn, "source.stay-behind", trace.PhOK, "a person chose to leave behind "+stayWords(l)+" ("+strings.Join(n.Disks, ", ")+"): the new VM starts without them", trace.F{"disks": n.Disks})
	case "no", "off":
		if j.StayBehind != nil {
			j.StayBehind = nil
			j.logStep(trace.Info, "source.stay-behind", trace.PhSkip, "the word to leave disks of this machine behind was taken back", nil)
		}
	default:
		return errors.New("arg: \"yes\" (the disks that cannot be copied stay behind on purpose) or \"no\"")
	}
	m.save()
	return nil
}

// stayHoldView is cutover-check's stay_hold: disks no copy has. Holds: a
// cutover is refused until a person says that they stay behind on purpose.
type stayHoldView struct {
	Holds      bool                  `json:"holds"`
	Why        string                `json:"why"`
	Disks      []inventory.OtherDisk `json:"disks"`
	Accepted   bool                  `json:"accepted"`
	AcceptedAt *time.Time            `json:"accepted_at,omitempty"`
	AcceptedBy string                `json:"accepted_by,omitempty"`
}

// stayHoldOf: nil when there is no such disk. m.mu held.
func (m *Manager) stayHoldOf(j *Job) *stayHoldView {
	l := m.stayDisks(j)
	if len(l) == 0 {
		return nil
	}
	v := &stayHoldView{Holds: true, Why: stayWhy(l), Disks: l}
	if stayAccepted(j.StayBehind, l) {
		v.Holds, v.Accepted, v.AcceptedAt, v.AcceptedBy = false, true, &j.StayBehind.AcceptedAt, j.StayBehind.AcceptedBy
	}
	return v
}

// stayLeft: those disks for the lists of what a migration left out.
func stayLeft(mc *inventory.Machine) []DiskLeft {
	var out []DiskLeft
	for _, d := range mc.StayBehind {
		out = append(out, DiskLeft{DiskRef: transfer.DiskRef{Name: fmt.Sprintf("%s (%s)", d.Name, d.On), Size: d.Size}})
	}
	return out
}
