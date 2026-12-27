package transfer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// ownView is a disk that the copying program reads itself (SharedDisk).
type ownView struct{ *memView }

func (v ownView) ProbeRead(int64) (time.Duration, error) { return 100 * time.Microsecond, nil }
func (v ownView) DiskLoad() (DiskLoad, bool)             { return DiskLoad{}, false }

// watchedView tells of its reads. A record can leave writes out (hidden).
type watchedView struct {
	*memView
	before func(disk int, off int64) (after func())
	hidden map[int64]bool
}

func (v *watchedView) ReadAt(p []byte, off int64) (int, error) {
	if v.before != nil {
		defer v.before(v.idx, off)()
	}
	return v.memView.ReadAt(p, off)
}

func (v *watchedView) ChangedSince(token string) ([]Extent, error) {
	all, err := v.memView.ChangedSince(token)
	var out []Extent
	for _, e := range all {
		if !v.hidden[e.Offset] {
			out = append(out, e)
		}
	}
	return out, err
}

type ownWatched struct{ *watchedView }

func (v ownWatched) ProbeRead(int64) (time.Duration, error) { return 100 * time.Microsecond, nil }
func (v ownWatched) DiskLoad() (DiskLoad, bool)             { return DiskLoad{}, false }

const (
	sideDisksN = 5
	sideBS     = 64 << 10
	sideN      = 300 // blocks of a disk
)

type sideRig struct {
	t      *testing.T
	srcs   []*memSource
	r      *Receiver
	memo   *PassMemo
	wrong  error // what the adaptation found
	hidden []map[int64]bool

	mu    sync.Mutex
	order []int // the disks, read by read
	now   int   // reads under way
	most  int
	said  func(e *trace.Event)
}

func newSideRig(t *testing.T) *sideRig { return sideRigOf(t, sideN, sideN, sideN, sideN, sideN) }

// sideRigOf: disks of so many blocks.
func sideRigOf(t *testing.T, blocks ...int64) *sideRig {
	g := &sideRig{t: t, r: &Receiver{Workers: 2}}
	for i, n := range blocks {
		s := &memSource{data: make([]byte, n*sideBS)}
		for b := int64(i); b < n; b += 7 { // zeros between them: quick to read
			s.write(b*sideBS+5, []byte(fmt.Sprint("disk ", i, " block ", b)))
		}
		g.srcs = append(g.srcs, s)
		g.hidden = append(g.hidden, map[int64]bool{})
		g.r.Disks = append(g.r.Disks, &memTarget{name: fmt.Sprint("/dev/vd", i), data: make([]byte, len(s.data))})
	}
	g.r.Finalize = func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		for i, s := range g.srcs {
			if !bytes.Equal(s.data, g.r.Disks[i].(*memTarget).snapshot()) {
				g.wrong = fmt.Errorf("disk %d is not what the source is when the guest is adapted", i)
			}
		}
		return "adapted", nil
	}
	return g
}

// copied: a rig whose first copy is over, and ten blocks of each disk were
// written since.
func copied(t *testing.T) *sideRig {
	g := newSideRig(t)
	res, err := g.pass(g.open(true, nil), SendOptions{})
	if err != nil || res.Memo == nil {
		t.Fatalf("the first copy: %v", err)
	}
	g.memo = res.Memo
	for i, s := range g.srcs {
		for k := int64(0); k < 8; k++ {
			s.write((k*31+int64(i))*sideBS+700, []byte(fmt.Sprint("a small write ", i, k)))
		}
		s.write(200*sideBS, bytes.Repeat([]byte{byte(i), 1, 2, 3, 5}, 2*sideBS/5))
	}
	return g
}

