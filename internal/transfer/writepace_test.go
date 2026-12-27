package transfer

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The writes beside the copy and those without it are compared by how many are done
// in a second and by how long one takes. Few writes say nothing.
func TestPaceComparesWrites(t *testing.T) {
	ms := func(n float64) time.Duration { return time.Duration(n * float64(time.Millisecond)) }
	for _, c := range []struct {
		name    string
		on, off paceFlow
		x       float64
	}{
		{"a flushed write a second beside the copy, 16 without", paceFlow{secs: 5, writes: 7, took: ms(700)}, paceFlow{secs: 0.5, writes: 8, took: ms(60)}, 11.7},
		{"none is done beside the copy", paceFlow{secs: 2, waiting: true}, paceFlow{secs: 0.25, writes: 10, took: ms(500)}, 80},
		{"as many, and as quick", paceFlow{secs: 2, writes: 200, took: ms(1)}, paceFlow{secs: 0.25, writes: 25, took: ms(1)}, 1},
		{"as many, but each takes 5 ms longer", paceFlow{secs: 2, writes: 200, took: ms(6)}, paceFlow{secs: 0.25, writes: 25, took: ms(1)}, 3},
		{"as many on a quick disk, each a millisecond longer", paceFlow{secs: 2, writes: 2000, took: ms(1.2)}, paceFlow{secs: 0.25, writes: 250, took: ms(0.2)}, 1},
		{"as many, each a little longer on a slow disk", paceFlow{secs: 2, writes: 60, took: ms(36)}, paceFlow{secs: 0.25, writes: 8, took: ms(30)}, 1.2},
		{"writes that wait for each other, copy or not", paceFlow{secs: 2, writes: 600, took: ms(1650), waiting: true}, paceFlow{secs: 0.25, writes: 90, took: ms(1470), waiting: true}, 1.2},
		{"five writes", paceFlow{secs: 2}, paceFlow{secs: 0.25, writes: 5}, 0},
		{"nothing seen beside the copy yet", paceFlow{}, paceFlow{secs: 0.25, writes: 50}, 0},
	} {
		if x, _ := heldUp(c.on, c.off, -time.Hour); x < c.x*0.95 || x > c.x*1.05 {
			t.Errorf("%s: %.2f times, want %.1f", c.name, x, c.x)
		}
	}
	// One of the two measures says so many times faster, and the same one that each waits
	// longer than it may. Seen: 42 writes a second beside the copy and 59 without it, 4.0
	// and 1.7 ms each. That is less than twice as many, and only 2.3 ms longer.
	for _, c := range []struct {
		name    string
		on, off paceFlow
		x       float64
		more    time.Duration
	}{
		{"fewer were written just now", paceFlow{secs: 1, writes: 42, took: ms(4)}, paceFlow{secs: 1, writes: 59, took: ms(1.7)}, 1.37, ms(6.3)},
		{"each a little longer", paceFlow{secs: 1, writes: 200, took: ms(6)}, paceFlow{secs: 1, writes: 200, took: ms(1.7)}, 0, 0},
		{"each far longer", paceFlow{secs: 1, writes: 200, took: ms(14)}, paceFlow{secs: 1, writes: 200, took: ms(2)}, 7, ms(12)},
		{"fewer than half come, each not much longer than a small read may wait", paceFlow{secs: 1, writes: 160, took: ms(5.9)}, paceFlow{secs: 1, writes: 500, took: ms(1.9)}, 3.1, ms(4.2)},
		{"fewer than half on a quick disk", paceFlow{secs: 1, writes: 400, took: ms(2.4)}, paceFlow{secs: 1, writes: 2000, took: ms(0.4)}, 0, 0},
		{"none is done beside the copy", paceFlow{secs: 2, waiting: true}, paceFlow{secs: 0.25, writes: 10, took: ms(500)}, 80, ms(1975)},
	} {
		x, more := heldUp(c.on, c.off, ms(5))
		if x < c.x*0.95 || x > c.x*1.05 || more < c.more-ms(0.1) || more > c.more+ms(0.1) {
			t.Errorf("%s: %.2f times and %v longer, want %.1f and %v", c.name, x, more, c.x, c.more)
		}
	}
	// The kernel's count of the ms begins at 0 again after 32 bits.
	at := time.Now()
	f := paceFlowOf(paceLoad{timed: true, at: at, writes: 10, writeMS: 1<<32 - 100}, paceLoad{timed: true, at: at.Add(2 * time.Second), writes: 20, writeMS: 50, waiting: 3})
	if f != (paceFlow{secs: 2, writes: 10, took: 15 * time.Millisecond, waiting: true}) {
		t.Errorf("%+v", f)
	}
	// So does its count of the writes, on Windows and on Linux with 32 bits: that look
	// says nothing.
	f = paceFlowOf(paceLoad{timed: true, at: at, writes: 1<<32 - 5}, paceLoad{timed: true, at: at.Add(2 * time.Second), writes: 5})
	if f != (paceFlow{}) {
		t.Errorf("more writes than there can be: %+v", f)
	}
}

