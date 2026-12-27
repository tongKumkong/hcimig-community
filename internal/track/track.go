// Package track records, on a running Linux system, which areas of a whole
// disk are written between two copy passes, so that a later pass (above all
// the cutover's final pass) reads only those areas instead of the whole disk.
// It is the counterpart of VMware's changed-block tracking for an agent that
// runs inside the machine (transfer.ChangeTracker).
//
// It uses only what the kernel ships with: the block layer's trace events,
// read from a private tracing instance in tracefs, or on a kernel without
// instances as perf events (perf_linux.go). No kernel module is
// loaded and no program is started.
//
// What the tracker says is only believed while it can show that it saw
// everything: no event lost, the reader alive, every cut drained, and the
// kernel's own write counters for the disk never ahead of what the trace saw.
// When any of that fails, the generations concerned answer with an error
// ("not known") and the copy engine compares the whole disk, as without
// tracking. A wrong answer is the one thing it must never give.
package track

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/ownthread"
	"hcimig/internal/transfer"
)

// Config says where the kernel's files are (variables so that the tests can
// stand in for them) and how the tracker behaves. Zero values mean the
// defaults.
type Config struct {
	Tracing  string // tracefs root; "" = /sys/kernel/tracing, then /sys/kernel/debug/tracing
	SysBlock string // "" = /sys/block
	Proc     string // "" = /proc
	Instance string // name of the private tracing instance; "" = hcimig
	// BufferKB is the trace buffer per CPU; 0 = by the machine's memory (startKB).
	BufferKB int
	// DrainTimeout bounds the wait, at a cut, for the events written before
	// it to be read. 0 = 5 s.
	DrainTimeout time.Duration
	// Settle is the pause between registering a disk and taking the
	// baseline of its write counters (see Add). 0 = 100 ms.
	Settle time.Duration
	// SettleMax bounds the longer wait when writes were on their way to
	// the disk at that moment (see settle). 0 = 3 s.
	SettleMax time.Duration
	// Mounted names the file systems that are mounted now and where they lie on
	// these disks: what they discard is no write (discard.go). nil: every
	// discard is one.
	Mounted func(disks []string) []Mounted
	// PerfEvents: a kernel before 3.10 may be asked too. It has no tracing instances,
	// but perf events (perf_linux.go).
	PerfEvents bool
	// MaxPages bounds the memory of a set of areas (bitmap), in pages of 512
	// bytes, 0 = maxPages. It is less when many disks are on record (share).
	MaxPages int
	Logf     func(format string, args ...interface{})
}

func (c Config) withDefaults() Config {
	if c.SysBlock == "" {
		c.SysBlock = "/sys/block"
	}
	if c.Proc == "" {
		c.Proc = "/proc"
	}
	if c.Instance == "" {
		c.Instance = "hcimig"
	}
	if c.DrainTimeout <= 0 {
		c.DrainTimeout = 5 * time.Second
	}
	if c.Settle <= 0 {
		c.Settle = 100 * time.Millisecond
	}
	if c.SettleMax <= 0 {
		c.SettleMax = 3 * time.Second
	}
	if c.MaxPages <= 0 {
		c.MaxPages = maxPages
	}
	return c
}

// keepCuts is the number of generations kept per disk: a pass asks with the
// token of the pass before it, so two would do; the rest covers passes that
// were opened and abandoned in between. The steps of a final copy (Step) are
// one generation, however many there were. The last fineCuts are what the next
// copies ask for. The rest is kept in case, in a sixteenth of the memory at most
// (in larger areas: complete all the same).
const (
	keepCuts = 12
	fineCuts = 3
)

// lateFor: how long a write to a disk without completion events counts as
// possibly still on its way (disk.late).
const lateFor = 3 * time.Second

// stallFor: a disk that holds writes and has finished none for this long does
// not answer (a path being switched, a command that times out): what was
// written to it can reach it much later than lateFor.
const stallFor = time.Second

// cpuStat is what per_cpu/cpuN/stats says about one CPU's trace buffer.
type cpuStat struct {
	entries  uint64 // events in the buffer, not read yet
	read     uint64 // events read so far ("read events"; not on every kernel)
	haveRead bool
	lost     uint64 // overrun + commit overrun + dropped events
}

// kernel is the tracing instance as the tracker uses it. The real one is in
// tracefs_linux.go; the tests use a stand-in.
type kernel interface {
	pipe() io.Reader          // the instance's trace_pipe
	mark(msg ...string) error // write to the instance's trace_marker
	// cpuStats is per_cpu/cpu*/stats, of the CPUs named in only; nil: all.
	cpuStats(only []bool) ([]cpuStat, error)
	grow() (kb int, tried bool) // a larger buffer, where there is room for it (its size per CPU, 0: none)
	remaps(from []devNum) error // show also what these devices hand on to the disks below them
	// old: these are the perf events of a kernel without instances (perf_linux.go).
	// Its lines come in batches: when there are many, or when a mark asks for them.
	// And two marks that are given together stand for one moment: before the first
	// is what was recorded until then, after the second what was recorded since.
	old() bool
	close() error     // disable the events, remove the instance
	describe() string // for the log: where, which filter
}

type devNum struct{ major, minor uint32 }

// devRef is where the events of one device number go: a whole disk, or one
// of its partitions with the sector where it starts.
type devRef struct {
	d     *disk
	dev   devNum
	start uint64
}

// gen is a generation: what was written to a disk between two cuts.
type gen struct {
	own       *bitmap // areas the trace showed written in this generation
	begun     *bitmap // of them, those of writes handed to the disk in it, and the discards (after a Step only)
	gone      *bitmap // what the owners discarded in it (discard.go); nil when it has ended
	owners    []Mounted
	step      bool    // ended by a Step: joined with the steps before it
	carry     *bitmap // areas of the generation before, still possibly in flight at the cut (see Cut)
	lostStart uint64  // the lost-event count when the generation began
	holes     bool    // events are missing in it
	from, cut uint64  // the numbers of the cuts it began and ended with
	bad       string  // why it cannot be trusted; "" = trusted
}

type disk struct {
	name        string
	dev         devNum
	size        int64
	cur         *gen // receiving events
	pending     *gen // during a cut: the generation that follows, also receiving events
	opening     *gen // the same before the first of the cut's two marks (kernel.old)
	pendingMark uint64
	closedAt    *gen // set by the reader when it switches at the marker
	hist        []*gen
	// late: what the last generations saw written on a disk without
	// completion events, for lateFor: cuts can follow each other within
	// milliseconds (Step), and one generation back is then no time at all.
	late     []lateGen
	cuts     uint64
	bioSum   uint64 // sectors of non-read block_bio_queue events since the baseline
	remapSum uint64 // the same of block_bio_remap events (above)
	bioCut   uint64 // handed() at the last cut that was believed (0 until the first)
	rqSum    uint64 // sectors of non-read block_rq_complete events since the baseline
	sawRQ    bool   // the disk produced block_rq_complete events: it is request-based
	ownWrote bool   // programs sent it commands of their own that can have written (ownCommand)
	viaPart  uint64 // events that named a partition instead of the whole disk
	stat0    uint64 // sectors written + discarded at the baseline (kernel counters)
	statLast uint64 // the same at the last reading that was believed (baseline, a cut)
	broken   string // why this disk is no longer tracked; "" = fine
	// seq: the kernel's number of this very device (/sys/block/<disk>/diskseq,
	// 5.15 and newer; "" where the kernel has none). A device that is
	// stopped and set up again under the same name gets a new one.
	seq string
	// id: the number the disk gives of itself (identity). Another LUN can get
	// the name and the device number of one that was taken away.
	id string
	// above: whose word says what the devices on it hand on to it that do so with
	// the very bio they got (lookAbove): theirs, or that of the partition they use;
	// hides: one that does so and shows nothing of it.
	above []devNum
	hides string
	// onWay: sectors that may have been on their way to it at the baseline.
	onWay uint64
	// below: how far the disks below a disk without completion events are
	// with their writes (stalls). Under Tracker.cutMu.
	below map[string]lastDone
	// replaced: the device under this name is no longer the one that was
	// registered (why). Such a disk is registered anew at the next Add;
	// a disk whose trace cannot be believed never is.
	replaced string
	// reborn: the registration replaced an earlier one of this name; cuts
	// up to this number belong to the earlier device. rebornWhy: why.
	reborn    uint64
	rebornWhy string
	// gone: discarded since tracking began and, as of the last cut, not
	// written to since (Discarded).
	gone *bitmap
}

