package transfer

import (
	"bytes"
	"compress/flate"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

func jsonUnmarshal(p []byte, v interface{}) error { return json.Unmarshal(p, v) }

// FinalizeFunc adapts the copied guest to its new hardware. It runs on the
// receiver after the last block of a final pass is on disk.
type FinalizeFunc func(m *inventory.Machine, targets []TargetInfo, opts map[string]string) (log string, err error)

// Receiver writes incoming disks. It remembers the hash of every block it
// holds, so a later pass or a resumed pass starts without re-reading.
type Receiver struct {
	dropped  sync.Map // *proto.Conn: closed by a person's stop (MarkDropped)
	Disks    []TargetDisk
	OnUSB    []DiskRef // disks on USB that nobody chose: not among Disks, not written to (receiver.ListAllDisks)
	Workers  int
	Finalize FinalizeFunc
	// FinalizeT, when set, is used instead of Finalize and records its
	// sub-steps in the given logger.
	FinalizeT func(tl *trace.Logger, m *inventory.Machine, targets []TargetInfo, opts map[string]string) (log string, err error)
	// BeforeDone runs after a final pass was finalized and before the
	// sender is told the pass is done (the manager then switches the VM to
	// its own disk and this machine's memory is lost): flush the logs here.
	BeforeDone func(tl *trace.Logger)
	// Look, when set, reads what the system on the disks is used for
	// (inventory/roles.go) without writing to them: after a pass that is
	// not final, ended well on every disk, and asked for it (LookOption).
	// No pass writes meanwhile (the session is held). nil, or an error:
	// the pass is answered without it; a look never fails a pass.
	Look  func(tl *trace.Logger, targets []TargetInfo) (*inventory.GuestLook, error)
	Logf  func(format string, args ...interface{})
	older bool // for tests: a receiver from before Msg.Again, Msg.Asked, Msg.Parts and Msg.Open
	whole bool // for tests: one from before Msg.Ahead

	session sync.Mutex // one sender at a time
	// lastFinal is the answer of the last final pass whose guest adaptation
	// ran; a resumed final pass gets it instead of adapting again. Any
	// other session clears it (its blocks change the disks).
	lastFinal *Msg
	// lastFinalID: the final pass (Msg.FinalID) lastFinal answers.
	lastFinalID string
	// seal names the last pass that ended well, while nothing has written
	// to the disks since (see PassMemo). Guarded by mu.
	seal   string
	since  sinceGood // what copies that did not end wrote after it; under session
	former sinceGood // the good copy before it, and what it wrote itself (answerLost); under session
	run    string    // see Status.Run
	mu     sync.Mutex
	on     *proto.Conn // of the session that runs (endDead); under mu
	onPass int         // the number of its copy; under mu
	// over: the copies of overJob up to this number are over (passover.go);
	// refused: the one that was refused last. Under mu.
	over, refused int
	overJob       string
	tables        map[string]*table
	status        Status
	// blank: new disks that were called empty before they were read
	// (blank.go); writing: how many frames wait for the disks or are being
	// written.
	blank   blankCheck
	writing int32
}

// Status is a snapshot for the console and the manager.
type Status struct {
	Phase     string             `json:"phase"` // idle | syncing | finalizing | finalized | failed
	Machine   *inventory.Machine `json:"machine,omitempty"`
	Disk      int                `json:"disk"`
	Disks     int                `json:"disks"`
	Written   int64              `json:"written"` // bytes written, all disks, moves with every block
	Hashed    int64              `json:"hashed"`
	Passes    int                `json:"passes"`
	LastError string             `json:"last_error,omitempty"`
	Finalized bool               `json:"finalized"`
	Log       string             `json:"finalize_log,omitempty"`
	Updated   time.Time          `json:"updated"`
	// Run names this run of the receiving program: it changes when the
	// program starts again (the VM was restarted). With the program's
	// memory its record of what is on the disks is gone, so whoever keeps
	// a PassMemo for this receiver knows from a new Run that it is void.
	Run string `json:"run,omitempty"`
	// Kept: nothing was written to the disks since the last copy that ended
	// well. Not true either after a start of this program: it does not know.
	Kept *bool `json:"kept,omitempty"`
	// Adapt: the number of the order to adapt the copied system without a copy
	// that Phase, Finalized and Log are about; 0 when they are about a copy.
	Adapt int `json:"adapt,omitempty"`
	// Guest: what the last look at the copied disks found (Receiver.Look,
	// asked for with LookOption), and when. Kept until the next look or
	// the end of this run of the program.
	Guest   *inventory.GuestLook `json:"guest,omitempty"`
	GuestAt *time.Time           `json:"guest_at,omitempty"`
	// AddrLook: the answer to the manager's last order to look again
	// whether the source's addresses answer on this machine's network
	// (internal/addrlook; the order "addr-probe").
	AddrLook *AddrLook `json:"addr_look,omitempty"`
	// Blank: what is still to be read of new disks that were called empty
	// (blank.go). nil: nothing.
	Blank *Blank `json:"blank,omitempty"`
}

// AddrLook is the answer to one repeated address look (Status.AddrLook).
type AddrLook struct {
	// ID names the order, so that an answer is never taken for another's.
	ID string `json:"id"`
	// Result is the text of addrlook.Result (what follows "RESULT addr-probe=").
	Result string    `json:"result"`
	At     time.Time `json:"at"`
}

// SetAddrLook keeps the answer to a repeated address look in the status
// the manager reads.
func (r *Receiver) SetAddrLook(id, result string) {
	r.setStatus(func(s *Status) { s.AddrLook = &AddrLook{ID: id, Result: result, At: time.Now().UTC()} })
}

// timesMS returns where the time went so far: waiting for the sender,
// received blocks waiting for a free writer, and writing.
func (d *recvDisk) timesMS() (idle, queue, write int64) {
	return atomic.LoadInt64(&d.idleNS) / 1e6, atomic.LoadInt64(&d.queueNS) / 1e6, atomic.LoadInt64(&d.writeNS) / 1e6
}

// writeProgress notes every half minute how the writing goes (called from
// the session's own goroutine only).
func (d *recvDisk) writeProgress(force bool) {
	if !force && time.Since(d.lastProg) < 30*time.Second {
		return
	}
	d.lastProg = time.Now()
	idle, queue, write := d.timesMS()
	w := atomic.LoadInt64(&d.written)
	d.span.Progress(fmt.Sprintf("disk %d: %s written; waited %.0fs for the sender, blocks waited %.0fs for a free writer, writing took %.0fs (all writers together)",
		d.idx, human(w), float64(idle)/1000, float64(queue)/1000, float64(write)/1000),
		trace.F{"disk": d.idx, "written_bytes": w, "idle_ms": idle, "queue_ms": queue, "write_ms": write}, true)
}

// table holds what the receiver knows about one target disk.
type table struct {
	blockSize int
	size      int64 // source size the table was built for
	// hashes and known are read and changed under mu: by the writers (one
	// goroutine per frame) and by the hash answer (streamHashes).
	mu     sync.Mutex
	hashes []proto.Hash
	known  []bool
	// unsynced: the blocks written since the disk last took everything to
	// its storage (a good Sync), one bit each. A write only reaches the
	// system's cache; whether the storage took it is told by the next Sync,
	// for all of them together (synced, lost).
	unsynced []uint64
	// inflight: the last frame of each block whose write has not ended. A
	// later frame for the same block waits for it, so frames of one block
	// reach the disk in arrival order and the table keeps the hash of the
	// frame written last.
	inflight map[int64]*blockWrite
	// hashing: blocks being read from the disk for the hash answer; true
	// once a frame for the block arrived meanwhile (that read may be old
	// or torn data: the writer's hash wins).
	hashing map[int64]bool
	blank   *blankTable // nil: every block it knows was read or written
	// back: the blocks that were written, are on the storage by its word,
	// and were not read back since (readback.go).
	back      bitset
	backFresh bool // reads come from the storage; under the session's lock
	parts     writtenParts
	// sick: blocks that could not be read, and were not read since
	// (sickMost).
	sick map[int64]bool
}

// sickMost: how many blocks of a disk may be unreadable without ending a
// copy. The source sends them, because a write puts a place like that right
// (a drive takes another sector for it). A disk that does not answer at all
// is not put right by writing it.
const sickMost = 32

// unreadable keeps block b as one that cannot be read. false: there are too
// many of them.
func (t *table) unreadable(b int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.sick[b] && len(t.sick) >= sickMost {
		return false
	}
	if t.sick == nil {
		t.sick = map[int64]bool{}
	}
	t.sick[b] = true
	return true
}

// inQuestion: blocks of dev that cannot be read, and that the source has not
// sent, are to be compared by the next sender, whatever its source's record
// names. Called under the session's lock, when the hashing is over.
func (r *Receiver) inQuestion(dev TargetDisk, t *table) {
	t.mu.Lock()
	var left []int64
	for b := range t.sick {
		if !t.known[b] || t.hashes[b] == (proto.Hash{}) {
			left = append(left, b)
		}
	}
	t.mu.Unlock()
	for _, b := range left {
		r.since.note(dev.Name(), b, t.blockSize, false)
		r.setSeal("")
	}
}

// sickRest reads the blocks again that could not be read before they were
// written: a final copy's writes are not read back between copies any more.
// Called with the session's lock, when all of the copy is on the storage.
func (r *Receiver) sickRest(disks []TargetDisk) error {
	for _, dev := range disks {
		t := r.tableOf(dev)
		if t == nil || len(t.sick) == 0 {
			continue
		}
		var fe *FlushError
		if _, err := dropCache(dev); errors.As(err, &fe) {
			r.flushFailed(dev, t)
			return fmt.Errorf("write errors on %s: %w", dev.Name(), err)
		}
		buf := AlignedBuf(t.blockSize)
		for b := range t.sick {
			p, off := buf, b*int64(t.blockSize)
			if rest := t.size - off; rest < int64(len(p)) {
				p = p[:rest]
			}
			if n, err := dev.ReadAt(p, off); n < len(p) {
				return fmt.Errorf("the new VM's disk has a place that cannot be read, not even after it was written again: read %s at %d: %v. Look at the storage the new VM is on", dev.Name(), off, err)
			}
			delete(t.sick, b)
		}
	}
	return nil
}

// beginHash: block b may be read from the disk for the hash answer. While
// a frame of b is being written it waits for that write; then, when the
// table knows b (the writer's hash), it is not read: false.
func (t *table) beginHash(b int64) bool {
	for {
		t.mu.Lock()
		if w := t.inflight[b]; w != nil {
			t.mu.Unlock()
			<-w.done
			continue
		}
		if t.known[b] {
			t.mu.Unlock()
			return false
		}
		if t.hashing == nil {
			t.hashing = map[int64]bool{}
		}
		t.hashing[b] = false
		t.mu.Unlock()
		return true
	}
}

// endHash stores what was read, unless a frame for b arrived meanwhile (the
// read may be old or torn data; the writer's hash wins).
func (t *table) endHash(b int64, ok bool, h proto.Hash) {
	t.mu.Lock()
	stale := t.hashing[b]
	delete(t.hashing, b)
	if ok && !stale {
		t.hashes[b], t.known[b] = h, true
	}
	t.mu.Unlock()
}

// blockWrite is one frame's write of a block; done is closed when it ended
// (written or failed) and the table says so.
type blockWrite struct {
	done chan struct{}
	// unread: the block was called empty and nobody has read it (blank.go).
	unread bool
}

// beginWrite is called by the reader of the connection, in arrival order,
// for each data frame: it returns the earlier frame of the same block still
// being written (wait for it first) and this frame's own entry.
func (t *table) beginWrite(b int64) (prev, me *blockWrite) {
	me = &blockWrite{done: make(chan struct{})}
	t.mu.Lock()
	if t.inflight == nil {
		t.inflight = map[int64]*blockWrite{}
	}
	prev = t.inflight[b]
	t.inflight[b] = me
	if _, ok := t.hashing[b]; ok {
		t.hashing[b] = true
	}
	// The block is in flux until the write ends; a failure leaves it unknown
	// so the next pass re-reads it.
	t.known[b] = false
	t.back.clear(b)
	me.unread = t.blankWrote(b)
	t.mu.Unlock()
	return prev, me
}

// endWrite records the outcome of me (ok: the frame with hash h is on the
// disk) and lets the next frame of the block go. part: what the frame held,
// when that was not the whole block, which is then not known as a whole.
func (t *table) endWrite(b int64, me *blockWrite, ok bool, h proto.Hash, part *Extent) {
	t.mu.Lock()
	t.unsynced[b/64] |= 1 << uint(b%64)
	t.known[b] = false
	switch {
	case ok && part != nil:
		t.parts.add(b, *part, h)
	case ok:
		t.hashes[b], t.known[b] = h, true
		t.parts.drop(b)
	default:
		t.parts.drop(b)
	}
	if t.inflight[b] == me {
		delete(t.inflight, b)
	}
	t.mu.Unlock()
	close(me.done)
}

// synced: a good Sync, with no write under way: what was written is on the
// storage.
func (t *table) synced() {
	t.mu.Lock()
	if t.back == nil {
		t.back = make(bitset, len(t.unsynced))
	}
	for i, w := range t.unsynced {
		t.back[i] |= w
		t.unsynced[i] = 0
	}
	t.mu.Unlock()
}

// lost: a Sync failed, so any of the blocks written since the last good one
// may not be on the storage. They are read again before they count as copied
// or, when a read could still come from the cache (again), answered with a
// hash no block has, so that the source sends them again. It returns how
// many they are.
func (t *table) lost(again bool) (n int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, w := range t.unsynced {
		for ; w != 0; w &= w - 1 {
			b := i*64 + bits.TrailingZeros64(w)
			t.hashes[b], t.known[b] = proto.Hash{}, again
			t.parts.drop(int64(b))
			n++
		}
		t.unsynced[i] = 0
	}
	return n
}

// dropCache writes out and drops what the system caches of a target disk.
// dropped false: it cannot be dropped here (an image file, no right to), and
// a read may come from the cache. A FlushError it met on the way is returned
// also when the cache could be dropped after it: the disk is then read as it
// is, but something written to it earlier is not on it.
func dropCache(dev TargetDisk) (dropped bool, err error) {
	cd, ok := dev.(CacheDropper)
	if !ok {
		return false, nil
	}
	if fd, ok := dev.(*FileDisk); ok && fd.DropFn == nil {
		return false, nil
	}
	if err = cd.DropCache(); err == nil {
		return true, nil
	}
	var fe *FlushError
	if errors.As(err, &fe) {
		// Told once; those pages count as clean now and can be dropped.
		return cd.DropCache() == nil, err
	}
	return false, err
}

// flushFailed: the disk did not take everything written to it since its last
// good Sync. The copy fails; the table must not call those blocks copied for
// the next one, which would leave them out (they are the same as on the
// source, says the hash of what was sent).
func (r *Receiver) flushFailed(dev TargetDisk, t *table) (inDoubt int64) {
	dropped, _ := dropCache(dev)
	n := t.lost(!dropped)
	how := "the next copy reads them again from the disk"
	if !dropped {
		how = "the next copy sends them again"
	}
	r.logf("%s did not take everything that was written to it: %d block(s) are in doubt, %s", dev.Name(), n, how)
	return n
}

// workers: how many blocks of a disk are read or written at a time.
func (r *Receiver) workers() int {
	if r.Workers > 0 {
		return r.Workers
	}
	return 4
}

// blocksAtOnce is how many blocks of all open disks together are read, or written, at a
// time: each for every disk, up to 64 MiB. If the disks shared what one of them has when it
// is alone, they would together come no faster than one where each block takes long.
func blocksAtOnce(each, bs int) int {
	most := sideMost * each
	if n := 64 << 20 / bs; most > n {
		most = n
	}
	if most < each {
		most = each
	}
	return most
}

// writers bounds the writes under way: so many for each disk that is written to.
type writers struct {
	each, most int // for one disk, and in all

	mu   sync.Mutex
	free sync.Cond // on mu; only the reader of the connection waits
	of   map[*recvDisk]int
	all  int
}

func newWriters(each, bs int) *writers {
	w := &writers{each: each, most: blocksAtOnce(each, bs), of: map[*recvDisk]int{}}
	w.free.L = &w.mu
	return w
}

// take waits until a block of d may be written.
func (w *writers) take(d *recvDisk) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.of[d]++
	for w.all >= w.most || w.all >= w.each*len(w.of) {
		w.free.Wait()
	}
	w.all++
}

