package transfer

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

const (
	sinceBS = 64 << 10
	sinceN  = 1024 // blocks: the check blocks are every fourth
)

// sinceView is a memView that counts what is read of it, whose record can
// leave blocks out, and whose connection breaks at one read.
type sinceView struct {
	*memView
	mu     sync.Mutex
	reads  int
	bytes  int64
	cutAt  int  // the read at which it breaks (0: never)
	closed bool // the connection is closed then; otherwise the read fails
	cut    func()
	hidden map[int64]bool
	beside int64 // the record names every place this many bytes beside the truth
}

func (v *sinceView) ReadAt(p []byte, off int64) (int, error) {
	v.mu.Lock()
	v.reads++
	v.bytes += int64(len(p))
	now := v.reads == v.cutAt
	v.mu.Unlock()
	if now {
		if !v.closed {
			return 0, errors.New("connection to the host lost")
		}
		v.cut()
	}
	return v.memView.ReadAt(p, off)
}

func (v *sinceView) ChangedSince(token string) ([]Extent, error) {
	all, err := v.memView.ChangedSince(token)
	var out []Extent
	for _, e := range all {
		if !v.hidden[e.Offset/sinceBS] {
			e.Offset += v.beside
			out = append(out, e)
		}
	}
	return out, err
}

type sinceRig struct {
	t      *testing.T
	src    *memSource
	tg     *memTarget
	r      *Receiver
	memo   *PassMemo
	hidden map[int64]bool
	as     func(*sinceView) SourceDisk // what the engine gets instead (nil: the view itself)
	log    []string
	logMu  sync.Mutex
}

var (
	sinceOnce sync.Once
	sinceData []byte // what the source of every sinceRig holds at first
)

// newSinceRig: a disk of random data and a good copy of it. The data is made
// once and the new VM's disk holds it already when that copy begins: with the
// race detector, making and sending it took longer than all that a test does
// with the two.
func newSinceRig(t *testing.T) *sinceRig {
	sinceOnce.Do(func() {
		sinceData = make([]byte, sinceN*sinceBS)
		rand.New(rand.NewSource(3)).Read(sinceData)
	})
	g := &sinceRig{t: t, src: &memSource{data: make([]byte, len(sinceData))}, hidden: map[int64]bool{}}
	g.src.write(0, sinceData)
	g.tg = &memTarget{name: "/dev/vda", data: append([]byte(nil), sinceData...)}
	g.r = &Receiver{Disks: []TargetDisk{g.tg}, Workers: 2, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		return "adapted in part", errors.New("the adaptation failed")
	}}
	res, err := g.pass(g.open(nil), SendOptions{})
	if err != nil || res.Memo == nil {
		t.Fatalf("the first copy: %v, %+v", err, res)
	}
	g.memo = res.Memo
	return g
}

// open: a new cut; live is what the guest does at every read of it.
func (g *sinceRig) open(live func()) *sinceView {
	v := &sinceView{memView: g.src.open("disk0", 0, live, "since"), hidden: g.hidden}
	v.state, v.alloc = "", nil // it runs, read through a snapshot; no list of unused areas
	return v
}

// change writes other data to a block.
func (g *sinceRig) change(blocks ...int64) {
	for _, b := range blocks {
		p := make([]byte, 100)
		rand.New(rand.NewSource(b + g.src.nw*7919)).Read(p)
		g.src.write(b*sinceBS+17, p)
	}
}

// fill writes whole blocks: they are copied as such, and are on their way
// before the next one is read.
func (g *sinceRig) fill(blocks ...int64) {
	for _, b := range blocks {
		p := make([]byte, sinceBS)
		rand.New(rand.NewSource(b + g.src.nw*7919)).Read(p)
		g.src.write(b*sinceBS, p)
	}
}

