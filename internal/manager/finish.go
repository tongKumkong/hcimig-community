package manager

import (
	"sort"
	"time"
)

// When a wave or an application group will be finished with its cutover, against the end of its
// window. Who plans a night has to know that, and asks for it again while it runs. One machine
// says it for itself (forecast.go); here the machines are added up:
//
//   - The cutovers of a wave begin together, and none waits for another machine's copy
//     (queue.go). Where more of them read from one host, or write to one datastore, than that
//     takes at once (pace.go), they share it, and each takes longer.
//   - A group makes its final copies together. Then its sources go off tier by tier, and its
//     new VMs start tier by tier, each tier when the one before is up (appgroupcut.go).
//   - Of two machines that stand in for each other the second begins when the first is up
//     (pairs.go).
//
// It is finished when the systems of the new VMs are up. How long a person takes who is waited
// for, nobody knows. Such a machine is named as not counted, and so is one that was copied only
// once: that does not say how long its final copy takes. The rest of its group waits for it, and
// is not counted either.

const (
	finishStep = 5 * time.Minute // the end is said to so many minutes of the clock
	finishOff  = time.Minute     // for a source that is shut down for its cutover
)

// Finish is when the cutovers of several machines will be finished, as far as hcimig can tell.
type Finish struct {
	At time.Time `json:"at"`
	// Seconds: until then, from the time for which they are planned, or from now. Begun: at least
	// one of them has begun.
	Seconds   int64      `json:"seconds"`
	Begun     bool       `json:"begun,omitempty"`
	WindowEnd *time.Time `json:"window_end,omitempty"`
	Wave      string     `json:"wave,omitempty"` // whose window that is
	// LateS: so long after the end of the window. With that, BeginBy: begun by then they are
	// finished in time (nil: at no time in the window, or they have begun); Longest: the
	// machines that take longest, none of them less than half as long as the first.
	LateS   int64      `json:"late_s,omitempty"`
	BeginBy *time.Time `json:"begin_by,omitempty"`
	Longest []FinishOf `json:"longest,omitempty"`
	// Unknown: the machines that are not counted.
	Unknown *SomeNames    `json:"unknown,omitempty"`
	takes   time.Duration // Seconds as they were worked out
}

// FinishOf is one of the machines that take longest.
type FinishOf struct {
	Name    string `json:"name"`
	Seconds int64  `json:"seconds"`
}

// cutLeft is what is left of the cutover of one machine.
type cutLeft struct {
	j      *Job
	tier   int
	since  time.Time     // when it begins, or began
	turn   int           // it waits for so many parts of its line (cutLine)
	before time.Duration // the copies that come first, while its source works on
	open   time.Duration // until its source is opened for the final copy
	read   time.Duration // the rest of that copy
	set    time.Duration // adapting the new VM and switching it to its own disk
	off    time.Duration // until its source is off
	up     time.Duration // until its system is up
	begun  bool
	runs   bool // its copy runs, and how fast is known: with the others beside it
	known  bool // false: nobody can say how long its final copy takes
}

func (l *cutLeft) all() time.Duration { return l.before + l.open + l.read + l.set + l.off + l.up }

func ofSeconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func longer(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

// cutAhead: the whole cutover of j, which begins at at. wait: for a system of which nobody knows
// how long it takes to come up. m.mu held.
func (m *Manager) cutAhead(j *Job, at, now time.Time, wait time.Duration) *cutLeft {
	l := &cutLeft{j: j, tier: 1, since: at, set: cutoverOverhead}
	if j.StartDest && j.FoundOff == nil {
		if l.up = m.upTookUsual(j.Destination); l.up == 0 {
			l.up = wait
		}
	}
	if j.after() == "shutdown" && m.srcServes(j) {
		l.off = finishOff
	}
	f := m.forecastWith(j, copiesForecast(j))
	if f == nil || f.Seconds == 0 {
		return l
	}
	l.known, l.read = true, ofSeconds(f.Seconds)-cutoverOverhead
	if open := time.Duration(j.OpenMS) * time.Millisecond; open < l.read {
		l.open, l.read = open, l.read-open
	}
	n := m.nextRound(j, now, time.Time{}, now)
	if n.what == "compare" && n.takes == 0 {
		n.takes = time.Hour // as compareStarts takes it to be
	}
	ahead := at.Sub(now)
	switch age := at.Sub(lastCopy(j).Start); {
	case ahead <= 0:
		l.before = n.takes
	case n.what == "compare" || n.disks || n.tried:
		l.before = longer(n.takes-ahead, 0) // it is made ahead of that time
	case f.Reads == "written" && j.Params["catch_up"] != "off":
		if age > catchUpAheadAfter {
			age = catchUpAheadAfter // the same
		}
		if age > catchUpAfter {
			l.before = m.catchUpNow(j, age)
		}
		if zone := m.nameZone(nil); ahead > 0 { // in a busy hour both have more to bring over
			since := age
			if l.before > 0 {
				l.before += j.busier(at, age, zone)
				since = l.before
			}
			l.read += j.busier(at.Add(l.before), since, zone)
		}
	}
	if left := ofSeconds(float64(j.leftS(now))) - ahead; left > 0 && j.State == "syncing" {
		l.before += left // it waits for the copy that runs
	}
	return l
}

// cutNow: what is left of the cutover of j, which has begun, or is over but for its system to come
// up; nil: a person is waited for, or a source that takes long to shut down. m.mu held.
func (m *Manager) cutNow(j *Job, now time.Time, wait time.Duration) *cutLeft {
	if cutoverHeld(j) || j.offTakesLong() {
		return nil
	}
	l := m.cutAhead(j, now, now, wait)
	l.begun = true
	switch n, left := len(j.Passes), ofSeconds(float64(j.leftS(now))); {
	case j.State == "done":
		l = &cutLeft{j: j, tier: 1, since: now, up: l.up, begun: true, known: true}
		if c := j.Check; c != nil && c.State == checkPending {
			l.up = longer(l.up-now.Sub(c.Since), 0)
		} else {
			l.up = 0
		}
	case n > 0 && j.Passes[n-1].Final:
		p := &j.Passes[n-1]
		ran := now.Sub(p.Start)
		l.before, l.since = 0, p.Start
		switch {
		case p.Seconds > 0: // it is adapted and switched now
			l.known, l.open, l.read, l.set = true, 0, 0, longer(l.set+ofSeconds(p.Seconds)-ran, 0)
		case left > 0:
			l.known, l.runs, l.open, l.read = true, true, 0, left
		default:
			l.open, l.read = 0, longer(l.open+l.read-ran, 0)
		}
	case j.State == "syncing" && left > 0:
		l.runs, l.before = true, left
	case j.State == "syncing" && n > 0:
		l.before = longer(l.before-now.Sub(j.Passes[n-1].Start), 0)
	}
	return l
}

// shared: how long copies take that begin together, each of them as long as in alone, where n at
// once are as fast as one: more of them share, and one that ends leaves its part to the others.
func shared(alone []time.Duration, n int) []time.Duration {
	order := make([]int, len(alone))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return alone[order[a]] < alone[order[b]] })
	out := make([]time.Duration, len(alone))
	var at, was time.Duration
	for i, k := range order {
		d := alone[k] - was
		if left := len(order) - i; left > n {
			d = d * time.Duration(left) / time.Duration(n)
		}
		at, was = at+d, alone[k]
		out[k] = at
	}
	return out
}

