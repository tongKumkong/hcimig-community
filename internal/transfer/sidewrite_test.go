package transfer

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// slowWrites is what the machine's programs write while its disks are read: on each of
// these disks one write after the other, in real time.
type slowWrites struct {
	each  time.Duration                             // of a write that nothing disturbs
	slows func(disk int, on func(int) bool) float64 // so many times longer it takes while these disks are read

	mu   sync.Mutex
	busy map[int]int       // so many reads of the disk are under way ...
	till map[int]time.Time // ... and after them it waits for the next one until then
	load map[int]*DiskLoad
	ms   map[int]float64
	quit chan struct{}
	done sync.WaitGroup
}

func (w *slowWrites) begin(disks ...int) {
	w.load, w.ms, w.quit = map[int]*DiskLoad{}, map[int]float64{}, make(chan struct{})
	w.busy, w.till = map[int]int{}, map[int]time.Time{}
	for _, d := range disks {
		w.load[d] = &DiskLoad{Timed: true, Waiting: 1}
	}
	for _, d := range disks {
		w.done.Add(1)
		go func(d int) {
			defer w.done.Done()
			for {
				from := time.Now()
				for last, got := from, 0.0; got < float64(w.each); {
					select {
					case <-w.quit:
						return
					case <-time.After(w.each / 4):
					}
					now := time.Now()
					w.mu.Lock()
					k := w.slows(d, func(disk int) bool { return w.busy[disk] > 0 || now.Before(w.till[disk]) })
					w.mu.Unlock()
					got, last = got+float64(now.Sub(last))/k, now
				}
				w.mu.Lock()
				w.load[d].Writes++
				w.ms[d] += time.Since(from).Seconds() * 1e3
				w.load[d].WriteMS = uint32(w.ms[d])
				w.mu.Unlock()
			}
		}(d)
	}
}

func (w *slowWrites) end() { close(w.quit); w.done.Wait() }

// reads: the copy begins so many reads of that disk, or has ended them.
func (w *slowWrites) reads(disk, n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.busy[disk] += n
	w.till[disk] = time.Now().Add(3 * time.Millisecond)
}

// of: what the system has counted on that disk.
func (w *slowWrites) of(disk int) DiskLoad {
	w.mu.Lock()
	defer w.mu.Unlock()
	if l := w.load[disk]; l != nil {
		return *l
	}
	return DiskLoad{Timed: true}
}

func (w *slowWrites) all() (n uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, l := range w.load {
		n += l.Writes
	}
	return n
}

// writtenDisk is a disk of a machine whose programs write.
type writtenDisk struct {
	*watchedView
	w *slowWrites
}

func (d writtenDisk) ProbeRead(int64) (time.Duration, error) { return 200 * time.Microsecond, nil }
func (d writtenDisk) DiskLoad() (DiskLoad, bool)             { return d.w.of(d.idx), true }

// quickWrites: what is found of writes in seconds takes milliseconds.
func quickWrites(t *testing.T) {
	quickSide(t)
	quickPace(t)
	const ms = time.Millisecond
	paceEvery.first, paceEvery.watch, paceEvery.watchMost, paceEvery.blink = 30*ms, 20*ms, 60*ms, ms
	paceEvery.keepLevel, paceEvery.keepMost, paceEvery.look = 100*ms, time.Second, 200*ms
	sideEvery.steady *= 4 // a look at three disks takes longer than in the time that they have
}

