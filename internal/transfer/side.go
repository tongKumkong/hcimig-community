package transfer

// Several disks at a time.
//
// A final copy goes by the source's record of writes: it reads little and
// waits a lot. For each disk it waits for the 256 check blocks to be found on
// the source's storage, for what the new VM holds there, and for the new VM's
// storage to have written everything. One disk after another these waits add
// up, with the source off. So the disks of a final copy are open side by side,
// as many as the new VM takes (Msg.Open).
//
// The source's storage is not asked for more at once than for one disk: the
// disks share the blocks in work (hand), and with them the memory. Disks that
// lie on different storage then give their data at the same time, and on one
// storage nothing is lost.
//
// That holds for disks that this program reads itself (SharedDisk). Where a
// platform hands the data out, its own rules say how much one disk gets, and
// how much several: those disks go one after another. So do disks that are
// compared whole, each read as fast as its storage gives it, also when the
// record of a disk turns out to be wrong while others are copied.

import (
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"hcimig/internal/proto"
)

// sideMost: so many disks are open at once.
const sideMost = 4

// sideDisks is what the disks of a pass share.
type sideDisks struct {
	all   []*sendDisk // of this pass, by number
	most  int         // at once
	toEnd int32       // those that have not come to their end; atomic
	whole sync.Mutex  // held by the one that is compared whole
	// asks: held while the source is asked about a disk (what is free on it).
	// Several can lie under one file system, which answers one at a time.
	asks sync.Mutex

	mu    sync.Mutex
	begun map[int]*sendDisk // by number: what the receiver says of a disk is said of this one
	hands int               // so many were made
}

// hand is what a block in work takes: memory, and what packs it. There are as
// many as one disk has workers, for all disks together.
type hand struct {
	buf   []byte
	zbuf  bytes.Buffer
	zw    *flate.Writer
	level int
}

// hand waits for one that is free.
func (s *sender) hand() *hand {
	h, level := <-s.hands, int(atomic.LoadInt32(&s.level))
	if h.buf == nil || h.level != level { // the effort is tuned while the copy runs (tune)
		h.zw, h.level = s.packer(&h.zbuf, level), level
	}
	if h.buf == nil {
		h.buf = AlignedBuf(s.bs)
	}
	return h
}

// moreHands: a disk has n workers now.
func (s *sender) moreHands(n int) {
	s.disks.mu.Lock()
	defer s.disks.mu.Unlock()
	for ; s.disks.hands < n; s.disks.hands++ {
		s.hands <- &hand{}
	}
}

// errAside ends the disks beside one that failed.
var errAside = errors.New("stopped: the copy of another disk failed")

// take: what the receiver says of this number from now on is said of sd.
func (s *sender) take(sd *sendDisk) {
	sd.msgs = make(chan Msg, 4)
	s.disks.mu.Lock()
	defer s.disks.mu.Unlock()
	if s.disks.begun == nil {
		s.disks.begun = map[int]*sendDisk{}
	}
	s.disks.begun[sd.idx] = sd
}

func (s *sender) taken(idx int) *sendDisk {
	s.disks.mu.Lock()
	defer s.disks.mu.Unlock()
	return s.disks.begun[idx]
}

// answer waits for what the receiver says next of sd.
func (s *sender) answer(sd *sendDisk, op string) (Msg, error) {
	var m Msg
	select {
	case m = <-sd.msgs:
	case <-s.gone:
		select {
		case m = <-sd.msgs: // said before it went
		default:
			return m, s.goneWhy()
		}
	}
	if m.Op != op {
		return m, fmt.Errorf("expected %q from the receiver, got %q", op, m.Op)
	}
	return m, nil
}

// byRecord: sd is not compared whole, as far as is known.
func (s *sender) byRecord(sd *sendDisk) bool {
	return (sd.haveDelta || s.unchanged.Load()) && !s.distrust.Load() && !s.o.Audit
}

// sideBySide: those of the next disks that are copied together, up to the
// first that is not.
func (s *sender) sideBySide(next []*sendDisk) []*sendDisk {
	n := 0
	for s.disks.most > 1 && n < len(next) && s.byRecord(next[n]) {
		if _, own := next[n].src.(SharedDisk); !own {
			break
		}
		n++
	}
	if n < 1 {
		n = 1
	}
	return next[:n]
}