// limit bounds each set of areas of g to so many pages.
func (g *gen) limit(most int) {
	for _, b := range []*bitmap{g.own, g.begun, g.carry} {
		if b != nil {
			b.limit(most)
		}
	}
}

// fit bounds the generations of d to so many pages for each set of areas, and
// those that are only kept in case to a sixteenth of that. Nothing is lost by
// it: areas become larger (bitmap).
func (d *disk) fit(most int) {
	for i, g := range d.hist {
		if i < len(d.hist)-fineCuts {
			g.limit((most + 15) / 16)
		} else {
			g.limit(most)
		}
	}
	for _, l := range d.late {
		l.own.limit(most)
	}
	d.cur.limit(most)
	if d.pending != nil {
		d.pending.limit(most)
	}
}

type lastDone struct {
	n     uint64    // writes finished
	since time.Time // when that last grew, or none was on its way
}

// lateGen is what the generations that ended from first to end saw written:
// those of a quarter of lateFor are kept as one, so there are never more than
// five of them, however fast the steps follow each other.
type lateGen struct {
	first, end time.Time
	own        *bitmap
	holes      bool
}

// Replaced is the error of a cut for a disk whose device was replaced
// under its name (a RAID set stopped and put together again, a disk taken
// out and put back): what was written before is not known for it, and a
// new Add tracks it anew.
type Replaced struct{ Name, Why string }

func (e *Replaced) Error() string {
	return e.Name + ": " + e.Why + "; it is tracked anew from here, and this pass compares it in full"
}

// Tracker follows the writes to the disks added to it, from Start until
// Close. It is safe for concurrent use.
type Tracker struct {
	cfg  Config
	k    kernel
	boot string
	sess string
	tag  string // marker text: "hcimig-drain <sess> "
	open string // that of the first of two (kernel.old)

	cutMu sync.Mutex // one cut at a time
	// lostSeen: the events the kernel had lost when the buffer was last
	// thought large enough. Under cutMu.
	lostSeen uint64

	mu         sync.Mutex
	cond       *sync.Cond
	disks      map[string]*disk
	most       int // pages a set of areas may have now (share)
	devs       map[devNum]devRef
	lostLines  uint64 // events reported lost in the pipe, and lines we could not read
	markSeq    uint64 // last marker number handed out
	markSeen   uint64 // highest marker whose chunk of the pipe has been processed
	readerErr  error
	closing    bool
	readerDone chan struct{}
	badLogged  bool
}

func newTracker(cfg Config, k kernel, boot string) *Tracker {
	var b [8]byte
	rand.Read(b[:])
	t := &Tracker{cfg: cfg, k: k, boot: boot, sess: hex.EncodeToString(b[:]),
		disks: map[string]*disk{}, devs: map[devNum]devRef{}, readerDone: make(chan struct{})}
	t.tag, t.open = "hcimig-drain "+t.sess+" ", "hcimig-cut "+t.sess+" "
	t.cond = sync.NewCond(&t.mu)
	// On a thread that is not lowered with the rest of the agent: below the
	// applications, on a machine whose CPUs are all busy, it came too late, the
	// kernel's buffer ran over, and what was written was not known any more.
	ownthread.Go(t.read)
	return t
}

func (t *Tracker) logf(format string, args ...interface{}) {
	if t.cfg.Logf != nil {
		t.cfg.Logf(format, args...)
	}
}

// ---------------------------------------------------------------------------
// The reader

// read consumes trace_pipe until Close or an error. Lines are handled a
// chunk (one read of the pipe) at a time, and a cut's switch to the next
// generation happens at the end of the chunk that holds its marker (see Cut).
func (t *Tracker) read() {
	defer close(t.readerDone)
	r := t.k.pipe()
	buf := make([]byte, 256<<10)
	var carry []byte
	for {
		n, err := r.Read(buf)
		if n > 0 {
			data := append(carry, buf[:n]...)
			carry = nil
			last := bytes.LastIndexByte(data, '\n')
			var lines []byte
			if last >= 0 {
				lines = data[:last]
				if last+1 < len(data) {
					carry = append([]byte(nil), data[last+1:]...)
				}
			} else {
				carry = data
			}
			t.mu.Lock()
			if len(carry) > 64<<10 {
				// No line of these events is that long: the stream is not
				// what this code thinks it is.
				t.lostLines++
				carry = nil
			}
			var seen uint64
			if last >= 0 {
				for _, l := range bytes.Split(lines, []byte{'\n'}) {
					if m := t.line(string(l)); m > seen {
						seen = m
					}
				}
			}
			if seen > t.markSeen {
				t.markSeen = seen
				for _, d := range t.disks {
					if d.opening != nil && d.pendingMark <= seen {
						d.pending, d.opening = d.opening, nil
					}
					if d.pending != nil && d.pendingMark <= seen {
						d.closedAt, d.cur, d.pending = d.cur, d.pending, nil
					}
				}
			}
			closing := t.closing
			t.cond.Broadcast()
			t.mu.Unlock()
			if closing {
				return
			}
		}
		if err != nil {
			t.mu.Lock()
			if !t.closing {
				t.readerErr = fmt.Errorf("reading the kernel's block trace stopped: %v", err)
				t.logf("write tracking: %v; written areas are no longer known, every disk is compared in full", t.readerErr)
			}
			t.cond.Broadcast()
			t.mu.Unlock()
			return
		}
	}
}

// line handles one line of the pipe (t.mu held). It returns the number of
// the drain marker the line carries, 0 for any other line.
func (t *Tracker) line(s string) uint64 {
	if m, ok := numberAfter(s, t.tag); ok {
		return m
	}
	if m, ok := numberAfter(s, t.open); ok {
		for _, d := range t.disks {
			if d.opening != nil && d.pendingMark == m {
				d.pending, d.opening = d.opening, nil
			}
		}
		return 0
	}
	if n, ok := lostEvents(s); ok {
		t.lostLines += n
		return 0
	}
	ev, known, ok := parseEvent(s)
	if !known {
		return 0
	}
	if !ok {
		// One of our events in a form this code cannot read: what it said
		// is lost, and the generations it falls in are not trusted.
		t.lostLines++
		if !t.badLogged {
			t.badLogged = true
			t.logf("write tracking: a block trace line could not be read, the areas it names are treated as lost: %q", s)
		}
		return 0
	}
	if isRead(ev.rwbs) {
		return 0 // the kernel filter, where it took, keeps these out already
	}
	ref, mine := t.devs[devNum{ev.major, ev.minor}]
	if !mine {
		return 0
	}
	d := ref.d
	if own, wrote := ownCommand(s, ev); own {
		// In none of the sums: the kernel does not count it, and it would pass
		// for a write that something handed on (unseen).
		for _, g := range [2]*gen{d.cur, d.pending} {
			if wrote && g != nil && g.bad == "" {
				g.bad = "a program sent the disk a SCSI or NVMe command of its own that can have written to it, and the kernel does not show where"
			}
		}
		d.ownWrote = d.ownWrote || wrote
		return 0
	}
	if ref.dev != d.dev {
		d.viaPart++
	}
	switch ev.kind {
	case kindBioQueue:
		d.bioSum += ev.sectors
	case kindRemap:
		d.remapSum += ev.sectors
	case kindRqComplete:
		d.rqSum += ev.sectors
		d.sawRQ = true
	}
	if ev.sectors == 0 {
		return 0
	}
	off, n := (ev.sector+ref.start)*512, ev.sectors*512
	for _, g := range []*gen{d.cur, d.pending} {
		if g == nil {
			continue
		}
		if isDiscard(ev.rwbs) {
			g.discard(d.name, ev.kind, off, n)
		} else {
			g.mark(ev.kind, off, n)
		}
	}
	return 0
}

