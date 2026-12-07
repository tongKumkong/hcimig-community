package manager

import (
	"fmt"
	"sort"
	"strings"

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
// machine itself now looks again every few minutes while no copy runs and
// sends the inventory with its next poll when anything in it changed.
//
// noteMachine takes it. The machine's kind does not change this way: a
// platform other than the one it enrolled with is not taken (that is a
// different program talking), nor is a machine that turns from "started
// from the hcimig image" into a running system or back.
func (m *Manager) noteMachine(id, secret string, mc *inventory.Machine) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || !eq(secret, n.Secret) || n.Kind != "agent" || n.Via != "" || n.Machine == nil || mc == nil {
		return
	}
	old := n.Machine
	if mc.Platform != old.Platform || mc.BootImage != old.BootImage || len(mc.Disks) == 0 {
		return
	}
	n.Machine = mc
	// What changed is said the way the machine's migration reads it: one
	// that turns its software RAID into plain disks speaks of the plain
	// disks, not of sets "copied with their disks".
	job := m.Jobs[n.JobID]
	if job != nil && job.State == "done" {
		job = nil
	}
	was, is := jobMachine(job, old), jobMachine(job, mc)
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
		job.addLog(clip(msg, 900))
		m.jt(job).Log(trace.Event{Level: trace.Warn, Step: "inventory", Ph: trace.PhOK, Msg: clip(msg, 900), F: trace.F{"node": n.Name, "node_id": n.ID, "plan_gone": true}})
		m.save()
		return
	}
	if len(added)+len(gone) == 0 && disksNow == disksBefore {
		return // something small (free space, an address): kept, not said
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
	m.save()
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