// sendDisks copies these disks with send and returns the first that failed.
func (s *sender) sendDisks(group []*sendDisk, send func(sd *sendDisk) error) *sendDisk {
	var wg sync.WaitGroup
	var failed atomic.Pointer[sendDisk]
	places := make(chan struct{}, s.disks.most)
	for _, sd := range group {
		places <- struct{}{}
		if failed.Load() != nil {
			break
		}
		wg.Add(1)
		go func(sd *sendDisk) {
			defer wg.Done()
			if sd.err = send(sd); sd.err != nil && failed.CompareAndSwap(nil, sd) {
				for _, o := range group {
					if o != sd {
						o.setFail(errAside)
					}
				}
			}
			sd.judge() // nobody waits for one that did not come that far
			close(sd.over)
			<-places
		}(sd)
	}
	wg.Wait()
	return failed.Load()
}

// judge: the source's record of this disk has passed its tests, or failed one,
// or is not used.
func (sd *sendDisk) judge() {
	select {
	case <-sd.judged:
	default:
		close(sd.judged)
	}
}

// wrongBeside: the record of another disk was proven wrong, so that of sd is
// not relied on either. Asked before sd comes to its end, and answered when
// the disks before it are judged: one after another, each would be compared
// whole after a wrong one, however late that was found out.
func (s *sender) wrongBeside(sd *sendDisk) bool {
	for _, o := range s.disks.all[:sd.idx] {
		<-o.judged
	}
	return s.distrust.Load()
}

// alone waits until no other disk is compared whole. sendDisk lets the next
// one go.
func (s *sender) alone(sd *sendDisk) {
	if !sd.alone {
		s.disks.whole.Lock()
		sd.alone = true
	}
	if s.distrust.Load() {
		s.o.Seen.giveBack(sd.idx)
	}
}

// endsLast: sd is the last disk of this pass to come to its end, and the new
// VM has everything of the others on its disks.
func (s *sender) endsLast(sd *sendDisk) bool {
	if atomic.AddInt32(&s.disks.toEnd, -1) > 0 {
		return false
	}
	for _, o := range s.disks.all {
		if o != sd {
			<-o.over
		}
	}
	return true
}

// together adds up what was counted for these disks, as if they were one.
func together(group []*sendDisk) *sendDisk {
	sum := &sendDisk{}
	for _, sd := range group {
		sum.scan += get(&sd.scan)
		sum.tRead += get(&sd.tRead)
		sum.tTurn += get(&sd.tTurn)
		sum.tWait += get(&sd.tWait)
		sum.tPack += get(&sd.tPack)
		sum.tSend += get(&sd.tSend)
		sum.readBytes += get(&sd.readBytes)
		sum.stats.SentBytes += get(&sd.stats.SentBytes)
		sum.stats.WireBytes += get(&sd.stats.WireBytes)
		sum.stats.ReadErrors += get(&sd.stats.ReadErrors)
		sd.sayMu.Lock()
		if sum.span == nil && sd.running {
			sum.span = sd.span
		}
		sd.sayMu.Unlock()
	}
	return sum
}

// say writes how far sd is into the record, between its beginning and its end.
func (sd *sendDisk) say() bool {
	sd.sayMu.Lock()
	defer sd.sayMu.Unlock()
	if !sd.running {
		return false
	}
	sc := get(&sd.scan)
	sd.span.Progress(fmt.Sprintf("disk %d: %s of %s compared, %s sent", sd.idx, human(sc), human(get(&sd.plan)), human(get(&sd.stats.SentBytes))),
		map[string]interface{}{"disk": sd.idx, "done": sc, "total": get(&sd.plan), "disk_size": sd.size, "sent_bytes": get(&sd.stats.SentBytes),
			"wire_bytes": get(&sd.stats.WireBytes), "read_errors": get(&sd.stats.ReadErrors),
			// Where the workers' time went (ms, added up over the workers).
			"read_ms": get(&sd.tRead) / 1e6, "turn_ms": get(&sd.tTurn) / 1e6, "wait_dest_ms": get(&sd.tWait) / 1e6, "pack_ms": get(&sd.tPack) / 1e6, "send_ms": get(&sd.tSend) / 1e6}, false)
	return true
}

// runs: sd has a step in the record (span) that has not ended.
func (sd *sendDisk) runs(yes bool) {
	sd.sayMu.Lock()
	sd.running = yes
	sd.sayMu.Unlock()
}

// hashList is what the new VM told of the blocks of a disk, in pieces that are
// made when the first of their blocks is told: a copy that goes by the record
// asks for a few blocks all over the disk, and several disks are open then.
type hashList [][]proto.Hash

const hashPiece = 256

func newHashList(blocks int64) hashList {
	return make(hashList, (blocks+hashPiece-1)/hashPiece)
}

func (l hashList) at(b int64) *proto.Hash {
	p := &l[b/hashPiece]
	if *p == nil {
		*p = make([]proto.Hash, hashPiece)
	}
	return &(*p)[b%hashPiece]
}
