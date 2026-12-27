package wintrack

import (
	"errors"
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// readRec is a read as the kernel's session tells it.
func readRec(disk uint32, off, n uint64, ts int64) Record {
	r := writeRec(disk, off, n, ts)
	r.Opcode = opDiskRead
	return r
}

func steps(t *testing.T, tr *Tracker, nums []uint32, since ...string) []Stepped {
	t.Helper()
	l := tr.Step(nums, since, nil, nil)
	for _, r := range l {
		if r.Err != nil || r.Token == "" {
			t.Fatalf("step: %+v", l)
		}
	}
	return l
}

// wrote has a write of n bytes shown and counted.
func (f *fake) wrote(disk uint32, off, n uint64) {
	f.event(func(ts int64) Record { return writeRec(disk, off, n, ts) })
	f.mu.Lock()
	f.counts[disk] += n
	f.mu.Unlock()
}

// A step says what was written since the cut it is asked from, of all disks at
// one moment, and writes nothing itself: a volume that is read while Windows
// runs may be the one that the test file lies on, and a step that writes there
// would never find it at rest.
func TestStepSaysWhatWasWritten(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	for d := uint32(0); d < 2; d++ {
		if err := tr.Add(d, 10*gib); err != nil {
			t.Fatal(err)
		}
	}
	c, errs := tr.CutDisks([]uint32{0, 1})
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	f.onMarker = func() { t.Error("a step wrote to the test file") }
	f.wrote(0, gib, 4096)
	f.wrote(1, 2*gib, 4096)
	at := time.Now()
	a := steps(t, tr, []uint32{0, 1}, c...)
	want := func(what string, got, l []transfer.Extent) {
		t.Helper()
		if len(got)+len(l) > 0 && !reflect.DeepEqual(got, l) {
			t.Fatalf("%s: %v, want %v", what, got, l)
		}
	}
	// (The marks of the pass's own cut are writes to disk 0 like any other.)
	want("disk 0, since the pass's cut", a[0].Written, []transfer.Extent{ext(probeOff, Granularity), ext(gib, Granularity)})
	want("disk 1, since the pass's cut", a[1].Written, []transfer.Extent{ext(2*gib, Granularity)})
	if a[0].At.Before(at) || time.Since(a[0].At) > time.Minute || !a[0].At.Equal(a[1].At) {
		t.Fatalf("the moments: %v and %v", a[0].At, a[1].At)
	}
	f.wrote(1, 3*gib, 4096)
	b := steps(t, tr, []uint32{0, 1}, a[0].Token, a[1].Token)
	want("disk 0, second step", b[0].Written, nil)
	want("disk 1, second step", b[1].Written, []transfer.Extent{ext(3*gib, Granularity)})
	want("disk 1, begun", b[1].Begun, []transfer.Extent{ext(3*gib, Granularity)})
	b = steps(t, tr, []uint32{0, 1}, b[0].Token, b[1].Token)
	want("nothing was written", append(b[1].Written, b[1].Begun...), nil)
}

// Places that are written to all the time are read right before a step's moment and right
// after it. The step says for each of these looks what may have changed meanwhile what it
// read: before the moment what was written from the look's beginning on, after it what had
// begun when the look was over. The trace shows both only later.
func TestStepSaysWhatWasWrittenAroundItsMoment(t *testing.T) {
	at := func(l ...int64) (e []transfer.Extent) {
		for _, g := range l {
			e = append(e, ext(g*gib, 4096))
		}
		return e
	}
	for _, c := range []struct {
		name       string
		times      int64 // the trace says so many times how long a write took (0: once)
		way        error
		late, soon [][]transfer.Extent
	}{
		{"", 0, nil, [][]transfer.Extent{at(2, 3, 9), at(3)}, [][]transfer.Extent{at(4, 5, 8), at(4, 5, 6, 8)}},
		{"times that are not right", 3, nil, [][]transfer.Extent{at(2, 3, 9), at(3)}, [][]transfer.Extent{at(4, 5, 6, 7, 8), at(4, 5, 6, 7, 8)}},
		{"a write that was not seen to end", 0, errors.New("not supported"), [][]transfer.Extent{at(2, 3, 9), at(3)}, nil},
	} {
		f := newFake()
		tr, _ := start(t, f, Config{WayLimit: 40 * time.Millisecond})
		tr.Add(1, 10*gib)
		cut, _ := tr.Cut(1)
		f.tookTimes = c.times
		if err := tr.CanStep([]uint32{1}); err != nil {
			t.Fatal(err)
		}
		f.way = func(uint32) (uint32, error) { return 0, c.way }
		var shown []func() // what the trace shows only at the next flush
		looked := false
		f.onFlush = func() {
			if looked {
				looked = false
				began := f.now()
				f.event(func(ts int64) Record { return took(writeRec(1, 7*gib, 4096, ts), ts-began) })
				f.counts[1] += 4096
			}
			for _, show := range shown {
				show()
			}
			shown = nil
		}
		ends := func(g uint64, began int64) { // a write that began then ends when the looks are over
			shown = append(shown, func() {
				f.event(func(ts int64) Record {
					if began == 0 {
						return writeRec(1, g*gib, 4096, ts)
					}
					return took(writeRec(1, g*gib, 4096, ts), ts-began)
				})
				f.counts[1] += 4096
			})
		}
		later := func(g uint64) { // a write that ends now
			r := writeRec(1, g*gib, 4096, f.now())
			f.counts[1] += 4096
			shown = append(shown, func() { tr.Record(r) })
		}
		f.wrote(1, gib, 4096)
		s := tr.Step([]uint32{1}, []string{cut}, []func(){
			func() { f.wrote(1, 2*gib, 4096); later(9) },
			func() { later(3) },
		}, []func(){
			func() { f.wrote(1, 4*gib, 4096); ends(5, f.now()) },
			func() { ends(6, f.now()); ends(8, 0); looked = true },
		})
		r := s[0]
		if r.Err != nil || len(shown) > 0 || (r.Unseen != "") != (c.way != nil) {
			t.Fatalf("%s: %+v, not shown: %d", c.name, r, len(shown))
		}
		if !reflect.DeepEqual(r.Late, c.late) || !reflect.DeepEqual(r.Soon, c.soon) {
			t.Errorf("%s: late %v, want %v\nsoon %v, want %v", c.name, r.Late, c.late, r.Soon, c.soon)
		}
		if !reflect.DeepEqual(r.Written, at(1, 2, 3, 9)) || !reflect.DeepEqual(r.Begun, at(1, 2, 3, 4, 5, 6, 7, 8, 9)) {
			t.Errorf("%s: written %v, begun %v", c.name, r.Written, r.Begun)
		}
		f.way = nil
		if r = steps(t, tr, []uint32{1}, r.Token)[0]; r.Late != nil || r.Soon != nil || !reflect.DeepEqual(r.Written, at(4, 5, 6, 7, 8)) {
			t.Errorf("%s: a step without looks: %+v", c.name, r)
		}
	}
}

// A write is an event only when it has ended. One that was on its way at the
// moment of the step may have reached the disk already where the round before
// it read: it is named as begun, and the next step names it as written. A disk
// that never is without anything on its way leaves that open, and says so.
func TestStepNamesWhatWasOnItsWay(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{WayLimit: 40 * time.Millisecond})
	tr.Add(1, 10*gib)
	c, _ := tr.Cut(1)
	s := steps(t, tr, []uint32{1}, c)[0]
	looks := 0
	f.way = func(uint32) (uint32, error) {
		if looks++; looks < 3 {
			return 1, nil
		}
		if looks == 3 { // it ends now, after the moment of the step
			f.wrote(1, gib, 8192)
		}
		return 0, nil
	}
	b := steps(t, tr, []uint32{1}, s.Token)[0]
	if len(b.Written) != 0 || !reflect.DeepEqual(b.Begun, []transfer.Extent{ext(gib, 8192)}) || b.Unseen != "" {
		t.Fatalf("a write that was on its way: %+v", b)
	}
	f.way = nil
	if c := steps(t, tr, []uint32{1}, b.Token)[0]; !reflect.DeepEqual(c.Written, []transfer.Extent{ext(gib, 8192)}) {
		t.Fatalf("the step after it: %+v", c)
	} else {
		b = c
	}
	for _, x := range []struct {
		way  func(uint32) (uint32, error)
		want string
	}{
		{func(uint32) (uint32, error) { return 2, nil }, "PhysicalDrive1 was too busy to see within 40ms that every read and write on its way to it had ended"},
		{func(uint32) (uint32, error) { return 0, errors.New("not supported") }, "PhysicalDrive1 keeps no count of what is on its way to it (not supported)"},
	} {
		f.way = x.way
		if b = steps(t, tr, []uint32{1}, b.Token)[0]; !strings.Contains(b.Unseen, x.want) {
			t.Fatalf("unseen: %q, want %q", b.Unseen, x.want)
		}
		if err := tr.CanStep([]uint32{1}); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Fatalf("can step: %v, want %q", err, x.want)
		}
	}
	f.way = nil
	if err := tr.CanStep([]uint32{1}); err != nil {
		t.Fatal(err)
	}
}

