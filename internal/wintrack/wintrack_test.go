package wintrack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// fake stands in for the ETW session: a clock that moves on every call, a
// probe file at a fixed place of disk 0, and writes of the probe that come
// back through Record (or not, or elsewhere, as the test says).
type fake struct {
	mu      sync.Mutex
	t       *Tracker
	clock   int64
	sl      int64
	lostN   uint64
	lostErr error
	counts  map[uint32]uint64
	// arrivals: which disk has a number ("" = not known).
	arrivals map[uint32]string
	noCount  bool
	// onDemand: the disks are counted only when somebody has asked for it, as on
	// Windows. asked: by the tracker (session.count), until it ends.
	onDemand, asked bool
	countErr        error
	// how the probe's write comes back: "ok", "none", "shift", "other",
	// "half", "elsewhere"
	echo string
	// onMarker runs at each marker write, before its echo: the test can
	// feed events while a cut drains.
	onMarker func()
	onRead   func() // runs before a disk's counters are read
	onFlush  func() // runs at each flush
	closed   bool
	ordinary bool // not one of the kernel's sessions (session.strict)
	// way: what is on its way to a disk (nil: nothing). readEcho: how a step's
	// read of the disk comes back: "" as it was made, "none", "elsewhere".
	way func(disk uint32) (uint32, error)
	// tookTimes: the trace says that read to have taken so many times as long (0: once).
	readEcho  string
	readErr   error
	tookTimes int64
	inOrder   sync.Mutex        // see event
	hold      func(show func()) // takes an event instead of showing it
}

const probeOff = 100 << 20
const volStart = 1 << 20

func newFake() *fake { return &fake{sl: 2, counts: map[uint32]uint64{}, echo: "ok"} }

func (f *fake) now() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock += 10
	return f.clock
}
func (f *fake) slack() int64 { return f.sl }
func (f *fake) probeAreas(whole bool) ([]Area, error) {
	n := uint64(markerSizeT)
	if whole {
		n = probeSizeT
	}
	return []Area{{Disk: 0, Offset: probeOff, Length: n, VolStart: volStart}}, nil
}
func (f *fake) probeWrite(whole bool) error {
	n := uint64(markerSizeT)
	if whole {
		n = probeSizeT
	}
	if !whole && f.onMarker != nil {
		f.onMarker()
	}
	ts := f.now()
	switch f.echo {
	case "ok":
		f.t.Record(writeRec(0, probeOff, n, ts))
	case "twice":
		f.t.Record(writeRec(0, probeOff, n, ts))
		f.t.Record(writeRec(0, probeOff, n, ts))
	case "disk provider":
		f.t.Record(diskProviderRec(0, probeOff, n, ts))
	case "shift":
		f.t.Record(writeRec(0, probeOff-volStart, n, ts))
	case "other":
		f.t.Record(writeRec(7, probeOff, n, ts))
	case "half":
		f.t.Record(writeRec(0, probeOff, n/2, ts))
	case "elsewhere":
		f.t.Record(writeRec(0, 5<<30, n, ts))
	}
	return nil
}
func (f *fake) flush() error {
	if f.onFlush != nil {
		f.onFlush()
	}
	return nil
}
func (f *fake) lost() (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lostN, f.lostErr
}
func (f *fake) written(d uint32) (uint64, error) {
	if f.onRead != nil {
		f.onRead()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noCount || f.onDemand && !f.asked {
		return 0, errors.New("no counters")
	}
	return f.counts[d], nil
}
func (f *fake) count() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = true
	return f.countErr
}

// event has an event timed and shown in one go: Windows hands over no buffer in
// which one is still being written, so none is shown before one that was timed
// earlier and flushed with it.
func (f *fake) event(rec func(ts int64) Record) (ts int64) {
	f.inOrder.Lock()
	defer f.inOrder.Unlock()
	ts = f.now()
	r := rec(ts)
	if f.hold != nil {
		f.hold(func() { f.t.Record(r) })
		return ts
	}
	f.t.Record(r)
	return ts
}
func (f *fake) underWay(d uint32) (uint32, error) {
	f.mu.Lock()
	off := f.onDemand && !f.asked
	f.mu.Unlock()
	if off {
		return 0, errors.New("no counters")
	}
	if f.way == nil {
		return 0, nil
	}
	return f.way(d)
}
func (f *fake) readMark(d uint32, off uint64) error {
	switch {
	case f.readErr != nil:
		return f.readErr
	case f.readEcho == "elsewhere":
		off ^= 1 << 20
	case f.readEcho == "none":
		return nil
	}
	began := f.now()
	f.event(func(ts int64) Record {
		n := ts - began
		if f.tookTimes > 0 {
			n *= f.tookTimes
		}
		return took(readRec(d, off, markSize, ts), n)
	})
	return nil
}
func (f *fake) arrival(d uint32) string { return f.arrivals[d] }
func (f *fake) strict() bool            { return f.ordinary }
func (f *fake) close() error            { f.closed, f.asked = true, false; return nil }
func (f *fake) describe() string        { return "fake" }

