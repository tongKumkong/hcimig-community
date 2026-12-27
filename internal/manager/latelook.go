package manager

// Machines that a report would ask a person about are looked at again.
//
// The check after a cutover listens for a day at most, and the platform is asked about
// its guest tools only where hcimig had set their install up. A new VM that came up
// later (it checked its disks for hours, somebody started it the next morning), and
// tools that somebody installed by hand, stayed in every report as something to do,
// until a person ticked them off: work that hcimig can spare them (the owner,
// 2026-12-26). So the platform is asked again, once a day and when somebody opens the
// report.
//
// Only what the platform sees inside the new VM counts, never an answer at its address:
// days later the old machine may be the one that answers there. And only good news
// counts: nobody is woken for a machine that was cut over long ago.

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
)

var (
	lateEvery = 24 * time.Hour  // between two such questions about one machine
	lateSoon  = 2 * time.Minute // ... while somebody looks at the report, at least
	lateMost  = 50              // machines of one destination in one round
	// lateWanted: how long the others of a long report can well wait for their turn.
	lateWanted = time.Hour
)

// lateDue: the platform is to be asked about j again. m.mu held.
func (m *Manager) lateDue(j *Job, now time.Time) bool {
	if j.State != "done" || j.VM == nil || j.VM.ID == "" || j.toolsAsking || now.Sub(j.toolsAsked) < lateEvery {
		return false
	}
	switch j.Tools {
	case "running", "vm-gone":
		return false
	case "waiting":
		return j.ToolsSince != nil && now.Sub(*j.ToolsSince) > toolsStopAfter // until then toolsTick asks
	}
	// A person who marked the tools as done does not want them, or has them; whether
	// the system is up is still a question then.
	pending := j.Check == nil || j.Check.State == checkPending
	return pending || markOf(j.Marks, "tools.install") == nil && markOf(j.Marks, "tools.look") == nil
}

// lateAsk: somebody looks at the report of these machines: the platform is asked about them
// now, about the first lateMost of many at once and about the others one after the other
// (restTurn). The page reads its report again and again while it is open, perhaps on a
// screen on the wall: the more machines, the longer until one of them is asked about anew.
func (m *Manager) lateAsk(ids []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now, again, n := m.now(), time.Duration(len(ids))*restGap, 0
	if again < lateSoon {
		again = lateSoon
	}
	for _, id := range ids {
		j := m.Jobs[id]
		if j == nil || j.toolsAsking || now.Sub(j.toolsAsked) <= again || now.Sub(j.toolsWant) <= again {
			continue
		}
		j.toolsAsked, j.toolsWant, j.toolsNow = time.Time{}, now, n < lateMost
		n++
	}
}

// lateWants: a machine of a report whose open points the platform's word can close.
func lateWants(pts []reportPoint) bool {
	for _, p := range pts {
		if p.Mark == nil && (isUp(p.Key) || p.Key == "tools.install" || p.Key == "tools.look") {
			return true
		}
	}
	return false
}

// lateAnswer takes the platform's word about a machine that is not waited for. m.mu held.
func (m *Manager) lateAnswer(j *Job, running bool, err error) {
	if j.State != "done" || j.VM == nil || j.Tools == "running" || j.Tools == "vm-gone" {
		return
	}
	now := time.Now()
	ts := now.UTC().Format(checkTime)
	f := trace.F{"vmid": j.VM.ID, "late": true}
	switch {
	case vmGone(err):
		j.Tools = "vm-gone"
		j.logStep(trace.Info, "tools.vm-gone", "", fmt.Sprintf("the platform no longer has the new VM %q (asked %s): it was deleted or moved there. It is not asked about any more", j.VM.Name, ts), f)
	case err == nil && running:
		j.Tools, j.ToolsSeen = "running", &now
		j.logStep(trace.Info, "tools.running", trace.PhOK, fmt.Sprintf("the platform reports its guest tools from inside the new VM %q (looked again %s)", j.VM.Name, ts), f)
		m.checkForWord(j)
		m.checkUp(j, "the platform reports its guest tools from inside the VM (seen "+ts+")")
	default:
		return // nothing new
	}
	m.save()
}
