package manager

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
)

// A datastore, or the link of a site, that its copies hardly wait for.
//
// How many copies at once such a gate takes is found by trying (pace.go): the
// running ones are measured together, one more is let in, and it stays when the total grows
// clearly and nothing gets slower. That says nothing where the copies are held back by
// something else. On the lab (2026-12-25) three copies of slow sources spent less than a
// hundredth of their time waiting for the datastore; the number had gone from four down
// to three because the milliseconds per MiB had doubled from next to nothing, and seven
// machines stood in the line of a storage that had nothing to do. And copies that come
// and go, a fleet that is kept in sync, are never measured that way: every start and
// every end begins the measurement anew.
//
// So the manager also adds up for which part of their time the copies of a gate wait for
// it, whichever copies they are:
//
//   - Less than a fifth, in a window in which the gate was full and a machine stood in its
//     line: it takes one more, and so on with every such window, up to the ceiling. No
//     total has to grow for that.
//   - Half or more: what came on top of the number found by trying is taken back. Copies
//     that run go on; new ones wait until enough have ended.
//   - A copy of whole disks takes such a place only after a window that began when the one
//     before it was well under way. Else a wave of first copies would take at once all
//     the places that a night of small copies had earned.
//
// "Slower than before" (pace.go) counts for such a gate only while it is waited for, and
// never takes it below the number it begins with: how long a MiB takes goes by what is in
// it as well.
//
// The platform hosts that are read from are left out: they are production, begin with one
// copy, and also bear what a copy does beside its reading (a snapshot).

const (
	flowIdle = 0.2 // a gate waited for less than this part of the time holds nobody back
	flowBusy = 0.5
)

var (
	flowWindow = 45 * time.Second
	flowYoung  = 3 * time.Minute  // so long a copy of whole disks may prepare itself
	flowLull   = 10 * time.Second // between two reports of a copy that is at work
)

// paceFlow is what the manager has seen of one datastore or site. In memory.
type paceFlow struct {
	extra   int       // copies at once on top of hostPace.Limit
	idleAt  time.Time // the last window that says "hardly waited for"
	wholeAt time.Time // the last start of a copy of whole disks on top of Limit
	share   float64   // of the last window that says something, and its end
	shareAt time.Time
	roomy   bool      // its copies hardly waited for it: each may read several disks at once (diskpace.go) ...
	tight   time.Time // ... which was too much: not again before

	flowAt, flowFrom time.Time // the last look; the start of the window
	flowFull         time.Duration
	flowFresh        bool // at the last look a copy of whole disks was not under way yet
	flows            map[string]*flowCopy
}

// flowCopy is one copy in one window.
type flowCopy struct {
	last, sum [3]int64 // bytes, ms of all its work, ms of it that waited for the gate
	wall      float64  // ms it was there
	atWork    float64  // ms of these in which its counts moved
	movedAt   time.Time
	pass      int
	since     time.Time // the first look at this pass
	here      bool
	copying   bool // it is in the middle of its disks
	odd       bool // its counts went backwards (it is read another way now)
}

func flowGate(key string) bool {
	k := gateKind(key)
	return k == gateStore || k == gateSite
}

// flowCounts: what j's copies have done so far, and how long they waited for the gate.
func flowCounts(key string, j *Job) [3]int64 {
	return [3]int64{j.paceScan, j.paceWorkMS, paceMetric(key, j)[1]}
}

// readsAll: the next copy of j compares whole disks. m.mu held.
func readsAll(j *Job) bool { return memoReads(j.Memo) == "all" }

// flowTakes: gate key has room for one more than the running ones; does it take j's copy
// now? m.mu held.
func (m *Manager) flowTakes(j *Job, key string, running int) bool {
	hp := m.pace[key]
	return hp == nil || !flowGate(key) || running < m.paceLimit(key) || !readsAll(j) || hp.idleAt.After(hp.wholeAt)
}

// flowStarted: a copy of j starts. m.mu held.
func (m *Manager) flowStarted(j *Job, src *Node) {
	if !readsAll(j) {
		return
	}
	for _, k := range m.gatesOf(j, src) {
		if hp := m.pace[k]; hp != nil && flowGate(k) && len(m.runningAt(k, j)) >= m.paceLimit(k) {
			hp.wholeAt = m.now()
		}
	}
}