// A copy that holds up the writes gives them time until they are held up no
// longer, stays there, and now and then tries with less. When what held them up is
// over, it is back at all of the time.
func TestPaceGivesWritesTime(t *testing.T) {
	now, tm := time.Now(), paceEvery
	for _, c := range []struct {
		name       string
		hurt       float64 // how many times slower the writes get when all the time is the copy's
		low, share float64 // the least of the time that is the copy's, and the average
	}{
		{"cfq with one request at a time", 12, 0.24, 0.2},
		{"writes half as fast", 2.2, 0.24, 0.4},
		{"a disk on which any read holds the writes up", 200, 0.06, 0.06},
	} {
		g := writeGuard{keep: tm.keepLevel, since: now}
		took, low := 0.0, 1.0
		gap := tm.first
		const all = 1800
		at := now
		for at.Sub(now) < all*time.Second {
			share := 1 / (1 + paceBreaks[g.level])
			x := 1 + (c.hurt-1)*share
			if c.hurt < 100 {
				x = 1 / (1 - share*(1-1/c.hurt)) // nothing is done while the copy reads
			}
			was := g.level
			if x >= paceHeldUp {
				g.held(x >= paceHeldFar, 100, at, tm)
			} else {
				g.fine(100, at, tm, 0)
			}
			if gap *= 2; gap > tm.look {
				gap = tm.look
			}
			if g.level != was || g.trial {
				gap = tm.first
			}
			at = at.Add(gap)
			share = 1 / (1 + paceBreaks[g.level])
			took += share * gap.Seconds()
			if share < low {
				low = share
			}
		}
		if low < c.low || took/all < c.share || g.level == 0 {
			t.Errorf("%s: %.2f of the time at the least, %.2f on the average, level %d at the end", c.name, low, took/all, g.level)
		}
		for i := 0; i < 100 && (g.level > 0 || g.trial); i++ {
			at = at.Add(5 * time.Second)
			g.fine(100, at, tm, 0)
		}
		if g.level != 0 {
			t.Errorf("%s: level %d when nothing holds the writes up any more", c.name, g.level)
		}
	}
}