func (g *sinceRig) pass(v *sinceView, o SendOptions) (*SendResult, error) {
	g.t.Helper()
	o.BlockSize, o.Workers = sinceBS, 1
	if o.Seen == nil {
		o.Seen = NewSeen()
	}
	o.Logf = func(f string, a ...interface{}) {}
	o.Trace = trace.New(trace.Options{Stderr: io.Discard, Sink: func(e *trace.Event) {
		g.logMu.Lock()
		g.log = append(g.log, e.Step+": "+e.Msg)
		g.logMu.Unlock()
	}})
	snd, rcv, err := pair(g.t, "secret", "secret")
	if err != nil {
		g.t.Fatal(err)
	}
	v.mu.Lock()
	v.reads, v.bytes, v.cut = 0, 0, func() { snd.Close() }
	v.mu.Unlock()
	done := make(chan struct{})
	g.tg.cut = func() { rcv.Close() }
	go func() { defer close(done); defer rcv.Close(); g.r.Serve(rcv) }()
	var d SourceDisk = v
	if g.as != nil {
		d = g.as(v)
	}
	res, err := Send(snd, &inventory.Machine{Hostname: "since", OS: "test", Firmware: "bios"}, []SourceDisk{d}, o)
	snd.Close()
	<-done
	return res, err
}

// broken: a pass that ends at this read, over a closed connection or with a
// read that fails (everything sent before it then arrives).
func (g *sinceRig) broken(v *sinceView, o SendOptions, at int, closed bool) {
	g.t.Helper()
	v.cutAt, v.closed = at, closed
	if _, err := g.pass(v, o); err == nil {
		g.t.Fatal("the copy that was to break ended well")
	}
	v.cutAt = 0
}

func (g *sinceRig) equal() {
	g.t.Helper()
	g.tg.mu.RLock()
	defer g.tg.mu.RUnlock()
	if !bytes.Equal(g.src.data, g.tg.data) {
		g.t.Fatal("the new VM's disk differs from the source")
	}
}

func (g *sinceRig) said(what string) bool {
	g.logMu.Lock()
	defer g.logMu.Unlock()
	return strings.Contains(strings.Join(g.log, "\n"), what)
}

func blockRange(from, n int64) (out []int64) {
	for b := from; b < from+n; b++ {
		out = append(out, b)
	}
	return
}

// The connection breaks in a later copy, or the copy is given up. Its first
// block took the seal of the last good copy away, and the next try, or the
// next copy, compared the whole disk; in a cutover with the source off. Now
// it compares what the source's record names, what the broken copy wrote and
// the check blocks.
func TestABrokenCopyDoesNotCostAWholeCompare(t *testing.T) {
	const most = unchangedCheck + 200 + 200 // the check blocks, what was written before each copy
	for _, closed := range []bool{false, true} {
		for _, final := range []bool{false, true} {
			g := newSinceRig(t)
			g.fill(blockRange(300, 100)...)
			g.fill(blockRange(800, 100)...)
			// Broken after the check blocks and 120 of the 200 written ones.
			v, seen := g.open(nil), NewSeen()
			o := SendOptions{Last: g.memo, Seen: seen, Final: final}
			g.broken(v, o, 256-50+120, closed)
			if g.r.currentSeal() != "" {
				t.Fatal("the broken copy was to write to the new VM")
			}

			// The same copy tries again: what it had not delivered.
			res, err := g.pass(v, o)
			if err != nil {
				t.Fatal(err)
			}
			g.equal()
			if v.reads > 150 {
				t.Errorf("closed %v, final %v: the second try read %d of %d blocks; about 80 were missing", closed, final, v.reads, sinceN)
			}
			if st := res.Disks[0]; res.ReportWrong || st.NotRead == 0 || st.Named != 200*sinceBS {
				t.Errorf("closed %v, final %v: wrong=%v, %+v", closed, final, res.ReportWrong, st)
			}
			if final {
				continue
			}

			// A copy that broke and was given up; the source runs on.
			memo := res.Memo
			g.fill(blockRange(100, 200)...)
			g.broken(g.open(nil), SendOptions{Last: memo}, 256+100, closed)
			g.fill(blockRange(600, 200)...)
			v = g.open(nil)
			if res, err = g.pass(v, SendOptions{Last: memo}); err != nil {
				t.Fatal(err)
			}
			g.equal()
			if v.reads > most || res.ReportWrong || res.Disks[0].NotRead == 0 {
				t.Errorf("closed %v: the copy after one that was given up read %d of %d blocks (want at most %d), wrong=%v", closed, v.reads, sinceN, most, res.ReportWrong)
			}
			if !g.said("source.go-on: a copy that did not end wrote to the new VM since the last good one") {
				t.Errorf("no line says why more than the record names was compared")
			}
		}
	}
}

