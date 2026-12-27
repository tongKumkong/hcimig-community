package proto

import (
	"math"
	"net"
	"sync"
	"time"
)

// A copy over a line that people need.
//
// A copy is one TCP connection, and TCP takes what it can get: it fills the
// line, and then the queue in front of it, which in the router of a branch is
// a quarter of a second long or more. All else that goes over the line waits
// in that queue at every step: a card payment, a question to the head office,
// a telephone call.
//
// How long the queue is shows in the round trip of the copy's own packets,
// which the system keeps. So the copy goes by it: what it takes longer than on
// the quiet line is the queue, and the copy sends just so much that the queue
// stays short (lineRoom). Alone on the line it still fills it, as a short
// queue is enough for that. When others fill the queue the copy takes less and
// less, down to a part of what it had reached, and more again once the queue
// gets short.
//
// Several copies on one line come to equal parts of it: the less a copy has the
// longer a queue it lets be (lineEven), so it still takes more where another
// one takes less already.
//
// Only a queue that stays counts, so the shortest round trip of the last half
// second: on a wireless or a mobile line single ones are long at any time.
// The more unevenly they change the longer a queue is let be (shaky).
//
// What the round trip of the quiet line is:
//
//   - the shortest one seen. A copy that has a queue of its own all the time
//     does not see the quiet line, nor does one that begins while others send.
//     So at every full minute of the clock (lineBeat) it sends next to nothing
//     for a moment. The machines of a company have about the same time, and so
//     the other copies on the line do the same then: with all of them quiet each
//     sees the quiet line, and none takes the place that another one left;
//   - when such a moment does not make it shorter, it is not the copy that
//     makes it long (lineDoubt). Either others fill the line for long, and it is
//     still they who come first. Or the way is a longer one now, or what is full
//     is the other direction, a download into the site: nobody is served then by
//     a copy that keeps back. The round trip looks the same in all three. So the
//     copy looks at it for a while, and then it tries (lineTry): it may send half
//     of its best, with a moment every few seconds. Beside others it does not get
//     that half; or they make room for it, and then the round trip is shorter in
//     those moments than it was before the try. Where nobody else sends in this
//     direction it gets it, and the round trip stays as it was. What most of the
//     moments show counts. With nobody else the longer round trip is taken for
//     that of the quiet line, and the moments after that keep it up to date. After
//     a try that found something new the next one comes soon, else at a full ten
//     minutes.
//
// What the tests hold it to (giveway_test.go, and giveway_linux_test.go on a
// line that the kernel makes):
//
//   - alone on a line it has at least 95 % of it, by satellite or on a line that
//     shakes 85 % (on the worst mobile one 60 %). A question of others waits up
//     to 50 ms longer than without it, on a mobile line or by satellite up to 220;
//   - beside others that fill the line it takes at most a fifth, three copies
//     together at most a quarter. Once they are gone it has 90 % again;
//   - where it cannot tell whether it is others, because the way is a longer one
//     or a download fills the other direction, it has at least 85 % of what the
//     line gives after three and a half minutes. But for its moments it never
//     sends less than about a tenth of what it had, nor less than 64 KB a second;
//   - a final copy has at least two fifths of the line beside others, and four
//     fifths beside other copies.
//
// "Full speed" in "Times and speed" switches all of this off (TakeAll): the copy
// takes what it gets, as every copy did before 26 December 2026.
//
// Only where the other end is not in the same building (lineFar): within a
// data centre the round trip gets longer for other reasons, and nobody waits
// there because of a copy.

// Manner: how the writes of a connection share the line with all else on it.
type Manner int

const (
	// TakeAll: as TCP does, as much as it gets.
	TakeAll Manner = iota
	// GiveWay: others first, down to a tenth of what the line gives.
	GiveWay
	// GiveHalf: a machine stands still for this copy. Down to half of what
	// the line gives, which is what it would get beside one other
	// connection; and connections that GiveWay give way to it.
	GiveHalf
)

// keep: the part of what the line gives that is taken whatever others do.
func (m Manner) keep() float64 {
	if m == GiveHalf {
		return 0.5
	}
	return 0.1
}

