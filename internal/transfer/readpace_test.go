package transfer

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// paceDisk is a disk as a pace sees it, second by second: a read takes lat, then
// its bytes go through a channel of mbps; side reads run side by side.
type paceDisk struct {
	lat, small time.Duration
	mbps       float64
	side       int
	line       float64 // MB/s that the rest of the copy takes; 0: any
}

func (d paceDisk) view(c *paceJudge, others bool) paceView {
	at, share := paceSteps[c.step], 1/(1+paceRests[c.rest])/(1+c.stands)
	mb := float64(at.bytes) / 1e6
	tx := mb / d.mbps // seconds in the channel
	n := at.reads
	if n > d.side {
		n = d.side
	}
	rate, full := float64(n)*mb/(d.lat.Seconds()+tx), false
	if rate >= d.mbps {
		rate, full = d.mbps, n > 1
	}
	// A small read waits for what is in the channel before it.
	ahead := 0.5 * rate / d.mbps
	if full {
		ahead = float64(n) - 0.5
	}
	gives := rate
	rate *= share
	wanted := true
	if d.line > 0 && rate > d.line {
		rate, wanted = d.line, false
	}
	return paceView{rate: rate, wanted: wanted, others: others, quiet: d.small,
		wait:  d.small + time.Duration(ahead*tx*share*float64(time.Second)),
		gives: gives, part: rate / gives, holds: time.Duration((d.lat.Seconds() + tx) / 2 * 1e9), data: true}
}

// step is one view, with the comparison that the judge may ask for.
func (d paceDisk) step(c *paceJudge, others bool) paceView {
	v := d.view(c, others)
	if c.judge(v) {
		c.compared(v.wait, v.quiet)
	}
	return v
}

// How much is asked of a disk at once follows the disk, not the CPUs: as much as
// brings more data, and with the machine's own programs at work no more than
// leaves them the disk they had.
func TestPaceFindsWhatTheDiskTakes(t *testing.T) {
	limited := paceDisk{small: 200 * time.Microsecond, mbps: 200, side: 64}
	low := paceDisk{small: time.Millisecond, mbps: 50, side: 64}
	far := paceDisk{small: time.Millisecond, lat: 10 * time.Millisecond, mbps: 4000, side: 64}
	four := paceDisk{small: time.Millisecond, lat: 10 * time.Millisecond, mbps: 4000, side: 4}
	slowLine := limited
	slowLine.line = 90
	for _, c := range []struct {
		name          string
		d             paceDisk
		yield, others bool
		start         int
		least, most   int           // reads at once in the second half
		rate          float64       // MB/s at least, on the average of the second half
		wait          time.Duration // at the most, on the average
	}{
		{name: "a disk at its limit, a database beside the copy", d: limited, yield: true, others: true, least: 1, most: 1, rate: 199, wait: 600 * time.Microsecond},
		{name: "a low limit, a database beside the copy", d: low, yield: true, others: true, least: 1, most: 1, rate: 45, wait: 2500 * time.Microsecond},
		{name: "the same disk, nobody else there", d: limited, yield: true, least: 1, most: 1, rate: 199},
		{name: "the same disk, a final copy", d: limited, others: true, start: 8, least: 8, most: 12, rate: 199},
		{name: "storage that answers late and takes much at once", d: far, yield: true, others: true, least: 12, most: 16, rate: 1100},
		{name: "the same in a final copy", d: far, start: 8, least: 12, most: 16, rate: 1100},
		{name: "storage that serves four at once", d: four, yield: true, least: 4, most: 6, rate: 400},
		{name: "the network is the slow part", d: slowLine, yield: true, least: 1, most: 1, rate: 89},
	} {
		j := &paceJudge{yield: c.yield, others: c.yield, most: len(paceSteps) - 1, step: paceStepFor(c.start)}
		var rate float64
		var wait time.Duration
		const views = 400
		for i := 0; i < views; i++ {
			if n := paceSteps[j.step].reads; i >= views/2 && (n < c.least || n > c.most) {
				t.Fatalf("%s: %d reads at once after %d s, want %d to %d", c.name, n, i, c.least, c.most)
			}
			if v := c.d.step(j, c.others); i >= views/2 {
				rate += v.rate / (views / 2)
				wait += v.wait / (views / 2)
			}
		}
		if rate < c.rate {
			t.Errorf("%s: %.0f MB/s, want at least %.0f", c.name, rate, c.rate)
		}
		if c.wait > 0 && wait > c.wait {
			t.Errorf("%s: a small read takes %v beside the copy, want at most %v", c.name, wait, c.wait)
		}
	}
}

