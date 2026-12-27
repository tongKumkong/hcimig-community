package transfer

// How many disks are read at once is found while they are copied.
//
// Whether a second disk beside the first brings more depends on where the limit is,
// and nobody says so. SCP holds each disk to a rate of its own (800 Mbit/s, unless it
// was set otherwise): four at once come four times as fast. So do disks on storage of
// their own, as long as the network carries it. Where one disk fills the line, a second
// one changes nothing. Where both lie on the same spinning disks, the heads go to and
// fro between them, and the two together are slower than one.
//
// So a copy begins with one disk and takes in one more on trial. It is measured with
// that disk, without it, and with it once more: one comparison may be wrong, because
// somebody else came to the storage or left it just then. The disk stays when clearly
// more came with it both times and nobody pays for it:
//
//   - the storage that a platform hands disks out from has more to give: the disks that
//     were read before get about as much as without it. (Where they do not, the storage
//     is near its limit, and the other machines on it are slower too.)
//   - the programs of a machine at work do not wait noticeably longer for their own small
//     reads on the disks that were read before, and their writes come about as fast as
//     beside one disk, on every disk of the machine.
//
// Otherwise it stands still again, where it is, and the next try comes later, and later
// still after each one that failed. What stays is tested the same way from time to
// time, and soon when the copy gets much slower or steps back for the machine's
// programs. It goes when it did not pay either time.
//
// What the copy of a disk costs the small reads there is found and bounded by the pace of
// that disk (paceRoom). It is more at one moment than at another, often by more than a
// second disk of the same storage adds. Beside it, a disk on storage of its own looks guilty
// every other time. So those small reads are compared that are made while the copy stands
// still on their disk and reads the others: what they take longer then comes from the others.
//
// Several disks may cost the writes no more than one of them does. No other is tried while the
// copy gives way to them already. A disk that is taken in does not stay before a look has
// shown that they are not held up (sidewrite.go). As soon as one shows that they are, it goes
// back, or all but one do, and no other is tried for long.

import (
	"math"
	"time"
)

// sideTimes: how much time the parts of that get (a variable for the tests).
type sideTimes struct {
	tick     time.Duration // from one look to the next
	settle   time.Duration // after a change nothing is measured for so long ...
	steady   time.Duration // ... and nothing is held against a disk for so long, or until the number of reads at once is found
	begin    time.Duration // a disk that was taken in gives something by then
	window   time.Duration // one measurement, at the least ...
	most     time.Duration // ... and at the most, where little is read
	bytes    int64         // that one measurement needs before that
	worth    time.Duration // another disk is tried when the copy still takes so long
	hold     time.Duration // after a try that failed; twice as long after each one more ...
	holdMost time.Duration // ... and at the most
	test     time.Duration // what stays is tested after so long, then after twice as long ...
	testMost time.Duration // ... and at the most
	other    time.Duration // something else on trial is waited for so long (sender.tune)
	held     time.Duration // no other disk is tried for so long when the copy held up the machine's writes; twice as long each time after that, up to holdMost
	even     time.Duration // disks change places when one that waits takes so much longer than one that is read
}

var sideEvery = sideTimes{tick: 250 * time.Millisecond, settle: time.Second, steady: 15 * time.Second, begin: 2 * time.Minute,
	window: 3 * time.Second, most: 15 * time.Second, bytes: 64 << 20, worth: 2 * time.Minute,
	hold: time.Minute, holdMost: 30 * time.Minute, test: 30 * time.Second, testMost: 15 * time.Minute, other: 20 * time.Second, held: 10 * time.Minute, even: 5 * time.Minute}

const (
	sideWorse = 0.8     // with less than this part of what came without it, a disk goes back at once
	sideFall  = 0.7     // with less than this part of what came before, what stays is tested
	sideShare = 2.0 / 3 // what the disks read before keep at least of their speed (SharedStorage)
	sidePart  = 4       // small reads there may take longer by one part in so many of paceRoom because of one disk more
	sideCost  = 50      // tries that fail cost one part in so many of the time
)

