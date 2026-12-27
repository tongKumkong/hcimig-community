package transfer

// What the machine's own writes feel while its disk is read (ReadPace).
//
// The small reads of a pace do not show it. A disk scheduler may serve reads at
// once and let writes wait: with Linux' cfq, on a disk that takes one request at a
// time, a program's flushed write of 4 KiB took more than six minutes beside a copy
// that read 51 MB/s, and a database confirmed nothing for as long (2026-12-25).
// How long the writes take does not show it either: a machine that writes out much
// at once lets its writes wait for each other, copy or no copy.
//
// So the same writes are looked at twice, a moment apart: beside the copy, and
// while it stands still. When they come much faster without it, and each has to wait
// clearly longer than the small reads do (writeRoom), both once more, right away:
// somebody may have begun to write just then. When that says the same, the copy gives
// way. It asks for less at once, and it stands still after each stretch of reading,
// longer each time, until the writes come about as fast as without it. (A rest after
// each single read is not enough: a scheduler keeps the disk idle for some
// milliseconds for the next read of who has just read.) Then it tries, step by step,
// with less.
//
// It keeps a quarter of its best speed (paceFloor) unless one write waits far longer
// because of it, and then a sixteenth of the time. And where the writes wait long but
// come no faster without it, the storage is slow for everybody: the copy keeps a
// quarter of the time, or it would crawl for as long as the storage is slow and help
// nobody.

import (
	"fmt"
	"math"
	"time"

	"hcimig/internal/trace"
)

// paceBreaks: how long the copy stands still after a stretch of reading, in the
// times which that took. The last one leaves it a sixteenth of the time.
var paceBreaks = []float64{0, 1, 3, 7, 15}

const (
	paceHeldUp     = 2                      // so many times faster without the copy: it holds the writes up
	paceHeldTwice  = 1.5                    // and so many, in two looks one after the other
	paceHeldSlow   = 1.25                   // and so many where they wait long, copy or no copy: as far as a quarter of the time
	paceHeldFar    = 4                      // so many: down to a quarter of the time at once
	paceQuarter    = 2                      // that level of paceBreaks
	paceFewest     = 6                      // writes that say something
	paceWriteRoom  = 2 * time.Millisecond   // on a quicker disk writes count as if each took this long
	paceWriteSlow  = 100 * time.Millisecond // writes that take longer than this without the copy: slow storage
	paceBreath     = 40 * time.Millisecond  // the least that the copy stands still: well over what a scheduler waits for it
	paceBreathMost = 250 * time.Millisecond
	paceBreakMost  = 2 * time.Second // the longest after one stretch (a disk that hangs)
	paceLookShare  = 20              // looks that find nothing to change cost one part in so many of the time
)

// paceFlow is what became of the writes to a disk in one stretch of time.
type paceFlow struct {
	secs    float64
	writes  float64       // finished
	took    time.Duration // each of them, on the average, from when it was handed over
	waiting bool          // some were not finished at the end of it
}

func paceFlowOf(from, to paceLoad) paceFlow {
	if !from.timed || !to.timed || to.writes < from.writes { // (a count of 32 bits began anew)
		return paceFlow{}
	}
	f := paceFlow{secs: to.at.Sub(from.at).Seconds(), writes: float64(to.writes - from.writes), waiting: to.waiting > 0}
	if f.writes > 0 {
		f.took = time.Duration(float64(to.writeMS-from.writeMS) / f.writes * float64(time.Millisecond))
	}
	return f
}

// each: so many are done in a second.
func (f paceFlow) each() float64 {
	if f.secs <= 0 {
		return 0
	}
	return f.writes / f.secs
}

// slow: the writes wait long.
func (f paceFlow) slow() bool { return f.waiting && f.took >= paceWriteSlow }

// heldUp: how many times faster the writes come while the copy stands still (off)
// than beside it (on), or how many times sooner one of them is done, and how much longer
// each waits for that: from the end of one to the end of the next, or as the system
// counts it (a flush is not in its count everywhere). Each of the two is taken for
// itself, and counts when that is more than room: a program that writes less just now is
// not held up. Where fewer than half as many come, that counts whatever room says: a
// program that writes one after the other gets half as much done. x 0: neither does, or
// next to nothing was written.
func heldUp(on, off paceFlow, room time.Duration) (x float64, more time.Duration) {
	if off.writes < paceFewest || on.secs <= 0 || off.secs <= 0 {
		return 0, 0
	}
	beside, without := time.Duration(on.secs/(on.writes+1)*1e9), time.Duration(off.secs/off.writes*1e9)
	if d := beside - without; d > room || beside >= paceHeldUp*atLeast(without, paceWriteRoom) {
		x, more = float64(beside)/float64(without), d
	}
	if d := on.took - off.took; on.writes >= paceFewest && d > room {
		if s := float64(on.took) / float64(atLeast(off.took, paceWriteRoom)); s > x {
			x = s
		}
		if d > more {
			more = d
		}
	}
	return x, more
}