// However long the others have to wait, a quarter of the time stays the
// copy's.
func TestPaceKeepsAQuarter(t *testing.T) {
	d := paceDisk{small: time.Millisecond, lat: 8 * time.Millisecond, mbps: 100, side: 1}
	j := &paceJudge{yield: true, others: true, most: len(paceSteps) - 1, step: 5}
	for i := 0; i < 500; i++ {
		v := d.view(j, true)
		v.wait = time.Second
		if j.judge(v) {
			j.compared(v.wait, v.quiet)
		}
		if share := 1 / (1 + paceRests[j.rest]); share < 0.25 {
			t.Fatalf("the copy has %.2f of the time", share)
		}
	}
	if paceSteps[j.step].reads != 1 || j.rest != len(paceRests)-1 || !j.gave {
		t.Fatalf("%+v at once, rest %v, gave way %v: want one read with the longest rest", paceSteps[j.step], paceRests[j.rest], j.gave)
	}
	// They are gone: it has the disk to itself again, at once.
	j.judge(paceView{rate: 10, wanted: true, quiet: time.Millisecond, wait: time.Second})
	if j.rest != 0 || j.gave {
		t.Fatalf("nobody else there, rest %v, gave way %v", paceRests[j.rest], j.gave)
	}
}

// Nothing is given up for small reads that take as long without the copy, and half as
// much is asked at once when they do not. The try that comes later is taken back at
// the first slow answer, and the next one waits longer. A quarter of the best speed
// stays the copy's until they wait far longer.
func TestPaceStepsBack(t *testing.T) {
	ms := func(n float64) time.Duration { return time.Duration(n * float64(time.Millisecond)) }
	at := func(wait float64) paceView {
		return paceView{rate: 100e6, others: true, wanted: true, quiet: ms(1), wait: ms(wait), gives: 100e6, part: 1, holds: ms(5), data: true}
	}
	j := &paceJudge{yield: true, others: true, most: len(paceSteps) - 1, step: paceStepFor(8)}
	see := func(v paceView, still float64) int {
		if j.judge(v) {
			j.compared(v.wait, ms(still))
		}
		return paceSteps[j.step].reads
	}
	for i := 0; i < 30; i++ {
		if n := see(at(30), 29.5); n != 8 {
			t.Fatalf("%d reads after an answer that is as slow without the copy, want 8", n)
		}
	}
	if n := see(at(90), 1); n != 4 {
		t.Fatalf("%d reads after one that is slow because of the copy, want 4", n)
	}
	tries, last := []int{}, 4
	for i := 0; i < 200; i++ {
		v := at(1.2)
		if last > 4 {
			v = at(4)
		}
		v.rate *= float64(last)
		if last = see(v, 1); last > 4 {
			tries = append(tries, i)
		}
	}
	if len(tries) < 3 || len(tries) > 8 || tries[2]-tries[1] <= tries[1]-tries[0] {
		t.Errorf("more than 4 at once was tried after %v views", tries)
	}
	k := &paceJudge{yield: true, others: true, most: len(paceSteps) - 1, step: paceStepFor(4)}
	k.seen = make([]paceSeen, len(paceSteps))
	for i, s := range paceSteps {
		k.seen[i] = paceSeen{views: 9, gives: float64(s.reads*s.bytes) / (1 << 20) * 50e6}
	}
	k.top = 800e6
	if k.compared(ms(4.5), ms(1)); paceSteps[k.step].reads != 4 {
		t.Errorf("%d reads at once: less than a quarter of the best speed for 3.5 ms", paceSteps[k.step].reads)
	}
	if k.compared(ms(45), ms(1)); paceSteps[k.step].reads != 2 {
		t.Errorf("%d reads at once although small reads wait 44 ms longer", paceSteps[k.step].reads)
	}
}

