package transfer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// busyMachine is a running machine as a reader sees it: disks that programs
// write to while they are read, and a record of those writes as the kernel's
// trace gives it (an event when a write is handed to the disk, one when it is
// done).
type busyMachine struct {
	disks  []*busyDisk
	mu     sync.Mutex // the record and the clock
	events []busyEvent
	cut    int // events before it belong to earlier steps
	open   int // the pass's own cut
	way    map[int]busyEvent
	clock  int64
	log    []busyWrite
	next   int

	gate     sync.RWMutex // held for writing while the writes are paused
	room     int64
	pause    bool
	paused   int32
	pauses   int
	resumed  []bool
	flushes  int
	flushed  time.Time
	flush    func() bool // what one does (nil: nothing was left to write out)
	whole    func() error
	steps    int
	stepErr  func(step int) error
	noRecord string
	atOpen   int
	always   []Extent // written to in every step, on the first disk
	unseen   string   // why the record of the first disk may miss that a write began
	ahead    int      // how often this copy is told that it is not its turn yet
	turn     time.Time

	stop      func() error // what stopping the services does (nil: none are to be stopped)
	stops     int
	left      int64     // bytes not read yet by the first pass over the disks when that began
	stopping  int32     // 1 while it runs
	stopped   int32     // 1 when they have ended
	stopEnd   time.Time // when
	stopClock int64     // the same on the machine's clock
}

type busyEvent struct {
	disk, id int
	off, n   int64
	begun    bool
}

// busyWrite is one write of a program; begin and end are times of the
// machine's clock, end 0 while it is on its way.
type busyWrite struct {
	disk, slot int
	begin, end int64
}

type busyDisk struct {
	m    *busyMachine
	idx  int
	data []byte
	lock []sync.Mutex // one for each 4 KiB: a read of more shows several moments
	slow time.Duration
	read int64
	fail func(off, n int64) error
}

const busySlot = 4096

func newBusyMachine(sizes ...int64) *busyMachine {
	m := &busyMachine{way: map[int]busyEvent{}, room: 8 << 20}
	for i, n := range sizes {
		m.disks = append(m.disks, &busyDisk{m: m, idx: i, data: make([]byte, n), lock: make([]sync.Mutex, n/busySlot+1)})
	}
	return m
}

func (d *busyDisk) Info() inventory.Disk {
	return inventory.Disk{Index: d.idx, Name: fmt.Sprintf("sd%c", 'a'+d.idx), Size: int64(len(d.data)), SectorSize: 512}
}
func (d *busyDisk) ReadsLive() bool                        { return true }
func (d *busyDisk) ProbeRead(int64) (time.Duration, error) { return 100 * time.Microsecond, nil }
func (d *busyDisk) DiskLoad() (DiskLoad, bool)             { return DiskLoad{}, false }
func (d *busyDisk) ReadAt(p []byte, off int64) (int, error) {
	if d.fail != nil {
		if err := d.fail(off, int64(len(p))); err != nil {
			return 0, err
		}
	}
	atomic.AddInt64(&d.read, int64(len(p)))
	if d.slow > 0 {
		time.Sleep(d.slow)
	}
	n := 0
	for n < len(p) && off+int64(n) < int64(len(d.data)) {
		at := off + int64(n)
		k := at / busySlot
		end := (k + 1) * busySlot
		if end > int64(len(d.data)) {
			end = int64(len(d.data))
		}
		d.lock[k].Lock()
		n += copy(p[n:], d.data[at:end])
		d.lock[k].Unlock()
	}
	return n, nil
}

// write is a program's write to a slot, done when it returns.
func (m *busyMachine) write(disk, slot int, takes time.Duration) {
	m.gate.RLock()
	defer m.gate.RUnlock()
	off, n := int64(slot)*busySlot, int64(busySlot)
	d := m.disks[disk]
	if off+n > int64(len(d.data)) {
		n = int64(len(d.data)) - off
	}
	m.mu.Lock()
	id := len(m.log)
	m.clock++
	m.log = append(m.log, busyWrite{disk: disk, slot: slot, begin: m.clock})
	e := busyEvent{disk, id, off, n, true}
	m.events = append(m.events, e)
	m.way[id] = e
	m.mu.Unlock()
	if takes > 0 {
		time.Sleep(takes)
	}
	p := make([]byte, n)
	binary.LittleEndian.PutUint64(p, uint64(id)+1)
	d.lock[slot].Lock()
	copy(d.data[off:], p)
	d.lock[slot].Unlock()
	m.mu.Lock()
	m.clock++
	m.log[id].end = m.clock
	delete(m.way, id)
	e.begun = false
	m.events = append(m.events, e)
	m.mu.Unlock()
}

// opened is the pass's own cut.
func (m *busyMachine) opened() []SourceDisk {
	m.mu.Lock()
	m.open = len(m.events) - len(m.way) // what is on its way may show or not: named by the first step
	for _, e := range m.way {
		m.events = append(m.events, busyEvent{e.disk, e.id, e.off, e.n, false})
	}
	m.atOpen = len(m.log)
	m.mu.Unlock()
	var out []SourceDisk
	for _, d := range m.disks {
		out = append(out, d)
	}
	return out
}