// askAgain: after n comparisons right one after the other, in which the writes came at least
// x times faster without the copy, another one has to say so as well. Somebody may have begun
// to write just then. And where few writes are done without the copy (off), a third one has to:
// they may have come together by chance, and the copy would stand still for a machine that has
// hardly anything to write.
func askAgain(n int, x float64, off paceFlow) bool {
	if off.slow() {
		return n == 1 && x >= paceHeldSlow
	}
	return x >= paceHeldTwice && (n == 1 || n == 2 && off.writes < 2*paceFewest)
}

func atLeast(d, least time.Duration) time.Duration {
	if d < least {
		return least
	}
	return d
}

// writeGuard decides how long the copy stands still, from one comparison to the next.
// It knows no disk, so that the tests can show it any.
type writeGuard struct {
	level int           // index into paceBreaks
	since time.Time     // it has been that
	keep  time.Duration // so long before less is tried
	trial bool          // it was made less, and no comparison has said yet whether that will do
	each  float64       // so many writes a second come when they are not held up: the most that two looks in a row found
	last  float64       // and the last look
	fewer int           // so many looks in a row found clearly fewer
}

// held: the writes come faster without the copy; much: far faster. each: so many come in a
// second beside it.
func (g *writeGuard) held(much bool, each float64, now time.Time, tm paceTimes) {
	if !g.trial || g.fewer > 1 { // nothing is known of the program yet, or it was wrong
		g.each, g.last = each, 0
	}
	g.fewer = 0
	switch {
	case g.trial:
		g.level++ // back to where they were not held up
		if g.keep *= 2; g.keep > tm.keepMost {
			g.keep = tm.keepMost
		}
	case much && g.level < paceQuarter:
		g.level = paceQuarter
	case g.level < len(paceBreaks)-1:
		g.level++
	}
	g.trial, g.since = false, now
}

// fine: they come about as fast beside the copy, each of them in a second. least: the level
// that it may come down to. Less is tried after a while, and at once when two looks in a row
// find clearly fewer writes than there were: the program has ended, or does something else.
// (How many there were does not go by one look. That may find what had piled up beside the
// copy, and a program that goes on as before would be held up again and again.)
func (g *writeGuard) fine(each float64, now time.Time, tm paceTimes, least int) {
	if g.trial {
		g.trial, g.keep = false, tm.keepLevel
	}
	g.each, g.last = math.Max(g.each, math.Min(each, g.last)), each
	if g.fewer++; g.level == 0 || each*paceHeldTwice > g.each {
		g.fewer = 0
	}
	if g.level > least && (g.fewer > 1 || now.Sub(g.since) >= g.keep) {
		g.level, g.trial, g.since = g.level-1, true, now
	}
}

// may: a read of the copy may begin (p.mu held, and one does when it may).
func (p *ReadPace) may(now time.Time) bool {
	r := paceBreaks[p.g.level]
	if r > 0 && !p.burst.IsZero() && p.running == 0 && now.Sub(p.burst) >= p.stretch(r) {
		p.breathe(r)
	}
	if p.held || p.running >= paceSteps[p.c.step].reads || now.Before(p.from) {
		return false
	}
	if r == 0 {
		p.burst = time.Time{}
		return true
	}
	if p.burst.IsZero() {
		p.burst = now
	}
	return now.Sub(p.burst) < p.stretch(r)
}

// stretch: how long the copy reads before it stands still for r times as long.
func (p *ReadPace) stretch(r float64) time.Duration {
	b := atLeast(4*p.usual, paceBreath) // room for some writes, one after the other
	if b > paceBreathMost {
		b = paceBreathMost
	}
	return time.Duration(float64(b) / r)
}

// breathe ends a stretch of reading: nobody begins for r times as long as it took
// (p.mu held; no read is under way).
func (p *ReadPace) breathe(r float64) {
	d := time.Duration(r * float64(p.ended.Sub(p.burst)))
	if d > paceBreakMost {
		d = paceBreakMost
	}
	p.cycle = p.ended.Sub(p.burst) + d
	p.burst = time.Time{}
	p.rest(p.ended.Add(d))
}

