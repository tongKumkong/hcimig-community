package transfer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// newDisk is a disk of a new VM. What the platform left on it (junk) is not
// seen by the look at a few places, only by a read of whole blocks. Those
// reads can be held.
type newDisk struct {
	*memTarget
	read  int64         // bytes read as whole blocks
	hold  chan struct{} // nil: not held
	late  int32         // a held read was let go because the test took too long
	sick  map[int64]int // blocks that cannot be read; > 0: until they were written so many times
	sicks int32         // reads that failed
	// zeroing: zeros are about to be written; they wait for zeroGo.
	zeroing, zeroGo chan struct{}
}

func newNewDisk(size int64, junk ...int64) *newDisk {
	d := &newDisk{memTarget: &memTarget{name: "/dev/vda", data: make([]byte, size)}, sick: map[int64]int{}}
	for _, off := range junk {
		copy(d.data[off:], bytes.Repeat([]byte("junk"), 1024))
	}
	return d
}

func (d *newDisk) ReadAt(p []byte, off int64) (int, error) {
	if n := len(p); n == blankPlace || n == 1<<20 || n == 2<<20 {
		for i := range p {
			p[i] = 0
		}
		return n, nil // the look before the copy: it meets nothing
	}
	atomic.AddInt64(&d.read, int64(len(p)))
	if d.hold != nil {
		select {
		case <-d.hold:
		case <-time.After(20 * time.Second):
			atomic.StoreInt32(&d.late, 1)
		}
	}
	d.mu.Lock()
	bad := d.sick[off] != 0
	d.mu.Unlock()
	if bad {
		atomic.AddInt32(&d.sicks, 1)
		return 0, errors.New("input/output error")
	}
	return d.memTarget.ReadAt(p, off)
}

func (d *newDisk) Zero(off, n int64) error {
	if d.zeroing != nil {
		close(d.zeroing)
		<-d.zeroGo
	}
	d.mu.Lock()
	switch left := d.sick[off]; {
	case left < 0:
		d.mu.Unlock()
		return errors.New("input/output error")
	case left > 0:
		d.sick[off] = left - 1
	}
	d.mu.Unlock()
	return d.memTarget.Zero(off, n)
}

// halfEmpty is a source of 17 MiB and a bit with data here and there.
func halfEmpty(seed int64) *memSource {
	s := &memSource{data: make([]byte, 17<<20+4096)}
	rng := rand.New(rand.NewSource(seed))
	for i := 0; i < 30; i++ {
		b := make([]byte, 1+rng.Intn(300<<10))
		rng.Read(b)
		off := rng.Int63n(int64(len(s.data) - len(b)))
		s.write(off, b)
	}
	return s
}

func blankOver(t *testing.T, r *Receiver) {
	t.Helper()
	end := time.Now().Add(time.Minute)
	for left := r.Status().Blank; left != nil; left = r.Status().Blank {
		if time.Now().After(end) {
			t.Fatalf("the new disks are not read through: %+v", *left)
		}
		time.Sleep(time.Millisecond)
	}
}

const newBS = 128 << 10 // not the length of a look

// emptyAt: the first block of the source that is empty, with the two after it.
func emptyAt(t *testing.T, s *memSource) int64 {
	for off := int64(0); off < int64(len(s.data))-3*newBS; off += newBS {
		if IsZero(s.data[off : off+3*newBS]) {
			return off
		}
	}
	t.Fatal("no empty place on the source")
	return 0
}

func onDisk(s *memSource) []SourceDisk { return []SourceDisk{s.open("disk0", 0, nil, "n")} }

// lateEnd is a source that gives what it holds from last on only when
// something else has happened.
type lateEnd struct {
	*memView
	last  int64
	until func() bool
}

func (v *lateEnd) ReadAt(p []byte, off int64) (int, error) {
	for end := time.Now().Add(20 * time.Second); off >= v.last && !v.until() && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	return v.memView.ReadAt(p, off)
}