// Two disks at once bring more, but the machine's programs pay for it with their writes: on
// the disk that is taken in, or on one that is not read at all. One disk at a time is read
// then, and they get about what they have beside one. Where one alone holds up the writes to
// another, it gives way. Where each disk lies on storage of its own, they are read together.
func TestAFirstCopyLeavesTheMachinesWritesAlone(t *testing.T) {
	quickWrites(t)
	for _, c := range []struct {
		name   string
		writes []int
		slower []float64 // so many times a write takes as long while none is read, one, two or three
		apart  bool
		older  bool    // the new VM's boot image is: no disk is tried beside another
		least  float64 // the programs write at least this part of what they write without the copy
	}{
		{"writes to the disk that is taken in", []int{1}, []float64{1, 1.2, 8, 12}, false, false, 0.3},
		{"writes to a disk that is not read yet", []int{2}, []float64{1, 1.2, 8, 12}, false, false, 0.3},
		{"one disk holds up the writes to another", []int{2}, []float64{1, 16, 24, 32}, false, false, 0.2},
		{"the same with an older boot image", []int{2}, []float64{1, 16, 24, 32}, false, true, 0.2},
		{"each disk on storage of its own", []int{0, 1, 2}, []float64{1, 1.2}, true, false, 0.5},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inTime(t, func() string {
				g, store := sideRigOf(t, 150, 151, 150), &sideSlow{each: 40e6}
				trail := g.trail()
				g.r.older = c.older
				w := &slowWrites{each: time.Millisecond, slows: func(disk int, on func(int) bool) float64 {
					n := 0
					for d := range g.srcs {
						if on(d) && (d == disk || !c.apart) {
							n++
						}
					}
					return c.slower[n]
				}}
				w.begin(c.writes...)
				defer w.end()
				time.Sleep(100 * time.Millisecond)
				alone := float64(w.all()) / 0.1
				disks := g.open(true, func(disk int, _ int64) { w.reads(disk, 1); store.read(disk); w.reads(disk, -1) })
				for i, d := range disks {
					disks[i] = writtenDisk{d.(ownWatched).watchedView, w}
				}
				was, began := w.all(), time.Now()
				if _, err := g.pass(disks, SendOptions{Yield: true}); err != nil {
					t.Fatal(err)
				}
				beside := float64(w.all()-was) / time.Since(began).Seconds()
				g.same(c.name)
				said := strings.Join(trail.lines, "\n")
				stay := strings.Contains(said, "are read at once from here on")
				if beside < alone*c.least || stay != c.apart || c.slower[1] >= 8 && trail.held[0]+trail.held[1] == 0 {
					return fmt.Sprintf("%.0f writes a second alone, %.0f beside the copy; another disk stays: %v; said for these disks that they are held up: %v\n%s", alone, beside, stay, trail.held, said)
				}
				t.Logf("%s: %.0f writes a second alone, %.0f beside the copy, which took %v", c.name, alone, beside, time.Since(began))
				return ""
			})
		})
	}
}

// The setting changes in the middle of a copy: from then on the machine's writes come first,
// and one disk is read at a time, or they do not any more, and several are. The same where
// no disk is tried beside another.
func TestWhoComesFirstChangesWhileSeveralDisksAreCopied(t *testing.T) {
	quickWrites(t)
	was := speedEvery
	t.Cleanup(func() { speedEvery = was })
	speedEvery = 5 * time.Millisecond
	for _, c := range []struct {
		name   string
		spares bool // how it begins
		older  bool // the new VM's boot image is
		blocks int64
		slower []float64 // as in TestAFirstCopyLeavesTheMachinesWritesAlone, like least
		least  float64
	}{
		{"they come first from then on", false, false, 600, []float64{1, 1.2, 8, 12}, 0.55},
		{"they do until then", true, false, 600, []float64{1, 1.2, 8, 12}, 0},
		{"from then on, with an older boot image", false, true, 400, []float64{1, 16, 24, 32}, 0.25},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inTime(t, func() string {
				g, store := sideRigOf(t, c.blocks, c.blocks+1, c.blocks), &sideSlow{each: 40e6}
				g.r.older = c.older
				trail := g.trail()
				w := &slowWrites{each: time.Millisecond, slows: func(_ int, on func(int) bool) float64 {
					n := 0
					for d := range g.srcs {
						if on(d) {
							n++
						}
					}
					return c.slower[n]
				}}
				w.begin(1)
				defer w.end()
				time.Sleep(100 * time.Millisecond)
				alone := float64(w.all()) / 0.1
				disks := g.open(true, func(disk int, _ int64) { w.reads(disk, 1); store.read(disk); w.reads(disk, -1) })
				for i, d := range disks {
					disks[i] = writtenDisk{d.(ownWatched).watchedView, w}
				}
				// The disks that have stayed beside another until the setting changes, and since then;
				// and what is written from when the copy has settled.
				begun := time.Now()
				const turns, settled = 500 * time.Millisecond, 900 * time.Millisecond
				together := func() (n int) {
					trail.mu.Lock()
					defer trail.mu.Unlock()
					return strings.Count(strings.Join(trail.lines, "\n"), "are read at once from here on")
				}
				var first int32
				var wrote uint64
				time.AfterFunc(turns, func() { atomic.StoreInt32(&first, int32(together())) })
				time.AfterFunc(settled, func() { atomic.StoreUint64(&wrote, w.all()) })
				_, err := g.pass(disks, SendOptions{Speed: func() Speed { return Speed{Yield: c.spares == (time.Since(begun) < turns)} }})
				if err != nil {
					t.Fatal(err)
				}
				took := time.Since(begun)
				if g.same("the setting changes"); took < settled+100*time.Millisecond {
					return fmt.Sprintf("the copy took only %v", took)
				}
				before := int(atomic.LoadInt32(&first))
				then, writes := together()-before, float64(w.all()-atomic.LoadUint64(&wrote))/(took-settled).Seconds()
				what := fmt.Sprintf("disks that stayed beside another: %d, and %d after the change; %.0f writes a second without the copy, %.0f at the end of it, which took %v",
					before, then, alone, writes, took)
				if c.spares && (before > 0 || then == 0) || !c.spares && (before == 0 != c.older || then > 0 || writes < c.least*alone) {
					return what + "\n" + strings.Join(trail.lines, "\n")
				}
				t.Log(what)
				return ""
			})
		})
	}
}