// The others were idle and come back: the copy goes to where it last did not
// disturb them before it is told so by their waits.
func TestPaceMakesRoomForWhoComesBack(t *testing.T) {
	d := paceDisk{small: time.Millisecond, lat: 10 * time.Millisecond, mbps: 4000, side: 64}
	j := &paceJudge{yield: true, others: true, most: len(paceSteps) - 1}
	for i := 0; i < 60; i++ {
		d.step(j, false)
	}
	if n := paceSteps[j.step].reads; n != 16 {
		t.Fatalf("%d reads at once on an idle machine, want 16", n)
	}
	v := d.view(j, true)
	v.wait = v.quiet
	j.judge(v)
	if n := paceSteps[j.step].reads; n > 2 {
		t.Fatalf("%d reads at once in the second in which the others came back, want 1 or 2", n)
	}
}

// sharedDisk is a source disk for the turns: it counts who reads.
type sharedDisk struct {
	reading, probing int32
	most             int32
	both             int32 // reads that ran during a look
	quietNow         func() bool
	ask              func() (time.Duration, error)
	load             func() (DiskLoad, bool)
}

func (d *sharedDisk) ProbeRead(off int64) (time.Duration, error) {
	atomic.AddInt32(&d.probing, 1)
	defer atomic.AddInt32(&d.probing, -1)
	if d.quietNow != nil && d.quietNow() && atomic.LoadInt32(&d.reading) > 0 {
		atomic.AddInt32(&d.both, 1)
	}
	if d.ask != nil {
		return d.ask()
	}
	return 100 * time.Microsecond, nil
}

func (d *sharedDisk) DiskLoad() (DiskLoad, bool) {
	if d.load != nil {
		return d.load()
	}
	return DiskLoad{}, false
}

func (d *sharedDisk) read() {
	n := atomic.AddInt32(&d.reading, 1)
	for {
		m := atomic.LoadInt32(&d.most)
		if n <= m || atomic.CompareAndSwapInt32(&d.most, m, n) {
			break
		}
	}
	time.Sleep(200 * time.Microsecond)
	atomic.AddInt32(&d.reading, -1)
}

func quickPace(t *testing.T) {
	was := paceEvery
	paceEvery = paceTimes{ask: time.Millisecond, askMax: 5 * time.Millisecond, judge: 10 * time.Millisecond,
		look: 20 * time.Millisecond, hold: time.Second, keep: time.Minute, others: time.Second}
	t.Cleanup(func() { paceEvery = was })
}

// Never more reads at once than there are turns, none while a look asks how
// the disk is without them, and every read gets its turn.
func TestPaceTurns(t *testing.T) {
	quickPace(t)
	d := &sharedDisk{}
	var p *ReadPace
	d.quietNow = func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.held
	}
	p = newReadPace(PaceConfig{Disk: d, Size: 1 << 30, Start: 1, Most: 4, Yield: true})
	go p.run()
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				off := int64(w+8*i) << 20
				p.Begin(off)
				d.read()
				p.End(1<<20, 200*time.Microsecond)
				p.Holds(off)
			}
		}(w)
	}
	wg.Wait()
	p.Close()
	p.Close() // twice is no harm
	st := p.Stats()
	if d.most > 4 || int(d.most) > st.Most {
		t.Errorf("%d reads at once, the pace says %d and 4 are the most", d.most, st.Most)
	}
	if d.both > 0 {
		t.Errorf("%d time(s) the copy read while the quiet disk was asked", d.both)
	}
	if p.own < 480<<20 || p.running != 0 || len(p.line) != 0 {
		t.Errorf("%d bytes counted, %d reads open, %d waiting", p.own, p.running, len(p.line))
	}
}