// What the copy does after a look: it gives way when the writes come twice as fast
// without it, or half as fast again in two looks one after the other. While they wait
// long whatever it does, it goes down to a quarter of the time where that helps a
// little, not further, and does not take more before that is over. All that is said
// is said once.
func TestPaceHeedsWrites(t *testing.T) {
	var said []string
	p := newReadPace(PaceConfig{Disk: &sharedDisk{}, Size: 1 << 30, Start: 1, Yield: true, Say: func(first bool, msg string, f map[string]interface{}) {
		if first {
			said = append(said, msg)
		}
	}})
	p.held = false
	now := time.Now()
	see := func(looks int, x float64, wait time.Duration) (level int) {
		off := paceFlow{secs: 0.25, writes: 40, took: wait, waiting: true}
		on := paceFlow{secs: 2, writes: 320, took: time.Duration(x * float64(wait)), waiting: true}
		for i := 0; i < looks; i++ {
			room, _ := p.writeRoom(off)
			x, more := heldUp(on, off, room)
			if say := p.heed(now, 250*time.Millisecond, x, more, on, off); say != nil {
				say()
			}
			now = p.nextLook
		}
		return p.g.level
	}
	const quick, usual, long = 2 * time.Millisecond, 20 * time.Millisecond, 700 * time.Millisecond
	for i, c := range []struct {
		looks int
		x     float64
		wait  time.Duration
		level int
	}{
		{20, 1, usual, 0},
		{1, 1.7, usual, 0},
		{1, 1.1, usual, 0},
		{2, 1.7, usual, 1},
		{1, 2.5, usual, 2},
		{40, 1, usual, 0},
		{40, 1, long, 0}, // slow for everybody
		{1, 1.3, long, 1},
		{1, 1.3, long, 2},
		{30, 1.3, long, 2},
		{2, 2.5, long, 4},
		{5, 2.5, long, 4},
		{40, 1.1, long, 2},
		{40, 1.1, usual, 0},
		{1, 9, usual, 2},
		{40, 1, usual, 0},
		{40, 3.4, quick, 0}, // several times as long, and still quick
		{1, 6, quick, 1},    // not far too long: half of the time first
		{40, 1.5, quick, 0},
	} {
		if got := see(c.looks, c.x, c.wait); got != c.level {
			t.Fatalf("%d. %d looks, %.1f times faster without the copy, each %v: level %d, want %d", i+1, c.looks, c.x, c.wait, got, c.level)
		}
	}
	if len(said) != 2 || !strings.Contains(said[0], "the copy gives way") || !strings.Contains(said[1], "slow for everybody") {
		t.Errorf("said %q", said)
	}
	// Nothing to change: the looks get rarer. More than one read at once is taken
	// back before the copy stands still.
	if see(20, 1, usual); p.gap != p.tm.look {
		t.Errorf("the next look after %v", p.gap)
	}
	p.c.step = paceStepFor(8)
	if level := see(1, 3, usual); level != 0 || paceSteps[p.c.step].reads != 4 {
		t.Errorf("level %d, %d reads at once", level, paceSteps[p.c.step].reads)
	}
	if level := see(1, 5, usual); level != 2 || paceSteps[p.c.step].reads != 1 {
		t.Errorf("far too slow: level %d, %d reads at once", level, paceSteps[p.c.step].reads)
	}
}

