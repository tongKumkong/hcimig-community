package transfer

// Several disks at a time.
//
// A final copy goes by the source's record of writes: it reads little and
// waits a lot. For each disk it waits for the 256 check blocks to be found on
// the source's storage, for what the new VM holds there, and for the new VM's
// storage to have written everything. One disk after another these waits add
// up, with the source off. So the disks of a final copy are open side by side,
// as many as the new VM takes (Msg.Open). The source's storage is not asked for
// more at once than for one disk: they share the blocks in work (hand).
//
// Any other disk needs a place to be read (sendDisk.at): one that is compared
// whole, one of a machine at work, one that a platform hands out. How many places
// there are is found while the copy runs (sidepace.go), at most sideMost and what
// the manager allows (SendOptions.DisksAtOnce). The first disk begins, then the one
// of which most is to be read: the largest says how long it takes. So one that waits
// changes places with one that is read when it has clearly more left (uneven). A disk
// that loses its place stays open on the new VM, and goes on later from where it stands.
//
// There is one place, for one disk after another by their numbers, where more would be
// wrong or of no use: with a new VM that keeps only one open, or that reads through the
// whole of each open disk at once (from before Msg.Ahead); and with a source that is
// neither read by this program itself (SharedDisk) nor from a storage that serves each
// disk for itself (SharedStorage). VMware shares a few sessions out to all that a copy
// reads, and one disk has them all. Nutanix and image files answer several reads of one
// disk at once.