// Small reads that take long are asked for once more, without the copy and beside it:
// the copy gives way only when it is the one they wait for, and says what that costs.
func TestPaceAsksWhoseFaultItIs(t *testing.T) {
	quickPace(t)
	for _, c := range []struct {
		name  string
		quiet time.Duration // a small read without the copy, once the disk has become slow
		gave  bool
	}{{"slow for everybody", 60 * time.Millisecond, false}, {"slow because of the copy", 2 * time.Millisecond, true}} {
		var slow int32
		var mu sync.Mutex
		var said []string
		d := &sharedDisk{load: func() (DiskLoad, bool) { return DiskLoad{}, false }}
		d.ask = func() (time.Duration, error) {
			switch {
			case atomic.LoadInt32(&slow) == 0:
				return 2 * time.Millisecond, nil
			case atomic.LoadInt32(&d.reading) > 0:
				return 60 * time.Millisecond, nil
			}
			return c.quiet, nil
		}
		p := NewReadPace(PaceConfig{Disk: d, Size: 1 << 30, Start: 1, Yield: true, Say: func(first bool, msg string, f map[string]interface{}) {
			if mu.Lock(); first {
				said = append(said, msg)
			}
			mu.Unlock()
		}})
		var stop int32
		var wg sync.WaitGroup
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for atomic.LoadInt32(&stop) == 0 {
					n := p.Begin(0)
					atomic.AddInt32(&d.reading, 1)
					time.Sleep(2 * time.Millisecond)
					atomic.AddInt32(&d.reading, -1)
					p.Holds(0)
					p.End(n, 2*time.Millisecond)
				}
			}()
		}
		gave := func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.c.gave
		}
		compared := func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			for _, l := range p.looks {
				if l.fair {
					return true
				}
			}
			return false
		}
		time.Sleep(300 * time.Millisecond)
		if gave() {
			t.Errorf("%s: gave way before", c.name)
		}
		atomic.StoreInt32(&slow, 1)
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end) && (!compared() || c.gave && !gave()); {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		if !compared() || gave() != c.gave {
			t.Errorf("%s: compared %v, gave way %v", c.name, compared(), gave())
		}
		atomic.StoreInt32(&stop, 1)
		wg.Wait()
		p.Close()
		mu.Lock()
		if c.gave != (len(said) == 1) || c.gave && (!strings.Contains(said[0], "MB/s now") || !strings.Contains(said[0], "Set to full speed")) {
			t.Errorf("%s: said %q", c.name, said)
		}
		mu.Unlock()
	}
}

// A copy that gives way on a slow disk crawls. The lines about that do not say that it reads
// 0 MB/s: whoever reads that takes it for one that hangs.
func TestACopyThatGivesWaySaysWhatItStillReads(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		gives, top    float64 // bytes a second
		reads, writes string  // what the line about the programs' reads says, and that about their writes
	}{
		{0.42e6, 0.42e6, " and reads less than 1 MB/s now. ", " and reads less than 1 MB/s now. "},
		{0.42e6, 0.8e6, " and reads less than 1 MB/s now, 0.8 at the best so far. ", " and reads less than 1 MB/s now. "},
		{38.4e6, 96e6, " and reads about 38 MB/s now, 96 at the best so far. ", " and reads about 10 MB/s now. "}, // it stands still for three quarters of the time
		{0, 0, "gives way. ", "gives way. "}, // not known yet
	} {
		var said string
		var f map[string]interface{}
		pace := func() *ReadPace {
			said, f = "", nil
			p := newReadPace(PaceConfig{Disk: &sharedDisk{}, Size: 1 << 30, Start: 1, Yield: true, Say: func(_ bool, msg string, x map[string]interface{}) { said, f = msg, x }})
			p.held, p.c.top, p.c.seen = false, c.top, make([]paceSeen, len(paceSteps))
			p.c.seen[p.c.step].gives = c.gives
			if c.gives > 0 {
				p.c.seen[p.c.step].views = 1
			}
			return p
		}
		is := func(which, want string) {
			t.Helper()
			mb, _ := f["mb_per_s"].(float64)
			if !strings.Contains(said, want) || (mb > 0) != (c.gives > 0) {
				t.Errorf("%.2f MB/s, the line about their %s: %q (mb_per_s %v), want %q", c.gives/1e6, which, said, f["mb_per_s"], want)
			}
		}
		p := pace()
		p.changed(time.Now(), p.c.step, 0, 40*ms, 5*ms, true)()
		is("reads", c.reads)
		if left := (&sender{}).hoursAt(&sendDisk{size: 1 << 40, plan: 1 << 40}, f); strings.Contains(left, "the rest of the disk takes about") != (c.gives > 0) {
			t.Errorf("%.2f MB/s: %q of the hours that are left", c.gives/1e6, left)
		}
		p = pace()
		on, off := paceFlow{secs: 5, writes: 2, took: 900 * ms, waiting: true}, paceFlow{secs: 0.25, writes: 4, took: 60 * ms, waiting: true}
		p.heed(time.Now(), 250*ms, 40, 840*ms, on, off)()
		is("writes", c.writes)
		if !strings.Contains(said, "(0.4 a second beside it, 16 without;") || f["writes_per_s"] != 0.4 {
			t.Errorf("their writes: %q, %v", said, f["writes_per_s"])
		}
	}
}

