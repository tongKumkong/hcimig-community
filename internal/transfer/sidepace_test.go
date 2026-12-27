package transfer

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

// sideFeed shows a sideJudge a copy: what comes of each disk with so many read at once.
type sideFeed struct {
	j       sideJudge
	now     time.Time
	most    int
	left    float64
	busy    bool
	none    bool                                                           // no other disk can be read
	gives   func(n, disk int) float64                                      // bytes a second
	small   func(n, disk int) time.Duration                                // of the machine's programs; nil: there are none
	alone   func(n, disk int) time.Duration                                // the same while the copy stands still on that disk; nil: as beside one disk less
	deaf    func(n int) bool                                               // none of those are made then
	write   func(n, disk int) (each time.Duration, perSec, waiting uint32) // and their writes, on every disk of the machine
	blind   bool                                                           // the copy never stands still for a look at those
	heeds   func(l *sideLook) bool                                         // what the pace of the only disk that is read does with a look
	gaveWay bool                                                           // the copy gives way to them
	over    map[int]bool                                                   // disks that have ended
	after   time.Duration                                                  // so long something is still done for a disk that went back
	went    time.Time                                                      // the last one did

	read  [8]int64
	gave  [8]int
	load  [4]paceLoad
	stood time.Duration
	looks int       // so many were made
	under *sideLook // one is under way, and finds this
	on    []int
	notes []*sideNote
}

func newSideFeed(through bool, gives func(n, disk int) float64) *sideFeed {
	f := &sideFeed{j: newSideJudge(through), now: time.Unix(1e9, 0), most: 4, left: 1e15, gives: gives, over: map[int]bool{}}
	f.on = []int{0}
	return f
}

func (f *sideFeed) still() bool { return f.now.Sub(f.went) >= f.after }

// look is what sideRun.places does.
func (f *sideFeed) look() int {
	v := sideView{now: f.now, most: f.most, still: f.still(), left: f.left, busy: f.busy, next: func() bool { return !f.none }}
	for _, d := range f.on {
		c := sideCount{disk: d, read: f.read[d], steady: true, gave: f.gave[d], gives: f.gaveWay}
		if f.small != nil {
			c.small, c.quiet = []time.Duration{f.small(len(f.on), d)}, f.small(0, d)
			if alone := f.alone; f.j.asks() && (f.deaf == nil || !f.deaf(len(f.on))) {
				if alone == nil {
					alone = func(n, d int) time.Duration { return f.small(n-1, d) }
				}
				c.still = []time.Duration{alone(len(f.on), d)}
			}
		}
		v.disks = append(v.disks, c)
	}
	if f.write != nil {
		v.loads, v.look = append([]paceLoad(nil), f.load[:]...), f.under
		if f.under != nil {
			f.stood += f.under.still
		}
		f.under = nil
		v.heed = func(l *sideLook) bool { return f.heeds != nil && f.heeds(l) }
	}
	n := f.j.look(v)
	if f.j.wants {
		f.looks, f.under = f.looks+1, f.finds()
	}
	if f.j.note != nil {
		f.notes, f.j.note = append(f.notes, f.j.note), nil
	}
	for len(f.on) > n {
		f.on, f.went = f.on[:len(f.on)-1], f.now
	}
	for d := 0; len(f.on) < n && d < len(f.read); d++ {
		is := f.over[d]
		for _, o := range f.on {
			is = is || o == d
		}
		if !is {
			f.on = append(f.on, d)
		}
	}
	return n
}

// finds: what a look at the writes shows, beside the disks that are read and without the copy.
func (f *sideFeed) finds() *sideLook {
	l := &sideLook{still: f.j.tm.tick}
	flows := func(n int) (fs []paceFlow) {
		for d := range f.load {
			each, perSec, waiting := f.write(n, d)
			if perSec == 0 {
				each = 0
			}
			fs = append(fs, paceFlow{secs: 1, writes: float64(perSec), took: each, waiting: waiting > 0})
		}
		return withAll(fs)
	}
	r := sideRound{on: flows(len(f.on)), off: flows(0)}
	if len(f.on) > 1 {
		r.alone = [][]paceFlow{flows(1)}
	}
	for !f.blind && l.add(r, func(off paceFlow) time.Duration { room, _ := paceRoom(off.took); return room }) && l.rounds < sideSure {
	}
	return l
}