// The looks at the writes to all disks begin and end with that, and no disk looks at its own
// as well.
func TestTheLooksAtTheWritesComeAndGo(t *testing.T) {
	s := &sender{bs: sideBS, ahead: true}
	for i := 0; i < 2; i++ {
		sd := &sendDisk{idx: i, size: 1 << 30, bs: sideBS, n: 1 << 14, src: sideOwnDisk{&sideStoreDisk{Disk: inventory.Disk{Index: i, Size: 1 << 30}}}}
		sd.cond = sync.NewCond(&sd.mu)
		s.disks.all, s.reads = append(s.disks.all, sd), append(s.reads, sd.size)
	}
	r := s.newSideRun(2, func(*sendDisk, int) {})
	now := time.Now()
	for i, yes := range []bool{false, true, true, false, true} {
		s.now.next(Speed{Yield: yes, BytesPerSec: int64(i)})
		r.places(now)
		if v := r.view(now, 2, true, nil); (r.watch != nil) != yes || (len(v.loads) == 2) != yes || !s.disks.watched {
			t.Errorf("%d, they come first: %v. Looked at: %v, %d disks counted; for all of them together: %v", i, yes, r.watch != nil, len(v.loads), s.disks.watched)
		}
	}
	r.watch.close()
}

// writing: one program writes to that disk, 100 times a second, and each write takes as
// long as the number of disks that are read says.
func writing(to int, each ...time.Duration) func(n, disk int) (time.Duration, uint32, uint32) {
	return func(n, disk int) (time.Duration, uint32, uint32) {
		if disk != to {
			return 0, 0, 0
		}
		perSec := uint32(time.Second / each[n])
		if perSec > 100 {
			perSec = 100
		}
		return each[n], perSec, 1
	}
}

// The writes to every disk of the machine count when another disk is tried: to the one that
// is taken in, and to one that is not read. When they are held up it goes back at once, all
// but one do, and it is long before another is tried.
func TestTheWritesToAllDisksCount(t *testing.T) {
	const ms = time.Millisecond
	for disk := 0; disk < 4; disk++ {
		f := newSideFeed(false, each(100e6))
		f.write = writing(disk, 5*ms, 6*ms, 40*ms, 60*ms, 80*ms)
		two := time.Duration(0)
		for end := f.now.Add(9 * time.Minute); f.now.Before(end); {
			if f.run(f.j.tm.tick); len(f.on) > 1 {
				two += f.j.tm.tick
			}
		}
		if len(f.on) != 1 || len(f.notes) != 1 || f.last(t).kept || f.last(t).why.who != "writes" || two > 10*time.Second {
			t.Errorf("writes to disk %d are held up beside two: %d disks are read, %v long there were more, %d trials", disk, len(f.on), two, len(f.notes))
		}
		// It is tried again later, and later still after that.
		if f.run(3 * time.Minute); len(f.notes) != 2 {
			t.Errorf("disk %d: %d trials in the first 12 minutes, want 2", disk, len(f.notes))
		}
		if f.run(18 * time.Minute); len(f.notes) != 2 {
			t.Errorf("disk %d: %d trials in the first 30 minutes, want 2", disk, len(f.notes))
		}
		// Beside more they come nearly as fast as beside one.
		f = newSideFeed(false, each(100e6))
		f.write = writing(disk, 5*ms, 7*ms, 8*ms, 8*ms, 8*ms)
		if f.run(2 * time.Minute); len(f.on) != 4 || f.looks < 6 {
			t.Errorf("writes to disk %d are not held up: %d disks are read after %d looks", disk, len(f.on), f.looks)
		}
		// Beside three they do not: two are read on.
		f = newSideFeed(false, each(100e6))
		f.write = writing(disk, 5*ms, 7*ms, 8*ms, 12*ms, 12*ms)
		var three time.Duration
		for end := f.now.Add(9 * time.Minute); f.now.Before(end); {
			if f.run(f.j.tm.tick); len(f.on) > 2 {
				three += f.j.tm.tick
			}
		}
		if len(f.on) != 2 || three == 0 || three > 10*time.Second {
			t.Errorf("writes to disk %d are held up beside three: %d disks are read, %v long there were three", disk, len(f.on), three)
		}
	}
}