// numberAfter: ok when the line has this text; n is the number behind it, 0 for none.
func numberAfter(s, text string) (n uint64, ok bool) {
	i := strings.Index(s, text)
	if i < 0 {
		return 0, false
	}
	if f := strings.Fields(s[i+len(text):]); len(f) > 0 {
		n, _ = strconv.ParseUint(f[0], 10, 64)
	}
	return n, true
}

func (g *gen) mark(k kind, off, n uint64) {
	g.own.mark(off, n)
	if g.begun != nil && k != kindRqComplete {
		g.begun.mark(off, n)
	}
}

// handed: how many sectors the trace saw handed to the disk, no fewer than there
// were. Kernels that give the disks below a RAID 0 a bio of their own (5.14 and
// newer) show such a write in both sums.
func (d *disk) handed() uint64 {
	switch {
	case !d.sawRQ:
		return d.bioSum + d.remapSum // nothing else counts its writes
	case d.remapSum > d.bioSum:
		return d.remapSum
	}
	return d.bioSum
}

// unseen says why a write can begin on this disk without the trace showing it
// before it is done ("": it cannot): what handsOn knows, or anything else that
// shows by its writes: much more was finished than the trace saw begin. (Twice
// as much: 3.10 counts what is left of a request at each part that is done.)
func (d *disk) unseen() string {
	if d.hides != "" {
		return d.hides
	}
	if d.sawRQ && d.rqSum > 2*(d.bioSum+d.remapSum)+d.onWay {
		return "something hands writes on to " + d.name + " that the kernel shows only when they are done"
	}
	return ""
}

// OwnWrites: programs sent this disk commands of their own that can have written
// to it (ownCommand), so the kernel's counters are no proof that nobody did.
func (t *Tracker) OwnWrites(name string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := t.disks[name]
	return d != nil && d.ownWrote
}

// lostNow is a count that grows whenever the kernel lost trace events or we
// could not read one: the per-CPU counters of overwritten and dropped events
// and the "[LOST n EVENTS]" lines of the pipe. Only its changes matter.
func (t *Tracker) lostNow() (uint64, error) {
	_, n, err := t.look()
	return n, err
}

// look is what the buffers of all CPUs say, and lostNow with it.
func (t *Tracker) look() (st []cpuStat, lost uint64, err error) {
	if st, err = t.k.cpuStats(nil); err != nil {
		return nil, 0, err
	}
	for _, c := range st {
		lost += c.lost
	}
	t.mu.Lock()
	lost += t.lostLines
	t.mu.Unlock()
	return st, lost, nil
}

// haveRecorded: the CPUs in whose buffers there ever was an event. nil: all, as
// this kernel does not say.
func haveRecorded(st []cpuStat) (l []bool) {
	for _, c := range st {
		if !c.haveRead {
			return nil
		}
		l = append(l, c.read+c.entries > 0)
	}
	return l
}

// joined: the buffer of a CPU that is not in only has an event after all.
func joined(st []cpuStat, only []bool) bool {
	for c := range st {
		if only != nil && (c >= len(only) || !only[c]) && st[c].read+st[c].entries > 0 {
			return true
		}
	}
	return false
}

// moreRoom gives the kernel a larger buffer after it has lost events, so that
// the next burst of writes on busy CPUs fits. Current kernels record nothing
// while they enlarge it, and do not count that as lost. The disks that are being
// cut begin anew after it; a generation of any other disk now lacks what was
// written meanwhile. cutMu held.
func (t *Tracker) moreRoom(cut []*disk) {
	st, err := t.k.cpuStats(nil)
	if err != nil {
		return
	}
	var lost uint64
	for _, c := range st {
		lost += c.lost
	}
	if lost <= t.lostSeen {
		return
	}
	t.lostSeen = lost
	kb, tried := t.k.grow()
	if !tried {
		return
	}
	among := map[*disk]bool{}
	for _, d := range cut {
		among[d] = true
	}
	t.mu.Lock()
	for _, d := range t.disks {
		if !among[d] {
			d.cur.holes = true
		}
	}
	t.mu.Unlock()
	if kb > 0 {
		t.logf("write tracking: the kernel's trace buffer was too small for a burst of writes; it has %s for each CPU from now on", transfer.Human(int64(kb)<<10))
	}
}

// waitMark waits until the reader has processed marker m, the reader is
// gone, or the deadline passes. It reports whether the marker came through.
func (t *Tracker) waitMark(m uint64, deadline time.Time) bool {
	wake := time.AfterFunc(time.Until(deadline), func() {
		t.mu.Lock()
		t.cond.Broadcast()
		t.mu.Unlock()
	})
	defer wake.Stop()
	t.mu.Lock()
	defer t.mu.Unlock()
	for t.markSeen < m && t.readerErr == nil && !t.closing && time.Now().Before(deadline) {
		t.cond.Wait()
	}
	return t.markSeen >= m
}

// lastOf is the generation of d that ends with the cut under way.
func (t *Tracker) lastOf(d *disk) *gen {
	t.mu.Lock()
	defer t.mu.Unlock()
	if d.closedAt != nil {
		return d.closedAt
	}
	return d.cur // its marker did not come through
}

func (t *Tracker) nextMark() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.markSeq++
	return t.markSeq
}

func (t *Tracker) markMsg(m uint64) string { return t.tag + strconv.FormatUint(m, 10) }

// ping checks that the pipe delivers: a marker written now must come back.
func (t *Tracker) ping(timeout time.Duration) error {
	m := t.nextMark()
	if err := t.k.mark(t.markMsg(m)); err != nil {
		return fmt.Errorf("cannot write to the tracing instance's trace_marker: %v", err)
	}
	if !t.waitMark(m, time.Now().Add(timeout)) {
		if err := t.readerErr; err != nil {
			return err
		}
		return errors.New("the kernel's trace delivered nothing within " + timeout.String())
	}
	return nil
}

// ---------------------------------------------------------------------------
// Disks

// Add starts tracking a whole disk (its name in /sys/block, "/" for "!").
// Adding a disk again only takes its size anew. Disks that cannot be tracked
// honestly are refused, with the reason, until that is put right:
//   - one path of a multipath device: writes through its other paths reach
//     the same storage without passing this disk's queue;
//   - a disk for which the kernel keeps no I/O counters (queue/iostats = 0):
//     the trace could not be checked against them.
func (t *Tracker) Add(name string) error {
	t.mu.Lock()
	old, ok := t.disks[name]
	t.mu.Unlock()
	var carry uint64
	anew := ""
	if ok {
		// Is it still the device that was registered? A RAID set that was
		// stopped and put together again (also under another number, so
		// that this name now means another set) is a new device to the
		// kernel: its trace starts here, with nothing known about before.
		if anew = t.otherNow(old); anew == "" {
			// It can have been made larger since (a virtual disk, a LUN).
			// What was written behind its old end is on record like all
			// the rest, and the answers have to reach as far.
			if size, err := diskSize(filepath.Join(t.cfg.SysBlock, sysName(name))); err == nil {
				t.mu.Lock()
				old.size = size
				t.mu.Unlock()
			}
			return nil
		}
		t.mu.Lock()
		if t.disks[name] == old {
			delete(t.disks, name)
			for dev, r := range t.devs {
				if r.d == old {
					delete(t.devs, dev)
				}
			}
		}
		carry = old.cuts + 1
		t.mu.Unlock()
		t.logf("write tracking: %s is not the device that was tracked before (%s): it is tracked anew from here. This pass compares it in full; later passes read only what was written", name, anew)
	}
	t.mu.Lock()
	_, ok = t.disks[name]
	t.mu.Unlock()
	if ok {
		return nil
	}
	d, parts, err := t.probe(name)
	if err == nil {
		_, err = t.lookAbove(d)
	}
	if err != nil {
		return err
	}
	l0, err := t.lostNow()
	if err != nil {
		return fmt.Errorf("cannot read the trace buffer's statistics: %v", err)
	}
	d.cur, d.gone = &gen{own: newBitmap(t.cfg.MaxPages), gone: newDiscards(), lostStart: l0}, newDiscards()
	// Cut numbers go on from the earlier device's, so that a token of that
	// one can never name a cut of this one.
	d.cuts, d.reborn, d.rebornWhy = carry, carry, anew
	t.mu.Lock()
	t.disks[name] = d
	t.devs[d.dev] = devRef{d: d, dev: d.dev}
	for dev, start := range parts {
		t.devs[dev] = devRef{d: d, dev: dev, start: start}
	}
	t.mu.Unlock()
	t.share()
	if err := t.baseline(d); err != nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		d.broken = "its write counters cannot be read: " + err.Error()
		return errors.New(d.broken)
	}
	return nil
}