// run lets the copy go on for d.
func (f *sideFeed) run(d time.Duration) {
	for end := f.now.Add(d); f.now.Before(end); {
		f.look()
		f.now = f.now.Add(f.j.tm.tick)
		for _, d := range f.on {
			f.read[d] += int64(f.gives(len(f.on), d) * f.j.tm.tick.Seconds())
		}
		for d := range f.load {
			if f.write != nil {
				each, n, waiting := f.write(len(f.on), d)
				l := &f.load[d]
				l.ok, l.timed, l.at, l.waiting = true, true, f.now, int(waiting)
				l.writes += uint64(n / 4)
				l.writeMS += n / 4 * uint32(each.Milliseconds())
			}
		}
	}
}

// end: the disk is through.
func (f *sideFeed) end(d int) {
	f.over[d] = true
	for i, o := range f.on {
		if o == d {
			f.on = append(append([]int(nil), f.on[:i]...), f.on[i+1:]...)
		}
	}
}

func (f *sideFeed) last(t *testing.T) *sideNote {
	t.Helper()
	if len(f.notes) == 0 {
		t.Fatal("no trial has ended")
	}
	return f.notes[len(f.notes)-1]
}

func each(rate float64) func(n, disk int) float64 {
	return func(int, int) float64 { return rate }
}

// Somebody else read from the storage before the second disk came, and left it then: the
// first comparison is wrong. The new VM still reads for that disk after it went back: the
// other one is measured when that is over, or the second comparison would be wrong as well.
// It is not waited for without end.
func TestWhatIsStillDoneForADiskThatWentBackIsNoGain(t *testing.T) {
	var f *sideFeed
	other := true
	f = newSideFeed(false, func(n, _ int) float64 {
		if n > 1 {
			other = false
		} else if other || !f.still() {
			n = 2
		}
		return 200e6 / float64(n)
	})
	f.after = 6 * time.Second
	if f.run(time.Minute); f.last(t).kept || f.last(t).without < 190e6 || other {
		t.Errorf("one storage for all: %+v", f.last(t))
	}
	f.after, f.notes = 100*time.Hour, nil
	if f.run(time.Hour); len(f.notes) == 0 {
		t.Error("no try ends while the new VM is busy")
	}
}

func TestADiskStaysWhenItPays(t *testing.T) {
	f := newSideFeed(false, each(100e6))
	if f.run(time.Minute); f.j.n != 4 || len(f.on) != 4 {
		t.Fatalf("four disks with a ceiling of their own: %d are read after a minute", f.j.n)
	}
	for i, n := range f.notes[:3] {
		if !n.kept || !n.try || n.places != i+2 {
			t.Errorf("trial %d: %+v", i, n)
		}
	}
	// Tests of what stays: seldom, once it has stood some.
	was, asks := len(f.notes), time.Duration(0)
	for from := f.now; f.now.Sub(from) < 2*time.Hour; f.run(f.j.tm.tick) {
		if f.j.asks() {
			asks += f.j.tm.tick
		}
	}
	if f.j.n != 4 || len(f.notes)-was > 14 {
		t.Errorf("%d are read after two hours, and there were %d tests", f.j.n, len(f.notes)-was)
	}
	if asks == 0 || asks > 10*time.Minute {
		t.Errorf("small reads without the copy's are asked for during %v of two hours", asks)
	}
	// All share one ceiling.
	f = newSideFeed(false, func(n, _ int) float64 { return 100e6 / float64(n) })
	if f.run(time.Minute); f.j.n != 1 || f.last(t).kept {
		t.Fatalf("one ceiling for all: %d are read", f.j.n)
	}
	// Two pay, a third brings five per cent.
	f = newSideFeed(false, func(n, _ int) float64 { return []float64{0, 100e6, 100e6, 70e6, 53e6}[n] })
	if f.run(10 * time.Minute); f.j.n != 2 {
		t.Fatalf("two disks fill the line: %d are read", f.j.n)
	}
}