// A copy onto the new, empty disks of a VM hcimig made waited until all of
// them were read: 2 hours for 1 TiB before the last block of the first disk
// was sent. It now begins at once; the disks are read meanwhile, and what
// was on them although they are new is gone in the end. Nor does it wait at
// its end for a read that has begun.
func TestTheFirstCopyDoesNotWaitForEmptyDisks(t *testing.T) {
	src := halfEmpty(1)
	empty, used := emptyAt(t, src), int64(0)
	for IsZero(src.data[used : used+newBS]) {
		used += newBS
	}
	d := newNewDisk(int64(len(src.data))+3<<20, empty+8192, used+8192, int64(len(src.data))-4096)
	d.hold = make(chan struct{})
	r := &Receiver{Disks: []TargetDisk{d}}
	r.NewDisks()
	reading := func() bool { return atomic.LoadInt64(&d.read) > 0 }
	last := int64(17<<20 - newBS) // the last block with data: one that was never written is not read
	for IsZero(src.data[last : last+newBS]) {
		last -= newBS
	}
	view := &lateEnd{src.open("disk0", 0, nil, "n"), last, reading}
	if _, err := memPass(t, r, []SourceDisk{view}, SendOptions{BlockSize: newBS, Workers: 4}); err != nil {
		t.Fatal(err)
	}
	if !reading() {
		t.Fatal("this test is about a copy that ends while a block of the new disk is being read")
	}
	if atomic.LoadInt32(&d.late) != 0 {
		t.Fatalf("the copy waited until the new, empty disk was read (%d bytes)", atomic.LoadInt64(&d.read))
	}
	b := r.Status().Blank
	if b == nil || b.Left <= 0 || b.Total != int64(len(src.data)) {
		t.Fatalf("nothing says that the new disk was not read yet: %+v", b)
	}
	close(d.hold)
	blankOver(t, r)
	if !bytes.Equal(d.snapshot()[:len(src.data)], src.data) {
		t.Fatal("the new disk differs from the source after it was read through")
	}
	memTableMatches(t, r, d.memTarget, int64(len(src.data)))
	res, err := memPass(t, r, onDisk(src), SendOptions{BlockSize: newBS, Rehash: true})
	if err != nil || res.Disks[0].SentBlocks+res.Disks[0].ZeroBlocks != 0 {
		t.Fatalf("a verify after it: %v, %+v", err, res.Disks[0])
	}
}

// A disk with data in every block, as an encrypted one: the copy itself writes the
// last blocks that were called empty. Nothing is left to read then, and that is told:
// on the lab a cutover waited for 11 MiB that nobody was going to read (2026-12-25).
func TestNewDisksThatTheCopyFillsAreThrough(t *testing.T) {
	src := &memSource{data: make([]byte, 17<<20)}
	rand.New(rand.NewSource(3)).Read(src.data)
	r := &Receiver{Disks: []TargetDisk{newNewDisk(int64(len(src.data)))}}
	r.NewDisks()
	told := func() bool { b := r.Status().Blank; return b != nil && b.Left > 0 }
	if _, err := memPass(t, r, []SourceDisk{&lateEnd{src.open("disk0", 0, nil, "n"), 17<<20 - newBS, told}}, SendOptions{BlockSize: newBS, Workers: 2}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2000 && r.Status().Blank != nil; i++ {
		time.Sleep(time.Millisecond)
	}
	if b := r.Status().Blank; b != nil {
		t.Fatalf("every block was written by the copy, and it still says %+v", *b)
	}
}

// A final copy that comes before the disks were read through reads the rest
// itself: the guest is adapted, and the new VM started, from disks that are
// what the source holds, or not at all.
func TestAFinalCopyReadsTheRestOfTheNewDisks(t *testing.T) {
	src := halfEmpty(2)
	empty := emptyAt(t, src)
	for _, c := range []struct {
		name  string
		sick  int
		first bool // the final copy is the first one
		fails bool
	}{{"junk", 0, false, false}, {"first copy", 0, true, false}, {"unreadable until written", 1, false, false}, {"unreadable", -1, false, true}} {
		t.Run(c.name, func(t *testing.T) {
			d := newNewDisk(int64(len(src.data)), empty+4096, empty+2*newBS)
			adapted := 0
			r := &Receiver{Disks: []TargetDisk{d}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
				adapted++
				if !bytes.Equal(d.snapshot(), src.data) {
					return "", errors.New("the disk is not what the source holds")
				}
				return "adapted", nil
			}}
			r.blank.on = true // as if the background reading had not come to it
			r.NewDisks()
			o := SendOptions{BlockSize: newBS, Workers: 4}
			if !c.first {
				if _, err := memPass(t, r, onDisk(src), o); err != nil {
					t.Fatal(err)
				}
			}
			d.mu.Lock()
			if c.sick != 0 {
				d.sick[empty] = c.sick
			}
			d.mu.Unlock()
			o.Final = true
			res, err := memPass(t, r, onDisk(src), o)
			if c.fails {
				if err == nil || !strings.Contains(err.Error(), "could not be read through") || !strings.Contains(err.Error(), "/dev/vda") || adapted != 0 {
					t.Fatalf("a final copy onto a disk that cannot be read: %v, adapted %d times", err, adapted)
				}
				return
			}
			if err != nil || !res.FinalizeOK || adapted != 1 {
				t.Fatalf("%v, adapted %d times: %+v", err, adapted, res)
			}
			if c.sick != 0 && atomic.LoadInt32(&d.sicks) == 0 {
				t.Fatal("the unreadable place was never met")
			}
			if r.Status().Blank != nil {
				t.Fatal("something is still to be read after the final copy")
			}
		})
	}
}