// share gives the generations of every disk their part of the memory that the
// record may take (recordMost), now that a disk has come. A generation has up to
// three sets of areas (gen); each disk has its current one, during a cut the
// next one (without carry), and the last fineCuts, and the older ones with a
// sixteenth; and up to five sets in late. One disk at a time: the reader of the
// trace waits for mu.
func (t *Tracker) share() {
	memory := uint64(0)
	for _, l := range strings.Split(readTrim(filepath.Join(t.cfg.Proc, "meminfo")), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "MemTotal:" {
			kb, _ := strconv.ParseUint(f[1], 10, 54)
			memory = kb << 10
		}
	}
	t.mu.Lock()
	var ds []*disk
	for _, d := range t.disks {
		ds = append(ds, d)
	}
	t.most = pagesEach(memory, len(ds), 16*(3+2+3*fineCuts+5)+3*(keepCuts-fineCuts))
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

// baseline begins the comparison of the trace with the kernel's write counters
// (crossCheck) for a disk that the reader knows. The counters are read a moment
// AFTER the trace's sums begin: a request whose completion event came before
// that was counted by the kernel right after that event, well within this pause.
func (t *Tracker) baseline(d *disk) error {
	inFlight, _ := writesInFlight(t.cfg.SysBlock, d.name)
	each, err := strconv.ParseUint(readTrim(filepath.Join(t.cfg.SysBlock, sysName(d.name), "queue", "max_sectors_kb")), 10, 32)
	if err != nil {
		each = 1280
	}
	t.mu.Lock()
	d.onWay = inFlight*each*2 + 8192 // and 4 MiB that came just then
	d.bioSum, d.remapSum, d.bioCut, d.rqSum = 0, 0, 0, 0
	t.mu.Unlock()
	t.settle(d.name)
	s0, err := readStat(t.cfg.SysBlock, d.name)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if s0 >= d.statLast { // else another device has this name: the cut says so
		d.stat0, d.statLast = s0, s0
	}
	return nil
}

// otherNow says why the device under a registered disk's name is no longer
// the one that was registered ("" = it is, as far as the kernel tells).
func (t *Tracker) otherNow(d *disk) string {
	t.mu.Lock()
	replaced, broken, dev0, seq0, id0, stat0 := d.replaced, d.broken, d.dev, d.seq, d.id, d.statLast
	t.mu.Unlock()
	if replaced != "" {
		return replaced
	}
	if broken != "" {
		return "" // not believed for another reason: stays that way
	}
	sys := filepath.Join(t.cfg.SysBlock, sysName(d.name))
	dev, err := readDev(filepath.Join(sys, "dev"))
	if err != nil {
		return "" // gone right now: the cut says so
	}
	if dev != dev0 {
		return "another device has this name now"
	}
	if seq := readTrim(filepath.Join(sys, "diskseq")); seq0 != "" && seq != "" && seq != seq0 {
		return "it was stopped and set up again since the last pass"
	}
	if id := identity(sys); id0 != "" && id != "" && id != id0 {
		return "another disk has this name now"
	}
	if s, err := readStat(t.cfg.SysBlock, d.name); err == nil && s < stat0 {
		return wentBackwards
	}
	return ""
}

// settle is the pause before the baseline. A disk without request events
// (md, device-mapper) is counted by current kernels when a write is DONE,
// while the trace sees it when it is handed over: a write on its way when
// the disk was registered is in the kernel's count and never in the
// trace's. On a busy software RAID such writes take longer than the fixed
// pause (seen on the lab, kernel 6.8, a RAID 5 under LVM and a partitioned
// RAID 1: 1.5 MiB and 28 KiB arrived after it, and the cross-check dropped
// two healthy disks, so they were compared in full). So, when writes were
// on their way at the registration, wait until the kernel has finished at
// least as many as there were then (or none is on its way), SettleMax at
// most. A write that still outlasts this raises the same false alarm as
// before: tracking stops for the disk, never a wrong answer. The wait also
// keeps the first read of the copy behind those writes.
func (t *Tracker) settle(name string) {
	n0, ok := writesInFlight(t.cfg.SysBlock, name)
	w0, err := writesDone(t.cfg.SysBlock, name)
	time.Sleep(t.cfg.Settle)
	if !ok || err != nil || n0 == 0 {
		return
	}
	step := t.cfg.Settle / 4
	if step < time.Millisecond {
		step = time.Millisecond
	}
	for end := time.Now().Add(t.cfg.SettleMax); time.Now().Before(end); time.Sleep(step) {
		if n, ok := writesInFlight(t.cfg.SysBlock, name); ok && n == 0 {
			return
		}
		if w, err := writesDone(t.cfg.SysBlock, name); err != nil || w-w0 >= n0 {
			return
		}
	}
	t.cfg.Logf("write tracking: %s: %d write(s) were on their way when tracking began and the disk never stood still within %s; its counters are taken as they are", name, n0, t.cfg.SettleMax)
}

// writesDone: how many writes the kernel has finished on the disk (field 5
// of its stat file).
func writesDone(sysBlock, name string) (uint64, error) {
	f := strings.Fields(readTrim(filepath.Join(sysBlock, sysName(name), "stat")))
	if len(f) < 11 {
		return 0, errors.New("unexpected format of the stat file")
	}
	return strconv.ParseUint(f[4], 10, 64)
}

// diskSize: how many bytes the disk of a folder of /sys/block has.
func diskSize(sys string) (int64, error) {
	n, err := strconv.ParseInt(readTrim(filepath.Join(sys, "size")), 10, 64)
	if err == nil && n <= 0 {
		err = errors.New("it has no size")
	}
	return n * 512, err
}

func sysName(name string) string { return strings.ReplaceAll(name, "/", "!") }

// probe reads what the tracker needs to know about a disk from /sys/block:
// its device number, size and partitions, and whether it can be tracked.
func (t *Tracker) probe(name string) (*disk, map[devNum]uint64, error) {
	sys := filepath.Join(t.cfg.SysBlock, sysName(name))
	dev, err := readDev(filepath.Join(sys, "dev"))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: no device number: %v", name, err)
	}
	size, err := diskSize(sys)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: size unknown", name)
	}
	if readTrim(filepath.Join(sys, "queue", "iostats")) == "0" && !(t.k.old() && countsItself(sys)) {
		return nil, nil, fmt.Errorf("%s: the kernel keeps no I/O counters for it (queue/iostats is 0), so the trace cannot be checked", name)
	}
	parts := map[devNum]uint64{}
	ents, _ := os.ReadDir(sys)
	for _, e := range ents {
		p := filepath.Join(sys, e.Name())
		if _, err := os.Stat(filepath.Join(p, "partition")); err != nil {
			continue
		}
		pd, err := readDev(filepath.Join(p, "dev"))
		if err != nil {
			continue
		}
		start, err := strconv.ParseUint(readTrim(filepath.Join(p, "start")), 10, 64)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: start of partition %s unknown", name, e.Name())
		}
		parts[pd] = start
	}
	for _, h := range t.holders(name) {
		if strings.HasPrefix(readTrim(filepath.Join(t.cfg.SysBlock, h.name, "dm", "uuid")), "mpath-") {
			return nil, nil, fmt.Errorf("%s is one path of the multipath device %s: writes through its other paths are not seen on this disk", name, h.name)
		}
	}
	return &disk{name: name, dev: dev, size: size, seq: readTrim(filepath.Join(sys, "diskseq")), id: identity(sys)}, parts, nil
}