// One comparison may be wrong: a disk is taken in after two that say so, and goes after two.
func TestOneWrongComparisonChangesNothing(t *testing.T) {
	f := newSideFeed(false, nil)
	once := true // somebody else comes to the storage right when the first disk is read alone again
	f.gives = func(n, _ int) float64 {
		if f.j.phase == sideMore && once {
			return 100e6
		}
		if f.j.phase != sideMore && f.j.phase != sideRests {
			once = false
		}
		return 100e6 / float64(n)
	}
	if f.run(30 * time.Second); f.j.n != 1 || once || len(f.notes) != 1 {
		t.Fatalf("%d are read, %d trials have ended", f.j.n, len(f.notes))
	}

	for wrong := 0; wrong <= 2; wrong++ {
		f = newSideFeed(false, each(100e6))
		f.most = 2
		f.run(25 * time.Second)
		if f.j.n != 2 {
			t.Fatal("the second disk was not taken in")
		}
		f.gives = func(n, _ int) float64 {
			// All that comes with two disks, in the window before one is left out or in the one after.
			if f.j.phase == sideRests && wrong > 0 || f.j.phase == sideAgain && wrong > 1 {
				return 100e6 / float64(n)
			}
			return 100e6
		}
		was := len(f.notes)
		for i := 0; i < 1000 && len(f.notes) == was; i++ {
			f.run(f.j.tm.tick)
		}
		if n := f.last(t); n.try || n.kept != (wrong < 2) {
			t.Errorf("%d of two comparisons against the second disk: %+v", wrong, n)
		}
		if wrong == 1 && f.j.gap != f.j.tm.test {
			t.Errorf("one comparison of two was against it, and the next test comes after %v", f.j.gap)
		}
	}
}

// The next try comes later after each one that failed, whatever happens to the disks that stay.
func TestTriesThatFailGetRare(t *testing.T) {
	var at []time.Duration
	f := newSideFeed(false, func(n, _ int) float64 { return []float64{0, 100e6, 100e6, 66e6}[n] })
	f.most = 3
	from := f.now
	for f.now.Sub(from) < 3*time.Hour {
		was := len(f.on)
		if f.run(f.j.tm.tick); f.j.phase == sideMore && len(f.on) == 3 && was == 2 {
			at = append(at, f.now.Sub(from).Round(time.Minute))
		}
	}
	var gaps []time.Duration
	for i := 1; i < len(at); i++ {
		gaps = append(gaps, at[i]-at[i-1])
	}
	if len(gaps) < 6 || gaps[0] > 2*time.Minute || gaps[3] < 7*time.Minute || gaps[5] < 29*time.Minute || gaps[len(gaps)-1] > 32*time.Minute {
		t.Errorf("a third disk was tried after %v", at)
	}
	// One that was in the way all the while costs at most one part in 50.
	f = newSideFeed(false, func(n, _ int) float64 { return []float64{0, 100e6, 1e6}[n] })
	f.most = 2
	for len(f.notes) == 0 {
		f.run(f.j.tm.tick)
	}
	if hold := f.j.next.Sub(f.now); hold < 2*time.Minute {
		t.Errorf("a disk that stopped the copy for some seconds is tried again after %v", hold)
	}
}

// Within a limit for the copy another disk brings nothing, so tries get rare. When the limit
// is gone they begin anew: a night is not spent with what was found by day.
func TestAnotherSpeedMakesTheTriesBeginAnew(t *testing.T) {
	limit := 10e6
	f := newSideFeed(false, func(n, _ int) float64 { return math.Min(100e6, limit/float64(n)) })
	f.run(10 * time.Hour)
	if len(f.on) != 1 || f.j.next.Sub(f.now) < time.Minute {
		t.Fatalf("within the limit %d disks are read, and the next try comes after %v", len(f.on), f.j.next.Sub(f.now))
	}
	var w speedNow
	turns := func(n Speed, want int32) {
		t.Helper()
		if w.next(n); w.turns != want {
			t.Errorf("%+v: begun anew %d times, want %d", n, w.turns, want)
		}
	}
	turns(Speed{Yield: true}, 1)
	turns(Speed{Yield: true, BytesPerSec: 8e6}, 1)
	turns(Speed{Yield: true, BytesPerSec: 5e6}, 1)
	turns(Speed{Yield: true, BytesPerSec: 9e6}, 1) // its part of a limit goes up and down all the time
	turns(Speed{Yield: true, BytesPerSec: 10e6}, 2)
	turns(Speed{Yield: true, BytesPerSec: 11e6}, 2)
	turns(Speed{Yield: true}, 3)
	turns(Speed{}, 4)
	limit = 1e9
	f.j.anew(f.now, false)
	if f.run(3 * time.Minute); len(f.on) != 4 {
		t.Errorf("three minutes after the limit is gone %d disks are read, 4 pay", len(f.on))
	}
	f.run(5 * time.Hour)
	if d := f.j.test.Sub(f.now); f.j.gap <= f.j.tm.test {
		t.Fatalf("what has stayed for hours is still tested every %v (next: %v)", f.j.gap, d)
	}
	if f.j.anew(f.now, true); f.j.gap != f.j.tm.test || f.j.test.Sub(f.now) != f.j.tm.test {
		t.Errorf("the machine's programs come first now, and what stays is tested after %v", f.j.test.Sub(f.now))
	}
}