const (
	markerSizeT = 4096
	probeSizeT  = 1 << 20
)

func writeRec(disk uint32, off, n uint64, ts int64) Record {
	return Record{Provider: DiskIoGUID, Opcode: opDiskWrite, Version: 2, Time: ts, Data: DiskIoWritePayload(disk, off, uint32(n))}
}

// took has the event say how long the read or write took.
func took(r Record, ticks int64) Record {
	binary.LittleEndian.PutUint64(r.Data[40:], uint64(ticks))
	return r
}

func start(t *testing.T, f *fake, cfg Config) (*Tracker, []string) {
	t.Helper()
	var logs []string
	var lmu sync.Mutex
	cfg.Logf = func(format string, a ...interface{}) {
		lmu.Lock()
		logs = append(logs, fmt.Sprintf(format, a...))
		lmu.Unlock()
	}
	if cfg.Settle == 0 {
		cfg.Settle = time.Millisecond
	}
	if cfg.DrainTimeout == 0 {
		cfg.DrainTimeout = 300 * time.Millisecond
	}
	if cfg.SelfTestTimeout == 0 {
		cfg.SelfTestTimeout = 300 * time.Millisecond
	}
	tr := newTracker(cfg)
	f.t = tr
	if err := tr.begin(f); err != nil {
		t.Fatalf("begin: %v", err)
	}
	lmu.Lock()
	defer lmu.Unlock()
	return tr, logs
}

func ext(off, n int64) transfer.Extent { return transfer.Extent{Offset: off, Length: n} }

const gib = 1 << 30

func TestGUIDLayout(t *testing.T) {
	want := []byte{0xd4, 0xa8, 0x6f, 0x3d, 0x05, 0xfe, 0xd0, 0x11, 0x9d, 0xda, 0x00, 0xc0, 0x4f, 0xd7, 0xba, 0x7c}
	if !reflect.DeepEqual(DiskIoGUID[:], want) {
		t.Fatalf("DiskIo GUID bytes %x", DiskIoGUID[:])
	}
	if _, err := ParseGUID("not-a-guid"); err == nil {
		t.Fatal("bad GUID accepted")
	}
}

func TestDecode(t *testing.T) {
	ev, k := decode(writeRec(3, 4096, 8192, 77))
	if k != recWrite || ev != (Event{Disk: 3, Offset: 4096, Length: 8192, Time: 77}) {
		t.Fatalf("write: %v %+v", k, ev)
	}
	// Version 3 adds a field at the end; the start is the same.
	r := writeRec(1, 512, 512, 1)
	r.Version, r.Data = 3, append(r.Data, 0, 0, 0, 0)
	if _, k := decode(r); k != recWrite {
		t.Fatalf("version 3: %v", k)
	}
	// How long it took lies behind two pointers.
	for n, at := range map[int]int{24: 0, 40: 32, 44: 32, 48: 40, 52: 40} {
		r := writeRec(3, 4096, 8192, 77)
		if r.Data = r.Data[:n]; at > 0 {
			binary.LittleEndian.PutUint64(r.Data[at:], 55)
		}
		if ev, k := decode(r); k != recWrite || (ev.Took == 55) != (at > 0) || (ev.Took == 0) != (at == 0) {
			t.Errorf("a payload of %d bytes: %v %+v", n, k, ev)
		}
	}
	cases := []struct {
		name string
		r    Record
		want recKind
	}{
		{"read", Record{Provider: DiskIoGUID, Opcode: opDiskRead, Version: 2, Data: DiskIoWritePayload(0, 0, 512)}, recRead},
		{"short read", Record{Provider: DiskIoGUID, Opcode: opDiskRead, Version: 2, Data: make([]byte, 20)}, recOther},
		{"read of an old version", Record{Provider: DiskIoGUID, Opcode: opDiskRead, Version: 1, Data: DiskIoWritePayload(0, 0, 512)}, recOther},
		{"flush", Record{Provider: DiskIoGUID, Opcode: 14, Version: 2, Data: DiskIoWritePayload(0, 0, 512)}, recOther},
		{"short", Record{Provider: DiskIoGUID, Opcode: opDiskWrite, Version: 2, Data: make([]byte, 20)}, recBad},
		{"old version", Record{Provider: DiskIoGUID, Opcode: opDiskWrite, Version: 1, Data: DiskIoWritePayload(0, 0, 512)}, recBad},
		{"zero size", Record{Provider: DiskIoGUID, Opcode: opDiskWrite, Version: 2, Data: DiskIoWritePayload(0, 0, 0)}, recOther},
		{"negative offset", Record{Provider: DiskIoGUID, Opcode: opDiskWrite, Version: 2, Data: DiskIoWritePayload(0, 1<<63, 512)}, recBad},
		{"lost event", Record{Provider: EventTraceGUID, Opcode: opRTLostEvent}, recLost},
		{"lost buffer", Record{Provider: EventTraceGUID, Opcode: opRTLostBuffer}, recLost},
		{"header", Record{Provider: EventTraceGUID, Opcode: 0}, recOther},
		{"other provider", Record{Opcode: opDiskWrite, Data: DiskIoWritePayload(0, 0, 512)}, recOther},
	}
	for _, c := range cases {
		if _, k := decode(c.r); k != c.want {
			t.Errorf("%s: got %v, want %v", c.name, k, c.want)
		}
	}
}