// flowTick looks at the copies js that run through gate key now. m.mu held.
func (m *Manager) flowTick(key string, hp *hostPace, js []*Job, now time.Time) {
	if !flowGate(key) {
		return
	}
	f := &hp.paceFlow
	dt := now.Sub(f.flowAt)
	if f.flows == nil || dt < 0 || dt > flowWindow {
		*f = paceFlow{extra: f.extra, idleAt: f.idleAt, wholeAt: f.wholeAt, tight: f.tight, flowFrom: now, flows: map[string]*flowCopy{}}
		dt = 0
	}
	f.flowAt = now
	ms, here := dt.Seconds()*1000, 0
	for id, c := range f.flows {
		if !c.here {
			continue
		}
		here++
		c.here = false
		c.wall += ms
		if j := m.Jobs[id]; j != nil {
			cur := flowCounts(key, j)
			for i := range cur {
				if d := cur[i] - c.last[i]; d != 0 {
					c.movedAt = now
					c.sum[i] += d
					c.odd = c.odd || d < 0
				}
			}
			c.last = cur
		}
		if now.Sub(c.movedAt) <= flowLull {
			c.atWork += ms
		}
	}
	limit := m.gateLimit(key)
	if here >= limit {
		f.flowFull += dt
	}
	final, fresh := false, false
	for _, j := range js {
		c := f.flows[j.ID]
		if c == nil {
			c = &flowCopy{last: flowCounts(key, j)}
			f.flows[j.ID] = c
		}
		if c.since.IsZero() || c.pass != j.PassNo {
			c.pass, c.since = j.PassNo, now
		}
		p := j.Progress
		c.here, c.copying = true, p != nil && (p.Phase == "syncing" || p.Phase == "hashing") && p.TotalDone < p.TotalSize
		if n := len(j.Passes); n > 0 && j.Passes[n-1].CompareAll && now.Sub(c.since) < flowYoung && (p == nil || p.TotalDone < paceMinBytes) {
			fresh = true
		}
		final = final || j.State == "cutover" || j.final
	}
	if f.flowFresh && !fresh {
		f.flowBegin(now) // all are under way now: seen from here
		return
	}
	f.flowFresh = fresh
	took := now.Sub(f.flowFrom)
	if took < flowWindow {
		return
	}
	share, known := f.waited()
	full := f.flowFull >= took*9/10
	f.flowBegin(now)
	f.flowFresh = fresh
	if !known {
		return
	}
	f.share, f.shareAt = share, now
	fields := trace.F{"gate": gateLabel(key), "copies": len(js), "waited_percent": int(share*100 + 0.5), "at_once": limit}
	if share >= flowBusy && f.roomy {
		f.roomy, f.tight = false, now.Add(paceBackoff)
	}
	switch {
	case share >= flowBusy && f.extra > 0:
		f.extra = 0
		m.tr.Event(trace.Info, "copy.pace", fmt.Sprintf("the copies on %s waited for it %.0f%% of their time: those that run go on, and new ones wait until fewer than %d run", gateLabel(key), share*100, m.gateLimit(key)), fields)
	case share < flowIdle && !fresh:
		f.idleAt, f.roomy = now, !now.Before(f.tight)
		if full && !final && limit < m.gateCeil(key) && m.standsInLine(key) {
			f.extra++
			m.tr.Event(trace.Info, "copy.pace", fmt.Sprintf("%s is not what holds its copies back (they waited for it %.0f%% of their time): it takes %d at once from now on", gateLabel(key), share*100, limit+1), fields)
		}
	}
}

// flowBegin begins a window with the copies that run.
func (f *paceFlow) flowBegin(now time.Time) {
	f.flowFrom, f.flowFull, f.flowFresh = now, 0, false
	for id, c := range f.flows {
		if !c.here {
			delete(f.flows, id)
			continue
		}
		*c = flowCopy{last: c.last, movedAt: c.movedAt, pass: c.pass, since: c.since, here: true, copying: c.copying}
	}
}

// waited: for which part of their time the copies of this window waited for the gate, and
// whether they say so at all (a reader of an older build does not).
func (f *paceFlow) waited() (share float64, known bool) {
	var waited, wall float64
	for _, c := range f.flows {
		wall += c.wall
		switch {
		case c.odd || c.sum[0] >= paceMinBytes && c.sum[1] == 0:
			return 0, false
		case c.sum[1] > 0:
			// The times of its workers side by side are added up in the counts: the part of
			// their work that was waiting, of the time in which they worked.
			waited += c.atWork * float64(c.sum[2]) / float64(c.sum[1])
		case c.copying && c.sum[0] == 0:
			waited += c.wall // it stands still: a write that does not come back is counted only when it does
		}
	}
	return waited / wall, wall > 0
}

// gateIdle: the last look at gate key said that its copies hardly wait for it.
func (f *paceFlow) gateIdle(now time.Time) bool {
	return !f.shareAt.IsZero() && now.Sub(f.shareAt) <= 2*flowWindow && f.share < flowIdle
}

// standsInLine: a machine waits for a place at gate key, and could take it. m.mu held.
func (m *Manager) standsInLine(key string) bool {
	for _, j := range m.Jobs {
		if j.QueuedAt != nil && !j.Paused && j.queueKey == key && !m.notThere(j) {
			return true
		}
	}
	return false
}