// Who else would pay for a disk more.
func TestADiskThatOthersPayForDoesNotStay(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		name    string
		through bool
		gives   func(n, disk int) float64
		small   func(n, disk int) time.Duration
		write   func(n, disk int) (time.Duration, uint32, uint32)
		want    int
		why     string
	}{
		{"the storage of a platform gives the others half", true, func(n, _ int) float64 { return []float64{0, 100e6, 60e6, 45e6, 40e6}[n] }, nil, nil, 1, "storage"},
		{"the same, and nobody else uses the storage", false, func(n, _ int) float64 { return []float64{0, 100e6, 60e6, 45e6, 40e6}[n] }, nil, nil, 4, ""},
		{"a platform's storage gives them nearly as much", true, func(n, _ int) float64 { return []float64{0, 100e6, 90e6, 85e6, 80e6}[n] }, nil, nil, 4, ""},
		{"small reads take a little longer each time", false, each(100e6), func(n, _ int) time.Duration { return ms/2 + time.Duration(n)*ms/5 }, nil, 4, ""},
		{"small reads take longer beside a third disk", false, each(100e6), func(n, _ int) time.Duration { return ms/2 + time.Duration(n*n)*ms/10 }, nil, 2, "reads"},
		{"and longer still beside a fourth", false, each(100e6), func(n, _ int) time.Duration {
			return []time.Duration{ms * 3 / 2, ms * 22 / 10, ms * 29 / 10, ms * 39 / 10, 5 * ms}[n]
		}, nil, 3, "reads"},
		{"small reads take no longer", false, each(100e6), func(n, _ int) time.Duration { return ms }, nil, 4, ""},
		{"small reads take much longer beside a second disk", false, each(100e6), func(n, _ int) time.Duration { return ms / 2 * time.Duration(1+n*n) }, nil, 1, "reads"},
		{"they are slow by themselves", false, each(100e6), func(n, _ int) time.Duration { return 8*ms + time.Duration(n)*ms*3/2 }, nil, 4, ""},
		{"writes take ten times as long", false, each(100e6), nil, func(n, _ int) (time.Duration, uint32, uint32) {
			return []time.Duration{8 * ms, 8 * ms, 80 * ms, 90 * ms, 99 * ms}[n], 40, 0
		}, 1, "writes"},
		{"writes stand still", false, each(100e6), nil, func(n, _ int) (time.Duration, uint32, uint32) {
			return 8 * ms, []uint32{40, 40, 0, 0, 0}[n], []uint32{0, 0, 3, 3, 3}[n]
		}, 1, "writes"},
		{"writes take as long", false, each(100e6), nil, func(n, _ int) (time.Duration, uint32, uint32) { return 8 * ms, 40, 0 }, 4, ""},
	} {
		f := newSideFeed(c.through, c.gives)
		f.small, f.write = c.small, c.write
		if f.run(90 * time.Second); f.j.n != c.want {
			t.Errorf("%s: %d disks are read, want %d", c.name, f.j.n, c.want)
			continue
		}
		for _, n := range f.notes {
			if !n.kept && n.why.who != c.why || n.kept && n.places > c.want || n.why.with > 0 && n.why.with <= n.why.without {
				t.Errorf("%s: %+v, want %q", c.name, n, c.why)
			}
		}
	}
}