// rest: no read begins before until (p.mu held).
func (p *ReadPace) rest(until time.Time) {
	if !until.After(p.from) {
		return
	}
	p.from = until
	time.AfterFunc(time.Until(until), func() {
		p.mu.Lock()
		p.give()
		p.mu.Unlock()
	})
}

// beside: the writes beside the copy, up to now: of the last second or some more.
func (p *ReadPace) beside(now paceLoad) paceFlow {
	for i := len(p.marks) - 1; i >= 0; i-- {
		if m := p.marks[i]; now.at.Sub(m.at) >= p.tm.judge {
			return paceFlowOf(m, now)
		}
	}
	return paceFlow{}
}

// watch looks at the writes while the copy stands still: until enough of them are
// done to say something, or nobody writes. It also returns the last count. It does
// not look when there is nothing to compare with, or nobody has written for a while.
func (p *ReadPace) watch(from paceLoad, on paceFlow, still func() bool) (off paceFlow, end paceLoad) {
	end = from
	if on.secs == 0 || on.writes == 0 && from.waiting == 0 && from.at.Sub(p.wrote) > p.tm.others {
		return off, end
	}
	for still() {
		time.Sleep(p.tm.blink)
		l := p.loadNow()
		if !l.timed {
			break
		}
		off, end = paceFlowOf(from, l), l
		if d := end.at.Sub(from.at); d >= p.tm.watchMost || d >= p.tm.watch && (off.writes >= paceFewest || off.writes == 0 && !off.waiting) {
			break
		}
	}
	return off, end
}

// compare goes on with a look at the writes (on, off, end) that began at from, and
// draws the conclusion.
func (p *ReadPace) compare(from time.Time, on, off paceFlow, end paceLoad) {
	if !end.timed {
		// Nothing is known of the writes: the system does not count them, the
		// copy's reads took so long that no look came about, or they are looked at for all
		// disks together.
		p.mu.Lock()
		if p.gap *= 2; !p.last.timed || p.gap > p.tm.look {
			p.gap = p.tm.look
		}
		p.nextLook = from.Add(p.gap)
		p.mu.Unlock()
		return
	}
	still := time.Since(from)
	p.mu.Lock()
	room, _ := p.writeRoom(off)
	p.mu.Unlock()
	x, more := heldUp(on, off, room)
	for n := 1; askAgain(n, x, off); n++ {
		p.mu.Lock()
		d := 2 * p.tm.watch
		if p.g.level > 0 && d < 3*p.cycle {
			d = 3 * p.cycle
		}
		p.mu.Unlock()
		select {
		case <-p.quit:
			return
		case <-time.After(d):
		}
		p.whileStill(func(still func() bool) {
			now := p.loadNow()
			on = paceFlowOf(end, now)
			off, end = p.watch(now, on, still)
		})
		y := 0.0
		if y, more = heldUp(on, off, room); y < x {
			x = y
		}
	}
	p.mu.Lock()
	say := p.heed(time.Now(), still, x, more, on, off)
	if p.marks = p.marks[:0]; end.timed {
		p.marks = append(p.marks, end)
	}
	p.mu.Unlock()
	if say != nil {
		say()
	}
}

// heeds draws the conclusion of a look at the writes to all disks of the machine, made while
// this one was read (sidewrite.go). nil: nobody writes. again: the next one is to come soon.
func (p *ReadPace) heeds(now time.Time, l *sideLook) (again bool) {
	if p == nil {
		return false
	}
	p.mu.Lock()
	if l == nil || !p.o.Yield { // it goes another way since that look
		p.noWrites()
		p.mu.Unlock()
		return false
	}
	say := p.heed(now, l.still, l.x, l.more, l.on, l.off)
	again = p.gap <= p.tm.first
	p.mu.Unlock()
	if say != nil {
		say()
	}
	return again
}

// noWrites: there is nobody to stand still for (p.mu held).
func (p *ReadPace) noWrites() {
	p.g.level, p.g.trial, p.c.stands = 0, false, 0
	p.holds, p.doubt = false, false
}

// writeRoom: how much longer a write may take because of the copy: as much as a small
// read of the same disk (paceRoom), or more where the writes are the slower ones, and
// on top of what the small reads wait. That was weighed against the speed already
// (paceJudge.place): a disk that serves whoever comes first lets both wait as long, and
// the copy would give way twice for one thing. But no more than the most that a small
// read may wait: what is known of them must not hide writes that starve. far: far
// longer than room (p.mu held).
func (p *ReadPace) writeRoom(off paceFlow) (room, far time.Duration) {
	room, far = paceRoom(atLeast(off.took, p.mean()))
	if paceSteps[p.c.step].reads == 1 {
		reads := time.Duration(p.c.cost(p.c.step, p.c.rest, p.c.hurts))
		if reads > 2*far {
			reads = 2 * far
		}
		room, far = room+reads, far+reads
	}
	return room, far
}