func (g *sideRig) open(own bool, before func(disk int, off int64)) (disks []SourceDisk) {
	for i, s := range g.srcs {
		v := &watchedView{memView: s.open(fmt.Sprint("disk", i), i, nil, "side"), hidden: g.hidden[i]}
		v.state, v.alloc = "", nil
		v.before = func(disk int, off int64) func() {
			g.mu.Lock()
			g.order = append(g.order, disk)
			if g.now++; g.now > g.most {
				g.most = g.now
			}
			g.mu.Unlock()
			if before != nil {
				before(disk, off)
			}
			return func() { g.mu.Lock(); g.now--; g.mu.Unlock() }
		}
		if own {
			disks = append(disks, ownWatched{v})
		} else {
			disks = append(disks, v)
		}
	}
	return disks
}

// pass copies them. o.Workers: 0: four; below 0: none is chosen.
func (g *sideRig) pass(disks []SourceDisk, o SendOptions) (*SendResult, error) {
	g.t.Helper()
	if o.Workers == 0 {
		o.Workers = 4
	} else if o.Workers < 0 {
		o.Workers = 0
	}
	o.BlockSize, o.Last = sideBS, g.memo
	o.Trace = trace.New(trace.Options{Stderr: io.Discard, Sink: func(e *trace.Event) {
		if g.said != nil {
			g.said(e)
		}
	}})
	g.order, g.most = nil, 0
	return memPass(g.t, g.r, disks, o)
}

// until waits for c, but not for ever: a test that waits in vain fails.
func (g *sideRig) until(c chan struct{}, what string) {
	select {
	case <-c:
	case <-time.After(20 * time.Second):
		g.t.Errorf("in vain: %s", what)
	}
}

// The disks of a final copy are open side by side, and all together have no
// more blocks in work than one has.
func TestTheDisksOfAFinalCopyAreOpenSideBySide(t *testing.T) {
	for _, c := range []struct {
		name                     string
		own, final, older, yield bool
		together                 bool
	}{
		{name: "final", own: true, final: true, together: true},
		{name: "the machine is at work", own: true},
		{name: "it gives way", own: true, final: true, yield: true},
		{name: "a platform hands the data out", final: true},
		{name: "an older new VM", own: true, final: true, older: true},
	} {
		g := copied(t)
		g.r.older = c.older
		begun, all := map[int]bool{}, make(chan struct{})
		var mu sync.Mutex
		atOnce := map[interface{}]int{} // what the trail says of each disk
		g.said = func(e *trace.Event) {
			if e.Step == "disk.send" && e.Ph == trace.PhStart {
				mu.Lock()
				atOnce[e.F["disks_at_once"]]++
				mu.Unlock()
			}
		}
		disks := g.open(c.own, func(disk int, off int64) {
			mu.Lock()
			first := !begun[disk]
			if begun[disk] = true; first && len(begun) == sideMost {
				close(all)
			}
			mu.Unlock()
			if first && c.together {
				g.until(all, "four disks at once")
			}
		})
		res, err := g.pass(disks, SendOptions{Final: c.final, Yield: c.yield})
		if err != nil || g.wrong != nil || c.final != (res.FinalizeLog == "adapted") {
			t.Fatalf("%s: %v, %v, %+v", c.name, err, g.wrong, res)
		}
		if g.most > 4 {
			t.Errorf("%s: %d reads at once with 4 workers", c.name, g.most)
		}
		if !c.together && !sort.IntsAreSorted(g.order) {
			t.Errorf("%s: a disk was read before the one before it had ended", c.name)
		}
		if want := map[bool]int{true: sideMost, false: 1}[c.together]; atOnce[want] != sideDisksN {
			t.Errorf("%s: disks at once in the trail: %v, want %d", c.name, atOnce, want)
		}
		if len(res.Disks) != sideDisksN || res.ReportWrong {
			t.Fatalf("%s: %+v", c.name, res)
		}
		for i, st := range res.Disks {
			if st.Disk != i || st.SentBlocks != 10 || st.Written != 10 || st.NotRead == 0 {
				t.Errorf("%s: disk %d: %+v", c.name, i, st)
			}
		}
	}
}

