package transfer

// How many reads of a source's disk run at once is found while the copy runs.
//
// Until 2026-12-24 it was the number of CPUs, 4 to 8, whatever the disk. A
// disk at its limit (a virtual disk with a ceiling, a full disk shelf) gives
// eight reads of 1 MiB no more than one, and every small read of the
// machine's own programs waits behind all eight: measured with a disk of
// 200 MB/s, a database's reads took 44 ms instead of less than one. Asking for
// a low disk priority does not help there: of Linux' schedulers only the cfq
// of old kernels knows it. Storage that answers late but takes much at once
// gave eight reads half of what sixteen get.
//
// So a pace begins with one read, a small one on a machine at work, and goes up
// step by step while that brings more data. On a machine at work (Yield) it
// asks the disk what its programs feel: how long one small read takes while
// the copy reads, and how long while the copy holds still for a moment. When
// the small read has to wait clearly longer because of the copy, the copy asks
// for half as much at once. Where the system counts nobody else's requests on the
// disk, there is nobody to step back for. What the machine's writes feel the small
// reads do not tell: writepace.go.
//
// Before it steps back it makes sure that it is the copy they wait for: as many small
// reads again, while it stands still and right after beside it. Storage that other
// machines use too is slow by itself now and then, and most of its answers are quick
// and some take very long: the first release took both for its own fault, and copied
// 7 MB/s from a disk that gave 95 (2026-12-25).
//
// With one read at a time the size of the reads and a rest after each are left to
// choose from. A smaller read is over sooner; but where every request costs a fixed
// time (a head that moves, an emulated controller, storage behind a network) it holds
// the disk nearly as long as a large one and brings a fraction. So the copy measures
// what each size brings and how long it holds the disk, and takes the place that
// brings the most with small reads that wait little longer (place). It never rests
// for more than three times what the read took, and it keeps a quarter of the best
// speed that it had, unless small reads wait far longer because of it.
//
// A disk that a platform hands out, from storage that other machines use too
// (SharedStorage), begins with two reads and goes up the same way. Nobody can say
// there how long the others wait, so the copy's own reads tell: when they take
// much longer than in the minutes before, it asks for half as much, down to one
// read at once.
//
// Nothing in here knows a platform: a source disk that implements SharedDisk or
// SharedStorage is read this way.

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"sync"
	"time"

	"hcimig/internal/ownthread"
	"hcimig/internal/trace"
)

// SharedDisk is optionally implemented by a SourceDisk of the machine that
// the reader itself runs on: its reads and those of the machine's own
// programs meet at one disk. The sender finds the number of reads at once for
// such a disk while it runs (ReadPace).
type SharedDisk interface {
	// ProbeRead reads ProbeBytes at off (a multiple of them) the way the
	// machine's own programs do, past every cache and at their priority, and
	// says how long the disk took. (Not the caller's clock around the read:
	// that counts the wait for a free CPU too, some ms while the copy's
	// workers have them all; see ownthread.ReadAt.) It is called while other
	// reads run, always on the same thread.
	ProbeRead(off int64) (time.Duration, error)
	// DiskLoad: what the system has counted on the disk that the reads go
	// to, for all programs together. ok is false when it keeps no count:
	// then the machine's programs are taken to be at work.
	DiskLoad() (l DiskLoad, ok bool)
}

// SharedStorage is optionally implemented by a SourceDisk that a platform hands
// out from storage that other machines use too, and that answers several reads at
// once (SCP: the port for a VM's disk). The sender finds how many while it runs
// (ReadPace).
type SharedStorage interface {
	SharedStorage()
}

// ProbeBytes is the size of one small read (SharedDisk.ProbeRead).
const ProbeBytes = 4096

// DiskLoad is what an operating system has counted on one disk since some
// moment that stays the same.
type DiskLoad struct {
	Writes    uint64 // writes that are finished
	ReadBytes uint64 // bytes read
	// Timed: the system also counts how long the finished writes took, added up
	// from when each was handed to it, in ms (from 0 again after 32 bits), and
	// how many are not finished. Only then does the copy give way to writes
	// (writepace.go).
	Timed   bool
	WriteMS uint32
	Waiting int
}

// paceStep is how much the copy asks of the disk at once.
type paceStep struct {
	reads int // under way at the same time
	bytes int // of each, at the most
}

// paceSteps, in the order in which they are tried. A small read of somebody
// else waits for what was asked before it. Where a disk's time goes by the bytes (a
// ceiling), one read of 128 KiB holds it an eighth as long as one of 1 MiB, and the copy
// gets as much either way; on storage where each request has a time of its own it
// held it nearly half as long. So each is measured (paceJudge.place). (No smaller ones:
// some platforms count the requests, not the bytes.) The steps are wide enough to tell
// a gain from the noise of a measurement.
var paceSteps = []paceStep{{1, 128 << 10}, {1, 256 << 10}, {1, 512 << 10}, {1, 1 << 20},
	{2, 1 << 20}, {3, 1 << 20}, {4, 1 << 20}, {6, 1 << 20}, {8, 1 << 20}, {12, 1 << 20}, {16, 1 << 20}}

// paceRests: on the lowest step, the rest after each read, in the times it
// took. The last one leaves the copy a quarter of the time.
var paceRests = []float64{0, 0.5, 1, 2, 3}

const (
	paceGain     = 1.10                  // a step up stays when it brings this much more data
	paceHold     = 10                    // judgements at rest after a step that was taken back
	paceHoldMost = 60                    // the same after several in a row
	paceRoomMin  = time.Millisecond      // what a small read may wait longer on a quick disk
	paceRoomSlow = 5 * time.Millisecond  // and on one that takes 2 ms or more by itself
	paceRoomMax  = 10 * time.Millisecond // and at the most, however slow the disk is
	paceRoomFar  = 20 * time.Millisecond // beyond this the copy keeps no speed of its own
	paceMind     = 0.6                   // how much it minds what small reads wait beyond that room (paceJudge.place)
	paceFloor    = 4                     // up to there: one part in so many of the best speed that it had
	paceRestMost = time.Second           // the longest rest after one read (a disk that hangs)
	paceProbes   = 5                     // small reads for one judgement
	paceFair     = 12                    // and for a comparison, beside the copy and without it
	paceStale    = 300                   // judgements after which a size is measured again
	paceSpare    = 4                     // workers beyond the reads at once: they hash, compress and send
	paceLate     = 2.5                   // Through: a read that takes this many times longer than usual ...
	paceLateMin  = 20 * time.Millisecond // ... and at least this much, waits for others

	// From here on the machine's programs count as at work: writes a second,
	// or bytes read a second, on the average of some seconds (a journal that
	// is written every five seconds is nobody at work).
	paceBusyWrites = 5
	paceBusyBytes  = 64 << 10
	paceBusyShare  = 0.2 // what the last second counts in that average
)