// identity: the number a disk gives of itself (a LUN's, a serial number), as the
// kernel read it when the disk came; "" for one without. sys is its folder of
// /sys/block: dm for a multipath device, then NVMe, SCSI, virtio.
func identity(sys string) string {
	for _, f := range []string{"dm/uuid", "wwid", "device/wwid", "device/vpd_pg83", "serial"} {
		if id := readTrim(filepath.Join(sys, f)); id != "" {
			return id
		}
	}
	return ""
}

// countsItself: on kernels without tracing instances (run on 2.6.32) queue/iostats
// is 0 for volumes and RAID sets, and yet they count what is written to them. One
// that does not is found out by its counters, which then never move (crossCheck).
func countsItself(sys string) bool {
	for _, kind := range []string{"dm", "md"} {
		if _, err := os.Stat(filepath.Join(sys, kind)); err == nil {
			return true
		}
	}
	return false
}

// holder is a device that is built on a disk, or on the partition whose
// directory part is ("": on the disk itself).
type holder struct{ name, part string }

func (t *Tracker) holders(name string) (out []holder) {
	sys := filepath.Join(t.cfg.SysBlock, sysName(name))
	parts := []string{""}
	ents, _ := os.ReadDir(sys)
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(sys, e.Name(), "partition")); err == nil {
			parts = append(parts, filepath.Join(sys, e.Name()))
		}
	}
	for _, p := range parts {
		dir := p
		if p == "" {
			dir = sys
		}
		hs, _ := os.ReadDir(filepath.Join(dir, "holders"))
		for _, e := range hs {
			out = append(out, holder{e.Name(), p})
		}
	}
	return out
}

// Most devices that are built on disks (dm, the mirroring and parity RAID sets,
// file systems with volumes of their own) give each disk a bio of their own,
// which the trace shows as it is handed over. A RAID 0 or linear set hands on the
// very bio it got, and since 4.12 the kernel does not show a bio a second time:
// on the disk below only its end is seen, and on a disk without requests of its
// own (the NVMe multipath head) nothing at all. So a final copy of the members
// of such a set was called exact while programs wrote to them (found by a review
// with a RAID 0 on Debian 11's kernel 5.10, 2026-12-24: four of five copies held
// what the set never did). What the set hands on is shown by an event of its
// own, block_bio_remap, which is recorded for such sets only. For a member that
// is a partition it is the partition's: from 4.14 on the set's names the whole
// disk, with a place that is counted from where the partition begins.

// handsOn: does this device hand on the bios it gets, and does the kernel show
// it? bcache does the first without a cache attached to it, and not the second.
func (t *Tracker) handsOn(holder string) (on, shown bool) {
	sys := filepath.Join(t.cfg.SysBlock, holder)
	switch readTrim(filepath.Join(sys, "md", "level")) {
	case "raid0", "linear":
		return true, true
	}
	return readTrim(filepath.Join(sys, "bcache", "state")) == "no cache", false
}

// lookAbove looks at what is built on the disk and has the trace show what that
// hands on. since: what was built on it since the last look. An error: writes can
// reach the disk that the trace does not show.
func (t *Tracker) lookAbove(d *disk) (since string, err error) {
	var above []devNum
	hides := ""
	for _, h := range t.holders(d.name) {
		on, shown := t.handsOn(h.name)
		if on && !shown {
			hides = h.name + " hands writes on to " + d.name + " that the kernel shows only when they are done"
		}
		if on && shown {
			from := h.part
			if from == "" {
				from = filepath.Join(t.cfg.SysBlock, h.name)
			}
			dev, err := readDev(filepath.Join(from, "dev"))
			if err != nil {
				return "", fmt.Errorf("%s: %s, which is built on it, has no device number: %v", d.name, h.name, err)
			}
			above = append(above, dev)
			if !hasDev(d.above, dev) {
				since = h.name
			}
		}
	}
	t.mu.Lock()
	d.above, d.hides = above, hides
	var all []devNum
	for _, o := range t.disks {
		for _, dev := range o.above {
			if !hasDev(all, dev) {
				all = append(all, dev)
			}
		}
	}
	for _, dev := range above {
		if !hasDev(all, dev) { // not registered yet
			all = append(all, dev)
		}
	}
	t.mu.Unlock()
	if since == "" {
		return "", nil
	}
	if err := t.k.remaps(all); err != nil {
		return since, fmt.Errorf("%s: what %s hands on to it cannot be seen here: %v", d.name, since, err)
	}
	return since, nil
}

func hasDev(l []devNum, d devNum) bool {
	for _, x := range l {
		if x == d {
			return true
		}
	}
	return false
}

