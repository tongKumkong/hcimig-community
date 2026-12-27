package transfer

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// Audit (data path), property test. It models a job's life on one
// destination VM: passes over a source that is written to between passes
// and, for a live source, while it is read; a truthful record of what was
// written (changed-block tracking), a truthful list of unused areas, and a
// state token while the source is quiet (a powered-off VM); large writes and
// many small ones; lost
// connections in the middle of a pass with further attempts that remember
// what they read (Seen) or the copy given up, write errors on the destination, restarts of the
// destination's receiving program (empty table, no seal) between passes and
// between attempts, verify passes (Rehash), sampling, compare-everything
// copies (Audit), block sizes that change between passes, disks whose size
// is not a multiple of the block size, destinations larger than the source,
// and a final pass whose guest adaptation writes to the disks and sometimes
// fails (the cutover is then run again).
//
// What must hold: after every pass that ended well, every block the
// receiver's table calls known holds that hash on the destination; after
// every pass over a quiet source, the destination equals the source byte
// for byte; and when the guest adaptation starts, the destination equals
// the source.
//
// go test -run TestAuditPropertyRandomJobs -args -audit.seeds=500 runs more.
var (
	auditSeeds = flag.Int("audit.seeds", 12, "seeds of TestAuditPropertyRandomJobs")
	auditFirst = flag.Int64("audit.first", 1, "first seed of TestAuditPropertyRandomJobs")
)

// memSource is a source disk in memory with a write log.
type memSource struct {
	mu   sync.RWMutex
	data []byte
	gen  int64 // the current generation: a cut starts a new one
	log  []memWrite
	nw   int64 // writes so far (the state token of a quiet source)
}

type memWrite struct {
	gen      int64
	off, len int64
}

func (s *memSource) write(off int64, p []byte) {
	s.mu.Lock()
	copy(s.data[off:], p)
	s.log = append(s.log, memWrite{s.gen, off, int64(len(p))})
	s.nw++
	s.mu.Unlock()
}

// memView is the source as one pass opens it: a cut at open, like the
// Linux and Windows trackers and like a snapshot's change id.
type memView struct {
	src    *memSource
	name   string
	idx    int
	cut    int64
	state  string // "" while the source runs
	alloc  []Extent
	live   func() // called on reads of a live source: the guest writes
	failAt int64  // a read here fails like a lost link (-1: never)
	failed int32
	tag    string        // tells the tokens of different test sources apart
	slow   time.Duration // what a read takes
}

func (s *memSource) open(name string, idx int, live func(), tag string) *memView {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	v := &memView{src: s, name: name, idx: idx, cut: s.gen, live: live, failAt: -1, tag: tag}
	if live == nil {
		v.state = tag + "/" + strconv.FormatInt(s.nw, 10)
	}
	// The list of unused areas: every 64 KiB that was never written to
	// (a block of zeros that was written is "used").
	used := map[int64]bool{}
	for _, w := range s.log {
		for a := w.off &^ (64<<10 - 1); a < w.off+w.len; a += 64 << 10 {
			used[a] = true
		}
	}
	if live != nil {
		// Only a frozen source (a snapshot, a powered-off VM) lists unused
		// areas: the list names the state that is read.
		return v
	}
	for a := int64(0); a < int64(len(s.data)); a += 64 << 10 {
		if used[a] {
			v.alloc = append(v.alloc, Extent{a, 64 << 10})
		}
	}
	return v
}

func (v *memView) Info() inventory.Disk {
	return inventory.Disk{Index: v.idx, Name: v.name, Size: int64(len(v.src.data)), SectorSize: 512}
}
func (v *memView) ReadAt(p []byte, off int64) (int, error) {
	if v.failAt >= 0 && off <= v.failAt && v.failAt < off+int64(len(p)) && atomic.CompareAndSwapInt32(&v.failed, 0, 1) {
		return 0, errors.New("connection to the host lost")
	}
	if v.slow > 0 {
		time.Sleep(v.slow)
	}
	if v.live != nil {
		v.live()
	}
	v.src.mu.RLock()
	defer v.src.mu.RUnlock()
	n := copy(p, v.src.data[off:])
	if n < len(p) {
		return n, os.ErrClosed
	}
	return n, nil
}
func (v *memView) ReadErrorsFatal() bool { return true }
func (v *memView) ReadsLive() bool       { return v.live != nil }
func (v *memView) StateToken() string    { return v.state }
func (v *memView) ChangeToken() string   { return v.tag + "/" + strconv.FormatInt(v.cut, 10) }
func (v *memView) ChangedSince(token string) ([]Extent, error) {
	var from int64
	if _, err := fmt.Sscanf(token, v.tag+"/%d", &from); err != nil {
		return nil, errors.New("not my token")
	}
	v.src.mu.RLock()
	defer v.src.mu.RUnlock()
	var out []Extent
	for _, w := range v.src.log {
		if w.gen >= from && w.gen < v.cut {
			out = append(out, Extent{w.off, w.len})
		}
	}
	return out, nil
}
func (v *memView) Allocated() ([]Extent, bool) { return v.alloc, v.alloc != nil }

