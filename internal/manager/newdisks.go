package manager

// The disks of a new VM that hcimig made.
//
// The first copy onto them begins at once: the boot image is told that they
// are new, calls them empty after a look at a few places and reads them
// through while the copy runs and after it (internal/transfer/blank.go).
// Until that is over the final copy would have to wait for it, with the
// source paused or shut down. So a cutover that is asked for before waits
// here, while the source keeps serving, and starts by itself; so does the
// one of an application group, and one that comes to its final copy after
// another (cutoverGoesOn); and a test of the new VM is refused, because its
// clone would hold what nobody has looked at.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// newDisks: n is the VM that hcimig made for j, said that nothing is on its
// disks, and no copy was started onto it. m.mu held.
func (m *Manager) newDisks(j *Job, n *Node) bool {
	d := m.Dests[j.Destination]
	if d == nil || d.Driver == "manual" || j.Made == nil || j.VM == nil || !overlap(j.VM.MACs, n.MACs) || !n.emptyDisks() {
		return false
	}
	for i := range j.Passes {
		if !j.Passes[i].Start.Before(j.Made.At) {
			return false
		}
	}
	return true
}

const disksUnread = "the new VM still reads its new disks through where nothing was copied"

// disksWait: why a cutover of j, or a test of its new VM, waits for the new
// VM's disks ("": it does not), and about how long (0: not known). m.mu held.
func (m *Manager) disksWait(j *Job) (why string, left time.Duration) {
	st, ok := m.receiverStatus(j)
	if !ok || st.Blank == nil || st.Blank.Left <= 0 {
		return "", 0
	}
	switch b := st.Blank; {
	case b.Error != "":
		return "a new disk of the new VM cannot be read through (" + b.Error + "): look at the storage the new VM is on", 0
	case b.Speed > 0:
		left = time.Duration(float64(b.Left) / float64(b.Speed) * float64(time.Second))
		return fmt.Sprintf("%s (%s left, about %s)", disksUnread, humanBytes(b.Left), roundMin(left)), left
	default:
		return fmt.Sprintf("%s (%s left)", disksUnread, humanBytes(b.Left)), 0
	}
}

// cutoverAfterDisks: the cutover that was asked for starts by itself when the
// new VM has read its disks: planned for now, and for as long as that may
// take (cutoverUntil), like one whose copy before it runs. m.mu held.
func (m *Manager) cutoverAfterDisks(j *Job, now time.Time, why string, left time.Duration) error {
	if j.State != "synced" {
		return errors.New("the cutover was not started, and nothing was changed: " + why + ". Ask for it again when that is over")
	}
	if j.CutoverPlan != nil {
		return errors.New(why)
	}
	waitOver(j)
	until := cutoverUntil(now, left)
	j.waitsToCutOver(now, why)
	j.CutoverUntil = &until
	j.logStep(trace.Info, "cutover.plan", trace.PhStart, "the cutover waits: "+why+". The source keeps running. The cutover starts by itself when that is over, until "+clockAt(until), nil)
	m.save()
	return nil
}

// planUntil: until when the cutover planned for at may still start by itself.
func (j *Job) planUntil(at time.Time) time.Time {
	until := at.Add(cutoverPlanGrace)
	if u := j.CutoverUntil; u != nil && u.After(until) {
		return *u
	}
	return until
}

// sameWait: two reasons for a wait that differ in their numbers only.
func sameWait(a, b string) bool {
	return reNumbers.ReplaceAllString(a, "") == reNumbers.ReplaceAllString(b, "") || strings.HasPrefix(a, disksUnread) && strings.HasPrefix(b, disksUnread)
}