// The record of one disk is proven wrong while others are copied by theirs:
// those are compared whole as well, also when they are through by then, and
// nobody's miss stays. They need a place for it: one is read after another.
func TestAWrongRecordBesideOtherDisks(t *testing.T) {
	check, missed := int64(-1), int64(-1) // in a check block, and in one that is not looked at
	for b, l := int64(100), checkBlocks(sideN); b < 200; b++ {
		switch {
		case b%31 < sideDisksN: // the record names it
		case hasBlock(l, b):
			check = b*sideBS + 11
		default:
			missed = b*sideBS + 99
		}
	}
	for _, wrong := range []int{2, 0} {
		g := copied(t)
		for i := range g.srcs {
			g.srcs[i].write(missed, []byte("no check block, and not in the record"))
			g.hidden[i][missed] = true
		}
		g.srcs[wrong].write(check, []byte("in a check block, and not in the record"))
		g.hidden[wrong][check] = true
		proven, at := make(chan struct{}), 0
		var once sync.Once
		g.said = func(e *trace.Event) {
			if strings.Contains(e.Msg, "comparing everything") {
				once.Do(func() {
					g.mu.Lock()
					at = len(g.order)
					g.mu.Unlock()
					close(proven)
				})
			}
		}
		var reads [sideDisksN]int32
		res, err := g.pass(g.open(true, func(disk int, off int64) {
			switch n := atomic.AddInt32(&reads[disk], 1); {
			case wrong != 0 && disk < wrong && n == 9:
				g.until(proven, "the record of a disk is proven wrong")
			case wrong == 0 && disk == 0 && n == 1:
				// Until the others have nothing left to read.
				for was, i := -1, 0; i < 100; i++ {
					g.mu.Lock()
					now := len(g.order)
					g.mu.Unlock()
					if now == was && now > 3*250 {
						break
					}
					was = now
					time.Sleep(50 * time.Millisecond)
				}
			}
		}), SendOptions{Final: true})
		if err != nil || g.wrong != nil || !res.ReportWrong {
			t.Fatalf("disk %d: %v, %v, %+v", wrong, err, g.wrong, res)
		}
		for i, st := range res.Disks {
			if st.NotRead != 0 || st.Audited != (i == wrong) || i == wrong && st.RecordMissed != 2 {
				t.Errorf("the record of disk %d was wrong; disk %d: %+v", wrong, i, st)
			}
		}
		if wrong != 0 {
			continue // the others were still read by their records
		}
		turns, last := 0, -1
		for _, disk := range g.order[at:] {
			if disk != last {
				turns, last = turns+1, disk
			}
		}
		if n := len(g.order) - at; n < sideDisksN*sideN/2 || turns > sideDisksN+4*sideMost { // some blocks were in work
			t.Errorf("of %d reads after the record was proven wrong %d were of another disk than the one before", n, turns)
		}
	}
}

// One of several disks cannot be read any more. The copy ends with its name,
// the others go no further, and the next try has what they had delivered.
func TestADiskThatFailsBesideOthers(t *testing.T) {
	g := copied(t)
	seen, at := NewSeen(), checkBlocks(sideN)[20]*sideBS
	failed, after := int32(0), int32(0) // reads of the others since then
	disks := g.open(true, func(disk int, off int64) {
		if disk == 1 {
			if off == at {
				atomic.StoreInt32(&failed, 1)
			}
			return
		}
		atomic.AddInt32(&after, atomic.LoadInt32(&failed))
		time.Sleep(5 * time.Millisecond)
	})
	disks[1].(ownWatched).failAt = at
	res, err := g.pass(disks, SendOptions{Final: true, Seen: seen})
	if after > 2*unchangedCheck {
		t.Errorf("the others were read %d times more", after)
	}
	if err == nil || !strings.Contains(err.Error(), "disk1: ") || errors.Is(err, errAside) || !strings.Contains(err.Error(), "lost") {
		t.Fatalf("%v", err)
	}
	if len(res.Partial) == 0 || len(res.Partial) > sideMost {
		t.Fatalf("%d disk(s) ended, %d did not", len(res.Disks), len(res.Partial))
	}
	if res, err = g.pass(disks, SendOptions{Final: true, Seen: seen}); err != nil || g.wrong != nil || !res.FinalizeOK || res.ReportWrong {
		t.Fatalf("the next try: %v, %v, %+v", err, g.wrong, res)
	}
	if Delivered(res) == 0 {
		t.Error("the next try knows nothing of the first")
	}
}