// Turns are given in the order of the disk, and a pass that failed lets
// everybody go.
func TestPaceTurnsInOrder(t *testing.T) {
	p := newReadPace(PaceConfig{Disk: &sharedDisk{}, Size: 1 << 30, Start: 1})
	p.Begin(0)
	got := make(chan int64, 3)
	for _, off := range []int64{30, 10, 20} {
		off := off
		go func() { p.Begin(off); got <- off }()
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		p.mu.Lock()
		n := len(p.line)
		p.mu.Unlock()
		if n == 3 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the reads do not line up")
		}
	}
	for _, want := range []int64{10, 20} {
		p.End(1, time.Millisecond)
		if off := <-got; off != want {
			t.Fatalf("the turn went to %d, want %d", off, want)
		}
	}
	p.Release() // the last one does not wait for the read before it
	if off := <-got; off != 30 {
		t.Fatalf("the turn went to %d, want 30", off)
	}
	p.Begin(5)
}

// A disk that does not answer the small reads, or whose system counts nothing,
// is copied all the same.
func TestPaceWithoutAnswers(t *testing.T) {
	quickPace(t)
	d := &sharedDisk{ask: func() (time.Duration, error) { return 0, errors.New("no") }}
	p := NewReadPace(PaceConfig{Disk: d, Size: 1 << 20, Start: 1, Yield: true})
	for i := 0; i < 50; i++ {
		p.Begin(int64(i))
		p.End(1<<20, time.Millisecond)
	}
	p.Close()
	if p.c.gave || p.c.rest != 0 {
		t.Fatalf("held back for nobody: %+v", p.c)
	}
	var none *ReadPace // a source that is not shared
	none.Begin(0)
	none.End(1, 1)
	none.Holds(1)
	none.Release()
	none.Close()
	if none.Workers() != 0 || none.Stats() != (PaceStats{}) {
		t.Fatal("no pace, but it says something")
	}
}