// paceTimes: how often a pace does what (a variable for the tests).
type paceTimes struct {
	ask    time.Duration // between two small reads; more on a disk where each takes long
	askMax time.Duration
	judge  time.Duration // from one judgement to the next, at least
	look   time.Duration // between two looks at the disk without the copy's reads
	hold   time.Duration // the longest that a look may hold the copy still
	keep   time.Duration // how long a look counts
	others time.Duration // how long the machine's programs count as at work after their last requests

	// For what the writes feel (writepace.go):
	first     time.Duration // to the first look, and to the next after a change; then twice as long each time, up to look
	watch     time.Duration // the writes are looked at for so long while the copy stands still
	watchMost time.Duration // and at the most, when few of them are done by then
	blink     time.Duration // between two counts
	keepLevel time.Duration // a level is kept for so long before the copy tries to stand still for less
	keepMost  time.Duration // and at the most, after tries that failed
}

// paceTellEvery: a change of the pace is written down at most this often.
const paceTellEvery = time.Minute

var paceEvery = paceTimes{ask: 100 * time.Millisecond, askMax: time.Second, judge: time.Second,
	look: 30 * time.Second, hold: 2 * time.Second, keep: 5 * time.Minute, others: 30 * time.Second,
	first: 2 * time.Second, watch: 250 * time.Millisecond, watchMost: time.Second, blink: 10 * time.Millisecond,
	keepLevel: 10 * time.Second, keepMost: time.Minute}

// paceRoom: how much longer than quiet (the time a small read takes without
// the copy, on the average) one may take because of the copy: 1 ms on a quick disk,
// 5 ms or as long again on one that is slow by itself. far: how much longer before
// the copy gives up more than its share of the speed (paceFloor).
func paceRoom(quiet time.Duration) (room, far time.Duration) {
	room = paceRoomMin + 4*(quiet-paceRoomMin)
	if room < paceRoomMin {
		room = paceRoomMin
	}
	if room > paceRoomSlow {
		room = paceRoomSlow
	}
	if quiet > room {
		room = quiet
	}
	if room > paceRoomMax {
		room = paceRoomMax
	}
	if far = 4 * room; far > paceRoomFar {
		far = paceRoomFar
	}
	return room, far
}

// paceStepFor: the highest step with at most n reads at once; 0: the lowest.
func paceStepFor(n int) int {
	i := 0
	for k, s := range paceSteps {
		if s.reads <= n {
			i = k
		}
	}
	return i
}

// paceHalf: the step that asks for half as much as step i.
func paceHalf(i int) int {
	want := paceSteps[i].reads * paceSteps[i].bytes / 2
	for i > 0 && paceSteps[i].reads*paceSteps[i].bytes > want {
		i--
	}
	return i
}

// paceView is what one stretch of the copy showed.
type paceView struct {
	rate        float64       // bytes read a second
	wanted      bool          // more reads were wanted most of the time: reading holds the copy back
	others      bool          // the machine's own programs use the disk
	wait, quiet time.Duration // a small read beside the copy, and without it, as most are; 0: not known
	mean        time.Duration // and one without it on the average, with those that take very long
	late        bool          // Through: the copy's reads take much longer than usual

	// Of the time in which the copy read (0: not known).
	gives float64       // bytes a second
	part  float64       // of all the time
	holds time.Duration // who comes then waits so long, on the average, until the read under way is done
	data  bool          // most of what was read holds something: a disk was asked
}

// paceSeen is what a step brings, as far as it was measured.
type paceSeen struct {
	views int
	last  int     // the view it was last measured in
	gives float64 // paceView
	holds time.Duration
}

// paceJudge decides, from one view to the next. It knows no clock and no
// disk, so that the tests can show it any.
type paceJudge struct {
	yield  bool // the machine's own programs come first
	most   int  // the highest step
	least  int  // the lowest that is stepped back to
	step   int  // index into paceSteps
	rest   int  // index into paceRests; only with one read at once
	others bool // the machine's programs were at work in the last view

	try    bool    // the last step up is on trial
	base   float64 // what the step before it brought
	hold   int     // views to sit out before the next step up
	fails  int     // steps in a row that were taken back
	polite int     // the step at which the others were last found undisturbed
	gave   bool    // less than the disk would give, for the others
	stands float64 // the copy stands still for the machine's writes, so many times as long as it reads (writepace.go): no more is tried

	seen  []paceSeen    // of each step
	view  int           // so many so far
	here  int           // since the last change
	scan  bool          // the sizes of a single read are being measured, one after the other
	since int           // the view in which that was last begun
	odd   int           // so many views in a row the step brought half or twice what it had before
	top   float64       // the best speed so far
	need  float64       // the rest of the copy takes so much; 0: any
	part  float64       // the copy read for this part of the last view
	hurts float64       // a small read waits so many times as long as the copy's reads hold the disk (paceView.holds):
	harm  float64       // the least squares over the last views and comparisons, these ...
	held  float64       // ... over those
	mean  time.Duration // paceView
	bears time.Duration // a small read may take so long, as was found, ...
	sat   int           // ... for so many views more
}

// judge draws the conclusion of a view. ask: small reads take too long, and
// compared wants to know whether that is the copy's doing.
func (c *paceJudge) judge(v paceView) (ask bool) {
	if v.late {
		c.try = false
		c.failed()
		if c.step = paceHalf(c.step); c.step < c.least {
			c.step = c.least
		}
		return false
	}
	others := c.yield && v.others
	c.learn(v, others)
	if others && !c.others && c.step > c.polite {
		// They are back at work: from where they were not disturbed.
		c.to(c.polite, 0)
		c.others, c.try, c.hold = true, false, 0
		return false
	}
	c.others = others
	if c.gave && c.top > 0 && c.knows(c.step) && c.brings(c.step, c.rest) > 0.9*c.top {
		c.gave = false
	}
	c.mean = v.mean
	room, far := c.room(v.quiet)
	known := others && v.quiet > 0 && v.wait > 0
	if c.sat--; c.sat < 0 {
		c.bears = 0
	}
	one := paceSteps[c.step].reads == 1
	next := -1 // a size to be measured
	if known && one {
		next = c.unseen()
	}
	if known && v.wait > v.quiet+room && v.wait > c.bears && (next < 0 || v.wait > v.quiet+far) {
		return true
	}
	if others {
		c.polite = c.step
	} else {
		c.rest, c.gave = 0, false
	}
	if c.try {
		c.try = false
		if v.rate < c.base*paceGain {
			c.to(c.step-1, 0) // it bought nothing
			c.failed()
			return false
		}
		c.fails, c.hold = 0, 0
	}
	if next >= 0 { // whatever was taken back before: without it there is no choice to make
		if !c.scan {
			c.scan, c.since = true, c.view
		}
		c.to(next, c.rest)
		return false
	}
	if c.hold > 0 && !c.scan {
		c.hold--
		return false
	}
	if known && one && (c.scan || c.here >= paceProbes || c.rest > 0 && c.here > 1) {
		c.scan = false
		step, rest := c.place(v.quiet, 0)
		if rest < c.rest-1 {
			rest = c.rest - 1 // while it rests long, few small reads meet the copy
		}
		if step != c.step || rest != c.rest {
			if c.hold = paceProbes; rest < c.rest {
				c.hold = 1 // back to more at once: small reads that wait again are heard at once
			}
			c.to(step, rest)
			return false
		}
	}
	if known && (v.wait > v.quiet+room/2 || c.rest > 0 || one && c.step < paceStepFor(1)) {
		return false // as far as it goes
	}
	if v.wanted && c.step < c.most && c.stands == 0 && c.hold == 0 {
		c.base = v.rate
		c.to(c.step+1, 0)
		c.try = true
	}
	return false
}