const (
	lineFar    = 2 * time.Millisecond  // a shorter round trip: the same site, nothing is held back
	lineRoom   = 25 * time.Millisecond // the queue that is let be, by a copy that has lineMid
	lineMid    = 10e6                  // bytes a second
	lineEven   = 10 * time.Millisecond // so much more for one that has a tenth of that, and less for one that has ten times
	lineEvery  = 100 * time.Millisecond
	lineBack   = 500 * time.Millisecond // so far back a look goes, and two round trips
	lineSettle = 0.5                    // seconds in which the queue is brought to where it should be
	lineMore   = 1.1                    // at a look that finds no queue
	lineFirst  = 1.25                   // the same, while the line is not known yet
	lineProof  = 2 * time.Second        // in which more that gets through becomes the best
	lineHalf   = 5 * time.Minute        // in which best counts for half
	lineStart  = 128 << 10              // bytes a second, on a line that is not known yet
	lineLeast  = 64 << 10               // bytes a second that any copy may send
	linePiece  = 10 * time.Millisecond  // what is sent at once, in time
	lineSmall  = 4 << 10                // and at the least, in bytes
	lineBurst  = 20 * time.Millisecond  // what a late timer may make up for
	lineAhead  = 20 * time.Millisecond  // of data that the system may hold without sending it, in time
	lineUnsent = 128 << 10              // and at the least, in bytes
	lineIdle   = time.Second            // without a write: what is known of the round trip is old
	lineHush   = 10 * time.Second       // the first moment comes so long after the begin ...
	lineBeat   = time.Minute            // ... and then one at every full one of these
	lineWatch  = 25 * time.Second       // so long the round trip is looked at before a try
	lineLooks  = 50                     // that many looks at the least
	lineSoon   = 30 * time.Second       // the first try begins at a full one of these ...
	lineAgain  = 2 * time.Minute        // ... the next one, after one that found something else than was thought: the copy has more then, or less
	lineTrust  = 10 * time.Minute       // ... and one after any other
	lineTries  = 5                      // moments in a try ...
	lineTick   = 5 * time.Second        // ... at full ones of these
	lineLess   = 3 * time.Millisecond   // a round trip that much shorter is not by chance
)

// lineJudge says how much a connection may send. It knows no clock and asks
// nobody: see lineWay.
type lineJudge struct {
	how   Manner
	near  bool          // the same site: nothing is held back
	late  bool          // the connection had filled the line before it was asked to give way
	base  time.Duration // the round trip of the quiet line
	rate  float64       // bytes a second; 0: before the first look
	best  float64       // what got through at the most, of late
	known bool          // the line was full once: it is known how much it takes
	has   float64       // bytes a second: what got through at the last look
	looks []lineLook    // the last ones
	shaky time.Duration // so unevenly the round trip changes
	seen  float64       // at so many looks
	// The moments in which next to nothing is sent. next: when one is due.
	// till: one runs, and then it goes on at was. before: the round trip when it
	// began; least: the shortest one in it.
	next, till    time.Time
	was           float64
	before, least time.Duration
	doubt         lineDoubt
	try           lineTry
	less          bool // in a try: the line does not take what the copy may send
	// gave: the time in which it left the line to others, of all that was
	// looked at.
	gave, total time.Duration
}

// lineDoubt: the round trip does not get as short any more as it was, whatever
// the copy does.
type lineDoubt struct {
	old   time.Duration // as short as it was; 0: there is no doubt
	next  time.Time     // when the next try begins
	alone bool          // the last one found nobody else on the line
	// What the shortest round trip of the last looks (stands) was in the last while
	// before a try, with next to nothing of the copy's on the line, in seconds:
	// usually, and so much it moves. n: at so many looks.
	mean, dev, n float64
}

// lineTry finds out why: the copy may send half of its best, with moments in it.
type lineTry struct {
	runs   bool
	n      int     // moments so far
	others int     // of them, those that showed that others send
	sum    float64 // the shortest round trip of each, together, in seconds
}

type lineLook struct {
	at   time.Time
	sent int64
	// rtt: what the system says of the round trip; least: the shortest one that
	// it knows of, 0: it does not say.
	rtt, least time.Duration
	// full: up to now, the time in which a write waited for the system, which has
	// enough of the copy's to send.
	full time.Duration
}

// floor: the least the copy may send.
func (j *lineJudge) floor() float64 { return math.Max(j.best*j.how.keep(), lineLeast) }

// room: the queue that is let be. A copy for which a machine stands still lets
// more be, so the other copies on the line give way to it.
func (j *lineJudge) room() time.Duration {
	has := math.Max(lineLeast, math.Min(j.has, 10*lineMid))
	d := lineRoom + time.Duration(float64(lineEven)*math.Log10(lineMid/has))
	if j.how == GiveHalf {
		d += lineRoom
	}
	if more := 2*j.shaky - lineRoom/2; more > 0 {
		d += more
	}
	return d
}