// The storage of the new VM does not take a write, and the new VM ends the copy.
// It says which of its disks that was. Another disk of the copy can hear of the
// end first: that one is not named.
func TestAFailedWriteIsNotSaidOfAnotherDisk(t *testing.T) {
	g := copied(t)
	atomic.StoreInt32(&g.r.Disks[1].(*memTarget).failNext, 1)
	other, once := make(chan struct{}), sync.Once{}
	g.said = func(e *trace.Event) {
		if e.Step != "disk.send" || !e.IsSpanEnd() {
			return
		}
		if e.F["disk"] != 1 {
			once.Do(func() { close(other) })
			return
		}
		g.until(other, "the end of another disk")
		time.Sleep(50 * time.Millisecond) // that one is the first that failed
	}
	_, err := g.pass(g.open(true, func(disk int, off int64) {
		if disk != 1 {
			time.Sleep(5 * time.Millisecond) // still copied when the write has failed
		}
	}), SendOptions{Final: true})
	if err == nil || !strings.Contains(err.Error(), "write errors on /dev/vd1") {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), "(disk") {
		t.Errorf("the write to /dev/vd1 failed, and a disk that had nothing to do with it is named: %v", err)
	}
}

// syncTarget is a disk of the new VM with a flush of its own.
type syncTarget struct {
	*memTarget
	sync func() error
}

func (d syncTarget) Sync() error { return d.sync() }

// The last disk to come to its end waits for the others. One of those fails
// at its very end, when the new VM's storage does not take what was written:
// the last one does not end then.
func TestTheLastDiskWaitsForTheOthers(t *testing.T) {
	g := newSideRig(t)
	g.srcs, g.hidden, g.r.Disks = g.srcs[:2], g.hidden[:2], g.r.Disks[:2]
	flush, reads, fails := make(chan struct{}), int32(0), int32(0)
	var once sync.Once
	d := g.r.Disks[0].(*memTarget)
	g.r.Disks[0] = syncTarget{d, func() error {
		if atomic.LoadInt32(&fails) == 0 {
			return d.Sync()
		}
		once.Do(func() { close(flush) })
		time.Sleep(300 * time.Millisecond) // the other disk comes to its end
		return errors.New("input/output error")
	}}
	res, err := g.pass(g.open(true, nil), SendOptions{})
	if err != nil || res.Memo == nil {
		t.Fatalf("the first copy: %v", err)
	}
	g.memo = res.Memo
	g.srcs[0].write(200*sideBS, bytes.Repeat([]byte{1, 2, 3, 5}, sideBS/4))
	atomic.StoreInt32(&fails, 1)
	res, err = g.pass(g.open(true, func(disk int, off int64) {
		if disk == 1 && atomic.AddInt32(&reads, 1) == unchangedCheck {
			g.until(flush, "the flush of the other disk")
		}
	}), SendOptions{Final: true})
	if err == nil || !strings.Contains(err.Error(), "disk0: ") || !strings.Contains(err.Error(), "input/output error") {
		t.Fatalf("%v", err)
	}
	if len(res.Disks) != 0 || len(res.Partial) != 2 {
		t.Fatalf("%d disk(s) ended, %d did not", len(res.Disks), len(res.Partial))
	}
}

