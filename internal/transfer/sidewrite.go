package transfer

// What the machine's own writes feel while one of several disks is read, or some of them.
//
// Where a machine has one disk, its pace finds that out: it compares the writes to it
// beside the copy with those while the copy stands still (writepace.go). With several each
// pace did that for itself, and that failed. Beside another disk the reads of that one filled
// the pause, the writes came no faster in it, and the pace took that for "not held up" and
// read more. At the writes to a disk that had only just been taken in nobody looked, nor at
// those to one that was not read. A machine's writes went down to a tenth beside two disks,
// and each took several times as long (2026-12-26). And they come to disks that are not read
// more slowly, too: two disks of one storage, or of one controller that takes one request
// at a time, wait for each other.
//
// So one look serves for all. The whole copy stands still, and the writes to every disk of
// the machine count, whether it is read or not: for each disk, and for all together. When
// they are held up beside one disk, the pace of that one gives way as it always does.
//
// Several disks may cost the writes no more than one: each disk is read alone for a moment as
// well, and the writes have to come about as fast beside all of them as beside the one that
// costs them the most. (That one comes to its turn anyway. And what a write may take longer
// for one disk is much for one that follows another: on a disk where small reads take 10 ms,
// writes of 2 ms each came at a quarter of their speed, and that was still allowed.) No disk
// stays beside another before a look has found that. When they are held up, in three
// comparisons one right after the other, the last disk goes back, or all but one, and it is
// long before another is tried (sidepace.go).

import (
	"math"
	"sync"
	"time"
)

// sideSure: so many comparisons have to say that the writes are held up beside several disks.
// A program that writes now and then may write much in one pause by chance, and the copy
// would pay for that with its speed for as long as no other disk is tried.
const sideSure = 3

// sideRound is one comparison of the writes: to each disk of the machine, and to all.
type sideRound struct {
	on, off []paceFlow   // while the copy reads, and while it stands still
	alone   [][]paceFlow // while it reads only one of its disks, one after the other; none: it does all the time, or slower did not ask
}

// slower: the writes to some disk come more slowly beside the copy. Then each of its disks
// is to be read alone.
func (r *sideRound) slower() bool {
	for i, on := range r.on {
		if x, _ := heldUp(on, r.off[i], paceRoomMin); x >= paceHeldSlow {
			return true
		}
	}
	return false
}

// sideHeld is how much the writes to one disk are held up, or those to all.
type sideHeld struct {
	x       float64       // so many times faster they come without the copy ...
	more    time.Duration // ... and so much longer each of them waits because of it (heldUp)
	worse   float64       // so many times as long they take beside all disks as beside one alone
	on, off paceFlow      // beside the copy, and without it
}

// sideLook is what one look at the writes found.
type sideLook struct {
	known    bool            // the copy stood still, with something to compare
	still    time.Duration   // it was held up for so long
	rounds   int             // so many comparisons were made; the least of them counts
	held     []sideHeld      // by disk, and for all at the end
	sideHeld                 // where they are held up the most
	usual    []time.Duration // how long one takes without the copy, by disk; 0: hardly any was done
}

// add counts one more comparison. room: so much longer a write may take because of the copy.
// more: they are held up as far as is known, and another one has to say so as well.
func (l *sideLook) add(r sideRound, room func(off paceFlow) time.Duration) (more bool) {
	first := l.rounds == 0
	if l.rounds++; first {
		l.known, l.held = true, make([]sideHeld, len(r.on))
	}
	x, worse := 0.0, 0.0
	for i, on := range r.on {
		off, h := r.off[i], &l.held[i]
		now := sideHeld{on: on, off: off}
		now.x, now.more = heldUp(on, off, room(off))
		if i < len(r.on)-1 { // (all together: each disk's own copy may cost the writes to it something)
			now.worse, _ = heldUp(on, besideOne(r.alone, i), paceRoomMin)
			if first && off.writes >= paceFewest {
				l.usual = append(l.usual, off.took)
			} else if first {
				l.usual = append(l.usual, 0)
			}
		}
		if first {
			*h = now
		}
		if now.x < h.x {
			h.x, h.more = now.x, now.more
		}
		if now.worse < h.worse {
			h.worse = now.worse
		}
		if i == 0 || math.Max(h.x, h.worse) > math.Max(x, worse) {
			l.sideHeld = *h
		}
		x, worse = math.Max(x, h.x), math.Max(worse, h.worse)
	}
	l.x, l.worse = x, worse
	return l.x >= paceHeldTwice || l.slow() || l.worse >= paceHeldSlow
}

