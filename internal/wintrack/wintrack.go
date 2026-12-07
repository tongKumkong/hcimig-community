// Package wintrack records, on a running Windows, which areas of each disk
// are written between two copy passes, so that a later pass (above all the
// cutover's final pass) reads only those areas instead of the whole disk.
// It is the Windows counterpart of internal/track (Linux) behind the same
// interface, transfer.ChangeTracker.
//
// # Decision: the kernel's ETW disk I/O events
//
// Three ways were weighed:
//
//   - (a) The USN change journal and the files' extents. The journal names
//     files, not areas: it says "data of file X changed", not where. Turning
//     that into disk areas means asking each file's extents afterwards, which
//     misses what moved or was freed in between, and it sees nothing that is
//     not a file of an NTFS volume (other filesystems, raw partitions,
//     database devices, the metadata of NTFS itself). Too many holes for an
//     answer that must never be wrong.
//   - (c) Comparing VSS snapshots. Windows offers no supported way to ask a
//     shadow copy which blocks differ from the volume (the diff area's layout
//     is not documented), so the diff would mean reading both: exactly the
//     full read this package is meant to avoid.
//   - (b) An ETW session of the kernel's disk I/O events (EVENT_TRACE_FLAG_
//     DISK_IO). Every write that completes on a disk is one event with the
//     disk number, the byte offset on the disk and the size, whatever wrote
//     it (any filesystem, raw writers, paging). It ships with every Windows
//     since XP, needs no driver and no reboot, and the session counts the
//     events it lost. This is what VMware's changed-block tracking gives,
//     seen from inside the machine.
//
// Chosen: (b). On Windows 8 and later a private kernel session is used
// (EVENT_TRACE_SYSTEM_LOGGER_MODE), so other tools keep the "NT Kernel
// Logger"; on Windows 7 / 2008 R2 that one session is used when it is free.
//
// # What is believed
//
// As in internal/track, the answer is only believed while the tracker can
// show that it saw everything:
//   - a self-test at start: a file is written and flushed, its place on the
//     disk is asked from the filesystem, and the trace must show writes
//     covering exactly that place within a few seconds (selftest.go);
//   - no event lost: the session's lost counters, the "lost" events of a
//     real-time session, events this code could not read, and events that
//     came after the cut they belong to was closed;
//   - every cut drained: a marker write after the cut must come back through
//     the trace (twice, see CutDisks);
//   - where the disk keeps performance counters (IOCTL_DISK_PERFORMANCE),
//     the bytes it counts as written are never more than the trace saw;
//   - the same run of the agent: a token from another run (or from before a
//     restart of the machine, which always restarts the agent) is refused.
//
// When any of that fails, the generations concerned answer with an error
// ("not known") and the copy engine compares the whole disk, as without
// tracking. A wrong answer is the one thing it must never give.
//
// The event layouts are from Microsoft's documentation and have not yet been
// seen from a real session (see event.go); the self-test is what checks them
// on each machine.
package wintrack

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/transfer"
)

// Config says how the tracker behaves. Zero values mean the defaults.
type Config struct {
	// DrainTimeout bounds the wait, at a cut, for the marker write to come
	// back through the trace. 0 = 5 s.
	DrainTimeout time.Duration
	// SelfTestTimeout bounds the wait for the test write at start. 0 = 5 s.
	SelfTestTimeout time.Duration
	// Settle is the pause between registering a disk and reading the
	// baseline of its counters (see Add). 0 = 100 ms.
	Settle time.Duration
	// MaxPages bounds the memory of one generation of one disk, in pages of
	// 512 bytes (256 MiB of disk each). A generation that would need more is
	// dropped and answers "compare everything". 0 = 16384 (8 MiB, 4 TiB
	// written).
	MaxPages int
	Logf     func(format string, args ...interface{})
}

func (c Config) withDefaults() Config {
	if c.DrainTimeout <= 0 {
		c.DrainTimeout = 5 * time.Second
	}
	if c.SelfTestTimeout <= 0 {
		c.SelfTestTimeout = 5 * time.Second
	}
	if c.Settle <= 0 {
		c.Settle = 100 * time.Millisecond
	}
	if c.MaxPages <= 0 {
		c.MaxPages = 16384
	}
	return c
}