func (m *busyMachine) Flush(time.Duration) bool {
	m.mu.Lock()
	m.flushes++
	m.flushed = time.Now()
	m.mu.Unlock()
	return m.flush == nil || m.flush()
}
func (m *busyMachine) FlushDisks() error {
	m.mu.Lock()
	m.flushed = time.Now()
	m.mu.Unlock()
	if m.whole == nil {
		return nil
	}
	return m.whole()
}
func (m *busyMachine) Room() int64 { return m.room }

// Wait: m.ahead more times it is not this copy's turn yet.
func (m *busyMachine) Wait(d time.Duration) (bool, error) {
	if m.ahead > 0 {
		m.ahead--
		time.Sleep(d)
		return true, nil
	}
	if m.turn.IsZero() {
		m.turn = time.Now()
	}
	return false, nil
}
func (m *busyMachine) Still() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.log) == m.atOpen
}
func (m *busyMachine) Step(first bool) (time.Time, []StepAreas, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.steps++
	if m.noRecord != "" {
		return time.Time{}, nil, &NoRecordError{Why: m.noRecord}
	}
	if m.stepErr != nil {
		if err := m.stepErr(m.steps); err != nil {
			return time.Time{}, nil, err
		}
	}
	if first {
		m.cut = m.open
	}
	out := make([]StepAreas, len(m.disks))
	for _, e := range m.events[m.cut:] {
		a := &out[e.disk]
		a.Written = append(a.Written, Extent{e.off, e.n})
		if e.begun {
			a.Begun = append(a.Begun, Extent{e.off, e.n})
		}
	}
	out[0].Written, out[0].Begun = append(out[0].Written, m.always...), append(out[0].Begun, m.always...)
	out[0].Unseen = m.unseen
	m.cut = len(m.events)
	return time.Now(), out, nil
}
func (m *busyMachine) WillPause() bool { return m.pause && m.pauses == 0 }
func (m *busyMachine) Pause() error {
	m.pauses++
	m.gate.Lock()
	atomic.StoreInt32(&m.paused, 1)
	return nil
}
func (m *busyMachine) Resume(read bool) {
	m.resumed = append(m.resumed, read)
	atomic.StoreInt32(&m.paused, 0)
	m.gate.Unlock()
}

// Stop has the services end, once.
func (m *busyMachine) WillStop() bool { return m.stop != nil && atomic.LoadInt32(&m.stopped) == 0 }
func (m *busyMachine) Stopped() bool  { return atomic.LoadInt32(&m.stopped) == 1 }
func (m *busyMachine) Stop() error {
	m.stops++
	for _, d := range m.disks {
		if n := int64(len(d.data)) - atomic.LoadInt64(&d.read); n > 0 {
			m.left += n
		}
	}
	atomic.StoreInt32(&m.stopping, 1)
	defer atomic.StoreInt32(&m.stopping, 0)
	if err := m.stop(); err != nil {
		return err
	}
	m.mu.Lock()
	m.clock++
	m.stopEnd, m.stopClock = time.Now(), m.clock
	m.mu.Unlock()
	atomic.StoreInt32(&m.stopped, 1)
	return nil
}

// missing: the first write that was done when the services had ended and is
// not in the copy ("": none).
func (m *busyMachine) missing(copies []*memTarget) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, w := range m.log {
		if w.end == 0 || w.end > m.stopClock {
			continue
		}
		if got := int(binary.LittleEndian.Uint64(copies[w.disk].data[int64(w.slot)*busySlot:])) - 1; got < id {
			return fmt.Sprintf("write %d (disk %d, slot %d) was done before the services had ended, and the copy holds write %d there", id, w.disk, w.slot, got)
		}
	}
	return ""
}

// torn says whether what a copy holds is something this machine's disks could
// have held at one moment (as after a power failure: writes that were on their
// way then are there or not): "" or the first contradiction. A write that is
// there and began after another one was done: then that one is there too.
func (m *busyMachine) torn(copies []*memTarget) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	type place struct{ disk, slot int }
	by := map[place][]int{} // the writes to each place, in order
	for id, w := range m.log {
		p := place{w.disk, w.slot}
		by[p] = append(by[p], id)
	}
	latest, late := int64(0), -1
	holds := map[place]int{}
	for p := range by {
		id := int(binary.LittleEndian.Uint64(copies[p.disk].data[int64(p.slot)*busySlot:])) - 1
		holds[p] = id
		if id >= 0 && m.log[id].begin > latest {
			latest, late = m.log[id].begin, id
		}
	}
	places := make([]place, 0, len(by))
	for p := range by {
		places = append(places, p)
	}
	sort.Slice(places, func(i, j int) bool {
		a, b := places[i], places[j]
		return a.disk < b.disk || a.disk == b.disk && a.slot < b.slot
	})
	n, first := 0, ""
	for _, p := range places {
		for _, id := range by[p] {
			if w := m.log[id]; w.end != 0 && w.end < latest && id > holds[p] {
				if n++; first == "" {
					first = fmt.Sprintf("write %d (disk %d, slot %d) was done before write %d began, which is there, and the place holds write %d", id, p.disk, p.slot, late, holds[p])
				}
				break
			}
		}
	}
	if n > 1 {
		first += fmt.Sprintf(" (and %d more places)", n-1)
	}
	return first
}