// slow: without the copy they wait long as well, and beside it longer still.
func (l *sideLook) slow() bool { return l.off.slow() && l.x >= paceHeldSlow }

// besideOne is what becomes of the writes to disk i while only one disk is read: the one
// beside which they come the slowest.
func besideOne(alone [][]paceFlow, i int) (f paceFlow) {
	for _, l := range alone {
		a := l[i]
		if a.writes < paceFewest {
			continue
		}
		if f.writes == 0 || a.secs/a.writes > f.secs/f.writes {
			f.secs, f.writes = a.secs, a.writes
		}
		if a.took > f.took {
			f.took = a.took
		}
	}
	return f
}

// sideWatch counts the writes to the disks of a machine, and looks at them. nil: nobody
// counts them, or its programs do not come first.
type sideWatch interface {
	// loads: what was counted on each disk of the pass, by number; at most about a second old.
	loads(now time.Time) []paceLoad
	// begin starts a look. So many disks have been read since then, those of the first paces.
	// The others may still read something.
	begin(paces []*ReadPace, disks int, since time.Time)
	// found is a look that has ended since it was asked last, or nil.
	found() *sideLook
	close()
}

// writeWatch is the sideWatch of a copy that runs.
type writeWatch struct {
	disks []SharedDisk
	tm    paceTimes
	wake  chan struct{}
	quit  chan struct{}
	work  sync.WaitGroup
	marks [][]paceLoad // the last counts, one a second

	mu   sync.Mutex
	last *sideLook
}

func newWriteWatch(disks []SharedDisk, wake chan struct{}) *writeWatch {
	return &writeWatch{disks: disks, tm: paceEvery, wake: wake, quit: make(chan struct{})}
}

func (w *writeWatch) count() []paceLoad {
	l := make([]paceLoad, len(w.disks))
	for i, d := range w.disks {
		if c, ok := d.DiskLoad(); ok {
			l[i] = paceLoad{ok: true, writes: c.Writes, timed: c.Timed, at: time.Now(), writeMS: c.WriteMS, waiting: c.Waiting}
		}
	}
	return l
}

func (w *writeWatch) loads(now time.Time) []paceLoad {
	n := len(w.marks)
	if n == 0 || now.Sub(newest(w.marks[n-1])) >= w.tm.judge {
		if n > 3 {
			w.marks = append(w.marks[:0], w.marks[1:]...)
		}
		w.marks = append(w.marks, w.count())
	}
	return w.marks[len(w.marks)-1]
}

// newest: when the last of them was counted.
func newest(l []paceLoad) (at time.Time) {
	for _, c := range l {
		if c.at.After(at) {
			at = c.at
		}
	}
	return at
}

func (w *writeWatch) found() (l *sideLook) {
	w.mu.Lock()
	defer w.mu.Unlock()
	l, w.last = w.last, nil
	return l
}

func (w *writeWatch) begin(paces []*ReadPace, disks int, since time.Time) {
	var from []paceLoad
	for _, m := range w.marks { // the last one that is old enough
		if at := newest(m); !at.Before(since) && time.Since(at) >= w.tm.judge {
			from = m
		}
	}
	w.work.Add(1)
	go func() {
		defer w.work.Done()
		l := w.look(paces, disks, from)
		w.mu.Lock()
		w.last = l
		w.mu.Unlock()
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}()
}

func (w *writeWatch) close() {
	close(w.quit)
	w.work.Wait()
}

