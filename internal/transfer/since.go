package transfer

import (
	"fmt"
	mathbits "math/bits"
	"sort"

	"hcimig/internal/trace"
)

// A copy that breaks off, and the next try.
//
// The seal of the last good copy (PassMemo) is gone with the first block
// that a later copy writes. Until 2026-12-24 a copy that broke off after
// that, for a lost connection or anything else, cost a compare of every
// disk: 500 GiB read again for 2 GiB written, in a cutover with the source
// off already. The receiver now also keeps, since the last good copy, which
// blocks were written (sinceGood), and tells the next sender (GoodCopy):
// what can differ is what the source's record names as written since that
// copy, and those blocks.
//
// Nothing of what tests the record is lost with the connection. A block
// that a sender sends although its source's record did not name it is marked
// (proto.FlagOutside) and kept apart, and the next try, or the next copy,
// judges it as this one would have (judgeEarlier).

// GoodCopy (hello_ok) says that the new VM's disks are what the last copy
// that ended well left (Seal), but for the blocks written since by copies
// that did not end.
type GoodCopy struct {
	Seal string `json:"seal"`
	// Wrote: per disk, the areas that hold those blocks (areas close to each
	// other are made one when there are many).
	Wrote [][]Extent `json:"wrote"`
	// Outside: per disk, the offsets of those of them that were sent
	// although the source's record did not name them.
	Outside [][]int64 `json:"outside,omitempty"`
}

const outsideMost = 4096 // blocks outside the record kept in all: with more, everything is compared

var sinceMost = 8192 // areas told, or asked for, per disk; the tests take fewer

// sinceGood is the receiver's side of it. Used under the session's lock.
type sinceGood struct {
	seal    string // of the last good copy; "": nothing to go by
	bs      int
	devs    []string // the disks it was written to, in the source's order
	by      map[string]*sinceDisk
	outside int
}

type sinceDisk struct{ wrote, outside bitset }

// newSince begins after a good copy onto these disks.
func newSince(seal string, bs int, disks []TargetDisk) sinceGood {
	s := sinceGood{seal: seal, bs: bs, by: map[string]*sinceDisk{}}
	for _, d := range disks {
		s.devs = append(s.devs, d.Name())
		s.by[d.Name()] = &sinceDisk{}
	}
	return s
}

// answerLost: the sender goes by the good copy before the last one (last is
// the seal it knows): it never had the answer to the last one, or threw its
// result away, so for the sender that was a copy that did not end. It is one
// here too then, unless something was written since.
func (r *Receiver) answerLost(last string) {
	if last != "" && last == r.former.seal && r.currentSeal() != "" {
		r.since, r.former = r.former, sinceGood{}
		r.setSeal("")
	}
}

// note: block b of dev is about to be written.
func (s *sinceGood) note(dev string, b int64, bs int, outside bool) {
	if s.seal == "" {
		return
	}
	d := s.by[dev]
	if d == nil || bs != s.bs {
		*s = sinceGood{}
		return
	}
	d.wrote.set(b)
	if outside && d.outside.set(b) {
		if s.outside++; s.outside > outsideMost {
			*s = sinceGood{}
		}
	}
}

// tell: what a sender that copies onto disks in blocks of bs can go by; nil:
// nothing.
func (s *sinceGood) tell(disks []TargetDisk, bs int) *GoodCopy {
	if s.seal == "" || s.bs != bs || len(disks) != len(s.devs) {
		return nil
	}
	g := &GoodCopy{Seal: s.seal, Wrote: make([][]Extent, len(disks)), Outside: make([][]int64, len(disks))}
	for i, t := range disks {
		if t.Name() != s.devs[i] {
			return nil
		}
		d := s.by[t.Name()]
		g.Wrote[i] = d.wrote.areas(int64(bs), sinceMost)
		d.outside.each(func(b int64) { g.Outside[i] = append(g.Outside[i], b*int64(bs)) })
	}
	return g
}

// bitset: one bit per block, as long as it has to be.
type bitset []uint64

// set reports whether b was not in it.
func (x *bitset) set(b int64) bool {
	if n := b/64 + 1 - int64(len(*x)); n > 0 {
		*x = append(*x, make([]uint64, n)...)
	}
	w, m := &(*x)[b/64], uint64(1)<<uint(b%64)
	was := *w&m != 0
	*w |= m
	return !was
}