// share makes the copies longer that begin together and have a host, a datastore or a site in
// common. m.mu held.
func (m *Manager) share(ls []*cutLeft) {
	type place struct {
		gate  string
		since int64
		turn  int
	}
	at := map[place][]*cutLeft{}
	for _, l := range ls {
		if l.runs {
			continue
		}
		for _, k := range m.gatesOf(l.j, m.Nodes[l.j.SourceNode]) {
			if !fixedGate(k) {
				p := place{k, l.since.Unix(), l.turn}
				at[p] = append(at[p], l)
			}
		}
	}
	before, read := map[*cutLeft]time.Duration{}, map[*cutLeft]time.Duration{}
	for p, ls := range at {
		n := m.gateLimit(p.gate)
		if n < 1 || len(ls) <= n {
			continue
		}
		b, r := make([]time.Duration, len(ls)), make([]time.Duration, len(ls))
		for i, l := range ls {
			b[i], r[i] = l.before, l.read
		}
		b, r = shared(b, n), shared(r, n)
		for i, l := range ls {
			before[l], read[l] = longer(before[l], b[i]), longer(read[l], r[i])
		}
	}
	for _, l := range ls {
		l.before, l.read = longer(l.before, before[l]), longer(l.read, read[l])
	}
}

// together: how long machines take that are cut over as one. Their copies run together; the
// moments of these, the sources going off and the new VMs coming up go tier by tier.
func together(ls []*cutLeft) time.Duration {
	var before, copies time.Duration
	open, off, up := map[int]time.Duration{}, map[int]time.Duration{}, map[int]time.Duration{}
	for _, l := range ls {
		before, copies = longer(before, l.before), longer(copies, l.read+l.set)
		open[l.tier], off[l.tier], up[l.tier] = longer(open[l.tier], l.open), longer(off[l.tier], l.off), longer(up[l.tier], l.up)
	}
	d := before + copies
	for _, t := range []map[int]time.Duration{open, off, up} {
		for _, x := range t {
			d += x
		}
	}
	return d
}

// cutLine is machines that are cut over one after the other: each part as one, and the next part
// when the one before is up. from: when the first begins; now, where it has begun.
type cutLine struct {
	from  time.Time
	parts [][]*cutLeft
}

func (c *cutLine) end() time.Time {
	at := c.from
	for _, ls := range c.parts {
		at = at.Add(together(ls))
	}
	return at
}

func (c *cutLine) each(f func(l *cutLeft)) {
	for _, ls := range c.parts {
		for _, l := range ls {
			f(l)
		}
	}
}

// groupLeft: the machines of g that its cutover, or its next one, is about: not one that a person cuts
// over by itself. m.mu held.
func (m *Manager) groupLeft(g *AppGroup) (out []*Job) {
	for _, j := range m.groupOpen(g) {
		if g.Cut.active() || !m.cutsOver(j, m.now()) {
			out = append(out, j)
		}
	}
	return out
}

// groupLine: the cutover of g that runs, else one that begins at at. nil: a person is waited for.
// m.mu held.
func (m *Manager) groupLine(g *AppGroup, at, now time.Time) *cutLine {
	c, rest, cut := &cutLine{from: at}, m.groupLeft(g), g.Cut
	if cut.active() {
		if cut.Hold != nil {
			return nil
		}
		var ls []*cutLeft
		c.from, rest = now, nil
		for _, j := range m.groupJobs(g.Name) {
			mem := cut.Members[j.ID]
			switch {
			case mem == nil && j.State != "done":
				rest = append(rest, j) // of a next part
			case mem != nil && mem.Out == "":
				l := m.cutNow(j, now, tierWait(g))
				if l == nil {
					return nil
				}
				l.tier, l.since = tierOf(j), cut.begun()
				if mem.CaughtUp {
					l.before = 0
				}
				if mem.OffAsked != nil {
					l.off = 0
				}
				if mem.Up != nil || mem.Skip {
					l.up = 0
				}
				ls = append(ls, l)
			}
		}
		c.parts = append(c.parts, ls)
	}
	for len(rest) > 0 {
		var part []*Job
		part, rest = m.groupParts(rest, false)
		var ls []*cutLeft
		for _, j := range part {
			l := m.cutAhead(j, c.from, now, tierWait(g))
			l.tier, l.turn = tierOf(j), len(c.parts)
			ls = append(ls, l)
		}
		c.parts = append(c.parts, ls)
	}
	return c
}

