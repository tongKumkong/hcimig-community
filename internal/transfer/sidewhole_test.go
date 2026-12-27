package transfer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// quickSide: what sideJudge does in seconds takes it milliseconds.
func quickSide(t *testing.T) {
	const ms = time.Millisecond
	was, ahead, wait := sideEvery, aheadBytes, aheadTime
	aheadBytes, aheadTime = 0, 4*ms // what counts is aheadBlocks
	sideEvery = sideTimes{tick: 2 * ms, settle: 4 * ms, steady: 40 * ms, begin: time.Second, window: 16 * ms, most: 60 * ms, bytes: 1 << 20,
		worth: 20 * ms, hold: 60 * ms, holdMost: 2 * time.Second, test: 50 * ms, testMost: time.Second, other: 100 * ms, held: 2 * time.Second, even: 60 * ms}
	t.Cleanup(func() { sideEvery, aheadBytes, aheadTime = was, ahead, wait })
}

// inTime: once says what was too slow or came too late. A machine that has much else to do
// may be slow, but not three times in a row, unless it is late with everything: what takes
// milliseconds here cannot be judged then. (With the race detector it always is slow.)
func inTime(t *testing.T, once func() (slow string)) {
	t.Helper()
	for try := 1; ; try++ {
		wakes := wakesLate()
		slow := once()
		late := wakes()
		if slow == "" || raceOn || t.Failed() {
			return
		}
		if try == 3 {
			if late > 300*time.Microsecond {
				t.Logf("not judged, because this machine wakes up %s late on average: %s", late, slow)
				return
			}
			t.Error(slow)
			return
		}
	}
}

// wakesLate measures how much later than asked this machine wakes up a sleeper, on
// average, until the function that it returns is called.
func wakesLate() (stop func() time.Duration) {
	end, said := make(chan struct{}), make(chan time.Duration)
	go func() {
		var late time.Duration
		n := time.Duration(0)
		for {
			select {
			case <-end:
				if n == 0 {
					n = 1
				}
				said <- late / n
				return
			default:
			}
			at := time.Now()
			time.Sleep(time.Millisecond)
			late += time.Since(at) - time.Millisecond
			n++
		}
	}()
	return func() time.Duration { close(end); return <-said }
}

// For sidescp_test.go, which lies outside of this package because internal/scp uses it.
var (
	QuickSide = quickSide
	MemPass   = memPass
	InTime    = inTime
)

func MemDisk(name string, size int64) (d TargetDisk, holds func() []byte) {
	m := &memTarget{name: name, data: make([]byte, size)}
	return m, m.snapshot
}

// sideSlow is storage in real time. All reads are of sideBS.
type sideSlow struct {
	each, all float64       // bytes a second: of one disk, and of all together; 0: any
	jump      time.Duration // until the heads are at another disk

	mu   sync.Mutex
	free map[int]time.Time // the disk has done what was asked for by then
	done time.Time         // so has the storage
	last int
	now  map[int]int // reads under way
	most int         // so many disks were read at the same time
}

func (s *sideSlow) read(disk int) {
	s.mu.Lock()
	if s.free == nil {
		s.free, s.now = map[int]time.Time{}, map[int]int{}
	}
	s.now[disk]++
	if len(s.now) > s.most {
		s.most = len(s.now)
	}
	until := time.Now()
	after := func(t *time.Time, d time.Duration) {
		if t.Before(time.Now()) {
			*t = time.Now()
		}
		if *t = t.Add(d); t.After(until) {
			until = *t
		}
	}
	if s.each > 0 {
		f := s.free[disk]
		after(&f, time.Duration(sideBS/s.each*1e9))
		s.free[disk] = f
	}
	if s.all > 0 {
		d := time.Duration(sideBS / s.all * 1e9)
		if s.last != disk {
			d += s.jump
		}
		s.last = disk
		after(&s.done, d)
	}
	s.mu.Unlock()
	time.Sleep(time.Until(until))
	s.mu.Lock()
	if s.now[disk]--; s.now[disk] == 0 {
		delete(s.now, disk)
	}
	s.mu.Unlock()
}