func (x bitset) has(b int64) bool {
	return b/64 < int64(len(x)) && x[b/64]&(1<<uint(b%64)) != 0
}

// clear reports whether b was in it.
func (x bitset) clear(b int64) bool {
	was := x.has(b)
	if was {
		x[b/64] &^= 1 << uint(b%64)
	}
	return was
}

func (x bitset) each(f func(b int64)) {
	for i, w := range x {
		for ; w != 0; w &= w - 1 {
			f(int64(i)*64 + int64(mathbits.TrailingZeros64(w)))
		}
	}
}

// areas: the blocks as areas, at most this many: those close to each other
// become one until it fits.
func (x bitset) areas(bs int64, most int) []Extent {
	for gap := int64(0); ; gap = 2*gap + 1 {
		var out []Extent
		end := int64(0) // the block after the last area
		x.each(func(b int64) {
			if n := len(out); n > 0 && b-end <= gap {
				out[n-1].Length = (b+1)*bs - out[n-1].Offset
			} else {
				out = append(out, Extent{Offset: b * bs, Length: bs})
			}
			end = b + 1
		})
		if len(out) <= most {
			return out
		}
	}
}

// ---------------------------------------------------------------------------
// The sender's side

// noteOutside: this pass sent the block at off of disk although its source's
// record did not name it. Kept here too: the frame may be lost on its way.
func (s *Seen) noteOutside(disk int, off int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.outside == nil {
		s.outside = map[int]map[int64]bool{}
	}
	if s.outside[disk] == nil {
		s.outside[disk] = map[int64]bool{}
	}
	if m := s.outside[disk]; len(m) < outsideMost {
		m[off] = true
	}
	s.mu.Unlock()
}

// outsideOf: those blocks of disk, from the tries of this pass so far.
func (s *Seen) outsideOf(disk int) map[int64]bool {
	out := map[int64]bool{}
	if s != nil {
		s.mu.Lock()
		for off := range s.outside[disk] {
			out[off] = true
		}
		s.mu.Unlock()
	}
	return out
}

// withEarlier adds to what the source's record names (named, nil for a disk
// it says nothing of) the blocks that copies which did not end wrote to the
// new VM since the last good one, and those that tries of this pass sent
// (doubt: these alone, per disk).
func (s *sender) withEarlier(named []*[]Extent, good *GoodCopy, sizes []int64) (out []*[]Extent, doubt []bitset) {
	out, doubt = append(out, named...), make([]bitset, len(named))
	var blocks, areas int64
	for i := range out {
		if out[i] == nil {
			continue
		}
		var more []Extent
		if good != nil {
			more = append(more, good.Wrote[i]...)
		}
		for off := range s.o.Seen.outsideOf(i) {
			more = append(more, Extent{Offset: off, Length: int64(s.bs)})
		}
		if len(more) == 0 {
			continue
		}
		more = normExtents(more, sizes[i])
		for _, e := range more {
			blocks += (e.Length + int64(s.bs) - 1) / int64(s.bs)
		}
		for _, b := range blocksOf(more, int64(s.bs), (sizes[i]+int64(s.bs)-1)/int64(s.bs)) {
			doubt[i].set(b)
		}
		areas += int64(len(more))
		all := normExtents(append(more, *out[i]...), sizes[i])
		out[i] = &all
	}
	if blocks > 0 {
		s.o.Trace.Event(trace.Info, "source.go-on", fmt.Sprintf("a copy that did not end wrote to the new VM since the last good one: the %d block(s) of %s in question are compared too, and not the whole disks", blocks, human(int64(s.bs))),
			trace.F{"blocks": blocks, "areas": areas})
		s.o.Logf("a copy that did not end wrote to the new VM since the last good one: those %d blocks are compared too, not the whole disks", blocks)
	}
	return out, doubt
}

// noteUnread keeps a block with an unreadable place for the next copy. With
// more areas than a memo names there will be none, and they are not collected
// further: a disk that lost a head has millions. badMu held.
func (sd *sendDisk) noteUnread(off, ln int64) {
	if sd.unreadMany {
		return
	}
	sd.unread = append(sd.unread, Extent{Offset: off, Length: ln})
	if len(sd.unread) >= 4*unreadMost {
		sd.unread = normExtents(sd.unread, sd.size)
		sd.unreadMany = len(sd.unread) > 2*unreadMost
	}
}