func readTrim(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func readDev(p string) (devNum, error) {
	s := readTrim(p)
	mm := strings.SplitN(s, ":", 2)
	if len(mm) != 2 {
		return devNum{}, fmt.Errorf("%q is not major:minor", s)
	}
	a, err1 := strconv.ParseUint(mm[0], 10, 32)
	b, err2 := strconv.ParseUint(mm[1], 10, 32)
	if err1 != nil || err2 != nil {
		return devNum{}, fmt.Errorf("%q is not major:minor", s)
	}
	return devNum{uint32(a), uint32(b)}, nil
}

// readStat returns the sectors the kernel has written and discarded on a
// disk since boot (/sys/block/<disk>/stat: field 7, and field 14 from 4.18
// on; before 4.18 discards were counted as writes).
func readStat(sysBlock, name string) (uint64, error) {
	f := strings.Fields(readTrim(filepath.Join(sysBlock, sysName(name), "stat")))
	if len(f) < 11 {
		return 0, errors.New("unexpected format of the stat file")
	}
	w, err := strconv.ParseUint(f[6], 10, 64)
	if err != nil {
		return 0, err
	}
	if len(f) >= 15 {
		dsc, err := strconv.ParseUint(f[13], 10, 64)
		if err != nil {
			return 0, err
		}
		w += dsc
	}
	return w, nil
}

// stalls: one of the disks below dir (/sys/block/<disk>), at any depth, holds
// writes and has finished none for stallFor.
func (d *disk) stalls(dir string, now time.Time) (yes bool) {
	l, _ := os.ReadDir(filepath.Join(dir, "slaves"))
	for _, e := range l {
		p := filepath.Join(dir, "slaves", e.Name())
		if sub, _ := os.ReadDir(filepath.Join(p, "slaves")); len(sub) > 0 {
			yes = d.stalls(p, now) || yes
			continue
		}
		f, way := strings.Fields(readTrim(filepath.Join(p, "stat"))), strings.Fields(readTrim(filepath.Join(p, "inflight")))
		if len(f) < 5 || len(way) != 2 {
			continue
		}
		n, _ := strconv.ParseUint(f[4], 10, 64)
		w, known := d.below[e.Name()]
		if !known || n != w.n || way[1] == "0" {
			w = lastDone{n, now}
		}
		if d.below == nil {
			d.below = map[string]lastDone{}
		}
		d.below[e.Name()] = w
		yes = yes || now.Sub(w.since) >= stallFor
	}
	return yes
}

// writesInFlight reads /sys/block/<disk>/inflight ("<reads> <writes>").
// ok is false when the kernel does not say.
func writesInFlight(sysBlock, name string) (n uint64, ok bool) {
	f := strings.Fields(readTrim(filepath.Join(sysBlock, sysName(name), "inflight")))
	if len(f) != 2 {
		return 0, false
	}
	n, err := strconv.ParseUint(f[1], 10, 64)
	return n, err == nil
}

// ---------------------------------------------------------------------------
// Cuts and answers

// Cut ends the current generation of a disk and starts a new one. The token
// names the cut; Since(disk, token) later returns what was written after it.
func (t *Tracker) Cut(name string) (string, error) {
	toks, errs := t.CutDisks([]string{name})
	return toks[0], errs[0]
}

// CutDisks cuts several disks at the same moment (one drain for all).
//
// Every write whose trace event the kernel emitted before the call is in
// the generation that ends; every write whose event comes after the call
// returned is in the next one; a write during the call may be in both. That
// is what a pass needs: it reads the disk after the cut, so whatever was
// written before is either in what it reads or in the areas it reads, and
// whatever is written while it reads is in the next pass's answer.
//
// How (of a kernel with instances; one without tells the moment itself, by two
// marks: kernel.old): the next generation is opened first and receives events from
// then on, while the current one keeps receiving them too. Then the cut waits
// until every per-CPU buffer has given up what it held at the start (each
// buffer was empty once, or its count of read events passed what it held),
// and writes a marker into the trace. The reader closes the current
// generation at the end of the chunk of the pipe in which it finds the
// marker. Events read before that chunk ends belong to both generations,
// events after it to the next one only. If the buffers do not empty or the
// marker does not come back in time, the generation that ends is marked
// untrusted.
//
// A request-based disk's write is also seen when it completes
// (block_rq_complete), so a write that was submitted before the cut but
// reached the disk after the pass read that area is in the next generation.
// A bio-based disk (no request events: some virtual and RAID drivers, the
// NVMe multipath head) has no such event; for it the areas of the ending
// generation are carried into the next one as well, and when the kernel
// says that writes are in flight at the cut, also what had been carried
// into the ending one.
func (t *Tracker) CutDisks(names []string) ([]string, []error) {
	t.cutMu.Lock()
	defer t.cutMu.Unlock()
	if t.k.old() {
		// What is lost by now belongs to what was before: found in the cut itself, it
		// would count for both sides, and two copies would compare whole disks.
		t.readUp(t.cfg.DrainTimeout)
	}
	toks, errs, _, _ := t.cut(names, false, true)
	return toks, errs
}

// readUp has the trace read empty before a cut, so that hardly a write from
// before the cut's moment is taken for one after it as well.
func (t *Tracker) readUp(most time.Duration) {
	m := t.nextMark()
	if t.k.mark(t.markMsg(m)) == nil {
		t.waitMark(m, time.Now().Add(most))
	}
}

// Stepped is what Step says of one disk.
type Stepped struct {
	Token string    // names this step ("" = the disk is no longer tracked)
	At    time.Time // the step's moment, the same for every disk
	// Written: what must be read again to have the disk as it was at At:
	// the areas of writes that were handed to the disk or finished since the
	// earlier cut, or that may have been on their way at it.
	Written []transfer.Extent
	// Begun: of these, the areas of writes handed to the disk since, and with
	// them what was discarded since, which need not be read again. An area
	// that was read after the earlier cut and is not among them still held,
	// when it was read, what it held at that cut: a write that was on its
	// way at that moment may have reached the disk or not, as in a power
	// failure.
	Begun []transfer.Extent
	// Unseen: why writes can have begun that are not in Begun ("": none).
	Unseen string
	// Late and Soon: what was written while places were read right before and right after
	// At (wintrack.Stepped). Only steps on Windows take so long that this is done
	// (transfer.Looker).
	Late, Soon [][]transfer.Extent
	Err        error // what was written is not known
}

// Step is a cut that says at once what was written since an earlier one:
// since[i] is the token of a cut of names[i]. It is made for a final copy
// that reads again what was written while it read, until nothing is
// (transfer.Settler), so steps follow each other within milliseconds:
//   - the trace is read empty before the cut's moment, so that hardly a
//     write from before it is taken for one that began after it (a kernel
//     without instances tells the moment itself, however much lies before it);
//   - nor is one that comes during the cut, which is why only the CPUs that
//     have recorded anything are looked at then. A kernel knows many more: a
//     virtual machine of 12 was offered 192, and the looks at them took 2.6 ms
//     of every step (kernel 5.15). With a write every 1.4 ms, 6 of 1500 rounds
//     had none in them, and 1106 without those looks. When another CPU joins
//     just then, the cut is made again;
//   - steps in a row are kept as one generation, so the cuts of earlier
//     copies still answer after hundreds of them.
func (t *Tracker) Step(names, since []string) []Stepped {
	t.cutMu.Lock()
	defer t.cutMu.Unlock()
	if !t.k.old() {
		t.readUp(100 * time.Millisecond)
	}
	toks, errs, at, again := t.cut(names, true, false)
	for _, err := range errs {
		again = again && err == nil
	}
	if again {
		toks, errs, at, _ = t.cut(names, true, true)
	}
	out := make([]Stepped, len(names))
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, n := range names {
		r := &out[i]
		if r.Token, r.At, r.Err = toks[i], at, errs[i]; r.Err != nil {
			continue
		}
		w, b, err := t.since(n, since[i])
		if r.Err = err; err == nil {
			r.Written, r.Begun, r.Unseen = w.extents(t.disks[n].size), b.extents(t.disks[n].size), t.disks[n].unseen()
		}
		d := t.disks[n]
		if d == nil {
			continue
		}
		for k := len(d.hist) - 1; k > 0 && d.hist[k-1].step && d.hist[k].step; k-- {
			d.hist[k-1] = d.hist[k-1].join(d.hist[k], t.most)
			d.hist = d.hist[:k]
		}
	}
	return out
}

// join is g and the generation after it as one. A token of a cut between
// them is answered with both: too much, never too little.
func (g *gen) join(next *gen, most int) *gen {
	j := &gen{own: newBitmap(most), step: true, lostStart: g.lostStart, from: g.from, cut: next.cut, bad: g.bad}
	if j.bad == "" {
		j.bad = next.bad
	}
	for _, b := range []*bitmap{g.own, g.carry, next.own, next.carry} {
		if b != nil {
			j.own.or(b)
		}
	}
	return j
}

// cut ends the current generation of the disks (t.cutMu held); at is the
// moment from which on their writes are in the next one. With all, the buffer of
// every CPU is waited for, else of those that have recorded anything: again says
// that it was one too few, and that the cut has to be made with all.
func (t *Tracker) cut(names []string, step, all bool) (toks []string, errs []error, at time.Time, again bool) {
	toks = make([]string, len(names))
	errs = make([]error, len(names))
	// A copy begins: has something been built on a disk since the last one that
	// hands its writes on (lookAbove)?
	since, hidden := make([]string, len(names)), make([]error, len(names))
	var mounted []Mounted
	if !step {
		mounted = t.mountedNow() // before what they discard from here on
		for i, n := range names {
			t.mu.Lock()
			d := t.disks[n]
			t.mu.Unlock()
			if d != nil {
				since[i], hidden[i] = t.lookAbove(d)
			}
		}
	}
	pre, lpre, lerrPre := t.look()
	var only []bool
	if !all {
		only = haveRecorded(pre)
	}
	// The kernel's counters are read BEFORE the drain: the kernel emits a
	// request's completion event before it counts the request, so every
	// sector counted here has its event in the buffers, and the drain
	// brings all of them into the sums the counters are compared with.
	stats := make([]uint64, len(names))
	statErrs := make([]error, len(names))
	for i, n := range names {
		stats[i], statErrs[i] = readStat(t.cfg.SysBlock, n)
	}
	ds := make([]*disk, len(names))
	t.mu.Lock()
	t.markSeq++
	m := t.markSeq
	at = time.Now()
	for i, n := range names {
		d := t.disks[n]
		switch {
		case t.readerErr != nil:
			errs[i] = t.readerErr
		case t.closing:
			errs[i] = errors.New("write tracking has stopped")
		case d == nil:
			errs[i] = fmt.Errorf("%s is not tracked", n)
		case d.broken != "":
			errs[i] = fmt.Errorf("%s: %s", n, d.broken)
		default:
			ds[i] = d
			g := &gen{own: newBitmap(t.most), gone: newDiscards(), owners: mounted, lostStart: lpre}
			if step {
				g.begun, g.owners = newBitmap(t.most), d.cur.owners
			}
			if d.pending, d.opening = g, nil; t.k.old() {
				d.pending, d.opening = nil, g
			}
			d.pendingMark = m
			d.closedAt = nil
		}
	}
	t.mu.Unlock()
	why := ""
	if lerrPre != nil {
		why = "the trace buffer's statistics could not be read: " + lerrPre.Error()
	}
	if w := t.drain(m, only); why == "" {
		why = w
	}
	post, lpost, lerrPost := t.look()
	again = joined(post, only)
	// Where events are missing, the trace's sums lack them for good and the
	// kernel's counters do not: the two are compared anew from here. Until
	// 2026-12-24 that gap was taken for a kernel that hides writes, and one
	// burst of writes ended the tracking of the disk.
	holes := false
	t.mu.Lock()
	for _, d := range ds {
		if d == nil {
			continue
		}
		g := d.closedAt
		if g == nil {
			g = d.cur // the marker did not come through
		}
		g.holes = g.holes || lerrPost != nil || lpost != g.lostStart
		holes = holes || g.holes
	}
	t.mu.Unlock()
	if holes {
		t.moreRoom(ds)
		var wg sync.WaitGroup
		for i, d := range ds {
			if d == nil || !t.lastOf(d).holes {
				continue
			}
			wg.Add(1)
			go func(i int, d *disk) {
				defer wg.Done()
				if statErrs[i] = t.baseline(d); statErrs[i] == nil {
					stats[i], statErrs[i] = readStat(t.cfg.SysBlock, d.name)
				}
			}(i, d)
		}
		wg.Wait()
	}
	inflight := make([]uint64, len(names))
	inflightOK := make([]bool, len(names))
	for i, n := range names {
		inflight[i], inflightOK[i] = writesInFlight(t.cfg.SysBlock, n)
		if d := ds[i]; d != nil && d.stalls(filepath.Join(t.cfg.SysBlock, sysName(n)), time.Now()) {
			inflight[i], inflightOK[i] = inflight[i]+1, true // whatever it says of itself
		}
	}
	// gaveUp: what was discarded was given up, and is no write.
	gaveUp, asked := make([]bool, len(names)), false
	for i, d := range ds {
		if d == nil {
			continue
		}
		g := t.lastOf(d)
		t.mu.Lock()
		some := len(g.gone.pages) > 0
		t.mu.Unlock()
		if some && !asked {
			mounted, asked = t.mountedNow(), true
		}
		gaveUp[i] = some && !t.promisesZeros(d.name) && stillOwn(d.name, g.owners, mounted)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	for i, d := range ds {
		if d == nil {
			continue
		}
		if d.opening != nil {
			d.pending, d.opening = d.opening, nil
		}
		if d.pending != nil {
			// The marker did not come through: switch here.
			d.closedAt, d.cur, d.pending = d.cur, d.pending, nil
		}
		g := d.closedAt
		d.closedAt = nil
		g.from = d.cuts
		d.cuts++
		g.cut, g.step = d.cuts, step
		switch {
		case why != "":
			g.bad = why
		case lerrPost != nil:
			g.bad = "the trace buffer's statistics could not be read: " + lerrPost.Error()
		case lpost != g.lostStart && t.k.old():
			g.bad = "the kernel did not show every write during it: more was written than the agent got to read while the CPUs were busy, or a CPU was switched on"
		case lpost != g.lostStart:
			g.bad = fmt.Sprintf("the kernel lost %d trace event(s) during it: more was written than the agent got to read while the CPUs were busy", lpost-g.lostStart)
		case g.holes:
			g.bad = "the kernel's trace buffer was made larger during it"
		case since[i] != "" && !d.sawRQ:
			g.bad = since[i] + " was built on it, and the kernel did not show what that handed on to it"
		case t.readerErr != nil:
			g.bad = t.readerErr.Error()
		}
		if g.bad != "" {
			said := "what was written before this pass is not known (%s); this pass compares the whole disk"
			if step {
				said = "what was written while the final copy read is not known (%s); the next copy compares the whole disk"
			}
			t.logf("write tracking: %s: "+said, d.name, g.bad)
		}
		if statErrs[i] != nil {
			d.broken = "its write counters cannot be read: " + statErrs[i].Error()
			d.replaced = d.broken // gone at this moment: tried anew when it is back
		} else if hidden[i] != nil {
			d.broken = hidden[i].Error()
		} else {
			// again: the kernel counts writes whose events lie in the buffer that
			// was not waited for. The cut with all compares.
			d.broken = crossCheck(d, stats[i], why == "" && !g.holes && !again, inflightOK[i] && inflight[i] > 0)
			if d.broken == wentBackwards {
				d.replaced = d.broken // a new device under this name
			}
		}
		if d.replaced != "" {
			t.logf("write tracking: %s: what was written before this pass is not known (%s)", d.name, d.replaced)
			errs[i] = &Replaced{Name: d.name, Why: d.replaced}
			continue
		}
		if d.broken != "" {
			t.logf("write tracking: %s is no longer tracked: %s", d.name, d.broken)
			errs[i] = fmt.Errorf("%s: %s", d.name, d.broken)
			continue
		}
		d.statLast = stats[i]
		d.bioCut = d.handed()
		d.discardsEnd(g, gaveUp[i])
		if !d.sawRQ {
			now := time.Now()
			late := []lateGen{{now, now, g.own, g.holes}}
			for i, l := range d.late {
				switch {
				case now.Sub(l.end) >= lateFor:
				case i == 0 && now.Sub(l.first) < lateFor/4:
					both := newBitmap(t.most)
					both.or(l.own)
					both.or(g.own)
					late[0] = lateGen{l.first, now, both, l.holes || g.holes}
				default:
					late = append(late, l)
				}
			}
			d.late = late
			c := newBitmap(t.most)
			for _, l := range late {
				c.or(l.own)
				if l.holes {
					// A write that is missing in it may not have reached the
					// disk yet when its place is read after this cut.
					d.cur.bad = "the kernel lost trace events shortly before it, perhaps of writes that were still on their way"
				}
			}
			if (!inflightOK[i] || inflight[i] > 0) && g.carry != nil {
				c.or(g.carry)
			}
			d.cur.carry = c
		} else {
			d.late = nil
		}
		d.hist = append(d.hist, g)
		if len(d.hist) > keepCuts {
			d.hist = append([]*gen(nil), d.hist[len(d.hist)-keepCuts:]...)
		}
		d.fit(t.most)
		toks[i] = t.token(d, g.cut)
	}
	return toks, errs, at, again
}

// crossCheck compares the trace with the kernel's own accounting of a disk
// (t.mu held) and returns why the trace cannot be believed, or "".
//
// Since the baseline, the sectors of non-read events the trace saw must be at
// least what the kernel counts as written and discarded in the same time. If
// the kernel wrote more than the trace saw, the trace misses writes on this
// kernel or this storage stack, and nothing it says about this disk is believed
// again. all: the reader has had every event of what is counted; without that
// (events were lost, or are still in the buffers) the sums say nothing.
//
// Why there is no false alarm from requests that were on their way at the
// start: the kernel counts a request's sectors when it completes, right
// after it emits block_rq_complete for it (blk_update_request; verified for
// 3.10 and current kernels). The baseline is taken after the disk was
// registered and a pause (Add), so every completion counted after the
// baseline had its completion event after the registration, and the
// completion events carry the completed sectors (3.10 even carries all
// sectors still left in the request, which only adds). A request submitted
// before tracking began is thus in the sum of completion events, though not
// in the sum of block_bio_queue events; that is why the larger of the two
// sums is compared. For a disk without request events (bio-based), the
// kernel counts at submission on older kernels and at completion on newer
// ones; a bio submitted before the registration and completed after the
// baseline could, in theory, raise a false alarm in the first moments. A
// false alarm only stops tracking for the disk; it never gives a wrong
// answer.
//
// A bio-based disk whose counters never move although the trace saw more
// than 1 MiB written does not count its I/O: nothing can check the trace,
// and nothing says when its writes are in flight. "Never" is judged over a
// whole interval between two cuts: the writes the trace had seen by the cut
// BEFORE this one (bioCut) have long been finished and counted by a kernel
// that counts, unless some are still shown on their way. Judged at the
// first cut, a moment after the baseline, it was a false alarm: the trace
// sees a write when it is handed over (also during the pause before the
// baseline), the kernel counts it when it is done. Seen on the lab
// (2026-12-07, kernel 6.8, two RAID 1 sets under writers, tracked anew
// after they were set up again): both were dropped 0.3 s after their new
// registration and compared in full in every later pass.
const wentBackwards = "its write counters went backwards: the device was stopped and set up again"

func crossCheck(d *disk, statNow uint64, all, inFlight bool) string {
	if statNow < d.stat0 || statNow < d.statLast {
		// The kernel's counters of one device only grow: below an earlier
		// reading, the name has another device now.
		return wentBackwards
	}
	grew := statNow - d.stat0
	seen := d.handed()
	if d.rqSum > seen {
		seen = d.rqSum
	}
	if all && seen < grew {
		return fmt.Sprintf("the kernel counts %d sectors written or discarded since tracking began, the trace saw %d: the trace misses writes on this system", grew, seen)
	}
	if !d.sawRQ && grew == 0 && d.bioCut > 2048 && !inFlight {
		return "the kernel keeps no write counters for it, so the trace cannot be checked"
	}
	return ""
}

const tokenPrefix = "linux-trace v1"

func (t *Tracker) token(d *disk, cut uint64) string {
	return fmt.Sprintf("%s|boot=%s|sess=%s|dev=%d:%d|cut=%d", tokenPrefix, t.boot, t.sess, d.dev.major, d.dev.minor, cut)
}

// Since returns the areas of a disk written from the cut named by token
// until the most recent cut, without what a mounted file system only discarded
// (discard.go). An error means "not known": the token is from
// another boot or another run of this process, too old, or a generation in
// between cannot be trusted.
func (t *Tracker) Since(name, token string) ([]transfer.Extent, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	w, _, err := t.since(name, token)
	if err != nil {
		return nil, err
	}
	if len(w.pages) == 0 {
		return []transfer.Extent{}, nil
	}
	return w.extents(t.disks[name].size), nil
}

// since is Since (t.mu held), and apart what of it was handed to the disk
// after that cut, as far as the generations were opened by a Step.
func (t *Tracker) since(name, token string) (written, begun *bitmap, err error) {
	written, begun = newBitmap(t.cfg.MaxPages), newBitmap(t.cfg.MaxPages)
	f := strings.Split(token, "|")
	if len(f) != 5 || f[0] != tokenPrefix {
		return nil, nil, errors.New("not a write-tracking token of this program")
	}
	if f[1] != "boot="+t.boot {
		return nil, nil, errors.New("the token is from before the machine restarted")
	}
	if f[2] != "sess="+t.sess {
		return nil, nil, errors.New("the token is from an earlier run of the program: what was written in between is not known")
	}
	cut, err := strconv.ParseUint(strings.TrimPrefix(f[4], "cut="), 10, 64)
	if err != nil || !strings.HasPrefix(f[4], "cut=") {
		return nil, nil, errors.New("malformed write-tracking token")
	}
	if t.readerErr != nil {
		return nil, nil, t.readerErr
	}
	if t.closing {
		return nil, nil, errors.New("write tracking has stopped")
	}
	d := t.disks[name]
	if d == nil {
		return nil, nil, fmt.Errorf("%s is not tracked", name)
	}
	if f[3] != fmt.Sprintf("dev=%d:%d", d.dev.major, d.dev.minor) {
		return nil, nil, errors.New("that pass read this disk from another device: the system has given it another name since")
	}
	if d.broken != "" {
		return nil, nil, errors.New(d.broken)
	}
	if d.reborn > 0 && cut <= d.reborn {
		return nil, nil, fmt.Errorf("%s is not the device that pass read, %s; what was written before is not known for it", name, d.rebornWhy)
	}
	if cut > d.cuts {
		return nil, nil, errors.New("the token names a cut that has not happened")
	}
	if cut == d.cuts {
		return written, begun, nil
	}
	if len(d.hist) == 0 || d.hist[0].from > cut {
		return nil, nil, errors.New("the token is too old: what was written since is no longer kept")
	}
	for _, g := range d.hist {
		if g.cut <= cut {
			continue
		}
		if g.bad != "" {
			return nil, nil, errors.New(g.bad)
		}
		written.or(g.own)
		if g.carry != nil {
			written.or(g.carry)
		}
		if g.begun != nil {
			begun.or(g.begun)
		} else {
			begun.or(g.own)
		}
	}
	for _, b := range []*bitmap{written, begun} {
		for b.runs() > maxExtents {
			b.coarser()
		}
	}
	return written, begun, nil
}

// drain waits until the events emitted before it began have been read and
// the reader has processed marker m (see CutDisks). It returns why it
// failed, or "". On a machine whose CPUs are all busy the reader can need long
// for what a burst of writes left: it is waited for as long as it gets on, and
// given up when it read nothing for DrainTimeout, or after twelve times that. A
// record given up costs a compare of whole disks, and a final copy its end.
// only: the CPUs whose buffers can hold any (nil: all).
func (t *Tracker) drain(m uint64, only []bool) string {
	begin := time.Now()
	moved, stuck := begin, "" // when the reader was last seen to get on; what it still has before it
	s0, err := t.k.cpuStats(only)
	if err != nil {
		return "the trace buffer's statistics could not be read: " + err.Error()
	}
	late := func() bool {
		return time.Since(moved) > t.cfg.DrainTimeout || time.Since(begin) > 12*t.cfg.DrainTimeout
	}
	done, last, s := make([]bool, len(s0)), s0, s0
	for wait := 100 * time.Microsecond; ; {
		if len(s) != len(s0) {
			return "the number of CPUs changed"
		}
		all := true
		for c := range s0 {
			if s[c].read != last[c].read || s[c].entries < last[c].entries {
				moved = time.Now()
			}
			if done[c] {
				continue
			}
			if s[c].entries == 0 || (s0[c].haveRead && s[c].haveRead && s[c].read >= s0[c].read+s0[c].entries) {
				done[c] = true
				continue
			}
			if all {
				stuck = fmt.Sprintf("CPU %d had %d events to read, and %d have been read since", c, s0[c].entries, s[c].read-s0[c].read)
			}
			all = false
		}
		last = s
		if all {
			break
		}
		if late() {
			return fmt.Sprintf("the trace was not read empty within %s: %s", time.Since(begin).Round(time.Second), stuck)
		}
		time.Sleep(wait)
		if wait *= 2; wait > 5*time.Millisecond {
			wait = 5 * time.Millisecond
		}
		if s, err = t.k.cpuStats(only); err != nil {
			return "the trace buffer's statistics could not be read: " + err.Error()
		}
	}
	marks := []string{t.markMsg(m)}
	if t.k.old() {
		marks = []string{t.open + strconv.FormatUint(m, 10), t.markMsg(m)}
	}
	if err := t.k.mark(marks...); err != nil {
		return "the drain marker could not be written: " + err.Error()
	}
	for moved = time.Now(); !t.waitMark(m, time.Now().Add(t.cfg.DrainTimeout/10)); {
		if s, err := t.k.cpuStats(only); err == nil && len(s) == len(last) {
			for c := range s {
				if s[c].read != last[c].read || s[c].entries < last[c].entries {
					moved = time.Now()
				}
			}
			last = s
		}
		if t.gone() || late() {
			return "the drain marker did not come back within " + time.Since(begin).Round(time.Second).String()
		}
	}
	return ""
}

// gone: nobody reads the trace any more.
func (t *Tracker) gone() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.readerErr != nil || t.closing
}

// Close stops the reader, disables the events and removes the instance.
func (t *Tracker) Close() error {
	t.mu.Lock()
	if t.closing {
		t.mu.Unlock()
		return nil
	}
	t.closing = true
	t.cond.Broadcast()
	t.mu.Unlock()
	t.k.mark("hcimig-stop " + t.sess) // wakes the reader
	select {
	case <-t.readerDone:
	case <-time.After(2 * time.Second):
	}
	return t.k.close()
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
func (t *Tracker) Describe() string { return t.k.describe() }