// compared: how long small reads take beside the copy and without it, as many of
// each and one right after the other. It returns whether the copy gives way.
func (c *paceJudge) compared(beside, still time.Duration) bool {
	room, far := c.room(still)
	more, tried := beside-still, c.try
	c.sat, c.try = paceHold, false
	h := 0.0
	if paceSteps[c.step].reads == 1 {
		h = c.cost(c.step, c.rest, 1)
	}
	if more > 2*far {
		c.hurt(more, h, 0.3) // somebody has begun to work
	} else {
		c.hurt(more, h, 1)
	}
	if more <= room {
		c.bears = still + room // they take as long without it
		return false
	}
	c.bears = still + far
	if h > 0 && more <= 2*far && c.unseen() >= 0 {
		c.bears = still + 2*far
		return false // it goes by what all sizes bring, in some seconds
	}
	step, rest := paceHalf(c.step), 0
	if paceSteps[c.step].reads > 1 {
		if tried && more <= far {
			step = c.step - 1 // where they were not disturbed a moment ago
		}
		for more <= far && step < c.step && c.knows(step) && c.seen[step].gives < c.top/paceFloor {
			step++
		}
	} else {
		if h > 0 {
			if step, rest = c.place(still, more); rest > c.rest+1 && more <= 2*far {
				rest = c.rest + 1 // one comparison may be wrong by as much
			}
		} else if step == c.step && c.rest < len(paceRests)-1 {
			rest = c.rest + 1 // not known what they bring: the next lower place
		}
	}
	if step == c.step && rest == c.rest {
		return false
	}
	switch {
	case tried || c.here <= paceProbes && more > far:
		c.failed() // where it has just come to
	case more <= far:
		c.fails, c.hold = 0, paceProbes
	default:
		c.fails, c.hold = 0, paceHold
	}
	c.scan, c.gave = false, true
	c.to(step, rest)
	return true
}

func (c *paceJudge) to(step, rest int) { c.step, c.rest, c.here = step, rest, 0 }

// learn keeps what a view showed of the disk.
func (c *paceJudge) learn(v paceView, others bool) {
	c.view++
	c.here++
	c.need, c.part = 0, v.part
	if !v.wanted {
		c.need = v.rate * paceGain
	}
	one := paceSteps[c.step].reads == 1
	if v.gives <= 0 || !one && !v.wanted {
		return
	}
	if c.seen == nil {
		c.seen = make([]paceSeen, len(paceSteps))
	}
	s := &c.seen[c.step]
	if c.odd++; !c.knows(c.step) || v.gives >= s.gives/2 && v.gives <= 2*s.gives {
		c.odd = 0
	}
	if n := c.view - c.since; c.odd > 1 && n > paceProbes || c.odd > 0 && n > paceHoldMost/2 {
		// Another part of the disk, or somebody else has come or gone: what is known of
		// the other steps no longer holds. (Without this a copy that had seen every size
		// while the storage was slow for a minute stayed with a small one long after.)
		c.forget(float64(v.holds) * v.part)
	} else if !c.knows(c.step) {
		s.views = 0
	}
	s.views++
	s.last = c.view
	w := 1 / float64(s.views)
	if w < paceBusyShare {
		w = paceBusyShare
	}
	s.gives += (v.gives - s.gives) * w
	s.holds += time.Duration(float64(v.holds-s.holds) * w)
	if v.data && s.views > 1 && s.gives > c.top {
		c.top = s.gives
	}
	if one && others && v.quiet > 0 && v.wait > 0 {
		c.hurt(v.wait-v.quiet, c.cost(c.step, c.rest, 1), 0.9)
	}
}

// forget: what is known of the steps no longer holds. What was found of hurts counts like
// one view in which the copy's reads held the disk for h.
func (c *paceJudge) forget(h float64) {
	for i := range c.seen {
		c.seen[i].views = 0
	}
	c.odd, c.since = 0, c.view
	if h*h < c.held {
		c.harm, c.held = c.harm*h*h/c.held, h*h
	}
}

// hurt keeps what one more view or comparison says of hurts: small reads took more
// longer while the copy's reads held the disk for h (cost). keep: what the ones
// before still count.
func (c *paceJudge) hurt(more time.Duration, h, keep float64) {
	if h <= 0 {
		return
	}
	c.harm, c.held = c.harm*keep+float64(more)*h, c.held*keep+h*h
	c.hurts = math.Max(0, c.harm/c.held)
}

// room is paceRoom for a disk on which most small reads take quiet.
func (c *paceJudge) room(quiet time.Duration) (room, far time.Duration) {
	if c.mean > quiet {
		quiet = c.mean
	}
	return paceRoom(quiet)
}

func (c *paceJudge) knows(step int) bool {
	return c.seen != nil && c.seen[step].views > 0 && c.view-c.seen[step].last <= paceStale
}

// unseen: the next size of a single read that is to be measured, or -1.
func (c *paceJudge) unseen() int {
	for i := 0; i <= paceStepFor(1) && i <= c.most && c.seen != nil; i++ {
		if i != c.step && !c.knows(i) {
			return i
		}
	}
	return -1
}

// brings: what the copy would read in a second at a place.
func (c *paceJudge) brings(step, rest int) float64 {
	b := c.seen[step].gives / (1 + paceRests[rest]) / (1 + c.stands)
	if c.need > 0 && b > c.need {
		return c.need
	}
	return b
}

// gets: what the copy reads in a second at the present place; 0: not known yet.
func (c *paceJudge) gets() float64 {
	if !c.knows(c.step) {
		return 0
	}
	return c.brings(c.step, c.rest)
}

// inMB is a rate for a field of the record.
func inMB(bytes float64) float64 { return trace.Round(bytes/1e6, 1) }

// readsNow is what the copy reads of a disk in a second, for the end of a sentence.
func readsNow(bytes float64) string {
	if bytes < 1e6 {
		return " and reads less than 1 MB/s now"
	}
	return " and reads about " + trace.Num(bytes/1e6, 0) + " MB/s now"
}