// same: the new VM's disks hold what the source holds.
func (g *sideRig) same(what string) {
	g.t.Helper()
	for i, s := range g.srcs {
		if !bytes.Equal(s.data, g.r.Disks[i].(*memTarget).snapshot()) {
			g.t.Fatalf("%s: disk %d of the new VM is not what the source is", what, i)
		}
	}
}

// ends collects what the trail says at the end of each disk, and the lines on how many
// are read at once.
type sideTrail struct {
	mu    sync.Mutex
	ends  map[int]int // disks_at_once
	lines []string
	held  map[int]int // so often the pace of that disk said that the copy holds up the writes
}

func (g *sideRig) trail() *sideTrail {
	l := &sideTrail{ends: map[int]int{}, held: map[int]int{}}
	g.said = func(e *trace.Event) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if e.F["breaks"] != nil && strings.HasPrefix(e.Msg, "this machine's writes are held up by the copy") {
			l.held[e.F["disk"].(int)]++
		}
		if n, ok := e.F["disks_at_once"].(int); e.Step == "disk.send" && ok && e.Ph != trace.PhStart {
			if e.IsSpanEnd() {
				l.ends[e.F["disk"].(int)] = n
			} else {
				l.lines = append(l.lines, e.Msg)
			}
		}
	}
	return l
}

// The first copy of a machine whose disks have a ceiling of their own reads several at
// once, and takes a part of the time. What it says of itself adds up.
func TestAFirstCopyReadsDisksAtOnceWhereThatPays(t *testing.T) {
	quickSide(t)
	for _, through := range []bool{false, true} {
		for _, workers := range []int{4, -1} {
			inTime(t, func() string { return firstCopy(t, through, workers) })
		}
	}
}

func firstCopy(t *testing.T, through bool, workers int) (slow string) {
	g, store := newSideRig(t), &sideSlow{each: 60e6}
	trail := g.trail()
	var mu sync.Mutex
	var said []Progress
	disks := g.open(!through, func(disk int, _ int64) { store.read(disk) })
	if through {
		for i, d := range disks {
			disks[i] = sidePort{d.(*watchedView)}
		}
	}
	one := time.Duration(float64(sideDisksN*sideN*sideBS) / store.each * 1e9)
	began := time.Now()
	res, err := g.pass(disks, SendOptions{Workers: workers, Progress: func(p Progress) { mu.Lock(); said = append(said, p); mu.Unlock() }})
	took := time.Since(began)
	if err != nil || res.Memo == nil {
		t.Fatalf("through %v: %v", through, err)
	}
	g.same(fmt.Sprint("through ", through))
	if workers > 0 && g.most > workers {
		t.Errorf("through %v: %d reads at once with %d workers", through, g.most, workers)
	}
	most := 0
	for i, st := range res.Disks {
		if st.Disk != i || st.Blocks != sideN || st.Unchanged+st.SentBlocks+st.ZeroBlocks != sideN {
			t.Errorf("through %v: disk %d: %+v", through, i, st)
		}
		if trail.ends[i] > most {
			most = trail.ends[i]
		}
	}
	var before Progress
	var read int64
	for _, p := range said {
		left := p.TotalSize - p.TotalDone
		if p.TotalDone < before.TotalDone || left < 0 || p.SentBytes < before.SentBytes {
			t.Errorf("through %v: %+v after %+v", through, p, before)
		}
		if p.Phase != "syncing" {
			continue
		}
		if p.AtOnce < 1 || p.AtOnce > sideMost || p.Longest > left || p.Longest*sideDisksN < left || p.Through < before.Through || p.Through+p.AtOnce > sideDisksN && left > 0 {
			t.Errorf("through %v: %+v after %+v", through, p, before)
		}
		if p.Disk != before.Disk { // the manager adds up what each of them says
			read += before.ReadBytes
		}
		before = p
	}
	if read += before.ReadBytes; read != sideDisksN*sideN*sideBS || before.Through != sideDisksN {
		t.Errorf("through %v: %d bytes read and %d disks done as reported, want %d and %d", through, read, before.Through, sideDisksN*sideN*sideBS, sideDisksN)
	}
	// How many times as fast is shown where time is not real (sidesim_test.go). One that has
	// just lost its place still has blocks in work.
	if took > one*19/20 || store.most < 2 || most < store.most-1 || most > store.most {
		return fmt.Sprintf("through %v, workers %d: %v, one disk after another takes %v; %d disks at once, %d in the trail\n%s", through, workers, took, one, store.most, most, strings.Join(trail.lines, "\n"))
	}
	return ""
}