// So many comparisons have to say that the writes are held up: two, and three where few
// writes are done in a pause, which may have come together by chance.
func TestPaceComparesOnceMoreWhereFewAreWritten(t *testing.T) {
	quickPace(t)
	paceEvery.first, paceEvery.watch, paceEvery.watchMost, paceEvery.blink = time.Hour, 40*time.Millisecond, 80*time.Millisecond, time.Millisecond
	paceEvery.look, paceEvery.keepLevel, paceEvery.keepMost = time.Hour, time.Hour, time.Hour
	for _, c := range []struct {
		name   string
		pauses []uint64 // so many writes are done in each, and none beside the copy
		held   bool
	}{
		{"none", []uint64{0}, false},
		{"few, by chance", []uint64{8, 8, 0}, false},
		{"few, each time", []uint64{8, 8, 8}, true},
		{"many, by chance", []uint64{40, 0}, false},
		{"many", []uint64{40, 40}, true},
	} {
		var p *ReadPace
		var pause time.Time
		var l DiskLoad
		n, first := 0, false
		d := &sharedDisk{load: func() (DiskLoad, bool) {
			p.mu.Lock()
			at := p.seen // the copy has stood still since then
			p.mu.Unlock()
			if first = at != pause; first {
				pause, n = at, n+1
			} else if l.Waiting = 0; n <= len(c.pauses) && c.pauses[n-1] > 0 {
				l.Writes += c.pauses[n-1]
				c.pauses[n-1] = 0
			}
			return l, true
		}}
		l.Timed = true
		p = newReadPace(PaceConfig{Disk: d, Size: 1 << 40, Start: 1, Yield: true})
		p.held = false
		p.wrote, p.marks = time.Now(), []paceLoad{{timed: true, at: time.Now().Add(-time.Second)}}
		want := len(c.pauses)
		p.look()
		if held := p.g.level > 0; n != want || held != c.held {
			t.Errorf("%s: held up %v after %d comparisons, want %v after %d", c.name, held, n, c.held, want)
		}
	}
	few, many := paceFlow{secs: 0.25, writes: 11, took: 3 * time.Millisecond}, paceFlow{secs: 0.25, writes: 12, took: 3 * time.Millisecond}
	slow := paceFlow{secs: 1, writes: 7, took: 140 * time.Millisecond, waiting: true}
	for i, c := range []struct {
		n    int
		x    float64
		off  paceFlow
		want bool
	}{
		{1, 1.4, many, false}, {1, 1.6, many, true}, {2, 1.6, many, false},
		{2, 1.6, few, true}, {2, 1.4, few, false}, {3, 9, few, false},
		{1, 1.3, slow, true}, {1, 1.2, slow, false}, {2, 9, slow, false},
	} {
		if got := askAgain(c.n, c.x, c.off); got != c.want {
			t.Errorf("%d. %.1f times after %d comparisons, %.0f writes: another one %v, want %v", i+1, c.x, c.n, c.off.writes, got, c.want)
		}
		// A look at the writes to all disks asks as often while one is read, and three times beside several.
		s := &sideLook{rounds: c.n, sideHeld: sideHeld{x: c.x, off: c.off}}
		if s.sure(1) == c.want || s.sure(2) != (c.n == 3) {
			t.Errorf("%d. sure after %d comparisons: %v beside one disk, %v beside two", i+1, c.n, s.sure(1), s.sure(2))
		}
	}
}

// What was found of a program holds while it writes as much as then. When it ends, or
// writes half as much by itself, the copy stands still for less from the second look on, and
// not only a minute after its last try. A program that goes on as before is left in peace
// for that minute: what one look finds is not what it writes.
func TestPaceTriesLessWhenLessIsWritten(t *testing.T) {
	type look struct{ beside, without float64 } // so many writes a second come
	as, held := look{100, 100}, look{25, 60}
	for _, c := range []struct {
		name  string
		looks []look // once they are not held up any more; the last goes on
		soon  int    // the copy takes no more breaks two looks after this one; 0: it keeps to them
	}{
		{"it ends at once", []look{{0, 0}}, 1},
		{"it ends", []look{as, as, as, {0, 0}}, 4},
		{"half as many", []look{as, as, as, {50, 50}}, 4},
		{"it goes on", []look{as}, 0},
		{"it goes on, and at first there is what had piled up", []look{{200, 330}, as}, 0},
		{"four fifths", []look{as, as, {80, 80}}, 0},
		{"one look finds few by chance", []look{as, as, {30, 30}, as, {30, 30}, as}, 0},
		{"two pauses find few by chance", []look{as, as, {100, 40}, {100, 40}, as}, 0},
		{"half as many, and still held up with shorter breaks", []look{as, as, {50, 50}, {50, 50}, held, {50, 50}}, 0},
	} {
		p := newReadPace(PaceConfig{Disk: &sharedDisk{}, Size: 1 << 30, Start: 1, Yield: true})
		p.held = false
		now := time.Now()
		see := func(l look) {
			on, off := paceFlow{secs: 1, writes: l.beside, took: 3 * time.Millisecond}, paceFlow{secs: 0.25, writes: l.without / 4, took: 3 * time.Millisecond}
			x, more := heldUp(on, off, 0)
			if say := p.heed(now, 250*time.Millisecond, x, more, on, off); say != nil {
				say()
			}
			now = p.nextLook
		}
		for i := 0; i < 2; i++ {
			see(look{100, 330})
		}
		if p.g.level != 2 {
			t.Fatalf("%s: level %d at first", c.name, p.g.level)
		}
		p.g.keep = p.tm.keepMost // tries with less have failed
		from, n := now, 0
		for ; p.g.level > 0 && n < 50; n++ {
			i := n
			if i >= len(c.looks) {
				i = len(c.looks) - 1
			}
			if n+1 == c.soon {
				from = now
			}
			see(c.looks[i])
		}
		if took := now.Sub(from); c.soon > 0 && (n != c.soon+2 || took != 3*p.tm.first) || c.soon == 0 && took < p.tm.keepMost {
			t.Errorf("%s: no more breaks after %d looks, %v later", c.name, n, took)
		}
	}
}

