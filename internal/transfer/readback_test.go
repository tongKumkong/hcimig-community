package transfer

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// The new VM's storage took a write and does not hold it.

// lossy is a target disk that counts what is read from its storage; one
// read of a block can be made to go wrong.
type lossy struct {
	*flushTarget
	reads int64
	slip  int64          // offset + 1 of a block whose next read goes wrong
	sick  map[int64]bool // offsets of blocks that cannot be read until they were written
	worn  bool           // nor then
}

func (d *lossy) ReadAt(p []byte, off int64) (int, error) {
	d.mu.Lock()
	_, cached := d.cache[off]
	sick := d.sick[off]
	d.mu.Unlock()
	if !cached {
		atomic.AddInt64(&d.reads, 1)
		if sick {
			return 0, errMedium
		}
	}
	n, err := d.flushTarget.ReadAt(p, off)
	if atomic.CompareAndSwapInt64(&d.slip, off+1, 0) {
		p[9] ^= 1
		d.mu.Lock()
		d.cache[off][9] ^= 1 // and stays so in the cache
		d.mu.Unlock()
	}
	return n, err
}

func (d *lossy) WriteAt(p []byte, off int64) (int, error) {
	d.mu.Lock()
	if !d.worn {
		delete(d.sick, off)
	}
	d.mu.Unlock()
	return d.flushTarget.WriteAt(p, off)
}

// damage changes what the storage holds; the cache does not know.
func (d *lossy) damage(off int64) {
	d.mu.Lock()
	d.stable[off] ^= 1
	d.mu.Unlock()
}

// atRest is for a test that changes what the receiver works with between two
// copies: r.Disks, or how a stand-in for a disk behaves. The receiver reads then
// on its own account, what copies wrote (backRun) and what new disks hold
// (blankRun). Neither does while f runs.
func (r *Receiver) atRest(f func()) {
	r.session.Lock()
	defer r.session.Unlock()
	r.blank.mu.Lock()
	defer r.blank.mu.Unlock()
	f()
}

type lines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lines) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

const backBS = 64 << 10

type backWorld struct {
	t    *testing.T
	r    *Receiver
	src  *memSource
	tgt  *lossy
	n    int64
	memo *PassMemo
	said *lines
	// failAt: the source is lost at a read of this offset (0: never).
	failAt int64
	view   *badView // counts the blocks read of the source
	again  bool     // the next pass is another try of the last one
}

func newBackWorld(t *testing.T, blocks int64) *backWorld {
	w := &backWorld{t: t, n: blocks, said: &lines{}, src: &memSource{data: make([]byte, blocks*backBS)}, tgt: &lossy{flushTarget: newFlushTarget(int(blocks * backBS))}}
	data := bytes.Repeat([]byte("hcimig, block by"), int(blocks*backBS/16))
	for b := int64(0); b < blocks; b++ {
		copy(data[b*backBS:], fmt.Sprintf("block %d", b))
	}
	w.src.write(0, data)
	w.r = &Receiver{Disks: []TargetDisk{w.tgt}}
	return w
}

// pass runs a copy of the running source. The reading back is not started by
// itself after it: readBack does it.
func (w *backWorld) pass(change func(o *SendOptions)) (*SendResult, error) {
	w.t.Helper()
	w.r.session.Lock()
	w.r.blank.back.on = true
	w.r.session.Unlock()
	if !w.again {
		w.view = &badView{memView: w.src.open("sda", 0, func() {}, "d"), bad: &badPlaces{}}
	}
	atomic.StoreInt64(&w.view.full, 0)
	o := SendOptions{BlockSize: backBS, Workers: 3, FixedCompression: true, Last: w.memo}
	if change != nil {
		change(&o)
	}
	var from SourceDisk = w.view
	if w.failAt > 0 {
		w.view.failAt, from = w.failAt, w.view.memView // which takes a failed read for a lost source
	}
	snd, rcv, err := pair(w.t, "secret", "secret")
	if err != nil {
		w.t.Fatal(err)
	}
	done := make(chan struct{})
	tl := trace.New(trace.Options{Stderr: w.said})
	go func() { defer close(done); defer rcv.Close(); w.r.ServeLogged(rcv, tl) }()
	res, err := Send(snd, &inventory.Machine{Hostname: "h", OS: "test", Firmware: "bios"}, []SourceDisk{from}, o)
	snd.Close()
	<-done
	if err == nil && !o.Final {
		w.memo = res.Memo
	}
	return res, err
}

