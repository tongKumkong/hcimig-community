package transfer

import (
	"math/bits"
	"sort"
	"time"
)

// Places that programs write to all the time: the log of a file system or of a
// database, the entry of a file in its folder.
//
// A round reads what was written up to the moment of its step, and shows that moment
// when nothing of it is written to again before the next step. On Linux a step takes a
// few milliseconds. Windows tells of a write only some 10 ms after it, so there a round
// takes 100 to 500 ms, and one place that is written to more often spoils every round.
// (Lab, 2026-12-26: 0 of 60 rounds held over a FAT32 volume with one program that wrote
// every 20 ms, because of one entry of a folder, and 0 of 60 over all volumes of a busy
// Windows Server 2025, because of the logs of NTFS.)
//
// So a place that was read and written to again is read right before the moments of the
// next steps, and once more right after them, before the record tells anything. What was
// not written to between the first of these reads and the moment, or between the moment
// and the end of the second one, was read as it was at the moment. (A write that was on
// its way then is there or not, as after a power cut.) What is written there later does
// not matter. Only what was written to on both sides is read when the record has told of
// it, as before.
//
// The time between these reads and the moment is what counts. All such places together
// take some 15 ms, and a log is written to every few. So they are read in parts: those
// that are written to most often last before the moment, and first after it, and only
// little with them.

// Looker is a Settler whose steps take that long. StepAround is Step(false), with each of
// before called right before the step's moment and each of after right after it, one after
// the other. StepAreas.Late says for each of before what was written from its beginning up
// to the moment, StepAreas.Soon for each of after what was written from the moment on and
// had begun when that one was over (nil: not known).
type Looker interface {
	Looks() bool
	StepAround(before, after []func()) (at time.Time, areas []StepAreas, err error)
}

const (
	// hotAhead is read with each such place at least: a log goes on from there. (NTFS
	// writes to each page of its log three or four times, by turns with a copy of it
	// 64 KiB further on, and then goes on to the next page.) With the end of what was
	// written in one piece it is twice as much as that was, up to hotFar.
	hotAhead = 64 << 10
	hotFar   = 4 << 20
	// hotRounds: a place that was not written to for so many rounds is read like others.
	hotRounds = 5
	// hotNext is read next to the moment, before it and after it, at the most, and by no
	// more reads than there are readers. A part further away has twice as much of both.
	// hotRead: what a read costs beside the bytes, in bytes.
	hotNext = 128 << 10
	hotRead = 64 << 10
	// hotMost: no more is read before a moment, and after it. That has to be short.
	hotMost = 8 << 20
)

// looks is what the rounds know of such places.
type looks struct {
	st   Looker               // nil: its steps are short
	hot  []map[int64]hotPlace // per disk: each of them (settleGrain)
	read [][]Extent           // per disk: what was read around the last step's moment
	was  [][]Extent           // the same of the step before
	held [][]Extent           // of read: what is as it was at the moment
	data []map[int64][]byte   // of held: what was written since the step before
	n    int                  // how many steps had something read around them
}

type hotPlace struct {
	seen  uint32 // the rounds in which it was written to, the last one in the lowest bit
	ahead int64  // how much after it is read with it
}

// ahead is what is read right before the next moment, part after part, and right after it,
// the last part first: whole pieces, per disk, none of them in two parts. nil: nothing.
func (z *settling) ahead() (parts [][][]Extent) {
	type piece struct {
		disk int
		Extent
		heat float64 // how often it was written to, for the time that reading it takes
	}
	var all []piece
	for i, hot := range z.look.hot {
		var at, behind []Extent
		for g, p := range hot {
			at, behind = append(at, Extent{g * settleGrain, settleGrain}), append(behind, Extent{(g + 1) * settleGrain, p.ahead})
		}
		at = z.wide(i, at, true)
		first := len(all)
		for _, l := range [][]Extent{at, SubtractExtents(z.wide(i, behind, true), at)} {
			inBlocks(l, int64(z.s.bs), func(off, n int64) { all = append(all, piece{i, Extent{off, n}, 0}) })
		}
		own := all[first:]
		sort.Slice(own, func(i, k int) bool { return own[i].Offset < own[k].Offset })
		for g, p := range hot {
			end := (g + 1) * settleGrain
			k := sort.Search(len(own), func(k int) bool { return own[k].Offset+own[k].Length > g*settleGrain })
			own[k].heat += float64(bits.OnesCount32(p.seen))
			if k++; k < len(own) && own[k].Offset == end { // what comes after it
				own[k].heat += float64(bits.OnesCount32(p.seen))
			}
		}
	}
	for i := range all {
		all[i].heat /= float64(all[i].Length + hotRead)
	}
	sort.Slice(all, func(i, k int) bool { return all[i].heat > all[k].heat })
	left := int64(hotMost)
	if left > z.room/4 {
		left = z.room / 4
	}
	n, bytes := 0, int64(0) // of the last part
	for _, q := range all {
		if left -= q.Length; left < 0 {
			break
		}
		if k := len(parts); k == 0 || n == settleReaders<<(k-1) || bytes+q.Length > hotNext<<(k-1) {
			parts, n, bytes = append(parts, make([][]Extent, len(z.disks))), 0, 0
		}
		part := parts[len(parts)-1]
		part[q.disk], n, bytes = append(part[q.disk], q.Extent), n+1, bytes+q.Length
	}
	for i, k := 0, len(parts)-1; i < k; i, k = i+1, k-1 {
		parts[i], parts[k] = parts[k], parts[i]
	}
	for _, part := range parts {
		for i := range part {
			part[i] = normExtents(part[i], z.disks[i].Info().Size)
		}
	}
	return parts
}