// done: it was written, or was not.
func (w *writers) done(d *recvDisk) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.of[d]--; w.of[d] == 0 {
		delete(w.of, d)
	}
	w.all--
	w.free.Signal()
}

// Status returns the current state.
func (r *Receiver) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.status
	if s.Phase == "" {
		s.Phase = "idle"
	}
	if r.run == "" {
		r.run = newSeal()
	}
	s.Run = r.run
	kept := r.seal != ""
	s.Kept = &kept
	return s
}

func (r *Receiver) setStatus(f func(s *Status)) {
	r.mu.Lock()
	f(&r.status)
	r.status.Updated = time.Now()
	r.mu.Unlock()
}

func (r *Receiver) logf(format string, args ...interface{}) {
	if r.Logf != nil {
		r.Logf(format, args...)
	}
}

// mapDisks decides which target receives each source disk: by position when
// every target is large enough, otherwise largest to largest.
func mapDisks(src []inventory.Disk, targets []TargetDisk) ([]TargetDisk, bool, error) {
	if len(targets) < len(src) {
		return nil, false, fmt.Errorf("the source has %d disks but the destination only has %d", len(src), len(targets))
	}
	need, have := make([]int64, len(src)), make([]int64, len(targets))
	for i, d := range src {
		need[i] = d.Size
	}
	for i, t := range targets {
		have[i] = t.Size()
	}
	to, bySize, none := PlaceDisks(need, have)
	if none >= 0 {
		return nil, false, fmt.Errorf("no destination disk is large enough for source disk %d (%s, %d bytes)", none, src[none].Name, src[none].Size)
	}
	out := make([]TargetDisk, len(src))
	for i := range out {
		out[i] = targets[to[i]]
	}
	return out, bySize, nil
}

