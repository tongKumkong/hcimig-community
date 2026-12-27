package manager

// The free space hcimig keeps on a source datastore (internal/spaceguard).
//
// A running VM is copied from a snapshot (VMware, Nutanix, SCP) or a checkpoint
// (Hyper-V) that grows on the storage of its disks for as long as the copy
// runs. The reader looks at that storage before it takes the snapshot and
// while it holds it, and gives the snapshot up before the space is gone: a
// full datastore stops every VM on it. The manager's part is the floor
// (Settings; sent with every order to copy, so a change applies from the
// next copy), what this VM is expected to write while it is copied (from
// its own earlier copies), and what happens to a copy that was refused or
// ended for this reason: it is not a failure somebody has to look at at
// once. It waits and is tried again by itself, for hours, and becomes a
// failure only when the space has not come back by then, or comes back and is
// used up again with nothing gained (countSpaceTries). A cutover is
// never tried again by itself: its source may be off or off the network
// for it, and is put back (shutfirst.go).

import (
	"time"

	"hcimig/internal/spaceguard"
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
func spacePlatform(p string) bool {
	return p == "vmware" || p == "hyperv" || p == "nutanix" || p == "scp"
}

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

// spaceWait: how a copy waits for free space. A cutover does not: it did not
// happen, and a person starts it again when the datastore has room.
var spaceWait = &retryWait{
	why: retryWhySpace, step: "source.space", waits: spaceWaits, backoff: func(final bool) []time.Duration {
		if final {
			return nil
		}
		return spaceBackoff
	},
	still:    "the source datastore is still short of free space",
	again:    "try again when the datastore has room",
	over:     "the source datastore has room again",
	notFinal: "not tried again by itself: a cutover does not wait for free space on the source datastore. Free space there (or lower the floor in Settings), then cut over again",
	unheard:  "the source datastore " + spaceguard.ShortText,
}

// spaceParts: a copy that compared at least this part of its plan more than
// every copy before it gets on. There can be no more than so many of them
// before the machine is through. A first value.
const spaceParts = 20

// countSpaceTries sets how many tries j has had when its last copy ended for
// want of free space on its source's storage. plan: what that copy had set out to
// compare (0: not known).
//
// A copy that got on starts the count again. The first copy of a large VM on a
// volume without much room is ended every few hours, its snapshot goes, the
// space is back, and the next copy goes on from there: after the seventh such
// part it was given up, and the waits before had grown to 8 hours, although
// nothing was missing any more.
//
// One that did not get on counts with those before it, also when it waited for
// something else in between (scheduleWait starts the count of each kind again).
// Without a record of what was written each part reads the source from the first
// block to the same place, and Hyper-V can be merging the file of its checkpoint
// when the next is due: that machine would read its source for ever, and
// "waits" is all that its row would say. m.mu held.
func (j *Job) countSpaceTries(plan int64) {
	last := len(j.Passes) - 1
	var far int64 // how far the copies since the last good one had come
	for i := last - 1; i >= 0 && !j.Passes[i].OK; i-- {
		if c := j.Passes[i].Compared; c > far {
			far = c
		}
	}
	j.RetryNo, j.RetryWhy = 0, retryWhySpace
	if plan > 0 && j.Passes[last].Compared-far >= plan/spaceParts {
		return
	}
	for i := last; i > 0 && j.Passes[i].Retry > 0 && !j.Passes[i].OK; i-- {
		if spaceShort(j.Passes[i-1].Error) {
			j.RetryNo = j.Passes[i].Retry // the try that followed the one before for this reason
			return
		}
	}
}

// scheduleSpaceRetry runs after a copy that was refused, or ended, because
// its source datastore is short of free space. m.mu held.
func (m *Manager) scheduleSpaceRetry(j *Job, final bool, errText string) {
	m.scheduleWait(j, spaceWait, final, errText)
}

// spaceShort: was a copy refused or ended by the reader's look at its
// source datastore? The reason crosses the node's report as text.
func spaceShort(errText string) bool { return spaceguard.IsShort(errText) }
