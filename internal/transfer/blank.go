package transfer

import (
	"errors"
	"fmt"
	"math/bits"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/trace"
)

// The first copy onto new disks.
//
// The receiver answers a copy with the hash of every block its disks hold,
// and the sender compares its own with them. For the first copy onto a new
// VM this meant that the whole of its empty disks was read, block by block in
// front of the copy: two hours for 1 TiB at 150 MB/s, and the reads slowed the
// writes.
//
// The manager says when it made the VM for this job and no copy was ever
// started onto it (NewDisks). The receiver then looks at places spread over
// such a disk. When all of them are empty it calls every block empty, and the
// copy begins at once. What it said without having read it is kept (assumed)
// and made true in the background: each of these blocks that no copy writes
// is read once. One that is not empty, or cannot be read, gets the zeros that
// the table says it holds, and is read again. So the table says what the disk
// holds, as it always does, and no other part of the engine has to know.
//
// Until that is over nobody may use the disks: a final copy ends only when
// every block was read (blankRest), and the manager starts none, and no test
// of the new VM, before (Status.Blank), so that no source stands still for it.
//
// The reading stays out of the way. While a copy runs, one block at a time is
// read, only behind the place the copy has reached and only while nothing is
// being written. Between copies the disks are read as for a hash answer, with
// pauses while the storage answers more slowly than it usually does.

// Blank (Status.Blank) says how much of the new disks is still to be read.
type Blank struct {
	Left  int64 `json:"left"`  // bytes called empty and not read yet
	Total int64 `json:"total"` // bytes of the disks this is about
	// Speed: bytes a second of the reading between copies; 0: not known.
	Speed int64 `json:"speed,omitempty"`
	// Error: a place that can neither be read nor written, so that this
	// does not come to an end by itself.
	Error string `json:"error,omitempty"`
}

const (
	blankPlaces  = 256      // places looked at before a disk is called empty
	blankPlace   = 64 << 10 // bytes at each
	blankBatch   = 64       // blocks read in one step between copies
	blankRounds  = 3        // a final copy: how often a block is read, at most
	blankBusy    = 5 * time.Millisecond
	blankNothing = 200 * time.Millisecond
	blankRetry   = 30 * time.Second // after an error; twice as long each time
	blankRetryTo = 10 * time.Minute
)

// blankCheck is what the receiver keeps for it.
type blankCheck struct {
	// fresh: disks known to be new for which no table was made yet; under
	// Receiver.mu. nil: nothing was said about them.
	fresh map[string]bool
	// mu is held for every step of the reading, and guards the rest.
	// Whoever begins another table for a disk, or lets something else than
	// a copy write to the disks, holds it while the old table goes: a step
	// goes only by the tables that are there.
	mu     sync.Mutex
	on     bool          // the background reading runs
	usual  time.Duration // how long one read takes, usually
	read   int64         // bytes read between copies lately ...
	took   time.Duration // ... and in what time
	err    string        // the last step's error ...
	errOf  *table        // ... the disk it was about
	retry  time.Duration // ... and the wait after it
	notTil time.Time     // no other step before this
	back   backCheck     // reading back what copies wrote (readback.go); under Receiver.session
}

// blankTable is what is kept for one disk. The first three are read and
// changed under table.mu, the others under blankCheck.mu.
type blankTable struct {
	assumed bitset // blocks called empty that nobody has read
	left    int64  // how many they are
	passed  int64  // the copy has decided the blocks before this one
	at      int64  // where the current round of reading is
	again   int64  // blocks of this round that have to be read again
	was     int64  // left when this round began (0: an error came before it)
	dirty   bool   // zeros were written that the disk has not taken for sure
	found   int64  // blocks that were not empty
	said    bool   // that the disk is through
	tl      *trace.Logger
	began   time.Time
}

// NewDisks is the manager's word that it made this machine for the job it
// serves and that no copy was ever started onto it: nothing was ever written
// to its disks. It counts as long as this program has not written to them.
func (r *Receiver) NewDisks() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tables != nil || r.blank.fresh != nil {
		return // said before, or a copy came first
	}
	r.blank.fresh = map[string]bool{}
	for _, d := range r.Disks {
		r.blank.fresh[d.Name()] = true
	}
}

// dropTables forgets what the disks hold: something else than a copy writes
// to them next. No step of the reading is under way when it returns, and
// none finds a table to go by. The session's lock is held.
func (r *Receiver) dropTables() {
	r.blank.mu.Lock()
	defer r.blank.mu.Unlock()
	r.mu.Lock()
	r.tables = nil
	r.blank.fresh = map[string]bool{}
	r.status.Blank = nil
	r.mu.Unlock()
}