// Something ends the copy (Watch) while the last disk waits for the flush of
// another one: it is not ended on the new VM any more, which would read
// through what no copy wrote before it answers.
func TestAStopWhileTheLastDiskWaits(t *testing.T) {
	g := newSideRig(t)
	g.srcs, g.hidden, g.r.Disks = g.srcs[:2], g.hidden[:2], g.r.Disks[:2]
	res, err := g.pass(g.open(true, nil), SendOptions{})
	if err != nil || res.Memo == nil {
		t.Fatalf("the first copy: %v", err)
	}
	g.memo = res.Memo
	short := errors.New("the datastore is short of space")
	flush, stopped, reads, ended := make(chan struct{}), make(chan struct{}), int32(0), int32(0)
	g.r.atRest(func() {
		g.r.Disks[0] = syncTarget{g.r.Disks[0].(*memTarget), func() error {
			close(flush)
			g.until(stopped, "the stop")
			time.Sleep(300 * time.Millisecond) // the disks hear of it: nothing waits in between, only a busy machine
			return nil
		}}
		g.r.Disks[1] = syncTarget{g.r.Disks[1].(*memTarget), func() error {
			atomic.AddInt32(&ended, 1)
			return nil
		}}
	})
	g.r.Finalize = func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		t.Error("the guest was adapted after the copy had been stopped")
		return "", nil
	}
	_, err = g.pass(g.open(true, func(disk int, off int64) {
		if disk == 1 && atomic.AddInt32(&reads, 1) == unchangedCheck {
			g.until(flush, "the flush of the other disk")
		}
	}), SendOptions{Final: true, Watch: func() error {
		if atomic.LoadInt32(&reads) < unchangedCheck {
			return nil
		}
		time.Sleep(50 * time.Millisecond) // the last disk comes to its end
		close(stopped)
		return short
	}})
	if !errors.Is(err, short) {
		t.Fatalf("%v", err)
	}
	if n := atomic.LoadInt32(&ended); n != 0 {
		t.Error("the last disk was ended after the copy had been stopped")
	}
}

// After the last disk the new VM reads through what no copy wrote, on all its
// disks. So only one disk says that it is the last, and only when the others
// are over.
func TestOnlyTheLastDiskSaysSo(t *testing.T) {
	s := &sender{}
	for i := 0; i < 3; i++ {
		s.disks.all = append(s.disks.all, &sendDisk{idx: i, over: make(chan struct{})})
	}
	s.disks.toEnd = 3
	for _, sd := range s.disks.all[1:] {
		if s.endsLast(sd) {
			t.Fatalf("disk %d said that it is the last while others are copied", sd.idx)
		}
	}
	last := make(chan bool, 1)
	go func() { last <- s.endsLast(s.disks.all[0]) }()
	close(s.disks.all[1].over)
	select {
	case <-last:
		t.Fatal("the last disk did not wait for disk 2")
	case <-time.After(50 * time.Millisecond):
	}
	close(s.disks.all[2].over)
	select {
	case yes := <-last:
		if !yes {
			t.Fatal("no disk said that it is the last")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the last disk still waits when the others are over")
	}
}

// What several disks did is said as one figure.
func TestDisksAreAddedUp(t *testing.T) {
	var group []*sendDisk
	for i := int64(1); i <= 3; i++ {
		sd := &sendDisk{idx: int(i), scan: i, tRead: 10 * i, tTurn: 20 * i, tWait: 30 * i, tPack: 40 * i, tSend: 50 * i, readBytes: 60 * i}
		sd.stats.SentBytes, sd.stats.WireBytes, sd.stats.ReadErrors = 70*i, 80*i, 90*i
		group = append(group, sd)
	}
	sum := together(group)
	got := []int64{sum.scan, sum.tRead, sum.tTurn, sum.tWait, sum.tPack, sum.tSend, sum.readBytes, sum.stats.SentBytes, sum.stats.WireBytes, sum.stats.ReadErrors}
	if want := []int64{6, 60, 120, 180, 240, 300, 360, 420, 480, 540}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%v, want %v", got, want)
	}
}