// Another setting for the copy that runs: at full speed nobody is spared, and other disks are
// tried at once. When the machine's programs come first again their writes count again, within
// seconds. Where only a limit is gone they came first all the while, and what held them up
// within it is not tried again before its time.
func TestTheWritesCountWhileTheyComeFirst(t *testing.T) {
	const ms = time.Millisecond
	first := writing(1, 5*ms, 6*ms, 40*ms, 60*ms, 80*ms)
	f := newSideFeed(false, each(100e6))
	f.write = first
	f.run(3 * time.Minute)
	f.j.anew(f.now, false)
	if f.run(3 * time.Minute); len(f.on) != 1 || len(f.notes) != 1 {
		t.Fatalf("without the limit: %d disks are read after %d trials, want 1 after 1", len(f.on), len(f.notes))
	}
	f.write = nil
	f.j.anew(f.now, true)
	if f.run(2 * time.Minute); len(f.on) != 4 {
		t.Fatalf("at full speed %d disks are read, 4 pay", len(f.on))
	}
	looks := f.looks
	f.write = first
	f.j.anew(f.now, true)
	if f.run(30 * time.Second); len(f.on) != 1 || f.last(t).why.who != "writes" || f.looks == looks {
		t.Errorf("they come first again: %d disks are read after %d looks", len(f.on), f.looks-looks)
	}
	// It turns round while a look is under way: what that finds is worth nothing, and no look
	// is waited for that nobody makes any more.
	f = newSideFeed(false, each(100e6))
	f.write = first
	for i := 0; i < 1000 && f.under == nil; i++ {
		f.run(f.j.tm.tick)
	}
	f.under = nil
	f.j.anew(f.now, true)
	if f.run(2 * time.Minute); len(f.on) != 1 || f.looks < 2 {
		t.Errorf("turned round in the middle of a look: %d disks are read after %d looks", len(f.on), f.looks)
	}
}

// A disk on trial does not stay while one comparison in each look says that it holds up the
// writes, though the next one does not.
func TestADiskInDoubtDoesNotStay(t *testing.T) {
	const ms = time.Millisecond
	for _, doubt := range []bool{false, true} {
		f := newSideFeed(false, each(100e6))
		f.write = writing(1, 5*ms, 6*ms, 6*ms, 6*ms, 6*ms)
		for i := 0; i < 1000 && len(f.notes) == 0; i++ {
			if f.run(f.j.tm.tick); f.under != nil && len(f.on) > 1 && doubt {
				f.under.rounds = 2
			}
		}
		if n := f.last(t); n.kept == doubt {
			t.Errorf("in doubt %v, and it stays: %v (%+v)", doubt, n.kept, n.why)
		}
	}
}

// The writes begin when several disks have been read for long: all but one go back within
// half a minute, or at once when they stand nearly still.
func TestWritesThatBeginLaterCount(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		name   string
		beside time.Duration
		most   time.Duration
	}{
		{"four times as long", 20 * ms, 35 * time.Second},
		{"a hundred times as long", 500 * ms, 4 * time.Second},
	} {
		f := newSideFeed(false, each(100e6))
		quiet := writing(3, 5*ms, 5*ms, 5*ms, 5*ms, 5*ms)
		f.write = quiet
		if f.run(10 * time.Minute); len(f.on) != 4 {
			t.Fatalf("%d disks are read", len(f.on))
		}
		f.write = writing(3, 5*ms, 6*ms, c.beside, c.beside, c.beside)
		for from := f.now; len(f.on) > 1; f.run(f.j.tm.tick) {
			if f.now.Sub(from) > c.most {
				t.Errorf("%s: %d disks are read %v later", c.name, len(f.on), f.now.Sub(from))
				break
			}
		}
		if n := f.last(t); n.look == nil || n.places != 1 || n.hold != f.j.tm.held {
			t.Errorf("%s: %+v", c.name, n)
		}
	}
}

// The looks take a twentieth of the time at the most, and there are none where nobody
// writes. A disk does not stay when no look comes about.
func TestLooksAtTheWritesCostLittle(t *testing.T) {
	const ms = time.Millisecond
	f := newSideFeed(false, each(100e6))
	f.write = writing(1, 5*ms, 6*ms, 6*ms, 6*ms, 6*ms)
	from := f.now
	if f.run(20 * time.Minute); f.stood*(paceLookShare-1) > f.now.Sub(from) || f.looks < 30 {
		t.Errorf("%d looks, %v long in %v", f.looks, f.stood, f.now.Sub(from))
	}
	f = newSideFeed(false, each(100e6))
	f.write = func(int, int) (time.Duration, uint32, uint32) { return 0, 0, 0 }
	if f.run(10 * time.Minute); len(f.on) != 4 || f.looks > 10 {
		t.Errorf("nobody writes: %d disks are read, %d looks", len(f.on), f.looks)
	}
	f = newSideFeed(false, each(100e6))
	f.write, f.blind = writing(1, 5*ms, 6*ms, 6*ms, 6*ms, 6*ms), true
	if f.run(9 * time.Minute); len(f.on) != 1 || len(f.notes) != 1 || f.last(t).kept {
		t.Errorf("no look comes about: %d disks are read, %d trials", len(f.on), len(f.notes))
	}
}