// A copy went well and the connection broke before its answer arrived. The
// new VM went by that copy from then on and the source by the one before it,
// so the next try, or the next copy, compared the whole disk.
func TestALostAnswerDoesNotCostAWholeCompare(t *testing.T) {
	for _, another := range []bool{false, true} {
		g := newSinceRig(t)
		g.fill(blockRange(300, 100)...)
		v, seen := g.open(nil), NewSeen()
		if _, err := g.pass(v, SendOptions{Last: g.memo, Seen: seen}); err != nil {
			t.Fatal(err)
		}
		want := 0
		if another { // copy, not another try of the same
			g.fill(blockRange(600, 100)...)
			v, seen, want = g.open(nil), NewSeen(), unchangedCheck+200
		}
		v.reads = 0
		res, err := g.pass(v, SendOptions{Last: g.memo, Seen: seen})
		if err != nil {
			t.Fatal(err)
		}
		g.equal()
		if v.reads > want || res.ReportWrong || res.Disks[0].NotRead == 0 {
			t.Errorf("another copy %v: %d of %d blocks read, want at most %d; record wrong: %v", another, v.reads, sinceN, want, res.ReportWrong)
		}
		// The answer that did arrive counts from here on.
		g.fill(blockRange(500, 10)...)
		v = g.open(nil)
		if res, err = g.pass(v, SendOptions{Last: res.Memo}); err != nil || v.reads > unchangedCheck+10 {
			t.Fatalf("the copy after it: %v, %d blocks read", err, v.reads)
		}
		g.equal()
	}
}

// What the source no longer holds goes from the new VM too: a source put
// back to the state of the last good copy (a snapshot) after a copy that
// broke. Its record names nothing, and the new VM holds blocks of a state
// that is gone.
func TestBlocksOfABrokenCopyAreTakenBack(t *testing.T) {
	g := newSinceRig(t)
	was := append([]byte(nil), g.src.data...)
	log := len(g.src.log)
	g.change(blockRange(301, 3)...) // no check block among them but 304
	g.change(blockRange(701, 2)...)
	g.broken(g.open(nil), SendOptions{Last: g.memo}, 256+4, false)
	copy(g.src.data, was)
	g.src.log = g.src.log[:log]
	v := g.open(nil)
	res, err := g.pass(v, SendOptions{Last: g.memo})
	if err != nil {
		t.Fatal(err)
	}
	g.equal()
	if v.reads > unchangedCheck+5 || res.ReportWrong {
		t.Errorf("%d blocks read, wrong=%v", v.reads, res.ReportWrong)
	}
}

// lastRound is a machine that writes once more at the end of a final copy, and whose
// connection breaks when the copy has taken that over and asks what was written since.
type lastRound struct {
	*busyMachine
	g      *sinceRig
	blocks []int64
}

func (l *lastRound) Step(first bool) (time.Time, []StepAreas, error) {
	if !first {
		return time.Time{}, nil, errors.New("connection to the host lost")
	}
	l.g.change(l.blocks...)
	a := StepAreas{}
	for _, b := range l.blocks {
		a.Written = append(a.Written, Extent{Offset: b * sinceBS, Length: sinceBS})
	}
	return time.Now(), []StepAreas{a}, nil
}