// programs has n programs write until the returned function is called. Each
// waits for one write before the next, to places of its own, on any disk; hot
// of ten writes go to its first eight places.
func (m *busyMachine) programs(n, places, hot int, pause, takes time.Duration) (stop func()) {
	return m.programsOn(func(slot int) int { return slot }, n, places, hot, pause, takes)
}

// even and odd keep the places of two sets of programs apart (programsOn);
// each needs a disk with twice as many places as its programs use.
func even(slot int) int { return slot &^ 1 }
func odd(slot int) int  { return slot | 1 }

func (m *busyMachine) programsOn(where func(slot int) int, n, places, hot int, pause, takes time.Duration) (stop func()) {
	quit := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < n; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			rnd := rand.New(rand.NewSource(int64(w)*7919 + 1))
			for {
				select {
				case <-quit:
					return
				default:
				}
				k := rnd.Intn(places)
				if rnd.Intn(10) < hot {
					k %= 8
				}
				disk := rnd.Intn(len(m.disks))
				slots := len(m.disks[disk].data) / busySlot
				// Places are spread over the disk, no two programs share one.
				slot := where((k*n + w) * (slots / (places * n)))
				m.write(disk, slot, takes)
				if pause > 0 {
					time.Sleep(pause)
				}
			}
		}(w)
	}
	return func() { close(quit); wg.Wait() }
}

func (m *busyMachine) targets() (l []*memTarget, r *Receiver) {
	r = &Receiver{Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	for i, d := range m.disks {
		t := &memTarget{name: fmt.Sprintf("/dev/vd%c", 'a'+i), data: make([]byte, len(d.data))}
		l = append(l, t)
		r.Disks = append(r.Disks, t)
	}
	return l, r
}

func settleFast(t *testing.T) {
	a, b, c, d := settleFlushed, settleFor, settlePaused, settleLook
	e, f, g := settleFollow, settleStopping, settleShort
	t.Cleanup(func() {
		settleFlushed, settleFor, settlePaused, settleLook = a, b, c, d
		settleFollow, settleStopping, settleShort = e, f, g
	})
}

// The final copy of a machine whose programs go on writing: without the
// rounds it holds parts of many moments, with them exactly one.
func TestFinalCopyOfABusyMachineShowsOneMoment(t *testing.T) {
	const bs = 256 << 10
	run := func(settle, older bool, seed int) (*SendResult, string) {
		m := newBusyMachine(24<<20, 16<<20+3*busySlot)
		for i := 0; i < 300; i++ { // what earlier copies would have brought
			m.write(i%2, i*7, 0)
		}
		for _, d := range m.disks {
			d.slow = 500 * time.Microsecond
		}
		tg, r := m.targets()
		r.older = older
		disks := m.opened()
		places := 60
		if older { // each place costs a whole block
			places, m.room = 5, 16<<20
		}
		stop := m.programs(4, places, 3, time.Duration(1+seed%3)*200*time.Microsecond, 100*time.Microsecond)
		defer stop()
		o := SendOptions{BlockSize: bs, Workers: 3, Final: true, Compress: seed%2 == 0}
		if settle {
			o.Settle, o.RefuseMixed = m, true
		}
		res, err := memPass(t, r, disks, o)
		if err != nil {
			t.Fatalf("settle %v, older receiver %v: %v", settle, older, err)
		}
		return res, m.torn(tg)
	}
	if res, bad := run(false, false, 1); bad == "" || res.Moment != nil {
		t.Fatalf("a copy without the rounds should be torn, or this test sees nothing (moment %+v)", res.Moment)
	}
	for seed := 0; seed < 6; seed++ {
		for _, older := range []bool{false, true} {
			res, bad := run(true, older, seed)
			if bad != "" {
				t.Fatalf("older receiver %v, seed %d, moment %+v: %s", older, seed, *res.Moment, bad)
			}
			if mo := res.Moment; mo == nil || !mo.Exact || mo.Rounds == 0 || mo.Again == 0 || mo.At.IsZero() {
				t.Fatalf("moment %+v", mo)
			}
		}
	}
}

// A copy that waits for its turn goes on sending what is written, and then
// shows a moment after its turn came, whole like any other.
func TestCopyThatWaitsForItsTurn(t *testing.T) {
	defer func(d time.Duration) { settleFollow = d }(settleFollow)
	settleFollow = 5 * time.Millisecond
	for _, older := range []bool{false, true} {
		m := newBusyMachine(8<<20, 4<<20+3*busySlot)
		m.ahead = 6
		tg, r := m.targets()
		r.older = older
		disks := m.opened()
		places := 40
		if older { // each place costs a whole block
			places, m.room = 5, 16<<20
		}
		stop := m.programs(3, places, 3, 300*time.Microsecond, 100*time.Microsecond)
		res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
		stop()
		if err != nil {
			t.Fatal(err)
		}
		if bad := m.torn(tg); bad != "" {
			t.Fatalf("older receiver %v: %s", older, bad)
		}
		if mo := res.Moment; !mo.Exact || mo.At.Before(m.turn) || mo.Rounds < 7 || m.ahead != 0 {
			t.Fatalf("moment %+v, turn %v, still ahead %d", mo, m.turn, m.ahead)
		}
	}
}

// Nothing written: one step says so, nothing is read twice.
func TestFinalCopyOfAQuietMachine(t *testing.T) {
	m := newBusyMachine(4 << 20)
	m.write(0, 5, 0)
	tg, r := m.targets()
	disks := m.opened()
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
	if err != nil {
		t.Fatal(err)
	}
	if mo := res.Moment; mo == nil || !mo.Exact || mo.Again != 0 || m.disks[0].read != 4<<20 {
		t.Fatalf("moment %+v, read %d", res.Moment, m.disks[0].read)
	}
	if !bytes.Equal(tg[0].data, m.disks[0].data) {
		t.Fatal("the copy differs")
	}
	// Only a final copy is settled.
	m.steps = 0
	res, err = memPass(t, r, m.opened(), SendOptions{BlockSize: 256 << 10, Workers: 2, Settle: m})
	if err != nil || res.Moment != nil || m.steps != 0 {
		t.Fatalf("an ordinary copy: %v, moment %+v, %d steps", err, res.Moment, m.steps)
	}
}

// The writes are paused only when the rest is small, and let go on as soon as
// it is read, before it is sent.
func TestPauseFallsIntoTheLastRound(t *testing.T) {
	m := newBusyMachine(24<<20, 8<<20)
	m.pause = true
	m.room = 2 << 20
	for _, d := range m.disks {
		d.slow = 300 * time.Microsecond
	}
	var before int64                         // reads of the first disk before the pause
	during := make([]int32, 32<<20/busySlot) // how often each place of the two was read in it
	tg, r := m.targets()
	disks := m.opened()
	stop := m.programs(4, 200, 0, 100*time.Microsecond, 50*time.Microsecond)
	for i, d := range m.disks {
		i := i
		d.fail = func(off, n int64) error {
			if atomic.LoadInt32(&m.paused) == 0 {
				atomic.AddInt64(&before, int64(1-i))
				return nil
			}
			for at := off; at < off+n; at += busySlot {
				atomic.AddInt32(&during[(int64(i)*24<<20+at)/busySlot], 1)
			}
			return nil
		}
	}
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 3, Final: true, Settle: m, RefuseMixed: true})
	stop()
	if err != nil {
		t.Fatal(err)
	}
	if bad := m.torn(tg); bad != "" {
		t.Fatal(bad)
	}
	mo := res.Moment
	if !mo.Exact || m.pauses != 1 || len(m.resumed) != 1 || !m.resumed[0] {
		t.Fatalf("moment %+v, paused %d times, resumed %v", mo, m.pauses, m.resumed)
	}
	if before < 24*4 { // the whole disk was read while the programs ran
		t.Fatalf("%d reads before the pause", before)
	}
	// One round is read in the pause, and that is what makes it short: no place
	// twice, and most of the disks not at all. (The milliseconds say more about
	// the machine that the test runs on.)
	read, twice := 0, 0
	for _, n := range during {
		if n > 0 {
			read++
		}
		if n > 1 {
			twice++
		}
	}
	if twice > 0 || read > len(during)/2 {
		t.Fatalf("of %d places %d were read while the writes were paused, %d of them more than once", len(during), read, twice)
	}
}