// How long the programs' small reads wait beside the copy of their own disk changes all the
// time. That is not held against another disk: only what they wait while the copy stands
// still on theirs, also where few of those can be made.
func TestWhatADisksOwnCopyCostsIsNotHeldAgainstAnother(t *testing.T) {
	const ms = time.Millisecond
	for _, rare := range []int{1, 5} { // one is made without the copy's in so many looks
		for seed := int64(1); seed <= 10; seed++ {
			rnd, level, looks := rand.New(rand.NewSource(seed)), 1.0, 0
			f := newSideFeed(false, each(100e6))
			f.small = func(n, _ int) time.Duration {
				if n == 0 {
					return ms / 2
				}
				if rnd.Intn(15) == 0 { // the pace of a disk goes a step up or down
					level = 4 * rnd.Float64()
				}
				return ms/2 + time.Duration(level*float64(ms))
			}
			f.alone = func(int, int) time.Duration { return ms*3/10 + time.Duration(rnd.ExpFloat64()*float64(ms)/5) }
			f.deaf = func(int) bool { looks++; return looks%rare != 0 }
			if f.run(10 * time.Minute); f.j.n != 4 {
				t.Errorf("one in %d looks, seed %d: %d disks are read", rare, seed, f.j.n)
			}
			for _, n := range f.notes {
				if !n.kept {
					t.Errorf("one in %d looks, seed %d: %+v", rare, seed, n)
				}
			}
		}
	}
}

// Small reads that take very different times say little when they are few. Then it is
// measured on, up to a limit, and not when it is clear at once.
func TestADoubtfulMeasurementTakesLonger(t *testing.T) {
	const ms, sec, seeds = time.Millisecond, time.Second, 40
	alike := func(*rand.Rand) time.Duration { return 8 * ms }
	heads := func(rnd *rand.Rand) time.Duration { return 2*ms + time.Duration(rnd.Float64()*float64(12*ms)) }
	for _, c := range []struct {
		name        string
		small       func(*rand.Rand) time.Duration
		more        time.Duration    // they take so much longer beside a second disk; 2 ms are allowed
		least, most int              // of 40 trials so many end with a second disk
		before, on  [2]time.Duration // the measurement before a trial takes so long, and the second disk is read for so long until it is over
	}{
		{"they are all alike", alike, 0, seeds, seeds, [2]time.Duration{3 * sec, 3 * sec}, [2]time.Duration{8 * sec, 12 * sec}},
		{"they are all alike, and take a little too long", alike, 5 * ms / 2, 0, 0, [2]time.Duration{3 * sec, 3 * sec}, [2]time.Duration{4 * sec, 5 * sec}},
		{"it costs them nothing", heads, 0, seeds - 5, seeds, [2]time.Duration{4 * sec, 15 * sec}, [2]time.Duration{8 * sec, 14 * sec}},
		{"it may be too much", heads, 5 * ms / 2, 0, seeds, [2]time.Duration{4 * sec, 15 * sec}, [2]time.Duration{8 * sec, 40 * sec}},
		{"it is too much", heads, 7 * ms, 0, 2, [2]time.Duration{4 * sec, 15 * sec}, [2]time.Duration{4 * sec, 10 * sec}},
		{"it is far too much", heads, 20 * ms, 0, 0, [2]time.Duration{4 * sec, 15 * sec}, [2]time.Duration{4 * sec, 6 * sec}},
	} {
		kept, before, on := 0, time.Duration(0), time.Duration(0)
		for seed := int64(1); seed <= seeds; seed++ {
			rnd, f := rand.New(rand.NewSource(seed)), newSideFeed(false, each(100e6))
			f.most = 2
			f.small = func(int, int) time.Duration { return 8 * ms }
			f.alone = func(n, _ int) time.Duration { return c.small(rnd) + time.Duration(n-1)*c.more }
			for i := 0; i < 1000 && len(f.notes) == 0; i++ {
				switch f.run(f.j.tm.tick); {
				case f.j.ask:
					before += f.j.tm.tick / seeds
				case len(f.on) == 2:
					on += f.j.tm.tick / seeds
				}
			}
			if f.last(t).kept {
				kept++
			}
		}
		if t.Logf("%s: %d of %d stay, measured for %v before and with it for %v", c.name, kept, seeds, before, on); kept < c.least || kept > c.most || before < c.before[0] || before > c.before[1] || on < c.on[0] || on > c.on[1] {
			t.Errorf("%s: %d of %d stay, measured for %v before and with it for %v", c.name, kept, seeds, before, on)
		}
	}
}