// The same when it broke in the last rounds of a final copy: what only these brought is
// taken back too. (Its record goes back with a source that is set back, 2026-12-25.)
func TestBlocksOfTheLastRoundsAreTakenBack(t *testing.T) {
	g := newSinceRig(t)
	was := append([]byte(nil), g.src.data...)
	log := len(g.src.log)
	l := &lastRound{busyMachine: newBusyMachine(sinceN * sinceBS), g: g, blocks: append(blockRange(301, 3), blockRange(701, 2)...)}
	l.room = 1 // nothing waits in memory
	if _, err := g.pass(g.open(func() {}), SendOptions{Last: g.memo, Final: true, Settle: l}); err == nil {
		t.Fatal("the copy that was to break ended well")
	}
	if bytes.Equal(g.tg.snapshot(), was) {
		t.Fatal("the round did not reach the new VM")
	}
	copy(g.src.data, was)
	g.src.log = g.src.log[:log]
	v := g.open(nil)
	res, err := g.pass(v, SendOptions{Last: g.memo})
	if err != nil {
		t.Fatal(err)
	}
	g.equal()
	if v.reads > unchangedCheck+5 || res.ReportWrong {
		t.Errorf("%d blocks read, wrong=%v", v.reads, res.ReportWrong)
	}
}

// A check block that differs proves the source's record wrong, and every
// block is compared. The copy breaks after that block went over and before
// it was judged: the new VM holds it now, so nothing would differ in the
// next try, and the writes the record missed elsewhere would stay behind.
func TestAWrongRecordIsFoundThoughTheCopyBroke(t *testing.T) {
	const check, elsewhere = 0, 701 // block 0 is a check block, 701 is not
	for _, closed := range []bool{false, true} {
		for _, again := range []bool{true, false} {
			for _, final := range []bool{false, true} {
				g := newSinceRig(t)
				g.hidden[check], g.hidden[elsewhere] = true, true
				g.change(check, elsewhere)
				g.change(blockRange(300, 50)...)
				v, seen := g.open(nil), NewSeen()
				o := SendOptions{Last: g.memo, Seen: seen, Final: final}
				g.broken(v, o, 100, closed)
				if !again {
					v, o.Seen = g.open(nil), nil // another copy, not another try
				}
				res, err := g.pass(v, o)
				if err != nil {
					t.Fatal(err)
				}
				g.equal()
				if !res.ReportWrong {
					t.Errorf("closed %v, same copy %v, final %v: the record's miss was not reported", closed, again, final)
				}
			}
		}
	}
}

// On a source that runs while it is read, a check block may differ because
// the guest wrote it after the copy's cut: the next copy's record tells
// (PassMemo.Pending). A break in between changes nothing about that.
func TestABreakKeepsTheOpenQuestionOfALiveSource(t *testing.T) {
	for _, closed := range []bool{false, true} {
		for _, wrong := range []bool{false, true} {
			g := newSinceRig(t)
			g.change(blockRange(300, 50)...)
			g.hidden[0] = wrong
			var once sync.Once
			v, seen := g.open(func() { once.Do(func() { g.change(0) }) }), NewSeen()
			o := SendOptions{Last: g.memo, Seen: seen}
			g.broken(v, o, 100, closed)
			res, err := g.pass(v, o)
			if err != nil {
				t.Fatal(err)
			}
			if res.ReportWrong || res.Memo == nil || len(res.Memo.Pending) != 1 || len(res.Memo.Pending[0]) != 1 || res.Memo.Pending[0][0] != 0 {
				t.Fatalf("closed %v: wrong=%v, memo %+v; want block 0 to be decided by the next copy", closed, res.ReportWrong, res.Memo)
			}
			if v.reads > 256 {
				t.Errorf("closed %v: the second try read %d blocks", closed, v.reads)
			}
			v = g.open(func() {})
			if res, err = g.pass(v, SendOptions{Last: res.Memo}); err != nil {
				t.Fatal(err)
			}
			g.equal()
			if res.ReportWrong != wrong {
				t.Errorf("closed %v: the next copy calls the record wrong: %v; want %v", closed, res.ReportWrong, wrong)
			}
		}
	}
}