// The word that the disks are new holds for disks this program has not
// written to, and never against what is seen on them.
func TestDisksThatAreNotNewAreReadFirst(t *testing.T) {
	src := halfEmpty(3)
	size := int64(len(src.data))
	reads := func(d *newDisk, f func()) int64 {
		was := atomic.LoadInt64(&d.read)
		f()
		return atomic.LoadInt64(&d.read) - was
	}
	pass := func(r *Receiver, o SendOptions) {
		t.Helper()
		o.BlockSize, o.Workers = newBS, 4
		if _, err := memPass(t, r, onDisk(src), o); err != nil {
			t.Fatal(err)
		}
	}
	d := newNewDisk(size)
	r := &Receiver{Disks: []TargetDisk{d}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	if n := reads(d, func() { pass(r, SendOptions{}) }); n < size-newBS {
		t.Fatalf("nobody said that the disk is new: %d of %d bytes read", n, size)
	}
	r.NewDisks() // too late: a copy came first
	if n := reads(d, func() { pass(r, SendOptions{Final: true}); pass(r, SendOptions{}) }); n < size-newBS {
		t.Fatalf("a disk that was adapted: %d of %d bytes read", n, size)
	}

	d = newNewDisk(size)
	r = &Receiver{Disks: []TargetDisk{d}, Finalize: r.Finalize}
	r.NewDisks()
	if n := reads(d, func() { pass(r, SendOptions{Rehash: true}) }); n < size-newBS {
		t.Fatalf("a verify: %d of %d bytes read", n, size)
	}
	pass(r, SendOptions{Final: true})
	r.NewDisks()
	if n := reads(d, func() { pass(r, SendOptions{}) }); n < size-newBS {
		t.Fatalf("a disk that was adapted, called new again: %d of %d bytes read", n, size)
	}

	// Something is on it where hcimig looks.
	full := &memTarget{name: "/dev/vda", data: bytes.Repeat([]byte("old!"), int(size)/4)}
	r = &Receiver{Disks: []TargetDisk{full}}
	r.NewDisks()
	pass(r, SendOptions{})
	if r.Status().Blank != nil || !bytes.Equal(full.snapshot(), src.data) {
		t.Fatal("a disk that is not empty was called empty")
	}
}

// A place that can neither be read nor written holds the cutover, with the
// reason, and does not stop the other disks; when the storage is well again
// the reading comes to its end by itself.
func TestAnUnreadablePlaceOfANewDiskIsSaidAndTriedAgain(t *testing.T) {
	src := []*memSource{{data: make([]byte, 17<<20)}, {data: make([]byte, 17<<20)}}
	a, b := newNewDisk(17<<20), newNewDisk(17<<20, 5*newBS)
	b.name = "/dev/vdb"
	a.sick[7*newBS] = -1
	r := &Receiver{Disks: []TargetDisk{a, b}}
	r.blank.on = true // stepped by hand
	r.NewDisks()
	if _, err := memPass(t, r, []SourceDisk{src[0].open("disk0", 0, nil, "n"), src[1].open("disk1", 1, nil, "n")}, SendOptions{BlockSize: newBS}); err != nil {
		t.Fatal(err)
	}
	step := func(n int) {
		for ; n > 0; n-- {
			r.blank.notTil = time.Time{}
			r.blankStep()
		}
	}
	step(20)
	s := r.Status().Blank
	if s == nil || s.Left != newBS || !strings.Contains(s.Error, "/dev/vda at 917504") || !strings.Contains(s.Error, "input/output error") || s.Speed <= 0 {
		t.Fatalf("one block cannot be read: %+v", s)
	}
	if r.blank.retry <= blankRetry || r.blank.retry > blankRetryTo {
		t.Fatalf("tried again after %s", r.blank.retry)
	}
	if !IsZero(b.snapshot()) {
		t.Fatal("the other disk was not read through")
	}
	a.mu.Lock()
	a.sick = map[int64]int{}
	a.mu.Unlock()
	step(3)
	if s := r.Status().Blank; s != nil {
		t.Fatalf("the storage is well again: %+v", *s)
	}
	if _, over := r.blankStep(); !over || r.blank.on {
		t.Fatal("the background reading goes on with nothing to do")
	}
}

// A place of a new disk that takes its zeros and never holds them: it was
// written and read again without an end, the cutover waited for that, and
// nothing said for what.
func TestAPlaceOfANewDiskThatNeverHoldsItsZerosIsSaid(t *testing.T) {
	src := &memSource{data: make([]byte, 17<<20)}
	d := newNewDisk(17<<20, 5*newBS)
	d.sick[7*newBS] = 1 << 30 // every write to it ends well
	r := &Receiver{Disks: []TargetDisk{d}}
	r.blank.on = true // stepped by hand
	r.NewDisks()
	if _, err := memPass(t, r, onDisk(src), SendOptions{BlockSize: newBS}); err != nil {
		t.Fatal(err)
	}
	step := func(n int) {
		for ; n > 0; n-- {
			r.blank.notTil = time.Time{}
			r.blankStep()
		}
	}
	step(20)
	if s := r.Status().Blank; s == nil || s.Left != newBS || !strings.Contains(s.Error, "/dev/vda: 1 block(s) do not hold the zeros") || r.blank.retry <= blankRetry {
		t.Fatalf("%+v, tried again after %s", s, r.blank.retry)
	}
	d.mu.Lock()
	d.sick = map[int64]int{}
	d.mu.Unlock()
	step(3)
	if s := r.Status().Blank; s != nil {
		t.Fatalf("the storage is well again: %+v", *s)
	}
}

// Between two copies the reading asks the disk to take the zeros it wrote.
// A disk tells once that it did not take something: when that was what a
// broken-off copy wrote, the next copy must still learn of it.
func TestALostWriteOfABrokenCopyIsNotSwallowed(t *testing.T) {
	const bs = 64 << 10
	src := &memSource{data: make([]byte, 17<<20)}
	rand.New(rand.NewSource(5)).Read(src.data[:40*bs])
	d := newFlushTarget(len(src.data))
	r := &Receiver{Disks: []TargetDisk{d}}
	r.blank.on = true
	r.NewDisks()
	v := src.open("disk0", 0, nil, "f")
	v.failAt = 200 * bs // the link breaks after the data was written
	if _, err := memPass(t, r, []SourceDisk{v}, SendOptions{BlockSize: bs, Workers: 1}); err == nil {
		t.Fatal("the copy was to break")
	}
	d.mu.Lock()
	d.fail[9*bs], d.dirty[9*bs] = true, true
	copy(d.stable[250*bs:], "junk")
	delete(d.cache, 250*bs)
	d.mu.Unlock()
	r.tables[d.Name()].blankPassed()
	for i := 0; i < 20; i++ {
		r.blank.notTil = time.Time{}
		r.blankStep()
	}
	if r.Status().Blank != nil {
		t.Fatalf("%+v", *r.Status().Blank)
	}
	if bytes.Equal(d.stable[9*bs:10*bs], src.data[9*bs:10*bs]) || !IsZero(d.stable[250*bs:251*bs]) {
		t.Fatal("the test's disk was to lose a block of the copy, and the junk was to go")
	}
	if _, err := memPass(t, r, []SourceDisk{src.open("disk0", 0, nil, "f")}, SendOptions{BlockSize: bs}); err != nil {
		t.Fatal(err)
	}
	if n := d.differs(t, src.data, bs); n != 0 {
		t.Fatalf("%d block(s) of a copy that ended well are not on the disk", n)
	}
}

// The end of a final copy sends parts of blocks (settle.go). The rest of a
// block that was only called empty is not known to be: it gets its zeros. A
// sender of today has the new disks read before that (Msg.Rest); this one
// does not ask for it.
func TestAPartOfABlockThatNobodyRead(t *testing.T) {
	const block = 7
	d := newNewDisk(17<<20, block*newBS, block*newBS+20*busySlot)
	r := &Receiver{Disks: []TargetDisk{d}}
	r.blank.on = true // the background reading would find it first
	r.NewDisks()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
	say := func(m Msg, want string) {
		t.Helper()
		if err := snd.WriteJSON(m); err != nil {
			t.Fatal(err)
		}
		for {
			typ, p, err := snd.ReadFrame(func(n int) []byte { return make([]byte, n) })
			if err != nil {
				t.Fatal(err)
			}
			if typ != proto.FrameJSON {
				continue // the hashes
			}
			var a Msg
			if json.Unmarshal(p, &a); a.Op != want {
				t.Fatalf("%+v; want %s", a, want)
			}
			return
		}
	}
	size := d.Size()
	say(Msg{Op: "hello", Version: proto.Version, BlockSize: newBS, Final: true, Machine: &inventory.Machine{Hostname: "h", Disks: []inventory.Disk{{Name: "sda", Size: size}}}}, "hello_ok")
	say(Msg{Op: "disk_begin", Size: size}, "disk_ready")
	say(Msg{Op: "disk_end"}, "disk_ack")
	say(Msg{Op: "disk_begin", Size: size, Again: true}, "disk_ready")
	want := make([]byte, newBS)
	for _, off := range []int64{3 * busySlot, 9 * busySlot} {
		p := bytes.Repeat([]byte{byte(off / busySlot)}, busySlot)
		copy(want[off:], p)
		if err := snd.WriteData(&proto.DataHeader{Offset: uint64(block*newBS + off), RawLen: busySlot}, p); err != nil {
			t.Fatal(err)
		}
	}
	say(Msg{Op: "disk_end"}, "disk_ack")
	snd.Close()
	<-done
	if !bytes.Equal(d.snapshot()[block*newBS:(block+1)*newBS], want) {
		t.Fatal("around two parts of a block is something that the source does not have")
	}
}

// A final copy of a running machine comes to its moment at the end. What is
// left to read of the new disks is read before it: what the source writes
// after it does not reach the new VM.
func TestNewDisksAreReadBeforeTheMoment(t *testing.T) {
	m := newBusyMachine(17<<20, 16<<20)
	r := &Receiver{}
	for i, d := range m.disks {
		n := newNewDisk(int64(len(d.data)), 5*newBS)
		n.name = fmt.Sprintf("/dev/vd%c", 'a'+i)
		r.Disks = append(r.Disks, n)
	}
	r.blank.on = true // as if the background reading had not come to it
	r.NewDisks()
	left := int64(-1)
	m.stepErr = func(step int) error {
		if step == 1 {
			left = r.tableOf(r.Disks[0]).blankLeft() + r.tableOf(r.Disks[1]).blankLeft()
		}
		return nil
	}
	_, err := memPass(t, r, m.opened(), SendOptions{BlockSize: newBS, Workers: 2, Final: true, Settle: m})
	if err != nil || left != 0 {
		t.Fatalf("%v; %d blocks of the new disks were still to be read when the copy came to its moment", err, left)
	}
}

// Zeros for a block and a frame of the copy for the same one: the frame is
// written last, or the zeros not at all.
func TestTheCopyWinsOverTheZeros(t *testing.T) {
	d := newNewDisk(17<<20, 5*newBS, 6*newBS)
	r := &Receiver{Disks: []TargetDisk{d}}
	r.blank.on = true
	r.NewDisks()
	tab, err := r.tableFor(d, newBS, d.Size(), false, nil)
	if err != nil || tab.blankLeft() != 136 {
		t.Fatal(err, tab.blankLeft())
	}
	_, me := tab.beginWrite(6)
	if again, err := tab.blankLook(d, 6, make([]byte, newBS)); again || err != nil || IsZero(d.data[6*newBS:7*newBS]) {
		t.Fatalf("a block the copy is writing got zeros: %v %v", again, err)
	}
	tab.endWrite(6, me, false, proto.Hash{}, nil)

	d.zeroing, d.zeroGo = make(chan struct{}), make(chan struct{})
	over := make(chan struct{})
	go func() { defer close(over); tab.blankLook(d, 5, make([]byte, newBS)) }()
	<-d.zeroing
	prev, me := tab.beginWrite(5)
	close(d.zeroGo)
	<-over
	if prev == nil {
		t.Fatal("a frame does not wait for the zeros that are being written to its block")
	}
	select {
	case <-prev.done:
	default:
		t.Fatal("the zeros were written, and the frame still waits")
	}
	tab.endWrite(5, me, true, proto.Hash{1}, nil)
	if tab.blank.assumed.has(5) || tab.blank.assumed.has(6) || tab.blankLeft() != 134 || tab.hashes[5] != (proto.Hash{1}) || tab.known[6] {
		t.Fatal("the table does not say what the copy wrote")
	}
}

// Whatever breaks, and whenever: the guest is adapted from disks that hold
// what the source holds, although the new disks were not empty.
func TestNewDisksRandomJobs(t *testing.T) {
	for seed := *auditFirst; seed < *auditFirst+int64(*auditSeeds+1)/2; seed++ {
		seed := seed
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			t.Parallel()
			var rmu sync.Mutex
			rng := rand.New(rand.NewSource(seed))
			rint := func(n int64) int64 { rmu.Lock(); defer rmu.Unlock(); return rng.Int63n(n) }
			src := halfEmpty(seed)
			size := int64(len(src.data))
			bs := []int{128 << 10, 256 << 10}[seed%2]
			d := newNewDisk(size)
			for off := int64(0); off < size-4096; off += int64(bs) {
				if rint(3) == 0 {
					copy(d.data[off+rint(int64(bs)-4096):], bytes.Repeat([]byte("junk"), 1024))
				}
			}
			adapted := false
			r := &Receiver{Disks: []TargetDisk{d}, Workers: 1 + int(rint(4)), Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
				adapted = true
				if !bytes.Equal(d.snapshot(), src.data) {
					return "", errors.New("the disk is not what the source holds")
				}
				return "adapted", nil
			}}
			r.NewDisks()
			for pass := 0; ; pass++ {
				hook := func() {
					if rint(30) == 0 {
						src.write(rint(size-16), []byte("written now"))
					}
				}
				final := pass >= 4
				if final {
					hook = nil
				}
				v := src.open("disk0", 0, hook, "n")
				if rint(2) == 0 && pass < 7 {
					v.failAt = rint(size)
				}
				if rint(3) == 0 {
					atomic.StoreInt32(&d.failNext, 1)
				}
				res, err := memPass(t, r, []SourceDisk{v}, SendOptions{BlockSize: bs, Workers: 1 + int(rint(6)), Final: final, Compress: true})
				atomic.StoreInt32(&d.failNext, 0)
				if final && err == nil {
					if !res.FinalizeOK || !adapted {
						t.Fatalf("pass %d: %s", pass, res.FinalizeLog)
					}
					return
				}
				if adapted {
					t.Fatalf("pass %d: adapted, and the copy says %v", pass, err)
				}
				if pass > 20 {
					t.Fatalf("no final copy ended: %v", err)
				}
			}
		})
	}
}
