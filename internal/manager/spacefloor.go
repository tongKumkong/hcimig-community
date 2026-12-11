package manager

// The free space hcimig keeps on a source datastore (internal/spaceguard).
//
// A running VM is copied from a snapshot (VMware) or a checkpoint
// (Hyper-V) that grows on the storage of its disks for as long as the copy
// runs. The reader looks at that storage before it takes the snapshot and
// while it holds it, and gives the snapshot up before the space is gone: a
// full datastore stops every VM on it. The manager's part is the floor
// (Settings; sent with every order to copy, so a change applies from the
// next copy), what this VM is expected to write while it is copied (from
// its own earlier copies), and what happens to a copy that was refused or
// ended for this reason: it is not a failure somebody has to look at at
// once. It waits and is tried again by itself, for hours, and becomes a
// failure only when the space has not come back by then. A cutover is
// never tried again by itself: its source may be off or off the network
// for it, and is put back (shutfirst.go).

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/spaceguard"
	"hcimig/internal/trace"
)

// spaceBackoff: the waits before tries 1..6 of a copy that found its source
// datastore short of free space. Space comes back when somebody frees it
// or another snapshot is removed, not within a minute: the tries are far
// apart, and together cover a night (15 h 45 min). First values.
var spaceBackoff = []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour}

// retryWhySpace marks a pending automatic try as one of this kind
// (Job.RetryWhy).
const retryWhySpace = "space"

// spaceWaits starts the line of a machine that waits for free space on its
// source datastore (the console reads "waits:" as a machine that waits,
// not as one that failed).
const spaceWaits = "waits: its source datastore is short of free space"

// spacePlatform: the sources whose reader keeps the floor.
func spacePlatform(p string) bool { return p == "vmware" || p == "hyperv" }

// spaceFloor is the floor from Settings. m.mu held.
func (m *Manager) spaceFloor() spaceguard.Config {
	return spaceguard.Config{SharePct: m.Options.SourceFreePct, AmountGiB: m.Options.SourceFreeGiB}
}

// spaceFor: the floor sent with an order to copy j, or nil for a source
// whose reader keeps none. m.mu held.
func (m *Manager) spaceFor(j *Job, src *Node) *spaceguard.Config {
	if src == nil || src.Machine == nil || !spacePlatform(src.Machine.Platform) {
		return nil
	}
	c := m.spaceFloor()
	c.Need = spaceNeed(j)
	return &c
}

// spaceNeed: what the VM is expected to write while its next copy holds a
// snapshot, from its last good copy that read only what had changed: the
// bytes written between the two copies before, per second, times how long
// that copy took, doubled (a first value). 0 when there is no such copy:
// then only the looks during the copy protect the datastore.
func spaceNeed(j *Job) int64 {
	var last, prev *Pass
	for i := len(j.Passes) - 1; i >= 0; i-- {
		p := &j.Passes[i]
		if !p.OK {
			continue
		}
		if last == nil {
			if p.Written <= 0 || p.Rehash {
				return 0 // the last good copy says nothing about what was written
			}
			last = p
			continue
		}
		prev = p
		break
	}
	if last == nil || prev == nil {
		return 0
	}
	between := last.Start.Sub(prev.Start).Seconds()
	if between < 60 || last.Seconds <= 0 {
		return 0
	}
	need := int64(float64(last.Written) / between * last.Seconds * 2)
	var disks int64
	if j.Spec != nil {
		for _, mb := range j.Spec.DiskMB {
			disks += mb << 20
		}
	}
	if disks > 0 && need > disks {
		need = disks // a snapshot cannot grow past the disks it belongs to
	}
	return need
}

// scheduleSpaceRetry runs after a copy that was refused, or ended, because
// its source datastore is short of free space. m.mu held.
func (m *Manager) scheduleSpaceRetry(j *Job, final bool, errText string) {
	lt := m.jt(j)
	j.FailedStep = "source.space"
	if final || j.ThenCutover {
		// A cutover (or the copy a person asked for right before one) is
		// not left pending for hours: it did not happen, and a person
		// starts it again when the datastore has room.
		j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
		lt.Event(trace.Warn, "pass.retry", "not tried again by itself: a cutover does not wait for free space on the source datastore. Free space there (or lower the floor in Settings), then cut over again", trace.F{"final": final, "error": errText})
		return
	}
	if j.RetryWhy != retryWhySpace {
		j.RetryNo = 0 // tries of another kind do not count here
	}
	if j.RetryNo >= len(spaceBackoff) {
		lt.Event(trace.Warn, "pass.retry", fmt.Sprintf("the source datastore is still short of free space; gave up after %d automatic tries", j.RetryNo), trace.F{"tries": j.RetryNo, "error": errText})
		j.Detail = errText + fmt.Sprintf(" (gave up after %d automatic tries; copy again when the datastore has room)", j.RetryNo)
		j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
		return
	}
	next := j.RetryNo + 1
	wait := spaceBackoff[next-1]
	at := m.now().Add(wait)
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = next, len(spaceBackoff), &at, false, retryWhySpace
	j.Detail = fmt.Sprintf("%s — trying again at %s (%d of %d). %s", spaceWaits, clockAt(at), next, len(spaceBackoff), errText)
	j.addLog(j.Detail)
	lt.Log(trace.Event{Level: trace.Warn, Step: "pass.retry", Ph: trace.PhStart, Msg: fmt.Sprintf("%s — trying again at %s (%d of %d)", spaceWaits, clockAt(at), next, len(spaceBackoff)),
		F: trace.F{"try": next, "of": len(spaceBackoff), "at": at.UTC(), "wait_s": int64(wait.Seconds()), "why": retryWhySpace, "error": errText}})
}

// spaceShort: was a copy refused or ended by the reader's look at its
// source datastore? The reason crosses the node's report as text.
func spaceShort(errText string) bool { return spaceguard.IsShort(errText) }

// spaceWaiting: does the job's line say that it waits for free space?
func spaceWaiting(detail string) bool { return strings.HasPrefix(detail, spaceWaits) }
