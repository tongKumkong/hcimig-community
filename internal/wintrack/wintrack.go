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
// The event layouts are from Microsoft's documentation (see event.go); the
// self-test is what checks them on each machine.
package wintrack

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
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
	// StillLimit bounds the search for a moment when nothing is written to a
	// disk (see still). 0 = 2 s.
	StillLimit time.Duration
	// WayLimit bounds, at a step, the wait for the end of what is on its way to a
	// disk (see ended). 0 = 5 s.
	WayLimit time.Duration
	// MaxPages bounds the memory of one generation of one disk, in pages of
	// 512 bytes, 0 = maxPages. A generation that would need more keeps larger
	// areas from then on (see bitmap). It is less when many disks are on record
	// (share). Memory: the machine's, in bytes; 0 = not known.
	MaxPages int
	Memory   uint64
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
	if c.StillLimit <= 0 {
		c.StillLimit = 2 * time.Second
	}
	if c.WayLimit <= 0 {
		c.WayLimit = 5 * time.Second
	}
	if c.MaxPages <= 0 {
		c.MaxPages = maxPages
	}
	return c
}

// keepCuts is the number of generations kept per disk. A pass makes two cuts
// (see CutDisks), often one more at its end, and asks with the first cut of
// the pass before it: the last four generations. These fineCuts are kept as
// they are; the ones before are kept in case, in a sixteenth of the memory at
// most (in larger areas: complete all the same).
const (
	keepCuts = 12
	fineCuts = 4
)

// bufferKB is the size of one buffer of the trace session: some 800 reads and
// writes of 80 bytes each.
const bufferKB = 64

// traceBuffers: how many buffers the session has from the start, and how many at
// the most. They hold what the machine reads and writes while the reader of the
// trace waits for a CPU. Those of the start count: Windows makes none on demand for
// events that a driver reports at a high interrupt level, as it does here. It
// takes no less than two for each CPU.
func traceBuffers(cpus int) (least, most int) {
	least = 2 * cpus
	if least < 64 {
		least = 64
	}
	if least > 256 {
		least = 256
	}
	most = 2 * least
	if most < 256 {
		most = 256
	}
	return least, most
}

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
	flush() error          // hand the session's buffers to the reader now
	lost() (uint64, error) // events and buffers the session lost so far
	// count has the system count what goes to its disks, until close: it does so
	// only on demand. Without it written and underWay have no counters to read.
	count() error
	written(disk uint32) (uint64, error) // bytes the disk counts as written; error = no counters
	// underWay: how many reads and writes the disk has been handed and has not
	// ended at this moment; error = no counters. readMark reads markSize bytes of
	// the disk itself, past every cache.
	underWay(disk uint32) (uint32, error)
	readMark(disk uint32, off uint64) error
	// arrival names the disk that has this number now, by its place among all
	// that arrived since the machine started ("" = not known). The number goes
	// to the next disk when its disk is taken away.
	arrival(disk uint32) string
	// strict: not one of the kernel's own sessions. Whether its provider names
	// every write is known only from the disk's own counters. So what it showed
	// must be what the disk counts, no more and no less (balance), a disk
	// without counters is not tracked, and a session that shows the test write
	// twice is not used.
	strict() bool
	close() error
	describe() string
}

// gen is a generation: what was written to a disk between two cuts.
type gen struct {
	own       *bitmap
	lostStart uint64
	from, cut uint64 // the numbers of the cuts it began and ended with
	step      bool   // ended by a Step: joined with the steps before it
	bad       string // why it cannot be trusted; "" = trusted
}

