// Package track records, on a running Linux system, which areas of a whole
// disk are written between two copy passes, so that a later pass (above all
// the cutover's final pass) reads only those areas instead of the whole disk.
// It is the counterpart of VMware's changed-block tracking for an agent that
// runs inside the machine (transfer.ChangeTracker).
//
// It uses only what the kernel ships with: the block layer's trace events,
// read from a private tracing instance in tracefs. No kernel module is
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
	// BufferKB is the trace buffer per CPU; 0 = 8 MiB, less on machines
	// with many CPUs so that the whole stays at about 64 MiB.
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
	Logf      func(format string, args ...interface{})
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
	return c
}

// keepCuts is the number of generations kept per disk: a pass asks with the
// token of the pass before it, so two would do; the rest covers passes that
// were opened and abandoned in between.
const keepCuts = 8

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
	pipe() io.Reader              // the instance's trace_pipe
	mark(msg string) error        // write to the instance's trace_marker
	cpuStats() ([]cpuStat, error) // per_cpu/cpu*/stats
	close() error                 // disable the events, remove the instance
	describe() string             // for the log: where, which filter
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
	carry     *bitmap // areas of the generation before, still possibly in flight at the cut (see Cut)
	lostStart uint64  // the lost-event count when the generation began
	cut       uint64  // the number of the cut that ended it
	bad       string  // why it cannot be trusted; "" = trusted
}

type disk struct {
	name        string
	dev         devNum
	size        int64
	cur         *gen // receiving events
	pending     *gen // during a cut: the generation that follows, also receiving events
	pendingMark uint64
	closedAt    *gen // set by the reader when it switches at the marker
	hist        []*gen
	cuts        uint64
	bioSum      uint64 // sectors of non-read block_bio_queue events since Add
	bioCut      uint64 // bioSum at the last cut that was believed (0 until the first)
	rqSum       uint64 // sectors of non-read block_rq_complete events since Add
	sawRQ       bool   // the disk produced block_rq_complete events: it is request-based
	viaPart     uint64 // events that named a partition instead of the whole disk
	stat0       uint64 // sectors written + discarded at Add (kernel counters)
	statLast    uint64 // the same at the last reading that was believed (Add, a cut)
	broken      string // why this disk is no longer tracked; "" = fine
	// seq: the kernel's number of this very device (/sys/block/<disk>/diskseq,
	// 5.15 and newer; "" where the kernel has none). A device that is
	// stopped and set up again under the same name gets a new one.
	seq string
	// replaced: the device under this name is no longer the one that was
	// registered (why). Such a disk is registered anew at the next Add;
	// a disk whose trace cannot be believed never is.
	replaced string
	// reborn: the registration replaced an earlier one of this name; cuts
	// up to this number belong to the earlier device. rebornWhy: why.
	reborn    uint64
	rebornWhy string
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

	cutMu sync.Mutex // one cut at a time

	mu         sync.Mutex
	cond       *sync.Cond
	disks      map[string]*disk
	refused    map[string]error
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
		disks: map[string]*disk{}, refused: map[string]error{}, devs: map[devNum]devRef{}, readerDone: make(chan struct{})}
	t.tag = "hcimig-drain " + t.sess + " "
	t.cond = sync.NewCond(&t.mu)
	go t.read()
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
	if i := strings.Index(s, t.tag); i >= 0 {
		f := strings.Fields(s[i+len(t.tag):])
		if len(f) > 0 {
			if m, err := strconv.ParseUint(f[0], 10, 64); err == nil {
				return m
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
	if ref.dev != d.dev {
		d.viaPart++
	}
	switch ev.kind {
	case kindBioQueue:
		d.bioSum += ev.sectors
	case kindRqComplete:
		d.rqSum += ev.sectors
		d.sawRQ = true
	}
	if ev.sectors == 0 {
		return 0
	}
	off, n := (ev.sector+ref.start)*512, ev.sectors*512
	d.cur.own.mark(off, n)
	if d.pending != nil {
		d.pending.own.mark(off, n)
	}
	return 0
}

// lostNow is a count that grows whenever the kernel lost trace events or we
// could not read one: the per-CPU counters of overwritten and dropped events
// and the "[LOST n EVENTS]" lines of the pipe. Only its changes matter.
func (t *Tracker) lostNow() (uint64, error) {
	st, err := t.k.cpuStats()
	if err != nil {
		return 0, err
	}
	var n uint64
	for _, c := range st {
		n += c.lost
	}
	t.mu.Lock()
	n += t.lostLines
	t.mu.Unlock()
	return n, nil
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
		return errors.New("the tracing instance's pipe delivered nothing within " + timeout.String())
	}
	return nil
}

// ---------------------------------------------------------------------------
// Disks

// Add starts tracking a whole disk (its name in /sys/block, "/" for "!").
// Adding a disk again does nothing. Disks that cannot be tracked honestly
// are refused, with the reason:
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
	if _, ok := t.disks[name]; ok {
		t.mu.Unlock()
		return nil
	}
	if err := t.refused[name]; err != nil {
		t.mu.Unlock()
		return err
	}
	t.mu.Unlock()
	d, parts, err := t.probe(name)
	if err != nil {
		t.mu.Lock()
		t.refused[name] = err
		t.mu.Unlock()
		return err
	}
	l0, err := t.lostNow()
	if err != nil {
		return fmt.Errorf("cannot read the trace buffer's statistics: %v", err)
	}
	d.cur = &gen{own: newBitmap(), lostStart: l0}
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
	// The baseline of the kernel's write counters is taken a moment AFTER
	// the disk is registered with the reader (see crossCheck): a request
	// whose completion event came before the registration was counted by
	// the kernel right after that event, well within this pause.
	t.settle(name)
	s0, err := readStat(t.cfg.SysBlock, name)
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		d.broken = "its write counters cannot be read: " + err.Error()
		return errors.New(d.broken)
	}
	d.stat0, d.statLast = s0, s0
	return nil
}

