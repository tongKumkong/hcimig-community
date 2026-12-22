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
	"sort"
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
	Look func(tl *trace.Logger, targets []TargetInfo) (*inventory.GuestLook, error)
	Logf func(format string, args ...interface{})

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
	run    string // see Status.Run
	mu     sync.Mutex
	tables map[string]*table
	status Status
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
	// Guest: what the last look at the copied disks found (Receiver.Look,
	// asked for with LookOption), and when. Kept until the next look or
	// the end of this run of the program.
	Guest   *inventory.GuestLook `json:"guest,omitempty"`
	GuestAt *time.Time           `json:"guest_at,omitempty"`
	// AddrLook: the answer to the manager's last order to look again
	// whether the source's addresses answer on this machine's network
	// (internal/addrlook; the order "addr-probe").
	AddrLook *AddrLook `json:"addr_look,omitempty"`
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
	// inflight: the last frame of each block whose write has not ended. A
	// later frame for the same block waits for it, so frames of one block
	// reach the disk in arrival order and the table keeps the hash of the
	// frame written last.
	inflight map[int64]*blockWrite
	// hashing: blocks being read from the disk for the hash answer; true
	// once a frame for the block arrived meanwhile (that read may be old
	// or torn data: the writer's hash wins).
	hashing map[int64]bool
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
type blockWrite struct{ done chan struct{} }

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
	t.mu.Unlock()
	return prev, me
}

// endWrite records the outcome of me (ok: the frame with hash h is on the
// disk) and lets the next frame of the block go.
func (t *table) endWrite(b int64, me *blockWrite, ok bool, h proto.Hash) {
	t.mu.Lock()
	if ok {
		t.hashes[b], t.known[b] = h, true
	} else {
		t.known[b] = false
	}
	if t.inflight[b] == me {
		delete(t.inflight, b)
	}
	t.mu.Unlock()
	close(me.done)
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
	inOrder := true
	for i, d := range src {
		if targets[i].Size() < d.Size {
			inOrder = false
		}
	}
	out := make([]TargetDisk, len(src))
	if inOrder {
		copy(out, targets)
		return out, false, nil
	}
	si := make([]int, len(src))
	for i := range si {
		si[i] = i
	}
	sort.SliceStable(si, func(a, b int) bool { return src[si[a]].Size > src[si[b]].Size })
	ts := append([]TargetDisk(nil), targets...)
	sort.SliceStable(ts, func(a, b int) bool { return ts[a].Size() > ts[b].Size() })
	for k, i := range si {
		if ts[k].Size() < src[i].Size {
			return nil, false, fmt.Errorf("no destination disk is large enough for source disk %d (%s, %d bytes)", i, src[i].Name, src[i].Size)
		}
		out[i] = ts[k]
	}
	return out, true, nil
}