// cost: how much longer a small read would take there, in ns, when it waits hurts
// times as long as the copy's reads hold the disk.
func (c *paceJudge) cost(step, rest int, hurts float64) float64 {
	if !c.knows(step) {
		return 0
	}
	part := 1 / (1 + paceRests[rest]) / (1 + c.stands)
	if step == c.step && rest == c.rest && c.part > 0 {
		part = c.part
	}
	return hurts * float64(c.seen[step].holds) * part
}

// keeps: at that step, with the copy standing still for so many times as long as it
// reads, it has its share of the best speed so far.
func (c *paceJudge) keeps(step int, stands float64) bool {
	return !c.knows(step) || c.seen[step].gives/(1+paceRests[c.rest])/(1+stands) >= c.top/paceFloor
}

// place: with one read at a time, the size and the rest that bring the most for
// what they cost others: speed counts in full while small reads wait no longer than
// room, and less and less from there on. quiet: a small read without the copy;
// more: how much longer one was found to take beside it.
func (c *paceJudge) place(quiet, more time.Duration) (step, rest int) {
	room, far := c.room(quiet)
	worth := func(s, r int) float64 {
		x, w := c.cost(s, r, c.hurts), c.brings(s, r)
		if over := x/float64(room) - 1; over > 0 {
			w /= 1 + paceMind*over
		}
		if q := float64(far) / x; q < 1 {
			w *= q * q // half as much is worth more: it rests until they wait less
		}
		return w
	}
	floor, most := c.top/paceFloor, 0.0
	for s := 0; s <= paceStepFor(1); s++ {
		if c.knows(s) && c.brings(s, 0) > most {
			most = c.brings(s, 0)
		}
	}
	if floor > most {
		floor = most
	}
	if more > far {
		floor = 0
	}
	step, rest = c.step, c.rest
	if !c.knows(step) {
		return step, rest
	}
	here := worth(step, rest)
	if c.brings(step, rest) < floor {
		here = 0
	}
	for _, near := range []float64{1, 0.9} { // the best; then, of those about as good, where they wait least
		best := here
		if near < 1 {
			best = worth(step, rest) * near
		}
		least := c.cost(step, rest, 1)
		for s := 0; s <= paceStepFor(1) && s <= c.most; s++ {
			for r := range paceRests {
				if !c.knows(s) || c.brings(s, r) < floor {
					continue
				}
				if w, x := worth(s, r), c.cost(s, r, 1); near == 1 && w > best || near < 1 && w >= best && x < least*0.8 {
					step, rest, least = s, r, x
					if near == 1 {
						best = w
					}
				}
			}
		}
	}
	need := here
	if step == c.step && rest > c.rest && c.cost(step, c.rest, c.hurts) <= float64(far) {
		need *= 1.25 // to rest longer takes as much from the copy as it gives them
	}
	if worth(step, rest) < need {
		return c.step, c.rest
	}
	return step, rest
}

// failed: a step was taken back; the next try waits, longer each time.
func (c *paceJudge) failed() {
	c.hold = paceHold << uint(c.fails)
	if c.hold >= paceHoldMost {
		c.hold = paceHoldMost
	} else {
		c.fails++
	}
}

// PaceConfig says what a pace is for.
type PaceConfig struct {
	Disk  SharedDisk
	Size  int64
	Start int // reads at once to begin with; 0: a single small one
	Most  int // and at the most; 0: 16
	// Yield: the machine's own programs come first. Off: only the gain counts
	// (a final copy, which they wait for; a machine that runs nothing else).
	Yield bool
	// Watched: somebody else looks at what the machine's writes feel, for all of its disks
	// together, and says so (heeds).
	Watched bool
	// Through: a platform hands the disk out (SharedStorage; Disk is nil then).
	Through bool
	// Full: the copy gives way to nobody, so not to those either who use that
	// storage as well (Through; SetFull).
	Full bool
	// Say, when set, gets what belongs into the record; first: the copy
	// steps back for the machine's programs for the first time.
	Say func(first bool, msg string, f map[string]interface{})
}

// ReadPace gives out the turns to read one disk during one pass. Its methods
// may be called on a nil *ReadPace, which holds nothing back.
type ReadPace struct {
	o  PaceConfig
	tm paceTimes

	stands sync.Mutex // the copy is made to stand still by one at a time (whileStill, standStill); taken before mu

	mu      sync.Mutex
	yield   bool // as it is to be (SetYield)
	c       paceJudge
	line    []paceTurn // who waits for a turn
	running int
	still   *sync.Cond // the copy's reads have ended (look)
	held    bool       // a look: nobody begins
	over    bool       // no turns any more: whoever comes goes
	from    time.Time  // nobody begins before: the rest after a read
	own     int64      // bytes read by the copy

	// Since the last judgement.
	since     time.Time
	seen      time.Time     // up to where wantedFor counts
	wantedFor time.Duration // somebody waited for a turn
	readFor   time.Duration // a read of the copy was under way ...
	readFrom  time.Time     // ... the present stretch since then
	sum       float64       // seconds that its reads took
	squares   float64       // and the same squared
	bytes     int64
	reads     int
	datasWas  int64
	waits     []time.Duration

	load       paceLoad  // the others' share of the disk's counters, now
	last       paceLoad  // and at the last judgement
	busy       float64   // the average load of the machine's programs; 1: at work
	othersTill time.Time // they count as at work until then
	known      bool      // the load was judged at least once
	looks      []paceLook
	nextLook   time.Time
	lookAgain  time.Time     // and not before that, whatever happens
	gap        time.Duration // between the last look and the next

	// The machine's writes (writepace.go).
	g        writeGuard
	marks    []paceLoad    // counted at the last judgements, since the pace was last changed or the copy stood still for a look
	wrote    time.Time     // somebody did, as far as is known
	usual    time.Duration // how long a write took when the copy last stood still
	slow     bool          // in the last view the writes took much longer than that, or none was done
	holds    bool          // the last look said that the copy holds them up ...
	doubt    bool          // ... or that it may (paceHeldTwice)
	burst    time.Time     // the stretch of reading began; zero: none has
	ended    time.Time     // the last read of the copy
	cycle    time.Duration // the last stretch with the break after it
	stood    time.Duration // since the last judgement the copy stood still for looks
	heldMost float64       // the most that they were held up (heldUp)
	saidHeld bool
	saidSlow bool

	data  []int64 // some places that hold data (see at)
	datas int64   // how many were offered

	// For whoever finds how many disks are read at once (sidepace.go).
	aside   bool              // the copy does not read this disk for now
	among   int               // so many are read, with this one; 0: nobody has said
	found   map[int]paceFound // what was found with another number of them
	gaveWay int               // so often it stepped back for the machine's programs
	probed  []time.Duration   // the small reads since it was asked last
	ask     bool              // others are wanted, without the copy's reads ...
	stills  []time.Duration   // ... which are these

	most    int           // the most reads at once so far
	yielded time.Duration // how long the copy held back for the others
	views   int           // judgements so far
	told    time.Time     // the last line for the record
	stepped bool          // it was said that the copy gives way

	quit, done chan struct{}
}