// PlaceDisks is that rule by the disks' sizes: which of the new VM's disks (have, at
// least as many) each of the source's (need) goes to. none: the one of the source's
// that is larger than what is left for it; -1: each has its place.
func PlaceDisks(need, have []int64) (to []int, bySize bool, none int) {
	to = make([]int, len(need))
	for i := range need {
		to[i] = i
		bySize = bySize || have[i] < need[i]
	}
	if !bySize {
		return to, false, -1
	}
	order := func(sizes []int64) []int {
		l := make([]int, len(sizes))
		for i := range l {
			l[i] = i
		}
		sort.SliceStable(l, func(a, b int) bool { return sizes[l[a]] > sizes[l[b]] })
		return l
	}
	ts := order(have)
	for k, i := range order(need) {
		if have[ts[k]] < need[i] {
			return nil, true, i
		}
		to[i] = ts[k]
	}
	return to, true, -1
}

// onlyCopied: the targets that a copy writes to, without those of the disks that the new
// VM gets new and empty (inventory.Machine.EmptyDisks). all: one for each disk of whole.
func onlyCopied(whole *inventory.Machine, all []TargetDisk) (copied []TargetDisk) {
	for i, t := range all {
		if whole.Disks[i].New == nil {
			copied = append(copied, t)
		}
	}
	return copied
}

func targetInfos(disks []TargetDisk) (l []TargetInfo) {
	for i, t := range disks {
		l = append(l, TargetInfo{Disk: i, Device: t.Name(), Size: t.Size()})
	}
	return l
}

// notOnUSB is how NotOnUSB begins (IsUSBAside).
const notOnUSB = "Nothing is written to its disks on USB: "

// NotOnUSB says of a new machine that lacks a disk which ones it has besides, and
// what to do.
func NotOnUSB(left []DiskRef) string {
	var names []string
	for _, d := range left {
		names = append(names, d.Name+" ("+Human(d.Size)+")")
	}
	return notOnUSB + strings.Join(names, ", ") + ". To use one of them for the copy, press 7 on the screen of the new machine"
}

// OtherSectors is how a refusal for the size of the sectors starts (the
// manager does not try such a copy again by itself).
const OtherSectors = "the sectors are of another size"

// sameSectors refuses a disk with a partition table for a destination disk
// whose sectors have another size. The table counts in sectors, and a GPT
// lies in the second one: at byte 4096 of a disk with 4096-byte sectors, at
// byte 512 of the usual kind. A copy true to the byte arrives there as an
// empty disk. 0 = not known: taken, as before.
//
// One case passes, because the cutover cures it: a table made for 4096 bytes
// is written anew for a disk with 512 (finalize.sh, sectors_512). Not for
// Windows: NTFS itself is made for one size of sectors. A platform does not
// always say which system its VM has, so what is on the disk counts as well.
func sameSectors(m *inventory.Machine, targets []TargetDisk) error {
	windows := m.Platform == "windows" || strings.Contains(strings.ToLower(m.OS), "windows")
	for i, d := range m.Disks {
		t, ok := targets[i].(interface{ Info() inventory.Disk })
		if !ok || (d.Table != "gpt" && d.Table != "mbr") {
			continue
		}
		ts := t.Info().SectorSize
		if !windows && !d.Windows && d.SectorSize == 4096 && ts == 512 {
			continue
		}
		if d.SectorSize > 0 && ts > 0 && d.SectorSize != ts {
			way := "Give the new machine a disk with 512-byte sectors (512e is enough)"
			if d.SectorSize > ts {
				way = "On the source, move its files to a new disk with 512-byte sectors (512e is enough; a platform can make a virtual disk so) and copy that one"
			}
			return fmt.Errorf("%s: source disk %s has sectors of %d bytes, the new machine's disk %s has %d. The partition table counts in sectors, so the copy would arrive as an empty disk: nothing was copied. %s, or leave this disk out and copy its files another way",
				OtherSectors, d.Name, d.SectorSize, targets[i].Name(), ts, way)
		}
	}
	return nil
}