// sidePort is a disk that a platform hands out, and has ready after a while.
type sidePort struct{ *watchedView }

func (sidePort) SharedStorage() {}

// workDisk is a disk of a machine at work. small: how long a small read takes there now.
type workDisk struct {
	*watchedView
	small func(disk int) time.Duration
}

func (d workDisk) ProbeRead(int64) (time.Duration, error) { return d.small(d.idx), nil }
func (d workDisk) DiskLoad() (DiskLoad, bool)             { return DiskLoad{}, false }

// On a machine at work another disk is read where that costs the programs nothing on the
// disks that are read. What the copy of such a disk costs them there is another matter.
func TestAFirstCopyOfAMachineAtWork(t *testing.T) {
	quickSide(t)
	quickPace(t)
	sideEvery.window, sideEvery.most = 50*time.Millisecond, 300*time.Millisecond // a pace judges every 25 ms here
	for _, c := range []struct {
		name         string
		own, another time.Duration // small reads take so much longer beside the copy of the same disk, and of each other one
	}{
		{"each disk on storage of its own", 800 * time.Microsecond, 0},
		{"one storage", 0, 800 * time.Microsecond},
	} {
		inTime(t, func() string {
			g, store := sideRigOf(t, sideN, sideN, sideN), &sideSlow{each: 80e6}
			trail := g.trail()
			var mu sync.Mutex
			last := map[int]time.Time{} // it is read, or was a moment ago
			disks := g.open(true, func(disk int, _ int64) {
				store.read(disk)
				mu.Lock()
				last[disk] = time.Now()
				mu.Unlock()
			})
			for i, d := range disks {
				disks[i] = workDisk{d.(ownWatched).watchedView, func(disk int) time.Duration {
					took := 200 * time.Microsecond
					store.mu.Lock()
					if store.now[disk] > 0 {
						took += c.own
					}
					store.mu.Unlock()
					mu.Lock()
					defer mu.Unlock()
					for o, at := range last {
						if o != disk && time.Since(at) < 10*time.Millisecond {
							took += c.another
						}
					}
					return took
				}}
			}
			if _, err := g.pass(disks, SendOptions{Yield: true}); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			g.same(c.name)
			said := strings.Join(trail.lines, "\n")
			stay, wait := strings.Contains(said, "are read at once from here on"), strings.Contains(said, "wait longer for their own reads then: 1.0 ms, 0.2 without it")
			if stay != (c.another == 0) || wait != (c.another > 0) {
				return fmt.Sprintf("%s: another disk stays: %v, the programs wait: %v\n%s", c.name, stay, wait, said)
			}
			return ""
		})
	}
}

// Where all disks have one ceiling the copy goes back to one: a disk that was begun on
// trial goes on later where it stood.
func TestAFirstCopyReadsOneDiskWhereMoreDoNotPay(t *testing.T) {
	quickSide(t)
	for name, kind := range map[string]func() *sideSlow{
		"one storage":   func() *sideSlow { return &sideSlow{all: 120e6} },
		"spinning disk": func() *sideSlow { return &sideSlow{all: 200e6, jump: 2 * time.Millisecond} },
	} {
		inTime(t, func() string {
			g, store := newSideRig(t), kind()
			trail := g.trail()
			if _, err := g.pass(g.open(true, func(disk int, _ int64) { store.read(disk) }), SendOptions{}); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			g.same(name)
			// Between the trials one is read, and what was read is not read again.
			if n := len(g.order); n > sideDisksN*sideN+sideDisksN*allocCheckFirst {
				t.Errorf("%s: %d reads for %d blocks", name, n, sideDisksN*sideN)
			}
			later := 0
			for _, l := range trail.lines {
				if strings.Contains(l, "goes on later") {
					later++
				}
			}
			if store.most != 2 || later == 0 {
				return fmt.Sprintf("%s: %d disks at once, %d were put back:\n%s", name, store.most, later, strings.Join(trail.lines, "\n"))
			}
			return ""
		})
	}
}