// paceFound is what a pace has found out (Among).
type paceFound struct {
	c     paceJudge
	g     writeGuard
	looks []paceLook
}

// paceTurn is a read that waits for its turn, and is told how much it may ask.
type paceTurn struct {
	off  int64
	free chan int
}

// paceLoad is what the system has counted on the disk and the copy did not ask
// for.
type paceLoad struct {
	ok      bool
	bytes   int64 // read
	writes  uint64
	timed   bool // the rest is known, too
	at      time.Time
	writeMS uint32 // DiskLoad.WriteMS
	waiting int    // writes that are not finished
}

type paceLook struct {
	at    time.Time
	quiet time.Duration
	all   []time.Duration
	fair  bool // for a comparison: such a look comes when the disk is slow, and is no measure of the quiet one
}

// NewReadPace starts a pace. Close must be called.
func NewReadPace(o PaceConfig) *ReadPace {
	p := newReadPace(o)
	ownthread.Go(p.run) // its small reads stand in line as the machine's programs do
	return p
}

func newReadPace(o PaceConfig) *ReadPace {
	if o.Most <= 0 {
		o.Most = paceSteps[len(paceSteps)-1].reads
	}
	p := &ReadPace{o: o, yield: o.Yield, tm: paceEvery, quit: make(chan struct{}), done: make(chan struct{})}
	p.still = sync.NewCond(&p.mu)
	p.c = paceJudge{yield: o.Yield, others: o.Yield, most: paceStepFor(o.Most), step: paceStepFor(o.Start)}
	if p.c.step > p.c.most {
		p.c.step = p.c.most
	}
	if o.Through {
		p.c.least = paceStepFor(1) // smaller reads would only be more of them
		if p.c.step < p.c.least {
			p.c.step = p.c.least
		}
	}
	p.most = paceSteps[p.c.step].reads
	now := time.Now()
	p.since, p.seen = now, now
	p.g = writeGuard{keep: p.tm.keepLevel, since: now}
	p.gap = p.tm.first / 2
	p.held = o.Yield                       // the first look comes before the first read
	p.othersTill = now.Add(5 * p.tm.judge) // taken to be at work until the load was seen for a while
	return p
}

// Begin waits for the turn to read at off and returns how many bytes that one
// read may ask for. Every Begin is followed by one End. The lowest place goes
// first: a disk that turns is read in one direction, and storage that reads
// ahead sees that it may.
func (p *ReadPace) Begin(off int64) int {
	if p == nil {
		return math.MaxInt32
	}
	t := paceTurn{off, make(chan int, 1)}
	p.mu.Lock()
	p.count()
	p.line = append(p.line, t)
	p.give()
	p.mu.Unlock()
	return <-t.free
}

// End gives the turn back: n bytes were read in took.
func (p *ReadPace) End(n int, took time.Duration) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running--
	p.own += int64(n)
	p.bytes += int64(n)
	p.reads++
	p.sum += took.Seconds()
	p.squares += took.Seconds() * took.Seconds()
	p.ended = time.Now()
	if p.running == 0 {
		p.readFor += p.ended.Sub(p.readFrom)
	}
	if r := paceRests[p.c.rest]; r > 0 && !p.over {
		rest := time.Duration(r * float64(took))
		if rest > paceRestMost {
			rest = paceRestMost
		}
		p.rest(p.ended.Add(rest))
	}
	if p.running == 0 {
		p.still.Broadcast()
	}
	p.give()
}

// give hands out the turns that are free (p.mu held).
func (p *ReadPace) give() {
	for len(p.line) > 0 && (p.over || p.may(time.Now())) {
		p.count()
		low := 0
		for i, t := range p.line {
			if t.off < p.line[low].off {
				low = i
			}
		}
		p.line[low].free <- paceSteps[p.c.step].bytes
		p.line = append(p.line[:low], p.line[low+1:]...)
		if p.running == 0 {
			p.readFrom = time.Now()
		}
		p.running++
	}
}

// Holds says that the block at off holds data: small reads go to such places,
// because storage that hands out space on demand answers for the rest without
// asking a disk.
func (p *ReadPace) Holds(off int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// An even choice of all that were offered.
	p.datas++
	if len(p.data) < 256 {
		p.data = append(p.data, off)
	} else if i := rand.Int63n(p.datas); i < int64(len(p.data)) {
		p.data[i] = off
	}
}

// through: Took is asked for.
func (p *ReadPace) through() bool { return p != nil && p.o.Through }

// Took says how long the storage took for one read that brought data. (Through
// only. What holds nothing is answered at once and says nothing about it.)
func (p *ReadPace) Took(d time.Duration) {
	p.mu.Lock()
	p.waits = append(p.waits, d)
	p.mu.Unlock()
}

// Workers: how many workers the copy can use now: enough to keep the disk
// busy while others hash, compress and send. 0: no word on it.
func (p *ReadPace) Workers() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return paceSteps[p.c.step].reads + paceSpare
}

// Release ends the holding back at once: the pass is over, or it failed.
func (p *ReadPace) Release() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.over = true
	p.still.Broadcast()
	p.give()
	p.mu.Unlock()
}

// Close is Release, and returns when the disk is no longer asked anything.
func (p *ReadPace) Close() {
	if p == nil {
		return
	}
	p.Release()
	select {
	case <-p.quit:
	default:
		close(p.quit)
	}
	<-p.done
}

// PaceStats is what a pace did, for the record and for the next copy.
type PaceStats struct {
	AtOnce  int           // reads at once at the end
	Bytes   int           // of each of them
	Most    int           // reads at once at the most
	Yielded time.Duration // how long the copy held back for the machine's own programs
	Views   int           // how often it was judged; 0: too short a copy to say anything
	HeldUp  float64       // how much the copy held up the machine's writes, at the most (heldUp); 0: not at all
	Share   float64       // of the time that was the copy's at the end
}