type recvDisk struct {
	idx     int
	dev     TargetDisk
	tab     *table
	size    int64
	hashWG  sync.WaitGroup
	hashMu  sync.Mutex // held for the answer to one question (Msg.Want)
	writeWG sync.WaitGroup
	stop    int32
	_       [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	werrs   int64
	written int64
	errMu   sync.Mutex
	firstEr error
	errOff  int64
	span    *trace.Span
	// Where this side's time went while the disk was open, in nanoseconds
	// (see DiskStats.RecvIdleMS and the two after it).
	_                        [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	idleNS, queueNS, writeNS int64
	hashed                   int64 // blocks that were read for answers without a line in the record (Msg.Ahead)
	lastProg                 time.Time
	// diffs (Msg.Diffs): before a block is written, what it held is read
	// and the 4 KiB pieces that differ are kept (diffAt, by the block's
	// offset; at most diffKeep blocks), for the blocks the sender names at
	// disk_end as missed by the record.
	diffs  bool
	again  bool // the disk was already through in this session (Msg.Again)
	diffMu sync.Mutex
	diffAt map[int64]BlockDiff
	// all, wrote: what the sender compares for certain: every block, or the
	// areas that this side named to it (GoodCopy.Wrote).
	all   bool
	wrote []Extent
}

// unread is told of a block that cannot be read. True: it is answered with a
// hash that no block has, so that the source sends it. Not when the sender
// may take the block for what the last good copy left, and never look at it:
// this copy ends, and the next try hears of the block (inQuestion).
func (d *recvDisk) unread(b, off, ln int64) bool {
	return d.tab.unreadable(b) && (d.all || overlaps(d.wrote, off, ln))
}

// diffKeep bounds the blocks a disk keeps differing pieces for: a
// compare-everything copy writes what changed, usually far fewer.
const diffKeep = 16384

// noteDiff keeps the differing pieces of a block written in this session
// (the first write of it: what the destination held before the session).
func (d *recvDisk) noteDiff(off int64, old, cur []byte) {
	bd := blockDiff(off, old, cur)
	if bd.Pieces == 0 {
		return
	}
	d.diffMu.Lock()
	defer d.diffMu.Unlock()
	if d.diffAt == nil {
		d.diffAt = map[int64]BlockDiff{}
	}
	if _, ok := d.diffAt[off]; !ok && len(d.diffAt) < diffKeep {
		d.diffAt[off] = bd
	}
}

// missedDiffs answers for the blocks the sender names (at most 16).
func (d *recvDisk) missedDiffs(at []int64) []BlockDiff {
	d.diffMu.Lock()
	defer d.diffMu.Unlock()
	var out []BlockDiff
	for _, off := range at {
		if bd, ok := d.diffAt[off]; ok && len(out) < 64 {
			out = append(out, bd)
		}
	}
	return out
}

// Serve handles one authenticated sender connection until it finishes or
// fails. The returned bool is true when a final pass completed and the guest
// was finalized.
// ErrNoSession: the connection closed before the sender said anything. Not
// a failure: the destination VM keeps a connection at the relay and also
// listens directly, and the sender uses only one of them (and tests the
// direct path first with a connection it closes at once).
var ErrNoSession = errors.New("closed before a sender spoke")

func (r *Receiver) Serve(c *proto.Conn) (finalized bool, err error) { return r.ServeLogged(c, nil) }

// MarkDropped: c is about to be closed because a person stopped the copy
// (receiver.Server.Drop). The session on it then ends its steps as
// stopped, not as failed.
func (r *Receiver) MarkDropped(c *proto.Conn) { r.markDropped(c, StoppedStep) }

// MarkPaused: c is about to be closed because the manager paused the copy
// (to go on later): its steps end as paused, not as failed.
func (r *Receiver) MarkPaused(c *proto.Conn) { r.markDropped(c, PausedStep) }

// MarkPersonPaused: c is about to be closed because a person paused the
// copy: its steps end as paused by the operator.
func (r *Receiver) MarkPersonPaused(c *proto.Conn) { r.markDropped(c, PersonPausedStep) }

func (r *Receiver) markDropped(c *proto.Conn, why string) { r.dropped.Store(c, why) }

// wasDropped: c was closed by a stop or a pause; why says which.
func (r *Receiver) wasDropped(c *proto.Conn) (why string, ok bool) {
	v, ok := r.dropped.LoadAndDelete(c)
	if !ok {
		return "", false
	}
	why, _ = v.(string)
	if why == "" {
		why = StoppedStep
	}
	return why, true
}

// deadAfter: a sender that is there pings every PingEvery, so one that has
// sent nothing for this long, while a sender of the same job says hello on
// another connection, has given its connection up.
var deadAfter = 20 * time.Second

// lockSession waits for the session's lock, for the session on c. The session
// that holds it may be reading from a connection that died without a word (a
// firewall forgot it). Its sender noticed and is here again, within seconds
// when its machine's writes are paused, and they would stay paused until this
// side gives the old connection up, after PingIdle.
func (r *Receiver) lockSession(c *proto.Conn, pass int, tl *trace.Logger) {
	locked, over := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(over)
		t := time.NewTicker(deadAfter / 40)
		defer t.Stop()
		for {
			select {
			case <-locked:
				return
			case now := <-t.C:
				if r.endDead(now) {
					tl.Event(trace.Info, "connect", fmt.Sprintf("the sender is here on a new connection and the one before has brought nothing for %s: that one is closed, and the copy goes on here", deadAfter), nil)
				}
			}
		}
	}()
	r.session.Lock()
	close(locked)
	<-over // nothing was read from c while it waited: a last look would take it for the dead one
	r.mu.Lock()
	r.on, r.onPass = c, pass
	r.mu.Unlock()
}

func (r *Receiver) unlockSession() {
	r.mu.Lock()
	r.on = nil
	r.mu.Unlock()
	r.session.Unlock()
}

// endDead closes the connection of the session that runs, when it is dead. Not
// while the guest is adapted: that goes on to its end, and its answer is kept
// for the next connection.
func (r *Receiver) endDead(now time.Time) bool {
	r.mu.Lock()
	c := r.on
	if c == nil || r.status.Phase == "finalizing" || now.Sub(c.Heard()) < deadAfter {
		r.mu.Unlock()
		return false
	}
	r.on = nil
	r.mu.Unlock()
	c.Close()
	return true
}

// ServeLogged is Serve recording the steps (disk.open, disk.hash,
// disk.write, finalize) in tl.
func (r *Receiver) ServeLogged(c *proto.Conn, tl *trace.Logger) (finalized bool, err error) {
	// Wait for the sender's first message BEFORE taking the session lock. A
	// destination VM keeps one connection parked at the manager's relay and
	// also listens for direct connections; whichever the sender does not use
	// stays silent, and it must not hold the lock while it waits, or the
	// session on the other connection would never start.
	var hello Msg
	if err := c.ReadJSON(&hello); err != nil {
		r.dropped.Delete(c)
		return false, fmt.Errorf("%w: %v", ErrNoSession, err) // nobody spoke: not a session, nothing to record
	}
	why := r.begins(hello.Pass)
	if why == nil {
		r.lockSession(c, hello.Pass, tl)
		if why = r.begins(hello.Pass); why != nil {
			r.unlockSession() // it is over since it began to wait
		}
	}
	if why != nil {
		return false, r.refuse(c, tl, hello.Pass, why)
	}
	defer r.unlockSession()
	defer r.dropped.Delete(c)
	defer func() { r.backStart(tl) }()
	step := "disk.open"
	open := map[int]*recvDisk{} // by the disk's number; changed by this goroutine only
	defer func() {
		if err != nil {
			c.WriteJSON(Msg{Op: "error", Error: err.Error()})
			r.setStatus(func(s *Status) { s.Phase = "failed"; s.LastError = err.Error() })
			why, dropped := r.wasDropped(c)
			said := false
			for _, d := range open {
				if d.span == nil || d.span.Ended() {
					continue
				}
				said = true
				d.span.Set("written_bytes", atomic.LoadInt64(&d.written))
				if dropped {
					d.span.Skip(why)
				} else {
					d.span.End(err)
				}
			}
			if said {
				// ... with the disks it is about.
			} else if dropped {
				// A person stopped the copy: said once, by the one who
				// closed the connection (pass.stop), not as a failure.
			} else if step != "finalize" {
				tl.Failed(step, "receiving failed", err, trace.F{"peer": c.RemoteAddr().String()})
			}
		}
	}()
	workers := r.workers()

	if hello.Op != "hello" || hello.Machine == nil {
		return false, errors.New("expected hello")
	}
	if hello.Pass > 0 && tl != nil {
		// The sender knows the pass for sure; this session may have been
		// parked at the relay before the manager told us.
		tl = tl.With(tl.Job(), hello.Pass)
	}
	if hello.Version != proto.Version {
		return false, fmt.Errorf("sender speaks protocol %d, receiver speaks %d", hello.Version, proto.Version)
	}
	bs := hello.BlockSize
	if !validBlockSize(bs) {
		return false, fmt.Errorf("unsupported block size %d", bs)
	}
	whole := hello.Machine.Whole()
	all, reordered, err := mapDisks(whole.Disks, r.Disks)
	if err != nil && len(r.OnUSB) > 0 {
		err = fmt.Errorf("%v. %s", err, NotOnUSB(r.OnUSB))
	}
	if err != nil {
		return false, err
	}
	if err := sameSectors(whole, all); err != nil {
		return false, err
	}
	mapped := onlyCopied(whole, all)
	targets := targetInfos(mapped)
	if hello.Final && hello.ResumeFinal && r.lastFinal != nil && hello.FinalID != "" && hello.FinalID == r.lastFinalID {
		lf := *r.lastFinal
		tl.Event(trace.Info, "finalize", "this final pass was already finished and the guest adapted in an earlier try; the result is sent again, nothing is adapted twice",
			trace.F{"ok": lf.OK, "peer": c.RemoteAddr().String()})
		ok := Msg{Op: "hello_ok", Targets: targets, BlockSize: bs, AlreadyFinal: true, OK: lf.OK, Log: lf.Log, Moment: lf.Moment}
		if err = c.WriteJSON(ok); err != nil {
			return false, err
		}
		r.answered(c, hello.Pass)
		return lf.OK, nil // the try that made it may have ended before it could say so
	}
	if r.lastFinal != nil && hello.Final && hello.ResumeFinal {
		tl.Event(trace.Warn, "finalize", "an earlier final pass's result is not reused: this is another final pass; everything is copied and the guest adapted again",
			trace.F{"final_id": hello.FinalID, "earlier": r.lastFinalID})
	}
	r.lastFinal, r.lastFinalID = nil, ""
	if reordered {
		r.logf("destination disks are not in source order; matched them by size")
	}
	var maps []string
	for i, t := range targets {
		maps = append(maps, fmt.Sprintf("%d:%s(%s)->%s(%s)", i, hello.Machine.Disks[i].Name, human(hello.Machine.Disks[i].Size), t.Device, human(t.Size)))
	}
	tl.Done("disk.open", fmt.Sprintf("sender %s: %s (%s, %s), %d disk(s) mapped", c.RemoteAddr(), hello.Machine.Hostname, hello.Machine.OS, hello.Machine.Firmware, len(mapped)),
		trace.F{"peer": c.RemoteAddr().String(), "hostname": hello.Machine.Hostname, "os": hello.Machine.OS, "firmware": hello.Machine.Firmware,
			"block_size": bs, "targets": maps, "reordered_by_size": reordered})
	step = "disk.write"
	r.logf("session from %s: %s (%s, %s), %d disks", c.RemoteAddr(), hello.Machine.Hostname, hello.Machine.OS, hello.Machine.Firmware, len(mapped))
	r.setStatus(func(s *Status) {
		s.Phase, s.Machine, s.Disks, s.LastError, s.Adapt = "syncing", hello.Machine, len(mapped), "", 0
		s.Passes++
	})
	r.answerLost(hello.LastSeal)
	// The seal of the last pass that ended well, if nothing has touched the
	// disks since (PassMemo). The sender decides what to make of it.
	welcome := Msg{Op: "hello_ok", Targets: targets, BlockSize: bs, Ping: hello.Ping, Seal: r.currentSeal(), Outside: hello.Outside, Again: !r.older, Asked: !r.older, Parts: !r.older}
	if welcome.Seal == "" && hello.Outside {
		welcome.Good = r.since.tell(mapped, bs)
	}
	most := 1
	if !r.older {
		most = sideMost
		welcome.Open, welcome.Ahead = most, !r.whole
	}
	if err = c.WriteJSON(welcome); err != nil {
		return false, err
	}
	if hello.Ping {
		c.StartKeepalive(PingEvery, PingIdle)
	}

	// Buffers: one frame can hold a full block plus the header.
	pool := sync.Pool{New: func() interface{} { return AlignedBuf(bs + 64) }}
	writing := newWriters(workers, bs)
	reading := make(chan struct{}, blocksAtOnce(workers, bs)) // for the answers
	zh := newZeroHashes(bs)
	defer func() {
		for _, d := range open {
			atomic.StoreInt32(&d.stop, 1)
		}
		for _, d := range open {
			d.writeWG.Wait()
			d.hashWG.Wait()
			r.inQuestion(d.dev, d.tab)
		}
	}()

	wrote := false          // a block was written in this session
	ended := map[int]bool{} // disks of this session that ended without an error
	// answer tells the sender what disk d holds: the hashes of the blocks that m
	// wants, of all when it names none.
	answer := func(d *recvDisk, m Msg) {
		d.hashWG.Add(1)
		go func() {
			defer d.hashWG.Done()
			if herr := r.streamHashes(c, d, bs, zh, m, reading, &pool, tl); herr != nil {
				r.logf("hashing %s: %v", d.dev.Name(), herr)
				c.WriteJSON(Msg{Op: "error", Error: "hashing destination disk: " + herr.Error()})
			}
		}()
	}
	for {
		t0 := time.Now()
		typ, p, rerr := c.ReadFrame(func(n int) []byte {
			if n <= bs+64 {
				return pool.Get().([]byte)
			}
			return make([]byte, n)
		})
		for _, d := range open {
			atomic.AddInt64(&d.idleNS, int64(time.Since(t0)))
		}
		if rerr != nil {
			if rerr == io.EOF {
				return false, errors.New("the sender disconnected before finishing")
			}
			return false, rerr
		}
		switch typ {
		case proto.FrameData:
			h, payload, perr := proto.ParseData(p)
			if perr != nil {
				return false, perr
			}
			d := open[int(h.Disk)]
			if d == nil {
				return false, errors.New("data for a disk that is not open")
			}
			if !wrote {
				// From the first block written, the disks are no longer
				// what the last pass left.
				wrote = true
				r.setSeal("")
				if !hello.Outside {
					// It does not say which blocks its record did not name.
					r.since = sinceGood{}
				}
			}
			off, ln := int64(h.Offset), int64(h.RawLen)
			if ln <= 0 || off < 0 || off+ln > d.size || off/int64(bs) != (off+ln-1)/int64(bs) || off%int64(bs) != 0 && r.older {
				return false, fmt.Errorf("data block out of range (offset %d length %d)", off, ln)
			}
			t0 = time.Now()
			atomic.AddInt32(&r.writing, 1)
			writing.take(d)
			atomic.AddInt64(&d.queueNS, int64(time.Since(t0)))
			d.writeProgress(false)
			d.writeWG.Add(1)
			blk := off / int64(bs)
			r.since.note(d.dev.Name(), blk, bs, h.Flags&proto.FlagOutside != 0)
			h.Flags &^= proto.FlagOutside
			prev, me := d.tab.beginWrite(blk)
			go func(frame []byte) {
				w0 := time.Now()
				defer func() {
					atomic.AddInt64(&d.writeNS, int64(time.Since(w0)))
					if cap(frame) == bs+64 {
						pool.Put(frame[:cap(frame)])
					}
					writing.done(d)
					atomic.AddInt32(&r.writing, -1)
					d.writeWG.Done()
				}()
				if prev != nil {
					<-prev.done // the earlier frame of this block first
				}
				var old []byte
				if d.diffs {
					// What the block held, for the pieces that differ (a
					// read that fails only leaves this block without them).
					old = AlignedBuf(int(h.RawLen))
					if n, rerr := d.dev.ReadAt(old, int64(h.Offset)); rerr != nil && n < len(old) {
						old = nil
					}
				}
				var seen func([]byte)
				if old != nil {
					seen = func(cur []byte) { d.noteDiff(int64(h.Offset), old, cur) }
				}
				var part *Extent
				if !wholeBlock(off, ln, int64(bs), d.size) {
					part = &Extent{Offset: off, Length: ln}
				}
				var werr error
				if me.unread && part != nil {
					at := blk * int64(bs)
					n := d.size - at
					if n > int64(bs) {
						n = int64(bs)
					}
					werr = d.dev.Zero(at, n)
				}
				if werr == nil {
					werr = d.write(h, payload, bs, &pool, seen)
				}
				d.tab.endWrite(blk, me, werr == nil, h.Hash, part)
				if werr != nil {
					atomic.AddInt64(&d.werrs, 1)
					d.errMu.Lock()
					if d.firstEr == nil {
						d.firstEr, d.errOff = werr, int64(h.Offset)
					}
					d.errMu.Unlock()
					return
				}
				n := atomic.AddInt64(&d.written, ln)
				// Counted at every block: from this the manager knows that a
				// source it does not hear is still there, also when its disk
				// gives only a few MiB a minute.
				r.mu.Lock()
				r.status.Written += ln
				if n%(64<<20) < ln {
					r.status.Updated = time.Now()
				}
				r.mu.Unlock()
			}(p)

		case proto.FrameJSON:
			var m Msg
			if err = json.Unmarshal(p, &m); err != nil {
				return false, err
			}
			switch m.Op {
			case stopOp:
				// The sender ends the session on purpose: a person's stop
				// or the manager's pause (SayStop). Its steps end that way.
				why := m.Error
				if why != PausedStep && why != PersonPausedStep {
					why = StoppedStep
				}
				r.markDropped(c, why)
				return false, errors.New(why)
			case "disk_begin":
				if open[m.Disk] != nil || len(open) >= most {
					return false, fmt.Errorf("disk_begin while %d disk(s) are open", len(open))
				}
				if m.Disk < 0 || m.Disk >= len(mapped) {
					return false, fmt.Errorf("unknown disk %d", m.Disk)
				}
				dev := mapped[m.Disk]
				if m.Size <= 0 || m.Size > dev.Size() {
					return false, fmt.Errorf("source disk %d is %d bytes, destination %s is only %d", m.Disk, m.Size, dev.Name(), dev.Size())
				}
				if m.Rehash {
					// A verify: the disks may not be what the last good copy
					// left.
					r.since, r.former = sinceGood{}, sinceGood{}
				}
				d := &recvDisk{idx: m.Disk, dev: dev, size: m.Size, lastProg: time.Now(), diffs: m.Diffs, all: m.Rehash || welcome.Seal == "" && welcome.Good == nil}
				if g := welcome.Good; g != nil {
					d.wrote = g.Wrote[m.Disk]
				}
				if d.tab, err = r.tableFor(dev, bs, m.Size, m.Rehash, tl); err != nil {
					return false, err
				}
				if d.again = m.Again; m.Again && !ended[m.Disk] {
					return false, fmt.Errorf("disk %d is to be sent again and was not sent before", m.Disk)
				}
				stl := tl
				if d.again {
					stl = nil // no step of its own: said when it ends
				}
				d.span = stl.Step("disk.write", trace.F{"disk": m.Disk, "disk_name": dev.Name(), "size": m.Size, "device_size": dev.Size(), "rehash": m.Rehash})
				open[d.idx] = d
				r.setStatus(func(s *Status) { s.Disk = m.Disk })
				if err = c.WriteJSON(Msg{Op: "disk_ready", Disk: m.Disk, Size: dev.Size(), BlockSize: bs}); err != nil {
					return false, err
				}
				if m.Again {
					continue // the sender knows what the disk holds
				}
				answer(d, m)
			case "hashes":
				d := open[m.Disk]
				if d == nil || d.again {
					return false, errors.New("a question about a disk that is not open")
				}
				answer(d, m)
			case "disk_end":
				d := open[m.Disk]
				if d == nil {
					return false, errors.New("disk_end for a disk that is not open")
				}
				d.writeWG.Wait()
				d.hashWG.Wait()
				r.inQuestion(d.dev, d.tab)
				s0 := time.Now()
				serr := d.dev.Sync()
				atomic.AddInt64(&d.writeNS, int64(time.Since(s0)))
				if serr == nil {
					d.tab.synced()
					d.tab.blankPassed()
				} else {
					d.span.Set("in_doubt_blocks", r.flushFailed(d.dev, d.tab))
				}
				delete(open, d.idx)
				st := DiskStats{Disk: d.idx, WriteErrors: atomic.LoadInt64(&d.werrs), WrittenBytes: atomic.LoadInt64(&d.written)}
				st.RecvIdleMS, st.WriteQueueMS, st.WriteMS = d.timesMS()
				if d.diffs && m.Stats != nil && len(m.Stats.MissedAt) > 0 {
					st.MissedDiffs = d.missedDiffs(m.Stats.MissedAt)
				}
				d.span.Set("idle_ms", st.RecvIdleMS)
				d.span.Set("queue_ms", st.WriteQueueMS)
				d.span.Set("write_ms", st.WriteMS)
				d.span.Set("sync_ms", time.Since(s0).Milliseconds())
				if n := atomic.LoadInt64(&d.hashed); n > 0 {
					d.span.Set("hashed_blocks", n)
				}
				ack := Msg{Op: "disk_ack", Disk: d.idx, Stats: &st}
				if d.firstEr != nil {
					ack.Error = d.firstEr.Error()
				}
				if serr != nil {
					st.WriteErrors++
					ack.Error = "the disk did not take everything that was written to it (sync: " + serr.Error() + "). Look at the storage the new VM is on, then copy again: what may be missing is sent again"
				}
				if d.again {
					tl.Event(trace.Debug, "disk.write", fmt.Sprintf("disk %d -> %s: %s more, written on the source while the copy ran", d.idx, d.dev.Name(), human(st.WrittenBytes)),
						trace.F{"disk": d.idx, "again": true, "written_bytes": st.WrittenBytes, "write_errors": st.WriteErrors, "sync_ms": time.Since(s0).Milliseconds()})
				} else {
					r.logf("disk %d -> %s: wrote %s", d.idx, d.dev.Name(), human(st.WrittenBytes))
				}
				d.span.Set("written_bytes", st.WrittenBytes)
				d.span.Set("write_errors", st.WriteErrors)
				if st.WriteErrors > 0 {
					d.span.Set("first_error_offset", d.errOff)
					d.span.End(errors.New(ack.Error))
				} else {
					d.span.EndMsg(nil, fmt.Sprintf("disk %d -> %s: wrote %s", d.idx, d.dev.Name(), human(st.WrittenBytes)))
				}
				if m.Rest && st.WriteErrors == 0 {
					if err = r.blankRest(mapped, tl); err != nil {
						return false, err
					}
				}
				if err = c.WriteJSON(ack); err != nil {
					return false, err
				}
				if st.WriteErrors > 0 {
					return false, fmt.Errorf("write errors on %s: %s", d.dev.Name(), ack.Error)
				}
				ended[d.idx] = true
			case "finish":
				done := Msg{Op: "done", OK: true}
				lookAfter := false
				if m.Final {
					if err = r.blankRest(mapped, tl); err != nil {
						return false, err
					}
					if err = r.sickRest(mapped); err != nil {
						return false, err
					}
					r.setSeal("") // the adaptation changes the disks
					r.since = sinceGood{}
					// ... behind the block tables: a later session (a cutover
					// run again after a failed adaptation) reads the disks
					// again instead of trusting hashes of what the copy wrote.
					r.dropTables()
					step = "finalize"
					c.Brisk()
					r.setStatus(func(s *Status) { s.Phase = "finalizing" })
					if r.Finalize != nil || r.FinalizeT != nil {
						r.logf("final pass complete; adapting the guest to the new hardware")
						opts := []string{}
						for k := range m.Options {
							opts = append(opts, k)
						}
						sort.Strings(opts)
						fw := hello.Machine.Firmware
						if v := m.Options["firmware"]; v != "" {
							fw = v // as set for the job (an image file's is only a guess)
						}
						fsp := tl.Step("finalize", trace.F{"options": opts, "os": hello.Machine.OS, "firmware": fw, "disks": len(all)})
						var log string
						var ferr error
						mc := withCards(whole, m.Options)
						if r.FinalizeT != nil {
							log, ferr = r.FinalizeT(tl, mc, targetInfos(all), m.Options)
						} else {
							log, ferr = r.Finalize(mc, targetInfos(all), m.Options)
						}
						// The adaptation wrote through other devices: what
						// this device caches may be stale.
						if err := r.dropCaches(tl); err != nil && ferr == nil {
							ferr = err // what it wrote is not all on the disk
						}
						fsp.End(ferr)
						done.Log = log
						if ferr != nil {
							done.OK = false
							done.Log += "\nFINALIZE FAILED: " + ferr.Error()
						}
					} else {
						done.Log = "no finalize step configured on this receiver"
						tl.Skipped("finalize", done.Log, nil)
					}
					if r.Finalize != nil || r.FinalizeT != nil {
						lf := done
						lf.Moment = m.Moment
						r.lastFinal, r.lastFinalID = &lf, hello.FinalID
					}
					r.setStatus(func(s *Status) {
						s.Finalized, s.Log = done.OK, done.Log
						if done.OK {
							s.Phase = "finalized"
						} else {
							s.Phase, s.LastError = "failed", "finalize failed"
						}
					})
					if r.BeforeDone != nil {
						r.BeforeDone(tl)
					}
				} else {
					r.setStatus(func(s *Status) { s.Phase = "idle" })
					if len(ended) == len(mapped) {
						// What the copied system is used for, when asked:
						// looked at once the pass is answered (below).
						lookAfter = r.Look != nil && m.Options[LookOption] == "1"
						// Every disk of this pass ended well: seal it.
						done.Seal = newSeal()
						r.setSeal(done.Seal)
						r.former, r.since = r.since, newSince(done.Seal, bs, mapped)
					} else {
						r.setSeal("")
					}
				}
				if err = c.WriteJSON(done); err != nil {
					return false, err
				}
				r.answered(c, hello.Pass)
				if lookAfter {
					// The pass is answered and the source has let go: the
					// look delays nothing there. The session is still
					// held, so no pass writes meanwhile (the next one
					// waits for its hello to be answered).
					r.look(tl, whole, targets)
				}
				return m.Final && done.OK, nil
			default:
				return false, fmt.Errorf("unexpected message %q", m.Op)
			}
		default:
			return false, fmt.Errorf("unexpected frame type %q", typ)
		}
	}
}

// Adapt runs the guest adaptation on the disks as they are, without a
// copy: for a test start, on a platform's clone of the new VM (order 0), and for
// a new VM that is started from its last copy because its source is gone (order:
// the number the manager gave it, which Status.Adapt then says). m is
// the machine the disks were copied from (as the last pass's sender described
// it) and opts the options a final pass would have carried. The disks are
// matched to m's as a pass matches them. It holds the session, so no pass
// writes meanwhile. The result is in Status, as after a final pass.
func (r *Receiver) Adapt(tl *trace.Logger, m *inventory.Machine, opts map[string]string, order int) (ok bool, log string, err error) {
	if m == nil || len(m.Disks) == 0 {
		return false, "", errors.New("no machine to adapt for")
	}
	if r.Finalize == nil && r.FinalizeT == nil {
		return false, "", errors.New("no finalize step configured on this receiver")
	}
	r.session.Lock()
	defer r.session.Unlock()
	// Said from the beginning: what the status had from the copy before, which may
	// have failed, is not the answer to this order.
	r.setStatus(func(s *Status) {
		s.Phase, s.Adapt, s.LastError, s.Finalized, s.Log = "finalizing", order, "", false, ""
	})
	whole := m.Whole()
	all, _, err := mapDisks(whole.Disks, r.Disks)
	if err != nil {
		tl.Failed("finalize", "the disks of this machine do not match the copied machine's", err, nil)
		r.setStatus(func(s *Status) { s.Phase, s.LastError, s.Finalized, s.Log = "failed", err.Error(), false, "" })
		return false, "", err
	}
	mapped, targets := onlyCopied(whole, all), targetInfos(all)
	if order > 0 {
		// As a final copy does before it: what is not known yet of the copied
		// disks is read first.
		if err = r.blankRest(mapped, tl); err == nil {
			err = r.sickRest(mapped)
		}
		if err != nil {
			tl.Failed("finalize", "the copied disks could not be read through before the adaptation", err, nil)
			r.setStatus(func(s *Status) { s.Phase, s.LastError, s.Finalized, s.Log = "failed", err.Error(), false, "" })
			return false, "", err
		}
	}
	r.setSeal("")
	r.since = sinceGood{}
	r.dropTables()
	r.lastFinal, r.lastFinalID = nil, ""
	r.setStatus(func(s *Status) { s.Machine, s.Disks = m, len(mapped) })
	why := "a test start"
	if order > 0 {
		why = "the source is gone, and the new VM is started from its last copy"
	}
	r.logf("adapting the system on this machine's disks to the new hardware (no copy: %s)", why)
	names := []string{}
	for k := range opts {
		names = append(names, k)
	}
	sort.Strings(names)
	fw := m.Firmware
	if v := opts["firmware"]; v != "" {
		fw = v
	}
	fsp := tl.Step("finalize", trace.F{"options": names, "os": m.OS, "firmware": fw, "disks": len(targets), "test": order == 0, "no_copy": true})
	var ferr error
	whole = withCards(whole, opts)
	if r.FinalizeT != nil {
		log, ferr = r.FinalizeT(tl, whole, targets, opts)
	} else {
		log, ferr = r.Finalize(whole, targets, opts)
	}
	if err := r.dropCaches(tl); err != nil && ferr == nil {
		ferr = err
	}
	fsp.End(ferr)
	if ferr != nil {
		log += "\nFINALIZE FAILED: " + ferr.Error()
	}
	ok = ferr == nil
	r.setStatus(func(s *Status) {
		s.Finalized, s.Log = ok, log
		if ok {
			s.Phase = "finalized"
		} else {
			s.Phase, s.LastError = "failed", "finalize failed"
		}
	})
	if r.BeforeDone != nil {
		r.BeforeDone(tl)
	}
	return ok, log, nil
}

// donePeerWait: how long the receiver waits, at most, for the sender to say
// that it has read the pass's last answer, or to close. It does so at once;
// this only bounds the wait for one that has gone.
var donePeerWait = 30 * time.Second

func (r *Receiver) currentSeal() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seal
}

