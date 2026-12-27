package manager

// How long a copy that reads every disk takes when it begins now.
//
// It was said to be the time of the last such copy, whatever went on beside it. On the lab
// (2026-12-26) one that had taken 111 s on a quiet evening was announced before a cutover as
// "about 2 min", and took 31: six other copies ran. The one ahead of a planned cutover began by
// the same number, so it could end after the planned time.
//
// What a host, a datastore or the link of a site gives a copy at this moment is known from the
// copies that run there: no more than the fastest of them gets, where they have to wait for it.

import (
	"math"
	"time"
)

// givesFor: so long one look at the running copies holds.
const givesFor = 5 * time.Second

// readSpeed: the bytes a second that the running copy of j has read from its source in the last
// two minutes; 0: not known. m.mu held.
func (j *Job) readSpeed(now time.Time) float64 {
	p, n := j.Progress, len(j.leftAt)
	if p == nil || p.Phase != "syncing" || n < 2 || j.leftPass != j.PassNo || j.Heard != nil {
		return 0
	}
	a, b := j.leftAt[0], j.leftAt[n-1]
	took := b.at.Sub(a.at)
	if took < leftFirst || now.Sub(b.at) > leftSilent {
		return 0
	}
	return float64(b.read-a.read) / took.Seconds()
}

// waitsAt: the running copy of j is held back at this gate, or nothing stands out in it.
func (j *Job) waitsAt(key string) bool {
	kind := gateKind(key)
	switch j.Progress.Limit() {
	case "read":
		return perHost(key)
	case "wait":
		return kind == gateStore
	case "send":
		return kind == gateSite || kind == gateStore && !j.paceVia
	case "pack":
		return false // its own machine
	}
	return true
}

// givesNow: the bytes a second that a copy gets at each host, datastore and site that holds its
// copies back now. One with a limit of its own is slow for that. m.mu held.
func (m *Manager) givesNow() map[string]float64 {
	now := m.now()
	if m.gives != nil && now.Sub(m.givesAt) < givesFor {
		return m.gives
	}
	m.gives, m.givesAt = map[string]float64{}, now
	for key, l := range m.runIdxNow() {
		if fixedGate(key) {
			continue
		}
		fastest, waited := 0.0, false
		for _, j := range l {
			v := 0.0
			if running(j) {
				v = j.readSpeed(now)
			}
			if v == 0 || m.speedOf(j).told(now) > 0 {
				continue
			}
			fastest, waited = math.Max(fastest, v), waited || j.waitsAt(key)
		}
		if waited {
			m.gives[key] = fastest
		}
	}
	return m.gives
}

// longerNow: d, how long a copy of j takes that reads so many bytes from its source, or longer
// where copies are slower on its way now. m.mu held.
func (m *Manager) longerNow(j *Job, d time.Duration, bytes float64) time.Duration {
	gives, src := m.givesNow(), m.Nodes[j.SourceNode]
	if len(gives) == 0 {
		return d
	}
	for _, key := range []string{turnKey(src), clusterKey(src), m.storeKey(j), siteKey(src)} {
		if v := gives[key]; v > 0 {
			if now := time.Duration(shownLeft(bytes/v)) * time.Second; now > d {
				d = now
			}
		}
	}
	return d
}

// compareNow is compareTime for a copy that begins now, while the source serves. (A final copy
// has its host to itself.) m.mu held.
func (m *Manager) compareNow(j *Job) time.Duration {
	d, p := compareTime(j), fullCopy(j)
	if p == nil {
		return d
	}
	return m.longerNow(j, d, float64(p.Compared-p.Unused+p.UnusedRead-p.FSFree-p.FSFiles))
}

// catchUpNow is catchUpTime for a copy that begins now. m.mu held.
func (m *Manager) catchUpNow(j *Job, span time.Duration) time.Duration {
	d := m.longerNow(j, catchUpTime(j, span), writtenIn(j, span))
	if all := m.compareNow(j); all > 0 && d > all {
		d = all
	}
	return d
}
