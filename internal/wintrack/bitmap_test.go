package wintrack

import (
	"math/rand"
	"reflect"
	"sort"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

const tib = uint64(1) << 40

// wrote is one write of a test: where, and when the disk had finished it.
type wrote struct {
	off, n uint64
	at     int64
}

// areasFor is the model of the record: every area a write touches, in areas
// of the smallest size (4 KiB, 8 KiB, ...) of which maxPages pages hold them
// all, joined and cut at the end of the disk.
func areasFor(ws []wrote, size int64, maxPages int) (grain uint64, out []transfer.Extent) {
	for grain = Granularity; ; grain *= 2 {
		pages := map[uint64]bool{}
		for _, w := range ws {
			for p := w.off / grain / pageBits; p <= (w.off+w.n-1)/grain/pageBits; p++ {
				pages[p] = true
			}
		}
		if len(pages) <= maxPages {
			break
		}
	}
	for _, w := range ws {
		from, to := w.off/grain*grain, (w.off+w.n+grain-1)/grain*grain
		if to > uint64(size) {
			to = uint64(size)
		}
		out = append(out, transfer.Extent{Offset: int64(from), Length: int64(to - from)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Offset < out[j].Offset })
	k := 0
	for _, e := range out[1:] {
		if l := &out[k]; e.Offset <= l.Offset+l.Length {
			if end := e.Offset + e.Length; end > l.Offset+l.Length {
				l.Length = end - l.Offset
			}
			continue
		}
		k++
		out[k] = e
	}
	return grain, out[:k+1]
}

// holds says whether every byte of a write is in areas (in order, joined).
func holds(areas []transfer.Extent, w wrote) bool {
	i := sort.Search(len(areas), func(i int) bool { return uint64(areas[i].Offset+areas[i].Length) > w.off })
	return i < len(areas) && uint64(areas[i].Offset) <= w.off && uint64(areas[i].Offset+areas[i].Length) >= w.off+w.n
}

// The rule of the record: whatever is written, wherever, in how many places
// and on however large a disk, a write that was finished between the moment a
// token names and the last cut is in the answer. And no more than that: only
// areas that a write touched, as small as the memory allows.
func TestEveryWriteIsInTheAnswer(t *testing.T) {
	coarse := 0
	for seed := int64(1); seed <= 250; seed++ {
		r := rand.New(rand.NewSource(seed))
		size := int64(1+r.Intn(1<<uint(r.Intn(17)))) << 30
		size += int64(r.Intn(1<<20)) * 512
		max := 1 + r.Intn(1<<uint(r.Intn(9)))
		f := newFake()
		tr, _ := start(t, f, Config{MaxPages: max})
		f.noCount = true
		if err := tr.Add(0, size); err != nil {
			t.Fatal(err)
		}
		var all []wrote
		put := func(at int64) {
			// From one sector to several MiB, anywhere, some beside others,
			// some at the very end of the disk.
			n := uint64(1+r.Intn(1<<uint(r.Intn(14)))) * 512
			off := uint64(r.Int63n(size/512)) * 512
			if len(all) > 0 && r.Intn(3) == 0 {
				off = all[r.Intn(len(all))].off + uint64(r.Intn(64))*4096
			}
			if r.Intn(50) == 0 {
				off = uint64(size) - 512
			}
			if off+n > uint64(size) {
				if off >= uint64(size) {
					off = 0
				}
				n = 512
			}
			all = append(all, wrote{off, n, at})
			tr.Record(writeRec(0, off, n, at))
		}
		type cut struct {
			tok string
			at  int64
		}
		var cuts []cut
		for c := 2 + r.Intn(8); c > 0; c-- {
			for i := r.Intn(1 << uint(r.Intn(9))); i > 0; i-- {
				put(f.now())
			}
			// While the cut drains, writes from before it and after it come in.
			late := r.Intn(4)
			f.onMarker = func() {
				tr.mu.Lock()
				T := tr.disks[0].pendingFrom
				tr.mu.Unlock()
				for ; late > 0; late-- {
					put(T - 6 + int64(r.Intn(12)))
				}
			}
			tok, err := tr.Cut(0)
			if err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			cuts = append(cuts, cut{tok, tr.disks[0].lastCut})
		}
		end := cuts[len(cuts)-1].at
		for i, c := range cuts[:len(cuts)-1] {
			got, err := tr.Since(0, c.tok)
			if err != nil {
				t.Fatalf("seed %d: from cut %d: %v", seed, i, err)
			}
			// The markers of the cuts are writes of disk 0 too.
			may := []wrote{{probeOff, markerSizeT, 0}}
			for _, w := range all {
				if w.at > c.at && w.at <= end && !holds(got, w) {
					t.Fatalf("seed %d (%d GiB, %d pages): from cut %d: the write of %d bytes at %d is not in the answer", seed, size>>30, max, i, w.n, w.off)
				}
				if w.at > c.at-f.sl && w.at <= end+f.sl {
					may = append(may, w)
				}
			}
			grain, want := areasFor(may, size, max)
			if grain > Granularity {
				coarse++
			}
			// (Generations kept in case are kept in larger areas.)
			if i >= len(cuts)-1-fineCuts && !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d (%d GiB, %d pages, areas of %d bytes): from cut %d: %d areas named, want %d", seed, size>>30, max, grain, i, len(got), len(want))
			}
		}
		for _, g := range tr.disks[0].hist {
			if len(g.own.pages) > max {
				t.Fatalf("seed %d: %d pages kept, at most %d are allowed", seed, len(g.own.pages), max)
			}
		}
		tr.Close()
	}
	if coarse < 100 {
		t.Fatalf("only %d answers needed larger areas: the test no longer tests them", coarse)
	}
}

// A database on a big disk writes a few hundred MiB in small pages all over
// it between two copies. The record says where, on any size of disk, and what
// it names stays a small part of the disk.
func TestScatteredWritesOnABigDisk(t *testing.T) {
	for _, size := range []uint64{4 * tib, 16 * tib, 64 * tib} {
		f := newFake()
		tr, _ := start(t, f, Config{})
		f.noCount = true
		tr.Add(0, int64(size))
		a, _ := tr.Cut(0)
		r := rand.New(rand.NewSource(1))
		ws := make([]wrote, 100000)
		for i := range ws {
			ws[i] = wrote{off: uint64(r.Int63n(int64(size/8192))) * 8192, n: 8192}
			tr.Record(writeRec(0, ws[i].off, ws[i].n, f.now()))
		}
		tr.Cut(0)
		got, err := tr.Since(0, a)
		if err != nil {
			t.Fatalf("%d TiB: %v", size/tib, err)
		}
		var sum uint64
		for _, e := range got {
			sum += uint64(e.Length)
		}
		for _, w := range ws {
			if !holds(got, w) {
				t.Fatalf("%d TiB: the write at %d is not in the answer", size/tib, w.off)
			}
		}
		if sum > size/100 {
			t.Fatalf("%d TiB: %d GiB named for %d MiB written", size/tib, sum>>30, len(ws)*8192>>20)
		}
	}
}

// All disks together keep to their part of the machine's memory. A disk that
// comes makes the areas of the others larger; no write is lost by it.
func TestAllDisksShareTheMemoryOfTheRecord(t *testing.T) {
	const memory = 2 << 30
	f := newFake()
	tr, _ := start(t, f, Config{Memory: memory})
	f.noCount = true
	r := rand.New(rand.NewSource(1))
	const size = 64 * int64(tib)
	const disks = 6
	var ws [disks][]wrote // at: the generation that was open, the first one ends with cut 1
	var toks [disks][]string
	most := maxPages
	for i := 0; i < disks; i++ {
		if err := tr.Add(uint32(i), size); err != nil {
			t.Fatal(err)
		}
		if tr.most > most {
			t.Fatalf("%d disks: %d pages for a generation, before it were %d", i+1, tr.most, most)
		}
		most = tr.most
		for c := 0; c <= fineCuts; c++ {
			for n := 0; n <= i; n++ {
				tr.mu.Lock()
				for j := 0; j < 11000; j++ {
					w := wrote{uint64(r.Int63n(size/4096)) * 4096, 4096, int64(len(toks[n]) + 1)}
					ws[n] = append(ws[n], w)
					tr.disks[uint32(n)].cur.own.mark(w.off, w.n)
				}
				tr.mu.Unlock()
				tok, err := tr.Cut(uint32(n))
				if err != nil {
					t.Fatal(err)
				}
				toks[n] = append(toks[n], tok)
			}
		}
		got, may := 0, int(recordMost(memory))
		for _, d := range tr.disks {
			for _, g := range append([]*gen{d.cur}, d.hist...) {
				got += len(g.own.pages) * pageBytes
			}
		}
		if most == minPages {
			may = (i + 1) * 13 << 19 // 6.5 MiB each
		}
		if got > may {
			t.Fatalf("%d disks: the record takes %d KiB, may take %d", i+1, got>>10, may>>10)
		}
	}
	if most != minPages {
		t.Fatalf("%d disks: %d pages for a generation", disks, most)
	}
	for n, ts := range toks {
		for c := len(ts) - fineCuts - 1; c < len(ts); c++ {
			got, err := tr.Since(uint32(n), ts[c])
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range ws[n] {
				if w.at > int64(c+1) && !holds(got, w) {
					t.Fatalf("disk %d: from cut %d: the write at %d is not in the answer", n, c+1, w.off)
				}
			}
		}
	}
}

// Maps of areas of any two sizes can be added to each other, in either
// order, and what is added to another stays as it is.
func TestBitmapsOfDifferentAreas(t *testing.T) {
	for seed := int64(1); seed <= 200; seed++ {
		r := rand.New(rand.NewSource(seed))
		var ws []wrote
		maps := [2]*bitmap{newBitmap(0), newBitmap(0)}
		for i := range maps {
			for n := 1 + r.Intn(60); n > 0; n-- {
				w := wrote{off: uint64(r.Int63n(int64(tib))), n: uint64(1 + r.Intn(1<<uint(r.Intn(24))))}
				ws = append(ws, w)
				maps[i].mark(w.off, w.n)
			}
			for n := r.Intn(20); n > 0; n-- {
				maps[i].coarser()
			}
		}
		was := maps[1].extents(int64(tib))
		a, b := newBitmap(0), newBitmap(0)
		a.or(maps[0])
		a.or(maps[1])
		b.or(maps[1])
		b.or(maps[0])
		for _, m := range []*bitmap{a, b} {
			got := m.extents(int64(tib) << 1)
			for _, w := range ws {
				if !holds(got, w) {
					t.Fatalf("seed %d: areas of %d and %d bytes: the write of %d bytes at %d is gone", seed, maps[0].grain, maps[1].grain, w.n, w.off)
				}
			}
		}
		if !reflect.DeepEqual(a.extents(int64(tib)), b.extents(int64(tib))) {
			t.Fatalf("seed %d: the order makes a difference", seed)
		}
		if !reflect.DeepEqual(was, maps[1].extents(int64(tib))) {
			t.Fatalf("seed %d: adding a map to another changed it", seed)
		}
	}
}

// An answer names a bounded number of areas: a disk written in every second
// place of very many is named in larger pieces.
func TestAnswerOfVeryManyPlaces(t *testing.T) {
	f := newFake()
	tr, _ := start(t, f, Config{})
	f.noCount = true
	tr.Add(0, 100*gib)
	a, _ := tr.Cut(0)
	const n = maxExtents + maxExtents/4
	tr.mu.Lock()
	for i := uint64(0); i < n; i++ {
		tr.disks[0].cur.own.mark(i*4*Granularity, 512)
	}
	runs := tr.disks[0].cur.own.runs()
	tr.mu.Unlock()
	if runs < n {
		t.Fatalf("%d areas counted, %d were written", runs, n)
	}
	tr.Cut(0)
	got, err := tr.Since(0, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > maxExtents {
		t.Fatalf("%d areas named", len(got))
	}
	for i := uint64(0); i < n; i += 1001 {
		if w := (wrote{off: i * 4 * Granularity, n: 512}); !holds(got, w) {
			t.Fatalf("the write at %d is not in the answer", w.off)
		}
	}
}

// While areas are joined or listed nobody reads the trace, and what the kernel
// keeps of it runs over: 8 MiB for each CPU are an eighth of a second on the
// busiest machines seen. For 256 GiB written in order it took 1.5 s to make the
// areas twice as large, 2.6 s at a cut and 0.5 s to list them. Measured against
// the marking itself, the best of some tries each: other programs run as well.
func TestTheReaderHardlyWaitsForTheAreas(t *testing.T) {
	const size = 64 << 30
	var mark, list, join time.Duration
	for i := 0; i < 5; i++ {
		var at [4]time.Time
		at[0] = time.Now()
		b := newBitmap(0)
		for off := uint64(0); off < size; off += 1 << 20 {
			b.mark(off, 1<<20)
		}
		at[1] = time.Now()
		b.extents(size)
		at[2] = time.Now()
		b.coarser()
		at[3] = time.Now()
		for k, best := range []*time.Duration{&mark, &list, &join} {
			if d := at[k+1].Sub(at[k]); i == 0 || d < *best {
				*best = d
			}
		}
	}
	if list > 8*mark || join > 8*mark {
		t.Errorf("%v to mark 64 GiB, %v to list the areas, %v to make them twice as large", mark, list, join)
	}
}