func (r *Receiver) setSeal(v string) {
	r.mu.Lock()
	r.seal = v
	r.mu.Unlock()
}

func newSeal() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "" // no seal: the next pass compares everything
	}
	return hex.EncodeToString(b)
}

// look runs Look, records it and puts what it found into the status (the
// manager reads it there). A look that fails is a line in the record,
// never a pass's failure, and leaves the last look's result as it was. m: the machine
// as the new VM has it.
func (r *Receiver) look(tl *trace.Logger, m *inventory.Machine, targets []TargetInfo) {
	sp := tl.Step("guest.look", trace.F{"disks": len(targets)})
	// It sets the disks to read-only meanwhile.
	r.blank.mu.Lock()
	defer r.blank.mu.Unlock()
	g, err := r.Look(tl, targets)
	// The look read through other devices (partitions, volumes): nothing
	// of it stays in a cache the next pass or the adaptation reads through.
	r.dropCaches(tl)
	if err != nil {
		sp.EndMsg(nil, "the copied system could not be looked at (the copy is not affected): "+err.Error())
		return
	}
	if g == nil {
		g = &inventory.GuestLook{}
	}
	if g.Needed = m.Needed(g.Needs); len(g.Needed) > 0 {
		sp.Set("needed", g.Needed)
	}
	switch {
	case g.Facts == nil && g.Encrypted != "":
		sp.Set("encrypted", g.Encrypted)
		sp.EndMsg(nil, "the copied disks were looked at (read only): the system is on an encrypted volume ("+g.Encrypted+"), so what it runs could not be looked at")
	case g.Facts == nil && g.Platform == "":
		sp.EndMsg(nil, "the copied disks were looked at (read only): no Linux or Windows system was recognised on them, so what it runs could not be looked at")
	case g.Facts == nil:
		sp.EndMsg(nil, "the copied disks were looked at (read only): nothing that decides how this machine may be migrated was found")
	default:
		sp.Set("product_type", g.Facts.ProductType)
		sp.Set("services", g.Facts.Services)
		sp.Set("units", g.Facts.Units)
		sp.EndMsg(nil, "the copied disks were looked at (read only) for what the system is used for")
	}
	now := time.Now().UTC()
	// Not through setStatus: this is not news about a pass (Updated).
	r.mu.Lock()
	r.status.Guest, r.status.GuestAt = g, &now
	r.mu.Unlock()
}