// looksEmpty reads the ends of a new disk and places spread over it.
func looksEmpty(dev TargetDisk, size int64, workers int) bool {
	if HoldsData(dev, size) {
		return false
	}
	step := size / blankPlaces &^ 4095
	if step < blankPlace {
		return false // small: it is read as a whole in no time
	}
	var wg sync.WaitGroup
	var next, bad int32
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := AlignedBuf(blankPlace)
			for atomic.LoadInt32(&bad) == 0 {
				i := atomic.AddInt32(&next, 1) - 1
				if i >= blankPlaces {
					return
				}
				off := int64(i)*step + rand.Int63n(step-blankPlace+4096)&^4095
				if n, _ := dev.ReadAt(buf, off); n < len(buf) || !IsZero(buf) {
					atomic.StoreInt32(&bad, 1)
				}
			}
		}()
	}
	wg.Wait()
	return bad == 0
}

// callEmpty makes a new table say that every block is empty. The table is
// not in use yet.
func (t *table) callEmpty(tl *trace.Logger) {
	zh := newZeroHashes(t.blockSize)
	n := int64(len(t.hashes))
	k := &blankTable{assumed: make(bitset, (n+63)/64), left: n, tl: tl, began: time.Now()}
	for b := range t.hashes {
		t.hashes[b], t.known[b] = zh.full, true
		k.assumed.set(int64(b))
	}
	t.hashes[n-1] = zh.of(int(t.size - (n-1)*int64(t.blockSize)))
	t.blank = k
}

// blankWrote: a copy writes block b, so nothing is assumed about it any
// more. True: until now it was, so whoever writes only a part of it has to
// see to the rest. t.mu held.
func (t *table) blankWrote(b int64) bool {
	k := t.blank
	if k == nil || k.left == 0 {
		return false
	}
	if b > k.passed {
		k.passed = b
	}
	if !k.assumed.clear(b) {
		return false
	}
	k.left--
	return true
}

// blankPassed: a copy of the whole disk ended well.
func (t *table) blankPassed() {
	t.mu.Lock()
	if t.blank != nil {
		t.blank.passed = int64(len(t.hashes))
	}
	t.mu.Unlock()
}

func (t *table) blankLeft() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.blank == nil {
		return 0
	}
	return t.blank.left
}

// blankNext gives up to most assumed blocks that come next in this round.
func (t *table) blankNext(most int) (blocks []int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := t.blank
	for k.at < k.passed && len(blocks) < most {
		w := k.assumed[k.at/64] >> uint(k.at%64)
		if w == 0 {
			k.at = (k.at/64 + 1) * 64
			continue
		}
		if k.at += int64(bits.TrailingZeros64(w)); k.at < k.passed {
			blocks = append(blocks, k.at)
			k.at++
		}
	}
	return blocks
}

// blankLook reads block b, which the table calls empty. When it is not, and
// no copy has written it meanwhile, it gets its zeros now and stays assumed:
// it counts when it is read as empty, not before. A frame of the copy for the
// same block waits for that write, as frames wait for each other's.
func (t *table) blankLook(dev TargetDisk, b int64, buf []byte) (again bool, err error) {
	off := b * int64(t.blockSize)
	if rest := t.size - off; rest < int64(len(buf)) {
		buf = buf[:rest]
	}
	n, rerr := dev.ReadAt(buf, off)
	empty := n == len(buf) && IsZero(buf)
	t.mu.Lock()
	k := t.blank
	if !k.assumed.has(b) {
		t.mu.Unlock()
		return false, nil // written by the copy
	}
	if empty {
		k.assumed.clear(b)
		k.left--
		t.mu.Unlock()
		return false, nil
	}
	me := &blockWrite{done: make(chan struct{})}
	if t.inflight == nil {
		t.inflight = map[int64]*blockWrite{}
	}
	t.inflight[b] = me // none of the copy's: it would have taken the block out
	t.mu.Unlock()
	err = dev.Zero(off, int64(len(buf)))
	t.mu.Lock()
	if t.inflight[b] == me {
		delete(t.inflight, b)
	}
	t.mu.Unlock()
	close(me.done)
	if err != nil {
		what := "it is not empty"
		if n < len(buf) {
			what = fmt.Sprintf("it cannot be read (%v)", rerr)
		}
		err = fmt.Errorf("%s at %d: %s, and zeros cannot be written to it: %w", dev.Name(), off, what, err)
	}
	return true, err
}