type disk struct {
	num         uint32
	arrival     string // which disk of that number (session.arrival)
	size        int64
	cur         *gen
	pending     *gen  // during a cut: the generation that follows
	pendingFrom int64 // the time of that cut
	lastCut     int64 // the time of the last closed cut
	hasCut      bool
	hist        []*gen
	cuts        uint64
	traced      uint64 // bytes of write events since the base
	base        uint64 // the disk's own count of bytes written, at Add or at the cut after a loss
	counted     bool   // the disk has counters to check the trace against
	broken      string // why this disk is no longer tracked; "" = fine (until another disk has its number)

	// Of a strict session only. from: the still moment the base was read at (it
	// moves on with the cuts, balance); what completed until then is in the
	// base. While the next one is looked for, the writes shown are kept one by
	// one (split). lossy: events were lost since the base was read.
	from    int64
	looking bool
	seen    []shown
	lossy   bool

	// Of a step with looks around its moment (Step). late: what was written since each of
	// those before it began, up to the moment (0: not taken yet). soon: what ended after
	// the moment and had begun when each of those after it was over (edge; 0: it is not).
	// All of it is empty while no Step runs.
	late, soon []look
	moment     int64
}

type look struct {
	edge int64
	own  *bitmap
}

// shown is a write that the trace showed.
type shown struct {
	time  int64
	bytes uint64
}

// split ends the time of looking: what was shown of the writes completed up to
// the moment at goes into traced, how much was written after it is returned.
func (d *disk) split(at int64) (after uint64) {
	for _, w := range d.seen {
		if w.time <= at {
			d.traced += w.bytes
		} else {
			after += w.bytes
		}
	}
	d.looking, d.seen = false, nil
	return after
}