// dropCaches drops the cache of every target disk (CacheDropper). The error
// is a disk's that did not take what was written to it (FlushError); a cache
// that cannot be dropped is only noted.
func (r *Receiver) dropCaches(tl *trace.Logger) (flush error) {
	for _, d := range r.Disks {
		_, err := dropCache(d)
		if err == nil {
			continue
		}
		var fe *FlushError
		if errors.As(err, &fe) {
			if flush == nil {
				flush = fmt.Errorf("write errors on %s: %w", d.Name(), err)
			}
			continue
		}
		tl.Event(trace.Warn, "finalize", fmt.Sprintf("dropping the cache of %s after the adaptation: %v", d.Name(), err), nil)
	}
	return flush
}

func (r *Receiver) tableFor(dev TargetDisk, bs int, size int64, rehash bool, tl *trace.Logger) (*table, error) {
	r.mu.Lock()
	t := r.tables[dev.Name()]
	isNew := r.blank.fresh[dev.Name()] && !rehash
	delete(r.blank.fresh, dev.Name()) // a copy writes to it from here on
	r.mu.Unlock()
	n := (size + int64(bs) - 1) / int64(bs)
	fresh := t == nil || t.blockSize != bs || t.size != size || rehash
	if fresh {
		// Every block not known is read from the disk: not from pages
		// cached before something else (an adaptation) wrote it. Not under
		// r.mu (a sync of a whole device may take a while); one session at
		// a time builds tables.
		var fe *FlushError
		switch dropped, err := dropCache(dev); {
		case err == nil:
		case dropped:
			r.logf("%s had not taken everything that was written to it before (%v): it is read as it is now", dev.Name(), err)
		case errors.As(err, &fe):
			return nil, fmt.Errorf("write errors on %s: %w", dev.Name(), err)
		default:
			r.logf("dropping the cache of %s: %v (blocks are read through it)", dev.Name(), err)
		}
		t = &table{blockSize: bs, size: size, hashes: make([]proto.Hash, n), known: make([]bool, n), unsynced: make([]uint64, (n+63)/64)}
		if isNew && looksEmpty(dev, size, r.workers()) {
			t.callEmpty(tl)
		}
		r.setTable(dev, t)
	}
	return t, nil
}