// One disk at a time, by their numbers, where nobody said that more is right.
func TestOneDiskAfterAnother(t *testing.T) {
	quickSide(t)
	for _, c := range []struct {
		name              string
		own, older, whole bool
		most              int
	}{
		{name: "a source with a way of its own"},
		{name: "an older new VM", own: true, older: true},
		{name: "a new VM that tells all of a disk at once", own: true, whole: true},
		{name: "the manager allows one", own: true, most: 1},
	} {
		g, store := newSideRig(t), &sideSlow{each: 200e6}
		g.r.older, g.r.whole = c.older, c.whole
		o := SendOptions{}
		if c.most > 0 {
			o.DisksAtOnce = func() int { return c.most }
		}
		if _, err := g.pass(g.open(c.own, func(disk int, _ int64) { store.read(disk) }), o); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		g.same(c.name)
		last, turns := -1, 0
		for _, d := range g.order {
			if d != last {
				last = d
				turns++
			}
		}
		if store.most > 1 || turns != sideDisksN {
			t.Errorf("%s: %d disks at once, %d times another one", c.name, store.most, turns)
		}
	}
}

// What the manager allows changes while the copy runs.
func TestFewerDisksAreAllowedMeanwhile(t *testing.T) {
	quickSide(t)
	inTime(t, func() string {
		g, store := newSideRig(t), &sideSlow{each: 60e6}
		var allowed, reads, late int32 = 4, 0, 0
		disks := g.open(true, func(disk int, _ int64) {
			store.read(disk)
			switch n := atomic.AddInt32(&reads, 1); {
			case n == sideDisksN*sideN/2:
				atomic.StoreInt32(&allowed, 1)
			case n > sideDisksN*sideN/2+4*sideMost*4: // what was in work is through
				store.mu.Lock()
				if len(store.now) > 1 {
					atomic.AddInt32(&late, 1)
				}
				store.mu.Unlock()
			}
		})
		if _, err := g.pass(disks, SendOptions{DisksAtOnce: func() int { return int(atomic.LoadInt32(&allowed)) }}); err != nil {
			t.Fatal(err)
		}
		g.same("one is allowed from the middle on")
		if store.most < 2 || late > 8 {
			return fmt.Sprintf("%d disks at once, %d reads beside those of another disk when one was allowed", store.most, late)
		}
		return ""
	})
}

// The copy ends whatever it is busy with, also with disks that wait for their turn, and
// says why. The next try has what was delivered of all of them.
func TestACopyWithWaitingDisksEnds(t *testing.T) {
	quickSide(t)
	for _, how := range []string{"a read fails", "a write fails", "the connection breaks", "it is stopped"} {
		inTime(t, func() string { return endedCopy(t, how) })
	}
}