// afterCut is a sinceView whose record can also be asked, after the reads,
// for what was written since this copy's cut (DuringTracker).
type afterCut struct{ *sinceView }

func (v afterCut) WrittenSinceCut() ([]Extent, error) {
	all, err := (&duringView{memView: v.memView}).WrittenSinceCut()
	var out []Extent
	for _, e := range all {
		if !v.hidden[e.Offset/sinceBS] {
			out = append(out, e)
		}
	}
	return out, err
}

// The final copy of a source that runs on. The guest writes a check block
// after the copy's cut, the block is sent, and the connection breaks. No copy
// comes after this one that could decide (PassMemo.Pending), so its next try
// asks the record of this very copy, as it does when nothing breaks: the
// record is right, and a cutover does not wait for a whole compare.
func TestABreakOfAFinalCopyDoesNotBlameTheRecord(t *testing.T) {
	for _, closed := range []bool{false, true} {
		for _, wrong := range []bool{false, true} {
			for _, asked := range []bool{true, false} {
				g := newSinceRig(t)
				g.change(blockRange(300, 50)...)
				g.hidden[0] = wrong
				var once sync.Once
				v, seen := g.open(func() { once.Do(func() { g.change(0) }) }), NewSeen()
				if asked {
					g.as = func(v *sinceView) SourceDisk { return afterCut{v} }
				}
				o := SendOptions{Last: g.memo, Seen: seen, Final: true}
				g.broken(v, o, 100, closed)
				res, err := g.pass(v, o)
				if err != nil {
					t.Fatal(err)
				}
				g.equal()
				if want := wrong || !asked; res.ReportWrong != want {
					t.Errorf("closed %v, record %v, wrong %v: the record is called wrong: %v", closed, asked, wrong, res.ReportWrong)
				}
				if !wrong && asked && v.reads > 256 {
					t.Errorf("closed %v: the second try read %d of %d blocks", closed, v.reads, sinceN)
				}
			}
		}
	}
}

// Where the new VM cannot say what became of its disks, everything is
// compared as before.
func TestWhatVoidsTheRecordOfABrokenCopy(t *testing.T) {
	for name, do := range map[string]func(g *sinceRig, o *SendOptions){
		"the guest was adapted": func(g *sinceRig, o *SendOptions) {
			if res, err := g.pass(g.open(nil), SendOptions{Last: g.memo, Final: true}); err != nil || res.FinalizeOK {
				g.t.Fatalf("%v, %+v", err, res)
			}
		},
		"the receiver started again": func(g *sinceRig, o *SendOptions) {
			g.broken(g.open(nil), SendOptions{Last: g.memo}, 256, false)
			g.r = &Receiver{Disks: g.r.Disks}
		},
		"a sender from before 2026-12-24 wrote": func(g *sinceRig, o *SendOptions) {
			g.broken(g.open(nil), SendOptions{Last: g.memo}, 256, false)
			oldSender(g)
		},
		"a verify began": func(g *sinceRig, o *SendOptions) {
			g.broken(g.open(nil), SendOptions{Last: g.memo, Rehash: true}, 250, false) // it wrote blocks 200 to 249
		},
		"the disks are not the same ones": func(g *sinceRig, o *SendOptions) {
			g.broken(g.open(nil), SendOptions{Last: g.memo}, 256, false)
			g.r.atRest(func() { g.tg.name = "/dev/vdb" })
		},
	} {
		g := newSinceRig(t)
		g.fill(blockRange(200, 100)...)
		var o SendOptions
		do(g, &o)
		o.Last = g.memo
		v := g.open(nil)
		if _, err := g.pass(v, o); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		g.equal()
		if v.reads != sinceN {
			t.Errorf("%s: the next copy read %d of %d blocks, want all", name, v.reads, sinceN)
		}
	}
}