// sideView is what a copy sees of its disks at one moment.
type sideView struct {
	now   time.Time
	most  int         // so many could be read at once: there are no more, or no more are allowed
	disks []sideCount // those that are read now
	still bool        // nothing is done for the others any more
	left  float64     // bytes to read, of all disks
	busy  bool        // something else is on trial (sender.tune)
	next  func() bool // another disk can be read right away; asked when one is to be tried

	loads []paceLoad // what the system has counted on each disk of the machine, by number; nil: it does not, or nobody is to be spared
	look  *sideLook  // a look at the writes that has ended since the last view
	// heed lets the pace of the one disk that is read heed such a look; nil: nobody has
	// written for a while. again: the next one is to come soon.
	heed func(l *sideLook) (again bool)
}

// sideCount is what was counted of one disk that is read.
type sideCount struct {
	disk   int
	read   int64           // bytes so far
	steady bool            // how many reads at once it takes was found (ReadPace.steady)
	gave   int             // so often the copy stepped back there for the machine's programs
	gives  bool            // it gives way to their writes there, or may have to
	small  []time.Duration // how long small reads took there since the last look
	still  []time.Duration // and others, made while the copy stood still on this disk (sideJudge.asks)
	quiet  time.Duration   // and how long they take without the copy of this disk; 0: not known
}

// gives: the copy gives way to the machine's writes already.
func (v *sideView) gives() bool {
	for _, d := range v.disks {
		if d.gives {
			return true
		}
	}
	return false
}

func (v *sideView) disk(n int) *sideCount {
	for i := range v.disks {
		if v.disks[i].disk == n {
			return &v.disks[i]
		}
	}
	return nil
}

// sideSeen is what one measurement showed.
type sideSeen struct {
	secs, bytes float64
	each        map[int]float64         // bytes, by disk
	small       map[int][]time.Duration // sideCount.small
	still       map[int][]time.Duration // sideCount.still
	from, to    []paceLoad              // sideView.loads at the beginning and at the end
}

func (s *sideSeen) rate() float64 {
	if s.secs <= 0 {
		return 0
	}
	return s.bytes / s.secs
}

// add counts what came from one look to the next.
func (s *sideSeen) add(was, v *sideView) {
	if s.each == nil {
		s.each, s.from = map[int]float64{}, was.loads
		s.small, s.still = map[int][]time.Duration{}, map[int][]time.Duration{}
	}
	s.to = v.loads
	s.secs += v.now.Sub(was.now).Seconds()
	for _, d := range v.disks {
		from := was.disk(d.disk)
		if from == nil {
			continue
		}
		n := float64(d.read - from.read)
		s.bytes += n
		s.each[d.disk] += n
		s.small[d.disk] = append(s.small[d.disk], d.small...)
		s.still[d.disk] = append(s.still[d.disk], d.still...)
	}
}

// writes: what became of the writes to that disk of the machine.
func (s *sideSeen) writes(disk int) paceFlow {
	if disk >= len(s.from) || disk >= len(s.to) {
		return paceFlow{}
	}
	return paceFlowOf(s.from[disk], s.to[disk])
}

const (
	sideRests = iota // nothing is on trial
	sideMore         // one disk more is read
	sideLess         // it stands still again
	sideAgain        // and is read again
)

// sideNote is what came of a trial, for the record.
type sideNote struct {
	places        int // that stay
	kept          bool
	try           bool    // of one disk more; false: of what had stayed
	with, without float64 // bytes a second
	why           sidePayer
	look          *sideLook     // the writes were held up ...
	hold          time.Duration // ... and no other disk is tried for so long
}

// sidePayer is who would pay for one disk more.
type sidePayer struct {
	who           string        // storage, or the programs' reads or writes; "": nobody, the disk brought too little
	with, without time.Duration // how long one of these takes with that disk and without it; 0: not known
}