// Who else uses the disk is read from the system's own counters: writes, and
// what was read beyond the copy's own reads. A journal every few seconds and
// the copy's reads that were counted a moment early are nobody.
func TestPaceKnowsWhetherSomebodyElseIsThere(t *testing.T) {
	for _, c := range []struct {
		name          string
		writes, reads func(sec int) int // per second: writes, KiB read
		want          bool
		uncounted     bool // the system does not count the copy's reads either
	}{
		{"idle", func(int) int { return 0 }, func(int) int { return 0 }, false, false},
		{"a journal", func(s int) int { return map[bool]int{true: 6}[s%5 == 0] }, func(int) int { return 0 }, false, false},
		{"a database", func(int) int { return 200 }, func(int) int { return 0 }, true, false},
		{"somebody who only reads", func(int) int { return 0 }, func(int) int { return 2000 }, true, false},
		{"a disk whose requests nobody counts", func(int) int { return 0 }, func(int) int { return 0 }, true, true},
	} {
		var l DiskLoad
		own := func(n uint64) {
			if !c.uncounted {
				l.ReadBytes += n
			}
		}
		p := newReadPace(PaceConfig{Disk: &sharedDisk{load: func() (DiskLoad, bool) { return l, true }}, Size: 1 << 40, Start: 1, Yield: true})
		p.held = false
		p.readLoad()
		p.last = p.load
		now := p.since
		for sec := 1; sec <= 40; sec++ {
			for k := 0; k < 10; k++ {
				p.Begin(0)
				own(1 << 20)
				p.End(1<<20, time.Millisecond)
				p.mu.Lock()
				p.from = time.Time{}
				p.mu.Unlock()
			}
			l.Writes += uint64(c.writes(sec))
			l.ReadBytes += uint64(c.reads(sec)) << 10
			now = now.Add(time.Second)
			p.waits = append(p.waits, 1, 1, 1, 1, 1)
			if !p.due(now) {
				t.Fatalf("%s: nothing is judged after %d s", c.name, sec)
			}
			// A read of the copy is under way, and a part of it is counted by
			// the system already: that is nobody else's.
			p.Begin(0)
			own(uint64(sec%3) << 18)
			go func(sec int) {
				time.Sleep(200 * time.Microsecond)
				own(1<<20 - uint64(sec%3)<<18)
				p.End(1<<20, time.Millisecond)
			}(sec)
			p.readLoad()
			p.judge(now)
			if sec < 5 && !p.c.others {
				t.Fatalf("%s: nobody there after %d s: too early to say", c.name, sec)
			}
		}
		if p.c.others != c.want {
			t.Errorf("%s: somebody there %v, want %v (load %.2f)", c.name, p.c.others, c.want, p.busy)
		}
	}
}

// The quiet disk is remembered for some minutes: a disk that gets busier makes
// the copy step back first, and is the usual one only when it stays so.
func TestPaceRemembersTheQuietDisk(t *testing.T) {
	p := newReadPace(PaceConfig{Disk: &sharedDisk{}, Size: 1 << 30, Start: 1, Yield: true})
	now := time.Now()
	add := func(ms int) {
		now = now.Add(30 * time.Second)
		p.looks = append(p.looks, paceLook{at: now, quiet: time.Duration(ms) * time.Millisecond})
	}
	for i := 0; i < 10; i++ {
		add(2)
	}
	add(20)
	add(20)
	if q := p.quiet(now); q != 2*time.Millisecond {
		t.Fatalf("quiet %v a minute after the disk got busier, want 2ms", q)
	}
	for i := 0; i < 8; i++ {
		add(20)
	}
	if q := p.quiet(now); q != 20*time.Millisecond {
		t.Fatalf("quiet %v after five busy minutes, want 20ms", q)
	}
	if q := p.quiet(now.Add(time.Hour)); q != 0 {
		t.Fatalf("quiet %v from looks of an hour ago, want none", q)
	}
}

// While another disk is on trial small reads are made without the copy's, too, in the moment
// for which it lets its reads end anyway. Not before that, and not after it.
func TestPaceReadsALittleWithoutTheCopyWhenAsked(t *testing.T) {
	quickPace(t)
	const alone, beside = 300 * time.Microsecond, 900 * time.Microsecond
	d := &sharedDisk{}
	d.ask = func() (time.Duration, error) {
		if atomic.LoadInt32(&d.reading) > 0 {
			return beside, nil
		}
		return alone, nil
	}
	p := NewReadPace(PaceConfig{Disk: d, Size: 1 << 30, Start: 1, Yield: true})
	defer p.Close()
	var stop int32
	var wg sync.WaitGroup
	defer func() { atomic.StoreInt32(&stop, 1); wg.Wait() }()
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for atomic.LoadInt32(&stop) == 0 {
				n := p.Begin(0)
				d.read()
				p.End(n, 200*time.Microsecond)
			}
		}()
	}
	of := func(views int, ask bool) []time.Duration { // those that come while the pace judges so often
		var c sideCount
		p.tell(time.Now(), &c, ask)
		for from, end := p.Stats().Views, time.Now().Add(20*time.Second); p.Stats().Views < from+views; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the pace judges nothing any more")
			}
		}
		p.tell(time.Now(), &c, ask)
		return c.still
	}
	for i, ask := range []bool{false, true, false} {
		of(2, ask) // what was under way is over
		still := of(5, ask)
		if ask != (len(still) > 0) {
			t.Errorf("%d, asked for %v: %d small reads without the copy's", i, ask, len(still))
		}
		for _, took := range still {
			if took != alone {
				t.Errorf("one that was made without the copy's took %v", took)
				break
			}
		}
	}
	if n := len(of(100/paceProbes+5, true)); n > 100 {
		t.Errorf("%d are made, and nobody takes them", n)
	}
}