func (p *ReadPace) Stats() PaceStats {
	if p == nil {
		return PaceStats{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return PaceStats{AtOnce: paceSteps[p.c.step].reads, Bytes: paceSteps[p.c.step].bytes, Most: p.most, Yielded: p.yielded, Views: p.views,
		HeldUp: p.heldMost, Share: 1 / (1 + paceBreaks[p.g.level]) / (1 + paceRests[p.c.rest])}
}

// count adds the time since the last call when somebody waited for a turn
// (p.mu held).
func (p *ReadPace) count() {
	now := time.Now()
	if len(p.line) > 0 && now.After(p.seen) {
		p.wantedFor += now.Sub(p.seen)
	}
	p.seen = now
}

func (p *ReadPace) run() {
	defer close(p.done)
	if p.o.Yield {
		p.look()
		p.mu.Lock()
		p.last = p.load // what is counted from here on
		p.mu.Unlock()
	}
	for {
		p.turnTo()
		ask := p.tm.ask
		if p.asks() && !p.standing() { // otherwise it would not be beside the copy
			if took, ok := p.small(); ok {
				p.mu.Lock()
				p.waits = append(p.waits, took)
				if len(p.probed) < 100 { // nobody asks when there is only this disk
					p.probed = append(p.probed, took)
				}
				p.mu.Unlock()
				// The small reads take 3 % of the disk's time at the most.
				if ask < 32*took {
					ask = 32 * took
				}
				if ask > p.tm.askMax {
					ask = p.tm.askMax
				}
			}
		}
		if p.due(time.Now()) {
			p.readLoad()
			say, ask := p.judge(time.Now())
			if ask {
				say = p.fair()
			}
			if say != nil {
				say()
			}
		}
		select {
		case <-p.quit:
			return
		case <-time.After(ask):
		}
		if p.asks() && p.looksNow() {
			p.look()
		}
	}
}

func (p *ReadPace) looksNow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !time.Now().Before(p.nextLook)
}

// asks: the machine's own programs come first and are at work, as far as is
// known.
func (p *ReadPace) asks() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.o.Yield && !p.over && !p.aside && (!p.known || time.Now().Before(p.othersTill))
}

// breaks: how long a stretch of reading takes with the break after it, while the copy takes
// breaks for the machine's writes; otherwise 0.
func (p *ReadPace) breaks() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.g.level == 0 {
		return 0
	}
	return p.cycle
}

// standing: the copy is made to stand still.
func (p *ReadPace) standing() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held && !p.over
}

// goes: there is a pace, and its pass is not over.
func (p *ReadPace) goes() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.over
}

// SetYield: from now on the machine's own programs come first, or only the gain counts
// (PaceConfig.Yield; for a SharedDisk).
func (p *ReadPace) SetYield(yes bool) {
	p.mu.Lock()
	p.yield = yes
	p.mu.Unlock()
}

// SetFull: from now on the copy gives way to nobody, or it does so again
// (PaceConfig.Full; for a SharedStorage).
func (p *ReadPace) SetFull(yes bool) {
	p.mu.Lock()
	p.o.Full = yes
	p.mu.Unlock()
}

// turnTo does what SetYield asked for. What is known of the disk stays; whether anybody
// else is there is looked at as when a pace begins.
func (p *ReadPace) turnTo() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.o.Yield == p.yield {
		return
	}
	now := time.Now()
	p.o.Yield, p.c.yield, p.c.others = p.yield, p.yield, p.yield
	p.c.rest, p.c.try, p.c.scan, p.c.gave, p.c.stands, p.c.hold, p.c.fails = 0, false, false, false, 0, 0, 0
	p.g = writeGuard{keep: p.tm.keepLevel, since: now}
	p.holds, p.doubt = false, false
	p.found = nil // with another number of disks it was found in the other manner
	p.from, p.burst = now, time.Time{}
	p.known, p.busy, p.othersTill = false, 0, now.Add(5*p.tm.judge)
	p.last, p.nextLook, p.lookAgain, p.gap = paceLoad{}, now, now, p.tm.first/2
	p.anew(now)
	p.marks = p.marks[:0]
	p.give()
}

// Aside says that the copy does not read this disk for now, or that it goes on.
func (p *ReadPace) Aside(yes bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.aside = yes; !yes {
		p.anew(time.Now()) // what was counted while it stood still says nothing
		p.marks = p.marks[:0]
	}
}

// Among: so many disks are read at once from now on. What was found holds for one number
// of them: beside another disk of the same storage this one brings less with every size,
// and small reads take longer. When it was read alone again after a trial it stayed for
// minutes with what had seemed best meanwhile, at half its speed.
func (p *ReadPace) Among(n int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	was := p.among
	if p.among = n; was == n || was == 0 {
		return
	}
	if p.found == nil {
		p.found = map[int]paceFound{}
	}
	now := paceFound{c: p.c, g: p.g, looks: append([]paceLook(nil), p.looks...)}
	now.c.seen = append([]paceSeen(nil), p.c.seen...)
	p.found[was] = now
	if f, ok := p.found[n]; ok {
		p.c, p.g, p.looks = f.c, f.g, f.looks
		delete(p.found, n)
	} else {
		p.c.forget(0)
		p.c.here = 0
	}
	at := time.Now()
	if p.doubt, p.holds = false, false; n > 1 {
		// The copy goes back to one of them when it holds the writes up (sidepace.go).
		p.g, p.c.stands = writeGuard{keep: p.tm.keepLevel, since: at}, 0
	} else if p.gap = p.tm.first; p.nextLook.After(at.Add(p.gap)) {
		if p.nextLook = at.Add(p.gap); p.nextLook.Before(p.lookAgain) {
			p.nextLook = p.lookAgain
		}
	}
	p.anew(at)
	p.marks = p.marks[:0]
	p.give()
}

// tell says how this disk is read. ask: small reads are wanted from now on that are made
// while the copy stands still on it.
func (p *ReadPace) tell(now time.Time, d *sideCount, ask bool) {
	if p == nil {
		d.steady = true
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	d.steady = !p.c.try && !p.c.scan && (p.c.hold > 0 || p.c.here >= 3)
	d.gave, d.small, d.still, d.quiet = p.gaveWay, p.probed, p.stills, p.quiet(now)
	d.gives = p.g.level > 0 || p.g.trial || p.doubt || p.holds // which can be without breaks, for its quarter of the speed
	p.ask, p.probed, p.stills = ask, nil, nil
}

// small: one small read. ok is false when the disk did not answer it.
func (p *ReadPace) small() (took time.Duration, ok bool) {
	took, err := p.o.Disk.ProbeRead(p.at())
	if err == nil {
		p.mu.Lock()
		p.own += ProbeBytes
		p.mu.Unlock()
	}
	return took, err == nil
}

// fair compares small reads beside the copy with as many while it stands still, a
// moment before (paceJudge.compared).
func (p *ReadPace) fair() (say func()) {
	var still, beside []time.Duration
	at := time.Now()
	p.mu.Lock()
	among := p.among
	p.mu.Unlock()
	p.whileStill(func(on func() bool) {
		for i := 0; i < paceFair && on(); i++ {
			if took, ok := p.small(); ok && on() {
				still = append(still, took)
			}
		}
	})
	for i := 0; i < paceFair && len(still) > 0; i++ {
		// Not one right after the other: each would meet the copy's reads at the
		// same moment of theirs.
		for wait := true; wait; wait = p.standing() {
			select {
			case <-p.quit:
				return nil
			case <-time.After(1 + time.Duration(rand.Int63n(int64(p.tm.ask)/2))):
			}
		}
		if took, ok := p.small(); ok {
			beside = append(beside, took)
		}
	}
	if len(beside) == 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.among != among {
		return nil // half of them met other reads of the copy than the rest
	}
	was, rest, b, q := p.c.step, p.c.rest, usualOf(beside), usualOf(still)
	p.looks = append(p.looks, paceLook{at: at, quiet: q, all: still, fair: true})
	if p.over || !p.c.compared(b, q) {
		return nil
	}
	p.gaveWay++
	return p.changed(time.Now(), was, rest, b, q, true)
}

// at picks the place of a small read: in a block that holds data once some
// are known.
func (p *ReadPace) at() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	from, span := int64(0), p.o.Size
	if len(p.data) >= 8 {
		from, span = p.data[rand.Intn(len(p.data))], int64(DefaultBlockSize)
		if from+span > p.o.Size {
			span = p.o.Size - from
		}
	}
	if span < 2*ProbeBytes {
		return from
	}
	return from + rand.Int63n(span/ProbeBytes)*ProbeBytes
}