// finishOf says it for js, the machines of a wave or of an application group: for those whose
// cutover runs or is planned; with at, as if all that have not begun were planned for then. nil:
// there is none, or of none it can be said. m.mu held.
func (m *Manager) finishOf(js []*Job, at time.Time) *Finish {
	now := m.now()
	pairs := func() {} // who stands in for whom: worked out of all machines there are, so only when it is asked for
	defer func() { pairs() }()
	asked := false
	needPairs := func() {
		if !asked {
			asked, pairs = true, m.pairsForPage()
		}
	}
	var lines []*cutLine
	in, out, did := map[*Job]bool{}, map[*Job]bool{}, map[*AppGroup]bool{}
	for _, j := range js {
		in[j] = true
	}
	from := func(plan *time.Time) (t time.Time, planned bool) {
		if t = at; at.IsZero() && plan != nil {
			t = *plan
		}
		if planned = !t.IsZero(); t.Before(now) {
			t = now
		}
		return t, planned
	}
	var alone []*Job
	of := map[*Job]*cutLeft{}
	for _, j := range js {
		if g := m.AppGroups[j.AppGroup]; g != nil && (g.Cut.active() || j.State != "done" && j.CutoverPlan == nil && !m.cutsOver(j, m.now())) {
			if did[g] || g.Cut.active() && g.Cut.undoing() {
				continue
			}
			did[g] = true
			open, t := m.groupLeft(g), at
			for _, k := range open {
				if !in[k] {
					t = time.Time{} // these do not order its cutover (wavePlansGroup): its own plan counts
				}
			}
			if t.IsZero() && g.Plan != nil {
				t = *g.Plan
			}
			if t.IsZero() && !g.Cut.active() {
				continue
			}
			if t.Before(now) {
				t = now
			}
			needPairs()
			if c := m.groupLine(g, t, now); c != nil {
				lines = append(lines, c)
			} else {
				for _, k := range open {
					out[k] = true
				}
			}
			continue
		}
		t, planned := from(j.CutoverPlan)
		var l *cutLeft
		switch stage := waveStage(j, m.manualDest(j)); {
		case cutoverHeld(j) || j.RetryAt != nil && j.RetryFinal:
		case stage == "done" || stage == "cutover":
			l = m.cutNow(j, now, groupTierWait)
		case !planned:
			continue
		case at.IsZero() && !t.After(now) && m.planState(j) == "held": // for a person, at its time
		default:
			l = m.cutAhead(j, t, now, groupTierWait)
		}
		if l == nil {
			out[j] = true
			continue
		}
		of[j], alone = l, append(alone, j)
	}
	line := map[*Job]*cutLine{}
	add := func(j *Job, before [][]*cutLeft) {
		c := &cutLine{from: of[j].since, parts: append(append([][]*cutLeft{}, before...), []*cutLeft{of[j]})}
		if c.from.Before(now) {
			c.from = now
		}
		of[j].turn, line[j], lines = len(before), c, append(lines, c)
	}
	if len(alone) > 1 {
		needPairs()
		first, second, rest := m.pairParts(alone, false)
		for _, j := range append(first, rest...) {
			add(j, nil)
		}
		for _, j := range second { // each when one of those before it has made room
			var before [][]*cutLeft
			for _, s := range m.pairSets(j) {
				var parts [][][]*cutLeft
				for _, k := range s.of {
					if c := line[k.Job]; c != nil {
						parts = append(parts, c.parts)
					}
				}
				sort.Slice(parts, func(a, b int) bool { return len(parts[a]) > len(parts[b]) })
				if len(parts) >= s.room && len(parts[s.room-1]) > len(before) {
					before = parts[s.room-1]
				}
			}
			add(j, before)
		}
	}
	for _, j := range alone {
		if line[j] == nil { // it is alone, or its cutover is over and its system comes up
			add(j, nil)
		}
	}
	return m.finishSaid(lines, in, out, now)
}