// look compares the writes since from with those while the copy stands still, and while each
// disk is read alone when they come faster then; and once more.
func (w *writeWatch) look(paces []*ReadPace, disks int, from []paceLoad) *sideLook {
	l := &sideLook{}
	if from == nil || len(paces) < disks {
		return l
	}
	// A write may take as much longer as beside the copy of one disk.
	room := func(off paceFlow) (most time.Duration) {
		for _, p := range paces {
			p.mu.Lock()
			if r, _ := p.writeRoom(off); r > most {
				most = r
			}
			p.mu.Unlock()
		}
		return most
	}
	for {
		var r sideRound
		began := time.Now()
		standStill(paces, len(paces), func(still func() bool) { r.on, r.off, from = w.watch(from, still) })
		ok := r.off != nil
		for one := 0; ok && one < disks && disks > 1 && r.slower(); one++ {
			var f []paceFlow
			standStill(paces, one, func(still func() bool) { _, f, from = w.watch(from, still) })
			r.alone, ok = append(r.alone, f), f != nil
		}
		if l.still += time.Since(began); !ok {
			return &sideLook{still: l.still} // it did not stand still long enough, or the copy ends
		}
		if !l.add(r, room) || l.sure(disks) {
			return l
		}
		select {
		case <-w.quit:
			return &sideLook{still: l.still}
		case <-time.After(w.between(paces)):
		}
	}
}

// between: the copy goes on for so long before the next comparison, where it takes breaks
// for several stretches of reading, each with its break.
func (w *writeWatch) between(paces []*ReadPace) time.Duration {
	d := 2 * w.tm.watch
	for _, p := range paces {
		if c := p.breaks(); d < 3*c {
			d = 3 * c
		}
	}
	return d
}

// sure: enough comparisons have said so, where so many disks are read.
func (l *sideLook) sure(disks int) bool {
	if disks == 1 {
		return !askAgain(l.rounds, l.x, l.off) // as its pace does by itself: it takes back in seconds what it gave way for nothing
	}
	return l.rounds == sideSure
}

// watch counts while the copy stands still, on all disks or all but one, until enough writes
// are done on every disk where somebody writes. It returns what came of the writes to each
// disk since from and in the pause, those to all disks together at the end, and the last
// count. off nil: the copy did not stand still for so long.
func (w *writeWatch) watch(from []paceLoad, still func() bool) (on, off []paceFlow, end []paceLoad) {
	began := w.count()
	on = flowsOf(from, began)
	for still() {
		select {
		case <-w.quit:
			return nil, nil, began
		case <-time.After(w.tm.blink):
		}
		now := w.count()
		if !still() {
			break
		}
		f, d := flowsOf(began, now), time.Since(newest(began))
		if d >= w.tm.watchMost || d >= w.tm.watch && enoughWrites(f, d, w.tm.watchMost) {
			return on, f, now
		}
	}
	return nil, nil, began
}

// enoughWrites: enough of them were done on each disk in that time, or there will hardly be
// enough in the most that the copy stands still for. With several disks there is nearly
// always one with a write now and then, and the copy would stand still for it each time.
func enoughWrites(off []paceFlow, in, most time.Duration) bool {
	for _, f := range off {
		if f.writes < paceFewest && (f.writes == 0 && f.waiting || f.writes*float64(most) >= paceFewest*float64(in)) {
			return false
		}
	}
	return true
}

// flowsOf: paceFlowOf each disk, and of all together.
func flowsOf(from, to []paceLoad) (fs []paceFlow) {
	for i := range to {
		fs = append(fs, paceFlowOf(from[i], to[i]))
	}
	return withAll(fs)
}

// withAll adds the writes to all disks together.
func withAll(fs []paceFlow) []paceFlow {
	all, took := paceFlow{}, 0.0
	for _, f := range fs {
		if f.secs > all.secs {
			all.secs = f.secs
		}
		all.writes, all.waiting, took = all.writes+f.writes, all.waiting || f.waiting, took+f.writes*float64(f.took)
	}
	if all.writes > 0 {
		all.took = time.Duration(took / all.writes)
	}
	return append(fs, all)
}

// standStill is whileStill for several paces: f is called while none of them reads but this
// one (len(paces): none at all), or not at all when that does not come about.
func standStill(paces []*ReadPace, but int, f func(still func() bool)) {
	for _, p := range paces { // what one does for itself ends first, and it begins nothing
		p.stands.Lock()
		defer p.stands.Unlock()
	}
	var next func(i int, still func() bool)
	next = func(i int, still func() bool) {
		switch i {
		case len(paces):
			f(still)
		case but:
			next(i+1, still)
		default:
			paces[i].stand(func(so func() bool) {
				next(i+1, func() bool { return still() && so() })
			})
		}
	}
	next(0, func() bool { return true })
}