// Programs that write faster than the copy can follow: it says so instead of
// going on for ever, and is refused; a pause brings it to one moment; a person
// can choose to go on as it is.
func TestFinalCopyThatCannotFollow(t *testing.T) {
	run := func(pause, refuse bool) (*busyMachine, *SendResult, error, string) {
		m := newBusyMachine(32 << 20)
		m.pause, m.room = pause, 1<<20
		m.disks[0].slow = 2 * time.Millisecond
		tg, r := m.targets()
		disks := m.opened()
		stop := m.programs(8, 512, 0, 50*time.Microsecond, 20*time.Microsecond)
		defer stop()
		res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 1, Final: true, Settle: m, RefuseMixed: refuse})
		return m, res, err, m.torn(tg)
	}
	_, res, err, _ := run(false, true)
	if !IsMixed(err) || !IsFinal(err) || res == nil || res.Moment == nil || res.Moment.Exact || !res.Moment.Mixed() {
		t.Fatalf("not refused: %v, %+v", err, res)
	}
	if !strings.Contains(err.Error(), "write as fast as this copy") || !IsFinalText(err.Error()) {
		t.Fatalf("the refusal: %v", err)
	}
	m, res, err, bad := run(true, true)
	if err != nil || !res.Moment.Exact || bad != "" || m.pauses != 1 || len(m.resumed) != 1 {
		t.Fatalf("with a pause: %v, %+v, torn: %q, paused %d", err, res, bad, m.pauses)
	}
	_, res, err, _ = run(false, false)
	if err != nil || res.Moment.Exact || !res.Moment.Mixed() || res.Moment.Why == "" {
		t.Fatalf("going on as it is: %v, %+v", err, res)
	}
}