// whileStill calls f while no read of the copy is under way and none begins, or
// not at all when the pass is over. still says, inside f, whether that is so
// yet: nothing holds the copy longer than tm.hold.
func (p *ReadPace) whileStill(f func(still func() bool)) {
	p.stands.Lock()
	defer p.stands.Unlock()
	p.stand(f)
}

// stand is whileStill for who has p.stands.
func (p *ReadPace) stand(f func(still func() bool)) {
	p.mu.Lock()
	p.held = true
	letGo := time.AfterFunc(p.tm.hold, func() {
		p.mu.Lock()
		p.held = false
		p.still.Broadcast()
		p.give()
		p.mu.Unlock()
	})
	for p.held && !p.over && p.running > 0 {
		p.still.Wait()
	}
	ok := p.held && !p.over
	p.count()
	began := p.seen
	p.mu.Unlock()
	if ok {
		f(func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.held && !p.over
		})
	}
	letGo.Stop()
	p.mu.Lock()
	// The time does not count for how fast the copy reads.
	p.seen = time.Now()
	p.stood += p.seen.Sub(began)
	p.held = false
	p.give()
	p.mu.Unlock()
}

// look asks how long a small read takes while the copy does not read, and what the
// machine's writes do then (unless they are looked at for all of its disks together).
func (p *ReadPace) look() {
	at := time.Now()
	var on, off paceFlow
	var end paceLoad
	p.whileStill(func(still func() bool) {
		var w []time.Duration
		for i := 0; i < paceProbes; i++ {
			took, ok := p.small()
			if !still() {
				break // the copy reads again: not a quiet one
			}
			if ok {
				w = append(w, took)
			}
		}
		p.load = p.loadNow()
		if len(w) > 0 {
			p.mu.Lock()
			p.looks = append(p.looks, paceLook{at: at, quiet: usualOf(w), all: w})
			p.mu.Unlock()
		}
		if !p.o.Watched {
			on = p.beside(p.load)
			off, end = p.watch(p.load, on, still)
		}
	})
	p.compare(at, on, off, end)
}

// readLoad reads the system's counters. The copy's own reads are taken off,
// which is exact only while none of them is under way: a part of one may be
// counted already, and on an idle machine that looked like somebody else. The
// wait costs the copy less than the time of one read. The small reads that are made without
// the copy's while another disk is on trial (sidepace.go) take that moment as well.
func (p *ReadPace) readLoad() {
	if !p.o.Yield {
		return
	}
	p.load = paceLoad{}
	p.whileStill(func(still func() bool) {
		p.load = p.loadNow()
		p.mu.Lock()
		ask := p.ask && len(p.stills) < 100 // otherwise nobody takes them any more
		p.mu.Unlock()
		for i := 0; i < paceProbes && ask && p.asks(); i++ {
			took, ok := p.small()
			if !still() {
				return // the copy reads again
			}
			if ok {
				p.mu.Lock()
				p.stills = append(p.stills, took)
				p.mu.Unlock()
			}
		}
	})
}

func (p *ReadPace) loadNow() paceLoad {
	l, ok := p.o.Disk.DiskLoad()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !ok || !p.held || p.over {
		return paceLoad{}
	}
	return paceLoad{ok: true, bytes: int64(l.ReadBytes) - p.own, writes: l.Writes,
		timed: l.Timed, at: time.Now(), writeMS: l.WriteMS, waiting: l.Waiting}
}