// Windows hands over what a flush finds with the next one only. The next one came after
// 100 ms, twice for each step, and a round has to end before a program writes to the
// same place again.
func TestTheSecondFlushComesSoon(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	tr.Add(1, 10*gib)
	c, _ := tr.Cut(1)
	var held, found []func() // what the trace has not handed over yet
	var last time.Time
	var waits []time.Duration
	f.hold = func(show func()) { held = append(held, show) }
	f.onFlush = func() {
		for _, show := range found {
			show()
		}
		if !last.IsZero() {
			waits = append(waits, time.Since(last))
		}
		last, found, held = time.Now(), held, nil
	}
	steps(t, tr, []uint32{1}, c)
	if len(waits) != 3 { // two marks, two flushes for each
		t.Fatalf("%d flushes", len(waits)+1)
	}
	for _, w := range waits {
		if w > 60*time.Millisecond {
			t.Errorf("the next flush came after %v", w)
		}
	}
}

// What was on its way at a look is taken off its count only when that is certain. Taken
// off wrongly, a write that is still on its way would be missing among those named as
// begun, and a round would pass for one moment that is none.
func TestALookTakesOffOnlyWhatIsCertain(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{WayLimit: 30 * time.Millisecond})
	tr.Add(1, 10*gib)
	if err := tr.CanStep([]uint32{1}); err != nil { // its read shows that the times are right
		t.Fatal(err)
	}
	f.sl = 100
	tr.glance(&glance{disk: 1, from: 5000, to: 5020, left: 2})
	for _, x := range []struct {
		what         string
		disk         uint32
		began, ended int64
		left         uint32
	}{
		{"ended before the look", 1, 4000, 4900, 2},
		{"ended while it was taken", 1, 4000, 5015, 2},
		{"ended right after it", 1, 4000, 5025, 2},
		{"began after it", 1, 5100, 5200, 2},
		{"began while it was taken", 1, 5010, 5200, 2},
		{"began right before it", 1, 4995, 5200, 2},
		{"on another disk", 0, 4000, 5200, 2},
		{"on its way", 1, 4000, 5200, 1},
		{"on its way for long", 1, 100, 90000, 0},
		{"on its way, one more than were counted", 1, 100, 90000, 0},
	} {
		if tr.passed(1) != (tr.glances[0].left == 0) {
			t.Fatal("passed with some left")
		}
		tr.Record(took(writeRec(x.disk, gib, 4096, x.ended), x.ended-x.began))
		if got := tr.glances[0].left; got != x.left {
			t.Errorf("%s: %d left, want %d", x.what, got, x.left)
		}
	}
	if !tr.passed(1) || tr.passed(0) {
		t.Error("passed")
	}
	tr.Record(writeRec(1, gib, 4096, 5200)) // how long it took is not said

	// The times are not believed where those of the tracker's own read are wrong: then
	// only a disk with nothing on its way will do.
	tr.glance(nil)
	f.tookTimes = 3
	f.way = func(uint32) (uint32, error) { return 1, nil }
	if err := tr.CanStep([]uint32{1}); err == nil || tr.timed {
		t.Errorf("believed (%v)", err)
	}
	if tr.glance(&glance{disk: 1, left: 1}); len(tr.glances) != 0 {
		t.Error("a look that nothing can be taken off is kept")
	}
	f.way = nil
	if err := tr.CanStep([]uint32{1}); err != nil {
		t.Error(err)
	}
}