// keepCuts is the number of generations kept per disk. A pass makes two
// cuts (see CutDisks) and asks with the first cut of the pass before it.
const keepCuts = 12

// session is the ETW session as the tracker uses it. The real one is in
// etw_windows.go; the tests use a stand-in.
type session interface {
	now() int64   // the clock of the events (QueryPerformanceCounter)
	slack() int64 // ticks of doubt around a cut
	// probeAreas says where on its disk the probe file's first bytes are
	// (all of the file, or only the marker at its start). probeWrite then
	// writes them through to the disk.
	probeAreas(whole bool) ([]Area, error)
	probeWrite(whole bool) error
	flush() error                        // hand the session's buffers to the reader now
	lost() (uint64, error)               // events and buffers the session lost so far
	written(disk uint32) (uint64, error) // bytes the disk counts as written; error = no counters
	close() error
	describe() string
}

// gen is a generation: what was written to a disk between two cuts.
type gen struct {
	own       *bitmap
	pages     int
	lostStart uint64
	cut       uint64 // the number of the cut that ended it
	bad       string // why it cannot be trusted; "" = trusted
}

type disk struct {
	num         uint32
	size        int64
	cur         *gen
	pending     *gen  // during a cut: the generation that follows
	pendingFrom int64 // the time of that cut
	lastCut     int64 // the time of the last closed cut
	hasCut      bool
	hist        []*gen
	cuts        uint64
	traced      uint64 // bytes of write events since Add
	base        uint64 // the disk's own count of bytes written at Add
	counted     bool   // the disk has counters to check the trace against
	broken      string // why this disk is no longer tracked; "" = fine
}

// Tracker follows the writes to the disks added to it, from Start until
// Close. It is safe for concurrent use.
type Tracker struct {
	cfg  Config
	s    session
	sess string

	cutMu sync.Mutex // one cut at a time

	mu     sync.Mutex
	cond   *sync.Cond
	disks  map[uint32]*disk
	probes map[*probe]bool
	bad    uint64 // lost-event records, records not understood, late events
	// What the session handed over, of any kind: said when the self-test
	// fails, so the line tells a silent session from unread events.
	recs, diskRecs atomic.Uint64
	readerErr      error
	closing        bool
	badLogged      bool
	lateLogged     bool
	lostLogged     bool
	// cutCounted: a cut has read the lost count (CutDisks). Until then a
	// lost-event record can only reach generations that end at a disk's
	// first cut, which no pass asks for (see Record). earlyLostLogged: the
	// calm line for such a record was said.
	cutCounted      bool
	earlyLostLogged bool

	// logq carries the tracker's messages to Config.Logf. They are said
	// with t.mu held, by the session's reader among others, and a logger
	// that waits (on a lock its caller holds, on a disk) must not stop the
	// tracker: on a real Windows the start waited for ever that way
	// (lab, 2026-12-03).
	logq chan string
}

// privatePossible: a private kernel session exists from Windows 8 / Server
// 2012 (6.2) on. A version that could not be asked (0.0) is treated as new:
// the start's own answer decides then, as before.
func privatePossible(major, minor uint32) bool {
	return major == 0 || major > 6 || (major == 6 && minor >= 2)
}

// begin runs the self-test on a session that already feeds t, and closes
// the session if it fails.
func (t *Tracker) begin(s session) error {
	t.mu.Lock()
	t.s = s
	t.mu.Unlock()
	if err := t.selfTest(); err != nil {
		t.Close()
		return err
	}
	return nil
}

func newTracker(cfg Config) *Tracker {
	var b [8]byte
	rand.Read(b[:])
	t := &Tracker{cfg: cfg.withDefaults(), sess: hex.EncodeToString(b[:]), disks: map[uint32]*disk{}, probes: map[*probe]bool{}}
	t.cond = sync.NewCond(&t.mu)
	if t.cfg.Logf != nil {
		t.logq = make(chan string, logQueueLen)
		go func() {
			for m := range t.logq {
				t.cfg.Logf("%s", m)
			}
		}()
	}
	return t
}