// sideJudge decides, from one look to the next. It knows no clock and no disk, so that
// the tests can show it any.
type sideJudge struct {
	tm      sideTimes
	through bool // a platform hands the disks out (SharedStorage)

	n     int // so many disks are read at once
	phase int
	low   int   // on trial: the number without the disk that is judged
	try   bool  // on trial: that disk is one more than were read before
	paid  bool  // on trial: it did in the first of the two comparisons
	extra int   // on trial: which one that is; -1: not known yet
	had   int64 // on trial: what had been read of it when it was taken in; -1: some more has come

	was     sideView
	begun   bool      // was is there
	from    time.Time // since then the same disks are read
	ordered bool      // the last look asked for more disks or fewer: it is no surprise when they change
	counts  bool      // what comes from the last look on is measured
	seen    sideSeen
	ask     bool     // a trial begins when this measurement is over: it has small reads without the copy's
	with    sideSeen // on trial: with that disk ...
	without sideSeen // ... and without it
	began   time.Time

	usual  float64               // bytes a second at n; 0: not known
	gave   map[int]int           // sideCount.gave
	quiet  map[int]time.Duration // the lowest sideCount.quiet: later ones have the reads of the other disks in them
	fails  map[int]int           // so often in a row a disk did not pay, by their number with it
	next   time.Time             // no try before
	test   time.Time             // what stays is tested then
	gap    time.Duration
	tested time.Time
	note   *sideNote

	pace paceTimes
	sideWrites
}

// sideWrites is what a sideJudge knows of the machine's writes, by looks at them (sidewrite.go).
type sideWrites struct {
	wants           bool            // one is to begin
	looking         bool            // one is under way ...
	void            bool            // ... and not the same disks are read any more
	looked          bool            // one has found that they are not held up beside the disks that are read now
	doubt           bool            // but nearly (paceHeldTwice)
	nextLook, again time.Time       // the next one, and not before that
	lookGap         time.Duration   // from the last one to the next
	writeTook       []time.Duration // sideLook.usual
	slow            bool            // in the last second they took much longer than that, or none was done
	wrote           time.Time       // somebody did
	helds           int             // so often side by side was given up for them, since it last lasted ...
	spares          time.Time       // ... and no other disk is tried before that
}

func newSideJudge(through bool) sideJudge {
	return sideJudge{tm: sideEvery, pace: paceEvery, through: through, n: 1, gave: map[int]int{}, quiet: map[int]time.Duration{}, fails: map[int]int{}, extra: -1}
}

// places: so many disks are to be read at once.
func (j *sideJudge) places() int {
	switch j.phase {
	case sideMore, sideAgain:
		return j.low + 1
	case sideLess:
		return j.low
	}
	return j.n
}

func (j *sideJudge) trying() bool { return j.phase != sideRests }

// asks: small reads are to be made on each disk while the copy stands still there.
func (j *sideJudge) asks() bool { return j.ask || j.trying() }

// look says how many disks are to be read at once from now on.
func (j *sideJudge) look(v sideView) int {
	was := j.was
	j.was, j.wants = v, false
	if !j.begun {
		j.begun, j.from, j.wrote = true, v.now, v.now
	} else {
		j.judge(&was, &v)
	}
	if j.ordered = j.places() != len(v.disks); j.ordered && j.wants {
		j.wants, j.looking = false, false // not while disks come or go
	}
	return j.places()
}

