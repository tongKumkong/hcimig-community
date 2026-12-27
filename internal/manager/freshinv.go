package manager

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// An agent's inventory, kept fresh.
//
// An agent takes its inventory when it starts and sends it with its
// enrolment. What the pre-check of a new job says came from there, so a
// machine whose RAID set lost a member an hour ago was still called whole,
// and a disk added since was not listed, until somebody restarted the agent
// (the lab, 2026-12-06: an md set marked failed, the job made right after
// said "2 of 2 members ... state active"). An agent that runs in the
// machine itself, and a reader of a VM through its platform, now look again
// every few minutes while no copy runs and send the inventory with the next
// poll when anything in it changed.
//
// noteMachine takes it. The machine's kind does not change this way: a
// platform other than the one it enrolled with is not taken (that is a
// different program talking), nor is a machine that turns from "started
// from the hcimig image" into a running system or back.
func (m *Manager) noteMachine(id, secret string, mc *inventory.Machine) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	// A reader started by a collector (Via) is taken too: it reads a VM
	// through its platform, and a disk added to that VM must be known when
	// the job is made (the lab, 2026-12-10: the new VM got one disk of two).
	if n == nil || !m.secretOK(n, secret) || n.Kind != "agent" || n.Machine == nil || mc == nil {
		return
	}
	old := n.Machine
	if mc.Platform != old.Platform || mc.BootImage != old.BootImage || len(mc.Disks) == 0 {
		return
	}
	mc = programsKept(old, seenOS(n, m.memorySeen(n, mc)))
	n.Machine, n.InvAt = mc, time.Now()
	m.invArrived(n.ID)
	// What changed is said the way the machine's migration reads it: one
	// that turns its software RAID into plain disks speaks of the plain
	// disks, not of sets "copied with their disks".
	job := m.Jobs[n.JobID]
	if job != nil && job.State == "done" {
		job = nil
	}
	m.usbStays(job, old, mc)
	was, is := jobMachine(job, old), jobMachine(job, mc)
	if m.memoryFollows(job, was, is) {
		defer m.save()
	}
	if m.restartWaitSaid(job, was.RestartWaitSince, is.RestartWaitSince) {
		defer m.save()
	}
	if m.takeAttached(job, n, false) {
		defer m.save()
	}
	if m.takeStandIns(job, n) {
		defer m.save()
	}
	if m.lookStart(job) {
		defer m.save()
	}
	if job != nil && job.State != "cutover" && !reflect.DeepEqual(was.NICs, is.NICs) {
		m.sayNets(job)
		defer m.save()
	}
	// Each copy takes the roles too (startPass). Until the next one the Cut over dialog, a
	// planned cutover and the machines that stand in for this one go by them.
	if job != nil && job.State != "cutover" && job.SourceHold == nil && !reflect.DeepEqual(old.Roles, mc.Roles) {
		m.rolesFromSource(job, n, false)
		defer m.save()
	}
	added, gone := notesDiff(was.Notes, is.Notes)
	disksNow, disksBefore := diskNames(is), diskNames(was)
	planGone := ""
	if job != nil && job.Plain {
		_, moved, err := jobPlain(job, mc)
		if err != nil {
			if _, _, before := jobPlain(job, old); before == nil {
				planGone = err.Error()
			}
		} else if _, was, _ := jobPlain(job, old); len(moved) > 0 && strings.Join(moved, "|") != strings.Join(was, "|") {
			// Not a change of what is copied, but said: the names in this
			// machine's record are those of the day it was set up.
			msg := fmt.Sprintf("source %q numbers its RAID sets otherwise than when this migration was set up (a restart does that): %s. The migration follows each set by its own id and keeps its names for them; nothing to do", n.Name, strings.Join(moved, "; "))
			job.addLog(clip(msg, 900))
			m.jt(job).Log(trace.Event{Level: trace.Info, Step: "inventory", Ph: trace.PhOK, Msg: clip(msg, 900), F: trace.F{"node": n.Name, "node_id": n.ID, "sets_renumbered": true}})
			defer m.save()
		}
	}
	if planGone != "" {
		// Said whatever else changed: the next copy will stop on it.
		msg := fmt.Sprintf("source %q no longer offers its software RAID as the plain disks this migration was set up with: %s. The next copy stops with this reason and changes nothing; put the set back as it was, or remove this machine and set it up again", n.Name, planGone)
		m.logEvent(job, clip(msg, 900), trace.Event{Level: trace.Warn, Step: "inventory", Ph: trace.PhOK, Msg: clip(msg, 900), F: trace.F{"node": n.Name, "node_id": n.ID, "plan_gone": true}})
		m.save()
		return
	}
	if job != nil && m.encryptedSeen(job, was, is) {
		defer m.save()
	}
	if len(added)+len(gone) == 0 && disksNow == disksBefore {
		// Something small (free space, an address): kept, not said. A job
		// refused for its disks is still told when they fit again: the
		// disk added and removed between two looks was never in the record
		// (the lab, 2026-12-11), so "no change" can be the way back.
		if job != nil {
			m.diskSetFitsAgain(job, n, is)
		}
		return
	}
	f := trace.F{"node": n.Name, "node_id": n.ID, "notes_new": added, "notes_gone": gone}
	msg := fmt.Sprintf("source %q reports a changed inventory", n.Name)
	if disksNow != disksBefore {
		msg += fmt.Sprintf(": its disks are now %s (before: %s)", disksNow, disksBefore)
		f["disks"], f["disks_before"] = disksNow, disksBefore
	}
	if len(added) > 0 {
		msg += "; new: " + strings.Join(added, " | ")
	}
	if len(gone) > 0 {
		msg += fmt.Sprintf("; %d earlier note(s) no longer apply", len(gone))
	}
	lt := m.tr
	if job != nil {
		// A machine that waits for its copy or its cutover: its record
		// says what changed on the source meanwhile.
		lt = m.jt(job)
		job.addLog(clip(msg, 900))
	}
	lt.Log(trace.Event{Level: trace.Info, Step: "inventory", Ph: trace.PhOK, Msg: clip(msg, 900), F: f})
	if job != nil {
		m.diskSetFitsAgain(job, n, is)
	}
	m.save()
}