// Windows counts what goes to its disks only when some program has asked for it, and
// asking the disk itself is not enough (lab, Server 2008 R2 and 2025 as they were
// installed, 2026-12-26): no step was possible there, and no trace was checked. So the
// tracker asks before the first disk comes, and no longer than it runs.
func TestTheDisksAreCountedAsLongAsTheTrackerRuns(t *testing.T) {
	f := newFake()
	f.onDemand = true
	tr, _ := start(t, f, Config{})
	if err := tr.Add(1, 10*gib); err != nil {
		t.Fatal(err)
	}
	if err := tr.CanStep([]uint32{1}); err != nil {
		t.Fatalf("no step on a Windows where nobody has asked for the counters before: %v", err)
	}
	f.mu.Lock()
	f.counts[1] += 4096 // a write that the trace does not show
	f.mu.Unlock()
	if _, err := tr.Cut(1); err == nil || !strings.Contains(err.Error(), "the trace misses writes on this system") {
		t.Fatalf("the trace is not checked against the counters: %v", err)
	}
	if tr.Close(); f.asked {
		t.Fatal("Windows goes on counting for a tracker that has ended")
	}

	// Without counters it works as it did: Windows can refuse.
	f = newFake()
	f.noCount, f.countErr = true, errors.New("not supported")
	tr, _ = start(t, f, Config{})
	defer tr.Close()
	if err := tr.Add(1, 10*gib); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Cut(1); err != nil {
		t.Fatal(err)
	}
}

