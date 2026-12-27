package manager

// How copies share a limit (times.go).
//
// The data of a copy go straight from its source to its new VM. Nothing that they pass
// could hold several copies to one limit. So the manager gives each running copy a part
// of it, in the answer to the reports that the copy sends every few seconds, and the
// copy keeps to it on the wire from then on (transfer/speed.go). It says back what it
// keeps to.
//
//   - The parts (divide). What a copy cannot use the others get: one that was not held up
//     gets a little more than it used of late, the others divide the rest. What is left over
//     is divided too, so that each may go faster at once when it can.
//   - The sum of what was said is never more than the limit. A part goes down at once, and
//     up only by what is free: by what the others were told, or still keep to where they have
//     not said yet that they go slower. After a start of the manager nobody is told more before
//     all have said what they keep to.
//   - What cannot be held to a part is taken from the others' first: a cutover's final copy,
//     and a copy whose program is older than this. That one keeps to its end the part that it
//     began with, so it never gets more than what is its own when all others run too.
//   - A copy that begins finds nothing free. It goes slowly (speedLeast) for the seconds until
//     the others have made room.
//   - So many copies that each has a useful part (partKbps); the others stand in the line
//     (queue.go, gateSpeed). A few copies that end are worth more than many that crawl, each
//     with its snapshot.
//
// With what holds now a copy is told what the clock changes later (CopySpeed.Next). So it
// follows the clock to the second, and also while it does not reach the manager.