func TestBitmap(t *testing.T) {
	b := newBitmap(0)
	b.mark(0, 1)
	b.mark(Granularity, 3*Granularity)
	b.mark(10*Granularity+5, 1)
	got := b.extents(11*Granularity - 100)
	want := []transfer.Extent{ext(0, 4*Granularity), ext(10*Granularity, Granularity-100)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	b2 := newBitmap(0)
	b2.mark(0, 64*Granularity*2) // whole words
	if e := b2.extents(1 << 40); len(e) != 1 || e[0].Length != 128*Granularity {
		t.Fatalf("whole words: %v", e)
	}
}

func TestAreasOf(t *testing.T) {
	// Two runs: VCN 0-3 at LCN 100, VCN 4-255 at LCN 104 (adjacent, joined),
	// then one more that is not needed.
	b := make([]byte, 16+16*3)
	le := binary.LittleEndian
	le.PutUint32(b, 3)
	le.PutUint64(b[16:], 4)
	le.PutUint64(b[24:], 100)
	le.PutUint64(b[32:], 256)
	le.PutUint64(b[40:], 104)
	le.PutUint64(b[48:], 300)
	le.PutUint64(b[56:], 9000)
	a, err := areasOf(b, 4096, volStart, 1<<20, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []Area{{Disk: 2, Offset: volStart + 100*4096, Length: 1 << 20, VolStart: volStart}}
	if !reflect.DeepEqual(a, want) {
		t.Fatalf("got %+v want %+v", a, want)
	}
	a, _ = areasOf(b, 4096, volStart, 4096, 2)
	if len(a) != 1 || a[0].Length != 4096 {
		t.Fatalf("marker: %+v", a)
	}
	le.PutUint64(b[24:], ^uint64(0)) // LCN -1
	if _, err := areasOf(b, 4096, volStart, 1<<20, 2); err == nil {
		t.Fatal("unallocated run accepted")
	}
	le.PutUint32(b, 1)
	le.PutUint64(b[24:], 100)
	if _, err := areasOf(b, 4096, volStart, 1<<20, 2); err == nil {
		t.Fatal("too short a file accepted")
	}
}

func TestSelfTestDecisions(t *testing.T) {
	cases := []struct{ echo, want string }{
		{"ok", ""},
		{"none", "no write on PhysicalDrive0"},
		{"shift", "counted from the start of the volume"},
		{"other", "another disk number"},
		{"half", "only 524288 of the 1048576 bytes"},
		{"elsewhere", "none where the test file is"},
	}
	for _, c := range cases {
		f := newFake()
		f.echo = c.echo
		tr := newTracker(Config{SelfTestTimeout: 200 * time.Millisecond})
		f.t = tr
		err := tr.begin(f)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", c.echo, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.echo, err, c.want)
		}
		// The line says which session it was and how much it handed over:
		// a silent session reads differently from events in another form.
		if err != nil && (!strings.Contains(err.Error(), f.describe()) || !strings.Contains(err.Error(), "event(s) in all")) {
			t.Errorf("%s: the failure does not name the session and its events: %v", c.echo, err)
		}
		if c.echo == "none" && err != nil && !strings.Contains(err.Error(), "handed over 0 event(s) in all, 0 of them disk events") {
			t.Errorf("a silent session: %v", err)
		}
		if !f.closed {
			t.Errorf("%s: session not closed after a failed self-test", c.echo)
		}
	}
}

func TestPassesAndAnswers(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	if err := tr.Add(0, 10*gib); err != nil {
		t.Fatal(err)
	}
	if err := tr.Add(1, gib); err != nil {
		t.Fatal(err)
	}
	toks, errs := tr.CutDisks([]uint32{0, 1})
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	a0, a1 := toks[0], toks[1]
	tr.Record(writeRec(0, 3*gib, 4096, f.now()))
	tr.Record(writeRec(1, 0, 100, f.now()))
	f.mu.Lock()
	f.counts[0] = 4096 + 2*markerSizeT // the markers are on disk 0
	f.counts[1] = 100
	f.mu.Unlock()
	if _, errs := tr.CutDisks([]uint32{0, 1}); errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	got, err := tr.Since(0, a0)
	if err != nil {
		t.Fatal(err)
	}
	// The probe file's markers are areas of disk 0 too.
	want := []transfer.Extent{ext(probeOff, Granularity), ext(3*gib, Granularity)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("disk 0: got %v want %v", got, want)
	}
	if got, _ := tr.Since(1, a1); !reflect.DeepEqual(got, []transfer.Extent{ext(0, Granularity)}) {
		t.Fatalf("disk 1: %v", got)
	}
	// The latest cut: nothing since.
	last, _ := tr.Cut(1)
	if got, err := tr.Since(1, last); err != nil || len(got) != 0 {
		t.Fatalf("latest: %v %v", got, err)
	}
	// Tokens that do not fit.
	for name, tok := range map[string]string{
		"garbage":   "x",
		"other run": strings.Replace(a0, "sess="+tr.sess, "sess=0000", 1),
		"future":    strings.Replace(a0, "cut=1", "cut=99", 1),
	} {
		if _, err := tr.Since(0, tok); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := tr.Since(1, a0); err == nil || !strings.Contains(err.Error(), "another disk") {
		t.Errorf("other disk: %v", err)
	}
	if _, err := tr.Since(5, a0); err == nil {
		t.Error("untracked disk accepted")
	}
}

// A disk that is made larger while it is tracked keeps its number. What is
// written behind its old end is in every answer after that.
func TestADiskMadeLargerIsAnsweredToItsNewEnd(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	if err := tr.Add(1, gib); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Cut(1); err != nil {
		t.Fatal(err)
	}
	if err := tr.Add(1, 2*gib); err != nil { // as every copy does before its cut
		t.Fatal(err)
	}
	tok, err := tr.Cut(1)
	if err != nil {
		t.Fatal(err)
	}
	tr.Record(writeRec(1, 3*gib/2, 4096, f.now()))
	f.mu.Lock()
	f.counts[1] = 4096
	f.mu.Unlock()
	if _, err := tr.Cut(1); err != nil {
		t.Fatal(err)
	}
	want := []transfer.Extent{ext(3*gib/2, Granularity)}
	if got, err := tr.Since(1, tok); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v (%v), want %v", got, err, want)
	}
}

// A LUN is taken away and another one of the same size gets its number, as when
// a reporting database is refreshed from a clone of last night. The record of the
// one is no answer for the other, and the other has its own from then on.
func TestANumberThatPassesToAnotherDisk(t *testing.T) {
	f := newFake()
	f.arrivals = map[uint32]string{2: "DR2"}
	tr, _ := start(t, f, Config{})
	add := func() {
		t.Helper()
		if err := tr.Add(2, 10*gib); err != nil {
			t.Fatal(err)
		}
	}
	cut := func() string {
		t.Helper()
		tok, err := tr.Cut(2)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	write := func(off, n uint64) {
		tr.Record(writeRec(2, off, n, f.now()))
		f.mu.Lock()
		f.counts[2] += n
		f.mu.Unlock()
	}
	add()
	before := cut()
	write(gib, 4096)
	f.arrivals[2], f.counts[2] = "DR5", 0
	write(2*gib, 1<<20) // more than the first was written
	add()
	now := cut()
	if got, err := tr.Since(2, before); err == nil {
		t.Fatalf("answered for another disk: %v", got)
	}
	write(3*gib, 4096)
	cut()
	if got, err := tr.Since(2, now); err != nil || !reflect.DeepEqual(got, []transfer.Extent{ext(3*gib, Granularity)}) {
		t.Fatalf("its own record: %v (%v)", got, err)
	}
	// Taken away between Add and the cut: that pass has no record either.
	f.arrivals[2] = "DR6"
	if tok, err := tr.Cut(2); err == nil {
		t.Fatalf("a cut of a disk that is gone: %s", tok)
	}
	add()
	cut()
	if got, err := tr.Since(2, now); err == nil {
		t.Fatalf("answered for the disk before: %v", got)
	}
}

// A write whose event is timed before the cut but read during the drain
// belongs to the generation that ends; one timed after it to the next.
func TestCutSplitsByTime(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	f.noCount = true
	tr.Add(0, 10*gib)
	a, _ := tr.Cut(0)
	var T int64
	f.onMarker = func() {
		if T != 0 {
			return
		}
		tr.mu.Lock()
		T = tr.disks[0].pendingFrom
		tr.mu.Unlock()
		tr.Record(writeRec(0, 1*gib, 512, T-5)) // before the cut, read late
		tr.Record(writeRec(0, 2*gib, 512, T+5)) // after the cut
		tr.Record(writeRec(0, 4*gib, 512, T))   // at the cut: both
	}
	b, err := tr.Cut(0)
	if err != nil {
		t.Fatal(err)
	}
	f.onMarker = nil
	got, _ := tr.Since(0, a) // up to the cut b
	if want := []transfer.Extent{ext(probeOff, Granularity), ext(1*gib, Granularity), ext(4*gib, Granularity)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("before b: got %v want %v", got, want)
	}
	tr.Cut(0)
	got, _ = tr.Since(0, b)
	if want := []transfer.Extent{ext(probeOff, Granularity), ext(2*gib, Granularity), ext(4*gib, Granularity)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after b: got %v want %v", got, want)
	}
}

func TestLateEventDistrustsBoth(t *testing.T) {
	f := newFake()
	tr, logs := start(t, f, Config{})
	f.noCount = true
	tr.Add(0, 10*gib)
	a, _ := tr.Cut(0)
	b, _ := tr.Cut(0)
	tr.mu.Lock()
	T := tr.disks[0].lastCut
	tr.mu.Unlock()
	tr.Record(writeRec(0, gib, 512, T-1)) // belongs before b, arrives after b closed
	if _, err := tr.Since(0, a); err == nil {
		t.Fatal("the generation that missed a write is still trusted")
	}
	tr.Cut(0)
	if _, err := tr.Since(0, b); err == nil {
		t.Fatal("the generation after a late event is trusted")
	}
	c, _ := tr.Cut(0)
	tr.Cut(0)
	if _, err := tr.Since(0, c); err != nil {
		t.Fatalf("a later generation is not trusted again: %v", err)
	}
	_ = logs
}

func TestLostEvents(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	f.noCount = true
	tr.Add(0, gib)
	a, _ := tr.Cut(0)
	f.mu.Lock()
	f.lostN = 3
	f.mu.Unlock()
	tr.Cut(0)
	if _, err := tr.Since(0, a); err == nil || !strings.Contains(err.Error(), "lost") {
		t.Fatalf("lost events: %v", err)
	}
	b, _ := tr.Cut(0)
	tr.Record(Record{Provider: EventTraceGUID, Opcode: opRTLostBuffer})
	tr.Cut(0)
	if _, err := tr.Since(0, b); err == nil {
		t.Fatal("a lost-buffer event is ignored")
	}
	c, _ := tr.Cut(0)
	tr.Record(Record{Provider: DiskIoGUID, Opcode: opDiskWrite, Version: 2, Data: []byte{1}})
	tr.Cut(0)
	if _, err := tr.Since(0, c); err == nil {
		t.Fatal("an unreadable event is ignored")
	}
	d, _ := tr.Cut(0)
	f.mu.Lock()
	f.lostErr = errors.New("query failed")
	f.mu.Unlock()
	tr.Cut(0)
	if _, err := tr.Since(0, d); err == nil {
		t.Fatal("unreadable lost counters are ignored")
	}
}

// A lost-event record that arrives before the first cut (the lab: in the
// first second of the first pass) reaches no generation a pass asks for:
// the next pass still uses the record, and the log has no alarm. A loss
// after the first cut still makes the generation untrusted, with the alarm.
func TestLostBeforeFirstCutIsHarmless(t *testing.T) {
	for _, when := range []string{"before Add", "after Add"} {
		f := newFake()
		var lmu sync.Mutex
		var logs []string
		tr := newTracker(Config{Settle: time.Millisecond, DrainTimeout: 300 * time.Millisecond, SelfTestTimeout: 300 * time.Millisecond,
			Logf: func(format string, a ...interface{}) {
				lmu.Lock()
				logs = append(logs, fmt.Sprintf(format, a...))
				lmu.Unlock()
			}})
		f.t = tr
		if err := tr.begin(f); err != nil {
			t.Fatal(err)
		}
		f.noCount = true
		lost := Record{Provider: EventTraceGUID, Opcode: opRTLostEvent}
		if when == "before Add" {
			tr.Record(lost)
		}
		tr.Add(0, gib)
		if when == "after Add" {
			tr.Record(lost)
		}
		a, err := tr.Cut(0) // the pass's first cut: its token
		if err != nil {
			t.Fatal(err)
		}
		tr.Record(writeRec(0, 2<<20, 4096, f.now()))
		tr.Cut(0) // after its snapshots
		got, err := tr.Since(0, a)
		if err != nil {
			t.Fatalf("%s: the next pass cannot use the record: %v", when, err)
		}
		if want := []transfer.Extent{ext(2<<20, Granularity), ext(probeOff, Granularity)}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %v want %v", when, got, want)
		}
		// A real loss during a generation is still caught and said.
		b, _ := tr.Cut(0)
		tr.Record(lost)
		tr.Cut(0)
		if _, err := tr.Since(0, b); err == nil {
			t.Fatalf("%s: a loss after the first cut is ignored", when)
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			lmu.Lock()
			all := strings.Join(logs, "\n")
			lmu.Unlock()
			// Both lines of the real loss are waited for: the cut's line is
			// logged after the alarm, and a check made between the two
			// failed now and then (seen 2026-12-06, 2 runs of 15).
			if (strings.Contains(all, "what was written meanwhile is not known") && strings.Contains(all, "what was written before this cut is not known")) || time.Now().After(deadline) {
				if strings.Count(all, "lost events before tracking began") != 1 {
					t.Fatalf("%s: the calm line is not said once: %q", when, all)
				}
				if strings.Count(all, "what was written meanwhile is not known") != 1 {
					t.Fatalf("%s: the alarm for the real loss: %q", when, all)
				}
				// Said only for the loss after the first cut, not for the
				// first generation.
				if strings.Count(all, "what was written before this cut is not known") != 1 {
					t.Fatalf("%s: the cut's line: %q", when, all)
				}
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		tr.Close()
	}
}

// A session that is being closed drops what it still held: that is not an
// alarm (it stood in the record of every removal of the agent).
func TestLostEventsWhileClosingAreNotAnAlarm(t *testing.T) {
	f := newFake()
	var lmu sync.Mutex
	var logs []string
	tr := newTracker(Config{Settle: time.Millisecond, DrainTimeout: 300 * time.Millisecond, SelfTestTimeout: 300 * time.Millisecond,
		Logf: func(format string, a ...interface{}) {
			lmu.Lock()
			logs = append(logs, fmt.Sprintf(format, a...))
			lmu.Unlock()
		}})
	f.t = tr
	if err := tr.begin(f); err != nil {
		t.Fatal(err)
	}
	f.noCount = true
	tr.Add(0, gib)
	tok, err := tr.Cut(0)
	if err != nil {
		t.Fatal(err)
	}
	if s := tr.Session(); s == "" || !strings.Contains(tok, "sess="+s+"|") {
		t.Errorf("the session is %q, the token %q", s, tok)
	}
	tr.Close()
	if s := tr.Session(); s != "" {
		t.Errorf("a record that ended is named: %q", s)
	}
	tr.Record(Record{Provider: EventTraceGUID, Opcode: opRTLostEvent})
	time.Sleep(50 * time.Millisecond)
	lmu.Lock()
	all := strings.Join(logs, "\n")
	lmu.Unlock()
	if strings.Contains(all, "lost events") {
		t.Fatalf("an alarm for events dropped while the session closes: %q", all)
	}
}

func TestMarkerNotBack(t *testing.T) {
	f := newFake()
	tr, logs := start(t, f, Config{DrainTimeout: 50 * time.Millisecond})
	f.noCount = true
	tr.Add(0, gib)
	a, _ := tr.Cut(0)
	f.echo = "none"
	tr.Cut(0)
	if _, err := tr.Since(0, a); err == nil || !strings.Contains(err.Error(), "marker") {
		t.Fatalf("marker lost: %v", err)
	}
	_ = logs
}

// Events that were lost are missing in the trace's sum for good and in the
// disk's own count they are not: the two are compared anew after it. Until
// 2026-12-25 the gap was taken for a trace that misses writes on this system: one
// burst of writes ended the record of the disk for as long as the agent ran. The
// same when a cut's marker came too late, with events still on their way.
func TestTheRecordGoesOnAfterLostEvents(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{DrainTimeout: 20 * time.Millisecond})
	write := func(off, n uint64, shown bool) {
		f.mu.Lock()
		f.counts[1] += n
		f.mu.Unlock()
		if shown {
			tr.Record(writeRec(1, off, n, f.now()))
		}
	}
	cut := func(what string) string {
		tok, err := tr.Cut(1)
		if err != nil {
			t.Fatalf("%s: the disk is no longer on record: %v", what, err)
		}
		return tok
	}
	known := func(what, from string, off, n int64) {
		got, err := tr.Since(1, from)
		if want := []transfer.Extent{{Offset: off, Length: n}}; err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %v, %v; want %v", what, got, err, want)
		}
	}
	if err := tr.Add(1, gib); err != nil {
		t.Fatal(err)
	}
	a := cut("the first cut")
	for i, lose := range []func(){
		func() { f.lostN += 5 },
		func() { f.lostErr = errors.New("query failed") },
	} {
		what := fmt.Sprintf("loss %d", i)
		write(0, 4096, true)
		write(512<<20, 1<<20, false)
		f.mu.Lock()
		lose()
		f.mu.Unlock()
		b := cut(what)
		if _, err := tr.Since(1, a); err == nil {
			t.Fatalf("%s: what was lost is not said", what)
		}
		f.mu.Lock()
		f.lostErr = nil
		f.mu.Unlock()
		write(8<<20, 8192, true)
		a = cut(what + ", the next copy")
		if i == 0 { // (unread counters leave the next stretch in doubt as well)
			known(what, b, 8<<20, 8192)
		}
	}
	a = cut("in order again")
	write(16<<20, 4096, true)
	b := cut("in order again")
	known("in order again", a, 16<<20, 4096)

	// The marker does not come back, and an event is still on its way.
	f.echo = "none"
	write(24<<20, 4096, false)
	cut("the marker is late")
	f.echo = "ok"
	tr.Record(writeRec(1, 24<<20, 4096, f.now()))
	a = cut("the marker is back")
	if _, err := tr.Since(1, b); err == nil {
		t.Fatal("a stretch without its marker is trusted")
	}
	write(32<<20, 4096, true)
	cut("after the late marker")
	known("after the late marker", a, 32<<20, 4096)

	// A trace that does miss writes is still found out, also when it misses one
	// while the cut after a loss is being made: the next copy is told of nothing
	// there, and would go by it.
	f.mu.Lock()
	f.lostN++
	f.mu.Unlock()
	f.onMarker = func() { f.onMarker = nil; write(40<<20, 4096, false) }
	cut("one more loss")
	if _, err := tr.Cut(1); err == nil || !strings.Contains(err.Error(), "misses writes") {
		t.Fatalf("a write that the trace never showed: %v", err)
	}
}

func TestCountersCrossCheck(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	tr.Add(1, gib)
	a, _ := tr.Cut(1)
	tr.Record(writeRec(1, 0, 4096, f.now()))
	f.mu.Lock()
	f.counts[1] = 1 << 20 // the disk wrote far more than the trace saw
	f.mu.Unlock()
	if _, err := tr.Cut(1); err == nil || !strings.Contains(err.Error(), "misses writes") {
		t.Fatalf("cut: %v", err)
	}
	if _, err := tr.Since(1, a); err == nil {
		t.Fatal("a disk whose counters disagree is still trusted")
	}
}

// The bound of memory is kept, also by the generations that are kept in case,
// and the record goes on: with it the record of a disk used to end there.
func TestMemoryBound(t *testing.T) {
	const max = 32
	f := newFake()
	tr, _ := start(t, f, Config{MaxPages: max})
	f.noCount = true
	tr.Add(0, 1000*gib)
	var toks []string
	for c := uint64(0); c < 9; c++ {
		a, err := tr.Cut(0)
		if err != nil {
			t.Fatal(err)
		}
		toks = append(toks, a)
		for i := uint64(0); i < 200; i++ {
			tr.Record(writeRec(0, i*4*gib+c*gib, 512, f.now()))
		}
	}
	tr.Cut(0)
	for c := range toks {
		got, err := tr.Since(0, toks[c])
		if err != nil {
			t.Fatalf("from cut %d: %v", c, err)
		}
		for k := c; k < len(toks); k++ {
			for i := uint64(0); i < 200; i++ {
				if w := (wrote{off: i*4*gib + uint64(k)*gib, n: 512}); !holds(got, w) {
					t.Fatalf("from cut %d: the write at %d is not in the answer", c, w.off)
				}
			}
		}
	}
	h := tr.disks[0].hist
	if len(h) != len(toks)+1 {
		t.Fatalf("%d generations kept", len(h))
	}
	for i, g := range h {
		want := max
		if i < len(h)-fineCuts {
			want = max / 16
		}
		if n := len(g.own.pages); n > want {
			t.Errorf("generation %d of %d: %d pages, at most %d are allowed", i+1, len(h), n, want)
		}
	}
}

func TestOldTokenAndStop(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	f.noCount = true
	tr.Add(0, gib)
	a, _ := tr.Cut(0)
	for i := 0; i < keepCuts+1; i++ {
		tr.Cut(0)
	}
	if _, err := tr.Since(0, a); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Fatalf("old token: %v", err)
	}
	b, _ := tr.Cut(0)
	if tr.Ended() != nil {
		t.Fatal("ended before the reader stopped")
	}
	// The reader stopping is not the tracker's doing: said so, once.
	if !tr.Stopped(errors.New("ProcessTrace returned 6")) {
		t.Fatal("a reader that stopped by itself was taken for a close")
	}
	if tr.Stopped(nil) {
		t.Fatal("said twice")
	}
	if err := tr.Ended(); err == nil || !strings.Contains(err.Error(), "ProcessTrace returned 6") {
		t.Fatalf("why it ended: %v", err)
	}
	if _, err := tr.Since(0, b); err == nil {
		t.Fatal("answer after the reader stopped")
	}
	if _, err := tr.Cut(0); err == nil {
		t.Fatal("cut after the reader stopped")
	}
	tr.Close()
	if !f.closed {
		t.Fatal("session not closed")
	}
}