// Beside one disk its pace heeds the looks: the next one comes soon when it has changed
// something, otherwise later and later. It is told, too, when nobody writes any more.
func TestThePaceOfTheOnlyDiskHeedsTheLooks(t *testing.T) {
	const ms = time.Millisecond
	f := newSideFeed(false, each(100e6))
	f.write, f.most = writing(1, 5*ms, 40*ms), 1
	var at []time.Duration
	from, changes, quiet := f.now, true, false
	f.heeds = func(l *sideLook) bool {
		if quiet = l == nil; !quiet {
			at = append(at, f.now.Sub(from))
			if _, perSec, _ := f.write(1, 1); perSec > 0 && (l.x < 5 || l.worse != 0) {
				t.Errorf("%+v", l)
			}
		}
		return changes
	}
	if f.run(30 * time.Second); len(at) < 10 || quiet {
		t.Errorf("each look changes something: they came at %v", at)
	}
	at, changes = nil, false
	if f.run(5 * time.Minute); len(at) < 10 || len(at) > 16 || quiet {
		t.Errorf("they change nothing: they came at %v", at)
	}
	at, f.write = nil, func(int, int) (time.Duration, uint32, uint32) { return 0, 0, 0 }
	if f.run(5 * time.Minute); len(at) > 2 || !quiet {
		t.Errorf("nobody writes any more, and it was told: %v; looks at %v", quiet, at)
	}
}

// A look during which a disk came or went says nothing.
func TestALookBesideOtherDisksSaysNothing(t *testing.T) {
	const ms = time.Millisecond
	f := newSideFeed(false, each(100e6))
	f.write = writing(1, 5*ms, 6*ms, 6*ms, 6*ms, 6*ms)
	if f.run(2 * time.Minute); len(f.on) != 4 {
		t.Fatalf("%d disks are read", len(f.on))
	}
	for i := 0; f.under == nil; i++ {
		if f.run(f.j.tm.tick); i > 1000 {
			t.Fatal("no look")
		}
	}
	f.under.x, f.under.worse = 10, 10
	f.end(f.on[3])
	if f.run(2 * f.j.tm.tick); len(f.on) != 4 {
		t.Errorf("%d disks are read", len(f.on))
	}
}

// Those that are read come first in a look: each of them is read alone.
func TestThePacesOfTheDisksThatAreReadComeFirst(t *testing.T) {
	var l []*sendDisk
	for i := 0; i < 4; i++ {
		sd := &sendDisk{idx: i}
		sd.pace = newReadPace(PaceConfig{Size: int64(i + 1)})
		l = append(l, sd)
	}
	l[0].pace.Release()
	r := sideRun{open: l, on: []*sendDisk{l[3], l[1]}}
	got := ""
	for _, p := range r.paces() {
		got += fmt.Sprint(p.o.Size-1, " ")
	}
	if got != "3 1 2 " {
		t.Errorf("disks %s", got)
	}
}

// No other disk is tried while the copy gives way to writes already.
func TestNoDiskIsTriedWhileTheCopyGivesWay(t *testing.T) {
	f := newSideFeed(false, each(100e6))
	f.gaveWay = true
	if f.run(5 * time.Minute); len(f.on) != 1 || len(f.notes) != 0 {
		t.Errorf("%d disks are read, %d trials", len(f.on), len(f.notes))
	}
	f.gaveWay = false
	if f.run(2 * time.Minute); len(f.on) != 4 {
		t.Errorf("%d disks are read when it gives way no longer", len(f.on))
	}
}

// oneStorage is storage on which the writes of the machine's programs come slower while
// the copy reads, from whichever disk.
type oneStorage struct {
	mu      sync.Mutex
	comes   []float64 // writes a second to each disk, beside no read, beside one, and beside more
	reads   int
	done    float64
	at      time.Time
	counted int         // the writes were counted so often while the copy stood still ...
	still   func() bool // ... on all disks, as this says
	read    int         // and so often it read then
	small   int         // so many small reads were made in this pause ...
	most    int         // ... and in the one that had the most
}

// now: so many come from here on.
func (s *oneStorage) now(comes ...float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.goesOn(0)
	s.comes = comes
}

func (s *oneStorage) stands() bool {
	s.mu.Lock()
	still := s.still
	s.mu.Unlock()
	return still != nil && still()
}

func (s *oneStorage) ProbeRead(int64) (time.Duration, error) {
	if s.stands() {
		s.mu.Lock()
		if s.small++; s.small > s.most {
			s.most = s.small
		}
		s.mu.Unlock()
	}
	return 100 * time.Microsecond, nil
}

func (s *oneStorage) DiskLoad() (DiskLoad, bool) {
	still := s.stands()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.goesOn(0); still {
		if s.counted++; s.reads > 0 {
			s.read++
		}
	}
	return DiskLoad{Timed: true, Writes: uint64(s.done), WriteMS: uint32(s.done), Waiting: 1}, true
}