func endedCopy(t *testing.T, how string) (slow string) {
	short := errors.New("the datastore is short of space")
	g, seen := newSideRig(t), NewSeen()
	var mu sync.Mutex
	reads, now := map[int]int{}, false
	stop, asked, once := make(chan struct{}), make(chan struct{}), sync.Once{}
	// One ceiling for all: every trial leaves a disk that waits.
	store := &sideSlow{all: 250e6}
	o := SendOptions{Seen: seen, Watch: func() error {
		select {
		case <-stop:
			once.Do(func() { close(asked) })
			return short
		default:
			return nil
		}
	}}
	disks := g.open(true, func(disk int, _ int64) {
		store.read(disk)
		mu.Lock()
		reads[disk]++
		half := 0
		for _, n := range reads {
			if n > 20 && n < sideN-20 {
				half++
			}
		}
		first := half > 1 && !now
		now = now || first
		mu.Unlock()
		if first {
			switch how {
			case "a write fails":
				for _, d := range g.r.Disks {
					atomic.StoreInt32(&d.(*memTarget).failNext, 1)
				}
			case "the connection breaks":
				for _, d := range g.r.Disks {
					atomic.StoreInt32(&d.(*memTarget).cutIn, 1)
				}
			case "it is stopped":
				close(stop)
			}
		}
		select {
		case <-stop: // it is asked now and then
			g.until(asked, "whether to go on")
		default:
		}
	})
	if how == "a read fails" {
		disks[0].(ownWatched).failAt = 250 * sideBS
	}
	began := time.Now()
	res, err := g.pass(disks, o)
	if !now {
		return how + ": no disk was half done"
	}
	if err == nil || time.Since(began) > 10*time.Second {
		t.Fatalf("%s: %v after %v", how, err, time.Since(began))
	}
	if want := map[string]string{"a read fails": "disk0: ", "a write fails": "write error", "it is stopped": short.Error()}[how]; !strings.Contains(err.Error(), want) || errors.Is(err, errAside) {
		t.Errorf("%s: %v", how, err)
	}
	if len(res.Partial) < 2 {
		return fmt.Sprintf("%s: %d disks ended, %d were half done: nothing waited", how, len(res.Disks), len(res.Partial))
	}
	for _, d := range g.r.Disks {
		atomic.StoreInt32(&d.(*memTarget).failNext, 0)
		atomic.StoreInt32(&d.(*memTarget).cutIn, 0)
	}
	stop = make(chan struct{})
	if res, err = g.pass(disks, SendOptions{Seen: seen}); err != nil || res.Memo == nil {
		t.Fatalf("%s, the next try: %v", how, err)
	}
	g.same(how)
	half := 0
	for _, st := range res.Disks {
		if st.Resumed > 0 && st.Resumed < sideN {
			half++
		}
	}
	if half < 2 && how != "a write fails" || half < 1 { // that is said when the disk has come to its end
		t.Errorf("%s: the next try goes on in %d half-done disks: %+v", how, half, res.Disks)
	}
	return ""
}

// The record of one disk is proven wrong in an ordinary copy, while others are read by
// theirs, wait for their turn, or have not begun. What is still read after that is compared
// whole, wherever it stood, and so is what began later. What was through by then the next
// copy sets right.
func TestAWrongRecordInACopyOfSeveralDisks(t *testing.T) {
	quickSide(t)
	inTime(t, func() string {
		beside := wrongRecord(t, 3, &sideSlow{each: 200e6}) // several at once
		beside += wrongRecord(t, 1, &sideSlow{all: 500e6})  // every trial leaves one that waits
		if beside == 0 {
			return "no other disk was under way in either"
		}
		return ""
	})
}

// beside: so many disks were under way when that of this one was proven wrong.
func wrongRecord(t *testing.T, wrong int, store *sideSlow) (beside int) {
	const every = 5 // of so many blocks one is not written: much is read by the record
	check, missed := int64(-1), int64(-1)
	for b, l := int64(100), checkBlocks(sideN); b < 200; b += every {
		switch {
		case b%31 < sideDisksN: // copied wrote there
		case !hasBlock(l, b):
			missed = b*sideBS + 99
		case check < 0:
			check = b*sideBS + 11
		}
	}
	what := fmt.Sprintf("the record of disk %d is wrong, storage %.0f/%.0f MB/s", wrong, store.each/1e6, store.all/1e6)
	g := copied(t)
	for i, s := range g.srcs {
		for b := int64(0); b < sideN; b++ {
			if b%every != 0 {
				s.write(b*sideBS+9, []byte(fmt.Sprint("written since ", i, b)))
			}
		}
		s.write(missed, []byte("no check block, and not in the record"))
		g.hidden[i][missed] = true
	}
	g.srcs[wrong].write(check, []byte("in a check block, and not in the record"))
	g.hidden[wrong][check] = true
	var proven int32
	var mu sync.Mutex
	came := map[int]int{} // which one it was to begin
	g.said = func(e *trace.Event) {
		if strings.Contains(e.Msg, "comparing everything") {
			atomic.StoreInt32(&proven, 1)
		}
		if e.Step == "disk.send" && e.Ph == trace.PhStart {
			mu.Lock()
			came[e.F["disk"].(int)] = len(came)
			mu.Unlock()
		}
	}
	var before, after [sideDisksN]int32 // reads
	res, err := g.pass(g.open(true, func(disk int, _ int64) {
		store.read(disk)
		if atomic.LoadInt32(&proven) == 0 {
			atomic.AddInt32(&before[disk], 1)
		} else {
			atomic.AddInt32(&after[disk], 1)
		}
	}), SendOptions{})
	if err != nil || !res.ReportWrong || res.Memo != nil || len(res.Disks) != sideDisksN {
		t.Fatalf("%s: %v, %+v", what, err, res)
	}
	for i, st := range res.Disks {
		if after[i] <= 4*sideMost && came[i] < came[wrong] { // no more than was in work
			continue
		}
		if before[i] > 0 && i != wrong {
			beside++
		}
		if st.NotRead != 0 || !bytes.Equal(g.srcs[i].data, g.r.Disks[i].(*memTarget).snapshot()) {
			t.Errorf("%s: disk %d was read %d times before and %d times after that, and is not what the source is: %+v", what, i, before[i], after[i], st)
		}
	}
	g.memo = nil
	if _, err = g.pass(g.open(true, nil), SendOptions{Rehash: true}); err != nil {
		t.Fatalf("%s, the next copy: %v", what, err)
	}
	g.same(what + ", after the next copy")
	return beside
}