// A logger that waits must not stop the tracker: what the tracker says, it
// says with its own lock held, also from the session's reader. On a real
// Windows the logger waited on a lock the starter held, and the start
// never came back (lab, 2026-12-03).
func TestLoggerNeverStopsTheTracker(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	tr := newTracker(Config{Logf: func(string, ...interface{}) { <-block }})
	done := make(chan struct{})
	go func() {
		defer close(done)
		// More messages than the queue holds, each from the reader's side.
		for i := 0; i < 4*logQueueLen; i++ {
			tr.mu.Lock()
			tr.badLogged = false
			tr.mu.Unlock()
			tr.Record(Record{Provider: DiskIoGUID, Opcode: opDiskWrite, Version: 1, Data: []byte{1}})
		}
		tr.Stopped(nil)
	}()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("the tracker waited for its logger")
	}
	tr.mu.Lock()
	bad := tr.bad
	tr.mu.Unlock()
	if bad != uint64(4*logQueueLen) {
		t.Fatalf("bad records counted: %d, want %d", bad, 4*logQueueLen)
	}
}

// Lab, Windows 7 SP1 (6.1), 2026-12-05: the private kernel session started
// without an error and carried no event, so the self-test saw no write and
// every pass compared the whole disk. The version decides which session.
func TestPrivateSessionOnlyFromWindows8(t *testing.T) {
	for _, c := range []struct {
		major, minor uint32
		want         bool
	}{{6, 0, false}, {6, 1, false}, {6, 2, true}, {6, 3, true}, {10, 0, true}, {5, 2, false}, {0, 0, true}} {
		if got := privatePossible(c.major, c.minor); got != c.want {
			t.Errorf("Windows %d.%d: private session possible = %v, want %v", c.major, c.minor, got, c.want)
		}
	}
}