// logQueueLen: messages waiting for the logger. The tracker says each kind
// of thing once, so this is never near full; when it is, a message is left
// out rather than waited for.
const logQueueLen = 64

// logf hands a message to the logger and never waits for it.
func (t *Tracker) logf(format string, args ...interface{}) {
	if t.logq == nil {
		return
	}
	select {
	case t.logq <- fmt.Sprintf(format, args...):
	default:
	}
}

// ---------------------------------------------------------------------------
// The reader's side

// Record takes one event of the session (called by the session's reader).
func (t *Tracker) Record(r Record) {
	t.recs.Add(1)
	if r.Provider == DiskIoGUID {
		t.diskRecs.Add(1)
	}
	ev, kind := decode(r)
	if kind == recOther {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch kind {
	case recLost:
		t.bad++
		if !t.cutCounted {
			// No cut has read the lost count yet, so this record is in the
			// count every cut reads from now on, starting with the first
			// cut's lpre, where the second generation of every disk starts.
			// It can only make a disk's first generation untrusted (from
			// Add to the first cut), and that generation is never asked
			// for: a token names a first cut of a pass and Since uses only
			// the generations after it. Nothing a pass relies on is
			// affected, so this is not an alarm. (The lab saw one in the
			// first second of the first pass, and pass 2 used the record.)
			if !t.earlyLostLogged {
				t.earlyLostLogged = true
				t.logf("write tracking: the trace session lost events before tracking began; nothing a later pass relies on is affected")
			}
			return
		}
		if t.closing {
			// The session is being ended (the agent stops or is removed):
			// what it drops while it closes belongs to no copy any more.
			// The lab had the alarm below in the record of every removal.
			return
		}
		if !t.lostLogged {
			t.lostLogged = true
			t.logf("write tracking: the trace session reports lost events; what was written meanwhile is not known")
		}
		return
	case recBad:
		t.bad++
		if !t.badLogged {
			t.badLogged = true
			t.logf("write tracking: a disk write event could not be read (version %d, %d bytes); the areas it names are treated as lost", r.Version, len(r.Data))
		}
		return
	}
	for p := range t.probes {
		p.see(ev)
	}
	if len(t.probes) > 0 {
		t.cond.Broadcast()
	}
	d := t.disks[ev.Disk]
	if d == nil {
		return
	}
	d.traced += ev.Length
	sl := t.s.slack()
	if d.hasCut && ev.Time <= d.lastCut+sl {
		// The event belongs to a generation that was already closed: the
		// drain did not wait long enough. That generation missed it, and
		// the lost count moves so that the open one is not trusted either.
		t.bad++
		if n := len(d.hist); n > 0 && d.hist[n-1].bad == "" {
			d.hist[n-1].bad = "a write event arrived after its cut was closed"
		}
		if !t.lateLogged {
			t.lateLogged = true
			t.logf("write tracking: PhysicalDrive%d: a write event arrived after its cut was closed; the next pass compares the whole disk", d.num)
		}
	}
	off, n := ev.Offset, ev.Length
	if d.pending != nil {
		if ev.Time > d.pendingFrom-sl {
			t.markGen(d, d.pending, off, n)
		}
		if ev.Time <= d.pendingFrom+sl {
			t.markGen(d, d.cur, off, n)
		}
		return
	}
	t.markGen(d, d.cur, off, n)
}

// markGen marks an area in a generation, within the memory bound (t.mu held).
func (t *Tracker) markGen(d *disk, g *gen, off, n uint64) {
	if g.own == nil {
		return // dropped: too much written
	}
	g.own.mark(off, n)
	if p := len(g.own.pages); p > g.pages {
		g.pages = p
		if p > t.cfg.MaxPages {
			g.own = nil
			g.bad = fmt.Sprintf("more than %s was written, beyond what is kept in memory", transfer.Human(int64(t.cfg.MaxPages)*pageBits*Granularity))
		}
	}
}

// Stopped tells the tracker that the session's reader ended. It answers
// whether that was not this program's doing: the session was ended by
// something else (another program may stop the one NT Kernel Logger of an
// old Windows and start its own), or reading it failed.
func (t *Tracker) Stopped(err error) (unasked bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.closing && t.readerErr == nil {
		if err == nil {
			err = errors.New("the session ended")
		}
		t.readerErr = fmt.Errorf("reading the disk trace stopped: %v", err)
		t.logf("write tracking: %v; written areas are no longer known, every disk is compared in full", t.readerErr)
		unasked = true
	}
	t.cond.Broadcast()
	return unasked
}

// Ended says why the tracker no longer records (nil: it records). A tracker
// that has ended is closed and replaced by a new one: nothing it said
// before is used, a token of it is not known to the new one.
func (t *Tracker) Ended() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.readerErr
}

