package manager

import (
	"fmt"

	"hcimig/internal/trace"
)

// Several disks of one machine at a time.
//
// A copy that goes through whole disks finds out by itself how many of them it reads
// at once: one more as long as that brings clearly more and costs its source nothing
// (transfer/sidepace.go). It sees only itself, though. Beside other copies on the same
// host or link it gets a larger share with every disk, also where the whole has nothing
// more to give. So the manager says how many it may read, in the answer to its reports
// (ReportAnswer), by one rule: at every gate of the copy (queue.go) each disk counts
// like a copy of its own.
//
//   - A number that a person set holds for the disks too.
//   - One disk where a machine waits for its turn, or one more copy is being tried: the
//     next place is for another machine, and what the manager measures (pace.go) is
//     copies of one disk each.
//   - No more than the number found where one more copy was found to be too many, or the
//     host got slower, until the next try.
//   - Else a host may go up to its ceiling. So may a datastore and a site, once their
//     copies hardly wait for them (paceflow.go); until then the number found holds.
//
// A cutover is not held back, as everywhere. An agent that never hears a number, from
// an older manager, reads one disk after another.

const (
	// copyDisks: so many disks a copy reads at once at the most (transfer/side.go).
	copyDisks = 4
	// scpDisks: the same for all copies that read from one SCP. It serves ten disks of a
	// datastore at once, to everybody, and refuses more.
	scpDisks = 8
)

// ReportAnswer is what the manager says to a report.
type ReportAnswer struct {
	OK bool `json:"ok"`
	// DisksAtOnce: the copy may read so many disks at once from now on; 0: nothing new.
	DisksAtOnce int `json:"disks_at_once,omitempty"`
	// Speed: how fast the copy goes from now on (timeshare.go); nil: as it was told.
	Speed *CopySpeed `json:"speed,omitempty"`
}

// reportAnswer: r was taken.
func (m *Manager) reportAnswer(r *Report) ReportAnswer {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := ReportAnswer{OK: true}
	if j := m.Jobs[r.Job]; j != nil && r.Progress != nil && r.Pass == j.PassNo {
		a.DisksAtOnce, a.Speed = j.disksAtOnce, m.speedSays(j)
	}
	return a
}

// severalDisks: the running copy of j reads more than one disk at this moment, and how
// many; else 0.
func (j *Job) severalDisks() int {
	if p := j.Progress; p != nil && p.AtOnce > 1 {
		return p.AtOnce
	}
	return 0
}

// diskTick says for each running copy how many disks it may read at once. m.mu held.
func (m *Manager) diskTick() {
	var run []*Job
	copies, line := map[string]int{}, map[string]bool{}
	for _, j := range m.Jobs {
		if j.QueuedAt != nil && !j.Paused && !m.notThere(j) {
			line[j.queueKey] = true
		}
		if !running(j) {
			continue
		}
		run = append(run, j)
		for _, k := range m.diskGates(j) {
			if g := gateKind(k); g != gateWave && g != gateSpeed || j.State == "syncing" { // (noFinals)
				copies[k]++
			}
		}
	}
	for _, j := range run {
		if n := m.Nodes[j.SourceNode]; n == nil || n.Machine == nil || len(n.Machine.Disks) < 2 {
			continue
		}
		most, why := copyDisks, ""
		if j.State == "syncing" && !m.goesFirst(j) {
			for _, k := range m.diskGates(j) {
				n, says := 1, "a machine waits for its turn at "+gateLabel(k)
				if !line[k] {
					room := m.diskRoom(k)
					n, says = room/copies[k], fmt.Sprintf("%s has room for %d, and %d %s there", gateLabel(k), room, copies[k], plural(copies[k], "copy runs", "copies run"))
				}
				if n < 1 {
					n = 1
				}
				if n < most {
					most, why = n, says
				}
			}
		}
		if was := j.disksAtOnce; was != most && (was > 0 || why != "") {
			msg := fmt.Sprintf("this copy may read up to %d %s at once from now on", most, plural(most, "disk", "disks"))
			if why != "" {
				msg += ": " + why
			}
			m.jt(j).Event(trace.Debug, "copy.pace", msg, trace.F{"disks_at_once": most})
		}
		j.disksAtOnce = most
	}
}

// diskGates: the gates of j's copy, and the SCP that it reads from. m.mu held.
func (m *Manager) diskGates(j *Job) []string {
	src := m.Nodes[j.SourceNode]
	g := m.gatesOf(j, src)
	if src != nil && src.Machine != nil && src.Machine.Platform == "scp" {
		g = append(g, scpPre+src.Conn)
	}
	return g
}

// diskRoom: so many disks may be read at once through a gate at which no machine waits.
// m.mu held.
func (m *Manager) diskRoom(key string) int {
	if gateKind(key) == gateSCP {
		return scpDisks
	}
	limit, hp := m.gateLimit(key), m.pace[key]
	switch {
	case fixedGate(key) || perHost(key) && !m.paceAuto():
		return limit
	case hp != nil && (hp.probe != nil || hp.note != nil && hp.note.Kind != "kept" && m.now().Before(hp.next)):
		return limit
	case flowGate(key) && (hp == nil || !hp.roomy):
		return limit
	}
	return m.gateCeil(key)
}