// The session's buffers hold what a busy server reads and writes while the
// reader of the trace waits for a CPU, from the start: Windows adds none for
// events that a driver reports at a high interrupt level, as it does here.
// Until 2026-12-25 a server with 4 CPUs had 512 KiB, some 6500 events.
func TestTheSessionHasRoomForAReaderThatWaits(t *testing.T) {
	for _, cpus := range []int{1, 2, 4, 8, 32, 64, 128, 1000} {
		least, most := traceBuffers(cpus)
		if kb := least * bufferKB; kb < 4<<10 || least < 2*cpus && kb < 16<<10 {
			t.Errorf("%d CPUs: %d KB from the start", cpus, kb)
		}
		if kb := most * bufferKB; kb < 16<<10 || kb > 32<<10 || most < least {
			t.Errorf("%d CPUs: %d KB at the most", cpus, kb)
		}
	}
}

// A reader that ends because the tracker was closed is the tracker's own
// doing: the session and its marker are this program's to remove.
func TestReaderEndingAfterCloseIsAsked(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	tr.Close()
	if tr.Stopped(nil) {
		t.Fatal("the reader ending after Close was taken for the session being ended by something else")
	}
	if tr.Ended() != nil {
		t.Fatalf("a closed tracker says it ended by itself: %v", tr.Ended())
	}
}