// The program that wrote has ended, and another one goes on reading. Nobody asks for the
// writes then, and the copy stood still for nobody for as long as somebody read.
func TestPaceStandsStillForNobodyWhoReads(t *testing.T) {
	p := newReadPace(PaceConfig{Disk: &sharedDisk{}, Size: 1 << 40, Start: 1, Yield: true})
	now := time.Now()
	p.last = paceLoad{ok: true, timed: true, at: now}
	second := func(writes uint64) {
		now = now.Add(time.Second)
		p.load = p.last
		p.load.at, p.load.bytes, p.load.writes = now, p.load.bytes+1<<20, p.load.writes+writes
		p.reads, p.bytes = 100, 100<<20
		p.judge(now)
	}
	second(100)
	p.g.level, p.c.stands = 2, paceBreaks[2]
	for i := 0; i < 20; i++ {
		second(0)
	}
	if p.g.level != 2 {
		t.Errorf("level %d while it may just rest", p.g.level)
	}
	for i := 0; i < 20; i++ {
		second(0)
	}
	if p.g.level != 0 || p.c.stands != 0 || !p.c.others {
		t.Errorf("level %d, %.0f times as long as it reads, 40 s after the last write; somebody at work: %v", p.g.level, p.c.stands, p.c.others)
	}
	// One that writes a little now and then is there.
	p.g.level, p.c.stands = 2, paceBreaks[2]
	for i := 0; i < 100; i++ {
		second(uint64(1 - (i%25+24)/25))
	}
	if p.g.level != 2 {
		t.Errorf("level %d while somebody writes every 25 s", p.g.level)
	}
}

// A copy that gives way to writes still finds out which size of a read pays. On a disk
// where every request costs the same it stayed with the small one that it had come to,
// at an eighth of the speed.
func TestPaceMeasuresSizesBesideWrites(t *testing.T) {
	d := paceDisk{small: 8 * time.Millisecond, lat: 8 * time.Millisecond, mbps: 400, side: 1}
	p := newReadPace(PaceConfig{Yield: true})
	d.step(&p.c, true)
	d.step(&p.c, true)
	now := time.Now()
	on, off := paceFlow{secs: 1, writes: 54, took: 16 * time.Millisecond}, paceFlow{secs: 0.25, writes: 33, took: 6 * time.Millisecond}
	for i := 0; i < 3; i++ { // held up, and again at each try with shorter breaks
		p.heed(now, 0, 2.5, 13*time.Millisecond, on, off)
		now = now.Add(time.Minute)
		p.heed(now, 0, 0, 0, on, off)
	}
	if p.g.level != 0 && p.c.stands == 0 {
		t.Fatalf("level %d, but the judge is told nothing of it", p.g.level)
	}
	for i := 0; i < 12; i++ {
		d.step(&p.c, true)
	}
	if at := paceSteps[p.c.step]; at.bytes < 1<<20 {
		t.Fatalf("%d KiB a read after 12 views: %+v", at.bytes>>10, p.c.seen)
	}
}