// memTarget is a destination disk in memory; a write can be made to fail, or
// to be the last one before the connection breaks.
type memTarget struct {
	mu       sync.RWMutex
	name     string
	data     []byte
	failNext int32 // the next WriteAt fails
	cutIn    int32 // the connection is cut at this write from now (0: at none)
	cut      func()
}

func (d *memTarget) wrote() {
	if atomic.LoadInt32(&d.cutIn) > 0 && atomic.AddInt32(&d.cutIn, -1) == 0 {
		d.cut()
	}
}

func (d *memTarget) Name() string { return d.name }
func (d *memTarget) Size() int64  { return int64(len(d.data)) }
func (d *memTarget) ReadAt(p []byte, off int64) (int, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return copy(p, d.data[off:]), nil
}
func (d *memTarget) WriteAt(p []byte, off int64) (int, error) {
	if atomic.CompareAndSwapInt32(&d.failNext, 1, 0) {
		return 0, errors.New("I/O error on the destination")
	}
	d.wrote()
	d.mu.Lock()
	defer d.mu.Unlock()
	return copy(d.data[off:], p), nil
}
func (d *memTarget) Zero(off, n int64) error {
	d.wrote()
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := off; i < off+n; i++ {
		d.data[i] = 0
	}
	return nil
}
func (d *memTarget) Sync() error { return nil }
func (d *memTarget) snapshot() []byte {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return append([]byte(nil), d.data...)
}

func memPass(t *testing.T, r *Receiver, disks []SourceDisk, o SendOptions) (*SendResult, error) {
	t.Helper()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	for _, d := range r.Disks {
		if x, ok := d.(*memTarget); ok {
			x.cut = func() { rcv.Close() }
		}
	}
	go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
	// One that stands still is cut off, so that this test fails and the others go on.
	var late atomic.Bool
	limit := time.AfterFunc(time.Minute, func() { late.Store(true); snd.Close(); rcv.Close() })
	res, err := Send(snd, &inventory.Machine{Hostname: "audit", OS: "test", Firmware: "bios"}, disks, o)
	snd.Close()
	<-done
	if limit.Stop(); late.Load() {
		t.Error("the copy did not end within a minute")
	}
	return res, err
}

// memTableMatches: what the table calls known is on the destination.
func memTableMatches(t *testing.T, r *Receiver, td *memTarget, srcSize int64) {
	t.Helper()
	r.mu.Lock()
	tab := r.tables[td.Name()]
	r.mu.Unlock()
	if tab == nil {
		return
	}
	data := td.snapshot()
	bs := int64(tab.blockSize)
	zh := newZeroHashes(int(bs))
	tab.mu.Lock()
	defer tab.mu.Unlock()
	for b := range tab.hashes {
		if !tab.known[b] {
			continue
		}
		off := int64(b) * bs
		end := off + bs
		if end > tab.size {
			end = tab.size
		}
		p := data[off:end]
		var h proto.Hash
		if IsZero(p) {
			h = zh.of(len(p))
		} else {
			h = proto.HashBlock(p)
		}
		if h != tab.hashes[b] {
			t.Fatalf("%s block %d: the table says %x, the destination holds %x", td.name, b, tab.hashes[b][:6], h[:6])
		}
	}
}

// portView is a disk that a platform hands out (SharedStorage). Whether it can be read
// right away changes from one question to the next.
type portView struct {
	*memView
	rint func(int64) int64
}

func (portView) SharedStorage() {}
func (portView) ComesAs(int)    {}
func (portView) Rests(bool)     {}
func (v portView) Ready(bool) (now, soon bool) {
	n := v.rint(6)
	return n > 2, n > 0 // at times the platform has none to give
}

// someDisks is a manager that changes its mind.
func someDisks(rint func(int64) int64) func() int {
	n := int32(1 + rint(sideMost))
	return func() int {
		if rint(20) == 0 {
			atomic.StoreInt32(&n, int32(1+rint(sideMost)))
		}
		return int(atomic.LoadInt32(&n))
	}
}