// The test file on a volume of several pieces (a mirrored C:): Windows'
// answer about a byte of the volume, and what is made of it.
func TestFirstPhysicalAndStraightArea(t *testing.T) {
	ans := func(n uint32, pairs ...uint64) []byte {
		b := make([]byte, 8+16*len(pairs)/2)
		binary.LittleEndian.PutUint32(b, n)
		for i := 0; i < len(pairs); i += 2 {
			binary.LittleEndian.PutUint32(b[8+8*i:], uint32(pairs[i]))
			binary.LittleEndian.PutUint64(b[16+8*i:], pairs[i+1])
		}
		return b
	}
	// A mirror names two places: the first is taken.
	d, o, err := firstPhysical(ans(2, 0, 525336576+4096*100, 4, 1048576+4096*100))
	if err != nil || d != 0 || o != 525336576+4096*100 {
		t.Fatalf("mirror: disk %d offset %d, %v", d, o, err)
	}
	if _, _, err := firstPhysical(ans(0)); err == nil {
		t.Fatal("no place named: no error")
	}
	if _, _, err := firstPhysical([]byte{1, 0, 0, 0}); err == nil {
		t.Fatal("short answer: no error")
	}
	if _, _, err := firstPhysical(ans(1, 2, 1<<63+5)); err == nil {
		t.Fatal("a negative offset: no error")
	}

	a := Area{Offset: 4096 * 100, Length: 1 << 20}
	got, err := straightArea(a, 0, 525336576+4096*100, 0, 525336576+4096*100+1<<20-512)
	want := Area{Disk: 0, Offset: 525336576 + 4096*100, Length: 1 << 20, VolStart: 525336576}
	if err != nil || got != want {
		t.Fatalf("straight: %+v, %v (want %+v)", got, err, want)
	}
	// The last sector on another disk (the seam of a spanned volume), or not where a straight run ends (a stripe).
	if _, err := straightArea(a, 1, 5<<20, 3, 1<<20); err == nil || !strings.Contains(err.Error(), "does not lie in one straight run") {
		t.Fatalf("across a seam: %v", err)
	}
	if _, err := straightArea(a, 1, 5<<20, 1, 5<<20+2<<20); err == nil {
		t.Fatal("a striped layout: no error")
	}
	// A later piece of a spanned volume: the volume's start is not on this disk.
	got, err = straightArea(Area{Offset: 3 << 30, Length: 4096}, 3, 1<<20, 3, 1<<20+4096-512)
	if err != nil || got.VolStart != 0 || got.Disk != 3 || got.Offset != 1<<20 {
		t.Fatalf("later piece: %+v, %v", got, err)
	}
}

// No session outlives a restart of Windows: the marker that hcimig started the NT Kernel
// Logger says nothing about who holds it after one.
func TestAMarkerFromBeforeTheRestart(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		ago  time.Duration
		up   time.Duration
		want bool
	}{
		{"since the start", time.Hour, 2 * time.Hour, true},
		{"before it", 3 * time.Hour, 2 * time.Hour, false},
		{"not known how long it is up", 3 * time.Hour, 0, true},
	} {
		if got := sinceStart(now.Add(-c.ago), now, c.up); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
