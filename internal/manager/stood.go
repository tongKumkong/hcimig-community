package manager

// A running VMware VM stands still for a moment when the snapshot of a copy is made, and
// again when it is removed (vmware/stood.go). Mostly nobody notices. Where it is seconds,
// a server that stands in for it takes it for dead, and with a copy every half hour that is
// 96 chances a day.
//
// How long it is depends on what the VM and its storage do at that moment, and since vSphere
// 6 little on how much was written while the copy ran: copies that come more often would not
// make it shorter. What helps is to stop the VM seldom, and when it does least. So after a
// copy that stopped it for long its copies start by themselves once a day, in its quiet hour
// (stoodStill). Nothing is lost by that: a planned cutover gets a copy ahead of its time
// (catchUpAhead), and every cutover brings what was written since. A person who sets how
// often the machine is copied has the last word.
//
// Two servers that stand in for each other are not copied in the same minutes
// (partnerCopied).

import (
	"fmt"
	"hash/fnv"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

const (
	stoodLong    = 2 * time.Second // from here on a stop is long
	stoodWatched = time.Second     // the same where another server watches this one
	onceADay     = 24 * 60         // minutes
	dailyRest    = 3 * time.Hour   // the least between a copy and the next one in the quiet hour
	nightHour    = 3               // the quiet hour of a machine of which nothing is known, by the clock of Settings
	pairApart    = 2 * time.Minute // between the copies of two that stand in for each other (less where one is copied more often)
	pairsKept    = 5 * time.Minute // how old the index of the pairs may be for that (pairsLately)
)

// Daily: the copies of this machine start by themselves once a day, because one of them
// stopped its VM for long.
type Daily struct {
	Since time.Time      `json:"since"`
	Stood platform.Stood `json:"stood"`         // the last long stop
	Was   int            `json:"was"`           // how often it was copied before, in minutes
	At    int            `json:"at"`            // when they start: the minute of the day, in UTC
	Off   bool           `json:"off,omitempty"` // a person set how often it is copied after that
}

// daily: they do so now.
func (j *Job) daily() bool {
	return j.Daily != nil && !j.Daily.Off && j.IntervalMin == onceADay
}

// stoodStill takes how long the VM of j stood still for the copy that has just ended. m.mu
// held.
func (m *Manager) stoodStill(j *Job, st *platform.Stood) {
	n := len(j.Passes)
	if n == 0 || st.Longest() <= 0 {
		return
	}
	p := &j.Passes[n-1]
	p.Stood = &platform.Stood{Made: st.Made, Gone: st.Gone}
	long := stoodLong
	if st.Longest() >= stoodWatched && m.watched(j) {
		long = stoodWatched
	}
	if st.Longest() < long || lastCopy(j) == nil {
		return // (the first copy holds its snapshot for hours: it says little of the later ones)
	}
	if j.daily() {
		if j.Daily.Stood = *p.Stood; st.Busy != nil {
			j.Daily.At = j.minuteOf(m.quietHour(j, st.Busy)) // that hour was not quiet
		}
		return
	}
	if j.IntervalMin <= 0 || j.IntervalMin >= onceADay || j.Daily != nil && j.Daily.Off {
		return
	}
	j.Daily = &Daily{Since: m.now(), Stood: *p.Stood, Was: j.IntervalMin, At: j.minuteOf(m.quietHour(j, st.Busy))}
	j.IntervalMin = onceADay
	m.nextCopy(j, m.now(), 0)
	j.logStep(trace.Info, "schedule", trace.PhOK, fmt.Sprintf("%s: its copies start by themselves once a day from now on, about %s, and not every %d min. To have them as before, set how often it is copied",
		p.Stood, clockAt(j.NextSync), j.Daily.Was), trace.F{"made_ms": st.Made, "gone_ms": st.Gone, "was_min": j.Daily.Was, "busy": st.Busy})
}

// watched: another server takes over when that of j is silent for seconds. Domain
// controllers do not watch each other. m.mu held.
func (m *Manager) watched(j *Job) bool {
	for _, s := range j.StandIns {
		if s.Kind != inventory.StandDomain {
			return true
		}
	}
	defer m.pairsLately()()
	for _, s := range m.pairSets(j) {
		for _, o := range s.of {
			if o.line {
				return true
			}
		}
	}
	return false
}

// quietHour: the hour of the day, in UTC, in which the VM of j does least (busy,
// platform.Stood.Busy), outside the times without copies. The night comes first: another
// hour has to be clearly quieter. m.mu held.
func (m *Manager) quietHour(j *Job, busy []int) int {
	if len(busy) != 24 {
		busy = nil
	}
	now, zone := m.now(), showZone()
	y, mo, d := now.In(zone).Date()
	night := time.Date(y, mo, d+1, nightHour, 0, 0, 0, zone)
	best, least := -1, 0
	for i := 0; i < 24; i++ {
		t := night.Add(time.Duration(i) * time.Hour)
		h, does := t.UTC().Hour(), 0
		if busy != nil {
			does = busy[h]
		}
		if _, in := m.noCopies(j, t); in || does < 0 {
			continue
		}
		if best < 0 || does*5 < least*4 {
			best, least = h, does
		}
	}
	if best < 0 {
		return night.UTC().Hour()
	}
	return best
}

// minuteOf: the minute of the day at which j is copied in this hour. Many machines have the
// same quiet hour.
func (j *Job) minuteOf(hour int) int {
	h := fnv.New32a()
	h.Write([]byte(j.ID))
	return hour*60 + int(h.Sum32()%60)
}

// nextCopy has the next copy of j start by itself after wait, or, where they come once a day
// (Daily), at the time of the day for it. m.mu held.
func (m *Manager) nextCopy(j *Job, now time.Time, wait time.Duration) {
	j.NextSync = now.Add(wait)
	if !j.daily() {
		return
	}
	rest := dailyRest
	if wait > onceADay*time.Minute {
		rest = wait // syncWait: the source's storage gets that much rest
	}
	at := now.UTC().Truncate(24 * time.Hour).Add(time.Duration(j.Daily.At) * time.Minute)
	for at.Before(now.Add(rest)) {
		at = at.Add(24 * time.Hour)
	}
	j.NextSync = at
}

// stopsForCopy: a copy of j as it is now stops its VM for a moment. m.mu held.
func (m *Manager) stopsForCopy(j *Job) bool {
	n := m.Nodes[j.SourceNode]
	return n != nil && n.Machine != nil && n.Machine.Platform == "vmware" && !m.offAlready(j)
}

// partnerCopied: a server that does the same work as that of j is being copied or cut over,
// or was copied until a moment ago. One that is read in full, for hours, does not keep j
// waiting for that. m.mu held.
func (m *Manager) partnerCopied(j *Job) bool {
	if !m.stopsForCopy(j) {
		return false
	}
	defer m.pairsLately()()
	now := m.now()
	for _, s := range m.pairSets(j) {
		if s.room > 1 {
			continue // many that all do the work
		}
		for _, o := range s.of {
			n := len(o.Passes)
			if o.State == "cutover" {
				return true
			}
			if n == 0 || !m.stopsForCopy(o.Job) {
				continue
			}
			p := &o.Passes[n-1]
			since := p.Start // it stopped for its snapshot then
			if o.State != "syncing" {
				since = p.Start.Add(time.Duration(p.Seconds * float64(time.Second)))
			} else if !p.CompareAll {
				return true
			}
			apart := pairApart
			if often := time.Duration(o.IntervalMin) * time.Minute; often > 0 && often <= apart {
				apart = often / 2 // else it is due again first, every time
			}
			if now.Sub(since) < apart {
				return true
			}
		}
	}
	return false
}

// pairsLately has pairsNow answer from an index that may be some minutes old, until the
// function that it returns is called: with thousands of machines a scheduled copy is due in
// every round, and the index is made of all of them. m.mu held.
func (m *Manager) pairsLately() (done func()) { return m.pairsWithin(pairsKept) }

// pairsForPage does so for a page that is read again every few seconds. At a large site the
// index takes long to make (0.17 s at 20,000 machines), and everybody else waits meanwhile:
// there all the pages that are open use one for twenty times as long as that took.
func (m *Manager) pairsForPage() (done func()) {
	if len(m.Nodes) < 2*machineChunk {
		return m.pairsWithin(-1) // made anew
	}
	return m.pairsWithin(20 * m.pairsTook)
}

func (m *Manager) pairsWithin(age time.Duration) (done func()) {
	if m.pairs != nil && m.pairs.named != nil {
		return func() {} // made for what is under way (keepPairs)
	}
	if now := m.now(); m.pairsOld == nil || now.Sub(m.pairsAt) > age {
		began := time.Now()
		m.pairsOld, m.pairsAt = m.buildPairs(), now
		m.pairsTook = time.Since(began)
	}
	was := m.pairs
	m.pairs = m.pairsOld
	return func() { m.pairs = was }
}