// goesOn: so many reads more are under way from now on (mu held).
func (s *oneStorage) goesOn(reads int) {
	now, n := time.Now(), s.reads
	if reads > 0 {
		s.small = 0
	}
	if n >= len(s.comes) {
		n = len(s.comes) - 1
	}
	if !s.at.IsZero() {
		s.done += now.Sub(s.at).Seconds() * s.comes[n]
	}
	s.at, s.reads = now, s.reads+reads
}

// copies reads through these paces until stop is called, each read for that long.
func (s *oneStorage) copies(each time.Duration, paces ...*ReadPace) (stop func()) {
	var over int32
	var wg sync.WaitGroup
	for _, p := range paces {
		wg.Add(1)
		go func(p *ReadPace) {
			defer wg.Done()
			for off := int64(0); atomic.LoadInt32(&over) == 0; off += 1 << 20 {
				p.Begin(off)
				for _, n := range []int{1, -1} {
					s.mu.Lock()
					s.goesOn(n)
					s.mu.Unlock()
					if n > 0 {
						time.Sleep(each)
					}
				}
				p.End(1<<20, each)
			}
		}(p)
	}
	return func() { atomic.StoreInt32(&over, 1); wg.Wait() }
}

// A look at the writes makes the whole copy stand still: the reads of one disk would fill
// the pause of the other, and the writes would seem not to be held up. And it compares what
// comes beside two disks with what comes beside each of them.
func TestALookAtTheWritesStopsTheWholeCopy(t *testing.T) {
	quickWrites(t)
	s := &oneStorage{comes: []float64{2000}}
	o := PaceConfig{Disk: s, Size: 1 << 40, Yield: true, Watched: true}
	paces := []*ReadPace{NewReadPace(o), NewReadPace(o)}
	defer paces[0].Close()
	defer paces[1].Close()
	// Each has made the look with which it begins. From here on it stands still only for the
	// looks of this test, and reads as it did at first.
	for _, p := range paces {
		for i, first := 0, true; first; i++ {
			if i == 5000 {
				t.Fatal("the first look does not end")
			}
			time.Sleep(time.Millisecond)
			p.mu.Lock()
			if first = p.nextLook.IsZero(); !first {
				p.lookAgain = time.Now().Add(time.Hour)
				p.nextLook, p.tm.judge = p.lookAgain, time.Hour
			}
			p.mu.Unlock()
		}
	}
	s.mu.Lock()
	s.still = func() bool { return paces[0].quietNow() && paces[1].quietNow() }
	s.mu.Unlock()
	begin := func(w *writeWatch, disks int, paces ...*ReadPace) {
		since := time.Now()
		for i := 0; i < 5; i++ {
			w.loads(time.Now())
			time.Sleep(paceEvery.judge)
		}
		w.begin(paces, disks, since)
	}
	look := func(w *writeWatch, disks int, paces ...*ReadPace) *sideLook {
		begin(w, disks, paces...)
		select {
		case <-w.wake:
		case <-time.After(10 * time.Second):
			t.Fatal("a look does not end")
		}
		return w.found()
	}
	disks := []SharedDisk{s, s, s}
	w := newWriteWatch(disks, make(chan struct{}, 1))
	stop := s.copies(time.Millisecond, paces...)
	inTime(t, func() string {
		for _, c := range []struct {
			name     string
			comes    []float64
			x, worse bool // held up beside the copy; more so beside both than beside one
		}{
			{"held up beside both", []float64{2000, 1800, 50}, true, true},
			{"as much beside one", []float64{2000, 100, 95}, true, false},
			{"not held up", []float64{2000, 1900, 1850}, false, false},
			{"four times as long, but only by a millisecond", []float64{3000, 900, 750}, false, false},
		} {
			s.now(c.comes...)
			// (Each disk is read alone only where the writes are slower at all.)
			if l := look(w, 2, paces...); !l.known || !c.x && l.still >= 2*paceEvery.watch || c.x != (l.x >= paceHeldUp) || c.worse != (l.worse >= paceHeldSlow) || c.x && (l.rounds != sideSure || l.still < 9*paceEvery.watch) || len(l.usual) != 3 {
				return fmt.Sprintf("%s: %+v", c.name, l)
			}
		}
		s.mu.Lock()
		counted, read, small := s.counted, s.read, s.most
		s.mu.Unlock()
		t.Logf("counted %d times in the pauses, at most %d small reads in one", counted, small)
		if counted < 10 || read > 0 {
			t.Errorf("the writes were counted %d times while the copy stood still, and it read in %d of them", counted, read)
		}
		if small > len(paces) { // each may have begun one just before
			return fmt.Sprintf("%d small reads in one pause", small)
		}
		// Only one of them stands still.
		s.now(2000, 50, 50)
		if l := look(w, 1, paces[0]); !l.known || l.x > 1.5 {
			return fmt.Sprintf("the other disk was read on: %+v", l)
		}
		return ""
	})
	// No count is old enough: the disks have only just been read together.
	w.begin(paces, 2, time.Now())
	w.close()
	if l := w.found(); l == nil || l.known {
		t.Errorf("without a count to compare with: %+v", l)
	}
	// The copy of a disk ends in a look, and a look ends with the copy.
	w = newWriteWatch(disks, make(chan struct{}, 1))
	if l := look(w, 2, paces[0]); l.known {
		t.Errorf("one of the disks has no pace yet: %+v", l)
	}
	paces[0].Release()
	if l := look(w, 2, paces...); l.known {
		t.Errorf("a disk is over: %+v", l)
	}
	w.tm.watch, w.tm.watchMost = time.Minute, time.Minute
	begin(w, 1, paces[1])
	at := time.Now()
	if w.close(); time.Since(at) > paceEvery.hold/2 {
		t.Errorf("a look went on for %v after the copy", time.Since(at))
	}
	stop()
	// Reads that take longer than the copy may be held still: nothing is known then, and
	// it goes on.
	paceEvery.hold = 20 * time.Millisecond
	slow := newReadPace(PaceConfig{Disk: s, Size: 1 << 40})
	w, stop = newWriteWatch(disks, make(chan struct{}, 1)), s.copies(100*time.Millisecond, slow)
	if l := look(w, 1, slow); l.known {
		t.Errorf("a read took longer than a look may: %+v", l)
	}
	stop()
	w.close()
}