// step is the step at the end of a round.
func (z *settling) step(big bool) (at time.Time, areas []StepAreas, err error) {
	k := &z.look
	k.data, k.held, k.was, k.read = nil, nil, k.read, make([][]Extent, len(z.disks))
	var parts [][][]Extent
	if k.st != nil && !big {
		parts = z.ahead()
	}
	if parts == nil {
		if at, areas, err = z.st.Step(false); err != nil {
			err = z.lost(err, nil)
		}
		return at, areas, err
	}
	first, second := make([]map[int64][]byte, len(z.disks)), make([]map[int64][]byte, len(z.disks))
	for i := range z.disks {
		first[i], second[i] = map[int64][]byte{}, map[int64][]byte{}
	}
	var bad error
	n := len(parts)
	before, after := make([]func(), n), make([]func(), n)
	for p := range parts {
		part := parts[p]
		look := func(data []map[int64][]byte) func() {
			return func() {
				if bad == nil {
					_, bad = z.readTo(data, part)
				}
			}
		}
		before[p], after[n-1-p] = look(first), look(second)
	}
	at, areas, err = k.st.StepAround(before, after)
	if err != nil {
		return at, nil, z.lost(err, nil)
	}
	if bad != nil {
		return at, nil, bad
	}
	k.n++
	k.data, k.held = make([]map[int64][]byte, len(z.disks)), make([][]Extent, len(z.disks))
	for i := range areas {
		a, size := &areas[i], z.disks[i].Info().Size
		var held, soon []Extent
		for p, part := range parts {
			k.read[i] = append(k.read[i], part[i]...)
			if p < len(a.Late) {
				held = append(held, SubtractExtents(part[i], wholePieces(a.Late[p], size))...)
			}
			if q := n - 1 - p; q < len(a.Soon) && a.Unseen == "" {
				soon = append(soon, SubtractExtents(part[i], wholePieces(a.Soon[q], size))...)
			}
		}
		held = normExtents(held, size)
		soon = SubtractExtents(normExtents(soon, size), held)
		inBlocks(soon, settleGrain, func(off, _ int64) { first[i][off/settleGrain] = second[i][off/settleGrain] })
		k.read[i], k.held[i] = normExtents(k.read[i], size), normExtents(append(held, soon...), size)
		written := normExtents(a.Written, size)
		a.Written = SubtractExtents(written, k.held[i])
		k.data[i] = map[int64][]byte{}
		inBlocks(wholePieces(SubtractExtents(written, a.Written), size), settleGrain, func(off, _ int64) { k.data[i][off/settleGrain] = first[i][off/settleGrain] })
	}
	return at, areas, nil
}

// again: the round that read did not hold. What was read around the moment of the step l
// after it is part of the next one. A place that was read for this round, around its moment or
// later, and written to since is read around the next moments, and so is what follows the
// end of what was written there in one piece.
func (z *settling) again(read [][]Extent, l []StepAreas) {
	k := &z.look
	if k.st == nil {
		return
	}
	for i, m := range k.data {
		for g, p := range m {
			if z.mem[i][g] == nil {
				z.held += int64(len(p))
			}
			z.mem[i][g] = p
		}
	}
	k.data = nil
	for i := range l {
		for g, p := range k.hot[i] {
			if p.seen <<= 1; p.seen&(1<<(hotRounds+1)-1) == 0 {
				delete(k.hot[i], g)
			} else {
				k.hot[i][g] = p
			}
		}
		written := func(g, ahead int64) { k.hot[i][g] = hotPlace{k.hot[i][g].seen | 1, ahead} }
		for _, e := range normExtents(l[i].Begun, z.disks[i].Info().Size) {
			hot := false
			inBlocks([]Extent{e}, settleGrain, func(off, n int64) {
				if overlaps(read[i], off, n) || k.was != nil && overlaps(k.was[i], off, n) {
					written(off/settleGrain, hotAhead)
					hot = true
				}
			})
			if hot {
				far := 2 * e.Length
				if far < hotAhead {
					far = hotAhead
				} else if far > hotFar {
					far = hotFar
				}
				written((e.Offset+e.Length-1)/settleGrain, far)
			}
		}
	}
}

// wholePieces is ext in whole pieces (settleGrain), in order and merged.
func wholePieces(ext []Extent, size int64) []Extent {
	l := make([]Extent, len(ext))
	for i, e := range ext {
		from := e.Offset / settleGrain * settleGrain
		l[i] = Extent{from, (e.Offset+e.Length+settleGrain-1)/settleGrain*settleGrain - from}
	}
	return normExtents(l, size)
}

// SubtractExtents is a without b (both in order and merged).
func SubtractExtents(a, b []Extent) []Extent {
	var out []Extent
	j := 0
	for _, e := range a {
		pos, end := e.Offset, e.Offset+e.Length
		for j < len(b) && b[j].Offset+b[j].Length <= pos {
			j++
		}
		for k := j; k < len(b) && b[k].Offset < end; k++ {
			if b[k].Offset > pos {
				out = append(out, Extent{Offset: pos, Length: b[k].Offset - pos})
			}
			if e := b[k].Offset + b[k].Length; e > pos {
				pos = e
			}
		}
		if pos < end {
			out = append(out, Extent{Offset: pos, Length: end - pos})
		}
	}
	return out
}