// A place that is written to without any break, by writes that overlap in
// time: no round is without one. The copy ends and is refused, however short
// its last round was; a person can choose to go on as it is.
func TestHotPlaceWithoutABreak(t *testing.T) {
	settleFast(t)
	settleFor, settleLook = 200*time.Millisecond, 200*time.Millisecond
	m := newBusyMachine(8 << 20)
	m.always = []Extent{{100 * busySlot, busySlot}}
	_, r := m.targets()
	disks := m.opened()
	m.disks[0].slow = time.Millisecond
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
	if !IsMixed(err) || !strings.Contains(err.Error(), "without a break") {
		t.Fatalf("not refused: %v", err)
	}
	if mo := res.Moment; mo.Exact || !mo.Mixed() || mo.SpanMS < 1 {
		t.Fatalf("moment %+v", mo)
	}
	if res, err = memPass(t, r, m.opened(), SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m}); err != nil || !res.Moment.Mixed() {
		t.Fatalf("going on as it is: %v, %+v", err, res)
	}
}

// Programs that leave a break only now and then: while the rounds are short it
// is looked for longer than settleFor. A disk that is slow for one round, as
// every busy one is now and then, does not end that.
func TestMomentFoundLate(t *testing.T) {
	settleFast(t)
	settleFor, settleLook, settleShort = 50*time.Millisecond, 20*time.Second, 250*time.Millisecond
	m := newBusyMachine(8 << 20)
	m.always = []Extent{{100 * busySlot, busySlot}}
	tg, r := m.targets()
	disks := m.opened()
	m.disks[0].slow = 5 * time.Millisecond // so 20 rounds are longer than settleFor
	m.stepErr = func(n int) error {
		switch n {
		case 8:
			time.Sleep(settleShort + 50*time.Millisecond)
		case 20:
			m.always = nil
		}
		return nil
	}
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
	if err != nil || !res.Moment.Exact || res.Moment.Rounds < 10 {
		t.Fatalf("%v, %+v", err, res.Moment)
	}
	if bad := m.torn(tg); bad != "" {
		t.Fatal(bad)
	}
}

// scripted writes, before each step, the places of its next round.
type scripted struct {
	*busyMachine
	rounds []int64
	steps  int
}

func (s *scripted) Step(bool) (time.Time, []StepAreas, error) {
	n := int64(0)
	if s.steps < len(s.rounds) {
		n = s.rounds[s.steps]
	}
	s.steps++
	a := StepAreas{}
	if n > 0 {
		a.Written = []Extent{{0, n}}
		a.Begun = a.Written
	}
	return time.Now(), []StepAreas{a}, nil
}

// What a round has to read gets less, not in every one: that is no machine
// that writes as fast as it is copied. One that does so is still found, also
// when its rounds go up and down.
func TestRoundsThatGetLess(t *testing.T) {
	const M = 256 << 10
	for _, c := range []struct {
		rounds []int64
		ok     bool
	}{
		{[]int64{50 * M, 40 * M, 30 * M, 20 * M, 10 * M, 2 * M}, true},
		{[]int64{50 * M, 45 * M, 30 * M, 28 * M, 10 * M, 2 * M}, true},
		{[]int64{50 * M, 45 * M, 44 * M, 10 * M, 2 * M}, false},
		{[]int64{30 * M, 30 * M, 30 * M, 30 * M}, false},
		{[]int64{30 * M, 50 * M, 30 * M, 50 * M, 30 * M, 50 * M, 30 * M, 50 * M}, false},
	} {
		m := newBusyMachine(64 * M)
		m.room = 4 * M
		_, r := m.targets()
		s := &scripted{busyMachine: m, rounds: c.rounds}
		res, err := memPass(t, r, m.opened(), SendOptions{BlockSize: M, Workers: 3, Final: true, Settle: s, RefuseMixed: true})
		if c.ok != (err == nil) || c.ok && !res.Moment.Exact || !c.ok && !strings.Contains(err.Error(), "write as fast as this copy") {
			t.Fatalf("%v: after %d steps %v", c.rounds, s.steps, err)
		}
	}
}

// Slow disks: the first round that is kept in memory alone takes longer than
// settleFor, the ones after it are short.
func TestSlowDisksAreNotGivenUpAfterOneRound(t *testing.T) {
	settleFast(t)
	settleFor, settleLook = 100*time.Millisecond, 0
	const pieces, step = 600, 6
	m := newBusyMachine(int64(pieces*step+64) * busySlot)
	m.room = 32 << 20
	tg, r := m.targets()
	disks := m.opened()
	for i := 0; i < pieces; i++ { // written while the copy read
		m.write(0, i*step, 0)
	}
	m.disks[0].slow = 5 * time.Millisecond
	s := &shrinking{busyMachine: m, step: step}
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 1 << 20, Workers: 1, Final: true, Settle: s, RefuseMixed: true})
	if err != nil || !res.Moment.Exact || s.steps < 4 {
		t.Fatalf("after %d steps: %v, %+v", s.steps, err, res.Moment)
	}
	if bad := m.torn(tg); bad != "" {
		t.Fatal(bad)
	}
}

// shrinking writes to a few places before the steps, fewer each time.
type shrinking struct {
	*busyMachine
	step, steps int
}