// withUnread adds the blocks that the last copy could not read whole
// (PassMemo.Unread) to what this one compares, and returns them.
func (s *sender) withUnread(deltas []*[]Extent, sizes []int64) [][]int64 {
	out := make([][]int64, len(deltas))
	l := s.o.Last
	if l == nil || len(l.Unread) != len(deltas) {
		return out
	}
	bs := int64(s.bs)
	for i := range deltas {
		if len(l.Unread[i]) == 0 || deltas[i] == nil && !s.unchanged.Load() {
			continue // none, or the whole disk is compared
		}
		all := append([]Extent(nil), l.Unread[i]...)
		out[i] = blocksOf(normExtents(all, sizes[i]), bs, (sizes[i]+bs-1)/bs)
		if deltas[i] != nil {
			all = append(all, *deltas[i]...)
		}
		all = normExtents(all, sizes[i])
		deltas[i] = &all
		s.o.Trace.Event(trace.Info, "source.changed-areas", fmt.Sprintf("disk %d: %d block(s) with a place that the last copy could not read are read again", i, len(out[i])),
			trace.F{"disk": i, "blocks": len(out[i])})
		s.o.Logf("disk %d: reading again %d block(s) that the last copy could not read whole", i, len(out[i]))
	}
	return out
}

// judgeEarlier decides on the blocks of disk i that an earlier try or copy
// sent although the source's record did not name them. named: what the record
// names now. missed: it still does not, so it missed a write. later: read on
// a running source by an earlier try of this pass, so they may have been
// written after its cut: the next copy's record decides (PassMemo.Pending),
// as it does after a copy that did not break. After a final copy none comes:
// the record is asked now.
func (s *sender) judgeEarlier(i int, d SourceDisk, named []Extent, good *GoodCopy) (missed, later []int64) {
	lr, ok := d.(LiveReader)
	live := ok && lr.ReadsLive()
	mine := s.o.Seen.outsideOf(i)
	all := map[int64]bool{}
	for off := range mine {
		all[off] = true
	}
	if good != nil {
		for _, off := range good.Outside[i] {
			all[off] = true
		}
	}
	for off := range all {
		switch {
		case overlaps(named, off, int64(s.bs)):
		case live && mine[off]:
			later = append(later, off)
		default:
			missed = append(missed, off)
		}
	}
	for _, l := range [][]int64{missed, later} {
		sort.Slice(l, func(a, b int) bool { return l[a] < l[b] })
	}
	if s.o.Final && !s.o.Audit && len(later) > 0 {
		missed, later = addOffsets(missed, s.notWrittenSince(i, d, later)), nil
	}
	if len(missed) > 0 {
		free, l := s.lookOn(i, d.Info().Size), missed
		missed = nil
		for _, off := range l {
			if !overlaps(free, off, int64(s.bs)) { // else it may read otherwise without a write
				missed = append(missed, off)
			}
		}
	}
	return missed, later
}

// countEarlier adds what earlier tries found to the figures of this one.
func (s *sender) countEarlier(sd *sendDisk) {
	bs := int64(s.bs)
	_, again := sd.src.(DuringTracker)
	switch {
	case !sd.auditOn:
		if len(sd.later) > 0 && !s.distrust.Load() {
			sd.stats.CheckPending = addOffsets(sd.stats.CheckPending, sd.later)
		}
	case again && sd.live:
		sd.mu.Lock()
		for _, off := range sd.later {
			sd.missCand = append(sd.missCand, off/bs)
		}
		sd.mu.Unlock()
	default:
		sd.missedWas = addOffsets(sd.missedWas, sd.later)
	}
	if sd.auditOn {
		for _, off := range sd.missedWas {
			sd.missed(off/bs, bs)
		}
	}
}

// addOffsets merges two lists of offsets.
func addOffsets(a, b []int64) []int64 {
	have := map[int64]bool{}
	var out []int64
	for _, l := range [][]int64{a, b} {
		for _, off := range l {
			if !have[off] {
				have[off] = true
				out = append(out, off)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