// setTable makes t what is known of dev. A step of the reading of new disks
// (blank.go) that goes by an earlier table ends first.
func (r *Receiver) setTable(dev TargetDisk, t *table) {
	r.blank.mu.Lock()
	defer r.blank.mu.Unlock()
	r.mu.Lock()
	if r.tables == nil {
		r.tables = map[string]*table{}
	}
	r.tables[dev.Name()] = t
	r.mu.Unlock()
	r.blankStatus()
	if t.blank != nil && !r.blank.on {
		r.blank.on = true
		go r.blankRun()
	}
}

// streamHashes sends the hash of every block of the target, in order, or of
// the blocks that m wants. Blocks the receiver wrote itself are known; the others
// are read from the disk, as many at a time as there is room for in reading.
func (r *Receiver) streamHashes(c *proto.Conn, d *recvDisk, bs int, zh *zeroHashes, m Msg, reading chan struct{}, pool *sync.Pool, tl *trace.Logger) (err error) {
	d.hashMu.Lock() // one answer after the other: no block is read for two of them at once
	defer d.hashMu.Unlock()
	t := d.tab
	n, workers := int64(len(t.hashes)), r.workers()
	f := trace.F{"disk": d.idx, "disk_name": d.dev.Name(), "blocks": n, "workers": workers, "block_size": bs}
	runs := []blockRun{{0, n}}
	if m.Want != nil {
		runs = runsOf(normExtents(*m.Want, d.size), int64(bs), n)
	}
	asked, known := int64(0), int64(0)
	t.mu.Lock()
	for _, q := range runs {
		asked += q.end - q.from
		for _, k := range t.known[q.from:q.end] {
			if k {
				known++
			}
		}
	}
	t.mu.Unlock()
	f["asked_blocks"], f["known_blocks"] = asked, known
	line := tl
	if m.Ahead {
		line = nil // unless it fails
	}
	sp := line.Step("disk.hash", f)
	var readBlocks, sick int64
	defer func() {
		if m.Ahead {
			atomic.AddInt64(&d.hashed, readBlocks)
			if err != nil && atomic.LoadInt32(&d.stop) == 0 {
				sp = tl.Step("disk.hash", f)
			}
		}
		sp.Set("read_blocks", readBlocks)
		if sick > 0 {
			sp.Set("unreadable_blocks", sick)
		}
		sp.Set("read_bytes", readBlocks*int64(bs))
		if atomic.LoadInt32(&d.stop) != 0 {
			// Also with an error: reading for a session that has ended
			// (a lost connection, a person's stop) is cut short, and that
			// is not a failure of the hashing.
			sp.Skip("stopped: the session ended")
			return
		}
		sp.End(err)
	}()
	const chunk = 64
	out := make([]byte, 0, chunk*proto.HashSize)
	for told := int64(0); len(runs) > 0; {
		if atomic.LoadInt32(&d.stop) != 0 {
			return nil
		}
		// The next blocks: a piece of one run, or several short ones.
		var part []blockRun
		var need []int64
		k := int64(0)
		t.mu.Lock()
		for len(runs) > 0 && k < chunk {
			q := runs[0]
			if q.end-q.from > chunk-k {
				q.end = q.from + chunk - k
				runs[0].from = q.end
			} else {
				runs = runs[1:]
			}
			part = append(part, q)
			k += q.end - q.from
			for b := q.from; b < q.end; b++ {
				if !t.known[b] {
					need = append(need, b)
				}
			}
		}
		t.mu.Unlock()
		if len(need) > 0 {
			var wg sync.WaitGroup
			var firstErr atomic.Value
			next := int64(-1)
			for w := 0; w < workers && w < len(need); w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						i := atomic.AddInt64(&next, 1)
						if i >= int64(len(need)) {
							return
						}
						b := need[i]
						off := b * int64(bs)
						ln := int64(bs)
						if off+ln > d.size {
							ln = d.size - off
						}
						if !t.beginHash(b) {
							continue // a frame was written: its hash is in the table
						}
						reading <- struct{}{}
						buf := pool.Get().([]byte)
						p := buf[:ln]
						got, err := d.dev.ReadAt(p, off)
						var hb proto.Hash
						if IsZero(p) {
							hb = zh.of(int(ln))
						} else {
							hb = proto.HashBlock(p)
						}
						pool.Put(buf)
						<-reading
						if int64(got) != ln {
							if err == nil {
								err = io.ErrUnexpectedEOF
							}
							sent := d.unread(b, off, ln)
							t.endHash(b, sent, proto.Hash{})
							if sent {
								if atomic.AddInt64(&sick, 1) == 1 {
									tl.Event(trace.Warn, "disk.hash", fmt.Sprintf("%s: the block at offset %d cannot be read (%v): the source sends it again, and writing it can put it right. Look at the storage the new VM is on", d.dev.Name(), off, err),
										trace.F{"disk_name": d.dev.Name(), "offset": off})
								}
								continue
							}
							firstErr.Store(fmt.Errorf("read %s at %d: %v", d.dev.Name(), off, err))
							return
						}
						t.endHash(b, true, hb)
					}
				}()
			}
			wg.Wait()
			if e, _ := firstErr.Load().(error); e != nil {
				return e
			}
			r.setStatus(func(s *Status) { s.Hashed += int64(len(need)) * int64(bs) })
			readBlocks += int64(len(need))
			sp.Progress(fmt.Sprintf("disk %d: hashed %d of %d blocks", d.idx, told, asked), trace.F{"disk": d.idx, "done": told, "total": asked, "read_blocks": readBlocks}, false)
		}
		for _, q := range part {
			out = out[:0]
			t.mu.Lock()
			for b := q.from; b < q.end; b++ {
				out = append(out, t.hashes[b][:]...)
			}
			t.mu.Unlock()
			if err := c.WriteHashes(uint16(d.idx), uint64(q.from), out); err != nil {
				return err
			}
		}
		told += k
	}
	return nil
}

