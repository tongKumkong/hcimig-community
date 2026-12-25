package track

import (
	"path/filepath"
	"sort"

	"hcimig/internal/transfer"
)

// A discard is not a write.
//
// fstrim, once a week on most distributions, and file systems mounted with
// "discard" tell the disk which places nobody wants any more. Until 2026-12-24
// the record took that for writes, and the next copy read all the free space of
// the machine: 1.2 TiB after the night to Monday, an hour and more, and that
// copy can be the final one.
//
// The rule that keeps the record exact. A discard is left out of what was
// written only when both hold:
//   - it lies in the area of one file system that was mounted before this
//     stretch of the record began and is still mounted, the same mount, after it
//     has ended (Mounted). Then the file system itself sent it, for space it has
//     given up, and it writes a place before it reads it again. That write is in
//     the record. What the new VM holds there until then is nobody's;
//   - the disk does not promise zeros after a discard. Kernels before 4.12 knew
//     such a promise, and cleared places with discards that have to read as
//     zeros from then on, for file systems too.
//
// Every other discard counts as a write, as before: a program that clears a
// volume and then writes only what is not zero, a RAID 5, DRBD or an iSCSI target
// may count on the zeros. So do a secure erase (DE) and a write of zeros (N), and
// everything on kernels before 4.8, which show a discard as W.
//
// Two others have to know of a discard all the same:
//   - the end of a final copy, which looks for one moment: a place that was
//     discarded after that moment and read after that does not show what it held
//     then, and at that moment it may have been a file's (Stepped.Begun);
//   - the tests of the record: such a place reads otherwise than when it was
//     copied, and no write was missed (Discarded).

// Mounted is a file system that is mounted, and where it lies.
type Mounted struct {
	// ID names this mount of it: when it is mounted again it has another one.
	ID string
	// On: the areas of the tracked disks that are its own alone, in order and
	// merged, by the disk's name.
	On map[string][]transfer.Extent
}

// isDiscard: a plain discard, "D" with flags after it, not a secure erase ("DE").
func isDiscard(rwbs string) bool {
	return rwbs[0] == 'D' && (len(rwbs) == 1 || rwbs[1] != 'E')
}

// discardGrain: the places that were discarded are kept in areas of the copy
// engine's blocks. They only say what tests nothing, so more than was discarded
// does no harm, and 16 TiB of them take 2 MiB of memory.
const discardGrain = transfer.DefaultBlockSize

func newDiscards() *bitmap { return &bitmap{grain: discardGrain, pages: map[uint64]*page{}} }

// discard takes in a discard of the disk with this name.
func (g *gen) discard(disk string, k kind, off, n uint64) {
	own := false
	for i := 0; i < len(g.owners) && !own; i++ {
		own = within(g.owners[i].On[disk], int64(off), int64(n))
	}
	if !own {
		g.mark(k, off, n)
		return
	}
	if k == kindRqComplete {
		// It was named when it was handed over. A disk that takes several
		// pieces in one request (NVMe) has them all in the length of the first
		// when that is done.
		return
	}
	g.gone.mark(off, n)
	if g.begun != nil {
		g.begun.mark(off, n)
	}
}

// within: [off, off+n) lies in one of the areas (in order, merged).
func within(areas []transfer.Extent, off, n int64) bool {
	i := sort.Search(len(areas), func(i int) bool { return areas[i].Offset+areas[i].Length > off })
	return i < len(areas) && areas[i].Offset <= off && off+n <= areas[i].Offset+areas[i].Length
}

// mountedNow asks for the file systems that are mounted.
func (t *Tracker) mountedNow() []Mounted {
	if t.cfg.Mounted == nil {
		return nil
	}
	t.mu.Lock()
	var names []string
	for n := range t.disks {
		names = append(names, n)
	}
	t.mu.Unlock()
	return t.cfg.Mounted(names)
}

// stillOwn: each of the file systems that had areas on this disk when the
// stretch began is there now, the same mount, and has them still.
func stillOwn(disk string, then, now []Mounted) bool {
	for _, m := range then {
		if len(m.On[disk]) == 0 {
			continue
		}
		found := false
		for _, q := range now {
			if q.ID != m.ID {
				continue
			}
			found = true
			for _, e := range m.On[disk] {
				found = found && within(q.On[disk], e.Offset, e.Length)
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// promisesZeros: the disk says that a discarded place reads as zeros.
func (t *Tracker) promisesZeros(name string) bool {
	return readTrim(filepath.Join(t.cfg.SysBlock, sysName(name), "queue", "discard_zeroes_data")) == "1"
}

// discardsEnd settles what the discards of an ended stretch count as (t.mu
// held): given up, or written after all.
func (d *disk) discardsEnd(g *gen, gaveUp bool) {
	if !gaveUp {
		for _, e := range g.gone.extents(d.size) {
			g.own.mark(uint64(e.Offset), uint64(e.Length))
		}
		g.gone = newDiscards()
	}
	// A block that was written all over is copied again, and is the same on both
	// sides from then on, but for what was discarded since. Of one that was written
	// in places a copy reads only these (transfer/parts.go), and the rest of it
	// reads otherwise still.
	if len(d.gone.pages) > 0 {
		for _, e := range g.own.extents(d.size) {
			d.gone.clear(uint64(e.Offset), uint64(e.Length))
		}
	}
	d.gone.or(g.gone)
	g.gone, g.owners = nil, nil
}

// clear takes every area out that lies wholly in these bytes.
func (b *bitmap) clear(off, n uint64) {
	for a := (off + b.grain - 1) / b.grain; (a+1)*b.grain <= off+n; a++ {
		if p := b.pages[a/pageBits]; p != nil {
			p[a%pageBits/64] &^= 1 << (a % 64)
		}
	}
}

// Discarded returns the blocks of a disk in which file systems gave something up
// since tracking began, but for those that were written all over since then. What
// the disk gives when it is read there can differ from what a copy got, and
// no write was missed.
func (t *Tracker) Discarded(name string) []transfer.Extent {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := t.disks[name]
	if d == nil || len(d.gone.pages) == 0 {
		return nil
	}
	return d.gone.extents(d.size)
}

// LeftOut notes blocks that a copy did not read because they are free. The new
// VM has zeros there, and no write was missed either (Discarded).
func (t *Tracker) LeftOut(name string, areas []transfer.Extent) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if d := t.disks[name]; d != nil {
		for _, e := range areas {
			d.gone.mark(uint64(e.Offset), uint64(e.Length))
		}
	}
}