// otherNow says why the device under a registered disk's name is no longer
// the one that was registered ("" = it is, as far as the kernel tells).
func (t *Tracker) otherNow(d *disk) string {
	t.mu.Lock()
	replaced, broken, dev0, seq0, stat0 := d.replaced, d.broken, d.dev, d.seq, d.statLast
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

func sysName(name string) string { return strings.ReplaceAll(name, "/", "!") }

// probe reads what the tracker needs to know about a disk from /sys/block:
// its device number, size and partitions, and whether it can be tracked.
func (t *Tracker) probe(name string) (*disk, map[devNum]uint64, error) {
	sys := filepath.Join(t.cfg.SysBlock, sysName(name))
	dev, err := readDev(filepath.Join(sys, "dev"))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: no device number: %v", name, err)
	}
	sectors, err := strconv.ParseInt(readTrim(filepath.Join(sys, "size")), 10, 64)
	if err != nil || sectors <= 0 {
		return nil, nil, fmt.Errorf("%s: size unknown", name)
	}
	if readTrim(filepath.Join(sys, "queue", "iostats")) == "0" {
		return nil, nil, fmt.Errorf("%s: the kernel keeps no I/O counters for it (queue/iostats is 0), so the trace cannot be checked", name)
	}
	parts := map[devNum]uint64{}
	holders := []string{filepath.Join(sys, "holders")}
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
		holders = append(holders, filepath.Join(p, "holders"))
	}
	for _, h := range holders {
		hs, _ := os.ReadDir(h)
		for _, e := range hs {
			if strings.HasPrefix(readTrim(filepath.Join(t.cfg.SysBlock, e.Name(), "dm", "uuid")), "mpath-") {
				return nil, nil, fmt.Errorf("%s is one path of the multipath device %s: writes through its other paths are not seen on this disk", name, e.Name())
			}
		}
	}
	return &disk{name: name, dev: dev, size: sectors * 512, seq: readTrim(filepath.Join(sys, "diskseq"))}, parts, nil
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
// How: the next generation is opened first and receives events from then
// on, while the current one keeps receiving them too. Then the cut waits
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
	toks := make([]string, len(names))
	errs := make([]error, len(names))
	lpre, lerrPre := t.lostNow()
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
			d.pending = &gen{own: newBitmap(), lostStart: lpre}
			d.pendingMark = m
			d.closedAt = nil
		}
	}
	t.mu.Unlock()
	why := ""
	if lerrPre != nil {
		why = "the trace buffer's statistics could not be read: " + lerrPre.Error()
	}
	if w := t.drain(m); why == "" {
		why = w
	}
	lpost, lerrPost := t.lostNow()
	inflight := make([]uint64, len(names))
	inflightOK := make([]bool, len(names))
	for i, n := range names {
		inflight[i], inflightOK[i] = writesInFlight(t.cfg.SysBlock, n)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	for i, d := range ds {
		if d == nil {
			continue
		}
		if d.pending != nil {
			// The marker did not come through: switch here.
			d.closedAt, d.cur, d.pending = d.cur, d.pending, nil
		}
		g := d.closedAt
		d.closedAt = nil
		d.cuts++
		g.cut = d.cuts
		switch {
		case why != "":
			g.bad = why
		case lerrPost != nil:
			g.bad = "the trace buffer's statistics could not be read: " + lerrPost.Error()
		case lpost != g.lostStart:
			g.bad = fmt.Sprintf("the kernel lost %d trace event(s) during it", lpost-g.lostStart)
		case t.readerErr != nil:
			g.bad = t.readerErr.Error()
		}
		if g.bad != "" {
			t.logf("write tracking: %s: what was written before this pass is not known (%s); the next pass compares the whole disk", d.name, g.bad)
		}
		if statErrs[i] != nil {
			d.broken = "its write counters cannot be read: " + statErrs[i].Error()
			d.replaced = d.broken // gone at this moment: tried anew when it is back
		} else {
			d.broken = crossCheck(d, stats[i], inflightOK[i] && inflight[i] > 0)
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
		d.bioCut = d.bioSum
		if !d.sawRQ {
			c := newBitmap()
			c.or(g.own)
			if (!inflightOK[i] || inflight[i] > 0) && g.carry != nil {
				c.or(g.carry)
			}
			d.cur.carry = c
		}
		d.hist = append(d.hist, g)
		if len(d.hist) > keepCuts {
			d.hist = append([]*gen(nil), d.hist[len(d.hist)-keepCuts:]...)
		}
		toks[i] = t.token(d, g.cut)
	}
	return toks, errs
}

// crossCheck compares the trace with the kernel's own accounting of a disk
// (t.mu held) and returns why the trace cannot be believed, or "".
//
// Since the disk was added, the sectors of non-read events the trace saw
// must be at least what the kernel counts as written and discarded in the
// same time. If the kernel wrote more than the trace saw, the trace misses
// writes on this kernel or this storage stack, and nothing it says about
// this disk is believed again.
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

func crossCheck(d *disk, statNow uint64, inFlight bool) string {
	if statNow < d.stat0 || statNow < d.statLast {
		// The kernel's counters of one device only grow: below an earlier
		// reading, the name has another device now.
		return wentBackwards
	}
	grew := statNow - d.stat0
	seen := d.bioSum
	if d.rqSum > seen {
		seen = d.rqSum
	}
	if seen < grew {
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
// until the most recent cut. An error means "not known": the token is from
// another boot or another run of this process, too old, or a generation in
// between cannot be trusted.
func (t *Tracker) Since(name, token string) ([]transfer.Extent, error) {
	f := strings.Split(token, "|")
	if len(f) != 5 || f[0] != tokenPrefix {
		return nil, errors.New("not a write-tracking token of this program")
	}
	if f[1] != "boot="+t.boot {
		return nil, errors.New("the token is from before the machine restarted")
	}
	if f[2] != "sess="+t.sess {
		return nil, errors.New("the token is from an earlier run of the program: what was written in between is not known")
	}
	cut, err := strconv.ParseUint(strings.TrimPrefix(f[4], "cut="), 10, 64)
	if err != nil || !strings.HasPrefix(f[4], "cut=") {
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
	d := t.disks[name]
	if d == nil {
		return nil, fmt.Errorf("%s is not tracked", name)
	}
	if f[3] != fmt.Sprintf("dev=%d:%d", d.dev.major, d.dev.minor) {
		return nil, errors.New("that pass read this disk from another device: the system has given it another name since")
	}
	if d.broken != "" {
		return nil, errors.New(d.broken)
	}
	if d.reborn > 0 && cut <= d.reborn {
		return nil, fmt.Errorf("%s is not the device that pass read, %s; what was written before is not known for it", name, d.rebornWhy)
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
		if g.carry != nil {
			u.or(g.carry)
		}
	}
	return u.extents(d.size), nil
}

// drain waits until the events emitted before it began have been read and
// the reader has processed marker m (see CutDisks). It returns why it
// failed, or "".
func (t *Tracker) drain(m uint64) string {
	deadline := time.Now().Add(t.cfg.DrainTimeout)
	s0, err := t.k.cpuStats()
	if err != nil {
		return "the trace buffer's statistics could not be read: " + err.Error()
	}
	done := make([]bool, len(s0))
	for {
		s, err := t.k.cpuStats()
		if err != nil {
			return "the trace buffer's statistics could not be read: " + err.Error()
		}
		if len(s) != len(s0) {
			return "the number of CPUs changed"
		}
		all := true
		for c := range s0 {
			if done[c] {
				continue
			}
			if s[c].entries == 0 || (s0[c].haveRead && s[c].haveRead && s[c].read >= s0[c].read+s0[c].entries) {
				done[c] = true
				continue
			}
			all = false
		}
		if all {
			break
		}
		if time.Now().After(deadline) {
			return "the trace was not read empty within " + t.cfg.DrainTimeout.String()
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := t.k.mark(t.markMsg(m)); err != nil {
		return "the drain marker could not be written: " + err.Error()
	}
	if !t.waitMark(m, deadline) {
		return "the drain marker did not come back within " + t.cfg.DrainTimeout.String()
	}
	return ""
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

// Describe says, for the log, what the tracker uses.
func (t *Tracker) Describe() string { return t.k.describe() }