// A final copy makes hundreds of steps. The cuts of the copies before it still
// answer: when it breaks off, the next copy asks from there, and would compare
// the whole disk otherwise, hours of it on a file server.
func TestStepsLeaveTheEarlierCutsAlone(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	tr.Add(1, 100*gib)
	var before []string
	for i := 0; i < 3; i++ {
		tok, err := tr.Cut(1)
		if err != nil {
			t.Fatal(err)
		}
		before = append(before, tok)
		f.wrote(1, uint64(i)*gib, 4096)
	}
	tok := before[2]
	const n = 5 * keepCuts
	for i := 0; i < n; i++ {
		if i > 0 {
			f.wrote(1, uint64(10+i)*gib, 4096)
		}
		s := steps(t, tr, []uint32{1}, tok)[0]
		if len(s.Written) != 1 {
			t.Fatalf("step %d: %v", i, s.Written)
		}
		tok = s.Token
	}
	for i, tok := range before {
		if got, err := tr.Since(1, tok); err != nil || len(got) != 3-i+n-1 {
			t.Fatalf("since cut %d: %d areas, %v; want %d", i, len(got), err, 3-i+n-1)
		}
	}
	f.wrote(1, gib/2, 4096)
	tr.Cut(1)
	if got, err := tr.Since(1, tok); err != nil || !reflect.DeepEqual(got, []transfer.Extent{ext(gib/2, Granularity)}) {
		t.Fatalf("since the last step: %v, %v", got, err)
	}
}