// lostNow is a count that grows whenever events were lost. Only its changes
// matter.
func (t *Tracker) lostNow() (uint64, error) {
	n, err := t.s.lost()
	if err != nil {
		return 0, err
	}
	t.mu.Lock()
	n += t.bad
	t.mu.Unlock()
	return n, nil
}

// lostNowCut is lostNow for a cut. From the moment it has read t.bad, a
// lost-event record can reach a generation that a pass asks for (Record).
func (t *Tracker) lostNowCut() (uint64, error) {
	n, err := t.s.lost()
	t.mu.Lock()
	t.cutCounted = true
	n += t.bad
	t.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ---------------------------------------------------------------------------
// Probes: the self-test and the cut marker

// roundTrip writes the probe file (all of it or the marker) and waits until
// the trace shows writes covering it. It returns why not, or "".
func (t *Tracker) roundTrip(whole bool, timeout time.Duration) string {
	areas, err := t.s.probeAreas(whole)
	if err != nil {
		return "the place of the test file on the disk is not known: " + err.Error()
	}
	p := newProbe(areas, t.s.now())
	t.mu.Lock()
	t.probes[p] = true
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.probes, p)
		t.mu.Unlock()
	}()
	if err := t.s.probeWrite(whole); err != nil {
		return "the test file could not be written: " + err.Error()
	}
	deadline := time.Now().Add(timeout)
	for {
		if err := t.s.flush(); err != nil {
			return "the trace session could not be flushed: " + err.Error()
		}
		step := time.Now().Add(100 * time.Millisecond)
		if step.After(deadline) {
			step = deadline
		}
		wake := time.AfterFunc(time.Until(step), func() {
			t.mu.Lock()
			t.cond.Broadcast()
			t.mu.Unlock()
		})
		t.mu.Lock()
		for !p.done() && t.readerErr == nil && !t.closing && time.Now().Before(step) {
			t.cond.Wait()
		}
		ok, why := p.judge(timeout.String())
		rerr, closing := t.readerErr, t.closing
		t.mu.Unlock()
		wake.Stop()
		switch {
		case ok:
			return ""
		case rerr != nil:
			return rerr.Error()
		case closing:
			return "write tracking has stopped"
		case !time.Now().Before(deadline):
			return why
		}
	}
}

// selfTest checks, once at start, that the trace shows a write of this
// program where the filesystem says it went.
func (t *Tracker) selfTest() error {
	if why := t.roundTrip(true, t.cfg.SelfTestTimeout); why != "" {
		return fmt.Errorf("self-test failed: %s (%s; the session handed over %d event(s) in all, %d of them disk events)", why, t.s.describe(), t.recs.Load(), t.diskRecs.Load())
	}
	return nil
}

// ---------------------------------------------------------------------------
// Disks

// Add starts tracking a disk (the N of \\.\PhysicalDriveN) of the given
// size. Adding a disk again does nothing.
func (t *Tracker) Add(num uint32, size int64) error {
	if size <= 0 {
		return fmt.Errorf("PhysicalDrive%d: size unknown", num)
	}
	l0, err := t.lostNow()
	if err != nil {
		return fmt.Errorf("cannot read the trace session's lost counters: %v", err)
	}
	t.mu.Lock()
	if t.disks[num] != nil {
		t.mu.Unlock()
		return nil
	}
	d := &disk{num: num, size: size, cur: &gen{own: newBitmap(), lostStart: l0}}
	t.disks[num] = d
	t.mu.Unlock()
	// The baseline of the disk's counters is read a moment AFTER the disk
	// is registered, so that a write counted after the baseline had its
	// event after the registration.
	time.Sleep(t.cfg.Settle)
	w, err := t.s.written(num)
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		t.logf("write tracking: PhysicalDrive%d keeps no write counters (%v): the trace is checked by the self-test and the cut markers only", num, err)
		return nil
	}
	d.base, d.counted = w, true
	return nil
}

