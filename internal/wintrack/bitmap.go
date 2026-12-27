package wintrack

import (
	"math/bits"
	"sort"

	"hcimig/internal/transfer"
)

// This is the bitmap of internal/track (unexported there), copied so that
// the two trackers can change on their own. What is cured in one of them is
// cured in the other.

// Granularity is the size of the areas the tracker marks as written, as long
// as the memory allows it (see bitmap): the size of a cluster on nearly every
// volume, and no more than a database writes at once. The copy engine sends
// written areas finer than a block.
const Granularity = 4 << 10

// A page of the bitmap is 64 words of 64 bits: 4096 areas in 512 bytes of
// memory, 16 MiB of disk in areas of 4 KiB. Only pages with a written area
// exist.
const (
	pageWords = 64
	pageBits  = pageWords * 64
	pageBytes = pageWords * 8
)

// maxPages and minPages: what one set of areas may have at most, 8 MiB (enough
// for areas of 4 KiB in 256 GiB of disk, and for areas of 1 MiB all over a disk
// of 64 TiB), and what it may have in any case, 1 MiB, however many disks share
// the memory (recordMost).
const (
	maxPages = 16384
	minPages = 2048
)

// maxExtents is about how many areas one answer names (16 bytes each). A disk
// written in more places than that is read nearly everywhere anyway: its areas
// are joined into larger ones.
const maxExtents = 1 << 20

// recordMost is what the record of all disks together may take of the memory of
// a production machine, which has so many bytes (0: not known): 128 MiB, or a
// 64th of it when that is less.
func recordMost(memory uint64) uint64 {
	if m := memory / 64; m > 0 && m < 128<<20 {
		return m
	}
	return 128 << 20
}

// pagesEach is how many pages a set may have when each of so many disks keeps
// as many sets as sixteenths says (in sixteenths of a set).
func pagesEach(memory uint64, disks, sixteenths int) int {
	n := int(recordMost(memory) / pageBytes * 16 / uint64(disks*sixteenths))
	if n < minPages {
		return minPages
	}
	if n > maxPages {
		return maxPages
	}
	return n
}

type page [pageWords]uint64

// bitmap is a sparse set of areas of one disk. It never has more than max
// pages: when a write needs one more, the areas become twice as large, and
// again until it fits. The set stays complete that way on a disk of any size
// however scattered the writes are; it only names more around each of them.
// (A bound of memory that ended the record made every copy of a server with a
// disk of more than 4 TiB a compare of the whole disk: some 20000 writes all
// over it were enough.)
//
// Why no write is lost by it: an area of 2n bytes begins where an area of n
// bytes begins, so the two halves of the larger one are two areas of the
// smaller size, and it is marked when either of them is.
type bitmap struct {
	grain uint64 // the size of the areas: Granularity times a power of two
	max   int    // pages; 0 = as many as it takes
	pages map[uint64]*page
}

func newBitmap(max int) *bitmap {
	return &bitmap{grain: Granularity, max: max, pages: map[uint64]*page{}}
}

// page is the page pi, made when there is none yet.
func (b *bitmap) page(pi uint64) *page {
	p := b.pages[pi]
	if p == nil {
		p = new(page)
		b.pages[pi] = p
	}
	return p
}

// coarser makes the areas of b twice as large.
func (b *bitmap) coarser() {
	c := bitmap{grain: 2 * b.grain, max: b.max, pages: make(map[uint64]*page, len(b.pages)/2+1)}
	c.fold(b)
	*b = c
}

// limit bounds b, from now on, to max pages.
func (b *bitmap) limit(max int) {
	b.max = max
	b.fit()
}

// fit makes the areas of b larger until it has no more than max pages.
func (b *bitmap) fit() {
	for b.max > 0 && len(b.pages) > b.max {
		b.coarser()
	}
}

// fold adds the areas of o, which are smaller than those of b.
func (b *bitmap) fold(o *bitmap) {
	k := b.grain / o.grain // so many areas of o are one of b
	for pi, op := range o.pages {
		p := b.page(pi / k) // all areas of a page of o lie in this one
		for w, v := range op {
			for j := k; j > 1 && v > 1; j /= 2 {
				v = half(v)
			}
			a := (pi*pageBits + uint64(w)*64) / k
			p[a%pageBits/64] |= v << (a % 64)
		}
	}
}

// half makes one bit of each two neighbouring ones, set when either is.
func half(v uint64) uint64 {
	v = (v | v>>1) & 0x5555555555555555
	v = (v | v>>1) & 0x3333333333333333
	v = (v | v>>2) & 0x0f0f0f0f0f0f0f0f
	v = (v | v>>4) & 0x00ff00ff00ff00ff
	v = (v | v>>8) & 0x0000ffff0000ffff
	return (v | v>>16) & 0x00000000ffffffff
}

// mark records that the bytes [off, off+n) were written: every area they
// touch is marked.
func (b *bitmap) mark(off, n uint64) {
	if n == 0 {
		return
	}
	first, last := off/b.grain, (off+n-1)/b.grain
	for a := first; a <= last; {
		p := b.page(a / pageBits)
		if b.max > 0 && len(b.pages) > b.max {
			b.coarser()
			b.mark(off, n)
			return
		}
		w, sh := a%pageBits/64, a%64
		if sh == 0 && last-a >= 63 {
			p[w] = ^uint64(0)
			a += 64
			continue
		}
		p[w] |= 1 << sh
		a++
	}
}

// or adds every area of o to b.
func (b *bitmap) or(o *bitmap) {
	for b.grain < o.grain {
		b.coarser()
	}
	if b.grain > o.grain {
		b.fold(o)
	} else {
		for pi, op := range o.pages {
			p := b.page(pi)
			for i := range op {
				p[i] |= op[i]
			}
		}
	}
	b.fit()
}

// runs is about how many extents b has (one that goes on from a page into
// the next counts twice).
func (b *bitmap) runs() (n int) {
	for _, p := range b.pages {
		before := uint64(0)
		for _, v := range p {
			n += bits.OnesCount64(v &^ (v<<1 | before))
			before = v >> 63
		}
	}
	return n
}

// named is extents, in larger areas where they would be too many (maxExtents).
func (b *bitmap) named(size int64) []transfer.Extent {
	for b.runs() > maxExtents {
		b.coarser()
	}
	return b.extents(size)
}

// extents lists the marked areas as byte ranges in order, adjacent areas
// joined, the last one cut at the end of the disk.
func (b *bitmap) extents(size int64) []transfer.Extent {
	keys := make([]uint64, 0, len(b.pages))
	for k := range b.pages {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]transfer.Extent, 0, b.runs())
	add := func(area, areas uint64) {
		off, n := int64(area*b.grain), int64(areas*b.grain)
		if off >= size {
			return
		}
		if off+n > size {
			n = size - off
		}
		if k := len(out); k > 0 && out[k-1].Offset+out[k-1].Length == off {
			out[k-1].Length += n
			return
		}
		out = append(out, transfer.Extent{Offset: off, Length: n})
	}
	for _, pi := range keys {
		p := b.pages[pi]
		for w, v := range p {
			for v != 0 {
				sh := bits.TrailingZeros64(v)
				n := bits.TrailingZeros64(^(v >> sh)) // marked ones in a row
				v &^= (1<<n - 1) << sh
				add(pi*pageBits+uint64(w)*64+uint64(sh), uint64(n))
			}
		}
	}
	return out
}
