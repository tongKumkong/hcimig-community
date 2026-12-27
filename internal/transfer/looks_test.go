package transfer

import (
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// lateMachine is a busyMachine whose record tells what was written only some time after
// it was: a step takes as long, and programs write on meanwhile.
type lateMachine struct {
	*busyMachine
	takes time.Duration
	looks int
	blind bool // it cannot have anything read around a step's moment
	// between is a program that writes around a step's moment, when parts are read on both
	// sides: k is 0 to parts before the moment (0: before the first part, parts: after the
	// last one), and parts+1 to 2*parts+1 after it. 0 of 0: a step without that.
	between func(k, parts int)
}

func (m *lateMachine) writes(k, parts int) {
	if m.between != nil {
		m.between(k, parts)
	}
}

func (m *lateMachine) Step(first bool) (time.Time, []StepAreas, error) {
	if !first {
		m.writes(0, 0)
	}
	at, l, err := m.busyMachine.Step(first)
	time.Sleep(m.takes)
	return at, l, err
}

func (m *lateMachine) Looks() bool { return !m.blind }

func (m *lateMachine) StepAround(before, after []func()) (time.Time, []StepAreas, error) {
	shown := func() int { m.mu.Lock(); defer m.mu.Unlock(); return len(m.events) }
	n := len(before)
	from, to := make([]int, n), make([]int, n)
	for p, look := range before {
		m.writes(p, n)
		from[p] = shown()
		look()
	}
	m.looks++
	m.writes(n, n)
	at, l, err := m.busyMachine.Step(false)
	if err != nil {
		return at, nil, err
	}
	m.mu.Lock()
	cut := m.cut
	m.mu.Unlock()
	m.writes(n+1, n)
	for p, look := range after {
		look()
		to[p] = shown()
		m.writes(n+2+p, n)
	}
	m.mu.Lock()
	way := map[int]busyEvent{} // on its way at the moment: it may be there or not
	for _, e := range m.events[:cut] {
		if e.begun {
			way[e.id] = e
		} else {
			delete(way, e.id)
		}
	}
	for i := range l {
		l[i].Late, l[i].Soon = make([][]Extent, n), make([][]Extent, n)
		for p := 0; p < n; p++ {
			for _, e := range m.events[from[p]:cut] {
				if e.disk == i && !e.begun {
					l[i].Late[p] = append(l[i].Late[p], Extent{e.off, e.n})
				}
			}
			for _, e := range m.events[cut:to[p]] {
				if e.disk == i {
					l[i].Soon[p] = append(l[i].Soon[p], Extent{e.off, e.n})
				}
			}
			for _, e := range way {
				if e.disk == i {
					l[i].Soon[p] = append(l[i].Soon[p], Extent{e.off, e.n})
				}
			}
			if l[i].Unseen != "" {
				l[i].Soon[p] = nil
			}
		}
	}
	m.mu.Unlock()
	time.Sleep(m.takes)
	return at, l, nil
}

// journals has n programs write until the returned function is called: line after line in
// a log, and now and then a place anywhere. log: which place line i of program w goes to.
func (m *lateMachine) journals(n int, every time.Duration, log func(w, i int) int) (stop func()) {
	quit := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < n; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			rnd := rand.New(rand.NewSource(int64(w)))
			for i := 0; ; i++ {
				select {
				case <-quit:
					return
				default:
				}
				if i%8 == 0 {
					m.write(rnd.Intn(len(m.disks)), 400+3*rnd.Intn(300)+w, 300*time.Microsecond)
				}
				m.write(0, log(w, i), 300*time.Microsecond)
				time.Sleep(every)
			}
		}(w)
	}
	return func() { close(quit); wg.Wait() }
}

// Programs write to a few places every few milliseconds, beside others, and the record
// tells of it late: no round ends before one of these places is written to again. They are
// read around a step's moment then, and the copy shows that moment, whole like any other.
func TestPlacesThatAreWrittenAllTheTime(t *testing.T) {
	for _, c := range []struct {
		name     string
		takes    time.Duration
		programs int
		every    time.Duration
		log      func(w, i int) int
	}{
		// A page of the log is written to for a while, by turns with a copy of it some pages
		// further on, and then comes the next page (NTFS).
		{"a log that stays for a while", 60 * time.Millisecond, 3, 8 * time.Millisecond, func(w, i int) int { return 100*w + (i+17*w)/50%16 + i%2*16 }},
		// Each page is written to twice, and between two moments there are more than are read
		// with a place that stays (databases).
		{"a log that goes on fast", 150 * time.Millisecond, 1, 3 * time.Millisecond, func(w, i int) int { return 1400 + (i/2+(i+1)%2*8)%2600 }},
	} {
		settleFast(t)
		settleFor, settleLook = 300*time.Millisecond, 20*time.Second
		run := func(blind bool, seed int) (*lateMachine, *SendResult, error, string) {
			m := &lateMachine{busyMachine: newBusyMachine(16<<20, 8<<20+3*busySlot), takes: c.takes, blind: blind}
			for i := 0; i < 200; i++ {
				m.write(i%2, i*5, 0)
			}
			for _, d := range m.disks {
				d.slow = 200 * time.Microsecond
			}
			tg, r := m.targets()
			disks := m.opened()
			defer m.journals(c.programs, c.every, c.log)()
			res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 3, Final: true, Settle: m, RefuseMixed: true, Compress: seed%2 == 0})
			return m, res, err, m.torn(tg)
		}
		// A busy test machine may hold the programs up for a moment, and a copy then ends in the
		// break they leave: right too, so it is the four together that must have needed a look.
		rounds, looks := 0, 0
		for seed := 0; seed < 4; seed++ {
			m, res, err, bad := run(false, seed)
			if err != nil || !res.Moment.Exact || bad != "" {
				t.Fatalf("%s, seed %d, %d looks before a moment: %v, %+v, torn: %q", c.name, seed, m.looks, err, res.Moment, bad)
			}
			rounds += res.Moment.Rounds
			looks += m.looks
		}
		if looks == 0 {
			t.Fatalf("%s: none of 4 moments needed a look: this test sees nothing", c.name)
		}
		t.Logf("%s: %d rounds and %d looks for 4 moments", c.name, rounds, looks)
		settleLook = 700 * time.Millisecond
		for try := 1; ; try++ {
			_, res, err, _ := run(true, 0)
			if IsMixed(err) && strings.Contains(err.Error(), "without a break") {
				break
			}
			if try == 3 {
				t.Fatalf("%s: without it a moment should not be found, or this test sees nothing: %v, %+v", c.name, err, res.Moment)
			}
		}
	}
}