// Cut ends the current generation of a disk and starts a new one.
func (t *Tracker) Cut(num uint32) (string, error) {
	toks, errs := t.CutDisks([]uint32{num})
	return toks[0], errs[0]
}

// CutDisks cuts several disks at the same moment, T (one drain for all).
//
// A write that completed before T is in the generation that ends, a write
// that completed after it in the next one; the events carry the time of
// completion, and those within the session's slack of T go into both.
//
// The generation that ends is closed once the events up to T have been
// read: after T a marker write is made, the session is flushed, and the
// marker must come back through the trace; this is done twice, so that the
// buffers of every processor flushed in the first round are delivered
// before the second marker (doc: real-time buffers are delivered in the
// order they were flushed). An event of the closed generation that still
// comes later counts as lost (see Record). If a marker does not come back
// in time, the generation that ends is marked untrusted.
//
// A pass makes two cuts: one before it takes its snapshots (its token, for
// the next pass to ask from) and one after (so that its own answer covers
// every write up to its snapshots). See internal/source/local_windows.go.
func (t *Tracker) CutDisks(nums []uint32) ([]string, []error) {
	t.cutMu.Lock()
	defer t.cutMu.Unlock()
	toks := make([]string, len(nums))
	errs := make([]error, len(nums))
	lpre, lerrPre := t.lostNowCut()
	// The counters are read BEFORE the drain: every byte counted here was
	// written before T, so its event is read by the end of the drain.
	counts := make([]uint64, len(nums))
	countErrs := make([]error, len(nums))
	for i, n := range nums {
		counts[i], countErrs[i] = t.s.written(n)
	}
	T := t.s.now()
	ds := make([]*disk, len(nums))
	t.mu.Lock()
	for i, n := range nums {
		d := t.disks[n]
		switch {
		case t.readerErr != nil:
			errs[i] = t.readerErr
		case t.closing:
			errs[i] = errors.New("write tracking has stopped")
		case d == nil:
			errs[i] = fmt.Errorf("PhysicalDrive%d is not tracked", n)
		case d.broken != "":
			errs[i] = fmt.Errorf("PhysicalDrive%d: %s", n, d.broken)
		default:
			ds[i] = d
			d.pending = &gen{own: newBitmap(), lostStart: lpre}
			d.pendingFrom = T
		}
	}
	t.mu.Unlock()
	why := ""
	if lerrPre != nil {
		why = "the trace session's lost counters could not be read: " + lerrPre.Error()
	}
	// The markers must be written after T plus the slack, so that their
	// events are surely later than every event of the generation that ends.
	for t.s.now() <= T+t.s.slack() {
		time.Sleep(time.Millisecond)
	}
	for round := 0; round < 2 && why == ""; round++ {
		if w := t.roundTrip(false, t.cfg.DrainTimeout); w != "" {
			why = "the cut marker did not come back through the trace: " + w
		}
	}
	lpost, lerrPost := t.lostNow()

	t.mu.Lock()
	defer t.mu.Unlock()
	for i, d := range ds {
		if d == nil {
			continue
		}
		g := d.cur
		d.cur, d.pending = d.pending, nil
		d.lastCut, d.hasCut = T, true
		d.cuts++
		g.cut = d.cuts
		switch {
		case g.bad != "":
		case why != "":
			g.bad = why
		case lerrPost != nil:
			g.bad = "the trace session's lost counters could not be read: " + lerrPost.Error()
		case lpost != g.lostStart:
			g.bad = fmt.Sprintf("%d event(s) or buffer(s) of the trace were lost during it", lpost-g.lostStart)
		case t.readerErr != nil:
			g.bad = t.readerErr.Error()
		}
		if g.bad != "" && g.cut > 1 {
			// (The generation before a disk's first cut is never asked
			// for, see Since: no pass compares more because of it.)
			t.logf("write tracking: PhysicalDrive%d: what was written before this cut is not known (%s); the next pass compares the whole disk", d.num, g.bad)
		}
		if d.counted {
			if countErrs[i] != nil {
				d.broken = "its write counters cannot be read any more: " + countErrs[i].Error()
			} else {
				d.broken = crossCheck(d, counts[i])
			}
		}
		if d.broken != "" {
			t.logf("write tracking: PhysicalDrive%d is no longer tracked: %s", d.num, d.broken)
			errs[i] = fmt.Errorf("PhysicalDrive%d: %s", d.num, d.broken)
			continue
		}
		d.hist = append(d.hist, g)
		if len(d.hist) > keepCuts {
			d.hist = append([]*gen(nil), d.hist[len(d.hist)-keepCuts:]...)
		}
		toks[i] = t.token(d, g.cut)
	}
	return toks, errs
}