// What is left to read (Progress.ReadLeft) counts every disk that is open, and
// those to come by what they hold; 0 when all of it is read in full. The one with the
// most is told apart (Progress.Longest).
func TestWhatIsLeftOfSeveralDisks(t *testing.T) {
	for _, c := range []struct {
		name  string
		third int64 // what will be read of a disk of 6400 that comes after the two (0: there is none)
		skip  bool  // the first of the two is compared whole, and holds 640 of its 6400
		want  int64
		most  int64
	}{
		{"both by the record", 0, false, 0, 150},
		{"a disk to come that holds little", 500, false, 60 + 150 + 500, 500},
		{"a disk to come that is read in full", 6400, false, 0, 6400},
		{"one is compared whole", 0, true, 640 + 5760/allocCheckEvery + 150, 640 + 5760/allocCheckEvery},
	} {
		over := &sendDisk{size: 6400, plan: 1000, scan: 1000, begun: true, at: sideEnds}
		a, b := &sendDisk{idx: 1, size: 6400, plan: 100, scan: 40, begun: true}, &sendDisk{idx: 2, size: 6400, plan: 200, scan: 50, begun: true, at: sideWaits}
		if c.skip {
			a.plan, a.scan, a.skip, a.haveSkip = 6400, 0, []Extent{{Offset: 0, Length: 640}}, true
		}
		s, all := &sender{reads: []int64{1000, a.plan, b.plan}}, []*sendDisk{over, a, b}
		if c.third > 0 {
			s.reads, all = append(s.reads, c.third), append(all, &sendDisk{idx: 3, size: 6400, plan: 6400})
		}
		if got, most := s.leftOf(all); got != c.want || most != c.most {
			t.Errorf("%s: %d left, %d of one disk, want %d and %d", c.name, got, most, c.want, c.most)
		}
	}
	// In the last rounds of a final copy nothing is planned any more.
	if got, _ := (&sender{}).leftOf([]*sendDisk{{size: 6400, plan: 50, scan: 10}}); got != 0 {
		t.Errorf("in the last rounds: %d left, want 0", got)
	}
}

// Each disk with a place brings the blocks that its workers have in work, and takes them
// with it. Where a person chose a number, it is for all disks together.
func TestBlocksInWorkFollowTheDisksThatAreRead(t *testing.T) {
	for _, chosen := range []bool{false, true} {
		s := &sender{bs: sideBS, workers: chosen, hands: make(chan *hand, 20)}
		disk := func(i, at, workers int) *sendDisk {
			sd := &sendDisk{idx: i, at: at, workers: int32(workers)}
			s.take(sd)
			return sd
		}
		a, b, c := disk(0, sideReads, 4), disk(1, sideWaits, 6), disk(2, sideWaits, 8)
		is := func(when string, want, wantChosen int) {
			t.Helper()
			if chosen {
				want = wantChosen
			}
			s.countHands()
			var out []*hand
			for len(s.hands) > 0 { // those that are too many go when they come back
				out = append(out, s.hand())
			}
			for _, h := range out {
				s.handBack(h)
			}
			if len(s.hands) != want || s.disks.hands != want {
				t.Errorf("chosen %v, %s: %d blocks in work, counted %d, want %d", chosen, when, len(s.hands), s.disks.hands, want)
			}
		}
		is("one is read, and has fewer workers than another", 8, 8)
		b.at = sideReads
		is("two are read", 10, 8)
		c.at = sideReads
		is("three are read", 18, 8)
		b.workers = 16
		is("more than there is room for", 20, 16)
		b.at, b.workers = sideEnds, 6
		is("one is through", 12, 8)
		c.at = sideEnds
		is("one is left", 4, 4)
		a.at = sideEnds
		is("none is left", 1, 1)
	}
}