// look goes by what was sent up to now and the round trip that the system
// knows of.
func (j *lineJudge) look(l lineLook) {
	if j.near || l.rtt <= 0 || l.rtt > time.Minute {
		return
	}
	if l.rtt < lineFar || l.least > 0 && l.least < lineFar {
		*j = lineJudge{how: j.how, near: true, gave: j.gave, total: j.total}
		return
	}
	if j.rate == 0 {
		j.rate, j.next = lineStart, l.at.Add(lineHush)
		if j.late {
			j.next = l.at // its own queue may be all that it sees
		}
		if j.known { // an earlier connection knew it
			j.rate = math.Max(j.best/2, lineStart)
		}
	}
	if j.base == 0 {
		j.base = l.rtt
	}
	last := lineLook{}
	if k := len(j.looks); k > 0 {
		last = j.looks[k-1]
	}
	j.looks = append(j.looks, l)
	if l.at.Sub(last.at) > lineIdle {
		j.fresh()
		return
	}
	if k := len(j.looks); k >= 3 {
		// A queue gets longer or shorter evenly.
		uneven := l.rtt - 2*last.rtt + j.looks[k-3].rtt
		if uneven < 0 {
			uneven = -uneven
		}
		j.seen = math.Min(j.seen+1, 50)
		j.shaky += time.Duration(float64(uneven-j.shaky) / j.seen)
	}
	if j.watches(l.at) {
		d, x := &j.doubt, j.stands().Seconds()
		if d.n++; d.n == 1 {
			d.mean, d.dev = x, 0
		}
		d.mean += (x - d.mean) / d.n
		d.dev += (math.Abs(x-d.mean) - d.dev) / d.n
	}
	j.begins(l.at)
	j.quiet(l.rtt)
	if j.moment(l.at, l.rtt) {
		j.fresh()
		return
	}
	for back := l.at.Add(-lineBack - 2*j.base); len(j.looks) > 3 && j.looks[1].at.Before(back); {
		j.looks = j.looks[1:]
	}
	if len(j.looks) >= 3 {
		j.judge()
	}
}

// fresh forgets all looks but the last one.
func (j *lineJudge) fresh() { j.looks = append(j.looks[:0], j.looks[len(j.looks)-1]) }

// stands: the shortest round trip of the last looks.
func (j *lineJudge) stands() time.Duration {
	d := j.looks[0].rtt
	for _, l := range j.looks {
		if l.rtt < d {
			d = l.rtt
		}
	}
	return d
}

// judge sets the rate by the last looks.
func (j *lineJudge) judge() {
	first, before, last := j.looks[0], j.looks[len(j.looks)-2], j.looks[len(j.looks)-1]
	took := last.at.Sub(before.at)
	// The queue got so much longer in this time: so much more was sent than
	// arrived, by all together.
	t := last.at.Sub(first.at).Seconds()
	grew := math.Max(-0.5, math.Min(1, (last.rtt-first.rtt).Seconds()/t))
	came := float64(last.sent-first.sent) / t / (1 + grew)
	j.has = came
	j.total += took
	switch least := j.rate <= j.floor(); {
	case came > j.best:
		// Not at once: after a standstill much gets through in one go.
		j.best += (came - j.best) * math.Min(1, took.Seconds()/lineProof.Seconds())
	case !least:
		j.best *= math.Pow(0.5, took.Seconds()/lineHalf.Seconds())
	case last.full-before.full > took/2 && j.how == GiveWay:
		// Not even the least gets through: the line is a slower one now.
		j.best = came / 2 / j.how.keep()
	}
	over, stood, room := last.rtt-j.base, j.stands()-j.base, j.room()
	looks := took.Seconds() / lineEvery.Seconds()
	settle := lineSettle + 3*j.base.Seconds() // what is changed shows after a round trip
	switch {
	case stood > room:
		j.known = true
		j.rate = math.Min(j.rate, came*(1-(stood-room).Seconds()/settle))
	case over > room:
		// It may be gone in a moment. Until that is known it is not to get longer.
		if before.rtt-j.base > room {
			j.rate = math.Min(j.rate, came)
		}
	case j.known && over > room/4:
		j.rate = came * (1 + (room-over).Seconds()/settle)
	default:
		by := lineFirst
		if j.known {
			by = lineMore
		}
		// Not without end where the source holds it up.
		j.rate = math.Min(j.rate*math.Pow(by, looks), math.Max(j.rate, 4*came))
	}
	j.rate = math.Max(j.rate, j.floor())
	if j.try.runs {
		j.rate = j.half()
		j.less = j.has < 0.8*j.rate && last.full-before.full > took/3
	}
	if stood > room && j.rate < j.best/2 {
		j.gave += took
	}
}