// What is written to a place while it is read around a moment is never taken for what it
// held at the moment, and never missed. It costs nothing where one of the two reads can
// be believed, and the places that are written to most often are read next to the moment.
func TestLooksAroundAMoment(t *testing.T) {
	settleFast(t)
	const (
		far  = 64 // places so far apart are read on their own, each within a block
		most = 60 // this one is written to most often

		untold = "all of them around it, and the record does not know what had begun"
	)
	for _, c := range []struct {
		name   string
		often  func(k, parts int) bool // when the one place is written to
		all    func(k, parts int) bool // when all 61 are, in the first 30 steps
		rounds int                     // at least; 0: at most 18
	}{
		{"before the last part before it, and right after it", func(k, parts int) bool { return k > 0 && k < parts || k == parts+1 }, nil, 0},
		{"right before it, and after the first part after it", func(k, parts int) bool { return k == parts || k > parts+1 }, nil, 0},
		{"all of them before it, after the read", nil, func(k, parts int) bool { return k == parts }, 0},
		{"all of them after it, before the read", nil, func(k, parts int) bool { return k == parts+1 }, 0},
		{"all of them before the last part before it, and right after it", nil, func(k, parts int) bool { return k == parts-1 || k == parts+1 }, 30},
		{"all of them right before it, and after the first part after it", nil, func(k, parts int) bool { return k == parts || k == parts+2 }, 30},
		{untold, nil, func(k, parts int) bool { return k == parts || k == parts+1 }, 30},
	} {
		m := &lateMachine{busyMachine: newBusyMachine(16 << 20), takes: time.Millisecond}
		m.room = 64 << 20
		place := func(i int) int { return i*far + i%8 }
		step, lines, parts, had := 0, 0, 0, int64(0)
		line := func() { // a new place each time
			m.write(0, lines%60*far+30+lines/60*6, 0)
			lines++
		}
		m.between = func(k, n int) {
			if n > parts {
				parts = n
			}
			has := atomic.LoadInt64(&m.disks[0].read)
			if n > 0 && (k == n || k == n+2) && has-had > hotNext {
				t.Errorf("%s: %d bytes are read next to the moment", c.name, has-had)
			}
			had = has
			if m.unseen = ""; c.name == untold && k == n && step <= 32 {
				m.unseen = "too busy"
			}
			switch {
			case step > 50:
			case k == 0: // the step begins: each of the 60 every third time, in the order in which they are read
				for i := step % 3; i < 60; i += 3 {
					m.write(0, place(i), 0)
				}
				m.write(0, place(most), 0)
				step++
			case step > 12 && c.often != nil && c.often(k, n):
				line()
				m.write(0, place(most), 0) // this one begins when that one is done, and so on
				line()
			case step <= 12 && (k == n || k == n+1), step <= 32 && c.all != nil && c.all(k, n): // (at first so that all of them are known)
				line()
				for i := most; i >= 0; i-- {
					m.write(0, place(i), 0)
				}
				line()
			}
		}
		tg, r := m.targets()
		disks := m.opened()
		m.between(0, 0)
		res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 1, Final: true, Settle: m, RefuseMixed: true})
		if err != nil || !res.Moment.Exact || parts < 4 || res.Moment.Rounds < c.rounds || c.rounds == 0 && res.Moment.Rounds > 18 {
			t.Errorf("%s: %v, %+v", c.name, err, res.Moment)
		}
		if bad := m.torn(tg); bad != "" {
			t.Errorf("%s: %s", c.name, bad)
		}
		t.Logf("%s: %d rounds, %d looks in up to %d parts", c.name, res.Moment.Rounds, m.looks, parts)
	}
}

// What was written during a look is read again in whole pieces: the record of a volume that
// begins anywhere on its drive names it by odd numbers.
func TestLooksKeepWholePieces(t *testing.T) {
	const g = settleGrain
	for _, c := range []struct {
		late Extent
		held []Extent
	}{
		{Extent{5*g + 512, 512}, []Extent{{4 * g, g}, {6 * g, g}}},
		{Extent{4*g + 512, g}, []Extent{{6 * g, g}}},
		{Extent{0, g}, []Extent{{4 * g, 3 * g}}},
	} {
		if got := SubtractExtents([]Extent{{4 * g, 3 * g}}, wholePieces([]Extent{c.late}, 100*g)); !reflect.DeepEqual(got, c.held) {
			t.Errorf("late %v: held %v, want %v", c.late, got, c.held)
		}
	}
}