func (s *shrinking) Step(first bool) (time.Time, []StepAreas, error) {
	if s.steps++; s.steps > 1 {
		for i := 0; i < 400>>(s.steps*2); i++ {
			s.write(0, i*s.step, 0)
		}
	}
	return s.busyMachine.Step(first)
}

// A disk on which a write can begin without the record showing it: the copy ends,
// and is not called exact. While the writes are paused it is.
func TestCopyOfADiskWhoseRecordHidesWrites(t *testing.T) {
	settleFast(t)
	settleFor = 100 * time.Millisecond
	for _, pause := range []bool{false, true} {
		m := newBusyMachine(8 << 20)
		m.unseen, m.pause = "bcache0 hands writes on to sda", pause
		_, r := m.targets()
		disks := m.opened()
		m.write(0, 3, 0)
		res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
		if IsMixed(err) == pause || pause && err != nil {
			t.Fatalf("paused %v: %v", pause, err)
		}
		if mo := res.Moment; mo.Exact != pause || !pause && mo.Why != m.unseen {
			t.Fatalf("paused %v: moment %+v", pause, mo)
		}
	}
}

// A source without a record: fine while nothing was written, else it says so.
func TestFinalCopyWithoutARecord(t *testing.T) {
	run := func(write, refuse bool) (*SendResult, error) {
		m := newBusyMachine(4 << 20)
		m.noRecord = "this kernel has no block trace"
		_, r := m.targets()
		disks := m.opened()
		if write {
			m.write(0, 3, 0)
		}
		return memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: refuse})
	}
	if res, err := run(false, true); err != nil || !res.Moment.Exact {
		t.Fatalf("nothing written: %v %+v", err, res)
	}
	if _, err := run(true, true); !IsMixed(err) || !strings.Contains(err.Error(), "no block trace") {
		t.Fatalf("written: %v", err)
	}
	if res, err := run(true, false); err != nil || !res.Moment.Mixed() || !strings.Contains(res.Moment.Why, "no block trace") {
		t.Fatalf("written, and accepted: %v %+v", err, res)
	}
}

// The answer to a final copy is lost with the connection. The next try only
// fetches it, and still says which moment the copy shows: after a mixed one the
// check of the new VM asks a person to look at its file systems.
func TestALostAnswerKeepsTheMoment(t *testing.T) {
	m := newBusyMachine(4 << 20)
	m.noRecord = "this kernel has no block trace"
	_, r := m.targets()
	disks := m.opened()
	m.write(0, 3, 0)
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	r.Finalize = func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { snd.Close(); return "", nil }
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
	o := SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, FinalID: "a", Settle: m}
	first, err := Send(snd, &inventory.Machine{Hostname: "busy", OS: "linux", Firmware: "bios"}, disks, o)
	snd.Close()
	<-done
	if err == nil || !first.Moment.Mixed() {
		t.Fatalf("the answer was to be lost: %v %+v", err, first)
	}
	o.ResumeFinal, o.SourceReleased = true, true
	res, err := memPass(t, r, disks, o)
	if err != nil || !res.FinalizeOK || res.AlreadyFinal {
		t.Fatalf("%v %+v", err, res)
	}
	if res.Moment == nil || !res.Moment.At.Equal(first.Moment.At) || res.Moment.Why != first.Moment.Why {
		t.Fatalf("moment %+v, was %+v", res.Moment, first.Moment)
	}
	// Ordered again: that one has not made the copy.
	o.SourceReleased = false
	if res, err = memPass(t, r, disks, o); err != nil || !res.AlreadyFinal || res.Moment == nil {
		t.Fatalf("%v %+v", err, res)
	}
}

// A record that fails under way ends the pass in an error that a new copy can
// be better than, and the writes go on.
func TestRecordLostUnderWay(t *testing.T) {
	for _, at := range []int{1, 2, 3} {
		m := newBusyMachine(4 << 20)
		m.pause = true
		m.stepErr = func(n int) error {
			if n == at {
				return errors.New("the kernel lost 7 trace event(s) during it")
			}
			return nil
		}
		_, r := m.targets()
		disks := m.opened()
		m.write(0, 9, 0)
		_, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m})
		if err == nil || !IsRecordLostText(err.Error()) || IsFinal(err) || IsMixed(err) {
			t.Fatalf("step %d: %v", at, err)
		}
		if len(m.resumed) != m.pauses || m.pauses > 0 && m.resumed[0] {
			t.Fatalf("step %d: paused %d, resumed %v", at, m.pauses, m.resumed)
		}
	}
}