// middle returns w in order, and how many of them do not belong to the middle half at each
// end.
func middle(w []time.Duration) (s []time.Duration, cut int) {
	s = append([]time.Duration(nil), w...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	if cut = (len(s) + 3) / 4; 2*cut >= len(s) {
		cut = (len(s) - 1) / 2
	}
	return s, cut
}

// usualOf: the mean of the middle half. Of the answers of storage that other
// machines use too, one in ten takes twenty times as long as the rest, copy or no
// copy: a plain mean of a few says how many of those were among them.
func usualOf(w []time.Duration) time.Duration {
	if len(w) == 0 {
		return 0
	}
	s, cut := middle(w)
	s = s[cut : len(s)-cut]
	var sum time.Duration
	for _, d := range s {
		sum += d
	}
	return sum / time.Duration(len(s))
}

// errorOf: usualOf(w) is off by about so much (its standard error, in ns), going by how far
// apart they are. A few of them do not say.
func errorOf(w []time.Duration) float64 {
	if len(w) < 2*paceProbes {
		return math.Inf(1)
	}
	s, cut := middle(w)
	n, sum, squares := float64(len(s)), 0.0, 0.0
	for i := range s {
		k := i // one beyond the middle half counts like the last one in it, however long it took
		if k < cut {
			k = cut
		}
		if k > len(s)-1-cut {
			k = len(s) - 1 - cut
		}
		d := float64(s[k])
		sum, squares = sum+d, squares+d*d
	}
	return math.Sqrt(math.Max(0, squares-sum*sum/n)) / (n - 2*float64(cut))
}

// quiet: how long a small read takes without the copy, from the looks of the
// last minutes. A low one of them counts, not the last one: when the disk gets
// busier the copy steps back first, and takes the busier disk for the usual
// one only when it stays that way. (Several copies that read one storage at
// once would otherwise each take the others' reads for the quiet state, and
// all go up.) Not the very lowest, which may be luck. p.mu held.
func (p *ReadPace) quiet(now time.Time) time.Duration {
	n := 0
	var q []time.Duration
	for _, l := range p.looks {
		if now.Sub(l.at) <= p.tm.keep {
			p.looks[n] = l
			n++
			if !l.fair {
				q = append(q, l.quiet)
			}
		}
	}
	if p.looks = p.looks[:n]; len(q) == 0 {
		return 0
	}
	sort.Slice(q, func(i, j int) bool { return q[i] < q[j] })
	return q[len(q)/4]
}

// mean: how long a small read takes without the copy on the average of all looks,
// without the longest one of all (p.mu held).
func (p *ReadPace) mean() time.Duration {
	var sum, most time.Duration
	n := 0
	for _, l := range p.looks {
		for _, d := range l.all {
			if sum, n = sum+d, n+1; d > most {
				most = d
			}
		}
	}
	if n < 2 {
		return 0
	}
	return (sum - most) / time.Duration(n-1)
}

// due: enough was seen since the last judgement.
func (p *ReadPace) due(now time.Time) bool {
	asks := p.asks()
	p.mu.Lock()
	defer p.mu.Unlock()
	took := now.Sub(p.since)
	return took >= p.tm.judge && (took >= 5*p.tm.judge || (p.reads >= 2*paceSteps[p.c.step].reads && (!asks || len(p.waits) >= paceProbes)))
}

// judge decides what is asked of the disk from now on. It returns what is to be
// said of it, or nil; ask: small reads take too long, and fair is to find out why.
func (p *ReadPace) judge(now time.Time) (say func(), ask bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.count()
	if p.running > 0 {
		at := time.Now()
		p.readFor += at.Sub(p.readFrom)
		p.readFrom = at
	}
	took := now.Sub(p.since)
	secs, reading := took.Seconds(), took-p.stood
	if reading <= 0 {
		reading = took
	}
	v := paceView{rate: float64(p.bytes) / reading.Seconds(), wanted: p.wantedFor*10 >= reading*7, others: true, quiet: p.quiet(now), mean: p.mean()}
	if p.readFor > 0 && p.sum > 0 {
		v.gives, v.part = float64(p.bytes)/p.readFor.Seconds(), p.readFor.Seconds()/reading.Seconds()
		v.holds = time.Duration(p.squares / p.sum / 2 * 1e9)
		v.data = 2*(p.datas-p.datasWas)*int64(DefaultBlockSize) >= p.bytes
	}
	if len(p.waits) > 0 {
		v.wait = usualOf(p.waits)
		if p.o.Through {
			v.late = !p.o.Full && v.quiet > 0 && float64(v.wait) > paceLate*float64(v.quiet) && v.wait > v.quiet+paceLateMin
			p.looks = append(p.looks, paceLook{at: now, quiet: v.wait})
		}
	}
	// Some drivers count nothing on some kernels: then not even the copy's own
	// reads are in the count.
	if p.known = p.load.ok && p.last.ok && p.load.bytes > p.last.bytes-int64(DefaultBlockSize) && p.load.writes >= p.last.writes; p.known {
		b := float64(p.load.writes-p.last.writes) / secs / paceBusyWrites
		if r := float64(p.load.bytes - p.last.bytes); r > 0 {
			b += r / secs / paceBusyBytes
		}
		if p.load.waiting > 0 {
			b += 2 // where writes stand still, few or none are done
		}
		p.busy += (b - p.busy) * paceBusyShare
		if p.busy >= 1 {
			p.othersTill = now.Add(p.tm.others)
		}
		v.others = now.Before(p.othersTill)
	}
	nobody := !v.others
	if f := paceFlowOf(p.last, p.load); f.secs > 0 {
		if f.writes > 0 || f.waiting {
			p.wrote = now
		}
		nobody = nobody || now.Sub(p.wrote) > p.tm.others // who is at work only reads, and no look asks for writes any more (watch)
		// Writes that take much longer all of a sudden: a look at once.
		slow := f.waiting && (f.writes == 0 || f.took > 4*atLeast(p.usual, paceWriteRoom))
		if slow && !p.slow {
			p.nextLook, p.gap = p.lookAgain, p.tm.first/2
		}
		p.slow = slow
		if p.marks = append(p.marks, p.load); len(p.marks) > 4 {
			p.marks = append(p.marks[:0], p.marks[1:]...)
		}
	}
	if nobody && !p.o.Watched {
		p.noWrites()
	}
	p.last = p.load
	idle := p.reads == 0
	p.anew(now)
	if idle {
		return nil, false // nothing was read: nothing to say about reading
	}
	was, rest := p.c.step, p.c.rest
	ask = p.c.judge(v)
	p.views++
	if p.c.gave || p.g.level > 0 {
		p.yielded += took
	}
	if p.c.step == was && p.c.rest == rest {
		return nil, ask
	}
	return p.changed(now, was, rest, v.wait, v.quiet, false), false
}

// anew begins to count for the next judgement (p.mu held).
func (p *ReadPace) anew(now time.Time) {
	p.since, p.wantedFor, p.readFor, p.sum, p.squares = now, 0, 0, 0, 0
	p.bytes, p.reads, p.datasWas, p.waits, p.stood = 0, 0, p.datas, p.waits[:0], 0
}

// changed: the copy reads at another pace from now on (p.mu held). It returns what
// is to be said of it, or nil. wait, quiet: a small read beside it, and without it;
// compared: one right after the other, and the copy gives way because of them.
func (p *ReadPace) changed(now time.Time, was, rest int, wait, quiet time.Duration, compared bool) (say func()) {
	at := paceSteps[p.c.step]
	if at.reads > p.most {
		p.most = at.reads
	}
	if p.marks = p.marks[:0]; p.load.timed {
		p.marks = append(p.marks, p.load)
	}
	p.give()
	first := compared && !p.stepped
	if p.o.Say == nil || (!first && now.Sub(p.told) < paceTellEvery) {
		return nil
	}
	p.stepped, p.told = p.stepped || first, now
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	gets := p.c.gets()
	f := map[string]interface{}{"reads_at_once": at.reads, "read_kb": at.bytes >> 10, "rest": paceRests[p.c.rest], "mb_per_s": inMB(gets), "best_mb_per_s": inMB(p.c.top)}
	if p.o.Yield {
		f["quiet_ms"], f["wait_ms"], f["others"] = ms(quiet), ms(wait), p.c.others
	} else if p.o.Through {
		f["usual_ms"], f["read_ms"] = ms(quiet), ms(wait)
	}
	msg := fmt.Sprintf("%d read(s) of %d KiB at once", at.reads, at.bytes>>10)
	if r := paceRests[p.c.rest]; r > 0 {
		msg += fmt.Sprintf(", with a rest of %g times the read after each", r)
	}
	if first {
		msg = fmt.Sprintf("this machine's own programs wait longer for the disk because of the copy (a small read takes %.1f ms beside it, %.1f right before without it): the copy gives way", ms(wait), ms(quiet))
		if gets > 0 {
			msg += readsNow(gets)
			if p.c.top > gets {
				msg += ", " + trace.Num(p.c.top/1e6, 0) + " at the best so far"
			}
		}
		msg += ". It takes more again as soon as they wait less. Set to full speed (Times and speed) it does not give way"
	}
	return func() { p.o.Say(first, msg, f) }
}