// quiet takes a round trip that is shorter than what was known for the one of
// the quiet line.
func (j *lineJudge) quiet(rtt time.Duration) {
	if j.try.runs {
		return // what goes out of the queue in its moments is the copy's own
	}
	if d := &j.doubt; d.old > 0 && rtt-d.old <= j.room()/4 {
		j.base, *d = d.old, lineDoubt{}
	}
	if j.doubt.alone {
		return // it goes by what the moments show
	}
	if rtt < j.base {
		j.base = rtt
	}
}

// beat is the next full d of the clock after t.
func beat(t time.Time, d time.Duration) time.Time {
	return t.Add(d - time.Duration(t.UnixNano()%int64(d)))
}

// moment: next to nothing is sent just now, for the quiet line to be seen.
func (j *lineJudge) moment(now time.Time, rtt time.Duration) bool {
	if j.till.IsZero() {
		if now.Before(j.next) {
			return false
		}
		j.was, j.before, j.least = j.rate, rtt, rtt
		little := j.floor()
		if j.try.runs {
			little = math.Max(j.half()/5, lineLeast)
		}
		j.rate = math.Min(j.rate, little)
		// As long as the system needs to take note of it: some thirty packets.
		wait := 3*rtt + lineEvery + time.Duration(48<<10/j.rate*float64(time.Second))
		if j.how == GiveHalf {
			wait += lineBack // the copies that give way to this one send so little that they see it late
		}
		if wait > 2*time.Second {
			wait = 2 * time.Second
		}
		j.till = now.Add(wait)
		return true
	}
	if rtt < j.least {
		j.least = rtt
	}
	if now.Before(j.till) {
		return true
	}
	j.rate, j.till, j.next = j.was, time.Time{}, beat(now, lineBeat)
	if j.try.runs {
		j.next = beat(now, lineTick)
		if j.shows(); j.try.others > lineTries/2 || j.try.n-j.try.others > lineTries/2 {
			j.tried(now)
		}
		return true
	}
	longer, still := j.least-j.base, j.before-j.least < j.room()/4
	switch d := &j.doubt; {
	case still && (d.old == 0 && longer > j.room()/4 || d.alone && longer > j.sways()):
		*d = lineDoubt{old: j.base}
	case d.alone:
		j.base += longer / 4
	}
	return true
}

// sways: the round trip gets so much longer and shorter with what fills the other
// direction and with the queue of the copy.
func (j *lineJudge) sways() time.Duration {
	return j.room() + time.Duration(2*j.doubt.dev*float64(time.Second))
}

// watches: the copy keeps back, and what the round trip is then is noted.
func (j *lineJudge) watches(now time.Time) bool {
	return j.doubt.old > 0 && !j.doubt.alone && !j.try.runs && !now.Before(j.doubt.next.Add(-lineWatch))
}

// shows: what a moment of a try says.
func (j *lineJudge) shows() {
	t, d := &j.try, &j.doubt
	before, least, less := j.before.Seconds(), j.least.Seconds(), (lineLess + j.shaky/2).Seconds()
	switch {
	case j.least-d.old <= j.room()/4:
		t.others = lineTries // the quiet line of old is there: it was others, and they may be gone
	case j.less && before < d.mean+2*d.dev+j.room().Seconds():
		// The line does not take the half. It is not that it takes less than it did: the
		// queue would be the copy's then, and longer.
		t.others++
	case before-least > less && d.mean-least > less:
		t.others++ // they had made room for the copy
	}
	t.n++
	t.sum += least
}

// half: what the copy may send in a try.
func (j *lineJudge) half() float64 { return math.Max(j.best/2, lineLeast) }

// begins: a try, when it is due.
func (j *lineJudge) begins(now time.Time) {
	d := &j.doubt
	if d.old == 0 || j.try.runs || now.Before(d.next) || !j.till.IsZero() {
		return
	}
	if !d.alone && d.n < lineLooks { // not looked at yet, or there was nothing to send
		d.n, d.next = 0, beat(now.Add(lineWatch), lineSoon)
		return
	}
	j.try, j.less, j.next = lineTry{runs: true}, false, beat(now, lineTick)
}

