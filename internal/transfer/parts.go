package transfer

// Small written places, copied by themselves.
//
// A database that writes 8 KiB here and there touches almost every block of
// its disk: 16,384 such writes on 64 GiB lie in 14,500 blocks of 1 MiB. Each
// of them was read whole on the source and sent whole, 14 GiB for 128 MiB
// written, in a cutover with the source off. Where the source's record names
// only a little of a block, only that is read and sent now, and the rest of
// the block stays what it is: as the last good copy left it, which by the
// record is what the source still has there.
//
// So it is done only where that is known:
//   - the new VM takes parts of a block (Msg.Parts), and
//   - nothing but the record speaks about the block. One that a copy which did
//     not end wrote, that an earlier try sent although the record did not name
//     it, or that the last copy could not read whole is compared whole, and so
//     is every block once a record was proven wrong.
//
// The record is taken at its word more closely than before: a place that it
// names a little beside the truth used to be healed by the rest of the block. A
// few of these blocks are therefore compared whole after their parts were
// sent, like the check blocks elsewhere on the disk (partsTested).
//
// Space that was free at the last copy, was left out there and belongs to a file
// now is no trap. The Windows agent's record names it, written or not. That of a
// Linux agent does not, and the new VM keeps something else in what was not
// written; but nothing reads it there, the file system knows by itself what was
// not written (TestRealKernelNothingReadsWhatWasNotWritten). Such a block is not
// one of those that are compared whole (LiveAreaHinter): it differs.

import (
	"bytes"
	"compress/flate"
	"math/rand"
	"sort"

	"hcimig/internal/proto"
)

const (
	// partCost: what one more place of a block costs (a read, a frame, a
	// write), as so many bytes of the block. Places closer to each other than
	// that are one, and a block goes in parts while they cost less than half
	// of it.
	partCost = settleGap
	// partRead: places of a block with no more than this between them are read
	// in one go; the disk passes over what lies between anyway.
	partRead = 64 << 10
	// partsTested: how many blocks of a disk are compared whole after their
	// parts were sent.
	partsTested = 16
)

// partsOf: the places of block b to copy by themselves, by what the record
// names (sorted, merged); nil: the block is copied whole.
func partsOf(named []Extent, b, bs, size int64) (parts []Extent) {
	from, to := b*bs, (b+1)*bs
	if to > size {
		to = size
	}
	cost := int64(0)
	for i := sort.Search(len(named), func(i int) bool { return named[i].Offset+named[i].Length > from }); i < len(named) && named[i].Offset < to; i++ {
		off := named[i].Offset / settleGrain * settleGrain
		end := (named[i].Offset + named[i].Length + settleGrain - 1) / settleGrain * settleGrain
		if off < from {
			off = from
		}
		if end > to {
			end = to
		}
		if n := len(parts) - 1; n >= 0 && off-(parts[n].Offset+parts[n].Length) <= partCost {
			cost += end - (parts[n].Offset + parts[n].Length)
			parts[n].Length = end - parts[n].Offset
		} else {
			cost += partCost + end - off
			parts = append(parts, Extent{off, end - off})
		}
		if 2*cost > to-from {
			return nil
		}
	}
	return parts
}

// readsFor: the areas that are read for these places of a block.
func readsFor(parts []Extent) (out []Extent) {
	for _, e := range parts {
		if n := len(out) - 1; n >= 0 && e.Offset-(out[n].Offset+out[n].Length) <= partRead {
			out[n].Length = e.Offset + e.Length - out[n].Offset
		} else {
			out = append(out, e)
		}
	}
	return out
}

// split decides which of the written blocks of sd are copied in parts, and
// which whole.
func (s *sender) split(sd *sendDisk, written []int64, alloc []Extent, haveAlloc bool) (whole []int64, inParts bitset) {
	if !s.parts || len(sd.areas) == 0 {
		return append(whole, written...), nil
	}
	for _, b := range written {
		off, ln := b*sd.bs, sd.lenOf(b)
		if !sd.doubt.has(b) && !coveredBy(sd.free, off, ln) && !(haveAlloc && !overlaps(alloc, off, ln)) && partsOf(sd.areas, b, sd.bs, sd.size) != nil {
			inParts.set(b)
		} else {
			whole = append(whole, b)
		}
	}
	return whole, inParts
}

// lenOf: the length of block b, of which the last of a disk may be shorter.
func (sd *sendDisk) lenOf(b int64) int64 {
	if ln := sd.size - b*sd.bs; ln < sd.bs {
		return ln
	}
	return sd.bs
}

// readFor: the bytes that are read of the source for these written blocks,
// and how many of them go in parts.
func (sd *sendDisk) readFor(written []int64, inParts bitset) (read, n int64) {
	for _, b := range written {
		if !inParts.has(b) {
			read += sd.lenOf(b)
			continue
		}
		n++
		for _, e := range readsFor(partsOf(sd.areas, b, sd.bs, sd.size)) {
			read += e.Length
		}
	}
	return read, n
}

// toTest: some of the blocks that go in parts, to be compared whole after
// that. One that lies partly in free space, or in a range that is read as it
// lies, says nothing about the record.
func (sd *sendDisk) toTest(written []int64, rnd *rand.Rand) (blocks []int64) {
	n := 0
	for _, b := range written {
		if !sd.inParts.has(b) || sd.touchesFree(b, sd.bs) || sd.touchesLive(b, sd.bs) {
			continue
		}
		n++
		if len(blocks) < partsTested {
			blocks = append(blocks, b)
		} else if k := rnd.Intn(n); k < partsTested {
			blocks[k] = b
		}
	}
	sort.Slice(blocks, func(i, j int) bool { return blocks[i] < blocks[j] })
	return blocks
}

// readable: those of the blocks in which no place was found that cannot be
// read.
func (sd *sendDisk) readable(blocks []int64) (out []int64) {
	sd.badMu.Lock()
	defer sd.badMu.Unlock()
	bad := normExtents(append([]Extent(nil), sd.unread...), sd.size)
	for _, b := range blocks {
		if !overlaps(bad, b*sd.bs, 1) {
			out = append(out, b)
		}
	}
	return out
}

// sendParts reads the written places of block b and sends them.
func (s *sender) sendParts(sd *sendDisk, b int64, buf []byte, zw *flate.Writer, zbuf *bytes.Buffer) error {
	parts, zeros := partsOf(sd.areas, b, sd.bs, sd.size), true
	for _, r := range readsFor(parts) {
		p := buf[:r.Length]
		if _, err := s.readPlace(sd, b, p, r.Offset); err != nil {
			return err
		}
		add(&sd.scan, r.Length)
		for ; len(parts) > 0 && parts[0].Offset < r.Offset+r.Length; parts = parts[1:] {
			e := parts[0]
			q := p[e.Offset-r.Offset:][:e.Length]
			hdr, zero := proto.DataHeader{Disk: uint16(sd.idx), Offset: uint64(e.Offset), RawLen: uint32(e.Length)}, IsZero(q)
			if zero {
				hdr.Hash = s.zh.of(len(q))
			} else {
				hdr.Hash, zeros = proto.HashBlock(q), false
			}
			if err := s.put(sd, &hdr, q, zero, zw, zbuf); err != nil {
				return err
			}
		}
	}
	s.o.Seen.noteParts(sd.idx, b)
	sd.countSent(b, zeros)
	return nil
}
