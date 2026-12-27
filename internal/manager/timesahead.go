package manager

// When a copy is ready, with the times and limits that hold for it (times.go).
//
// How long a copy takes was what is left, at one speed. Where it may run at night only, or
// goes slowly by day, that is wrong by days. So these forecasts go through the coming
// times, stretch by stretch: nothing in one without copies, no more than its limit in
// one that has a limit, else as fast as copies were there.

import (
	"errors"
	"fmt"
	"math"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// aheadDays: no further. What takes longer is not planned with.
const aheadDays = 366

// goesThrough lets a copy that begins at t send so many kbit, and says in which stretches of
// time it does. plan: when its cutover is planned, nil: it is not. rate: its kbit/s while that
// holds; 0: not known. ok: it comes to an end, as far as is known.
func goesThrough(by []timesBy, full bool, t time.Time, kbit float64, plan *time.Time, rate func(copyTimes) float64) (out []timeSpan, ok bool) {
	for last := t.AddDate(0, 0, aheadDays); t.Before(last); {
		c := sayAt(by, full, t)
		stands := len(c.none) > 0
		if stands && plan != nil {
			// From when on it has to run to be through by then, that does not hold it (aheadAt).
			if r := rate(c); r > 0 {
				at := plan.Add(-compareMargin - time.Duration(kbit/r*1.5*float64(time.Second))).Truncate(startsEvery)
				if stands = !c.next.IsZero() && !at.Before(c.next); !stands && at.After(t) {
					t = at
				}
			}
		}
		if !stands {
			r := rate(c)
			if r <= 0 {
				return out, false
			}
			end := t.Add(time.Duration(kbit / r * float64(time.Second)))
			over := !c.next.IsZero() && end.After(c.next)
			if over && end.Sub(c.next) <= hoursNear && len(sayAt(by, full, c.next).none) > 0 {
				over = false // it runs on to its end (heldNow)
			}
			if over {
				end = c.next
				kbit -= r * end.Sub(t).Seconds()
			}
			if n := len(out); n > 0 && out[n-1].until.Equal(t) {
				out[n-1].until = end
			} else {
				out = append(out, timeSpan{from: t, until: end})
			}
			if !over {
				return out, true
			}
		}
		if c.next.IsZero() {
			return out, false // no time is left for it
		}
		t = c.next
	}
	return out, false
}

// most: the kbit/s that c lets a copy send, one of so many that share a limit; 0: no limit.
func (c *copyTimes) most(share func(speedTotal) int) float64 {
	most := float64(c.mbps) * 1000
	for _, t := range c.totals {
		if part := float64(t.mbps) * 1000 / float64(share(t)); most == 0 || part < most {
			most = part
		}
	}
	return most
}

// leftFor: the seconds until the running copy of j is done (left_s): leftS, with the times in
// which it stands and the limits that come. 0: nothing can be said. m.mu held.
func (m *Manager) leftFor(j *Job, now time.Time) int64 {
	left, by := j.leftS(now), m.timesOf(j)
	if len(by) == 0 || j.final || m.goesFirst(j) || j.hoursOn == j.PassNo && !m.takesSpeed(j) {
		return left // no hour holds it
	}
	s, full, copies := m.speedOf(j), copyPriority(j) == "normal", m.partsNow(nil).copies
	share := func(t speedTotal) int { return orDefault(copies[t.key()], 1) }
	c := sayAt(by, full, now)
	is, limit := s.kbps, c.most(share)
	if _, stands := m.heldNow(j, now); stands {
		// It goes on as fast as it was before. How slowly it goes now says nothing of that, so
		// nothing was noted of it since (leftSeen).
		if n := len(j.leftAt); n > 0 {
			left = j.leftS(j.leftAt[n-1].at)
		}
		if is = s.free; is == 0 || limit > 0 && limit < is {
			is = limit
		}
	} else if len(c.none) > 0 {
		return left // it copies all the same: it is nearly over, a person had it start, or a cutover needs it
	}
	if left == 0 {
		return 0
	}
	known := is > 0 // how fast it goes on the wire; else only the times count
	is = math.Max(is, 1)
	spans, ok := goesThrough(by, full, now, float64(left)*is, m.plannedAt(j), func(c copyTimes) float64 {
		most := c.most(share)
		if most == limit || !known {
			return is
		}
		r := math.Max(is, s.free)
		if most > 0 {
			r = math.Min(r, most)
		}
		return r
	})
	if !ok {
		return 0
	}
	return shownLeft(spans[len(spans)-1].until.Sub(now).Seconds())
}

// FirstCopy is what a first copy sends, and when it is ready.
type FirstCopy struct {
	Bytes int64 `json:"bytes"` // at the most
	// By: what the speeds in At go by: limit | seen (as fast as earlier copies from there) |
	// usual (two usual ones: nothing is known) | "" (nothing is known, and it is near).
	By string `json:"by,omitempty"`
	// StartAt: it does not begin at once.
	StartAt *time.Time `json:"start_at,omitempty"`
	At      []ReadyAt  `json:"at,omitempty"`
	// Never: what holds for it leaves it no time.
	Never bool `json:"never,omitempty"`
}

// ReadyAt is when it is ready at one speed.
type ReadyAt struct {
	Mbps  float64   `json:"mbps"`
	Least float64   `json:"least_mbps,omitempty"` // it goes no faster than that for a part of the time
	At    time.Time `json:"at"`
	// Spells: it goes on and stands in turn, so many times. Nights: each of these is a night.
	Spells int  `json:"spells"`
	Nights bool `json:"nights,omitempty"`
}

// usualKbps: two speeds that a line to another site may have. nearKbps: how fast a first copy
// inside one building is taken to be, a first value.
var usualKbps, nearKbps = []float64{20000, 100000}, 400000.0

// usualRate: the kbit/s that a first copy is reckoned with before it has run: as fast as copies
// from its site were (seen, bytes/s), else a usual speed, and no faster than its limit.
func usualRate(far bool, seen int64, limit float64) float64 {
	rate := nearKbps
	if far {
		if rate = float64(seen) * 8 / 1000; rate == 0 {
			rate = usualKbps[0]
		}
	}
	if limit > 0 && limit < rate {
		return limit
	}
	return rate
}

// firstCopy works it out. by: what holds for it, with what is not set yet; seen: how fast
// copies from there were (bytes/s), 0: not known; far: the source is at another site.
// share: so many copies divide a limit. plan: when its cutover is planned. l: whose nights.
// m.mu held.
func (m *Manager) firstCopy(by []timesBy, full bool, start, plan *time.Time, bytes, seen int64, far bool, share func(speedTotal) int, l *time.Location) *FirstCopy {
	now := m.now()
	out, t := &FirstCopy{Bytes: bytes}, now
	if start != nil && start.After(now) {
		t = *start
	}
	if spans, _ := goesThrough(by, full, t, float64(bytes)*8/1000, plan, func(c copyTimes) float64 {
		return usualRate(far, seen, c.most(share))
	}); len(spans) == 0 {
		out.Never = true
		return out
	} else if at := spans[0].from; at.After(now) {
		out.StartAt = &at
	}
	try, how := []float64{float64(seen) * 8 / 1000}, "seen"
	if seen == 0 && far {
		try, how = append([]float64{0}, usualKbps...), "usual"
	}
	for _, free := range try {
		least, most, limited := math.Inf(1), 0.0, true // the kbit/s that it goes at, and whether a limit holds it all the time
		spans, ok := goesThrough(by, full, t, float64(bytes)*8/1000, plan, func(c copyTimes) float64 {
			is, r := c.most(share), 0.0
			if r = is * wirePart; is == 0 || free > 0 && r >= free {
				is, r, limited = free, free, false
			}
			least, most = math.Min(least, is), math.Max(most, is)
			return r
		})
		if !ok {
			continue
		}
		r := ReadyAt{Mbps: trace.Round(most/1000, 1), At: spans[len(spans)-1].until, Spells: len(spans), Nights: len(spans) > 1}
		if least < most {
			r.Least = trace.Round(least/1000, 1)
		}
		for _, s := range spans {
			r.Nights = r.Nights && aNight(s, l)
		}
		out.At, out.By = append(out.At, r), how
		if limited {
			out.By = "limit"
			break // it says it all
		}
	}
	return out
}

// aNight: s is one night, or a part of one, by the clock of l.
func aNight(s timeSpan, l *time.Location) bool {
	if s.until.Sub(s.from) > 16*time.Hour {
		return false
	}
	mid := s.from.Add(s.until.Sub(s.from) / 2).In(l)
	return mid.Hour() >= 20 || mid.Hour() < 6
}

// Words says it for the record and the command line; "": there is nothing to say.
func (f *FirstCopy) Words(far bool, now time.Time) string {
	s := ""
	if far {
		s = "this source is at another site: its first copy sends at most about " + transfer.Human(f.Bytes) + " over the link from there"
	} else if len(f.At) > 0 {
		s = "its first copy sends at most about " + transfer.Human(f.Bytes)
	}
	for i, r := range f.At {
		sep := ", "
		if i > 0 {
			sep = " or "
		}
		if r.Spells > 1 {
			s += sep + fmt.Sprintf("about %d %s", r.Spells, map[bool]string{true: "nights", false: "stretches of time in which it may run"}[r.Nights])
		} else {
			from := now
			if f.StartAt != nil {
				from = *f.StartAt
			}
			s += sep + overHours(r.At.Sub(from).Seconds())
		}
		s += " at "
		if r.Least > 0 {
			s += trace.Num(r.Least, 0) + " to "
		}
		s += trace.Num(r.Mbps, 0) + " Mbit/s"
		if r.Spells > 1 || f.StartAt != nil {
			s += " (ready about " + dayClock(r.At, now) + ")"
		}
	}
	switch {
	case len(f.At) == 0:
	case f.By == "limit":
		s += ", held by the limit"
	case f.By == "seen":
		s += ", as fast as copies from there have been"
		if f.At[0].Least > 0 {
			s += " and no faster than the limits that hold"
		}
	}
	if f.StartAt != nil {
		if s != "" {
			s += "; "
		}
		s += "it begins at " + dayClock(*f.StartAt, now)
	}
	return s
}

// firstCopyOf: that of a machine n whose disks these are, when j is how it is set up. nil:
// nothing holds it back, and it is near: it goes as fast as it can. m.mu held.
func (m *Manager) firstCopyOf(j *Job, n *Node, disks []inventory.Disk, l *time.Location) *FirstCopy {
	var seen int64
	far, by := m.farOf(n), m.timesOf(j)
	if far == nil && len(by) == 0 && j.FirstCopyAt == nil {
		return nil
	}
	if far != nil {
		seen = far.Rate
	}
	most := toCopy(j, disks)
	left, copies := most, m.partsNow(nil).copies
	if len(j.Passes) > 0 { // it has begun
		left = m.firstLeft(j)
	}
	f := m.firstCopy(by, copyPriority(j) == "normal", j.FirstCopyAt, m.plannedAt(j), left, seen, far != nil, func(t speedTotal) int {
		n := copies[t.key()]
		if !running(j) {
			n++ // with this one
		}
		if most := speedCopies(t.mbps); n > most {
			n = most
		}
		return n
	}, l)
	f.Bytes = most
	return f
}

// TimesAsk is the body of POST /api/times/ask: what would hold, before it is set.
type TimesAsk struct {
	// A machine that is about to be set up: its node, how it would be set up, and the disks
	// that are copied (their names; none: all but those that the new VM gets new and empty). Or
	// one that is set up: its job.
	Node        string     `json:"node"`
	Job         string     `json:"job"`
	Disks       []string   `json:"disks"`
	EmptyDisks  []string   `json:"empty_disks"`
	RaidAsIs    bool       `json:"raid_as_is"`
	Destination string     `json:"destination"`
	Target      *Target    `json:"target"`
	Wave        string     `json:"wave"`
	FirstCopyAt *time.Time `json:"first_copy_at"`
	// Or all machines of For and Name, as with POST /api/times.
	For  string `json:"for"`
	Name string `json:"name"`
	// Times: as it would be set; null: nothing of its own.
	Times *Times `json:"times"`
}

// TimesAnswer is the answer.
type TimesAnswer struct {
	// FirstCopy: of the machine, or of all machines together that have none yet. Null: nothing
	// holds it back.
	FirstCopy *FirstCopy `json:"first_copy"`
	Machines  int        `json:"machines,omitempty"` // those that have none yet
	// Holds: what others say for this machine, the nearest first.
	Holds []TimesOf `json:"holds"`
}

// timesAsk: a: who asks (nil: an admin). m.mu held.
func (m *Manager) timesAsk(a *Account, in *TimesAsk, asked *time.Location) (*TimesAnswer, error) {
	l := m.nameZone(asked)
	t := in.Times
	if t != nil {
		var err error
		if t, err = t.check(l, m.now()); err != nil {
			return nil, err
		}
	}
	out := &TimesAnswer{Holds: []TimesOf{}}
	admin := a == nil || a.Role == RoleAdmin
	if in.For != "" {
		if !admin {
			return nil, scopeErr{fmt.Errorf("your account %s may ask for one machine only", a.Name)}
		}
		by := timesBy{in.For, in.Name, t}
		var bytes int64
		for _, j := range m.Jobs {
			if !m.isOf(j, by) || j.State == "done" || copiedOnce(j) {
				continue
			}
			out.Machines++
			bytes += m.firstLeft(j)
		}
		of := []timesBy{by}
		if in.For != timesAll && m.Options.Times != nil {
			of = append(of, timesBy{timesAll, "", m.Options.Times})
		}
		if t == nil {
			of = of[1:]
		}
		if out.Machines > 0 && len(of) > 0 {
			out.FirstCopy = m.firstCopy(of, false, nil, nil, bytes, 0, false, func(speedTotal) int { return 1 }, l)
		}
		return out, nil
	}
	j := &Job{SourceNode: in.Node}
	if in.Job != "" {
		is := m.Jobs[in.Job]
		if is == nil || !admin && !m.seesJob(a, is) {
			return nil, errNoSuchJob
		}
		c := *is
		c.Params = copyParams(is.Params)
		j = &c
	}
	if in.EmptyDisks != nil {
		j.EmptyDisks = in.EmptyDisks
	}
	n := m.Nodes[j.SourceNode]
	if n == nil || in.Job == "" && !admin && !m.seesNode(a, n) {
		return nil, notFoundErr{errors.New("no such machine")}
	}
	if in.Job == "" {
		j.Origin = n.Origin
		if admin || listHas(a.Scope.Waves, in.Wave) {
			j.Wave = in.Wave
		}
		j.Destination = m.whereTo(a, in.Target, in.Destination, j.Wave, n)
	}
	j.setTimes(nil)
	for _, b := range m.timesOf(j) {
		s := b.t.at(m.now())
		v := TimesOf{For: b.Kind, Name: b.Name, Times: b.t, Now: s.do, Mbps: s.mbps}
		if !s.until.IsZero() {
			v.Until = &s.until
		}
		out.Holds = append(out.Holds, v)
	}
	if n.Machine == nil || copiedOnce(j) {
		return out, nil
	}
	j.setTimes(t)
	j.FirstCopyAt = in.FirstCopyAt
	disks := n.Machine.Disks
	if in.Job == "" {
		if p := n.Machine.Plain; p.HasChanges() && !in.RaidAsIs {
			disks = p.Disks
		}
		if len(in.Disks) > 0 {
			var of []inventory.Disk
			for _, d := range append(append([]inventory.Disk(nil), disks...), n.Machine.USBDisks...) {
				if contains(in.Disks, d.Name) {
					of = append(of, d)
				}
			}
			disks = of
		}
	} else {
		disks = jobMachine(j, n.Machine).Disks
	}
	out.FirstCopy = m.firstCopyOf(j, n, disks, l)
	return out, nil
}

// whereTo: the destination that n would have, set up like that; "": it is not known yet, or
// a (nil: an admin) may not use it. m.mu held.
func (m *Manager) whereTo(a *Account, given *Target, destination, wave string, n *Node) string {
	var of *Target
	if w := m.Waves[wave]; w != nil {
		of = w.Target
	}
	t, d, _ := m.resolveTarget(m.Mappings, given, destination, n.Origin, n.Name, nil, of, a)
	if a != nil && a.Role != RoleAdmin && (t == nil || t.Pool == "") && !listHas(a.Scope.Destinations, d) {
		return ""
	}
	return d
}

// copiedOnce: a copy of j has ended well.
func copiedOnce(j *Job) bool {
	for i := range j.Passes {
		if j.Passes[i].OK {
			return true
		}
	}
	return false
}

// firstLeft: what the first copy of j still has to send at the most. m.mu held.
func (m *Manager) firstLeft(j *Job) int64 {
	if p := j.Progress; p != nil && p.TotalSize > 0 {
		if p.ReadLeft > 0 {
			return p.ReadLeft
		}
		return max64(p.TotalSize-p.TotalDone, 0)
	}
	if n := m.Nodes[j.SourceNode]; n != nil && n.Machine != nil {
		return toCopy(j, jobMachine(j, n.Machine).Disks)
	}
	return 0
}

// toCopy: what a first copy of j sends at the most, when these are its disks: not those that the
// new VM gets new and empty.
func toCopy(j *Job, disks []inventory.Disk) (bytes int64) {
	copied, _ := inventory.PartEmpty(disks, j.EmptyDisks)
	for _, d := range copied {
		bytes += d.Size - d.Free
	}
	return bytes
}

// isOf: by would say something for j. m.mu held.
func (m *Manager) isOf(j *Job, by timesBy) bool {
	switch by.Kind {
	case timesAll:
		return true
	case timesSource:
		return connOf(j) == by.Name
	case timesSite:
		return m.Conns[connOf(j)] == nil && agentPlace(m.Nodes[j.SourceNode]) == by.Name
	case timesDest:
		return j.Destination == by.Name
	case timesWave:
		return j.Wave == by.Name
	}
	return false
}