import (
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// sideMost: so many disks are copied at once.
const sideMost = 4

// sideDisks is what the disks of a pass share.
type sideDisks struct {
	all     []*sendDisk   // of this pass, by number
	toEnd   int32         // those that have not come to their end; atomic
	trial   int32         // 1: the number of places is on trial; atomic
	pieces  bool          // the new VM tells what it holds a piece at a time (sender.piece)
	watched bool          // the machine's writes are looked at for all of them together (sidewrite.go)
	wake    chan struct{} // one needs a place now, or none any more
	// asks: held while the source is asked about a disk (what is free on it).
	// Several can lie under one file system, which answers one at a time.
	asks sync.Mutex

	mu    sync.Mutex
	begun map[int]*sendDisk // by number: what the receiver says of a disk is said of this one
	hands int               // there are so many ...
	need  int               // ... and so many are of use
}

// What a disk that was begun needs (sendDisk.at).
const (
	sideFree  = iota // no place: it is copied beside others by its record
	sideWaits        // a place, and it has none
	sideReads        // ... and it has one
	sideEnds         // none any more: nothing is left to read
)

// ends: sd needs no place any more.
func (s *sender) ends(sd *sendDisk) { s.is(sd, sideEnds, sideFree, sideWaits, sideReads) }

// waits: sd needs a place from now on, if it did not until now.
func (s *sender) waits(sd *sendDisk) { s.is(sd, sideWaits, sideFree, sideEnds) }

// is moves sd to what it needs from now on, from one of these. Neither way is it read
// before it gets a place (again).
func (s *sender) is(sd *sendDisk, at int, from ...int) {
	moved := false
	sd.mu.Lock()
	for _, f := range from {
		moved = moved || sd.at == f
	}
	if moved {
		sd.rests(true)
		sd.at = at
	}
	sd.mu.Unlock()
	if !moved {
		return
	}
	select {
	case s.disks.wake <- struct{}{}:
	default: // it was told already, or nobody gives places out
	}
}

// place gives sd its place, or takes it, unless it needs none any more.
func (sd *sendDisk) place(yes bool) {
	from, to := sideReads, sideWaits
	if yes {
		from, to = to, from
	}
	sd.mu.Lock()
	defer sd.mu.Unlock()
	if sd.at == from {
		sd.at = to
		sd.rests(!yes)
		sd.pace.Aside(!yes)
		sd.cond.Broadcast()
	}
}

// rests tells the source whether sd is read for now (sd.mu held).
func (sd *sendDisk) rests(yes bool) {
	if a, ok := sd.src.(OpenAhead); ok {
		a.Rests(yes)
	}
}

// needs: sd.at, and whether something is still done for it: blocks are in work here, or
// the new VM reads what it holds.
func (sd *sendDisk) needs() (at int, busy bool) {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	return sd.at, sd.inWork > 0 || sd.owed > 0
}

// state: sd.at, and whether it was begun.
func (sd *sendDisk) state() (at int, begun bool) {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	return sd.at, sd.begun
}

// readPace is sd.pace; nil: there is none, or not yet.
func (sd *sendDisk) readPace() *ReadPace {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	return sd.pace
}

// goesOn waits for a place, where sd needs one: a worker takes up its next block, and
// says blockDone after it. An error: sd ends.
func (sd *sendDisk) goesOn() error {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	for sd.at == sideWaits && sd.fail == nil {
		sd.cond.Wait()
	}
	if sd.fail == nil {
		sd.inWork++
	}
	return sd.fail
}

func (sd *sendDisk) blockDone() {
	sd.mu.Lock()
	sd.inWork--
	sd.mu.Unlock()
}

// hand is what a block in work takes: memory, and what packs it. There are as many as
// the disks with a place have workers, and at the least as many as any disk has.
type hand struct {
	buf   []byte
	zbuf  bytes.Buffer
	zw    *flate.Writer
	level int
}

// hand waits for one that is free.
func (s *sender) hand() *hand {
	h, level := <-s.hands, int(atomic.LoadInt32(&s.level))
	if h.buf == nil || h.level != level { // the effort is tuned while the copy runs (tune)
		h.zw, h.level = s.packer(&h.zbuf, level), level
	}
	if h.buf == nil {
		h.buf = AlignedBuf(s.bs)
	}
	return h
}

// handBack returns it, or lets it go when fewer are of use by now.
func (s *sender) handBack(h *hand) {
	s.disks.mu.Lock()
	defer s.disks.mu.Unlock()
	if s.disks.hands > s.disks.need {
		s.disks.hands--
		return
	}
	s.hands <- h
}

// countHands: a disk has more workers, or others have the places now.
func (s *sender) countHands() {
	s.disks.mu.Lock()
	defer s.disks.mu.Unlock()
	most, all := 1, 0
	for _, sd := range s.disks.begun {
		at, _ := sd.needs()
		n := int(atomic.LoadInt32(&sd.workers))
		if at != sideEnds && n > most {
			most = n
		}
		if at == sideReads {
			all += n
		}
	}
	if all < most || s.workers { // chosen: no more, however many disks are read
		all = most
	}
	if all > cap(s.hands) {
		all = cap(s.hands)
	}
	for s.disks.need = all; s.disks.hands < all; s.disks.hands++ {
		s.hands <- &hand{}
	}
}

// errAside ends the disks beside one that failed.
var errAside = errors.New("stopped: the copy of another disk failed")

// take: what the receiver says of this number from now on is said of sd.
func (s *sender) take(sd *sendDisk) {
	sd.msgs = make(chan Msg, 4)
	s.disks.mu.Lock()
	defer s.disks.mu.Unlock()
	if s.disks.begun == nil {
		s.disks.begun = map[int]*sendDisk{}
	}
	s.disks.begun[sd.idx] = sd
}

func (s *sender) taken(idx int) *sendDisk {
	s.disks.mu.Lock()
	defer s.disks.mu.Unlock()
	return s.disks.begun[idx]
}

// answer waits for what the receiver says next of sd.
func (s *sender) answer(sd *sendDisk, op string) (Msg, error) {
	var m Msg
	select {
	case m = <-sd.msgs:
	case <-s.gone:
		select {
		case m = <-sd.msgs: // said before it went
		default:
			return m, s.goneWhy()
		}
	}
	if m.Op != op {
		return m, fmt.Errorf("expected %q from the receiver, got %q", op, m.Op)
	}
	return m, nil
}

// byRecord: sd is not compared whole, as far as is known.
func (s *sender) byRecord(sd *sendDisk) bool {
	return (sd.haveDelta || s.unchanged.Load()) && !s.distrust.Load() && !s.o.Audit
}

// OpenAhead is optionally implemented by a SourceDisk that a platform makes ready to be
// read, which takes a while (SCP: a port, some tens of seconds).
type OpenAhead interface {
	// ComesAs: this disk has that place in the order in which the copy comes to them.
	// Said before any of them is read.
	ComesAs(place int)
	// Ready: this disk can be read right away (now), or it will be without another word
	// (soon). With ask, what is missing is asked for, as often as the platform can bear.
	// Neither: it cannot be had for the moment, and the copy asks for another one, or goes
	// on with those it reads. Ready does not wait: it is called again and again.
	Ready(ask bool) (now, soon bool)
	// Rests: this disk is not read for now, or it is again. What was made ready for it may
	// serve another one meanwhile.
	Rests(yes bool)
}

// sideRun says which disks are copied. It belongs to the goroutine of Send.
type sideRun struct {
	s     *sender
	begin func(sd *sendDisk, atOnce int) // begins to copy it
	most  int                            // so many are open on the new VM
	finds bool                           // how many places there are is found
	j     sideJudge
	free  []*sendDisk  // not begun yet: those that need no place ...
	line  []*sendDisk  // ... and those that do
	turn  bool         // those that need no place are read: the others may begin
	begun []*sendDisk  // in the order in which they were
	open  []*sendDisk  // of these, those that are not over
	on    []*sendDisk  // have a place, in the order in which they got it
	out   *sendDisk    // was the last to lose its place
	tuned time.Time    // sender.tuning, since then
	watch sideWatch    // of the machine's writes; nil: nothing is known of them, or nobody is to be spared
	uses  []SharedDisk // the disks, where there are several and the machine's own programs use them
	turns int32        // speedNow.turns, as far as j knows of them

	failed *sendDisk // the first that did
	beside bool      // while others were open
}

func (s *sender) newSideRun(open int, begin func(sd *sendDisk, atOnce int)) *sideRun {
	r := &sideRun{s: s, begin: begin, most: 1}
	if open > 1 {
		r.most = open
	}
	own, through := true, true
	for _, sd := range s.disks.all {
		_, o := sd.src.(SharedDisk)
		_, t := sd.src.(SharedStorage)
		own, through = own && o, through && t
		if o && r.most > 1 && s.o.Final && !s.o.Yield && s.byRecord(sd) {
			r.free = append(r.free, sd)
		} else {
			r.line = append(r.line, sd)
		}
	}
	r.finds, r.j = r.most > 1 && len(s.disks.all) > 1 && s.ahead && (own || through), newSideJudge(!own)
	if own && len(s.disks.all) > 1 {
		for _, sd := range s.disks.all {
			r.uses = append(r.uses, sd.src.(SharedDisk))
		}
		s.disks.watched = true
		r.spare(s.o.Yield)
	}
	if s.disks.pieces = r.finds; r.finds {
		first := s.disks.all[0]
		sort.SliceStable(r.line, func(a, b int) bool {
			x, y := r.line[a], r.line[b]
			return x == first || y != first && s.reads[x.idx] > s.reads[y.idx]
		})
	}
	for i, sd := range append(r.free[:len(r.free):len(r.free)], r.line...) {
		if a, ok := sd.src.(OpenAhead); ok {
			a.ComesAs(i)
		}
	}
	return r
}

// spare: the machine's own programs come first, or not any more (Speed.Yield). It returns
// whether that is another manner than before.
func (r *sideRun) spare(yes bool) bool {
	if r.uses == nil || yes == (r.watch != nil) {
		return false
	}
	if yes {
		r.watch = newWriteWatch(r.uses, r.s.disks.wake)
	} else {
		r.watch.close()
		r.watch = nil
	}
	return true
}

// run copies the disks until all are over, or those that were begun when one failed.
// over: what was begun comes back there; ended is called for it.
func (r *sideRun) run(over <-chan *sendDisk, ended func(sd *sendDisk)) {
	t := time.NewTicker(sideEvery.tick)
	defer t.Stop()
	for r.places(time.Now()); len(r.open) > 0; r.places(time.Now()) {
		select {
		case sd := <-over:
			r.ends(sd)
			ended(sd)
		case <-r.s.disks.wake:
		case <-t.C:
		}
	}
	if r.watch != nil {
		r.watch.close()
	}
	atomic.StoreInt32(&r.s.disks.trial, 0)
}

// ends: the copy of sd is over.
func (r *sideRun) ends(sd *sendDisk) {
	if sd.err != nil && r.failed == nil {
		r.failed, r.beside = sd, len(r.open) > 1
		for _, o := range r.open {
			if o != sd {
				o.setFail(errAside)
			}
		}
	}
	r.open, r.on = without1(r.open, sd), without1(r.on, sd)
}

// without1 is a new list, without sd.
func without1(l []*sendDisk, sd *sendDisk) (out []*sendDisk) {
	for _, o := range l {
		if o != sd {
			out = append(out, o)
		}
	}
	return out
}

// places begins the disks that need none, and gives out the places.
func (r *sideRun) places(now time.Time) {
	if r.failed != nil {
		return
	}
	for len(r.free) > 0 && len(r.open) < r.most && len(r.open) < sideMost {
		n := len(r.free) + len(r.open)
		if n > sideMost {
			n = sideMost
		}
		if n > r.most {
			n = r.most
		}
		sd := r.free[0]
		r.free = r.free[1:]
		r.start(sd, sideFree, n)
	}
	free, still := len(r.free), true // for those without a place nothing is done any more
	var wait []*sendDisk             // begun, and has none
	for _, sd := range r.open {
		switch at, busy := sd.needs(); at {
		case sideFree:
			free++
		case sideWaits:
			// It may have come to its end, and need a place again, since the last look.
			r.on = without1(r.on, sd)
			wait, still = append(wait, sd), still && !busy
		case sideEnds:
			r.on = without1(r.on, sd)
		}
	}
	r.turn = free == 0
	if t := atomic.LoadInt32(&r.s.now.turns); t != r.turns {
		r.turns = t
		r.j.anew(now, r.spare(r.s.now.yields()))
	}
	n := 1
	if need := len(r.on) + len(wait) + len(r.line); (r.finds || r.watch != nil) && r.turn && need > 0 {
		most := sideMost
		if f := r.s.o.DisksAtOnce; f != nil {
			most = f()
		}
		if most > sideMost {
			most = sideMost
		}
		if most > need {
			most = need
		}
		if most < 1 {
			most = 1
		}
		n = r.j.look(r.view(now, most, still, wait))
		if r.j.wants {
			r.watch.begin(r.paces(), len(r.on), r.j.from)
		}
		r.said()
		if sd := r.uneven(n, wait); sd != nil {
			r.on = without1(r.on, sd)
			sd.place(false)
			wait = append(wait, sd)
			r.j.swapped()
		}
	}
	for len(r.on) > n {
		sd := r.on[len(r.on)-1]
		r.on = r.on[:len(r.on)-1]
		sd.place(false)
		wait, r.out = append(wait, sd), sd
	}
	for len(r.on) < n {
		sd := r.next(r.j.phase == sideMore, wait)
		if sd == nil {
			break
		}
		r.on, r.out = append(r.on, sd), nil
		if begun := without1(wait, sd); len(begun) < len(wait) {
			wait = begun
			sd.place(true)
		} else {
			r.line = without1(r.line, sd)
			r.start(sd, sideReads, len(r.on))
		}
	}
	for _, sd := range r.on {
		if n := int32(len(r.on)); n > atomic.LoadInt32(&sd.most) {
			atomic.StoreInt32(&sd.most, n)
		}
		sd.readPace().Among(len(r.on))
	}
	r.s.countHands()
}

// start begins sd. atOnce: with it so many disks are copied.
func (r *sideRun) start(sd *sendDisk, at, atOnce int) {
	sd.mu.Lock()
	sd.at, sd.begun, sd.before = at, true, r.begun
	sd.mu.Unlock()
	r.begun = append(r.begun[:len(r.begun):len(r.begun)], sd) // a new list: sd.before stays
	r.open = append(r.open, sd)
	atomic.StoreInt32(&sd.most, int32(atOnce))
	r.begin(sd, atOnce)
}

// waiting are the disks that can get a place now. wait: those that were begun and have
// none.
func (r *sideRun) waiting(wait []*sendDisk) []*sendDisk {
	l := append([]*sendDisk(nil), wait...)
	if r.turn && len(r.open) < r.most && (r.finds || len(r.open) == 0) {
		l = append(l, r.line...)
	}
	return l
}

// next is the one of them that gets it; nil: none can be read. try: beside as many as
// were found to pay.
func (r *sideRun) next(try bool, wait []*sendDisk) *sendDisk {
	l := r.waiting(wait)
	if len(l) == 0 {
		return nil
	}
	if len(r.on) > 0 { // otherwise as they were begun: others may wait for the first (wrongBeside)
		sort.SliceStable(l, func(a, b int) bool {
			x, y := l[a], l[b]
			switch {
			case r.j.phase == sideAgain && (x == r.out || y == r.out):
				return x == r.out
			case try && x.tried != y.tried:
				return x.tried < y.tried
			}
			return r.left(x) > r.left(y)
		})
	}
	var comes *sendDisk // the one that is asked for
	for _, sd := range l {
		a, ok := sd.src.(OpenAhead)
		if !ok {
			return sd
		}
		now, soon := a.Ready(comes == nil)
		if now {
			return sd
		}
		if soon && comes == nil {
			comes = sd
		}
	}
	switch {
	case len(r.on) > 0:
		return nil
	case comes == nil:
		return l[0]
	}
	return comes // nothing else is read: it waits until the platform has it ready
}

// uneven is a disk that is read and gives its place to one that waits and takes clearly
// longer: that one would be read alone at the end. nil: none.
func (r *sideRun) uneven(n int, wait []*sendDisk) *sendDisk {
	if n < 2 || len(r.on) != n || r.j.trying() || r.j.usual == 0 {
		return nil
	}
	least := r.on[0]
	for _, sd := range r.on {
		if r.left(sd) < r.left(least) {
			least = sd
		}
	}
	more := r.left(least) + int64(r.j.usual/float64(n)*sideEvery.even.Seconds())
	for _, sd := range r.waiting(wait) {
		if r.left(sd) > more {
			if in := r.next(false, wait); in != nil && r.left(in) > more {
				return least
			}
			return nil
		}
	}
	return nil
}

// left: the bytes that are to be read of a disk.
func (r *sideRun) left(sd *sendDisk) int64 {
	if !sd.begun {
		return r.s.reads[sd.idx]
	}
	if at, _ := sd.needs(); at == sideEnds {
		return 0
	}
	n, _ := r.s.leftOn(sd)
	return n
}

// paces are those of the disks that are read, and then of the others that were begun.
func (r *sideRun) paces() (l []*ReadPace) {
	rest := r.open
	for _, sd := range r.on {
		rest = without1(rest, sd)
	}
	for _, sd := range append(r.on[:len(r.on):len(r.on)], rest...) {
		if p := sd.readPace(); p.goes() {
			l = append(l, p)
		}
	}
	return l
}

// view is what there is to judge by.
func (r *sideRun) view(now time.Time, most int, still bool, wait []*sendDisk) sideView {
	v := sideView{now: now, most: most, still: still, next: func() bool { return r.next(true, wait) != nil }}
	if r.watch != nil {
		v.loads, v.look = r.watch.loads(now), r.watch.found()
		v.heed = func(l *sideLook) bool { return r.on[0].readPace().heeds(now, l) }
	}
	for _, sd := range r.on {
		c := sideCount{disk: sd.idx, read: get(&sd.readBytes)}
		sd.readPace().tell(now, &c, r.j.asks())
		v.disks = append(v.disks, c)
	}
	for _, l := range [][]*sendDisk{r.open, r.line} {
		for _, sd := range l {
			v.left += float64(r.left(sd))
		}
	}
	// Only one of the two is on trial at a time (tune). That one may wait long until it
	// can judge, when little is sent: it gives way then.
	if atomic.LoadInt32(&r.s.tuning) == 0 {
		r.tuned = time.Time{}
	} else if r.tuned.IsZero() {
		r.tuned = now
	}
	v.busy = !r.tuned.IsZero() && now.Sub(r.tuned) < sideEvery.other
	return v
}

// said writes down what came of a trial.
func (r *sideRun) said() {
	on := int32(0)
	if r.j.trying() {
		on = 1
	}
	atomic.StoreInt32(&r.s.disks.trial, on)
	n := r.j.note
	if r.j.note = nil; n == nil {
		return
	}
	sd := r.out // the disk that was on trial, if it stands still already
	if len(r.on) > n.places || n.kept && len(r.on) > 0 {
		sd = r.on[len(r.on)-1]
	}
	if sd == nil {
		return
	}
	if !n.kept {
		sd.tried++
	}
	f := map[string]interface{}{"disks_at_once": n.places, "mb_per_s": inMB(n.with), "mb_per_s_without": inMB(n.without)}
	what := fmt.Sprintf("%s MB/s with it, %s without", trace.Num(n.with/1e6, 0), trace.Num(n.without/1e6, 0))
	switch {
	case n.look != nil:
		on, off := n.look.on, n.look.off
		f = map[string]interface{}{"disks_at_once": n.places, "minutes_until_next": int(n.hold.Minutes()),
			"writes_per_s": trace.Round(on.each(), 1), "writes_per_s_without": trace.Round(off.each(), 1),
			"write_ms": trace.Round(on.took.Seconds()*1e3, 1), "write_ms_without": trace.Round(off.took.Seconds()*1e3, 1)}
		now := "one disk is read at a time"
		if n.places > 1 {
			now = fmt.Sprintf("%d are read at once", n.places)
		}
		sd.span.Event(trace.Info, fmt.Sprintf("reading %d disks at once holds up this machine's writes (%s a second beside the copy, %s while it stands still; one takes %.1f ms, %.1f without it): %s from here on, and this one goes on later. More are tried again in %d minutes at the earliest",
			len(r.on), trace.Num(on.each(), 0), trace.Num(off.each(), 0), on.took.Seconds()*1e3, off.took.Seconds()*1e3, now, int(n.hold.Minutes())), f)
		return
	case n.kept && !n.try:
		return
	case n.kept:
		sd.span.Event(trace.Info, fmt.Sprintf("%d disks are read at once from here on: this one brings clearly more (%s)", n.places, what), f)
		return
	case n.why.who == "storage":
		what += ", and the storage gives much less for each of the others then"
	case n.why.who != "":
		what += ", and the machine's programs wait longer for their own " + n.why.who + " then"
		if n.why.with > 0 {
			took, without := n.why.with.Seconds()*1e3, n.why.without.Seconds()*1e3
			f["took_ms"], f["took_ms_without"] = trace.Round(took, 1), trace.Round(without, 1)
			what += fmt.Sprintf(": %s ms, %s without it", trace.Num(took, 1), trace.Num(without, 1))
		}
	}
	if n.try {
		sd.span.Event(trace.Debug, fmt.Sprintf("this disk was read beside %d other(s) on trial and goes on later (%s)", n.places, what), f)
	} else {
		sd.span.Event(trace.Info, fmt.Sprintf("this disk goes on later, and %d disk(s) are read at once from here on (%s)", n.places, what), f)
	}
}

// judge: the source's record of this disk has passed its tests, or failed one,
// or is not used.
func (sd *sendDisk) judge() {
	select {
	case <-sd.judged:
	default:
		close(sd.judged)
	}
}

// wrongBeside: the record of another disk was proven wrong, so that of sd is
// not relied on either. Asked before sd comes to its end, and answered when
// the disks begun before it are judged: one after another, each would be compared
// whole after a wrong one, however late that was found out.
func (s *sender) wrongBeside(sd *sendDisk) bool {
	s.ends(sd) // it may wait long, and others can be read
	for _, o := range sd.before {
		<-o.judged
	}
	return s.distrust.Load()
}

// endsLast: sd is the last disk of this pass to come to its end, and the new
// VM has everything of the others on its disks.
func (s *sender) endsLast(sd *sendDisk) bool {
	if atomic.AddInt32(&s.disks.toEnd, -1) > 0 {
		return false
	}
	for _, o := range s.disks.all {
		if o != sd {
			<-o.over
		}
	}
	return true
}

// together adds up what was counted for these disks, as if they were one.
func together(group []*sendDisk) *sendDisk {
	sum := &sendDisk{}
	for _, sd := range group {
		sum.scan += get(&sd.scan)
		sum.tRead += get(&sd.tRead)
		sum.tTurn += get(&sd.tTurn)
		sum.tWait += get(&sd.tWait)
		sum.tPack += get(&sd.tPack)
		sum.tSend += get(&sd.tSend)
		sum.tHeld += get(&sd.tHeld)
		sum.readBytes += get(&sd.readBytes)
		sum.stats.SentBytes += get(&sd.stats.SentBytes)
		sum.stats.WireBytes += get(&sd.stats.WireBytes)
		sum.stats.ReadErrors += get(&sd.stats.ReadErrors)
		sd.sayMu.Lock()
		if sum.span == nil && sd.running {
			sum.span = sd.span
		}
		sd.sayMu.Unlock()
	}
	return sum
}

// say writes how far sd is into the record, between its beginning and its end.
func (sd *sendDisk) say() bool {
	sd.sayMu.Lock()
	defer sd.sayMu.Unlock()
	if !sd.running {
		return false
	}
	sd.sayLate()
	sc := get(&sd.scan)
	sd.span.Progress(fmt.Sprintf("disk %d: %s of %s compared, %s sent", sd.idx, human(sc), human(get(&sd.plan)), human(get(&sd.stats.SentBytes))),
		map[string]interface{}{"disk": sd.idx, "done": sc, "total": get(&sd.plan), "disk_size": sd.size, "sent_bytes": get(&sd.stats.SentBytes),
			"wire_bytes": get(&sd.stats.WireBytes), "read_errors": get(&sd.stats.ReadErrors),
			// Where the workers' time went (ms, added up over the workers).
			"read_ms": get(&sd.tRead) / 1e6, "turn_ms": get(&sd.tTurn) / 1e6, "wait_dest_ms": get(&sd.tWait) / 1e6, "pack_ms": get(&sd.tPack) / 1e6, "send_ms": get(&sd.tSend) / 1e6, "send_held_ms": get(&sd.tHeld) / 1e6}, false)
	return true
}

// runs: sd has a step in the record (span) that has not ended.
func (sd *sendDisk) runs(yes bool) {
	sd.sayMu.Lock()
	sd.running = yes
	sd.sayMu.Unlock()
}

// hashList is what the new VM told of the blocks of a disk, in pieces that are
// made when the first of their blocks is told: a copy that goes by the record
// asks for a few blocks all over the disk, and several disks are open then.
type hashList [][]proto.Hash

const hashPiece = 256

func newHashList(blocks int64) hashList {
	return make(hashList, (blocks+hashPiece-1)/hashPiece)
}

func (l hashList) at(b int64) *proto.Hash {
	p := &l[b/hashPiece]
	if *p == nil {
		*p = make([]proto.Hash, hashPiece)
	}
	return &(*p)[b%hashPiece]
}