func (j *sideJudge) judge(was, v *sideView) {
	if j.n > v.most || j.trying() && j.low >= v.most {
		// Fewer are allowed, or there are no more. That says nothing about the disk
		// on trial.
		if j.n > v.most {
			j.n = v.most
		}
		j.rest(v.now)
	}
	if !sameDisks(was, v) {
		j.others(was, v)
	} else if j.counts && !j.looking { // what a look at the writes holds up says nothing
		j.seen.add(was, v)
	}
	for _, d := range v.disks {
		if d.gave > j.gave[d.disk] && j.mayTest(v.now) {
			j.test = v.now
		}
		j.gave[d.disk] = d.gave
		if q, ok := j.quiet[d.disk]; d.quiet > 0 && (!ok || d.quiet < q) {
			j.quiet[d.disk] = d.quiet
		}
	}
	if j.writes(was, v) {
		return
	}
	if j.phase == sideMore || j.phase == sideAgain {
		if !j.gives(v) {
			if v.now.Sub(j.began) >= j.tm.begin {
				j.fail(v.now, sidePayer{})
			}
			return
		}
		if s := &j.seen; !j.paid && s.secs >= j.tm.window.Seconds()*2/3 && s.rate() < sideWorse*j.without.rate() {
			j.with = *s
			j.fail(v.now, sidePayer{})
			return
		}
	}
	since := v.now.Sub(j.from)
	calm := true
	for _, d := range v.disks {
		calm = calm && d.steady
	}
	calm = calm || since >= j.tm.steady
	j.counts = len(v.disks) == j.places() && since >= j.tm.settle && (v.still || since >= j.tm.steady)
	if s := &j.seen; s.secs < j.tm.window.Seconds() || s.bytes < float64(j.tm.bytes) && s.secs < j.tm.most.Seconds() {
		return
	}
	seen, yes, sure, why := j.seen, false, true, sidePayer{}
	switch {
	case j.phase == sideLess:
		yes, sure, why = j.pays(&j.with, &seen)
	case j.trying():
		yes, sure, why = j.pays(&seen, &j.without)
	case j.ask:
		sure = j.known(v, &seen)
	}
	if !sure && seen.secs < j.tm.most.Seconds() {
		return // it is measured on
	}
	if yes && j.places() > j.low && j.trying() && !j.looked && j.written(v) {
		if since < 2*j.tm.steady {
			return // until a look at the writes has ended
		}
		yes, why = false, sidePayer{who: "writes"} // the copy never stood still
	}
	j.seen = sideSeen{}
	switch j.phase {
	case sideRests:
		if calm {
			j.stands(v, seen)
		}
	case sideMore, sideAgain:
		if !yes && !calm {
			return // it may still find how many reads at once it takes
		}
		switch j.with = seen; {
		case yes && j.phase == sideMore:
			j.to(sideLess, v.now)
		case yes || j.paid && !j.try:
			j.keep(v.now, yes && j.paid)
		default:
			j.fail(v.now, why)
		}
	case sideLess:
		j.without = seen
		if j.paid = yes; yes || !j.try {
			j.to(sideAgain, v.now)
		} else {
			j.fail(v.now, why)
		}
	}
}

// written: somebody writes to a disk of the machine, or did a while ago, and the writes are
// counted.
func (j *sideJudge) written(v *sideView) bool {
	for _, l := range v.loads {
		if l.timed {
			return v.now.Sub(j.wrote) <= j.pace.others
		}
	}
	return false
}