// The new VM writes as many blocks at a time as for one disk, for each that is written to.
func TestTheNewVMWritesToEachDiskAsToOne(t *testing.T) {
	for _, c := range []struct{ each, bs, most int }{{4, 1 << 20, 16}, {4, 8 << 20, 8}, {12, 8 << 20, 12}, {1, 64 << 10, 4}} {
		w := newWriters(c.each, c.bs)
		if w.most != c.most {
			t.Errorf("%d for a disk, blocks of %d: %d in all, want %d", c.each, c.bs, w.most, c.most)
		}
	}
	w, a, b := newWriters(2, 1<<20), &recvDisk{}, &recvDisk{}
	take := func(d *recvDisk) chan struct{} {
		c := make(chan struct{})
		go func() { w.take(d); close(c) }()
		return c
	}
	comes := func(what string, c chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s waits", what)
		}
	}
	stays := func(what string, c chan struct{}) {
		t.Helper()
		select {
		case <-c:
			t.Fatalf("%s does not wait", what)
		case <-time.After(20 * time.Millisecond):
		}
	}
	comes("the first block of a", take(a))
	comes("the second", take(a))
	third := take(a)
	stays("the third, with one disk", third)
	w.done(a)
	comes("the third, after one was written", third)
	comes("the first of b, beside two of a", take(b))
	comes("the second of b", take(b))
	fifth := take(b)
	stays("a fifth", fifth)
	w.done(a)
	comes("it, after one of a was written", fifth)
	w.done(a) // b has three now, and is alone
	stays("the next of b", take(b))
	w.done(b)
	w.done(b)

	w = newWriters(4, 8<<20)
	for i := 0; i < 4; i++ {
		comes("large blocks of a", take(a))
		comes("large blocks of b", take(b))
	}
	ninth := take(&recvDisk{})
	stays("the block for which there is no memory", ninth)
	w.done(b)
	comes("it, after one of b was written", ninth)
}

// A disk without a place is at rest when none of its blocks is in work, and when the new VM
// has told all that it was asked for of it: it reads its disk for that.
func TestADiskIsBusyUntilTheNewVMHasToldAll(t *testing.T) {
	const n = 1000
	now := time.Unix(1e9, 0)
	for _, c := range []struct {
		name   string
		pieces bool
		ask    func(s *sender, sd *sendDisk) // for all of it, in the end
	}{
		{"all at once", false, func(s *sender, sd *sendDisk) { s.ask(sd, nil); s.ask(sd, nil) }},
		{"by the record, and then the others in pieces", true, func(s *sender, sd *sendDisk) {
			s.ask(sd, []int64{3, 4, 700})
			for b := int64(0); b < n; b++ {
				s.piece(sd, b, now)
			}
			s.ask(sd, []int64{5})
		}},
		{"an older new VM", false, func(s *sender, sd *sendDisk) { s.asks = false; s.ask(sd, []int64{3}); s.ask(sd, []int64{4}) }},
	} {
		s, sd := &sender{bs: sideBS, asks: true}, &sendDisk{bs: sideBS, n: n, size: n * sideBS, at: sideWaits, dst: newHashList(n)}
		s.disks.pieces, sd.cond = c.pieces, sync.NewCond(&sd.mu)
		is := func(when string, want bool) {
			t.Helper()
			if _, busy := sd.needs(); busy != want {
				t.Errorf("%s, %s: busy %v (%d not told yet)", c.name, when, busy, sd.owed)
			}
		}
		is("nothing was asked", false)
		c.ask(s, sd)
		is("asked", true)
		if !sd.tell(1, make([]byte, (n-1)*proto.HashSize)) {
			t.Fatal("the answer is not taken")
		}
		is("but for one block", true)
		sd.tell(0, make([]byte, proto.HashSize))
		is("all is told", false)
		sd.at = sideReads
		if err := sd.goesOn(); err != nil {
			t.Fatal(err)
		}
		is("a block is in work", true)
		sd.blockDone()
		is("it is done", false)
	}
}