// The writes to all disks count together as well: few to each may be many.
func TestFewWritesToManyDisksCount(t *testing.T) {
	from, to := make([]paceLoad, 10), make([]paceLoad, 10)
	at := time.Now()
	for i := range from {
		from[i] = paceLoad{timed: true, at: at}
		to[i] = paceLoad{timed: true, at: at.Add(time.Second), writes: 2, writeMS: 20 * uint32(i), waiting: i}
	}
	f := flowsOf(from, to)
	if len(f) != 11 || f[3] != (paceFlow{secs: 1, writes: 2, took: 30 * time.Millisecond, waiting: true}) || f[10] != (paceFlow{secs: 1, writes: 20, took: 45 * time.Millisecond, waiting: true}) {
		t.Errorf("%+v", f)
	}
	none := func(paceFlow) time.Duration { return 0 }
	l := &sideLook{}
	if l.add(sideRound{on: f, off: f}, none) || len(l.held) != 11 || len(l.usual) != 10 || l.x != 0 {
		t.Errorf("%+v", l)
	}
	// The least of several comparisons counts.
	slow, quick := paceFlow{secs: 1, writes: 2}, paceFlow{secs: 1, writes: 100}
	l = &sideLook{}
	more := l.add(sideRound{on: []paceFlow{slow, slow}, off: []paceFlow{quick, quick}}, none)
	for _, second := range []paceFlow{quick, slow} {
		l.add(sideRound{on: []paceFlow{slow, second}, off: []paceFlow{quick, quick}, alone: [][]paceFlow{{quick, quick}}}, none)
	}
	if !more || l.held[0].x < 30 || l.held[1].x > 1 || l.x != l.held[0].x || l.rounds != 3 {
		t.Errorf("%+v", l)
	}
}

// What the writes to a disk lose to its own copy they lose in any case: each disk comes to
// its turn. What counts is that they come more slowly beside several disks than beside that
// one of them which costs them the most.
func TestADisksOwnCopyMayCostTheWritesToIt(t *testing.T) {
	flow := func(perSec float64) paceFlow { return paceFlow{secs: 1, writes: perSec, waiting: true} }
	some := func(paceFlow) time.Duration { return 8 * time.Millisecond }
	for _, c := range []struct {
		name           string
		both, one, two float64 // writes a second to the second disk: beside both, beside the first alone, beside itself
		worse          bool
	}{
		{"each on storage of its own", 200, 400, 200, false},
		{"both on one", 100, 200, 200, true},
		{"nearly as many", 170, 200, 200, false},
		{"few can be done beside either", 3, 4, 4, false},
	} {
		l := &sideLook{}
		again := l.add(sideRound{on: withAll([]paceFlow{{secs: 1}, flow(c.both)}), off: withAll([]paceFlow{{secs: 1}, flow(400)}),
			alone: [][]paceFlow{withAll([]paceFlow{{secs: 1}, flow(c.one)}), withAll([]paceFlow{{secs: 1}, flow(c.two)})}}, some)
		if c.worse != (l.worse >= paceHeldSlow) || c.worse && (!again || l.on != flow(c.both) || l.off != flow(400)) {
			t.Errorf("%s: %+v", c.name, l)
		}
	}
}