// tried: a try is over.
func (j *lineJudge) tried(now time.Time) {
	t, d, every := j.try, &j.doubt, lineTrust
	alone := t.others <= lineTries/2
	if alone != d.alone {
		every = lineAgain
	}
	j.try, d.alone, d.n, d.next = lineTry{}, alone, 0, beat(now.Add(lineWatch), every)
	if alone {
		// Not longer than it was before: a line that takes less now still has a queue of
		// the copy's in the moments.
		j.base = time.Duration(math.Min(t.sum/float64(t.n), d.mean) * float64(time.Second))
		return
	}
	j.base = d.old
}

// linesKnown: what a connection of this program last knew of the way to an
// address, for the next one: a copy of what changed is over before it would
// have found out how much the line takes.
var linesKnown struct {
	sync.Mutex
	at map[string]lineSeen
}

type lineSeen struct {
	base  time.Duration
	best  float64
	doubt lineDoubt
}

// lineWay holds a connection's writes to what the judge says, and to a limit
// that a person gave.
type lineWay struct {
	to  string // the other end's address
	rtt func() (now, least time.Duration, ok bool)
	mu  sync.Mutex
	j   *lineJudge // nil: no giving way
	max float64    // bytes a second, 0: none
	// next: when the next piece may go. asked: when the round trip was asked for.
	next, asked time.Time
	sent        int64
	turn        time.Duration // the time in which a write waited for its turn
	held        time.Duration // of it, because of max ...
	byMax       bool          // ... which is why the last one waits
	full        time.Duration // see lineLook
	// unsent tells the system how much of what it takes it may leave unsent, 0: as much as
	// it likes; nil: it cannot be told. ahead: what it was told last.
	unsent func(most int)
	ahead  int
	// What a judge had counted that is not asked any more: LineShare only grows.
	gave, total time.Duration
}

// allowed: bytes a second, 0: as it comes.
func (w *lineWay) allowed() float64 {
	r := w.max
	if w.j != nil && !w.j.near && w.j.rate > 0 && (r == 0 || w.j.rate < r) {
		r = w.j.rate
	}
	return r
}

// piece says how many of n bytes may go now, or after which wait.
func (w *lineWay) piece(now time.Time, n int) (int, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.allowed()
	if r <= 0 {
		return n, 0
	}
	w.byMax = r == w.max
	if d := w.next.Sub(now); d > 0 {
		return 0, d
	}
	if m := math.Max(r*linePiece.Seconds(), lineSmall); float64(n) > m {
		n = int(m)
	}
	if at := now.Add(-lineBurst); w.next.Before(at) {
		w.next = at
	}
	w.next = w.next.Add(time.Duration(float64(n) / r * float64(time.Second)))
	return n, 0
}

// waited: a write waited for its turn, or for the system.
func (w *lineWay) waited(turn, full time.Duration) {
	w.mu.Lock()
	w.turn += turn
	if w.byMax {
		w.held += turn
	}
	w.full += full
	w.mu.Unlock()
}

// wrote: n bytes were taken by the system.
func (w *lineWay) wrote(now time.Time, n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent += int64(n)
	if w.j == nil || w.j.near || now.Sub(w.asked) < lineEvery {
		return
	}
	w.asked = now
	if rtt, least, ok := w.rtt(); ok {
		w.j.look(lineLook{at: now, sent: w.sent, rtt: rtt, least: least, full: w.full})
	}
	w.little()
}

// little: what the system has taken goes out as TCP likes, whatever the judge says since. So
// there is to be little of it as long as the connection gives way.
func (w *lineWay) little() {
	most := 0
	if w.j != nil && !w.j.near && w.j.rate > 0 {
		most = int(math.Max(w.allowed()*lineAhead.Seconds(), lineUnsent))
	}
	if w.unsent == nil || most > 0 && most > w.ahead*3/4 && most < w.ahead*4/3 || most == w.ahead {
		return
	}
	w.ahead = most
	w.unsent(most)
}

// lineSleep: a variable for the tests.
var lineSleep = time.Sleep

// write hands p to put in pieces.
func (w *lineWay) write(put func([]byte) (int, error), p []byte) (done int, err error) {
	for {
		begun := time.Now()
		n, wait := w.piece(begun, len(p)-done)
		if wait > 0 {
			lineSleep(wait)
			w.waited(time.Since(begun), 0) // a machine at work wakes up later than asked
			continue
		}
		m, err := put(p[done : done+n])
		done += m
		if err != nil {
			return done, err
		}
		now := time.Now()
		w.waited(0, now.Sub(begun))
		w.wrote(now, m)
		if done == len(p) {
			return done, nil
		}
	}
}