// blockRun: the blocks from (the first) to end (the one after the last).
type blockRun struct{ from, end int64 }

// runsOf: the blocks of a disk of n that sorted, merged areas touch, as runs.
func runsOf(ext []Extent, bs, n int64) (runs []blockRun) {
	for _, e := range ext {
		q := blockRun{e.Offset / bs, (e.Offset + e.Length + bs - 1) / bs}
		if q.end > n {
			q.end = n
		}
		if k := len(runs) - 1; k >= 0 && q.from <= runs[k].end {
			if q.end > runs[k].end {
				runs[k].end = q.end
			}
		} else if q.from < q.end {
			runs = append(runs, q)
		}
	}
	return runs
}

var inflaters = sync.Pool{New: func() interface{} { return flate.NewReader(bytes.NewReader(nil)) }}

// seen (nil: not wanted) is given what the block holds now, once it is
// written (nil for a block of zeros): receiver diffs.
func (d *recvDisk) write(h proto.DataHeader, payload []byte, bs int, pool *sync.Pool, seen func([]byte)) error {
	off, ln := int64(h.Offset), int64(h.RawLen)
	switch h.Flags {
	case proto.FlagZero:
		if err := d.dev.Zero(off, ln); err != nil {
			return err
		}
		if seen != nil {
			seen(nil)
		}
	case proto.FlagRaw:
		if int64(len(payload)) != ln {
			return errors.New("raw block has the wrong length")
		}
		if _, err := d.dev.WriteAt(payload, off); err != nil {
			return err
		}
		if seen != nil {
			seen(payload)
		}
	case proto.FlagDeflate:
		raw := pool.Get().([]byte)
		defer pool.Put(raw[:cap(raw)])
		zr := inflaters.Get().(io.ReadCloser)
		defer inflaters.Put(zr)
		if err := zr.(flate.Resetter).Reset(bytes.NewReader(payload), nil); err != nil {
			return err
		}
		if _, err := io.ReadFull(zr, raw[:ln]); err != nil {
			return fmt.Errorf("inflate block at %d: %v", off, err)
		}
		var one [1]byte
		if n, _ := zr.Read(one[:]); n != 0 {
			return fmt.Errorf("inflate block at %d: longer than announced", off)
		}
		if _, err := d.dev.WriteAt(raw[:ln], off); err != nil {
			return err
		}
		if seen != nil {
			seen(raw[:ln])
		}
	default:
		return fmt.Errorf("unknown block encoding %d", h.Flags)
	}
	return nil
}

// OptCardsLeft is the option that names, as a JSON list of inventory.NIC.Key,
// the cards of the source that the new VM has none for.
const OptCardsLeft = "cards_left"

// withCards is the source as the adaptation reads it: it pairs the source's
// cards with the new VM's by their order, so those without one are not in it.
func withCards(m *inventory.Machine, opts map[string]string) *inventory.Machine {
	var left []string
	if json.Unmarshal([]byte(opts[OptCardsLeft]), &left) != nil {
		return m
	}
	return m.WithoutCards(left)
}