// writes heeds what the looks at the machine's writes say, and wants the next one when it
// is due. true: they are held up beside several disks, and one is read at a time from here on.
func (j *sideJudge) writes(was, v *sideView) (gaveUp bool) {
	counted, slow := false, false
	for d, l := range v.loads {
		if d >= len(was.loads) || !l.at.After(was.loads[d].at) {
			continue
		}
		counted = true
		f := paceFlowOf(was.loads[d], l)
		if f.writes > 0 || f.waiting {
			j.wrote = v.now
		}
		if d < len(j.writeTook) && j.writeTook[d] > 0 && f.waiting && (f.writes == 0 || f.took > 4*atLeast(j.writeTook[d], paceWriteRoom)) {
			slow = true
		}
	}
	if counted {
		if slow && !j.slow { // all of a sudden: a look at once
			j.nextLook, j.lookGap = j.again, j.pace.first/2
		}
		j.slow = slow
	}
	if l := v.look; l != nil {
		j.looking = false
		switch {
		case j.void:
		case !l.known:
			j.looksIn(v.now, l, 2*j.lookGap)
		case len(v.disks) == 1:
			j.writeTook = l.usual
			if v.heed(l) {
				j.looksIn(v.now, l, j.pace.first)
			} else {
				j.looksIn(v.now, l, 2*j.lookGap)
			}
		case l.x >= paceHeldUp || l.x >= paceHeldTwice && j.doubt || l.slow() || l.worse >= paceHeldSlow:
			j.giveUp(v.now, l)
			return true
		default:
			j.writeTook = l.usual
			if j.doubt = l.x >= paceHeldTwice; j.doubt || l.rounds > 1 && !j.looked { // one comparison did say so
				j.looksIn(v.now, l, j.pace.first)
			} else {
				j.looked = true
				j.looksIn(v.now, l, 2*j.lookGap)
			}
		}
	}
	if !j.written(v) {
		if len(v.disks) == 1 && v.heed != nil {
			v.heed(nil)
		}
		return false
	}
	if len(v.disks) == 0 || j.looking || v.now.Before(j.nextLook) || v.now.Sub(j.from) < j.pace.first {
		return false
	}
	if (j.phase == sideMore || j.phase == sideAgain) && !j.gives(v) {
		return false // nothing has come of the disk on trial yet
	}
	j.wants, j.looking, j.void = true, true, false
	return false
}

// looksIn: the next look comes after gap, and all of them take one part in so many of the
// time at the most (paceLookShare).
func (j *sideJudge) looksIn(now time.Time, l *sideLook, gap time.Duration) {
	if j.again = now.Add(paceLookShare * l.still); gap < j.pace.first {
		gap = j.pace.first
	}
	if gap > j.pace.look {
		gap = j.pace.look
	}
	j.lookGap = gap
	if j.nextLook = now.Add(gap); j.nextLook.Before(j.again) && gap > j.pace.first {
		j.nextLook = j.again
	}
}

// heldFor: no other disk is tried for so long, because the writes were held up.
func (j *sideJudge) heldFor(now time.Time) time.Duration {
	hold := j.tm.held << uint(j.helds)
	if hold < j.tm.holdMost {
		j.helds++
	} else {
		hold = j.tm.holdMost
	}
	j.spares = now.Add(hold)
	return hold
}

// giveUp: the copy holds the machine's writes up. The disk on trial goes back: beside the
// others alone a look had found that they are not. Otherwise all but one do.
func (j *sideJudge) giveUp(now time.Time, l *sideLook) {
	hold, n := j.heldFor(now), 1
	if j.trying() && j.places() > j.low {
		n = j.low
	}
	j.note = &sideNote{places: n, why: sidePayer{"writes", l.on.took, l.off.took}, look: l, hold: hold}
	j.n, j.next, j.tested = n, now.Add(hold), now
	j.rest(now)
}

// mayTest: what stays can be tested before its time, and was not a moment ago.
func (j *sideJudge) mayTest(now time.Time) bool {
	since := now.Sub(j.tested)
	return j.phase == sideRests && j.n > 1 && since >= j.tm.test && since >= j.gap/4
}

// others: the disks that are read are not the same any more.
func (j *sideJudge) others(was, v *sideView) {
	j.from, j.counts = v.now, false
	j.looked, j.doubt, j.void, j.nextLook, j.lookGap = false, false, true, time.Time{}, 0
	switch j.phase {
	case sideMore, sideAgain:
		for _, d := range v.disks {
			if was.disk(d.disk) == nil && (j.extra < 0 || j.extra == d.disk) {
				j.extra, j.had = d.disk, d.read
			}
		}
	case sideLess:
		for _, d := range was.disks {
			if j.extra < 0 && v.disk(d.disk) == nil {
				j.extra = d.disk
			}
		}
	}
	if j.ordered {
		return
	}
	// One has ended, and another may have taken its place, on the same storage as one
	// of the others.
	if j.usual = 0; j.phase == sideRests && j.n > 1 {
		if at := v.now.Add(j.tm.test / 3); at.Before(j.test) {
			j.test = at
		}
		j.gap = j.tm.test
	}
}