// crossCheck compares the trace with the disk's own count of bytes written
// since Add (t.mu held) and returns why the trace cannot be believed, or "".
// If the disk wrote more than the trace saw, the trace misses writes on this
// system, and nothing it says about this disk is believed again. A false
// alarm only stops tracking for the disk; it never gives a wrong answer.
func crossCheck(d *disk, now uint64) string {
	if now < d.base {
		return "its write counters went backwards"
	}
	if grew := now - d.base; d.traced < grew {
		return fmt.Sprintf("the disk counts %d bytes written since tracking began, the trace saw %d: the trace misses writes on this system", grew, d.traced)
	}
	return ""
}

const tokenPrefix = "windows-etw v1"

func (t *Tracker) token(d *disk, cut uint64) string {
	return fmt.Sprintf("%s|sess=%s|disk=%d|cut=%d", tokenPrefix, t.sess, d.num, cut)
}

// Since returns the areas of a disk written from the cut named by token
// until the most recent cut. An error means "not known": the token is from
// another run of the agent (which includes any restart of the machine), too
// old, or a generation in between cannot be trusted.
func (t *Tracker) Since(num uint32, token string) ([]transfer.Extent, error) {
	f := strings.Split(token, "|")
	if len(f) != 4 || f[0] != tokenPrefix {
		return nil, errors.New("not a write-tracking token of this program")
	}
	if f[1] != "sess="+t.sess {
		return nil, errors.New("the token is from an earlier run of the agent (or before the machine restarted): what was written in between is not known")
	}
	if f[2] != "disk="+strconv.FormatUint(uint64(num), 10) {
		return nil, errors.New("the token names another disk")
	}
	cut, err := strconv.ParseUint(strings.TrimPrefix(f[3], "cut="), 10, 64)
	if err != nil || !strings.HasPrefix(f[3], "cut=") {
		return nil, errors.New("malformed write-tracking token")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.readerErr != nil {
		return nil, t.readerErr
	}
	if t.closing {
		return nil, errors.New("write tracking has stopped")
	}
	d := t.disks[num]
	if d == nil {
		return nil, fmt.Errorf("PhysicalDrive%d is not tracked", num)
	}
	if d.broken != "" {
		return nil, errors.New(d.broken)
	}
	if cut > d.cuts {
		return nil, errors.New("the token names a cut that has not happened")
	}
	if cut == d.cuts {
		return []transfer.Extent{}, nil
	}
	if len(d.hist) == 0 || d.hist[0].cut > cut+1 {
		return nil, errors.New("the token is too old: what was written since is no longer kept")
	}
	u := newBitmap()
	for _, g := range d.hist {
		if g.cut <= cut {
			continue
		}
		if g.bad != "" {
			return nil, errors.New(g.bad)
		}
		u.or(g.own)
	}
	return u.extents(d.size), nil
}

// Close stops the session. Later calls answer "not known".
func (t *Tracker) Close() error {
	t.mu.Lock()
	if t.closing {
		t.mu.Unlock()
		return nil
	}
	t.closing = true
	t.cond.Broadcast()
	t.mu.Unlock()
	return t.s.close()
}

// Describe says, for the log, what the tracker uses.
func (t *Tracker) Describe() string { return t.s.describe() }