// What a step cannot know it says, and the steps after it are believed again.
func TestStepThatDoesNotKnow(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{DrainTimeout: 30 * time.Millisecond})
	tr.Add(1, 10*gib)
	c, _ := tr.Cut(1)
	s := steps(t, tr, []uint32{1}, c)[0]
	fails := func(what, want string) {
		t.Helper()
		r := tr.Step([]uint32{1}, []string{s.Token}, nil, nil)[0]
		if r.Err == nil || !strings.Contains(r.Err.Error(), want) {
			t.Fatalf("%s: %+v, want %q", what, r, want)
		}
		if r.Token != "" {
			s.Token = r.Token
		}
	}
	f.mu.Lock()
	f.lostN += 3
	f.mu.Unlock()
	fails("lost events", "3 event(s) or buffer(s) of the trace were lost")
	if _, err := tr.Since(1, c); err == nil {
		t.Fatal("an answer over the step in which events were lost")
	}
	s = steps(t, tr, []uint32{1}, s.Token)[0]
	// Whether this Windows shows a read of the disk is found out without a cut:
	// one that does not come back leaves what was written before it unknown, and
	// every copy would compare whole disks because it was tried.
	c, _ = tr.Cut(1)
	f.wrote(1, gib, 4096)
	f.readEcho = "none"
	if err := tr.CanStep([]uint32{1}); err == nil || !strings.Contains(err.Error(), "did not show a read of PhysicalDrive1") {
		t.Fatalf("a trace without the reads: %v", err)
	}
	tr.Cut(1)
	if got, err := tr.Since(1, c); err != nil || !reflect.DeepEqual(got, []transfer.Extent{ext(gib, Granularity)}) {
		t.Fatalf("after the trial: %v, %v", got, err)
	}
	fails("a trace without the reads", "did not show a read of PhysicalDrive1")
	f.readEcho = "elsewhere"
	fails("somebody else's read", "did not show a read of PhysicalDrive1")
	f.readEcho, f.readErr = "", errors.New("a bad sector")
	fails("a disk that cannot be read", "PhysicalDrive1 could not be read: a bad sector")
	f.readErr = nil
	if err := tr.CanStep([]uint32{1, 5}); err == nil || !strings.Contains(err.Error(), "PhysicalDrive5 is not tracked") {
		t.Fatalf("a disk that is not on record: %v", err)
	}
	tr.Stopped(errors.New("ended by another program"))
	if r := tr.Step([]uint32{1}, []string{s.Token}, nil, nil)[0]; r.Err == nil {
		t.Fatal("a step of a record that has ended")
	}
	if err := tr.CanStep([]uint32{1}); err == nil {
		t.Fatal("a record that has ended can step")
	}
}

// An ordinary session is believed only at moments at which nothing is written,
// which a busy disk does not have: it makes no steps, and its record stays.
func TestAnOrdinarySessionMakesNoSteps(t *testing.T) {
	f := newFake()
	f.ordinary = true
	tr, _ := start(t, f, Config{})
	tr.Add(1, 10*gib)
	c, _ := tr.Cut(1)
	if err := tr.CanStep([]uint32{1}); err == nil {
		t.Fatal("it can")
	}
	if r := tr.Step([]uint32{1}, []string{c}, nil, nil)[0]; r.Err == nil {
		t.Fatalf("it did: %+v", r)
	}
	f.wrote(1, gib, 4096)
	tr.Cut(1)
	if got, err := tr.Since(1, c); err != nil || len(got) != 1 {
		t.Fatalf("its record: %v, %v", got, err)
	}
}

// Programs write without a break while steps are made. Whatever the moments
// are: a write that ended up to a step's moment since the one before is in its
// answer, and one that had begun by then, whether it has ended or not, is among
// those named as begun, or the step says that one may be missing.
func TestStepsBesideProgramsThatWrite(t *testing.T) {
	besidePrograms(t, false)
}

