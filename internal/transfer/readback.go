package transfer

import (
	"errors"
	"fmt"
	"math/bits"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// Reading back what was written.
//
// The table holds the hash the sender gave for a block, and a good Sync
// counts as proof that the block is on the storage. A storage that loses a
// write, or puts it elsewhere, says nothing; nor does a fault in this
// machine's memory on the way there. Every later copy then leaves the block
// out, because by the table it is what the source has, and it goes into
// production as it is. Only a compare of everything finds it, and that reads
// the whole source.
//
// So between copies the receiver reads what copies wrote, once, and compares
// it with its table. A block that differs is unknown from then on and is told
// to the next sender like one that a broken copy wrote (sinceGood): it is
// compared, and sent again. The source is not touched, and nobody waits for
// this: a copy or a cutover begins at once and the reading goes on after it.
//
// It is slow on purpose, because many new VMs stand on one storage, next to
// machines at work: one block at a time, for a quarter of the time and at 32
// MiB a second at most, and less while the storage answers more slowly than
// it usually does (backPause, blankCheck.pause).

const (
	backBatch = 8           // blocks read in one step; a copy that begins waits for it
	backRest  = 3           // the storage is left alone this many times as long as a step took ...
	backPace  = 32 << 20    // ... and until no more than this many bytes a second were read
	backWait  = time.Second // while a copy runs, or new disks are read first
)

// backCheck is what the receiver keeps for it, under the session's lock.
type backCheck struct {
	on    bool // the reading runs
	tl    *trace.Logger
	read  int64 // bytes compared since the last word about it
	wrong int64 // blocks that differed since then
}

// backStart is called at the end of every session, with its lock held. It
// does not take blankCheck.mu: a block of a new disk may be being read under
// it, and the copy would end only when the storage has answered.
func (r *Receiver) backStart(tl *trace.Logger) {
	k := &r.blank.back
	k.tl = tl
	left := false
	for _, d := range r.Disks {
		if t := r.tableOf(d); t != nil {
			t.backFresh = false // the copy may have read through the cache
			left = left || len(t.backNext(1)) > 0
		}
	}
	if left && !k.on {
		k.on = true
		go r.backRun()
	}
}

func (r *Receiver) backRun() {
	for {
		wait, over := r.backStep()
		if over {
			return
		}
		time.Sleep(wait)
	}
}

// backStep reads a little of what is left, when no copy runs, and says how
// long to wait before the next step.
func (r *Receiver) backStep() (wait time.Duration, over bool) {
	if !r.session.TryLock() {
		return backWait, false
	}
	defer r.session.Unlock() // nothing is written to the disks during this step
	k := &r.blank
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, tabs := r.blankTables(); len(tabs) > 0 {
		return backWait, false // a cutover waits for those
	}
	for _, dev := range r.Disks {
		t := r.tableOf(dev)
		if t == nil {
			continue
		}
		blocks := t.backNext(backBatch)
		if len(blocks) == 0 || !t.backFresh && !r.backFromStorage(dev, t) {
			continue
		}
		t0 := time.Now()
		wrong := t.backLook(dev, blocks)
		took := time.Since(t0)
		if len(wrong) > 0 && r.backFromStorage(dev, t) {
			wrong = t.backLook(dev, wrong) // a single read can go wrong too
		}
		if len(wrong) > 0 {
			r.backWrong(dev, t, wrong)
		}
		n := int64(len(blocks)) * int64(t.blockSize)
		k.back.read += n
		return backPause(n, took) + k.pause(took/time.Duration(len(blocks)), took), false
	}
	if b := &k.back; b.wrong > 0 {
		b.tl.Event(trace.Warn, "disk.write", fmt.Sprintf("read back between the copies: %d block(s) in all were not what had been written to them; the next copy sends them again", b.wrong), trace.F{"blocks": b.wrong, "read_bytes": b.read})
	} else if b.read > 0 {
		b.tl.Event(trace.Debug, "disk.write", fmt.Sprintf("read back between the copies: %s that copies wrote are on the disks as they were sent", human(b.read)), trace.F{"read_bytes": b.read})
	}
	k.back = backCheck{}
	return 0, true
}

// backPause: how long the storage is left alone after a step that read n
// bytes in this time.
func backPause(n int64, took time.Duration) time.Duration {
	rest := backRest * took
	if pace := time.Duration(n*int64(time.Second)/backPace) - took; pace > rest {
		return pace
	}
	return rest
}

// backFromStorage makes the next reads come from the storage. false: they
// would come from the cache here, and show nothing; this disk is left out.
func (r *Receiver) backFromStorage(dev TargetDisk, t *table) bool {
	dropped, err := dropCache(dev)
	var fe *FlushError
	if errors.As(err, &fe) {
		// The disk tells this once, and it may be about what a copy that
		// broke off has written.
		r.flushFailed(dev, t)
	}
	if t.backFresh = dropped; !dropped {
		t.mu.Lock()
		t.back = nil
		t.mu.Unlock()
	}
	return dropped
}

// backWrong: these blocks are not what the table says. The next copy
// compares them, whatever the source's record names.
func (r *Receiver) backWrong(dev TargetDisk, t *table, blocks []int64) {
	for _, b := range blocks {
		t.mu.Lock()
		t.known[b] = false
		t.parts.drop(b)
		t.mu.Unlock()
		r.since.note(dev.Name(), b, t.blockSize, false)
	}
	r.setSeal("")
	b := &r.blank.back
	if b.wrong == 0 {
		off := blocks[0] * int64(t.blockSize)
		b.tl.Event(trace.Warn, "disk.write", fmt.Sprintf("%s: the block at offset %d is not what a copy wrote there, although the disk had taken it. The next copy sends it again. Look at the storage the new VM is on: it lost or changed data", dev.Name(), off),
			trace.F{"disk_name": dev.Name(), "offset": off})
	}
	b.wrong += int64(len(blocks))
}

func (r *Receiver) tableOf(dev TargetDisk) *table {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tables[dev.Name()]
}

// backNext: up to most blocks that were written and not read back yet.
func (t *table) backNext(most int) (blocks []int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, w := range t.back {
		for ; w != 0 && len(blocks) < most; w &= w - 1 {
			blocks = append(blocks, int64(i)*64+int64(bits.TrailingZeros64(w)))
		}
		if len(blocks) == most {
			break
		}
	}
	return blocks
}

// backLook reads these blocks and returns those that are not what the table
// says; they all count as read back. Of a block that was written in parts
// these are compared; what it holds is known as a whole again then. No copy
// runs.
func (t *table) backLook(dev TargetDisk, blocks []int64) (wrong []int64) {
	buf := AlignedBuf(t.blockSize)
	for _, b := range blocks {
		t.mu.Lock()
		want, known, parts := t.hashes[b], t.known[b], t.parts.by[b]
		t.back.clear(b)
		t.mu.Unlock()
		if !known && len(parts) == 0 {
			continue // its write failed, and the next copy compares it
		}
		p, off := buf, b*int64(t.blockSize)
		if rest := t.size - off; rest < int64(len(p)) {
			p = p[:rest]
		}
		n, _ := dev.ReadAt(p, off)
		is, ok := proto.HashBlock(p), n == len(p)
		if known {
			ok = ok && is == want
		} else {
			for _, w := range parts {
				ok = ok && proto.HashBlock(p[w.Offset-off:][:w.Length]) == w.hash
			}
		}
		if !ok {
			wrong = append(wrong, b)
			continue
		}
		t.mu.Lock()
		t.hashes[b], t.known[b] = is, true
		t.parts.drop(b)
		delete(t.sick, b)
		t.mu.Unlock()
	}
	return wrong
}

// writtenParts: the parts of blocks that were written by themselves, with
// their hashes, since the table last knew the block as a whole. Under
// table.mu.
type writtenParts struct {
	by map[int64][]writtenPart
	n  int
}

type writtenPart struct {
	Extent
	hash proto.Hash
}

// partsKept: with more than this many the others are not read back.
const partsKept = 1 << 17

// add: e was written to block b with this hash (none: a sender that does not
// give one for a part, settle.go). What e covers of older parts is gone.
func (w *writtenParts) add(b int64, e Extent, h proto.Hash) {
	var l []writtenPart
	for _, o := range w.by[b] {
		if o.Offset >= e.Offset+e.Length || e.Offset >= o.Offset+o.Length {
			l = append(l, o)
		}
	}
	w.drop(b)
	if h != (proto.Hash{}) && w.n+len(l) < partsKept {
		l = append(l, writtenPart{e, h})
	}
	if len(l) == 0 {
		return
	}
	if w.by == nil {
		w.by = map[int64][]writtenPart{}
	}
	w.by[b] = l
	w.n += len(l)
}

func (w *writtenParts) drop(b int64) {
	w.n -= len(w.by[b])
	delete(w.by, b)
}