// another: this is known not to be the disk that d stands for.
func (d *disk) another(arrival string) bool {
	return arrival != "" && d.arrival != "" && arrival != d.arrival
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
	most   int // pages a generation may have now (share)
	probes map[*probe]bool
	mark   atomic.Pointer[mark] // the read that a step waits for
	// The looks at what is on its way to the disks that a step waits for (ended);
	// glancing: there are some. timed: the trace says rightly how long reads and
	// writes took, as the last read of a step has shown.
	glances  []*glance
	glancing atomic.Bool
	timed    bool
	bad      uint64 // lost-event records, records not understood, late events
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

// sinceStart: written lies after the start of a machine that has been up for so long (0:
// not known, then it is taken to).
func sinceStart(written, now time.Time, up time.Duration) bool {
	return up <= 0 || !written.Before(now.Add(-up))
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
	// As early as can be: what is on its way to a disk by now is not in the count.
	if err := s.count(); err != nil {
		t.logf("write tracking: Windows was asked to count what goes to its disks, and does not: %v", err)
	}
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
	if r.Provider == DiskIoGUID || r.Provider == KernelDiskGUID {
		t.diskRecs.Add(1)
	}
	ev, kind := decode(r)
	if kind == recOther {
		return
	}
	if kind == recRead {
		m := t.mark.Load()
		if m != nil && !m.is(ev) {
			m = nil
		}
		if m != nil || t.glancing.Load() {
			t.mu.Lock()
			t.glanced(ev)
			if m != nil {
				m.seen, t.timed = true, ev.Took > 0 && ev.Time-ev.Took >= m.from
				t.cond.Broadcast()
			}
			t.mu.Unlock()
		}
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
	t.glanced(ev)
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
	switch {
	case ev.Time <= d.from: // in the base
	case d.looking:
		d.seen = append(d.seen, shown{ev.Time, ev.Length})
	default:
		d.traced += ev.Length
	}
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
	if d.late != nil {
		d.looked(ev, sl/10, t.timed)
	}
	if d.pending != nil {
		if ev.Time > d.pendingFrom-sl {
			d.pending.own.mark(off, n)
		}
		if ev.Time <= d.pendingFrom+sl {
			d.cur.own.mark(off, n)
		}
		return
	}
	d.cur.own.mark(off, n)
}

// looked takes a write for the looks around a step's moment. near is less than the slack,
// as in glanced: these times are of one clock, and a look takes a few milliseconds. timed:
// what the trace says of a write's beginning is right.
func (d *disk) looked(ev Event, near int64, timed bool) {
	if d.moment == 0 || ev.Time <= d.moment+near {
		for _, l := range d.late {
			if ev.Time > l.edge-near {
				l.own.mark(ev.Offset, ev.Length)
			}
		}
	}
	if d.moment != 0 && ev.Time > d.moment-near {
		for _, l := range d.soon {
			if l.edge == 0 || !timed || ev.Took <= 0 || ev.Time-ev.Took <= l.edge+near {
				l.own.mark(ev.Offset, ev.Length)
			}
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
	over, why := t.await(p.done, timeout)
	if over {
		t.mu.Lock()
		_, why = p.judge(timeout.String())
		t.mu.Unlock()
	}
	return why
}

// await has the session hand over its buffers until the trace has shown what is
// waited for (shown, asked with t.mu held). over: it has not within timeout; why:
// it never will.
//
// Windows hands over what a flush finds with the next flush (lab, Server 2008 R2 and
// 2025, 2026-12-26: two for each of 400 marks). So the second one comes soon, and the
// others less and less often.
func (t *Tracker) await(shown func() bool, timeout time.Duration) (over bool, why string) {
	deadline := time.Now().Add(timeout)
	for every := 8 * time.Millisecond; ; every *= 2 {
		if every > 100*time.Millisecond {
			every = 100 * time.Millisecond
		}
		if err := t.s.flush(); err != nil {
			return false, "the trace session could not be flushed: " + err.Error()
		}
		step := time.Now().Add(every)
		if step.After(deadline) {
			step = deadline
		}
		wake := time.AfterFunc(time.Until(step), func() {
			t.mu.Lock()
			t.cond.Broadcast()
			t.mu.Unlock()
		})
		t.mu.Lock()
		for !shown() && t.readerErr == nil && !t.closing && time.Now().Before(step) {
			t.cond.Wait()
		}
		ok, rerr, closing := shown(), t.readerErr, t.closing
		t.mu.Unlock()
		wake.Stop()
		switch {
		case ok:
			return false, ""
		case rerr != nil:
			return false, rerr.Error()
		case closing:
			return false, "write tracking has stopped"
		case !time.Now().Before(deadline):
			return true, ""
		}
	}
}

// selfTest checks, once at start, that the trace shows a write of this
// program where the filesystem says it went.
func (t *Tracker) selfTest() error {
	test := t.roundTrip
	if t.s.strict() {
		test = t.shownOnce
	}
	if why := test(true, t.cfg.SelfTestTimeout); why != "" {
		return fmt.Errorf("self-test failed: %s (%s; the session handed over %d event(s) in all, %d of them disk events)", why, t.s.describe(), t.recs.Load(), t.diskRecs.Load())
	}
	return nil
}

// shownOnce is roundTrip, and the trace must not show more than was written.
func (t *Tracker) shownOnce(whole bool, timeout time.Duration) string {
	areas, err := t.s.probeAreas(whole)
	marker, merr := t.s.probeAreas(false)
	if err != nil || merr != nil {
		return "the place of the test file on the disk is not known"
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
	// The marker comes back after everything that was written before it.
	for _, w := range []bool{whole, false} {
		if why := t.roundTrip(w, timeout); why != "" {
			return why
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := total(areas) + total(marker); p.seen > n {
		return fmt.Sprintf("the trace showed %d bytes where %d were written", p.seen, n)
	}
	return ""
}

// ---------------------------------------------------------------------------
// Disks

// Add starts tracking a disk (the N of \\.\PhysicalDriveN) of the given
// size. Adding a disk again only takes its size anew; another disk that has
// its number now is tracked in its place.
func (t *Tracker) Add(num uint32, size int64) error {
	if size <= 0 {
		return fmt.Errorf("PhysicalDrive%d: size unknown", num)
	}
	l0, err := t.lostNow()
	if err != nil {
		return fmt.Errorf("cannot read the trace session's lost counters: %v", err)
	}
	arrival := t.s.arrival(num)
	t.mu.Lock()
	if d := t.disks[num]; d != nil {
		if !d.another(arrival) {
			// It can have been made larger since (a virtual disk, a LUN). What
			// was written behind its old end is on record like all the rest,
			// and the answers have to reach as far.
			d.size = size
			t.mu.Unlock()
			return nil
		}
		t.logf("write tracking: another disk has the number PhysicalDrive%d now (%s, it was %s): it is tracked anew from here. This pass compares it in full; later passes read only what was written", num, arrival, d.arrival)
	}
	strict := t.s.strict()
	d := &disk{num: num, arrival: arrival, size: size, cur: &gen{own: newBitmap(t.cfg.MaxPages), lostStart: l0}, from: math.MinInt64, looking: strict}
	t.disks[num] = d
	t.mu.Unlock()
	t.share()
	// The baseline of the disk's counters is read a moment AFTER the disk
	// is registered, so that a write counted after the baseline had its
	// event after the registration.
	time.Sleep(t.cfg.Settle)
	if strict {
		w, at, errs := t.still([]uint32{num})
		t.mu.Lock()
		defer t.mu.Unlock()
		if errs[0] != nil {
			delete(t.disks, num)
			return fmt.Errorf("PhysicalDrive%d: its own write counters could not be read (%v), and without them the trace session in use is not relied on", num, errs[0])
		}
		d.base, d.from, d.counted = w[0], at[0], true
		d.traced = d.split(d.from)
		return nil
	}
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

// share gives the generations of every disk their part of the memory that the
// record may take (recordMost), now that a disk has come: each disk has its
// current one, during a cut the next one, and the last fineCuts, and the older
// ones with a sixteenth. One disk at a time: the session's reader waits for mu.
func (t *Tracker) share() {
	t.mu.Lock()
	var ds []*disk
	for _, d := range t.disks {
		ds = append(ds, d)
	}
	t.most = pagesEach(t.cfg.Memory, len(ds), 16*(2+fineCuts)+keepCuts-fineCuts)
	if t.most > t.cfg.MaxPages {
		t.most = t.cfg.MaxPages
	}
	t.mu.Unlock()
	for _, d := range ds {
		t.mu.Lock()
		d.fit(t.most)
		t.mu.Unlock()
	}
}

// fit bounds the generations of d to so many pages each, and those that are
// only kept in case to a sixteenth of that. Nothing is lost by it: areas become
// larger (bitmap).
func (d *disk) fit(most int) {
	for i, g := range d.hist {
		if i < len(d.hist)-fineCuts {
			g.own.limit((most + 15) / 16)
		} else {
			g.own.limit(most)
		}
	}
	d.cur.own.limit(most)
	if d.pending != nil {
		d.pending.own.limit(most)
	}
}

// errNotStill: still found no such moment.
var errNotStill = errors.New("it was written to without a pause")

// still reads how many bytes each of the disks counts as written, at a moment
// when nothing is being written to it: the count is the same before and after a
// wait of twice the session's slack. The time of a write's event and the time
// it is counted lie within the slack of each other. So every write in the count
// has its event up to the moment at, in the middle of that wait, and every
// other one has it later.
func (t *Tracker) still(nums []uint32) (count []uint64, at []int64, errs []error) {
	count, at, errs = make([]uint64, len(nums)), make([]int64, len(nums)), make([]error, len(nums))
	var open []int
	for i := range nums {
		open = append(open, i)
	}
	for end := time.Now().Add(t.cfg.StillLimit); len(open) > 0; {
		for _, i := range open {
			count[i], errs[i] = t.s.written(nums[i])
		}
		read, sl := t.s.now(), t.s.slack()
		for t.s.now() <= read+2*sl {
			time.Sleep(time.Millisecond)
		}
		over := time.Now().After(end)
		var again []int
		for _, i := range open {
			if errs[i] != nil {
				continue
			}
			n, err := t.s.written(nums[i])
			switch {
			case err != nil:
				errs[i] = err
			case n == count[i]:
				at[i] = read + sl
			case over:
				errs[i] = errNotStill
			default:
				again = append(again, i)
			}
		}
		open = again
	}
	return count, at, errs
}

// Cut ends the current generation of a disk and starts a new one.
func (t *Tracker) Cut(num uint32) (string, error) {
	toks, errs := t.CutDisks([]uint32{num})
	return toks[0], errs[0]
}

// CutDisks cuts several disks at the same moment.
func (t *Tracker) CutDisks(nums []uint32) ([]string, []error) {
	t.cutMu.Lock()
	defer t.cutMu.Unlock()
	toks, errs, _, _ := t.cut(nums, false, nil, nil)
	return toks, errs
}

// cut cuts several disks at the same moment, T (one drain for all; t.cutMu held).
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
//
// step: for Step (step.go), which has other marks and also asks what had begun by
// T (begun). before and after: called one after the other right before and right after T.
func (t *Tracker) cut(nums []uint32, step bool, before, after []func()) (toks []string, errs []error, at time.Time, begun []begun) {
	toks, errs, begun = make([]string, len(nums)), make([]error, len(nums)), newBegun(len(nums))
	lpre, lerrPre := t.lostNowCut()
	// What the trace has shown so far, noted before the counters are read.
	shown := make([]uint64, len(nums))
	t.mu.Lock()
	for i, n := range nums {
		if d := t.disks[n]; d != nil {
			shown[i] = d.traced
		}
	}
	t.mu.Unlock()
	// The counters are read BEFORE the drain: every byte counted here was
	// written before T, so its event is read by the end of the drain.
	counts := make([]uint64, len(nums))
	countErrs := make([]error, len(nums))
	stillAt := make([]int64, len(nums))
	strict := t.s.strict()
	if strict {
		t.look(nums, true)
		defer t.look(nums, false)
		counts, stillAt, countErrs = t.still(nums)
	} else {
		for i, n := range nums {
			counts[i], countErrs[i] = t.s.written(n)
		}
	}
	ds := make([]*disk, len(nums))
	looks := func(what func(d *disk)) {
		t.mu.Lock()
		defer t.mu.Unlock()
		for _, n := range nums {
			if d := t.disks[n]; d != nil {
				what(d)
			}
		}
	}
	for _, read := range before {
		looks(func(d *disk) { d.late = append(d.late, look{t.s.now(), newBitmap(t.most)}) })
		read()
	}
	t.mu.Lock()
	// With the lock: a write that is shown between T and the start of the next
	// generation would be in the one that ends alone, although it ended after T.
	// To a pass, which reads after its cut, that is the same; to a step it is not.
	T := t.s.now()
	at = time.Now()
	for i, n := range nums {
		d := t.disks[n]
		switch {
		case t.readerErr != nil:
			errs[i] = t.readerErr
		case t.closing:
			errs[i] = errors.New("write tracking has stopped")
		case d == nil || strict && !d.counted: // not (yet: Add)
			errs[i] = fmt.Errorf("PhysicalDrive%d is not tracked", n)
		case d.broken != "":
			errs[i] = fmt.Errorf("PhysicalDrive%d: %s", n, d.broken)
		default:
			ds[i] = d
			d.pending = &gen{own: newBitmap(t.most), lostStart: lpre}
			d.pendingFrom = T
			if step {
				d.moment = T
			}
			for range after {
				d.soon = append(d.soon, look{0, newBitmap(t.most)})
			}
		}
	}
	t.mu.Unlock()
	for p, read := range after {
		read()
		looks(func(d *disk) {
			if p < len(d.soon) {
				d.soon[p].edge = t.s.now()
			}
		})
	}
	why := ""
	if lerrPre != nil {
		why = "the trace session's lost counters could not be read: " + lerrPre.Error()
	}
	marked, trip := T, func() string { return t.roundTrip(false, t.cfg.DrainTimeout) }
	if step {
		for i, w := range t.ended(ds) {
			begun[i].unseen = w
		}
		marked, trip = t.s.now(), func() string { return t.readTrip(ds) }
	}
	// The markers must be written after T plus the slack, so that their
	// events are surely later than every event of the generation that ends.
	for t.s.now() <= marked+t.s.slack() {
		time.Sleep(time.Millisecond)
	}
	for round := 0; round < 2 && why == ""; round++ {
		if w := trip(); w != "" {
			why = "the cut marker did not come back through the trace: " + w
		}
	}
	lpost, lerrPost := t.lostNow()
	arrivals := make([]string, len(nums))
	for i, n := range nums {
		arrivals[i] = t.s.arrival(n)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	for i, d := range ds {
		if d == nil {
			continue
		}
		g := d.cur
		d.cur, d.pending = d.pending, nil
		d.lastCut, d.hasCut = T, true
		g.from = d.cuts
		d.cuts++
		g.cut, g.step = d.cuts, step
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
		d.lossy = d.lossy || strict && g.bad != ""
		switch {
		case g.bad != "" || !strict:
		case countErrs[i] == errNotStill:
			g.bad = "whether the trace showed every write could not be checked against the disk's counters: " + errNotStill.Error()
		case d.lossy:
			g.bad = "whether the trace showed every write could not be checked against the disk's counters: events were lost before it"
		}
		if g.bad != "" && g.cut > 1 {
			// (The generation before a disk's first cut is never asked
			// for, see Since: no pass compares more because of it.)
			t.logf("write tracking: PhysicalDrive%d: what was written before this cut is not known (%s); the next pass compares the whole disk", d.num, g.bad)
		}
		if d.counted {
			switch {
			case countErrs[i] == errNotStill: // the next still moment is for both
				d.split(math.MaxInt64)
			case countErrs[i] != nil:
				d.broken = "its write counters cannot be read any more: " + countErrs[i].Error()
			case strict:
				d.broken = balance(d, g, counts[i], stillAt[i])
			default:
				lost := lerrPost != nil || lpost != g.lostStart
				d.broken = crossCheck(d, counts[i], why == "" && !lost)
				if lost {
					// The trace's sum lacks for good what was lost, the disk's own
					// count does not: both begin anew with this cut. Until 2026-12-25
					// the gap was taken for a trace that misses writes on this system,
					// and the disk had no record until the agent was started again.
					d.base, d.traced = counts[i], d.traced-shown[i]
				}
			}
		}
		if d.another(arrivals[i]) {
			d.broken = "another disk has this number now"
		}
		if d.broken != "" {
			t.logf("write tracking: PhysicalDrive%d is no longer tracked: %s", d.num, d.broken)
			errs[i] = fmt.Errorf("PhysicalDrive%d: %s", d.num, d.broken)
			continue
		}
		if step {
			begun[i].take(g, d.cur)
		}
		d.hist = append(d.hist, g)
		if len(d.hist) > keepCuts {
			d.hist = append([]*gen(nil), d.hist[len(d.hist)-keepCuts:]...)
		}
		d.fit(t.most)
		toks[i] = t.token(d, g.cut)
	}
	return toks, errs, at, begun
}

// crossCheck compares the trace with the disk's own count of bytes written
// since Add (t.mu held) and returns why the trace cannot be believed, or "".
// If the disk wrote more than the trace saw, the trace misses writes on this
// system, and nothing it says about this disk is believed again. all: every
// event of what is counted has been read; without that (events were lost, or the
// marker did not come back) the sums say nothing. A false alarm only stops
// tracking for the disk; it never gives a wrong answer.
func crossCheck(d *disk, now uint64, all bool) string {
	if now < d.base {
		return "its write counters went backwards"
	}
	if grew := now - d.base; all && d.traced < grew {
		return fmt.Sprintf("the disk counts %d bytes written since tracking began, the trace saw %d: the trace misses writes on this system", grew, d.traced)
	}
	return ""
}

// look begins or ends the time in which the writes shown to the disks are kept
// one by one (disk.looking). mu is not held.
func (t *Tracker) look(nums []uint32, on bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, n := range nums {
		if d := t.disks[n]; d != nil && d.counted && d.broken == "" {
			d.looking, d.seen = on, nil
		}
	}
}

// balance is crossCheck for a strict session (t.mu held), at the end of
// generation g: from one still moment to the next the trace must have shown
// exactly what the disk counted. With crossCheck alone, writes made while a disk
// is added or a cut drains, which are shown and not in the count yet, would hide
// as many that were never shown.
//
// Why no answer of Since misses a write: the pass that asks has read the disk
// as it was before its last cut began. So each write that matters to it lies
// after the cut that its token names and before the still moment of its last
// cut. The generations in between are all in the answer, and one of them refuses
// it when its cut found no still moment, or when events were lost since the
// still moment before it. Any other one ends with this balance, over all that
// was written since that moment.
func balance(d *disk, g *gen, now uint64, at int64) (why string) {
	after := d.split(at)
	if grew := now - d.base; g.bad == "" && (now < d.base || d.traced != grew) {
		why = fmt.Sprintf("the disk counts %d bytes written where the trace saw %d: the trace does not show exactly the writes on this system", int64(grew), d.traced)
	}
	d.base, d.from, d.traced, d.lossy = now, at, after, false
	return why
}

const tokenPrefix = "windows-etw v1"

func (t *Tracker) token(d *disk, cut uint64) string {
	return fmt.Sprintf("%s|sess=%s|disk=%d %s|cut=%d", tokenPrefix, t.sess, d.num, d.arrival, cut)
}

// Since returns the areas of a disk written from the cut named by token
// until the most recent cut. An error means "not known": the token is from
// another run of the agent (which includes any restart of the machine), too
// old, or a generation in between cannot be trusted.
func (t *Tracker) Since(num uint32, token string) ([]transfer.Extent, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.since(num, token)
}

// since is Since with t.mu held.
func (t *Tracker) since(num uint32, token string) ([]transfer.Extent, error) {
	f := strings.Split(token, "|")
	if len(f) != 4 || f[0] != tokenPrefix {
		return nil, errors.New("not a write-tracking token of this program")
	}
	if f[1] != "sess="+t.sess {
		return nil, errors.New("the token is from an earlier run of the agent (or before the machine restarted): what was written in between is not known")
	}
	cut, err := strconv.ParseUint(strings.TrimPrefix(f[3], "cut="), 10, 64)
	if err != nil || !strings.HasPrefix(f[3], "cut=") {
		return nil, errors.New("malformed write-tracking token")
	}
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
	if f[2] != fmt.Sprintf("disk=%d %s", d.num, d.arrival) {
		return nil, fmt.Errorf("that pass read another disk than the one that is PhysicalDrive%d now", num)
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
	if len(d.hist) == 0 || d.hist[0].from > cut {
		return nil, errors.New("the token is too old: what was written since is no longer kept")
	}
	u := newBitmap(t.cfg.MaxPages)
	for _, g := range d.hist {
		if g.cut <= cut {
			continue
		}
		if g.bad != "" {
			return nil, errors.New(g.bad)
		}
		u.or(g.own)
	}
	return u.named(d.size), nil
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

// Session names this tracker's record of writes, as its tokens do; "" when it
// has ended.
func (t *Tracker) Session() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.readerErr != nil || t.closing {
		return ""
	}
	return t.sess
}

// Describe says, for the log, what the tracker uses.
func (t *Tracker) Describe() string { return t.s.describe() }