// gives: something has come of the disk that was taken in, or it is through by now.
func (j *sideJudge) gives(v *sideView) bool {
	d := v.disk(j.extra)
	if d == nil {
		return !j.ordered
	}
	if d.read > j.had && j.had >= 0 {
		j.had, j.from = -1, v.now // from here on it counts
	}
	return j.had < 0
}

// stands: this is what comes with the number of disks as it is.
func (j *sideJudge) stands(v *sideView, seen sideSeen) {
	rate := seen.rate()
	if j.usual == 0 {
		j.usual = rate
	}
	known := j.ask || j.known(v, &seen) // (more than was asked for does not come)
	j.ask = false
	switch {
	case v.busy || len(v.disks) != j.n:
	case j.n > 1 && (!v.now.Before(j.test) || (rate < sideFall*j.usual || j.late(&seen)) && j.mayTest(v.now)):
		if j.ask = !known; known {
			j.with, j.low, j.try, j.extra = seen, j.n-1, false, -1
			j.to(sideLess, v.now)
		}
	case j.n < v.most && !v.now.Before(j.next) && rate > 0 && v.left >= rate*j.tm.worth.Seconds() && !v.gives() && v.next():
		if j.ask = !known; known {
			j.without, j.low, j.try, j.extra = seen, j.n, true, -1
			j.to(sideMore, v.now)
		}
	}
}

// room is paceRoom on a disk where small reads take w without the copy's.
func (j *sideJudge) room(disk int, w []time.Duration) float64 {
	least := usualOf(w)
	if q := j.quiet[disk]; q > 0 && q < least {
		least = q
	}
	room, _ := paceRoom(least)
	return float64(room)
}

// known: how long small reads take without the copy's is known well enough to compare it
// with another measurement, on each disk where the machine's programs are at work.
func (j *sideJudge) known(v *sideView, s *sideSeen) bool {
	for d, w := range s.small {
		if q := s.still[d]; v.disk(d) != nil && len(w) >= paceProbes && errorOf(q) > j.room(d, q)/sidePart/2 {
			return false
		}
	}
	return true
}

// late: small reads of the machine's programs take longer than the copy may let them wait
// (each disk gives way for what its own reads cost them, and does not see the others').
func (j *sideJudge) late(seen *sideSeen) bool {
	for d, w := range seen.small {
		if least := j.quiet[d]; least > 0 && len(w) >= paceProbes {
			if room, _ := paceRoom(least); usualOf(w) > least+room {
				return true
			}
		}
	}
	return false
}

// to goes on with the next part of a trial.
func (j *sideJudge) to(phase int, now time.Time) {
	j.phase, j.counts, j.began, j.seen = phase, false, now, sideSeen{}
}