type recvDisk struct {
	idx     int
	dev     TargetDisk
	tab     *table
	size    int64
	hashWG  sync.WaitGroup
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
	lastProg                 time.Time
	// diffs (Msg.Diffs): before a block is written, what it held is read
	// and the 4 KiB pieces that differ are kept (diffAt, by the block's
	// offset; at most diffKeep blocks), for the blocks the sender names at
	// disk_end as missed by the record.
	diffs  bool
	diffMu sync.Mutex
	diffAt map[int64]BlockDiff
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
	r.session.Lock()
	defer r.session.Unlock()
	step := "disk.open"
	var cur *recvDisk
	defer func() {
		if err != nil {
			c.WriteJSON(Msg{Op: "error", Error: err.Error()})
			r.setStatus(func(s *Status) { s.Phase = "failed"; s.LastError = err.Error() })
			why, dropped := r.wasDropped(c)
			if cur != nil && cur.span != nil && !cur.span.Ended() {
				cur.span.Set("written_bytes", atomic.LoadInt64(&cur.written))
				if dropped {
					cur.span.Skip(why)
				} else {
					cur.span.End(err)
				}
			} else if dropped {
				// A person stopped the copy: said once, by the one who
				// closed the connection (pass.stop), not as a failure.
			} else if step != "finalize" {
				tl.Failed(step, "receiving failed", err, trace.F{"peer": c.RemoteAddr().String()})
			}
		}
	}()
	workers := r.Workers
	if workers <= 0 {
		workers = 4
	}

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
	mapped, reordered, err := mapDisks(hello.Machine.Disks, r.Disks)
	if err != nil {
		return false, err
	}
	var targets []TargetInfo
	for i, t := range mapped {
		targets = append(targets, TargetInfo{Disk: i, Device: t.Name(), Size: t.Size()})
	}
	if hello.Final && hello.ResumeFinal && r.lastFinal != nil && hello.FinalID != "" && hello.FinalID == r.lastFinalID {
		lf := *r.lastFinal
		tl.Event(trace.Info, "finalize", "this final pass was already finished and the guest adapted in an earlier try; the result is sent again, nothing is adapted twice",
			trace.F{"ok": lf.OK, "peer": c.RemoteAddr().String()})
		ok := Msg{Op: "hello_ok", Targets: targets, BlockSize: bs, AlreadyFinal: true, OK: lf.OK, Log: lf.Log}
		if err = c.WriteJSON(ok); err != nil {
			return false, err
		}
		var bye Msg
		c.ReadJSON(&bye)
		return false, nil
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
		s.Phase, s.Machine, s.Disks, s.LastError = "syncing", hello.Machine, len(mapped), ""
		s.Passes++
	})
	// The seal of the last pass that ended well, if nothing has touched the
	// disks since (PassMemo). The sender decides what to make of it.
	if err = c.WriteJSON(Msg{Op: "hello_ok", Targets: targets, BlockSize: bs, Ping: hello.Ping, Seal: r.currentSeal()}); err != nil {
		return false, err
	}
	if hello.Ping {
		c.StartKeepalive(PingEvery, PingIdle)
	}

	// Buffers: one frame can hold a full block plus the header.
	pool := sync.Pool{New: func() interface{} { return AlignedBuf(bs + 64) }}
	sem := make(chan struct{}, workers)
	zh := newZeroHashes(bs)
	defer func() {
		if cur != nil {
			atomic.StoreInt32(&cur.stop, 1)
			cur.writeWG.Wait()
			cur.hashWG.Wait()
		}
	}()

	wrote := false          // a block was written in this session
	ended := map[int]bool{} // disks of this session that ended without an error
	for {
		t0 := time.Now()
		typ, p, rerr := c.ReadFrame(func(n int) []byte {
			if n <= bs+64 {
				return pool.Get().([]byte)
			}
			return make([]byte, n)
		})
		if cur != nil {
			atomic.AddInt64(&cur.idleNS, int64(time.Since(t0)))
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
			if cur == nil || int(h.Disk) != cur.idx {
				return false, errors.New("data for a disk that is not open")
			}
			d := cur
			if !wrote {
				// From the first block written, the disks are no longer
				// what the last pass left.
				wrote = true
				r.setSeal("")
			}
			off, ln := int64(h.Offset), int64(h.RawLen)
			if off%int64(bs) != 0 || ln <= 0 || ln > int64(bs) || off+ln > d.size {
				return false, fmt.Errorf("data block out of range (offset %d length %d)", off, ln)
			}
			t0 = time.Now()
			sem <- struct{}{}
			atomic.AddInt64(&d.queueNS, int64(time.Since(t0)))
			d.writeProgress(false)
			d.writeWG.Add(1)
			blk := off / int64(bs)
			prev, me := d.tab.beginWrite(blk)
			go func(frame []byte) {
				w0 := time.Now()
				defer func() {
					atomic.AddInt64(&d.writeNS, int64(time.Since(w0)))
					if cap(frame) == bs+64 {
						pool.Put(frame[:cap(frame)])
					}
					<-sem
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
				werr := d.write(h, payload, bs, &pool, seen)
				d.tab.endWrite(blk, me, werr == nil, h.Hash)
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
				if cur != nil {
					return false, errors.New("disk_begin while another disk is open")
				}
				if m.Disk < 0 || m.Disk >= len(mapped) {
					return false, fmt.Errorf("unknown disk %d", m.Disk)
				}
				dev := mapped[m.Disk]
				if m.Size <= 0 || m.Size > dev.Size() {
					return false, fmt.Errorf("source disk %d is %d bytes, destination %s is only %d", m.Disk, m.Size, dev.Name(), dev.Size())
				}
				d := &recvDisk{idx: m.Disk, dev: dev, size: m.Size, lastProg: time.Now(), diffs: m.Diffs}
				d.tab = r.tableFor(dev, bs, m.Size, m.Rehash)
				d.span = tl.Step("disk.write", trace.F{"disk": m.Disk, "disk_name": dev.Name(), "size": m.Size, "device_size": dev.Size(), "rehash": m.Rehash})
				cur = d
				r.setStatus(func(s *Status) { s.Disk = m.Disk })
				if err = c.WriteJSON(Msg{Op: "disk_ready", Disk: m.Disk, Size: dev.Size(), BlockSize: bs}); err != nil {
					return false, err
				}
				d.hashWG.Add(1)
				go func() {
					defer d.hashWG.Done()
					if herr := r.streamHashes(c, d, bs, zh, workers, tl); herr != nil {
						r.logf("hashing %s: %v", dev.Name(), herr)
						c.WriteJSON(Msg{Op: "error", Error: "hashing destination disk: " + herr.Error()})
					}
				}()
			case "disk_end":
				if cur == nil || m.Disk != cur.idx {
					return false, errors.New("disk_end for a disk that is not open")
				}
				d := cur
				d.writeWG.Wait()
				d.hashWG.Wait()
				s0 := time.Now()
				serr := d.dev.Sync()
				atomic.AddInt64(&d.writeNS, int64(time.Since(s0)))
				cur = nil
				st := DiskStats{Disk: d.idx, WriteErrors: atomic.LoadInt64(&d.werrs), WrittenBytes: atomic.LoadInt64(&d.written)}
				st.RecvIdleMS, st.WriteQueueMS, st.WriteMS = d.timesMS()
				if d.diffs && m.Stats != nil && len(m.Stats.MissedAt) > 0 {
					st.MissedDiffs = d.missedDiffs(m.Stats.MissedAt)
				}
				d.span.Set("idle_ms", st.RecvIdleMS)
				d.span.Set("queue_ms", st.WriteQueueMS)
				d.span.Set("write_ms", st.WriteMS)
				d.span.Set("sync_ms", time.Since(s0).Milliseconds())
				ack := Msg{Op: "disk_ack", Disk: d.idx, Stats: &st}
				if d.firstEr != nil {
					ack.Error = d.firstEr.Error()
				}
				if serr != nil {
					st.WriteErrors++
					ack.Error = "sync: " + serr.Error()
				}
				r.logf("disk %d -> %s: wrote %s", d.idx, d.dev.Name(), human(st.WrittenBytes))
				d.span.Set("written_bytes", st.WrittenBytes)
				d.span.Set("write_errors", st.WriteErrors)
				if st.WriteErrors > 0 {
					d.span.Set("first_error_offset", d.errOff)
					d.span.End(errors.New(ack.Error))
				} else {
					d.span.EndMsg(nil, fmt.Sprintf("disk %d -> %s: wrote %s", d.idx, d.dev.Name(), human(st.WrittenBytes)))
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
					r.setSeal("") // the adaptation changes the disks
					// ... behind the block tables: a later session (a cutover
					// run again after a failed adaptation) reads the disks
					// again instead of trusting hashes of what the copy wrote.
					r.mu.Lock()
					r.tables = nil
					r.mu.Unlock()
					step = "finalize"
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
						fsp := tl.Step("finalize", trace.F{"options": opts, "os": hello.Machine.OS, "firmware": fw, "disks": len(targets)})
						var log string
						var ferr error
						if r.FinalizeT != nil {
							log, ferr = r.FinalizeT(tl, hello.Machine, targets, m.Options)
						} else {
							log, ferr = r.Finalize(hello.Machine, targets, m.Options)
						}
						fsp.End(ferr)
						// The adaptation wrote through other devices: what
						// this device caches may be stale.
						r.dropCaches(tl)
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
					} else {
						r.setSeal("")
					}
				}
				if err = c.WriteJSON(done); err != nil {
					return false, err
				}
				// The sender closes when it has read the answer; closing
				// first, with a ping of its still unread, can cost it the
				// answer (proto.Conn.DrainPeer).
				c.DrainPeer(donePeerWait)
				if lookAfter {
					// The pass is answered and the source has let go: the
					// look delays nothing there. The session is still
					// held, so no pass writes meanwhile (the next one
					// waits for its hello to be answered).
					r.look(tl, targets)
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
// copy: for a test start, on a platform's clone of the new VM. m is the
// machine the disks were copied from (as the last pass's sender described
// it) and opts the options a final pass would have carried. The disks are
// matched to m's as a pass matches them. It holds the session, so no pass
// writes meanwhile; a machine that takes passes is never told to (the
// manager sends it only to a test clone). The result is in Status, as
// after a final pass.
func (r *Receiver) Adapt(tl *trace.Logger, m *inventory.Machine, opts map[string]string) (ok bool, log string, err error) {
	if m == nil || len(m.Disks) == 0 {
		return false, "", errors.New("no machine to adapt for")
	}
	if r.Finalize == nil && r.FinalizeT == nil {
		return false, "", errors.New("no finalize step configured on this receiver")
	}
	r.session.Lock()
	defer r.session.Unlock()
	mapped, _, err := mapDisks(m.Disks, r.Disks)
	if err != nil {
		tl.Failed("finalize", "the disks of this machine do not match the copied machine's", err, nil)
		r.setStatus(func(s *Status) { s.Phase, s.LastError, s.Finalized, s.Log = "failed", err.Error(), false, "" })
		return false, "", err
	}
	var targets []TargetInfo
	for i, t := range mapped {
		targets = append(targets, TargetInfo{Disk: i, Device: t.Name(), Size: t.Size()})
	}
	r.setSeal("")
	r.mu.Lock()
	r.tables = nil
	r.mu.Unlock()
	r.lastFinal, r.lastFinalID = nil, ""
	r.setStatus(func(s *Status) {
		s.Phase, s.Machine, s.Disks, s.LastError, s.Finalized, s.Log = "finalizing", m, len(mapped), "", false, ""
	})
	r.logf("adapting the system on this machine's disks to the new hardware (no copy: a test start)")
	names := []string{}
	for k := range opts {
		names = append(names, k)
	}
	sort.Strings(names)
	fw := m.Firmware
	if v := opts["firmware"]; v != "" {
		fw = v
	}
	fsp := tl.Step("finalize", trace.F{"options": names, "os": m.OS, "firmware": fw, "disks": len(targets), "test": true})
	var ferr error
	if r.FinalizeT != nil {
		log, ferr = r.FinalizeT(tl, m, targets, opts)
	} else {
		log, ferr = r.Finalize(m, targets, opts)
	}
	fsp.End(ferr)
	r.dropCaches(tl)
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

// donePeerWait: how long the receiver waits, at most, for the sender to
// close after the pass's last answer. The sender closes at once; this only
// bounds the wait for one that has gone.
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

// dropCaches drops the cache of every target disk (CacheDropper).
// look runs Look, records it and puts what it found into the status (the
// manager reads it there). A look that fails is a line in the record,
// never a pass's failure, and leaves the last look's result as it was.
func (r *Receiver) look(tl *trace.Logger, targets []TargetInfo) {
	sp := tl.Step("guest.look", trace.F{"disks": len(targets)})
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

func (r *Receiver) dropCaches(tl *trace.Logger) {
	for _, d := range r.Disks {
		if cd, ok := d.(CacheDropper); ok {
			if err := cd.DropCache(); err != nil {
				tl.Event(trace.Warn, "finalize", fmt.Sprintf("dropping the cache of %s after the adaptation: %v", d.Name(), err), nil)
			}
		}
	}
}

func (r *Receiver) tableFor(dev TargetDisk, bs int, size int64, rehash bool) *table {
	r.mu.Lock()
	t := r.tables[dev.Name()]
	r.mu.Unlock()
	n := (size + int64(bs) - 1) / int64(bs)
	fresh := t == nil || t.blockSize != bs || t.size != size || rehash
	if fresh {
		// Every block not known is read from the disk: not from pages
		// cached before something else (an adaptation) wrote it. Not under
		// r.mu (a sync of a whole device may take a while); one session at
		// a time builds tables.
		if cd, ok := dev.(CacheDropper); ok {
			if err := cd.DropCache(); err != nil {
				r.logf("dropping the cache of %s: %v (blocks are read through it)", dev.Name(), err)
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tables == nil {
		r.tables = map[string]*table{}
	}
	if fresh {
		t = &table{blockSize: bs, size: size, hashes: make([]proto.Hash, n), known: make([]bool, n)}
		r.tables[dev.Name()] = t
	}
	return t
}

// streamHashes sends the hash of every block of the target, in order.
// Blocks the receiver wrote itself are known; the rest are read from disk.
func (r *Receiver) streamHashes(c *proto.Conn, d *recvDisk, bs int, zh *zeroHashes, workers int, tl *trace.Logger) (err error) {
	t := d.tab
	n := int64(len(t.hashes))
	known := int64(0)
	t.mu.Lock()
	for _, k := range t.known {
		if k {
			known++
		}
	}
	t.mu.Unlock()
	sp := tl.Step("disk.hash", trace.F{"disk": d.idx, "disk_name": d.dev.Name(), "blocks": n, "known_blocks": known, "workers": workers, "block_size": bs})
	var readBlocks int64
	defer func() {
		sp.Set("read_blocks", readBlocks)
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
	bufs := make([][]byte, workers)
	for i := range bufs {
		bufs[i] = AlignedBuf(bs)
	}
	for start := int64(0); start < n; start += chunk {
		if atomic.LoadInt32(&d.stop) != 0 {
			return nil
		}
		end := start + chunk
		if end > n {
			end = n
		}
		var need []int64
		t.mu.Lock()
		for b := start; b < end; b++ {
			if !t.known[b] {
				need = append(need, b)
			}
		}
		t.mu.Unlock()
		if len(need) > 0 {
			var wg sync.WaitGroup
			var firstErr atomic.Value
			next := int64(-1)
			for w := 0; w < workers && w < len(need); w++ {
				wg.Add(1)
				go func(buf []byte) {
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
						p := buf[:ln]
						if !t.beginHash(b) {
							continue // a frame was written: its hash is in the table
						}
						if m, err := d.dev.ReadAt(p, off); int64(m) != ln {
							t.endHash(b, false, proto.Hash{})
							if err == nil {
								err = io.ErrUnexpectedEOF
							}
							firstErr.Store(fmt.Errorf("read %s at %d: %v", d.dev.Name(), off, err))
							return
						}
						var hb proto.Hash
						if IsZero(p) {
							hb = zh.of(int(ln))
						} else {
							hb = proto.HashBlock(p)
						}
						t.endHash(b, true, hb)
					}
				}(bufs[w])
			}
			wg.Wait()
			if e, _ := firstErr.Load().(error); e != nil {
				return e
			}
			r.setStatus(func(s *Status) { s.Hashed += int64(len(need)) * int64(bs) })
			readBlocks += int64(len(need))
			sp.Progress(fmt.Sprintf("disk %d: hashed %d of %d blocks", d.idx, start, n), trace.F{"disk": d.idx, "done": start, "total": n, "read_blocks": readBlocks}, false)
		}
		out = out[:0]
		t.mu.Lock()
		for b := start; b < end; b++ {
			out = append(out, t.hashes[b][:]...)
		}
		t.mu.Unlock()
		if err := c.WriteHashes(uint16(d.idx), uint64(start), out); err != nil {
			return err
		}
	}
	return nil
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