// The copy's own reads may never end in time for small reads without them. Those beside it
// have to do then, and it does not wait for others without end. They do not have to do where
// others only come late.
func TestSmallReadsBesideTheCopyHaveToDo(t *testing.T) {
	const ms = time.Millisecond
	never := func(int, int) bool { return false }
	for _, c := range []struct {
		name          string
		beside, alone time.Duration          // they take so much longer because of a second disk, beside the copy of their own and without it
		made          func(look, n int) bool // one is made without the copy's then
		want          int
	}{
		{"none is ever made", 0, 0, never, 4},
		{"none is ever made, and the programs wait", 3 * ms, 0, never, 1},
		{"they take too long beside a second disk", 400 * ms, 0, func(_, n int) bool { return n == 1 }, 1},
		{"few are made", 0, 3 * ms, func(look, _ int) bool { return look%5 == 0 }, 1},
	} {
		f, looks := newSideFeed(false, each(100e6)), 0
		f.small = func(n, _ int) time.Duration { return ms + time.Duration(n-1)*c.beside }
		f.alone = func(n, _ int) time.Duration { return ms + time.Duration(n-1)*c.alone }
		f.deaf = func(n int) bool { looks++; return !c.made(looks, n) }
		if f.run(5 * time.Minute); f.j.n != c.want {
			t.Errorf("%s: %d disks are read, want %d", c.name, f.j.n, c.want)
		}
		for _, n := range f.notes {
			if n.kept == (c.want == 1) || !n.kept && n.why.who != "reads" {
				t.Errorf("%s: %+v", c.name, n)
			}
		}
	}
}

// A disk that has come to its end brings no more small reads: none are waited for.
func TestADiskThatIsOverIsNotWaitedFor(t *testing.T) {
	f := newSideFeed(false, each(100e6))
	f.most, f.small = 2, func(int, int) time.Duration { return time.Millisecond }
	for i := 0; i < 1000 && !f.j.ask; i++ {
		f.run(f.j.tm.tick)
	}
	f.run(2 * time.Second) // some are made there, too few to say how far they are off
	f.end(0)
	for from, i := f.now, 0; i < 1000 && len(f.notes) == 0; i++ {
		if f.run(f.j.tm.tick); f.now.Sub(from) > 20*time.Second {
			t.Fatal("the first trial is not over 20 s later")
		}
	}
	if n := f.last(t); !n.kept || f.j.with.small[0] != nil {
		t.Errorf("%+v", n)
	}
}

// errorOf is what usualOf is off by, whatever the small reads are like.
func TestHowFarAMeasurementIsOff(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	quick := func() float64 { return 0.2 + 0.2*rnd.ExpFloat64() }
	for _, c := range []struct {
		name string
		one  func() float64 // ms
		n    []int
	}{
		{"a disk with heads", func() float64 { return 2 + 10*rnd.Float64() }, []int{10, 15, 60}},
		{"a quick disk", quick, []int{10, 15, 60}},
		{"one that takes 20 times as long now and then", func() float64 { // (four of ten may be such, and nobody can tell)
			if rnd.Intn(10) == 0 {
				return 20 * quick()
			}
			return quick()
		}, []int{60}},
	} {
		for _, n := range c.n {
			const times = 2000
			sum, squares, said := 0.0, 0.0, 0.0
			for i := 0; i < times; i++ {
				w := make([]time.Duration, n)
				for k := range w {
					w[k] = time.Duration(c.one() * 1e6)
				}
				u := float64(usualOf(w))
				sum, squares, said = sum+u, squares+u*u, said+errorOf(w)/times
			}
			if is := math.Sqrt(squares/times - sum/times*sum/times); said < is*0.75 || said > is*1.35 {
				t.Errorf("%s, %d small reads: off by %.3f ms, and errorOf says %.3f", c.name, n, is/1e6, said/1e6)
			}
		}
	}
	if w := []time.Duration{1, 1, 1, 1, 1, 1, 1, 1, 1}; !math.IsInf(errorOf(w), 1) || errorOf(append(w, 1)) != 0 {
		t.Error("nine that are alike say how far they are off, or ten do not")
	}
}