// Without its record a Windows machine is compared whole again, for hours on a
// file server. A final copy that loses it is not made again by itself: it is
// one of different moments, which a person decides on. What is known to have
// been written goes over for one that a person has accepted.
func TestRecordLostForAPersonToDecide(t *testing.T) {
	defer func(d time.Duration) { settleFlushed = d }(settleFlushed)
	settleFlushed = 0 // each round is flushed for, with a step of its own
	const why = "D: 7 events of the trace were lost"
	for _, at := range []int{1, 2, 3} {
		for _, refuse := range []bool{true, false} {
			m := newBusyMachine(4 << 20)
			m.stepErr = func(n int) error {
				if n == at {
					return fmt.Errorf("PhysicalDrive1: %w", &NoRecordError{Why: why, Lost: true})
				}
				if n == 1 {
					m.disks[0].data[20*busySlot] = 7 // written before this step, and named by it
					m.always = []Extent{{20 * busySlot, busySlot}}
				}
				return nil
			}
			tg, r := m.targets()
			disks := m.opened()
			m.write(0, 9, 0)
			res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, SettleOf: "D:, F:", RefuseMixed: refuse})
			if refuse {
				if !IsMixed(err) || !IsFinal(err) || IsRecordLost(err) || !strings.HasSuffix(MixedWhy(err.Error()), "what they wrote is not known: "+why) {
					t.Fatalf("step %d: %v", at, err)
				}
				continue
			}
			if err != nil || !res.FinalizeOK {
				t.Fatalf("step %d, accepted: %v", at, err)
			}
			if mm := res.Moment; !mm.Mixed() || mm.Of != "D:, F:" || !strings.Contains(mm.Why, why) || mm.SpanMS < 1 || time.Since(mm.At) < time.Duration(mm.SpanMS-1)*time.Millisecond {
				t.Fatalf("step %d, accepted: %+v", at, mm)
			}
			if at > 1 && tg[0].data[20*busySlot] != 7 {
				t.Fatalf("step %d, accepted: what the step before named did not go over", at)
			}
		}
	}
}

// A Windows machine's other volumes are of the moment of their shadow copies:
// the outcome names those it is about.
func TestMomentOfSomeVolumes(t *testing.T) {
	at := time.Date(2026, 12, 25, 21, 7, 5, 0, time.UTC)
	for _, c := range []struct {
		m    Moment
		want string
	}{
		{Moment{At: at, Exact: true}, "the final copy shows every disk as it was at one moment, 21:07:05.000 UTC: nothing was written"},
		{Moment{At: at, Exact: true, Of: "D:, F:"}, "the final copy shows D:, F: as of one moment, 21:07:05.000 UTC: nothing was written"},
		{Moment{At: at, SpanMS: 40, Why: "x"}, "the final copy shows the disks as they were at 21:07:05.000 UTC, some places up to 40ms later: x; "},
		{Moment{At: at, SpanMS: 40, Why: "x", Of: "D:"}, "the final copy shows D: as of 21:07:05.000 UTC, some places up to 40ms later: x; "},
	} {
		if got := c.m.words(0); !strings.HasPrefix(got, c.want) {
			t.Errorf("%q\nwant %q", got, c.want)
		}
	}
	for of, want := range map[string]string{"": "x", "D:, F:": "D:, F: (read without a shadow copy): x"} {
		if got := MixedWhy((&MixedError{Moment{Of: of, Why: "x"}}).Error()); got != want {
			t.Errorf("of %q: %q, want %q", of, got, want)
		}
	}
}

// The connection breaks in the rounds: the writes go on, and the next attempt
// of the same pass goes back to the pass's own cut.
func TestConnectionLostInTheRounds(t *testing.T) {
	const bs = 256 << 10
	for _, pause := range []bool{false, true} {
		m := newBusyMachine(16 << 20)
		m.pause = pause
		m.room = 4 << 20
		tg, r := m.targets()
		disks := m.opened()
		stop := m.programs(4, 100, 0, 100*time.Microsecond, 20*time.Microsecond)
		seen := NewSeen()
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
		m.stepErr = func(n int) error {
			if n == 2 {
				rcv.Close()
				time.Sleep(20 * time.Millisecond)
			}
			return nil
		}
		o := SendOptions{BlockSize: bs, Workers: 2, Final: true, Settle: m, RefuseMixed: true, Seen: seen}
		_, err = Send(snd, &inventory.Machine{Hostname: "busy", OS: "linux", Firmware: "bios"}, disks, o)
		snd.Close()
		<-done
		if err == nil || IsFinal(err) {
			t.Fatalf("pause %v: the connection was closed: %v", pause, err)
		}
		if len(m.resumed) != m.pauses {
			t.Fatalf("pause %v: paused %d, resumed %v", pause, m.pauses, m.resumed)
		}
		m.stepErr, m.pauses, m.resumed = nil, 0, nil
		read := m.disks[0].read
		res, err := memPass(t, r, disks, o)
		stop()
		if err != nil {
			t.Fatal(err)
		}
		if bad := m.torn(tg); bad != "" || !res.Moment.Exact {
			t.Fatalf("pause %v: moment %+v: %s", pause, *res.Moment, bad)
		}
		if again := m.disks[0].read - read; again > 12<<20 {
			t.Fatalf("pause %v: the second attempt read %d MiB again", pause, again>>20)
		}
	}
}

// The pieces of the last rounds stay within the room given.
func TestRoundsKeepWithinTheRoom(t *testing.T) {
	m := newBusyMachine(16 << 20)
	m.room = 512 << 10
	tg, r := m.targets()
	disks := m.opened()
	for i := 0; i < 1000; i++ {
		m.write(0, i*4, 0)
	}
	big := int64(0)
	m.disks[0].fail = func(_, n int64) error {
		if n > big && m.steps > 1 {
			big = n
		}
		return nil
	}
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
	if err != nil || !res.Moment.Exact {
		t.Fatalf("%v %+v", err, res)
	}
	if bad := m.torn(tg); bad != "" {
		t.Fatal(bad)
	}
	if !bytes.Equal(tg[0].data, m.disks[0].data) {
		t.Fatal("the copy differs")
	}
}