// What was found holds for one number of disks that are read (Among): with another one it is
// found anew, and when it is the former number again it is back at once.
func TestPaceKeepsWhatItFoundForEachNumberOfDisks(t *testing.T) {
	p := newReadPace(PaceConfig{Disk: &sharedDisk{}, Size: 1 << 30, Start: 1, Yield: true})
	set := func(step int, quiet time.Duration) {
		p.c.step, p.c.here, p.c.hold = step, 7, 5
		p.looks = []paceLook{{at: time.Now(), quiet: quiet}}
		p.c.seen = append(p.c.seen[:0], paceSeen{views: step})
	}
	is := func(when string, step, here int, quiet time.Duration, views int) {
		t.Helper()
		if p.c.step != step || p.c.here != here || len(p.looks) != 1 || p.looks[0].quiet != quiet || p.c.seen[0].views != views {
			t.Errorf("%s: step %d for %d views, %v, step 0 seen %d times; want %d for %d, %v, %d", when, p.c.step, p.c.here, p.looks, p.c.seen[0].views, step, here, quiet, views)
		}
	}
	p.Among(1)
	set(5, 2*time.Millisecond)
	p.Among(2)
	is("beside another disk for the first time", 5, 0, 2*time.Millisecond, 0)
	set(2, 9*time.Millisecond)
	p.Among(2) // said at every look
	is("the same number", 2, 7, 9*time.Millisecond, 2)
	p.Among(1)
	is("alone again", 5, 7, 2*time.Millisecond, 5)
	p.Among(2)
	is("beside another disk again", 2, 7, 9*time.Millisecond, 2)
}

// Behind a platform nobody can be asked how long others wait. The copy's own
// reads tell: when they take much longer than in the minutes before, half as much
// is asked, down to one read at once, and later more again.
func TestPaceThroughAPlatform(t *testing.T) {
	p := newReadPace(PaceConfig{Size: 1 << 40, Start: 8, Through: true})
	now, wanted := p.since, false
	view := func(n, ms int) int {
		for i := 0; i < n; i++ {
			for k := 0; k < 10; k++ {
				p.Took(time.Duration(ms) * time.Millisecond)
			}
			p.bytes, p.reads = 100<<20, 100
			if now = now.Add(time.Second); wanted {
				p.bytes *= int64(paceSteps[p.c.step].reads)
				p.wantedFor = time.Second
			}
			p.judge(now)
		}
		return paceSteps[p.c.step].reads
	}
	if n := view(60, 30); n != 8 {
		t.Fatalf("as usual: %d reads at once", n)
	}
	if n := view(5, 50); n != 8 {
		t.Errorf("a little slower than usual: %d", n)
	}
	if n := view(1, 200); n != 4 {
		t.Errorf("much slower: %d", n)
	}
	if n := view(8, 200); n != 1 || paceSteps[p.c.step].bytes != 1<<20 {
		t.Errorf("much slower for a while: %+v", paceSteps[p.c.step])
	}
	wanted = true
	if n := view(paceHoldMost+20, 30); n != 16 {
		t.Errorf("as usual again, and each read more brings more: %d", n)
	}
	p.SetFull(true)
	if n := view(5, 200); n != 16 {
		t.Errorf("much slower, with nobody to give way to: %d", n)
	}
	p.SetFull(false)
	if n := view(1, 900); n != 8 {
		t.Errorf("much slower, and it gives way again: %d", n)
	}
	q := newReadPace(PaceConfig{Size: 1 << 40, Through: true})
	if n := paceSteps[q.c.step]; n.reads != 1 || n.bytes != 1<<20 {
		t.Errorf("the lowest begin: %+v", n)
	}
}