// What stays is tested soon when it may not be right any more.
func TestWhatStaysIsTestedSoon(t *testing.T) {
	const ms = time.Millisecond
	begin := func() *sideFeed {
		f := newSideFeed(false, each(100e6))
		f.most = 2
		f.small = func(int, int) time.Duration { return ms / 2 }
		if f.run(20 * time.Minute); f.j.n != 2 || f.j.gap < 4*time.Minute {
			t.Fatalf("%d are read, and tested after %v", f.j.n, f.j.gap)
		}
		for f.j.phase != sideRests || f.now.Sub(f.j.tested) < f.j.gap/4 {
			f.run(f.j.tm.tick)
		}
		return f
	}
	for name, change := range map[string]func(f *sideFeed){
		"the copy gets much slower": func(f *sideFeed) { f.gives = func(n, _ int) float64 { return 30e6 / float64(n) } },
		"the programs wait longer": func(f *sideFeed) {
			f.small = func(n, _ int) time.Duration { return ms/2 + time.Duration(n*n)*ms/2 }
		},
	} {
		f := begin()
		change(f)
		if f.run(30 * time.Second); f.j.n != 1 {
			t.Errorf("%s: %d are read half a minute later", name, f.j.n)
		}
	}
	f := begin()
	was := len(f.notes)
	f.gave[1]++
	if f.run(20 * time.Second); len(f.notes) != was+1 || f.j.n != 2 {
		t.Errorf("the copy gave way on one disk: %d tests followed, %d are read", len(f.notes)-was, f.j.n)
	}
	f.gave[1]++
	if f.run(20 * time.Second); len(f.notes) != was+1 {
		t.Errorf("and again a moment later: %d tests", len(f.notes)-was)
	}
}

// Fewer disks may be read, or there are fewer: that says nothing about the one on trial.
func TestFewerDisksEndATrial(t *testing.T) {
	trial := func(phase int) *sideFeed {
		f := newSideFeed(false, each(100e6))
		for i := 0; f.j.phase != phase || f.j.n != 1; i++ {
			if f.run(f.j.tm.tick); i > 1000 {
				t.Fatalf("phase %d does not come", phase)
			}
		}
		return f
	}
	for _, phase := range []int{sideMore, sideLess, sideAgain} {
		f := trial(phase)
		f.most = 1
		if f.run(f.j.tm.tick); f.j.places() != 1 || f.j.trying() || len(f.notes) != 0 {
			t.Errorf("phase %d, only one is allowed: %d are read, on trial %v, %d notes", phase, f.j.places(), f.j.trying(), len(f.notes))
		}
		f.most = 4
		if f.run(20 * time.Second); f.j.n < 2 {
			t.Errorf("phase %d, and four again: %d are read", phase, f.j.n)
		}
	}
	// The disk that was read first ends while the second is on trial: that one goes on, and
	// another comes to it.
	f := trial(sideMore)
	f.end(0)
	if f.run(time.Minute); f.j.n != 4 {
		t.Errorf("the first disk ended in a trial: %d are read a minute later", f.j.n)
	}
	// Nothing comes of the disk on trial: a new one was not to be had after all.
	f = newSideFeed(true, func(n, d int) float64 {
		if d > 0 {
			return 0
		}
		return 100e6
	})
	if f.run(5 * time.Minute); f.j.n != 1 || len(f.notes) == 0 || f.last(t).kept {
		t.Errorf("nothing comes of the second disk: %d are read, %d notes", f.j.n, len(f.notes))
	}
}

func TestWhenNoDiskIsTried(t *testing.T) {
	for name, set := range map[string]func(f *sideFeed){
		"little is left":                func(f *sideFeed) { f.left = 100e6 * 100 },
		"something else is on trial":    func(f *sideFeed) { f.busy = true },
		"no other can be read":          func(f *sideFeed) { f.none = true },
		"nothing comes of the first":    func(f *sideFeed) { f.gives = each(0) },
		"only one is allowed":           func(f *sideFeed) { f.most = 1 },
		"the first finds its reads yet": func(f *sideFeed) { f.j.tm.steady = time.Hour; f.j.tm.settle = time.Hour },
	} {
		f := newSideFeed(false, each(100e6))
		set(f)
		if f.run(50 * time.Second); len(f.on) > 1 || f.j.trying() {
			t.Errorf("%s: %d are read", name, len(f.on))
		}
	}
}