// The new VM keeps as many disks open as it said, and takes data for those.
func TestHowManyDisksTheNewVMKeepsOpen(t *testing.T) {
	for _, older := range []bool{false, true} {
		g := newSideRig(t)
		g.r.older = older
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		over := make(chan error, 1)
		go func() { _, err := g.r.Serve(rcv); rcv.Close(); over <- err }()
		say := func(m Msg) Msg {
			if err := snd.WriteJSON(m); err != nil {
				t.Fatal(err)
			}
			for {
				typ, p, err := snd.ReadFrame(nil)
				if err != nil {
					t.Fatal(err)
				}
				var a Msg
				if typ == 'J' && jsonUnmarshal(p, &a) == nil {
					return a
				}
			}
		}
		m := &inventory.Machine{Hostname: "h", OS: "test", Firmware: "bios"}
		for i, s := range g.srcs {
			m.Disks = append(m.Disks, inventory.Disk{Index: i, Name: fmt.Sprint("disk", i), Size: int64(len(s.data))})
		}
		hello := say(Msg{Op: "hello", Version: 1, BlockSize: sideBS, Machine: m})
		want := sideMost
		if older {
			want = 0
		}
		if hello.Open != want {
			t.Fatalf("older %v: %+v", older, hello)
		}
		if want == 0 {
			want = 1
		}
		for i := 0; i <= want; i++ {
			a := say(Msg{Op: "disk_begin", Disk: i, Size: m.Disks[i].Size, Want: &[]Extent{}})
			if i < want && a.Op != "disk_ready" || i == want && a.Op != "error" {
				t.Fatalf("older %v, disk %d: %+v", older, i, a)
			}
		}
		snd.Close()
		if err := <-over; err == nil || !strings.Contains(err.Error(), fmt.Sprintf("while %d disk(s) are open", want)) {
			t.Fatalf("older %v: %v", older, err)
		}
	}
}

// sharedFSDisk lies under one file system with the disks beside it. That one is
// asked what is free, and answers one question at a time (inTime of package
// source): whoever asks meanwhile learns nothing.
type sharedFSDisk struct {
	ownWatched
	busy *int32
	free []Extent
}

func (v sharedFSDisk) FreeAreas() []Extent {
	if !atomic.CompareAndSwapInt32(v.busy, 0, 1) {
		return nil
	}
	defer atomic.StoreInt32(v.busy, 0)
	time.Sleep(20 * time.Millisecond)
	return v.free
}

// The disks of a final copy ask for the free space of the file system they have
// in common one after another. Space that was left out as free holds other data
// on the source: a check block there says nothing about the record.
func TestDisksSideBySideAskOneAfterAnother(t *testing.T) {
	g, busy := newSideRig(t), int32(0)
	free := []Extent{{Offset: 40 * sideBS, Length: 200 * sideBS}}
	disks := func() (l []SourceDisk) {
		for _, d := range g.open(true, nil) {
			l = append(l, sharedFSDisk{d.(ownWatched), &busy, free})
		}
		return l
	}
	res, err := g.pass(disks(), SendOptions{})
	if err != nil || res.Memo == nil {
		t.Fatalf("the first copy: %v", err)
	}
	g.memo = res.Memo
	g.r.Finalize = func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "adapted", nil }
	if res, err = g.pass(disks(), SendOptions{Final: true}); err != nil {
		t.Fatal(err)
	}
	for i, st := range res.Disks {
		if res.ReportWrong || st.SentBlocks != 0 || st.NotRead == 0 {
			t.Errorf("disk %d, of which nothing was written: record called wrong %v, %+v", i, res.ReportWrong, st)
		}
	}
}