// blankRead looks at these blocks, this many at a time, and says how long
// one took. blankCheck.mu held.
func (t *table) blankRead(dev TargetDisk, blocks []int64, workers int) (each time.Duration, err error) {
	if workers > len(blocks) {
		workers = len(blocks)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	next, sum := 0, time.Duration(0)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := AlignedBuf(t.blockSize)
			mu.Lock()
			defer mu.Unlock()
			for next < len(blocks) {
				b := blocks[next]
				next++
				mu.Unlock()
				t0 := time.Now()
				again, lerr := t.blankLook(dev, b, buf)
				d := time.Since(t0)
				mu.Lock()
				sum += d
				if again {
					t.blank.again++
					if lerr == nil {
						t.blank.dirty = true
						t.blank.found++
					} else if err == nil {
						err = lerr
					}
				}
			}
		}()
	}
	wg.Wait()
	return sum / time.Duration(len(blocks)), err
}

// blankRound begins another round, for the blocks that have to be read
// again. The disk takes the zeros first and its cache is dropped, so that
// the next read says what the storage holds. The session's lock and
// blankCheck.mu are held: a disk tells once that it did not take something,
// and that may be about what a copy that broke off has written.
func (r *Receiver) blankRound(dev TargetDisk, t *table) error {
	if t.blank.dirty {
		err := dev.Sync()
		if err == nil {
			var fe *FlushError
			if _, derr := dropCache(dev); errors.As(derr, &fe) {
				err = derr
			}
		}
		if err != nil {
			r.flushFailed(dev, t)
			return fmt.Errorf("%s did not take what was written to it: %w", dev.Name(), err)
		}
	}
	t.blank.at, t.blank.again, t.blank.dirty = 0, 0, false
	return nil
}

// blankTables: the disks with blocks that nobody has read, in their order.
// blankCheck.mu held.
func (r *Receiver) blankTables() (devs []TargetDisk, tabs []*table) {
	for _, d := range r.Disks {
		t := r.tableOf(d)
		if t == nil || t.blank == nil {
			continue
		}
		if t.blankLeft() > 0 {
			devs, tabs = append(devs, d), append(tabs, t)
		} else if !t.blank.said {
			t.blankSay(d)
		}
	}
	return devs, tabs
}

// blankSay notes that a disk is through.
func (t *table) blankSay(dev TargetDisk) {
	k := t.blank
	k.said = true
	msg := fmt.Sprintf("%s: a new disk, called empty without reading it first; every block that was not written was read since", dev.Name())
	if k.found > 0 {
		msg += fmt.Sprintf(". %d of them were not empty: they got zeros and were read again", k.found)
	}
	k.tl.Event(trace.Info, "disk.hash", msg, trace.F{"disk_name": dev.Name(), "not_empty": k.found, "took_s": int64(time.Since(k.began).Seconds())})
}

// blankStatus tells the manager how much is left. blankCheck.mu held.
func (r *Receiver) blankStatus() {
	_, tabs := r.blankTables()
	var b *Blank
	for _, t := range tabs {
		if b == nil {
			b = &Blank{Error: r.blank.err}
			if ms := r.blank.took.Milliseconds(); ms > 0 {
				b.Speed = r.blank.read * 1000 / ms
			}
		}
		left := t.blankLeft() * int64(t.blockSize)
		if left > t.size {
			left = t.size
		}
		b.Left += left
		b.Total += t.size
	}
	r.mu.Lock()
	r.status.Blank = b // not through setStatus: no news about a copy (Updated)
	r.mu.Unlock()
}

// blankRun is the background reading. It ends when nothing is left to read.
func (r *Receiver) blankRun() {
	for {
		wait, over := r.blankStep()
		if over {
			return
		}
		time.Sleep(wait)
	}
}

// blankStep reads a little of what is left, when it may, and says how long
// to wait before the next step.
func (r *Receiver) blankStep() (wait time.Duration, over bool) {
	quiet := r.session.TryLock() // no copy runs, and none begins during this step
	if quiet {
		defer r.session.Unlock()
	} else if atomic.LoadInt32(&r.writing) > 0 {
		return blankBusy, false
	}
	k := &r.blank
	k.mu.Lock()
	defer k.mu.Unlock()
	devs, tabs := r.blankTables()
	if len(tabs) == 0 {
		k.on = false
		r.blankStatus() // the copy may have written the last of them
		return 0, true
	}
	if time.Now().Before(k.notTil) {
		return blankNothing, false
	}
	most, workers := 1, 1
	if quiet {
		most, workers = blankBatch, r.workers()
	}
	for i, t := range tabs {
		if blocks := t.blankNext(most); len(blocks) > 0 {
			return r.blankLooked(devs[i], t, blocks, workers, quiet), false
		}
	}
	if !quiet {
		return blankNothing, false // through with what the copy has passed so far
	}
	next := -1
	for i, t := range tabs {
		if t.blank.again > 0 && (next < 0 || tabs[next] == k.errOf) {
			next = i // the disk that failed last comes last
		}
	}
	if next < 0 {
		return blankNothing, false
	}
	t := tabs[next]
	left := t.blankLeft()
	err := r.blankRound(devs[next], t)
	if err == nil && t.blank.was == left {
		// A whole round, and not one block was read as empty.
		err = fmt.Errorf("%s: %d block(s) do not hold the zeros that were written to them", devs[next].Name(), left)
	}
	if err != nil {
		return r.blankFailed(t, err), false
	}
	t.blank.was = left
	return r.blankLooked(devs[next], t, t.blankNext(most), workers, quiet), false
}

