package manager

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/dest"
)

// Where whole copies of a machine still lie after its move, besides the new VM and the old
// machine: a test VM that nobody ended, and the VMs that were deleted on a platform that
// keeps a deleted VM for a time. Its log had a line about each, and nobody heard of them
// again, while they take room on the datastore and hold what the machine held. Its report
// and its hand-off record name them. hcimig empties no recycle bin.

// LeftCopy is one such VM.
type LeftCopy struct {
	VM string `json:"vm"`
	ID string `json:"vm_id,omitempty"`
	// Kind: "test" (the VM of a test start) | "earlier" (a new VM that was deleted to be
	// made again).
	Kind        string `json:"kind"`
	Destination string `json:"destination,omitempty"`
	// DeletedAt: since then it is in the platform's recycle bin, until that is emptied;
	// not set: the VM exists. ByHand: hcimig did not delete it, it was gone at that time.
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
	ByHand    bool       `json:"deleted_by_hand,omitempty"`
}

const (
	copyTest    = "test"
	copyEarlier = "earlier"

	// leftCopiesMax: how many deleted ones a machine keeps. The oldest go first, as they do
	// in the recycle bin.
	leftCopiesMax = 30
	// leftCopiesNamed: how many of them the report names.
	leftCopiesNamed = 4
)

// copyDeleted notes that a VM of j's machine was deleted (gone: by somebody else, before
// hcimig could), when it had a copy in it and the platform may still keep it. It returns
// what is to be said about it in the record of the removal. m.mu held.
func (m *Manager) copyDeleted(j *Job, drv dest.Driver, vm *dest.VM, kind string, gone bool) (kept string) {
	if rn, ok := drv.(dest.RemovalNoter); ok {
		kept = ". " + rn.RemovedNote()
		if kind == copyTest || len(j.Passes) > 0 {
			now := time.Now().UTC()
			j.LeftCopies = append(j.LeftCopies, LeftCopy{VM: vm.Name, ID: vm.ID, Kind: kind, Destination: j.Destination, DeletedAt: &now, ByHand: gone})
			if n := len(j.LeftCopies) - leftCopiesMax; n > 0 {
				j.LeftCopies = append([]LeftCopy(nil), j.LeftCopies[n:]...)
			}
		}
	}
	if gone {
		return ". The platform did not have that VM any more: it was deleted there before"
	}
	return kept
}

// testHolds: why a machine cannot go, or go elsewhere, while its test VM exists.
func (j *Job) testHolds() error {
	return fmt.Errorf("this machine has a test VM (%s): end the test first, so that it does not stay on the platform unnoticed", j.Test.VM.Name)
}

// copiesLeft: the test VM that exists, then the deleted ones, the latest first.
func (j *Job) copiesLeft() []LeftCopy {
	var out []LeftCopy
	if t := j.Test; t != nil && t.VM != nil && t.VM.ID != "" {
		out = append(out, LeftCopy{VM: t.VM.Name, ID: t.VM.ID, Kind: copyTest, Destination: j.Destination})
	}
	for i := len(j.LeftCopies) - 1; i >= 0; i-- {
		out = append(out, j.LeftCopies[i])
	}
	return out
}

// leftTest is the machine's test VM that still exists; nil: none.
func (h *Handoff) leftTest() *LeftCopy {
	if h == nil || len(h.Copies) == 0 || h.Copies[0].DeletedAt != nil {
		return nil
	}
	return &h.Copies[0]
}

// inBin: the deleted VMs that may still lie in a recycle bin.
func (h *Handoff) inBin() []LeftCopy {
	switch {
	case h == nil:
		return nil
	case h.leftTest() != nil:
		return h.Copies[1:]
	}
	return h.Copies
}

// binWords names them in the report's language.
func binWords(w map[string]string, l []LeftCopy) string {
	more := len(l) - leftCopiesNamed
	if more > 0 {
		l = l[:leftCopiesNamed]
	}
	var out []string
	for _, c := range l {
		when := "bin.deleted"
		if c.ByHand {
			when = "bin.found"
		}
		out = append(out, fmt.Sprintf(w["bin."+c.Kind], c.VM, c.Destination)+" "+fmt.Sprintf(w[when], c.DeletedAt.UTC().Format("2006-01-02 15:04 MST")))
	}
	s := strings.Join(out, "; ")
	if more > 0 {
		s += " " + fmt.Sprintf(w["p.more"], more)
	}
	return s
}

// leftCopiesCell is one machine's cell of the CSV.
func leftCopiesCell(h *Handoff) string {
	if h == nil {
		return ""
	}
	var out []string
	for _, c := range h.Copies {
		s := "exists"
		if c.DeletedAt != nil {
			s = "deleted " + c.DeletedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, fmt.Sprintf("%s (%s, %s, %s)", c.VM, c.Kind, c.Destination, s))
	}
	return joinCells(out)
}