import (
	"fmt"
	"math"
	"sort"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// KnowsSpeed: this source's program goes another way while a copy runs (RegisterReq.Knows).
const KnowsSpeed = "speed"

const (
	// speedLeast (kbit/s): no copy gets less than that, and one that all but stands still
	// (SpeedWay.Stands) gets that. A connection on which nothing moves is taken for a broken one.
	speedLeast = 256
	// partKbps: a limit lets so many copies run at once that each can have this, and at least
	// partCopies.
	partKbps, partCopies = 10000, 2
	// speedMore, speedRoom (kbit/s): a copy that is not held up may go so much faster than it
	// went of late. When it does it is held up, and gets as much as the others.
	speedMore, speedRoom = 1.2, 500
	// speedHeld (%): a copy that its limit held up for so much of the time could use more.
	speedHeld = 10
	// speedEvery: the parts are worked out anew at most once in that time.
	speedEvery = time.Second
	// speedMean: the speed of a copy is that of about so long.
	speedMean = 10 * time.Second
	// The changes of the clock that a copy is told ahead of time.
	stepsMost, stepsFar = 8, 48 * time.Hour
)

// SpeedWay is one way for a copy to go. Empty: as fast as it can while it gives way.
type SpeedWay struct {
	// Kbps: it sends no more than so many kbit/s, on the wire. Reads: nor does it read more
	// from a source that it reads over a network.
	Kbps  int64 `json:"kbps,omitempty"`
	Reads bool  `json:"reads,omitempty"`
	// Full: it gives way to nobody. Stands: it all but stands still, whatever it reads from.
	Full   bool `json:"full,omitempty"`
	Stands bool `json:"stands,omitempty"`
}

// CopySpeed is what a copy is told of its speed, with its order and in the answers to its
// reports. What it was told last holds.
type CopySpeed struct {
	SpeedWay
	Next []SpeedStep `json:"next,omitempty"`
}

// SpeedStep is a way that holds from so many seconds after it was said.
type SpeedStep struct {
	InS int64 `json:"in_s"`
	SpeedWay
}

// At is the way that holds so long after it was said.
func (s *CopySpeed) At(after time.Duration) SpeedWay {
	way := s.SpeedWay
	for _, n := range s.Next {
		if after < time.Duration(n.InS)*time.Second {
			break
		}
		way = n.SpeedWay
	}
	return way
}

// copySpeed is what the manager knows of how fast a copy goes that runs.
type copySpeed struct {
	pass int
	// takes: its program knows KnowsSpeed. Else its limit is the one that it began with.
	takes  bool
	said   CopySpeed
	saidAt time.Time // zero: a manager before this one said it
	keeps  int64     // the kbit/s that it said it keeps to; 0: no limit, -1: it has not said yet
	owed   bool      // it is told again: it goes another way than it was told, or a manager before this one told it
	// What it did: the counts of its last report, and the kbit/s of late: sent, and read over
	// a network (0 where it is not).
	sent, read  int64
	at          time.Time
	rated       bool // these two are known
	kbps, reads float64
	free        float64 // the fastest that it sent with nothing holding it
	held        bool    // its limit held it up
	// All its work, its waiting for a limit and its reading, ms of its workers, by the last report.
	// They are counted from the first look at the disk that it names.
	disk                  int
	work, waited, reading int64
	// The minute that Job.FastestMbps is measured in: what had been sent when it began.
	minute     time.Time
	minuteSent int64
}

// slowed: the part of dt, the time since the report before p, that its speed took of the copy: all
// of it while it all but stood still, else its waiting for its limit. But not of the time that the
// disk needs to read it with one reader: several at a time, as in a copy that nothing holds, need
// not be faster.
func (s *copySpeed) slowed(p *transfer.Progress, is *SpeedWay, dt time.Duration) float64 {
	work, waited := p.WorkMS(), int64(0)
	if p.Link != nil {
		waited = p.Link.HeldMS
	}
	if is != nil && is.Reads {
		waited += p.TurnMS
	}
	if p.Disk != s.disk || work < s.work || waited < s.waited {
		s.work, s.waited, s.reading = 0, 0, 0
	}
	all, of, read := work-s.work, waited-s.waited, p.ReadMS-s.reading
	s.disk, s.work, s.waited, s.reading = p.Disk, work, waited, p.ReadMS
	switch {
	case is != nil && is.Stands:
		return 1
	case !s.held || all <= 0:
		return 0
	}
	disks := math.Max(float64(p.AtOnce), 1)
	return math.Max(0, 1-math.Max(1-float64(of)/float64(all), float64(read)/disks/1000/dt.Seconds()))
}

// fastest keeps the most that a copy of j sent in a minute, sent being all that it sent so far.
func (s *copySpeed) fastest(j *Job, sent int64, now time.Time) {
	since := now.Sub(s.minute)
	if !s.minute.IsZero() && sent >= s.minuteSent {
		if since < time.Minute {
			return
		}
		j.FastestMbps = math.Max(j.FastestMbps, wireMbit(sent-s.minuteSent)/since.Seconds())
	}
	s.minute, s.minuteSent = now, sent
}

// wireMbit: so many bytes that a copy sent, in Mbit as they count with a limit.
func wireMbit(sent int64) float64 { return float64(sent) * 8 / 1e6 / wirePart }

// uses: the kbit/s that count with a limit. reads: what it reads counts as well.
func (s *copySpeed) uses(reads bool) float64 {
	if reads {
		return math.Max(s.kbps, s.reads)
	}
	return s.kbps
}

// speedOf: that of the copy of j that runs. m.mu held.
func (m *Manager) speedOf(j *Job) *copySpeed {
	if s := j.speed; s != nil && s.pass == j.PassNo {
		return s
	}
	j.speed = &copySpeed{pass: j.PassNo, takes: m.takesSpeed(j) && !j.final, keeps: -1}
	if !j.speed.takes {
		j.speed.beganWith(j)
	}
	return j.speed
}

// beganWith: the copy of j keeps to its end the limit that it began with.
func (s *copySpeed) beganWith(j *Job) {
	s.takes, s.said, s.keeps = false, CopySpeed{}, 0
	if n := len(j.Passes); n > 0 {
		s.said.Kbps = int64(olderKbps(j.Passes[n-1].LimitMbps))
		s.keeps = s.said.Kbps
	}
}

// takesSpeed: a copy of j goes another way while it runs. m.mu held.
func (m *Manager) takesSpeed(j *Job) bool {
	n := m.Nodes[j.SourceNode]
	return n != nil && contains(n.Knows, KnowsSpeed)
}

// told: the kbit/s that it may go at by what it was told; 0: no limit. It is as if it had none
// while that is not known.
func (s *copySpeed) told(now time.Time) int64 {
	if s.saidAt.IsZero() && s.takes {
		return max64(s.keeps, 0)
	}
	way := s.said.At(now.Sub(s.saidAt))
	return way.Kbps
}

// takesUp: the kbit/s of a limit that nobody else may have because of it: what it was told, or
// what it still keeps to.
func (s *copySpeed) takesUp(now time.Time) float64 {
	t := s.told(now)
	if t == 0 || s.keeps <= 0 {
		return math.Inf(1)
	}
	return float64(max64(t, s.keeps))
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// wirePart: of what goes over the wire so much are the data of the copy; the rest is what TLS, TCP
// and IP put around them.
const wirePart = 0.95

// WireRate: the bytes a second of its own data with which a copy keeps to kbps on the wire.
func WireRate(kbps int64) int64 { return int64(float64(kbps) * 1000 / 8 * wirePart) }

// olderMbps is the limit that an order names to a program that knows no KnowsSpeed, so that its
// copy stays under kbps on the wire: such a one counts its own data alone, in whole Mbit/s.
// olderKbps: what a copy with such a limit puts on the wire.
func olderMbps(kbps int64) int   { return int(max64(int64(float64(kbps)*wirePart/1000), 1)) }
func olderKbps(mbps int) float64 { return float64(mbps) * 1000 / wirePart }

// speedSeen notes what a report says of the speed of j's copy. After paceFeed; m.mu held.
func (m *Manager) speedSeen(j *Job, r *Report) {
	if r.Pass != j.PassNo || !running(j) {
		return
	}
	s, now := m.speedOf(j), m.now()
	p := r.Progress
	switch {
	case !s.takes:
	case r.Speed != nil:
		if most := float64(r.Speed.Kbps); most > 0 && (s.keeps <= 0 || r.Speed.Kbps < s.keeps) {
			// It goes slower now: the mean does not go on remembering how fast it was.
			s.kbps = math.Min(s.kbps, most)
			if r.Speed.Reads {
				s.reads = math.Min(s.reads, most)
			}
		}
		if s.keeps = r.Speed.Kbps; s.saidAt.IsZero() {
			s.said, s.saidAt, s.owed = CopySpeed{SpeedWay: *r.Speed}, now, true // of the manager before
		} else if *r.Speed != s.said.At(now.Sub(s.saidAt)) {
			s.owed = true // that answer was lost on its way
		}
	case p != nil && s.saidAt.IsZero():
		// A manager from before this ordered it, without a speed: it goes on as it began.
		s.beganWith(j)
		m.speedAnew()
	}
	if p == nil {
		return
	}
	if p.Phase == "opening" {
		s.rated = true // nothing goes over the wire
		return
	}
	read := int64(0)
	if readsOverNetwork(m.Nodes[j.SourceNode]) {
		read = j.paceBytes
	}
	sent, was := p.WireBytes-s.sent, read-s.read
	dt := now.Sub(s.at)
	first := s.at.IsZero()
	if !first && dt < speedEvery/2 {
		return // a report that was held up on its way
	}
	s.sent, s.read, s.at = p.WireBytes, read, now
	s.fastest(j, p.WireBytes, now)
	if first || sent < 0 || was < 0 { // it connected anew, or reports overtook each other
		return
	}
	k := 1 - math.Exp(-dt.Seconds()/speedMean.Seconds())
	rate := func(bytes int64) float64 { return float64(bytes) * 8 / 1000 / wirePart / dt.Seconds() }
	stood := s.kbps < 1 && s.reads < 1
	if stood {
		k = 1 // there is nothing yet to take a mean with
	}
	s.kbps += k * (rate(sent) - s.kbps)
	s.reads += k * (rate(was) - s.reads)
	s.rated = true
	if s.held = p.Link != nil && p.Link.Limited >= speedHeld; !s.held && !stood { // its first data only fill the buffers on their way
		s.free = math.Max(s.free, s.kbps)
	}
	if n, part := len(j.Passes), s.slowed(p, r.Speed, dt); n > 0 && m.limitFor(j) == 0 { // else that one holds for the final copy too
		j.Passes[n-1].Slowed += part * dt.Seconds()
		j.Passes[n-1].SlowedSent += int64(part * float64(sent))
	}
}

// readsOverNetwork: the source is read from outside, over the network that it is on: a VM of
// a platform that hands out its disks. Not an agent in the machine or on its Hyper-V host, and
// not a disk image file.
func readsOverNetwork(n *Node) bool {
	return n != nil && n.Machine != nil && !n.Machine.BootImage && n.Machine.Platform != "image" && !readBesidePrograms(n)
}

// speedPool is a limit that copies share.
type speedPool struct {
	speedTotal
	copies int     // that are held to it now, final ones not counted
	left   float64 // kbit/s for those that take a part
	free   float64 // of the whole, what nobody was told (it can be less than nothing)
	open   int     // of so many it is not known what they take of it
}

// speedParts is the look at all running copies that the answers of one second go by.
type speedParts struct {
	at     time.Time
	pools  map[string]*speedPool
	part   map[*Job]float64 // kbit/s; not there: no limit
	copies map[string]int   // running, by who could say something for them (timesBy.key)
}

// speedAnew: something changed that the parts go by.
func (m *Manager) speedAnew() { m.speeds = nil }

// partsNow works out the parts. with: a copy that is about to begin, or nil. m.mu held.
func (m *Manager) partsNow(with *Job) *speedParts {
	now := m.now()
	if p := m.speeds; p != nil && with == nil && !now.Before(p.at) && now.Sub(p.at) < speedEvery {
		return p
	}
	out := &speedParts{at: now, pools: map[string]*speedPool{}, part: map[*Job]float64{}, copies: map[string]int{}}
	var pools []*speedPool
	var cs []*sharer
	for _, j := range m.Jobs {
		if !running(j) && j != with {
			continue
		}
		ct := m.timesAt(j, now)
		for _, by := range m.timesOf(j) {
			if by.shared() {
				out.copies[by.key()]++
			}
		}
		c := &sharer{j: j, own: float64(ct.mbps) * 1000}
		for _, t := range ct.totals {
			p := out.pools[t.key()]
			if p == nil {
				p = &speedPool{speedTotal: t, left: float64(t.mbps) * 1000, free: float64(t.mbps) * 1000}
				out.pools[t.key()], pools = p, append(pools, p)
			}
			c.in = append(c.in, p)
		}
		if j == with {
			c.want = math.Inf(1)
			cs = append(cs, c)
			continue
		}
		s := m.speedOf(j)
		if !s.takes || j.final {
			// Nothing said now reaches it: the others have what it leaves. One that keeps
			// to a part may not even use that.
			use := s.uses(m.countsReads(j, ct)) * 1.1
			if k := float64(s.said.Kbps); k > 0 && !j.final && (s.held || use == 0 || use+speedRoom > k) {
				use = k
			}
			for _, p := range c.in {
				p.left -= use
				p.free -= use
				if !j.final {
					p.copies++
				}
				if use == 0 && !s.rated {
					p.open++ // nobody is told more before that is known
				}
			}
			continue
		}
		for _, p := range c.in {
			p.copies++
			if u := s.takesUp(now); math.IsInf(u, 1) {
				p.open++
			} else {
				p.free -= u
			}
		}
		if len(c.in) == 0 && c.own == 0 {
			continue
		}
		use := s.uses(m.countsReads(j, ct))
		c.want = use*speedMore + speedRoom
		if s.held || use == 0 {
			c.want = math.Inf(1) // it takes what it gets, or nothing is known of it yet
		}
		if _, stands := m.heldNow(j, now); stands {
			c.own = speedLeast
		}
		c.first = m.forCutover(j)
		cs = append(cs, c)
	}
	divide(cs, pools)
	for _, c := range cs {
		out.part[c.j] = c.got
	}
	if with == nil {
		m.speeds = out
	}
	return out
}

// sharer is a copy that takes its part of one or more limits.
type sharer struct {
	j     *Job
	own   float64 // a limit of its own; 0: none
	want  float64 // what it can use, as far as it has shown
	first bool    // of a cutover: before the others
	in    []*speedPool
	got   float64
}

// divide gives each of cs its part of what is left in its pools: first the least to all, then
// what those of a cutover can use, then what the others can, then the rest to all. All kbit/s.
func divide(cs []*sharer, pools []*speedPool) {
	for _, c := range cs {
		c.got = speedLeast
		for _, p := range c.in {
			p.left -= c.got
		}
	}
	own := func(c *sharer) float64 {
		if c.own > 0 {
			return c.own
		}
		return math.Inf(1)
	}
	fill(cs, pools, func(c *sharer) float64 {
		if !c.first {
			return 0
		}
		return math.Min(c.want, own(c))
	})
	fill(cs, pools, func(c *sharer) float64 { return math.Min(c.want, own(c)) })
	fill(cs, pools, own)
}

// fill lets the parts of all copies grow alike until each has what most says, or one of its
// pools is empty.
func fill(cs []*sharer, pools []*speedPool, most func(*sharer) float64) {
	const eps = 1e-3
	takers := map[*speedPool]int{}
	grows := func(c *sharer) bool {
		if c.got >= most(c)-eps {
			return false
		}
		for _, p := range c.in {
			if p.left <= eps {
				return false
			}
		}
		return true
	}
	active := append([]*sharer(nil), cs...)
	for {
		for _, p := range pools {
			takers[p] = 0
		}
		n := 0
		for _, c := range active {
			if grows(c) {
				active[n] = c
				n++
				for _, p := range c.in {
					takers[p]++
				}
			}
		}
		if active = active[:n]; n == 0 {
			return
		}
		step := math.Inf(1)
		for _, p := range pools {
			if k := takers[p]; k > 0 {
				step = math.Min(step, p.left/float64(k))
			}
		}
		for _, c := range active {
			step = math.Min(step, most(c)-c.got)
		}
		if math.IsInf(step, 1) {
			return // no limit holds them
		}
		for _, c := range active {
			c.got += step
			for _, p := range c.in {
				p.left -= step
			}
		}
	}
}

// wayOf is how the copy of j is to go now. begins: it is about to begin. m.mu held.
func (m *Manager) wayOf(j *Job, now time.Time, begins bool) SpeedWay {
	ct := m.timesAt(j, now)
	way := SpeedWay{Full: ct.full}
	if !begins {
		if _, held := m.heldNow(j, now); held {
			return SpeedWay{Kbps: speedLeast, Reads: true, Stands: true} // it is paused soon, or stays
		}
	}
	if ct.mbps == 0 && len(ct.totals) == 0 {
		return way
	}
	way.Reads = m.countsReads(j, ct)
	with := j
	if !begins {
		with = nil
	}
	parts := m.partsNow(with)
	part := parts.part[j]
	if begins && !m.takesSpeed(j) {
		for _, t := range ct.totals {
			part = math.Min(part, float64(t.mbps)*1000/float64(m.sharers(t)))
		}
		way.Kbps = int64(math.Max(part, 1000)) // it knows whole Mbit/s only
		return way
	}
	// Up to that, but no further than what is free.
	was, up := float64(0), math.Inf(1)
	var s *copySpeed
	if !begins {
		s = m.speedOf(j)
		if was = float64(s.told(now)); was == 0 {
			was = math.Inf(1)
		}
	}
	for _, t := range ct.totals {
		p := parts.pools[t.key()]
		free, open := p.free, p.open
		if s != nil { // but for its own
			if u := s.takesUp(now); math.IsInf(u, 1) {
				open--
			} else {
				free += u
			}
		}
		if open > 0 {
			free = 0
		}
		up = math.Min(up, free)
	}
	if part > was {
		part = math.Max(was, math.Min(part, up))
	}
	way.Kbps = int64(math.Max(part, speedLeast))
	return way
}

// sharers: so many copies would share t if all ran that can. m.mu held.
func (m *Manager) sharers(t speedTotal) int {
	n, most := 0, speedCopies(t.mbps)
	for _, j := range m.Jobs {
		if j.State != "done" && m.isOf(j, t.timesBy) {
			if n++; n == most {
				break
			}
		}
	}
	return orDefault(n, 1)
}

// countsReads: what j's copy reads from its platform is held to its limit too: it goes over
// the network that the limit is for. Not where only its destination has one, and not where the
// source is read at its own site and only the data of the copy leave it. m.mu held.
func (m *Manager) countsReads(j *Job, ct copyTimes) bool {
	n := m.Nodes[j.SourceNode]
	if !readsOverNetwork(n) || siteKey(n) != "" {
		return false
	}
	if ct.mbps > 0 {
		return true
	}
	for _, t := range ct.totals {
		if t.Kind != timesDest {
			return true
		}
	}
	return false
}

// stepsOf: how the clock changes the way of j's copy from now on, when it goes was. A limit that
// is shared then counts as divided among those that run now. Where it goes on as it is, and
// something else ends that held j, j has no more of it than before: the others have the rest, and
// are not told of that moment. Its next answers give it more. m.mu held.
func (m *Manager) stepsOf(j *Job, now time.Time, was SpeedWay) (out []SpeedStep) {
	at := m.timesAt(j, now).next
	for len(out) < stepsMost && !at.IsZero() && at.Sub(now) < stepsFar {
		ct := m.timesAt(j, at)
		way := SpeedWay{Full: ct.full}
		switch {
		case len(ct.none) > 0 && !m.goesFirst(j) && !m.aheadBy(j, at):
			way = SpeedWay{Kbps: speedLeast, Reads: true, Stands: true}
		case ct.mbps > 0 || len(ct.totals) > 0:
			part := math.Inf(1)
			if ct.mbps > 0 {
				part = float64(ct.mbps) * 1000
			}
			for _, t := range ct.totals {
				n := 1
				if k := m.partsNow(nil).copies[t.key()]; k > n {
					n = k
				}
				part = math.Min(part, float64(t.mbps)*1000/float64(n))
				if was.Kbps > 0 && t.t.at(at).from.Before(at) {
					part = math.Min(part, float64(was.Kbps))
				}
			}
			way.Kbps, way.Reads = int64(math.Max(part, speedLeast)), m.countsReads(j, ct)
		}
		was = way
		out = append(out, SpeedStep{InS: int64(math.Ceil(at.Sub(now).Seconds())), SpeedWay: way})
		at = ct.next
	}
	return out
}

// speedBegins gives the order for a copy of j its speed. m.mu held.
func (m *Manager) speedBegins(j *Job, c *Command) {
	now := m.now()
	if c.NormalPriority = m.takesAll(j); c.Final {
		c.LimitMbps = m.limitFor(j)
	} else {
		say := CopySpeed{SpeedWay: m.wayOf(j, now, true)}
		say.Next = m.stepsOf(j, now, say.SpeedWay)
		switch {
		case m.takesSpeed(j):
			if c.Speed = &say; say.Kbps > 0 {
				c.LimitMbps = int(max64(say.Kbps/1000, 1)) // for the record of the copy
			}
		case say.Kbps > 0:
			c.LimitMbps = olderMbps(say.Kbps) // all that it takes
		}
	}
	j.speed = &copySpeed{pass: j.PassNo, takes: c.Speed != nil, saidAt: now}
	if c.Speed != nil {
		j.speed.said = *c.Speed
	} else {
		j.speed.said.Kbps = int64(olderKbps(c.LimitMbps))
	}
	j.speed.keeps = j.speed.said.Kbps
	m.speedAnew()
}

// speedSays is how j's running copy is to go from now on; nil: as it was told. m.mu held.
func (m *Manager) speedSays(j *Job) *CopySpeed {
	if !running(j) || j.final {
		return nil
	}
	s, now := m.speedOf(j), m.now()
	if !s.takes || s.saidAt.IsZero() {
		return nil // it says what it keeps to with its next report
	}
	say := CopySpeed{SpeedWay: m.wayOf(j, now, false)}
	say.Next = m.stepsOf(j, now, say.SpeedWay)
	if say.SpeedWay == (SpeedWay{}) && len(say.Next) == 0 && s.said.SpeedWay == (SpeedWay{}) && len(s.said.Next) == 0 && !s.owed {
		return nil // nobody has said anything, as nearly everywhere
	}
	if p := m.speeds; p != nil && len(p.pools) > 0 {
		// The next answers of this second count with it.
		for _, t := range m.timesAt(j, now).totals {
			if q := p.pools[t.key()]; q != nil {
				if u := s.takesUp(now); math.IsInf(u, 1) {
					q.open--
				} else {
					q.free += u
				}
				q.free -= math.Max(float64(say.Kbps), float64(s.keeps))
				if s.keeps <= 0 {
					q.open++
				}
			}
		}
	}
	s.said, s.saidAt, s.owed = say, now, false
	return &say
}

// speedCopies: how many copies a limit lets run at once.
func speedCopies(mbps int) int {
	if n := mbps * 1000 / partKbps; n > partCopies {
		return n
	}
	return partCopies
}

// speedTick pauses copies where a limit has become too small for all that run: those that
// began last. They wait in its line. m.mu held.
func (m *Manager) speedTick() {
	m.speedAnew()
	for _, p := range m.partsNow(nil).pools {
		n, most := p.copies, int(float64(p.mbps)*1000/speedLeast)
		if n <= most {
			continue
		}
		var js []*Job
		for _, j := range m.Jobs {
			if !running(j) || j.final {
				continue
			}
			for _, t := range m.timesAt(j, m.now()).totals {
				switch {
				case t.key() != p.key():
				case j.Stopping != nil:
					n-- // it makes room already
				case j.State == "syncing" && !m.goesFirst(j):
					js = append(js, j)
				}
			}
		}
		sort.Slice(js, func(a, b int) bool {
			return js[a].Passes[len(js[a].Passes)-1].Start.After(js[b].Passes[len(js[b].Passes)-1].Start)
		})
		for _, j := range js {
			if n <= most {
				break
			}
			j.paceQueued, j.limitTo = j.Passes[len(j.Passes)-1].Start, true
			if j.limitTo = m.pacePause(j, fmt.Sprintf("the limit of %d Mbit/s for %s is too small for the %d copies that run", p.mbps, p.whose(), p.copies)); j.limitTo {
				n--
			}
		}
	}
}

// heldBySpeed: a limit that several share held one of js up of late: what they do says nothing of
// the host, the datastore or the link that they go through, and one more brings nothing (pace.go).
// Beside one that is slow by a limit of its own another goes as fast as ever. m.mu held.
func (m *Manager) heldBySpeed(js []*Job) bool {
	for _, j := range js {
		if m.heldByShared(j) {
			return true
		}
	}
	return false
}

// heldByShared: a limit held the copy of j up of late, and it is not one of its own. m.mu held.
func (m *Manager) heldByShared(j *Job) bool {
	s := j.speed
	if s == nil || s.pass != j.PassNo || !s.held {
		return false
	}
	now := m.now()
	own := float64(m.timesAt(j, now).mbps) * 1000
	return own == 0 || float64(s.told(now)) <= own-olderKbps(1) // an older program is told whole Mbit/s
}

// standsStill: the copy of j that runs was told to all but stand still, and does. m.mu held.
func (m *Manager) standsStill(j *Job) bool {
	s := j.speed
	return s != nil && s.pass == j.PassNo && s.takes && s.said.At(m.now().Sub(s.saidAt)).Stands
}

// takesPlace: those of js, the copies at gate key, that take a place there from j. All of them
// where a person set the number. Where the manager finds it, not one that all but stands still for
// hours; and at a datastore or a site not one that is held up by a limit which others share and j
// is not under: with that one alone it has next to nothing to do. m.mu held.
func (m *Manager) takesPlace(js []*Job, key string, j *Job) (out []*Job) {
	if gateKind(key) != gateSpeed && (fixedGate(key) || perHost(key) && !m.paceAuto()) {
		return js
	}
	for _, o := range js {
		if !m.standsStill(o) && !(flowGate(key) && m.heldByShared(o) && !m.sharesLimit(o, j)) {
			out = append(out, o)
		}
	}
	return out
}

// sharesLimit: one of the limits that hold the copy of o up holds for j too. m.mu held.
func (m *Manager) sharesLimit(o, j *Job) bool {
	parts, holds := m.partsNow(nil), false
	for _, t := range m.timesAt(o, m.now()).totals {
		if p := parts.pools[t.key()]; p == nil || o.speed.takes && p.left >= 1 {
			continue // there is more of this one
		}
		if holds = true; m.isOf(j, t.timesBy) {
			return true
		}
	}
	return !holds
}

// speedChanged: one of js goes by another limit of its own than at the last look at hp: what was
// measured before says nothing of now. m.mu held.
func (m *Manager) speedChanged(hp *hostPace, js []*Job) (changed bool) {
	own := map[string]int{}
	for _, j := range js {
		own[j.ID] = m.timesAt(j, m.now()).mbps
		was, seen := hp.own[j.ID]
		changed = changed || seen && was != own[j.ID]
	}
	hp.own = own
	return changed
}

// ---------------------------------------------------------------------------
// What the console shows

// SpeedNow is how fast the copies of a machine may go now, where anybody has said it.
type SpeedNow struct {
	Do   string `json:"do"` // auto | full | limit | none
	Mbps int    `json:"mbps,omitempty"`
	timesBy
	// Until: when that one says something else; of doNone: when copies of it may run again.
	Until *time.Time `json:"until,omitempty"`
	// Ahead: of doNone, before Until: when the last copy before its planned cutover runs all the
	// same, or goes on (copyhours.go).
	Ahead *time.Time `json:"ahead,omitempty"`
	// By: of doNone, all who keep it back until then, where they are several.
	By []timesBy `json:"by,omitempty"`
	// Of the copy that runs: its part of a limit for several (Mbit/s), and how many share it.
	Part float64 `json:"part_mbps,omitempty"`
	With int     `json:"with,omitempty"`
	// Later: the copy that runs keeps the speed with which it began (its program is older
	// than this): this holds from the next one on.
	Later bool `json:"later,omitempty"`
	// Stands: it all but stands still now (copyhours.go).
	Stands bool `json:"stands,omitempty"`
}

// speedNow: nil where nobody has said anything. m.mu held.
func (m *Manager) speedNow(j *Job) *SpeedNow {
	by := m.timesOf(j)
	if len(by) == 0 || j.State == "done" || j.State == "cutover" {
		return nil
	}
	now := m.now()
	ct := m.timesAt(j, now)
	runs := running(j) && j.State == "syncing"
	v := &SpeedNow{Do: doAuto, timesBy: ct.fullBy}
	if ct.full {
		v.Do = doFull
	}
	if ct.mbps > 0 {
		v.Do, v.Mbps, v.timesBy = doLimit, ct.mbps, ct.mbpsBy
	}
	for _, t := range ct.totals {
		with := 0
		if p := m.partsNow(nil).pools[t.key()]; p != nil && runs {
			with = p.copies
		}
		if v.Do != doLimit || t.mbps/orDefault(with, 1) < v.Mbps/orDefault(v.With, 1) {
			v.Do, v.Mbps, v.timesBy, v.With = doLimit, t.mbps, t.timesBy, with
		}
	}
	var s *copySpeed // of the copy that runs
	stands := false
	if runs {
		s = m.speedOf(j)
		stands = s.takes && s.said.At(now.Sub(s.saidAt)).Stands
	}
	if n, in := m.noCopies(j, now); in && len(n.by) > 0 && (stands || !runs) {
		v = &SpeedNow{Do: doNone, timesBy: n.by[0], Stands: stands}
		if len(n.by) > 1 {
			v.By = n.by
		}
		if !n.until.IsZero() {
			v.Until = &n.until
		}
		if !n.ahead.IsZero() {
			v.Ahead = &n.ahead
		}
		return v
	}
	if v.Kind == "" {
		return nil // what somebody says holds at other times
	}
	if s := v.t.at(now); s.do != doNone { // or it is the limit from before that time (sayAt)
		if u := s.until; !u.IsZero() {
			v.Until = &u
		}
	} else if v.Do != doLimit {
		return nil
	}
	if runs {
		if v.Later = !s.takes; s.takes && v.With > 0 {
			v.Part = trace.Round(float64(s.told(now))/1000, 1)
		}
	}
	return v
}