// The largest disks come first, whatever their numbers are. What a copy says of its disks,
// and what the next one relies on, goes by the numbers.
func TestDisksComeBySizeAndCountByNumber(t *testing.T) {
	quickSide(t)
	sizes := []int64{40, 20, 300, 7, 150}
	g := sideRigOf(t, sizes...)
	var came []int
	g.said = func(e *trace.Event) {
		if e.Step == "disk.send" && e.Ph == trace.PhStart {
			came = append(came, e.F["disk"].(int))
		}
	}
	one := SendOptions{DisksAtOnce: func() int { return 1 }}
	check := func(what string, res *SendResult, err error, order string) {
		t.Helper()
		if err != nil || res.Memo == nil || len(res.Disks) != len(sizes) {
			t.Fatalf("%s: %v, %+v", what, err, res)
		}
		if got := fmt.Sprint(came); got != order {
			t.Errorf("%s: the disks came as %s, want %s", what, got, order)
		}
		for i, st := range res.Disks {
			if st.Disk != i || st.Blocks != sizes[i] || res.Memo.Sizes[i] != sizes[i]*sideBS {
				t.Errorf("%s: disk %d: %+v; size in the memo: %d", what, i, st, res.Memo.Sizes[i])
			}
		}
		g.same(what)
		g.memo, came = res.Memo, nil
	}
	res, err := g.pass(g.open(true, nil), one)
	check("the first copy", res, err, "[0 2 4 1 3]")
	for i, s := range g.srcs {
		for b := int64(0); b <= int64(i); b++ { // the more, the higher its number
			s.write(b*sideBS, bytes.Repeat([]byte{byte(i + 1), byte(b)}, sideBS/2))
		}
	}
	res, err = g.pass(g.open(true, nil), one)
	check("the copy by the record", res, err, "[0 2 4 1 3]")
	for i, st := range res.Disks {
		if st.SentBlocks != int64(i)+1 || i == 2 && st.NotRead == 0 { // of the others every block is a check block
			t.Errorf("the copy by the record: disk %d: %+v", i, st)
		}
	}
}

// backTarget is a disk of the new VM on storage with a speed of its own.
type backTarget struct {
	*memTarget
	read func(off int64)
}

func (d backTarget) ReadAt(p []byte, off int64) (int, error) {
	d.read(off)
	return d.memTarget.ReadAt(p, off)
}