// pays: clearly more comes with a disk than without it, and it costs nobody else
// anything. sure: a longer measurement would hardly say anything else.
func (j *sideJudge) pays(with, without *sideSeen) (yes, sure bool, why sidePayer) {
	if with.rate() < without.rate()*paceGain {
		return false, true, why
	}
	both, alone := 0.0, 0.0
	for d, b := range without.each {
		if w, ok := with.each[d]; ok {
			both, alone = both+w/with.secs, alone+b/without.secs
		}
	}
	if j.through && both < alone*sideShare {
		return false, true, sidePayer{who: "storage"}
	}
	yes, sure = true, true
	for d, s := range without.small {
		if _, read := with.each[d]; !read || len(s) < paceProbes {
			continue // it is over, or nobody is at work there
		}
		w, q := with.still[d], without.still[d]
		few := len(w) < paceProbes || len(q) < paceProbes
		if few {
			// As yet. Or the copy's own reads do not end in time there, or these take too
			// long by now: then those beside the copy have to do.
			w, q = with.small[d], s
		}
		took, before := usualOf(w), usualOf(q)
		over := float64(took-before) - j.room(d, q)/sidePart
		if over > 0 {
			yes, why = false, sidePayer{"reads", took, before}
			if !few && over > 2*math.Hypot(errorOf(w), errorOf(q)) {
				return false, true, why
			}
		}
		sure = sure && !few && over <= 0
	}
	for d := range without.to { // every disk of the machine
		on, off := with.writes(d), without.writes(d)
		if off.writes < paceFewest {
			continue
		}
		_, far := paceRoom(off.took)
		if on.writes == 0 && on.waiting || on.writes >= paceFewest && on.took > paceHeldUp*atLeast(off.took, paceWriteRoom) && on.took > off.took+far {
			return false, true, sidePayer{"writes", on.took, off.took}
		}
	}
	return yes, sure, why
}

// keep: the disk on trial stays. sure: it paid both times.
func (j *sideJudge) keep(now time.Time, sure bool) {
	j.n = j.low + 1
	switch j.gap *= 2; {
	case j.try:
		j.gap, j.next = j.tm.test, now
	case !sure:
		j.gap = j.tm.test
	default:
		if j.fails[j.n], j.helds = 0, 0; j.gap > j.tm.testMost {
			j.gap = j.tm.testMost
		}
	}
	j.test, j.tested = now.Add(j.gap), now
	j.note = &sideNote{places: j.n, kept: true, try: j.try, with: j.with.rate(), without: j.without.rate()}
	j.rest(now)
	j.usual = j.note.with
}

// fail: it does not.
func (j *sideJudge) fail(now time.Time, why sidePayer) {
	j.n = j.low
	with, was := j.with.rate(), j.without.rate()
	hold := j.tm.hold << uint(j.fails[j.n+1])
	if hold < j.tm.holdMost {
		j.fails[j.n+1]++
	} else {
		hold = j.tm.holdMost
	}
	if j.phase != sideLess && was > 0 && with < was { // it was in the way all the while
		if cost := time.Duration((1 - with/was) * float64(now.Sub(j.began)) * sideCost); cost > hold {
			hold = cost
		}
	}
	if why.who == "writes" {
		hold = j.heldFor(now)
	}
	if j.next, j.tested = now.Add(hold), now; !j.try { // those that are left are tested anew
		j.gap, j.test = j.tm.test, now.Add(j.tm.test)
	}
	j.note = &sideNote{places: j.n, try: j.try, with: with, without: was, why: why}
	j.rest(now)
}

// anew: the copy goes another way from now on (speedNow.next). What did not pay before is
// tried again at once, and what stays is tested soon. What held up the machine's writes
// within a limit would do so all the more without it. manner: whether they count is what
// has changed.
func (j *sideJudge) anew(now time.Time, manner bool) {
	if manner {
		j.sideWrites = sideWrites{}
	}
	if j.fails, j.next = map[int]int{}, now; j.spares.After(now) {
		j.next = j.spares
	}
	j.gap, j.test = j.tm.test, now.Add(j.tm.test)
	j.rest(now)
}

// swapped: another disk is read instead of one of them. What stays is tested when the
// copy gets much slower by that.
func (j *sideJudge) swapped() { j.ordered = true }

// rest: nothing is on trial any more.
func (j *sideJudge) rest(now time.Time) {
	j.phase, j.counts, j.from, j.usual, j.extra, j.paid = sideRests, false, now, 0, -1, false
	j.seen, j.with, j.without = sideSeen{}, sideSeen{}, sideSeen{}
}

func sameDisks(a, b *sideView) bool {
	if len(a.disks) != len(b.disks) {
		return false
	}
	for _, d := range b.disks {
		if a.disk(d.disk) == nil {
			return false
		}
	}
	return true
}