// recall takes what an earlier connection knew of the line, and remember keeps
// what this one knows for the next.
func (w *lineWay) recall() {
	linesKnown.Lock()
	defer linesKnown.Unlock()
	if s, ok := linesKnown.at[w.to]; ok {
		w.j.base, w.j.best, w.j.known, w.j.doubt = s.base, s.best, true, s.doubt
	}
}

func (w *lineWay) remember() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.keep()
}

// keep is remember, with w.mu held.
func (w *lineWay) keep() {
	if w.j == nil || w.j.near || !w.j.known {
		return
	}
	linesKnown.Lock()
	defer linesKnown.Unlock()
	if linesKnown.at == nil {
		linesKnown.at = map[string]lineSeen{}
	}
	s := lineSeen{base: w.j.base, best: w.j.best, doubt: w.j.doubt}
	s.doubt.n = 0 // the next one looks for itself
	linesKnown.at[w.to] = s
}

// share is ShareLine for a connection that has a way. late: it has sent already.
func (w *lineWay) share(how Manner, most int64, late bool) {
	w.mu.Lock()
	w.max = math.Max(float64(most), 0)
	begins := false
	switch {
	case how == TakeAll || w.rtt == nil:
		if w.j != nil {
			w.keep()
			w.gave, w.total, w.j = w.j.gave, w.j.total, nil
			w.little()
		}
	case w.j == nil:
		w.j, begins = &lineJudge{how: how, late: late, gave: w.gave, total: w.total}, true
		w.recall()
		w.asked = time.Time{}
	default:
		w.j.how = how
	}
	w.mu.Unlock()
	if begins {
		w.wrote(time.Now(), 0) // the line is quiet yet, unless it is late
	}
}

// ShareLine says how the writes of this connection share the line from now on,
// and how many bytes a second they take at the most (0: no limit). Where the
// system does not say how long a round trip takes only the limit holds. For the
// end that sends the data: before it does, and again whenever that is to be
// another way, by one goroutine at a time.
func (c *Conn) ShareLine(how Manner, most int64) {
	if c.dl == nil {
		return
	}
	late := c.dl.shared
	c.dl.shared = true
	w := c.dl.way.Load()
	if w == nil {
		w = &lineWay{}
		if tc := tcpConnOf(c.dl.Conn); tc != nil {
			w.rtt, w.unsent = roundTrip(tc), func(most int) { setUnsent(tc, most) }
			w.to, _, _ = net.SplitHostPort(tc.RemoteAddr().String())
		}
		if most <= 0 && (how == TakeAll || w.rtt == nil) {
			return
		}
	}
	w.share(how, most, late)
	c.dl.way.Store(w)
}

// RoundTrip is the shortest round trip that the system has seen on the TCP connection
// under c, of late: how far the other end is. 0: it does not say.
func RoundTrip(c net.Conn) time.Duration {
	tc := tcpConnOf(c)
	if tc == nil {
		return 0
	}
	ask := roundTrip(tc)
	if ask == nil {
		return 0
	}
	now, least, _ := ask()
	if least > 0 {
		return least
	}
	return now
}

// LineShare is what ShareLine did so far.
type LineShare struct {
	How Manner // as ShareLine was told
	// Gives: the other end is at another site, so the connection gives way
	// where others need the line.
	Gives bool
	// Turn: the time in which a write waited for its turn, because of the
	// others or of the limit; Held: because of the limit.
	Turn, Held time.Duration
	// Gave: the time in which it left the line to others, of Total.
	Gave, Total time.Duration
	Quiet, Now  time.Duration // the round trip: of the quiet line, and at the last look
	Rate, Best  float64       // bytes a second: what may be sent now, and what got through at the most of late
}

// LineShare: see there.
func (c *Conn) LineShare() (s LineShare) {
	if c.dl == nil {
		return s
	}
	w := c.dl.way.Load()
	if w == nil {
		return s
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	s.Turn, s.Held, s.Gave, s.Total = w.turn, w.held, w.gave, w.total
	if j := w.j; j != nil {
		s.How, s.Gave, s.Total = j.how, j.gave, j.total
	}
	if j := w.j; j != nil && !j.near && j.rate > 0 {
		s.Gives, s.Quiet, s.Rate, s.Best = true, j.base, j.rate, j.best
		if k := len(j.looks); k > 0 {
			s.Now = j.looks[k-1].rtt
		}
	}
	return s
}