// Where one look serves for all disks of a machine, the pace of one does not judge the
// writes to it: beside another disk it would take the reads of that one for the state without
// the copy. It heeds that look while it is read alone, and gives way for writes to any disk.
func TestAPaceHeedsTheLookAtAllDisks(t *testing.T) {
	quickWrites(t)
	s := &oneStorage{comes: []float64{1000}}
	p := newReadPace(PaceConfig{Disk: s, Size: 1 << 40, Yield: true, Watched: true})
	at := time.Now()
	p.Among(1)
	p.g.level, p.g.since = 2, at.Add(-time.Hour)
	p.held = true
	p.last = p.loadNow()
	p.held = false
	p.marks = []paceLoad{{timed: true, at: at.Add(-time.Second)}}
	if p.look(); p.g.level != 2 || !p.looksLater() {
		t.Errorf("a look of its own: breaks %d", p.g.level)
	}
	// Nobody else uses this disk: the breaks are for writes to another one.
	p.known, p.busy, p.othersTill, p.reads, p.bytes = true, 0, at.Add(-time.Hour), 1, 1<<20
	p.load, p.last = paceLoad{ok: true}, paceLoad{ok: true}
	if p.judge(at.Add(time.Second)); p.g.level != 2 || p.c.others {
		t.Errorf("nobody else uses this disk: breaks %d", p.g.level)
	}
	flow := func(perSec float64) paceFlow {
		return paceFlow{secs: 1, writes: perSec, took: 5 * time.Millisecond, waiting: true}
	}
	held := &sideLook{known: true, sideHeld: sideHeld{x: 5, more: 15 * time.Millisecond, on: flow(20), off: flow(100)}}
	if again := p.heeds(at, held); !again || p.g.level != 3 || p.c.stands != paceBreaks[3] {
		t.Errorf("the writes are held up: breaks %d, %v, another look soon: %v", p.g.level, p.c.stands, again)
	}
	gives := func() bool { var c sideCount; p.tell(at, &c, false); return c.gives }
	if !gives() {
		t.Error("it does not say that it gives way")
	}
	if p.g.level = 0; !gives() {
		t.Error("it does not say that the writes are held up, where it takes no breaks because the copy keeps its quarter of the speed")
	}
	p.g.level = 3
	fine := &sideLook{known: true, sideHeld: sideHeld{x: 1, on: flow(100), off: flow(100)}}
	if p.heeds(at.Add(time.Hour), fine); p.g.level != 2 {
		t.Errorf("they are not: breaks %d", p.g.level)
	}
	// With another disk it takes no breaks: it goes back to one when the writes suffer. Then
	// it is where it was.
	level, stands := p.g.level, p.c.stands
	p.lookAgain = at
	if p.Among(2); p.g.level != 0 || p.c.stands != 0 {
		t.Errorf("beside another disk: breaks %d, %v", p.g.level, p.c.stands)
	}
	if p.Among(1); p.g.level != level || p.c.stands != stands || time.Until(p.nextLook) > p.tm.first {
		t.Errorf("alone again: breaks %d, the next look in %v", p.g.level, time.Until(p.nextLook))
	}
	if p.heeds(at, held); !gives() {
		t.Error("held up again, and it does not say so")
	}
	if p.heeds(at, nil); p.g.level != 0 || p.c.stands != 0 || gives() {
		t.Errorf("nobody writes any more: breaks %d", p.g.level)
	}
	maybe := &sideLook{known: true, sideHeld: sideHeld{x: 1.6, more: 15 * time.Millisecond, on: flow(60), off: flow(100)}}
	if p.heeds(at, maybe); !gives() {
		t.Error("they may be held up, and it does not say so")
	}
	if p.heeds(at, nil); gives() { // or no other disk would be tried as long as nobody writes
		t.Error("nobody writes any more, and it still says that it gives way")
	}
	if (*ReadPace)(nil).heeds(at, held) {
		t.Error("a disk without a pace")
	}
}

func (p *ReadPace) looksLater() bool { return time.Now().Before(p.nextLook) }

// quietNow: the copy stands still, and what it had begun to read is done.
func (p *ReadPace) quietNow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held && !p.over && p.running == 0
}

// Between two comparisons the copy reads, also where it takes long breaks.
func TestBetweenTwoComparisonsTheCopyReads(t *testing.T) {
	w := newWriteWatch(nil, nil)
	paces := []*ReadPace{newReadPace(PaceConfig{Size: 1}), newReadPace(PaceConfig{Size: 1})}
	paces[1].cycle = time.Minute
	if d := w.between(paces); d != 2*w.tm.watch {
		t.Errorf("without breaks: %v", d)
	}
	paces[1].g.level = 2
	if d := w.between(paces); d != 3*time.Minute {
		t.Errorf("with breaks: %v", d)
	}
}