// blankLooked reads these blocks and says how long to wait before the next
// step. blankCheck.mu held.
func (r *Receiver) blankLooked(dev TargetDisk, t *table, blocks []int64, workers int, quiet bool) (wait time.Duration) {
	if len(blocks) == 0 {
		return 0
	}
	k := &r.blank
	t0 := time.Now()
	each, err := t.blankRead(dev, blocks, workers)
	took := time.Since(t0)
	if quiet {
		wait = k.pause(each, took)
		k.speed(int64(len(blocks))*int64(t.blockSize), took+wait)
	}
	if err != nil {
		return r.blankFailed(t, err)
	}
	if t.blank.again == 0 && k.errOf == t {
		k.err, k.errOf, k.retry = "", nil, 0
	}
	r.blankStatus()
	return wait
}

// pause: how long the storage is left alone after a step whose reads took
// each on average: not at all while it answers as usual, and the longer the
// slower it answers, up to three times the step. What is usual follows
// slowly, so that a storage that is slow in itself is not taken for a busy
// one. blankCheck.mu held.
func (k *blankCheck) pause(each, step time.Duration) time.Duration {
	if k.usual == 0 || each < k.usual {
		k.usual = each
	}
	usual := k.usual
	k.usual += (each - k.usual) / 32
	if usual <= 0 || each <= 2*usual {
		return 0
	}
	if f := float64(each)/float64(usual) - 1; f < 3 {
		return time.Duration(float64(step) * f)
	}
	return 3 * step
}

// speed counts what was read between copies, the last minutes more than what
// was before. blankCheck.mu held.
func (k *blankCheck) speed(bytes int64, took time.Duration) {
	if k.read, k.took = k.read+bytes, k.took+took; k.took > 2*time.Minute {
		k.read, k.took = k.read/2, k.took/2
	}
}

// blankFailed: a step met a place that can neither be read nor written. It
// is tried again after a while; the manager holds the cutover meanwhile and
// says why. blankCheck.mu held.
func (r *Receiver) blankFailed(t *table, err error) (wait time.Duration) {
	k := &r.blank
	if k.retry *= 2; k.retry == 0 {
		k.retry = blankRetry
	} else if k.retry > blankRetryTo {
		k.retry = blankRetryTo
	}
	k.notTil = time.Now().Add(k.retry)
	t.blank.was = 0
	if k.errOf != t {
		t.blank.tl.Event(trace.Warn, "disk.hash", fmt.Sprintf("a new disk of this machine cannot be read through: %v. No cutover starts before it can: look at the storage the new VM is on. It is tried again by itself", err), nil)
	}
	k.err, k.errOf = err.Error(), t
	r.blankStatus()
	return blankNothing
}

// blankRest reads what is left of the disks of a final copy, all of it, at
// full speed: the guest is adapted next and the new VM started from them, or
// the copy comes to the moment that it shows (Msg.Rest). Called with the
// session's lock, when all of the copy is on the storage.
func (r *Receiver) blankRest(disks []TargetDisk, tl *trace.Logger) error {
	k := &r.blank
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, dev := range disks {
		t := r.tableOf(dev)
		if t == nil {
			continue
		}
		left := t.blankLeft()
		if left == 0 {
			continue
		}
		sp := tl.Step("disk.hash", trace.F{"disk_name": dev.Name(), "blocks": left, "new_disk": true})
		err := r.blankAll(dev, t)
		sp.End(err)
		if err != nil {
			return fmt.Errorf("the new VM's disk could not be read through where nothing was copied, so it is not known whether it holds what it must: %w. Look at the storage the new VM is on", err)
		}
	}
	return nil
}

func (r *Receiver) blankAll(dev TargetDisk, t *table) error {
	t.blankPassed()
	for round := 1; ; round++ {
		if err := r.blankRound(dev, t); err != nil {
			return err
		}
		for {
			blocks := t.blankNext(blankBatch)
			if len(blocks) == 0 {
				break
			}
			if _, err := t.blankRead(dev, blocks, r.workers()); err != nil {
				return err
			}
			n := int64(len(blocks)) * int64(t.blockSize)
			r.setStatus(func(s *Status) { s.Hashed += n }) // the copy is alive
		}
		if n := t.blankLeft(); n == 0 {
			return nil
		} else if round == blankRounds {
			return fmt.Errorf("%s: %d block(s) do not hold the zeros that were written to them", dev.Name(), n)
		}
	}
}