// oldSender writes one block as a program does that does not say which
// blocks its record did not name.
func oldSender(g *sinceRig) {
	g.t.Helper()
	snd, rcv, err := pair(g.t, "secret", "secret")
	if err != nil {
		g.t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); g.r.Serve(rcv) }()
	say := func(m Msg, want string) (a Msg) {
		if err := snd.WriteJSON(m); err != nil {
			g.t.Fatal(err)
		}
		if err := snd.ReadJSON(&a); err != nil || a.Op != want {
			g.t.Fatalf("%v, %+v; want %s", err, a, want)
		}
		return
	}
	size := int64(len(g.src.data))
	ok := say(Msg{Op: "hello", Version: proto.Version, BlockSize: sinceBS, Machine: &inventory.Machine{Hostname: "old", Disks: []inventory.Disk{{Name: "disk0", Size: size}}}}, "hello_ok")
	if ok.Good != nil || ok.Outside {
		g.t.Fatalf("a sender that does not ask was told: %+v", ok)
	}
	say(Msg{Op: "disk_begin", Size: size}, "disk_ready")
	p := bytes.Repeat([]byte{7}, sinceBS)
	if err := snd.WriteData(&proto.DataHeader{Offset: 9 * sinceBS, RawLen: sinceBS, Hash: proto.HashBlock(p)}, p); err != nil {
		g.t.Fatal(err)
	}
	snd.Flush()
	go func() { // the hashes: as long as nobody takes them the new VM may not come to the block
		for err := error(nil); err == nil; {
			_, _, err = snd.ReadFrame(func(n int) []byte { return make([]byte, n) })
		}
	}()
	// The connection ends when the block is there, not before.
	got := make([]byte, sinceBS)
	for end := time.Now().Add(time.Minute); !bytes.Equal(got, p); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			g.t.Fatal("the old sender's block did not arrive")
		}
		g.tg.ReadAt(got, 9*sinceBS)
	}
	snd.Close()
	<-done
}

// The new VM's list stays small, and gives up where it would not say much.
func TestTheRecordOfABrokenCopyIsBounded(t *testing.T) {
	disk := []TargetDisk{&memTarget{name: "/dev/vda"}}
	const bs = 1 << 20
	s := newSince("seal", bs, disk)
	for b := int64(0); b < 16<<20; b += 16 { // a million blocks over 16 TiB
		s.note("/dev/vda", b, bs, false)
	}
	g := s.tell(disk, bs)
	if g == nil || len(g.Wrote[0]) > sinceMost {
		t.Fatalf("%+v areas", len(g.Wrote[0]))
	}
	for b := int64(0); b < 16<<20; b += 16 * 997 {
		if !overlaps(g.Wrote[0], b*bs, bs) {
			t.Fatalf("block %d is in no area", b)
		}
	}
	if s.tell(disk, 2*bs) != nil || s.tell(append(disk, disk[0]), bs) != nil {
		t.Error("told for other blocks, or other disks")
	}
	for b := int64(0); b < outsideMost; b++ {
		s.note("/dev/vda", b, bs, true)
		s.note("/dev/vda", b, bs, true) // once each
	}
	if g = s.tell(disk, bs); g == nil || len(g.Outside[0]) != outsideMost {
		t.Fatal("the blocks outside the record are not all told")
	}
	s.note("/dev/vda", outsideMost, bs, true)
	if s.tell(disk, bs) != nil {
		t.Error("a record that misses thousands of blocks is still gone by")
	}
	s = newSince("seal", bs, disk)
	s.note("/dev/vda", 1, bs/2, false)
	if s.tell(disk, bs) != nil {
		t.Error("blocks of another size were noted as if they were these")
	}
}