// encryptedSeen: encrypted volumes that the source's inventory names now
// and did not before are said as lines of the machine's check before
// starting, once, as when the job was set up. A reader through the
// platform learns them only when a copy opens the disks (cmd/hcimig,
// withSeen): the lab (2026-12-11, Hyper-V) heard of BitLocker first at the
// cutover. job's disks only. Whether anything was said. m.mu held.
func (m *Manager) encryptedSeen(j *Job, was, is *inventory.Machine) bool {
	before := map[string]string{}
	for _, d := range was.Disks {
		before[d.Name] = d.Encrypted
	}
	said := false
	for _, d := range is.Disks {
		if d.Encrypted == "" || d.Encrypted == before[d.Name] || len(j.Disks) > 0 && !containsFold(j.Disks, d.Name) {
			continue
		}
		// Compared with what the record said last of this disk, not with
		// any earlier line: locked, suspended and locked again says the
		// last word (the lab, release 148: the record ended on
		// "suspended" after a resume). A reader started again that finds
		// the same word says nothing.
		last, known := j.EncSaid[d.Name]
		if known && last == d.Encrypted {
			continue
		}
		prev := map[string]bool{}
		if known {
			pd := d
			pd.Encrypted = last
			for _, l := range encryptedLines(is, pd) {
				prev[l] = true
			}
		}
		if j.EncSaid == nil {
			j.EncSaid = map[string]string{}
		}
		j.EncSaid[d.Name] = d.Encrypted
		for _, l := range encryptedLines(is, d) {
			if prev[l] || !known && logHolds(j, "preflight: "+l) {
				continue // said already: unchanged, or (a record from before EncSaid) somewhere in the log
			}
			m.logEvent(j, "preflight: "+l, trace.Event{Level: trace.Warn, Step: "preflight", Msg: "preflight: " + l, F: trace.F{"encrypted": d.Encrypted, "disk": d.Name, "seen_by": "copy"}})
			said = true
		}
	}
	return said
}

// encryptedFromCopy takes what a copy's opening of the disks found
// encrypted (Report.SourceEncrypted) into the source's record and says it
// as encryptedSeen does, when the copy starts instead of after it. m.mu
// held.
func (m *Manager) encryptedFromCopy(j *Job, n *Node, enc map[string]string) {
	if n.Machine == nil || j.State == "done" {
		return
	}
	old := n.Machine
	nm := *old
	nm.Disks = append([]inventory.Disk(nil), old.Disks...)
	changed := false
	for i, d := range nm.Disks {
		if e := enc[d.Name]; e != "" && e != d.Encrypted {
			nm.Disks[i].Encrypted, changed = e, true
		}
	}
	if !changed {
		return
	}
	n.Machine = &nm
	if m.encryptedSeen(j, jobMachine(j, old), jobMachine(j, &nm)) {
		m.save()
	}
}

// logHolds: is msg a line of j's log already (whatever its time)?
func logHolds(j *Job, msg string) bool {
	msg = trace.Redact(msg)
	for _, l := range j.Log {
		if strings.HasSuffix(l, " "+msg) {
			return true
		}
	}
	return false
}