// A verify reads the new VM's disks as well. The new VM reads ahead of the copy, but not
// far: a disk that was tried and waits does not take its storage from the one that is
// compared, so the copy takes no longer than with one disk after another.
func TestAVerifyDoesNotReadAheadForDisksThatWait(t *testing.T) {
	quickSide(t)
	const disks, blocks, slack = 3, 1000, 128 // slack: handed to the workers, or read in between
	inTime(t, func() string {
		var took [2]time.Duration
		var trail *sideTrail
		far := int64(0)
		for i, most := range []int{1, sideMost} {
			g := sideRigOf(t, blocks, blocks, blocks)
			if _, err := g.pass(g.open(true, nil), SendOptions{}); err != nil {
				t.Fatal(err)
			}
			for n := range g.srcs { // not what the source holds any more
				g.r.Disks[n].(*memTarget).data[(int64(n)*300+7)*sideBS] ^= 1
			}
			var compared [disks]int64
			back := &sideSlow{all: 900e6}
			g.r.atRest(func() {
				for n, d := range g.r.Disks {
					n := n
					g.r.Disks[n] = backTarget{d.(*memTarget), func(off int64) {
						if ahead := off/sideBS - atomic.LoadInt64(&compared[n]); most > 1 && ahead > atomic.LoadInt64(&far) {
							atomic.StoreInt64(&far, ahead)
						}
						back.read(n)
					}}
				}
			})
			trail = g.trail()
			store, most, began := &sideSlow{all: 250e6}, most, time.Now()
			res, err := g.pass(g.open(true, func(disk int, off int64) {
				store.read(disk)
				if b := off / sideBS; b > atomic.LoadInt64(&compared[disk]) {
					atomic.StoreInt64(&compared[disk], b)
				}
			}), SendOptions{Workers: -1, Rehash: true, DisksAtOnce: func() int { return most }})
			took[i] = time.Since(began)
			if err != nil || len(res.Disks) != disks {
				t.Fatal(err)
			}
			for n, st := range res.Disks {
				if d := g.r.Disks[n].(backTarget); st.SentBlocks+st.ZeroBlocks != 1 || !bytes.Equal(d.snapshot(), g.srcs[n].data) {
					t.Errorf("%d at once, disk %d: %+v", most, n, st)
				}
			}
		}
		if far > 2*aheadBlocks+slack { // twice as much when it was held up for a moment and gets on faster then
			t.Errorf("the new VM read %d blocks ahead of the copy", far)
		}
		if took[1] > took[0]*11/10 || len(trail.lines) == 0 {
			return fmt.Sprintf("%v, with one disk after another %v\n%s", took[1], took[0], strings.Join(trail.lines, "\n"))
		}
		return ""
	})
}

// The new VM is asked for a disk piece by piece, for no block twice and for each before it is
// compared: a second or two of the copy ahead where both sides read, and with few questions
// where the copy gets on as fast as the answers come.
func TestPiecesAreAsLongAsTheCopyIsFast(t *testing.T) {
	const tib = 1 << 40
	for _, c := range []struct {
		name        string
		size        int64
		free        int64         // so many blocks at the beginning are not read
		each        time.Duration // so long one of the others takes
		trip        time.Duration // until an answer comes
		least, most int           // questions
		ahead       int64         // blocks, at the most
	}{
		{"both sides read, 200 MB/s", tib / 4, 0, 5 * time.Millisecond, time.Millisecond, 600, 800, 512},
		{"both sides read, 2 GB/s", tib / 4, 0, 500 * time.Microsecond, time.Millisecond, 60, 120, 4096},
		{"nothing is read, far away", 4*tib + 5, 1 << 62, 0, 300 * time.Millisecond, 15, 25, aheadMost},
		{"a third of it is free", 3 * tib, tib >> 20, 5 * time.Millisecond, 20 * time.Millisecond, 2500, 3500, aheadMost},
		{"small", 200 << 20, 0, time.Millisecond, 0, 1, 1, 200},
	} {
		s := &sender{}
		s.disks.pieces = true
		sd := &sendDisk{size: c.size, bs: 1 << 20, n: (c.size + 1<<20 - 1) >> 20}
		now, asks, far, to := time.Unix(1e9, 0), 0, int64(0), int64(0)
		var here []time.Time // when the answer to each question is
		var ends []int64
		for b := int64(0); b < sd.n; b++ {
			if want := s.piece(sd, b, now); want != nil {
				asks++
				if len(*want) != 1 || (*want)[0].Offset != to<<20 || (*want)[0].Length <= 0 {
					t.Fatalf("%s: at block %d it asks for %v after %d blocks", c.name, b, *want, to)
				}
				to += (*want)[0].Length >> 20
				here, ends = append(here, now.Add(c.trip)), append(ends, to)
			}
			if b >= to {
				t.Fatalf("%s: block %d was not asked for", c.name, b)
			}
			if to-b > far {
				far = to - b
			}
			for b >= ends[0] {
				here, ends = here[1:], ends[1:]
			}
			if now.Before(here[0]) {
				now = here[0]
			}
			if b >= c.free {
				now = now.Add(c.each)
			}
		}
		if to != sd.n || !sd.askedAll || sd.owed != sd.n || asks < c.least || asks > c.most || far > c.ahead {
			t.Errorf("%s: %d questions for %d of %d blocks (%d owed), %d ahead at the most; want %d to %d, and %d", c.name, asks, to, sd.n, sd.owed, far, c.least, c.most, c.ahead)
		}
	}
}