func (w *backWorld) must() *SendResult {
	w.t.Helper()
	res, err := w.pass(nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return res
}

// readBack does what runs between copies, without its pauses.
func (w *backWorld) readBack() {
	w.t.Helper()
	for i := int64(0); i < 2*w.n; i++ {
		if _, over := w.r.backStep(); over {
			return
		}
	}
	w.t.Fatal("reading back does not come to an end")
}

func (w *backWorld) same() bool {
	w.tgt.mu.Lock()
	defer w.tgt.mu.Unlock()
	return bytes.Equal(w.src.data, w.tgt.stable)
}

func (w *backWorld) unchecked(b int64) int64 {
	for hasBlock(checkBlocks(w.n), b) {
		b++
	}
	return b
}

func TestAWriteTheStorageLostIsSentAgain(t *testing.T) {
	w := newBackWorld(t, 400)
	w.must()
	if !w.same() {
		t.Fatal("the first copy")
	}
	at := w.unchecked(200)*backBS + 77
	w.tgt.damage(at)
	// Without reading it back nothing finds it.
	if w.must(); w.same() {
		t.Fatal("the next copy found it by itself: this test shows nothing")
	}
	w.readBack()
	if s := w.said.String(); strings.Count(s, "is not what a copy wrote there") != 1 || !strings.Contains(s, "1 block(s) in all") {
		t.Fatalf("said: %s", s)
	}
	res := w.must()
	if !w.same() || res.Disks[0].SentBlocks != 1 || res.ReportWrong || atomic.LoadInt64(&w.view.full) != unchangedCheck+1 {
		t.Fatalf("the same: %v, %d sent, record wrong: %v, %d blocks of the source read", w.same(), res.Disks[0].SentBlocks, res.ReportWrong, w.view.full)
	}
	// Found just before the cutover: the final copy sends it.
	w.readBack()
	w.src.write(at, []byte("new"))
	w.must()
	w.tgt.damage(at)
	w.readBack()
	if _, err := w.pass(func(o *SendOptions) { o.Final = true }); err != nil || !w.same() {
		t.Fatalf("the final copy: %v, the same: %v", err, w.same())
	}
}

// A block that the reading back found wrong goes over again although the
// source never wrote it: it differs because of the new VM. A copy that breaks
// off after it has sent it leaves no evidence against the source's record.
func TestAWriteTheStorageLostIsNoMissOfTheRecord(t *testing.T) {
	for _, again := range []bool{false, true} {
		w := newBackWorld(t, 400)
		w.must()
		w.tgt.damage(w.unchecked(200)*backBS + 77)
		w.readBack()
		for b := int64(300); b < 350; b++ {
			w.src.write(b*backBS+9, []byte("new"))
		}
		seen := NewSeen()
		w.failAt = 349 * backBS
		if _, err := w.pass(func(o *SendOptions) { o.Seen = seen }); err == nil {
			t.Fatal("the copy that was to break off ended well")
		}
		w.failAt, w.again = 0, again
		if !again {
			seen = NewSeen()
		}
		for i := 0; i < 2; i++ {
			res, err := w.pass(func(o *SendOptions) { o.Seen = seen })
			if err != nil || !w.same() {
				t.Fatalf("%v, the same: %v", err, w.same())
			}
			if open := res.Disks[0].CheckPending; res.ReportWrong || w.view.full > unchangedCheck+52 || len(open) > 0 {
				t.Errorf("another try %v, copy %d: record wrong: %v, %d blocks of %d read, to be decided by the next copy: %v", again, i+1, res.ReportWrong, w.view.full, w.n, open)
			}
			w.again, seen = false, NewSeen()
		}
	}
}

// A place of the new VM's disk that cannot be read any more, found by the
// reading back: the copies after it, and the cutover, all ended with the
// error of that read. A place like that is put right by writing it, so it
// counts as one that differs.
func TestAPlaceTheStorageCannotReadIsWrittenAgain(t *testing.T) {
	for _, final := range []bool{false, true} {
		w := newBackWorld(t, 400)
		w.must()
		at := w.unchecked(200) * backBS
		w.tgt.sick = map[int64]bool{at: true}
		w.readBack()
		res, err := w.pass(func(o *SendOptions) { o.Final = final })
		if err != nil {
			t.Fatalf("final %v: %v", final, err)
		}
		if !w.same() || len(w.tgt.sick) > 0 || res.Disks[0].SentBlocks != 1 || res.ReportWrong {
			t.Fatalf("final %v: the same: %v, still unreadable: %v, %d sent, record wrong: %v", final, w.same(), w.tgt.sick, res.Disks[0].SentBlocks, res.ReportWrong)
		}
		if s := w.said.String(); !strings.Contains(s, fmt.Sprintf("the block at offset %d cannot be read", at)) {
			t.Errorf("final %v, said: %s", final, s)
		}

		// One that stays unreadable though it was written: no new VM is
		// started from that disk.
		w = newBackWorld(t, 400)
		w.must()
		w.tgt.sick, w.tgt.worn = map[int64]bool{at: true}, true
		w.readBack()
		if _, err = w.pass(func(o *SendOptions) { o.Final = final }); final != (err != nil) || err != nil && !strings.Contains(err.Error(), "input/output error") {
			t.Fatalf("final %v, a place that stays unreadable: %v", final, err)
		}
	}

	// A verify that broke off before it wrote anything leaves blocks that the
	// new VM knows nothing of, and the last good copy as it was. The next copy
	// goes by that one and would not look at such a block: it does not end
	// well, and the one after it has the block compared. (An older new VM tells
	// every block; one of today is asked for those that are compared, and what
	// is said here of the others goes for a check block.)
	for _, older := range []bool{true, false} {
		w := newBackWorld(t, 400)
		w.r.older = older
		w.must()
		at := w.unchecked(200) * backBS
		if !older {
			at = checkBlocks(w.n)[100] * backBS
		}
		w.tgt.sick = map[int64]bool{at: true}
		tab := w.r.tableOf(w.tgt)
		tab.mu.Lock()
		tab.known[at/backBS] = false
		tab.mu.Unlock()
		if err := w.tgt.DropCache(); err != nil || w.r.currentSeal() == "" {
			t.Fatalf("%v, seal %q", err, w.r.currentSeal())
		}
		if _, err := w.pass(nil); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("read /dev/vda at %d: input/output error", at)) {
			t.Fatalf("older %v: a block that the copy goes by cannot be read: %v", older, err)
		}
		if w.must(); len(w.tgt.sick) > 0 || !w.same() {
			t.Fatalf("older %v: still unreadable: %v, the same: %v", older, w.tgt.sick, w.same())
		}
	}

	// A disk that does not answer at all is not put right by writing it.
	w := newBackWorld(t, 400)
	w.must()
	w.tgt.sick = map[int64]bool{}
	for b := int64(0); b < w.n; b++ {
		w.tgt.sick[b*backBS] = true
	}
	w.r = &Receiver{Disks: []TargetDisk{w.tgt}}
	if err := w.tgt.DropCache(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pass(nil); err == nil || !strings.Contains(err.Error(), "read /dev/vda at") || !strings.Contains(err.Error(), "input/output error") {
		t.Fatalf("a disk that cannot be read: %v", err)
	}
}

// Every block that was written is read once from the storage, no other, and
// nothing is said about it.
func TestWhatWasWrittenIsReadBackOnce(t *testing.T) {
	w := newBackWorld(t, 400)
	w.must()
	reads := func() int64 { return atomic.SwapInt64(&w.tgt.reads, 0) }
	reads()
	w.readBack()
	if n := reads(); n != w.n {
		t.Fatalf("%d blocks read back of %d", n, w.n)
	}
	w.readBack()
	w.must()
	w.readBack()
	if n := reads(); n != 0 {
		t.Fatalf("%d blocks read although nothing was written", n)
	}
	w.src.write(5*backBS, []byte("new"))
	w.must()
	w.readBack()
	if n := reads(); n != 1 {
		t.Fatalf("%d blocks read back after one was written", n)
	}
	if s := w.said.String(); strings.Contains(s, "not what") || strings.Contains(s, "read back") {
		t.Fatalf("said: %s", s)
	}
	if w.r.currentSeal() == "" {
		t.Fatal("the seal is gone")
	}
}

// One read that goes wrong is no lost write.
func TestAReadThatGoesWrongOnceIsNoLostWrite(t *testing.T) {
	w := newBackWorld(t, 400)
	w.must()
	atomic.StoreInt64(&w.tgt.slip, 123*backBS+1)
	w.readBack()
	if atomic.LoadInt64(&w.tgt.slip) != 0 {
		t.Fatal("the read did not go wrong")
	}
	if s := w.said.String(); w.r.currentSeal() == "" || strings.Contains(s, "not what") {
		t.Fatalf("seal %q, said: %s", w.r.currentSeal(), s)
	}
}

// Nothing is read while a copy runs or while new disks are being read, and
// not where a read would only show the cache.
func TestReadingBackStaysOutOfTheWay(t *testing.T) {
	w := newBackWorld(t, 300)
	w.must()
	atomic.StoreInt64(&w.tgt.reads, 0)
	w.r.session.Lock()
	wait, over := w.r.backStep()
	w.r.session.Unlock()
	if wait != backWait || over || atomic.LoadInt64(&w.tgt.reads) != 0 {
		t.Fatalf("during a copy: wait %s, over %v, %d read", wait, over, w.tgt.reads)
	}
	t.Run("pauses", func(t *testing.T) {
		if wait, over := w.r.backStep(); over || wait <= 0 || atomic.LoadInt64(&w.tgt.reads) != backBatch {
			t.Fatalf("wait %s, over %v, %d read", wait, over, w.tgt.reads)
		}
	})
	src := &memSource{data: make([]byte, 300*backBS)}
	src.write(0, bytes.Repeat([]byte("x"), 300*backBS))
	tgt := &memTarget{name: "/dev/vda", data: make([]byte, 300*backBS)} // its cache cannot be dropped
	r := &Receiver{Disks: []TargetDisk{tgt}}
	if _, err := memPass(t, r, []SourceDisk{src.open("sda", 0, func() {}, "d")}, SendOptions{BlockSize: backBS, Workers: 2}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		if _, over := r.backStep(); over {
			break
		} else if time.Now().After(end) {
			t.Fatal("a disk that cannot be read back is tried for ever")
		}
	}
}

// A copy broke off and the disk did not take what it had written. The disk
// tells that once, to whoever syncs next: when that is the reading back, the
// blocks must not count as copied.
func TestReadingBackDoesNotSwallowAFailedSync(t *testing.T) {
	w := newBackWorld(t, 400)
	w.must() // nothing of it is read back yet
	const first, many = 100, 60
	for b := int64(first); b < first+many; b++ {
		w.src.write(b*backBS, bytes.Repeat([]byte{byte(b), 'n', 'e', 'w'}, backBS/4))
	}
	w.tgt.mu.Lock()
	for b := int64(first); b < first+many; b++ {
		w.tgt.fail[b*backBS] = true
	}
	w.tgt.mu.Unlock()
	w.failAt = (first + many - 1) * backBS
	if _, err := w.pass(nil); err == nil {
		t.Fatal("the copy that should break off ended well")
	}
	w.failAt = 0
	w.tgt.mu.Lock()
	dirty := len(w.tgt.dirty)
	w.tgt.mu.Unlock()
	if dirty == 0 {
		t.Fatal("nothing of the broken copy waits for a sync: this test shows nothing")
	}
	w.readBack()
	w.tgt.mu.Lock()
	w.tgt.fail = map[int64]bool{}
	w.tgt.mu.Unlock()
	if w.must(); !w.same() {
		t.Fatalf("%d block(s) that the disk did not take count as copied", w.tgt.differs(t, w.src.data, backBS))
	}
}

// A quarter of the time, and on a fast storage much less than that.
func TestReadingBackKeepsItsPace(t *testing.T) {
	for took, want := range map[time.Duration]time.Duration{
		100 * time.Millisecond: 300 * time.Millisecond,
		4 * time.Millisecond:   246 * time.Millisecond, // 8 MiB in a quarter of a second
	} {
		if got := backPause(8<<20, took); got != want {
			t.Errorf("8 MiB read in %s: a pause of %s, want %s", took, got, want)
		}
	}
}

// Random jobs: the source writes, copies break off, some compare everything,
// and the storage changes blocks it had taken. Read back and copied once
// more, the new VM is what the source is.
func TestReadBackRandomJobs(t *testing.T) {
	for seed := int64(1); seed <= int64(*unreadSeeds); seed++ {
		rnd := rand.New(rand.NewSource(seed))
		w := newBackWorld(t, 260+rnd.Int63n(20))
		var did []string
		for step := 0; step < 6; step++ {
			for k := rnd.Intn(4); k > 0; k-- {
				off := rnd.Int63n(w.n*backBS - 9000)
				if rnd.Intn(3) > 0 {
					p := make([]byte, 1+rnd.Intn(9000))
					rnd.Read(p)
					w.src.write(off, p)
					did = append(did, fmt.Sprintf("write %d", off/backBS))
				} else if w.memo != nil {
					w.tgt.damage(off)
					did = append(did, fmt.Sprintf("damage %d", off/backBS))
				}
			}
			if rnd.Intn(4) == 0 {
				// One of the next copy's syncs fails for a block.
				w.tgt.mu.Lock()
				w.tgt.fail[rnd.Int63n(w.n)*backBS] = true
				w.tgt.mu.Unlock()
			}
			back := rnd.Intn(3) > 0
			if back {
				w.readBack()
			}
			audit := rnd.Intn(6) == 0
			if w.failAt = 0; rnd.Intn(4) == 0 {
				w.failAt = (1 + rnd.Int63n(w.n-1)) * backBS
			}
			_, err := w.pass(func(o *SendOptions) { o.Audit, o.Rehash = audit, audit })
			did = append(did, fmt.Sprintf("read back %v, copy (audit %v): %v", back, audit, err))
		}
		w.failAt = 0
		w.tgt.mu.Lock()
		w.tgt.fail = map[int64]bool{}
		w.tgt.mu.Unlock()
		// A block damaged before it was read back is found now; one that was
		// damaged after that is not, so everything is written once more: whole
		// blocks, and then a small place of each, of which only what was sent is
		// compared.
		for _, n := range []int64{backBS * 3 / 4, 3000} {
			at := rnd.Int63n(backBS - n)
			for b := int64(0); b < w.n; b++ {
				p := make([]byte, n)
				rnd.Read(p)
				w.src.write(b*backBS+at, p)
			}
			w.must()
			for k := 0; k < 2; k++ {
				off := rnd.Int63n(w.n) * backBS
				if n < backBS/2 {
					off += at + rnd.Int63n(n)
				} else {
					off += rnd.Int63n(backBS)
				}
				w.tgt.damage(off)
			}
			w.readBack()
			if w.must(); !w.same() {
				t.Fatalf("seed %d, %d bytes of each block written: the new VM is not what the source is: %q", seed, n, did)
			}
		}
	}
}