// finishSaid puts it together. in: the machines that are asked about; no other one is named. out:
// those of them that cannot be counted. m.mu held.
func (m *Manager) finishSaid(lines []*cutLine, in, out map[*Job]bool, now time.Time) *Finish {
	var ls []*cutLeft
	var counted []*cutLine
	for _, c := range lines {
		known, left := true, time.Duration(0)
		c.each(func(l *cutLeft) { known, left = known && l.known, left+l.all() })
		if !known {
			c.each(func(l *cutLeft) { out[l.j] = true })
		} else if left > 0 {
			counted = append(counted, c)
		}
	}
	seen := map[*cutLeft]bool{}
	for _, c := range counted {
		c.each(func(l *cutLeft) {
			if !seen[l] {
				seen[l], ls = true, append(ls, l)
			}
		})
	}
	if len(ls) == 0 {
		return nil
	}
	m.share(ls)
	from, since, last, one, begun := counted[0].from, ls[0].since, time.Time{}, true, false
	var js []*Job // whose window counts
	for _, l := range ls {
		if in[l.j] {
			js = append(js, l.j)
		}
		if begun = begun || l.begun; l.since.Before(since) {
			since = l.since
		}
	}
	for _, c := range counted {
		if one = one && c.from.Equal(counted[0].from); c.from.Before(from) {
			from = c.from
		}
		if e := c.end(); e.After(last) {
			last = e
		}
	}
	var names []string
	for j := range out {
		if in[j] && j.State != "done" {
			names = append(names, j.Name)
		}
	}
	sort.Strings(names)
	f := &Finish{At: last.Add(finishStep - 1).Truncate(finishStep).UTC(), Begun: begun, Unknown: someNames(names), takes: last.Sub(from)}
	f.Seconds = shownLeft(f.takes.Seconds())
	wave, start, end := m.windowAt(js, since)
	if end.IsZero() {
		return f
	}
	if f.Wave, f.WindowEnd = wave, &end; !last.After(end) {
		if f.At.After(end) {
			f.At = end
		}
		return f
	}
	f.LateS = int64(f.At.Sub(end) / time.Second)
	if by := end.Add(-f.takes).Truncate(finishStep); one && by.After(now) && !by.Before(start) {
		f.BeginBy = &by
	}
	sort.Slice(ls, func(a, b int) bool {
		if x, y := ls[a].all(), ls[b].all(); x != y {
			return x > y
		}
		return ls[a].j.Name < ls[b].j.Name
	})
	for _, l := range ls {
		if in[l.j] && len(f.Longest) < dueNamed && 2*l.all() >= ls[0].all() {
			f.Longest = append(f.Longest, FinishOf{l.j.Name, shownLeft(l.all().Seconds())})
		}
	}
	return f
}

// windowAt: the window in which at lies, of the waves of these machines; of several the one that ends
// first. Zero: they have none, or at lies outside of it, as a person chose. m.mu held.
func (m *Manager) windowAt(js []*Job, at time.Time) (wave string, start, end time.Time) {
	for _, j := range js {
		w := m.Waves[j.Wave]
		if w == nil || w.WindowEnd == nil || at.After(*w.WindowEnd) || w.WindowStart != nil && at.Before(*w.WindowStart) {
			continue
		}
		if end.IsZero() || w.WindowEnd.Before(end) {
			wave, start, end = w.Name, time.Time{}, w.WindowEnd.UTC()
			if w.WindowStart != nil {
				start = *w.WindowStart
			}
		}
	}
	return wave, start, end
}