// sickTarget cannot be read at one place until that was written.
type sickTarget struct {
	at int64 // offset + 1; 0: nowhere
	*memTarget
}

func (d *sickTarget) ReadAt(p []byte, off int64) (int, error) {
	if atomic.LoadInt64(&d.at) == off+1 {
		return 0, errMedium
	}
	return d.memTarget.ReadAt(p, off)
}

func (d *sickTarget) WriteAt(p []byte, off int64) (int, error) {
	atomic.CompareAndSwapInt64(&d.at, off+1, 0)
	return d.memTarget.WriteAt(p, off)
}

// The new VM's record has no lines for each piece that it is asked for. What a person looks
// for is there all the same: a place that cannot be read, how much was read of a disk, and
// why no answer came.
func TestTheNewVMsRecordOfADiskAskedForInPieces(t *testing.T) {
	quickSide(t)
	g := sideRigOf(t, 700, 700)
	if _, err := g.pass(g.open(true, nil), SendOptions{}); err != nil {
		t.Fatal(err)
	}
	sick := &sickTarget{400*sideBS + 1, g.r.Disks[1].(*memTarget)}
	g.r.atRest(func() { g.r.Disks[1] = sick })
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	tl, done := trace.New(trace.Options{Stderr: io.Discard}), make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); g.r.ServeLogged(rcv, tl) }()
	res, err := Send(snd, &inventory.Machine{Hostname: "h", OS: "test", Firmware: "bios"}, g.open(true, nil), SendOptions{BlockSize: sideBS, Workers: 4, Rehash: true})
	snd.Close()
	<-done
	if err != nil || res.Disks[1].SentBlocks != 1 || !bytes.Equal(sick.snapshot(), g.srcs[1].data) {
		t.Fatalf("%v: %+v", err, res)
	}
	said, read := 0, map[string]interface{}{}
	for _, e := range tl.Recent(1000) {
		switch {
		case e.Step == "disk.hash":
			if said++; e.Level != trace.Warn || !strings.Contains(e.Msg, "/dev/vd1: the block at offset 26214400 cannot be read") {
				t.Errorf("in the record: %+v", e)
			}
		case e.Step == "disk.write" && e.IsSpanEnd():
			read[fmt.Sprint(e.F["disk"])] = e.F["hashed_blocks"]
		}
	}
	if said != 1 || fmt.Sprint(read) != "map[0:700 1:700]" {
		t.Errorf("%d lines of the hashes, blocks read by disk: %v", said, read)
	}

	// The source may take the block for what the last good copy left: no answer, and the copy ends.
	sick.at = 1
	pool := sync.Pool{New: func() interface{} { return AlignedBuf(sideBS + 64) }}
	for _, ahead := range []bool{true, false} {
		tl := trace.New(trace.Options{Stderr: io.Discard})
		d := &recvDisk{dev: sick, size: 4 * sideBS, tab: &table{blockSize: sideBS, hashes: make([]proto.Hash, 4), known: make([]bool, 4), unsynced: make([]uint64, 1)}}
		err := g.r.streamHashes(nil, d, sideBS, newZeroHashes(sideBS), Msg{Want: &[]Extent{{0, sideBS}}, Ahead: ahead}, make(chan struct{}, 1), &pool, tl)
		if l := tl.Recent(10); err == nil || len(l) != 2 || l[1].Ph != trace.PhFail || !strings.Contains(l[1].Err, "/dev/vd1 at 0") {
			t.Errorf("ahead %v: %v, in the record: %+v", ahead, err, l)
		}
	}
}