// heed changes the pace when the writes are held up, or are no longer (p.mu held);
// x, more: heldUp; still: how long the look held the copy up. It returns what is to be
// said, or nil.
func (p *ReadPace) heed(now time.Time, still time.Duration, x float64, more time.Duration, on, off paceFlow) (say func()) {
	if p.over {
		return nil
	}
	if off.writes >= paceFewest {
		p.usual = off.took
	}
	step, level, slow := p.c.step, p.g.level, off.slow()
	each := paceFlow{secs: on.secs + off.secs, writes: on.writes + off.writes}.each()
	_, far := p.writeRoom(off)
	held := x >= paceHeldUp || x >= paceHeldTwice && p.doubt || slow && x >= paceHeldSlow && level < paceQuarter
	p.holds, p.doubt = held, !held && x >= paceHeldTwice
	switch {
	case held:
		p.gaveWay++
		one := paceStepFor(1)
		much := x >= paceHeldFar && more > far
		if step > one && level == 0 && !much {
			p.c.step = paceHalf(step)
		} else {
			if step > one {
				p.c.step = one
			}
			p.g.held(much, on.each(), now, p.tm)
		}
		if more <= paceRoomFar {
			for p.c.step < step && !p.c.keeps(p.c.step, 0) {
				p.c.step++
			}
			for p.g.level > level && !p.c.keeps(p.c.step, paceBreaks[p.g.level]) {
				p.g.level--
			}
		}
		if p.c.polite > p.c.step {
			p.c.polite = p.c.step
		}
		if p.c.try, p.c.gave = false, true; step > one {
			p.c.failed()
		}
		if x > p.heldMost {
			p.heldMost = x
		}
	case off.secs > 0 && slow:
		p.g.fine(each, now, p.tm, paceQuarter)
	case off.secs > 0:
		p.g.fine(each, now, p.tm, 0)
	}
	p.c.stands = paceBreaks[p.g.level]
	if p.c.step != step || p.g.level != level || p.g.trial || p.doubt || p.g.fewer == 1 {
		p.gap = p.tm.first
	} else if p.gap *= 2; p.gap > p.tm.look {
		p.gap = p.tm.look
	}
	p.lookAgain = now
	if p.gap > p.tm.first {
		p.lookAgain = now.Add(paceLookShare * still)
	}
	if p.nextLook = now.Add(p.gap); p.nextLook.Before(p.lookAgain) {
		p.nextLook = p.lookAgain
	}
	p.give()
	first := held && !p.saidHeld || !held && slow && !p.saidSlow
	if p.o.Say == nil || !first && (!held || now.Sub(p.told) < paceTellEvery) {
		return nil
	}
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	a := func(f paceFlow) float64 { return trace.Round(f.each(), 1) }
	f := map[string]interface{}{"writes_per_s": a(on), "writes_per_s_without": a(off), "write_ms": ms(on.took), "write_ms_without": ms(off.took),
		"reads_at_once": paceSteps[p.c.step].reads, "read_kb": paceSteps[p.c.step].bytes >> 10, "breaks": paceBreaks[p.g.level],
		"mb_per_s": inMB(p.c.gets())}
	msg := fmt.Sprintf("this machine's writes are held up by the copy (%s a second beside it, %s without; one takes %.1f ms, %.1f without)", trace.Num(a(on), 0), trace.Num(a(off), 0), ms(on.took), ms(off.took))
	switch {
	case !held:
		p.saidSlow = true
		msg = fmt.Sprintf("this machine's writes take %.0f ms while the copy stands still, too: the storage is slow for everybody, and the copy gives way no further for them than to a quarter of the time", ms(off.took))
	case first:
		p.saidHeld, p.told = true, now
		msg += ": the copy gives way"
		if gets := p.c.gets(); gets > 0 {
			msg += readsNow(gets)
		}
		msg += ". It reads less at once and stands still after each stretch of reading, until they come about as fast as without it. Set to full speed (Times and speed) it does not give way"
	default:
		p.told = now
		msg += fmt.Sprintf(": %d read(s) of %d KiB at once now, and %g times as long still as reading", paceSteps[p.c.step].reads, paceSteps[p.c.step].bytes>>10, paceBreaks[p.g.level])
	}
	return func() { p.o.Say(first, msg, f) }
}
