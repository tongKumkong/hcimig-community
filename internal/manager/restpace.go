package manager

// How often a platform is asked while nothing is copied.
//
// A VM that is read through its platform has a reader of its own, and that looks
// at the VM again while it waits: a disk that was added is known before the VM's
// migration is made. Each reader did so every five minutes, whoever else did. A
// thousand VMs kept in sync were three looks a second for as long as they were in
// the list, and an SCP takes one to three seconds to answer one (the lab,
// 2026-12-27: one ran out of memory, with hcimig at a sixth of its working time).
//
// Now the readers of one connection share a pace: one look in restGap for all of
// them together, wherever they run: on the manager, on a collector, on a Hyper-V
// host. The manager counts them, and says with each poll how long one of them
// waits between two looks that nobody asked for. A look that somebody waits for
// (CmdInventoryNow, or a copy that was refused for its disks) comes at once.
//
// The manager has questions of its own, each about one new VM: is the tools image back
// in its drive, do its guest tools run by now, is one that was off on again. A thousand
// machines that wait for their cutover on an SCP were 30,000 such questions an hour.
// Now one that is due stands in a row at its platform, and there too one in restGap is
// asked, and none while the platform still owes an answer to those of an earlier round.
// First comes the one that has waited longest for its kind: somebody may just have
// started the VM that was off, and a tools image will do every hour. So a thousand of
// the one kind do not keep the other waiting for hours. What somebody waits for (a
// cutover, the first minutes after it, a report that was opened) does not stand in the
// row. Where sources are read and new VMs are made through one connection, the readers
// and the row have half of the pace each.

import (
	"sort"
	"time"

	"hcimig/internal/vmware"
)

const (
	restGap = 10 * time.Second // between two questions to one platform that nobody waits for
	lookGap = 5 * time.Minute  // between two looks of one reader, at least
	// restAtOnce: so many come at once where nothing was asked for a minute. A few
	// machines do not notice the row.
	restAtOnce = 6
)

// restRow: the manager's questions that wait at one platform.
type restRow struct {
	credit float64   // how many may be asked now; below 0 after one that was several
	at     time.Time // when that was counted
	due    map[string]*restWait
	turn   map[string]bool // whose turn it is in this round
	asking int             // not answered yet
	owes   bool            // some of them were asked in an earlier round
}

type restWait struct {
	since, seen time.Time
	may         time.Duration // how long it can well wait
}

// waited: how many times as long as it can well wait.
func (w *restWait) waited(now time.Time) float64 {
	return float64(now.Sub(w.since)) / float64(w.may+1)
}

// looksThrough: n is a reader that looks at its VM through the VM's platform.
func looksThrough(n *Node) bool {
	return readThrough(n) && n.Kind == "agent" && (n.Machine == nil || !n.Machine.BootImage)
}

// restTick counts the readers of each connection, and says whose turn it is in the
// platforms' rows. Called first in the scheduler's round. m.mu held.
func (m *Manager) restTick() {
	m.lookers = map[string]int{}
	for _, n := range m.Nodes {
		if looksThrough(n) && n.online() {
			m.lookers[n.Conn]++
		}
	}
	now := m.now()
	for plat, r := range m.rest {
		gap := restGap
		if m.lookersFill(plat) {
			gap *= 2
		}
		if r.credit += float64(now.Sub(r.at)) / float64(gap); r.credit > restAtOnce {
			r.credit = restAtOnce
		}
		var row []string
		for what, w := range r.due {
			if !w.seen.Before(r.at) {
				row = append(row, what)
			} else if now.Sub(w.seen) > time.Minute {
				delete(r.due, what) // not due any more
			}
		}
		sort.Slice(row, func(i, k int) bool {
			a, b := r.due[row[i]].waited(now), r.due[row[k]].waited(now)
			return a > b || a == b && row[i] < row[k]
		})
		r.at, r.turn, r.owes = now, map[string]bool{}, r.asking > 0
		for i := 0; i < len(row) && float64(i) < r.credit; i++ {
			r.turn[row[i]] = true
		}
		if len(r.due) == 0 && r.credit == restAtOnce && !r.owes {
			delete(m.rest, plat)
		}
	}
}

// restTurn: what is due at the platform, can well wait for so long, and is so many
// questions to it; whether it is asked now. If so, restOver follows its answer; if not, it
// stands in the row, and comes again in the next round. m.mu held.
func (m *Manager) restTurn(plat, what string, may time.Duration, questions int) bool {
	now := m.now()
	r := m.rest[plat]
	if r == nil {
		if m.rest == nil {
			m.rest = map[string]*restRow{}
		}
		r = &restRow{credit: restAtOnce, at: now, due: map[string]*restWait{}}
		m.rest[plat] = r
	}
	if !r.owes && (r.turn[what] || len(r.due) == 0 && r.credit > 0) {
		delete(r.turn, what)
		delete(r.due, what)
		r.credit -= float64(questions)
		r.asking++
		return true
	}
	w := r.due[what]
	if w == nil {
		w = &restWait{since: now}
		r.due[what] = w
	}
	w.seen, w.may = now, may
	return false
}

// restOver: the platform answered one of them, or gave none in time. plat "": it did not
// stand in a row. m.mu held.
func (m *Manager) restOver(plat string) {
	if r := m.rest[plat]; r != nil && r.asking > 0 {
		r.asking--
	}
}

// restPlat: the platform that the new VM of j is on. Several destinations may be on one.
// m.mu held.
func (m *Manager) restPlat(j *Job) string {
	if d := m.Dests[j.Destination]; d != nil {
		if p := orText(d.Params["connection"], d.Params["url"]); p != "" {
			return p
		}
	}
	return "destination " + j.Destination
}

// lookersFill: the readers of a connection are so many that they have to share its pace.
// m.mu held.
func (m *Manager) lookersFill(conn string) bool {
	return time.Duration(m.lookers[conn])*restGap >= lookGap
}

// lookEvery: for how many seconds node id leaves its VM alone after a look, unless
// one is asked for. 0: it reads none through a platform.
func (m *Manager) lookEvery(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if !looksThrough(n) {
		return 0
	}
	gap := time.Duration(m.lookers[n.Conn]) * restGap
	if !m.lookersFill(n.Conn) {
		gap = lookGap
	} else if r := m.rest[n.Conn]; r != nil && len(r.due) > 0 {
		gap *= 2
	}
	if c := m.Conns[n.Conn]; c != nil && c.Kind == "vsphere" && gap >= vmware.SessionIdle {
		gap *= 2 // its session is over by then: each look is two questions, the first to sign in
	}
	return int(gap / time.Second)
}
