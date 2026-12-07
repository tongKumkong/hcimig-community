package track

import (
	"math/bits"
	"sort"

	"hcimig/internal/transfer"
)

// Granularity is the size of the areas the tracker marks as written. The
// copy engine reads blocks of 64 KiB to 8 MiB (1 MiB by default), so a finer
// grain would buy nothing.
const Granularity = 64 << 10

// pageWords: a page of the bitmap is 64 words of 64 bits, 4096 areas of
// 64 KiB, 256 MiB of disk in 512 bytes of memory. Only pages with a written
// area exist, so a disk of several terabytes of which a few gigabytes are
// written costs kilobytes; a fully written 2 TiB disk costs 4 MiB.
const (
	pageWords = 64
	pageBits  = pageWords * 64
)

type page [pageWords]uint64

// bitmap is a sparse set of 64 KiB areas of one disk.
type bitmap struct {
	pages map[uint64]*page
}

func newBitmap() *bitmap { return &bitmap{pages: map[uint64]*page{}} }

// mark records that the bytes [off, off+n) were written: every area they
// touch is marked.
func (b *bitmap) mark(off, n uint64) {
	if n == 0 {
		return
	}
	first, last := off/Granularity, (off+n-1)/Granularity
	for a := first; a <= last; {
		pi, bit := a/pageBits, a%pageBits
		p := b.pages[pi]
		if p == nil {
			p = new(page)
			b.pages[pi] = p
		}
		w, sh := bit/64, bit%64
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
	for pi, op := range o.pages {
		p := b.pages[pi]
		if p == nil {
			p = new(page)
			b.pages[pi] = p
		}
		for i := range op {
			p[i] |= op[i]
		}
	}
}

// extents lists the marked areas as byte ranges in order, adjacent areas
// joined, the last one cut at the end of the disk.
func (b *bitmap) extents(size int64) []transfer.Extent {
	keys := make([]uint64, 0, len(b.pages))
	for k := range b.pages {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	var out []transfer.Extent
	add := func(area uint64) {
		off := int64(area * Granularity)
		if off >= size {
			return
		}
		n := int64(Granularity)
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
				sh := uint64(bits.TrailingZeros64(v))
				v &^= 1 << sh
				add(pi*pageBits + uint64(w)*64 + sh)
			}
		}
	}
	return out
}