// The longer look for a moment is one beside a machine that goes on. While its
// writes are paused, and something writes past the pause, it is not made.
func TestNoLongLookWhileTheWritesArePaused(t *testing.T) {
	settleFast(t)
	settlePaused, settleLook = 50*time.Millisecond, 20*time.Second
	m := newBusyMachine(4 << 20)
	m.pause, m.always = true, []Extent{{0, busySlot}}
	_, r := m.targets()
	began := time.Now()
	res, err := memPass(t, r, m.opened(), SendOptions{BlockSize: 64 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
	if took := time.Since(began); !IsMixed(err) || m.pauses != 1 || len(m.resumed) != 1 || took > settleLook/2 {
		t.Fatalf("%d pause(s), let go on %d time(s), after %s: %v, %+v", m.pauses, len(m.resumed), took, err, res)
	}
}

// roomTarget counts what arrives of the rounds.
type roomTarget struct {
	*memTarget
	m   *busyMachine
	got int64
}

func (d *roomTarget) WriteAt(p []byte, off int64) (int, error) {
	if d.m.rounds() {
		atomic.AddInt64(&d.got, int64(len(p)))
	}
	return d.memTarget.WriteAt(p, off)
}

func (m *busyMachine) rounds() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.steps > 0 }

// Rounds that are small each, one after the other: together, too, they take no
// more of the machine's memory than they may.
func TestSmallRoundsKeepWithinTheRoomTogether(t *testing.T) {
	const apart = 8 // slots: each place written is read by itself
	m := newBusyMachine(16 << 20)
	m.room = 256 << 10
	tg, r := m.targets()
	far := &roomTarget{memTarget: tg[0], m: m}
	r.Disks[0] = far
	disks := m.opened()
	m.always = []Extent{{0, busySlot}} // no moment before the last new place
	place := int64(32)
	for i := int64(1); i <= place; i++ {
		m.write(0, int(i)*apart, 0)
	}
	var read, most int64
	m.disks[0].fail = func(off, n int64) error {
		if off == 0 || !m.rounds() {
			return nil
		}
		held := atomic.AddInt64(&read, n) - atomic.LoadInt64(&far.got)
		for was := atomic.LoadInt64(&most); held > was && !atomic.CompareAndSwapInt64(&most, was, held); was = atomic.LoadInt64(&most) {
		}
		// For each place read, a new one is written.
		if i := atomic.AddInt64(&place, 1); i < 512 {
			m.write(0, int(i)*apart, 0)
			return nil
		}
		m.mu.Lock()
		m.always = nil
		m.mu.Unlock()
		return nil
	}
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 256 << 10, Workers: 2, Final: true, Settle: m, RefuseMixed: true})
	if err != nil || !res.Moment.Exact {
		t.Fatalf("%v %+v", err, res)
	}
	if bad := m.torn(tg); bad != "" {
		t.Fatal(bad)
	}
	// Beside the room: the round that is being read, and what is on its way.
	if read < 6*m.room || most > 4*m.room {
		t.Fatalf("up to %d of the %d bytes read were kept, with room for %d", most, read, m.room)
	}
}

// Check blocks of a final copy that differ because a program wrote there since
// the pass began say nothing against the record: it is not called wrong, and
// the rest of the disk is not read.
func TestCheckBlocksOfAFinalCopyWrittenMeanwhile(t *testing.T) {
	const bs = 64 << 10
	const blocks = 1024
	for _, miss := range []bool{false, true} {
		s := &memSource{data: make([]byte, blocks*bs)}
		for b := int64(0); b < blocks; b++ {
			s.write(b*bs, []byte{byte(b + 1), byte(b >> 8)})
		}
		tg := &memTarget{name: "/dev/vda", data: make([]byte, blocks*bs)}
		r := &Receiver{Disks: []TargetDisk{tg}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
		v := s.open("disk0", 0, func() {}, "t")
		res, err := memPass(t, r, []SourceDisk{&duringView{memView: v}}, SendOptions{BlockSize: bs, Workers: 1})
		if err != nil || res.Memo == nil {
			t.Fatalf("first pass: %v", err)
		}
		if miss {
			s.mu.Lock()
			s.data[0] = 0x77 // behind the record's back, in a check block
			s.mu.Unlock()
		}
		v2 := s.open("disk0", 0, nil, "t")
		v2.state = ""
		var once sync.Once
		v2.live = func() { once.Do(func() { s.write((blocks-1)*bs, []byte{0xcc, 0xcd}) }) }
		res, err = memPass(t, r, []SourceDisk{&duringView{memView: v2}}, SendOptions{BlockSize: bs, Workers: 1, Last: res.Memo, Final: true})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(tg.snapshot(), s.data) {
			t.Fatal("the copy differs")
		}
		if res.ReportWrong != miss {
			t.Fatalf("a miss behind the record's back: %v, the record called wrong: %v (%+v)", miss, res.ReportWrong, res.Disks[0])
		}
	}
}