// hastySide has sideJudge judge by next to nothing: disks are begun, stand still, go on and
// change places all the time.
func hastySide(t *testing.T) {
	was, ahead, least, wait := sideEvery, aheadBytes, aheadBlocks, aheadTime
	aheadBytes, aheadBlocks, aheadTime = 0, 5, 200*time.Microsecond
	sideEvery = sideTimes{tick: 200 * time.Microsecond, begin: 200 * time.Millisecond, window: time.Millisecond, bytes: 1, hold: time.Millisecond, holdMost: 4 * time.Millisecond,
		test: time.Millisecond, testMost: 2 * time.Millisecond, other: time.Millisecond, even: time.Millisecond}
	t.Cleanup(func() { sideEvery, aheadBytes, aheadBlocks, aheadTime = was, ahead, least, wait })
}

func TestAuditPropertyRandomJobs(t *testing.T) {
	hastySide(t)
	for seed := *auditFirst; seed < *auditFirst+int64(*auditSeeds); seed++ {
		seed := seed
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) { auditJob(t, seed) })
	}
}

func auditJob(t *testing.T, seed int64) {
	rng := rand.New(rand.NewSource(seed))
	var trail []string
	t.Cleanup(func() {
		if t.Failed() {
			t.Log("what happened:\n" + strings.Join(trail, "\n"))
		}
	})
	var rmu sync.Mutex // rng is used from the readers' goroutines too
	rint := func(n int64) int64 { rmu.Lock(); defer rmu.Unlock(); return rng.Int63n(n) }

	nd := 1 + int(rint(5))
	var srcs []*memSource
	var tgts []*memTarget
	for i := 0; i < nd; i++ {
		size := (1+rint(6))<<20 + rint(64)*512 // not a multiple of the block size
		s := &memSource{data: make([]byte, size)}
		// Some data to start with, written (so it is "used").
		for k := 0; k < 20; k++ {
			off := rint(size - 4096)
			b := make([]byte, 1+rint(200<<10))
			rmu.Lock()
			rng.Read(b)
			rmu.Unlock()
			if off+int64(len(b)) > size {
				b = b[:size-off]
			}
			s.write(off, b)
		}
		srcs = append(srcs, s)
		extra := int64(0)
		if rint(2) == 0 {
			extra = rint(4) << 20
		}
		tg := &memTarget{name: fmt.Sprintf("/dev/vd%c", 'a'+i), data: make([]byte, size+extra)}
		// A reused destination: garbage everywhere.
		rmu.Lock()
		rng.Read(tg.data)
		rmu.Unlock()
		tgts = append(tgts, tg)
	}
	targets := func() []TargetDisk {
		var out []TargetDisk
		for _, x := range tgts {
			out = append(out, x)
		}
		return out
	}
	scribble := func(s *memSource) {
		size := int64(len(s.data))
		n, most := rint(5), int64(3*64<<10)
		if rint(2) == 0 {
			n, most = rint(60), 6000 // a database: small places all over the disk
		}
		for k := int64(0); k < n; k++ {
			off := rint(size - 1)
			ln := 1 + rint(most)
			if off+ln > size {
				ln = size - off
			}
			b := make([]byte, ln)
			switch rint(3) {
			case 0: // zeros written over data
			default:
				rmu.Lock()
				rng.Read(b)
				rmu.Unlock()
			}
			s.write(off, b)
		}
	}

	var finalize FinalizeFunc
	var adaptErr error
	var finCalls int
	finalize = func(m *inventory.Machine, ti []TargetInfo, opts map[string]string) (string, error) {
		finCalls++
		for i, x := range tgts {
			got := x.snapshot()
			srcs[i].mu.RLock()
			want := srcs[i].data
			eq := bytes.Equal(got[:len(want)], want)
			srcs[i].mu.RUnlock()
			if !eq {
				adaptErr = fmt.Errorf("disk %d differs from the source when the guest adaptation starts (adaptation %d)", i, finCalls)
			}
		}
		// The adaptation writes to the disks.
		for _, x := range tgts {
			x.WriteAt([]byte("adapted by the boot image "+strconv.Itoa(finCalls)), rint(x.Size()-64))
		}
		if rint(2) == 0 {
			return "partly adapted", errors.New("adaptation failed")
		}
		return "adapted", nil
	}
	newRecv := func() *Receiver {
		return &Receiver{Disks: targets(), Finalize: finalize, Workers: 1 + int(rint(4)), older: rint(4) == 0, whole: rint(5) == 0}
	}
	r := newRecv()
	var memo *PassMemo
	noMemo := false
	bs := 64 << 10
	kind := rint(5) // of the source; the disks of a final copy go side by side when it reads them itself

	for pass := 0; pass < 10; pass++ {
		final := pass >= 8
		live := !final && rint(2) == 0
		for _, s := range srcs {
			if !final || pass == 8 {
				scribble(s)
			}
		}
		if rint(4) == 0 {
			r = newRecv() // the destination VM restarted between passes
		}
		if rint(5) == 0 && !final {
			bs = []int{64 << 10, 128 << 10}[rint(2)]
		}
		var disks []SourceDisk
		var views []*memView
		slow := time.Duration(rint(3)*150) * time.Microsecond // long enough for some trials
		tag := fmt.Sprintf("s%d", seed)
		for i, s := range srcs {
			var hook func()
			if live {
				s := s
				hook = func() {
					if rint(40) == 0 {
						off := rint(int64(len(s.data)) - 16)
						s.write(off, []byte(fmt.Sprintf("live %d %d", pass, off)))
					}
				}
			}
			v := s.open(fmt.Sprintf("disk%d", i), i, hook, tag)
			if v.slow = slow; rint(4) == 0 {
				v.slow *= 3
			}
			views = append(views, v)
			switch kind {
			case 0, 1:
				disks = append(disks, ownView{v})
			case 2, 3:
				disks = append(disks, portView{v, rint})
			default:
				disks = append(disks, v)
			}
		}
		o := SendOptions{BlockSize: bs, Workers: int(rint(7)), Compress: rint(2) == 0, Final: final, Seen: NewSeen(),
			Rehash: rint(8) == 0, Sample: int(rint(3)) * 5, Audit: rint(6) == 0, FixedCompression: true, older: rint(6) == 0}
		if !noMemo {
			o.Last = memo
		}
		o.Yield = live && rint(3) == 0
		if rint(2) == 0 {
			o.DisksAtOnce = someDisks(rint)
		}
		if rint(3) == 0 {
			o.AuditAlloc = true
		}
		var res *SendResult
		var err error
		gaveUp := false
		for attempt := 0; attempt < 6; attempt++ {
			if attempt < 3 {
				switch rint(5) {
				case 0: // the link breaks at a random place of a random disk
					v := views[rint(int64(len(views)))]
					v.failAt = rint(int64(len(v.src.data)))
					atomic.StoreInt32(&v.failed, 0)
				case 1: // one write on the destination fails
					atomic.StoreInt32(&tgts[rint(int64(len(tgts)))].failNext, 1)
				case 3: // the link breaks while the destination writes
					atomic.StoreInt32(&tgts[rint(int64(len(tgts)))].cutIn, 1+int32(rint(40)))
				case 2: // the destination VM restarted in the middle of the pass
					if attempt > 0 {
						r = newRecv()
					}
				}
			}
			if attempt > 0 && final {
				o.ResumeFinal = true
			}
			trail = append(trail, fmt.Sprintf("pass %d attempt %d: older source=%v live=%v bs=%d rehash=%v audit=%v auditAlloc=%v sample=%d last=%v", pass, attempt, o.older, live, o.BlockSize, o.Rehash, o.Audit, o.AuditAlloc, o.Sample, o.Last != nil))
			res, err = memPass(t, r, disks, o)
			if err == nil {
				break
			}
			trail = append(trail, fmt.Sprintf("  failed: %v", err))
			for _, x := range tgts {
				atomic.StoreInt32(&x.cutIn, 0)
			}
			if IsAllocWrong(err) {
				o.AuditAlloc = true // as the agent does
			}
			for _, x := range tgts {
				atomic.StoreInt32(&x.failNext, 0)
			}
			if pass < 9 && rint(3) == 0 {
				gaveUp = true
				break
			}
		}
		if gaveUp {
			// The copy (or the cutover) is given up; the next one goes by
			// the memo of the last good copy, as the manager keeps it.
			trail = append(trail, "  given up")
			continue
		}
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		if res.ReportWrong {
			// A live source written during the pass (after its cut) can make
			// a check block differ: called wrong, and everything compared.
			if !live {
				t.Fatalf("pass %d: a truthful record of a quiet source was called wrong (%+v)", pass, res.Disks)
			}
			noMemo = true // as the manager does (Job.NoMemo)
		}
		memo = res.Memo
		for i, x := range tgts {
			memTableMatches(t, r, x, int64(len(srcs[i].data)))
		}
		if adaptErr != nil {
			t.Fatalf("pass %d: %v", pass, adaptErr)
		}
		if final {
			if res.FinalizeOK {
				return
			}
			continue // the adaptation failed: the cutover is run again
		}
		if !live {
			for i, x := range tgts {
				got := x.snapshot()
				want := srcs[i].data
				if !bytes.Equal(got[:len(want)], want) {
					for b := int64(0); b*int64(bs) < int64(len(want)); b++ {
						e := (b + 1) * int64(bs)
						if e > int64(len(want)) {
							e = int64(len(want))
						}
						if !bytes.Equal(got[b*int64(bs):e], want[b*int64(bs):e]) {
							t.Fatalf("pass %d (quiet source, opts %+v): disk %d block %d differs from the source; stats %+v", pass, o, i, b, res.Disks[i])
						}
					}
				}
			}
		}
	}
}