// choosyDisk serves writes only when nobody has read for a while, as cfq does on a
// disk that takes one request at a time. One program writes, one write after the
// other.
type choosyDisk struct {
	mu      sync.Mutex
	reading int
	last    time.Time // a read ended
	l       DiskLoad
	writer  int32 // it writes
	quit    chan struct{}
}

func (d *choosyDisk) ProbeRead(int64) (time.Duration, error) { return 200 * time.Microsecond, nil }

func (d *choosyDisk) DiskLoad() (DiskLoad, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.l, true
}

func (d *choosyDisk) read(n int) time.Duration {
	at := time.Now()
	d.mu.Lock()
	d.reading++
	d.mu.Unlock()
	time.Sleep(2 * time.Millisecond)
	d.mu.Lock()
	d.reading--
	d.last = time.Now()
	d.l.ReadBytes += uint64(n)
	d.mu.Unlock()
	return time.Since(at)
}

func (d *choosyDisk) write() {
	for from := time.Now(); ; time.Sleep(200 * time.Microsecond) {
		select {
		case <-d.quit:
			return
		default:
		}
		d.mu.Lock()
		if d.l.Waiting = 0; atomic.LoadInt32(&d.writer) == 0 {
			from = time.Now()
		} else if d.l.Waiting = 1; d.reading == 0 && time.Since(d.last) > 8*time.Millisecond {
			d.l.Writes++
			d.l.WriteMS += uint32(time.Since(from).Milliseconds())
			from = time.Now()
		}
		d.mu.Unlock()
	}
}

// The whole of it, on a disk that serves writes only when nobody reads: the copy
// finds it out by itself though its small reads are quick, the writes get most of
// what they have without it, the copy goes on, and has the disk to itself again when
// nobody writes any more.
func TestPaceLetsWritesThrough(t *testing.T) {
	quickPace(t)
	paceEvery.first, paceEvery.watch, paceEvery.watchMost, paceEvery.blink = 20*time.Millisecond, 30*time.Millisecond, 100*time.Millisecond, time.Millisecond
	paceEvery.keepLevel, paceEvery.keepMost, paceEvery.others = 2*time.Second, 10*time.Second, 200*time.Millisecond
	d := &choosyDisk{l: DiskLoad{Timed: true}, writer: 1, quit: make(chan struct{})}
	go d.write()
	defer close(d.quit)
	done := func(during time.Duration) (writes, mb float64) {
		a, _ := d.DiskLoad()
		time.Sleep(during)
		b, _ := d.DiskLoad()
		return float64(b.Writes-a.Writes) / during.Seconds(), float64(b.ReadBytes-a.ReadBytes) / 1e6 / during.Seconds()
	}
	alone, _ := done(300 * time.Millisecond)
	p := NewReadPace(PaceConfig{Disk: d, Size: 1 << 40, Yield: true})
	defer p.Close()
	var off int64
	var stop int32
	defer atomic.StoreInt32(&stop, 1)
	for i := 0; i < 6; i++ {
		go func() {
			for atomic.LoadInt32(&stop) == 0 {
				n := p.Begin(atomic.AddInt64(&off, 1<<20))
				if n > 1<<20 {
					n = 1 << 20
				}
				p.End(n, d.read(n))
			}
		}()
	}
	var writes, mb float64
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
		if writes, mb = done(400 * time.Millisecond); writes > alone*0.4 {
			break
		}
	}
	if st := p.Stats(); writes <= alone*0.4 || mb == 0 || st.HeldUp < paceHeldUp || st.Yielded == 0 {
		t.Fatalf("%.0f writes a second beside the copy (%.0f MB/s), %.0f without it: %+v", writes, mb, alone, st)
	}
	atomic.StoreInt32(&d.writer, 0)
	for end := time.Now().Add(20 * time.Second); p.Stats().Share < 1; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("nobody writes any more, but the copy still leaves the disk alone: %+v", p.Stats())
		}
	}
}