// A disk that programs use is hardly ever without a read or a write on its way: on the
// lab one that took 7 MB/s was seen so at 2 looks in 100, and for up to 3 seconds not
// once (2026-12-26). It need not be: the trace says of each how long it took, so of what
// was on its way at a look it is known when all of it has ended.
func TestStepsOnADiskThatIsNeverAtRest(t *testing.T) {
	besidePrograms(t, true)
}

func besidePrograms(t *testing.T, never bool) {
	f := newFake()
	f.noCount = true
	cfg := Config{WayLimit: 5 * time.Millisecond}
	if never {
		cfg.WayLimit = 5 * time.Second
	}
	tr, _ := start(t, f, cfg)
	tr.Add(1, 1000*gib)
	type op struct {
		off, began, ended int64
		read              bool
	}
	var mu sync.Mutex
	var ops []*op
	way := 0
	f.way = func(uint32) (uint32, error) { mu.Lock(); defer mu.Unlock(); return uint32(way), nil }
	// In Windows' order: counted, then timed; timed again, then no longer counted.
	begin := func(r *rand.Rand) *op {
		mu.Lock()
		way++
		mu.Unlock()
		return &op{off: r.Int63n(100000) << 20, began: f.now(), read: never && r.Intn(3) == 0}
	}
	end := func(o *op) {
		o.ended = f.event(func(ts int64) Record {
			rec := writeRec
			if o.read {
				rec = readRec
			}
			return took(rec(1, uint64(o.off), 4096, ts), ts-o.began)
		})
		mu.Lock()
		way--
		if !o.read {
			ops = append(ops, o)
		}
		mu.Unlock()
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func(chain bool, r *rand.Rand) {
			defer wg.Done()
			for o := begin(r); ; {
				time.Sleep(time.Duration(r.Intn(900)) * time.Microsecond)
				var next *op
				if chain { // begun before the one before it ends
					next = begin(r)
				}
				end(o)
				select {
				case <-stop:
					if next != nil {
						end(next)
					}
					return
				default:
				}
				if o = next; o == nil {
					time.Sleep(time.Duration(r.Intn(2500)) * time.Microsecond)
					o = begin(r)
				}
			}
		}(never && w == 0, rand.New(rand.NewSource(int64(w))))
	}
	if err := tr.CanStep([]uint32{1}); never && err != nil {
		t.Errorf("no step beside programs that always have something on its way: %v", err)
	}
	moment := func() int64 { tr.mu.Lock(); defer tr.mu.Unlock(); return tr.disks[1].lastCut }
	c, _ := tr.Cut(1)
	s := steps(t, tr, []uint32{1}, c)[0]
	type round struct {
		from, to int64
		Stepped
	}
	var rounds []round
	for i := 0; i < 60; i++ {
		from := moment()
		time.Sleep(time.Duration(i%4) * time.Millisecond)
		s = steps(t, tr, []uint32{1}, s.Token)[0]
		rounds = append(rounds, round{from, moment(), s})
	}
	close(stop)
	wg.Wait()
	named := func(l []transfer.Extent, off int64) bool {
		for _, e := range l {
			if e.Offset <= off && off < e.Offset+e.Length {
				return true
			}
		}
		return false
	}
	unseen, onWay := 0, 0
	for i, r := range rounds {
		if r.Unseen != "" {
			unseen++
		}
		for _, o := range ops {
			if o.ended > r.from && o.ended <= r.to && !named(r.Written, o.off) {
				t.Fatalf("step %d (%d to %d): the write %+v is not in its answer", i, r.from, r.to, o)
			}
			if o.began <= r.to && o.ended > r.from {
				if o.ended > r.to {
					onWay++
				}
				if !named(r.Begun, o.off) && r.Unseen == "" {
					t.Fatalf("step %d (%d to %d): the write %+v is not named as begun", i, r.from, r.to, o)
				}
			}
		}
	}
	if onWay == 0 || unseen == len(rounds) || never && unseen > 0 {
		t.Fatalf("%d writes, %d on their way at a step, %d of %d steps left something open: this shows nothing", len(ops), onWay, unseen, len(rounds))
	}
}