// notesDiff: the notes that are new and those that are gone. Notes that
// differ only in their figures (free space left, a count) are one note.
func notesDiff(before, now []string) (added, gone []string) {
	key := func(s string) string {
		// A RAID set that runs normally goes between these states with
		// every write (seen on the lab: "write-pending", then "clean"):
		// that is not a change worth a line.
		for _, st := range []string{"state clean", "state write-pending", "state active-idle", "state read-auto"} {
			s = strings.ReplaceAll(s, st, "state active")
		}
		return strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return -1
			}
			return r
		}, s)
	}
	was, is := map[string]bool{}, map[string]bool{}
	for _, s := range before {
		was[key(s)] = true
	}
	for _, s := range now {
		is[key(s)] = true
		if !was[key(s)] {
			added = append(added, s)
		}
	}
	for _, s := range before {
		if !is[key(s)] {
			gone = append(gone, s)
		}
	}
	return added, gone
}

// diskNames: "sda 40.0 GiB, sdb 8.0 GiB", in the order of their names.
func diskNames(mc *inventory.Machine) string {
	var out []string
	for _, d := range mc.Disks {
		out = append(out, fmt.Sprintf("%s %d MiB", d.Name, d.Size>>20))
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// A fresh look before a job is made.
//
// A reader through a platform looks at its VM again every few minutes
// (cmd/hcimig/invwatch.go): a job made within those minutes of a disk
// being added to the VM was made from the old record, and its new VM got
// too few disks. Before a job is made for such a source, the manager asks
// its reader to look now and waits for the answer a short while
// (freshLookWait); the job is made from what it says. A reader that does
// not answer in time, or is older than this order: the job is made as
// before, and its record says when the disks were last seen.

// CmdInventoryNow is the order to look at once; KnowsInventoryNow is how a
// reader says it takes it.
const (
	CmdInventoryNow   = "inventory-now"
	KnowsInventoryNow = "inventory-now"
)

// freshLookWait bounds the wait; freshLookAge: an inventory younger than
// this is not asked for again (a reader that just enrolled).
var (
	freshLookWait = 15 * time.Second
	freshLookAge  = 30 * time.Second
)

// invArrived wakes whoever waits for node id's inventory. m.mu held.
func (m *Manager) invArrived(id string) {
	for _, ch := range m.invWait[id] {
		close(ch)
	}
	delete(m.invWait, id)
}

// freshLook asks the reader of source id for a look at its VM before a job
// is made for it, and returns the line for the job's record when the job
// is made from an older look ("" = from a fresh one, or not a reader).
// Not under m.mu: it waits.
func (m *Manager) freshLook(id string) string {
	m.mu.Lock()
	n := m.Nodes[id]
	if n == nil || n.Kind != "agent" || n.Machine == nil || n.Machine.BootImage || n.VMRef == "" || !n.online() {
		m.mu.Unlock()
		return ""
	}
	if !n.InvAt.IsZero() && time.Since(n.InvAt) < freshLookAge {
		m.mu.Unlock()
		return ""
	}
	seen := n.InvAt
	if !contains(n.Knows, KnowsInventoryNow) {
		m.mu.Unlock()
		return lastSeenLine(seen, "its reader is older than this order to look again")
	}
	ch := make(chan struct{})
	if m.invWait == nil {
		m.invWait = map[string][]chan struct{}{}
	}
	m.invWait[id] = append(m.invWait[id], ch)
	m.enqueue(n, Command{Cmd: CmdInventoryNow})
	m.mu.Unlock()
	t := time.NewTimer(freshLookWait)
	defer t.Stop()
	select {
	case <-ch:
		return ""
	case <-t.C:
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.invWait[id]
	for i, c := range w {
		if c == ch {
			m.invWait[id] = append(w[:i:i], w[i+1:]...)
			break
		}
	}
	if len(m.invWait[id]) == 0 {
		delete(m.invWait, id)
	}
	select {
	case <-ch:
		return "" // it came while the lock was being taken
	default:
	}
	return lastSeenLine(n.InvAt, fmt.Sprintf("its reader did not answer a fresh look within %s", freshLookWait))
}

func lastSeenLine(at time.Time, why string) string {
	when := "an unknown time"
	if !at.IsZero() {
		when = at.UTC().Format("2006-01-02 15:04:05 MST")
	}
	return "the source's disks are as its reader last saw them, at " + when + " (" + why + "): a disk added to the VM since then is not in this migration. Its reader looks again every few minutes and the record says it when the disks changed"
}
