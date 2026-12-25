package track

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

const tib = uint64(1) << 40

// wrote is one event of a write of a test: where, and the generation that was
// open when it came (the first one ends with cut 1).
type wrote struct {
	off, n uint64
	gen    int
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

// The rule of the record: whatever is written, wherever, in how many places and
// on however large a disk, a write that was under way or began after the moment
// a token names is in the answer, and what began after it is in Begun. And no
// more than that: only areas that a write touched, as small as the memory allows.
func TestEveryWriteIsInTheAnswer(t *testing.T) {
	coarse := 0
	for seed := int64(1); seed <= 80; seed++ {
		r := rand.New(rand.NewSource(seed))
		size := int64(1+r.Intn(1<<uint(r.Intn(17)))) << 30
		max := 1 + r.Intn(1<<uint(r.Intn(9)))
		began := time.Now()
		k, sys := newFake(), newFakeSys(t)
		sys.file("sda/size", fmt.Sprint(size/512))
		tr := newTracker(Config{SysBlock: sys.dir, Settle: time.Millisecond, MaxPages: max}.withDefaults(), k, "boot-1")
		if err := tr.Add("sda"); err != nil {
			t.Fatal(err)
		}
		requests, steps := r.Intn(2) == 0, r.Intn(2) == 0
		var queued, done, onWay []wrote
		sectors := uint64(0)
		put := func(gen int) {
			n := uint64(1+r.Intn(1<<uint(r.Intn(12)))) * 512
			w := wrote{uint64(r.Int63n(size/512)) * 512, n, gen}
			if len(queued) > 0 && r.Intn(3) == 0 {
				w.off = queued[r.Intn(len(queued))].off + uint64(r.Intn(64))*4096
			}
			if w.off+w.n > uint64(size) {
				w.off, w.n = uint64(size)-512, 512
			}
			queued, onWay = append(queued, w), append(onWay, w)
			sectors += w.n / 512
			k.emit(bio("8,0", "W", w.off/512, w.n/512))
		}
		finish := func(gen int) {
			for ; requests && len(onWay) > 0 && r.Intn(4) > 0; onWay = onWay[1:] {
				w := onWay[0]
				k.emit(rq("8,0", "W", w.off/512, w.n/512))
				w.gen = gen
				done = append(done, w)
			}
		}
		toks := []string{""}
		for requests && len(done) == 0 {
			put(1) // (until its first completion event a disk counts as one without them)
			finish(1)
		}
		for c := 2 + r.Intn(8); c > 0; c-- {
			for i := r.Intn(1 << uint(r.Intn(8))); i > 0; i-- {
				put(len(toks))
				finish(len(toks))
			}
			if !requests {
				sys.counters(sectors, 0)
			}
			// What the agent has not read yet when it cuts is in the generation
			// after the cut too: more than the model has.
			if err := tr.ping(10 * time.Second); err != nil {
				t.Fatal(err)
			}
			from := len(toks) - 1
			if from > 1 && r.Intn(3) == 0 {
				from--
			}
			if !steps || from == 0 {
				toks = append(toks, mustCut(t, tr))
				continue
			}
			got := mustStep(t, tr, toks[from])
			toks = append(toks, got.Token)
			for _, w := range queued {
				if w.gen > from && !holds(got.Begun, w) {
					t.Fatalf("seed %d: step %d from cut %d: the write at %d is not in Begun", seed, len(toks)-1, from, w.off)
				}
			}
			for _, w := range done {
				if w.gen > from && !holds(got.Written, w) {
					t.Fatalf("seed %d: step %d from cut %d: the write at %d is not in Written", seed, len(toks)-1, from, w.off)
				}
			}
		}
		last := len(toks) - 1
		for c := 1; c < last; c++ {
			got, err := tr.Since("sda", toks[c])
			if err != nil {
				t.Fatalf("seed %d: from cut %d: %v", seed, c, err)
			}
			var in []wrote
			for _, w := range append(append([]wrote(nil), queued...), done...) {
				if w.gen > c {
					in = append(in, w)
				}
				// Without completion events, what was handed over in the last
				// seconds may still be on its way.
				if (w.gen > c || !requests && time.Since(began) < lateFor) && !holds(got, w) {
					t.Fatalf("seed %d (%d GiB, %d pages): from cut %d: the write of %d bytes at %d is not in the answer", seed, size>>30, max, c, w.n, w.off)
				}
			}
			if len(in) == 0 {
				continue
			}
			grain, want := areasFor(in, size, max)
			if grain > Granularity {
				coarse++
			}
			// (Generations kept in case are kept in larger areas, and steps
			// are joined.)
			if requests && !steps && c >= last-fineCuts && !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d (%d GiB, %d pages, areas of %d bytes): from cut %d: %d areas named, want %d", seed, size>>30, max, grain, c, len(got), len(want))
			}
		}
		if n := pagesOf(tr); n > 19*max+27*((max+15)/16) {
			t.Fatalf("seed %d: %d pages kept, a set may have %d", seed, n, max)
		}
		tr.Close()
	}
	if coarse < 50 {
		t.Fatalf("only %d answers needed larger areas: the test no longer tests them", coarse)
	}
}

// pagesOf counts the pages of every set of areas that the record keeps.
func pagesOf(tr *Tracker) (n int) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	sets := map[*bitmap]bool{nil: true}
	add := func(b *bitmap) {
		if !sets[b] {
			sets[b] = true
			n += len(b.pages)
		}
	}
	for _, d := range tr.disks {
		for _, g := range append([]*gen{d.cur}, d.hist...) {
			add(g.own)
			add(g.begun)
			add(g.carry)
		}
		for _, l := range d.late {
			add(l.own)
		}
	}
	return n
}

// All disks together keep to their part of the machine's memory. A disk that
// comes makes the areas of the others larger; no write is lost by it.
func TestAllDisksShareTheMemoryOfTheRecord(t *testing.T) {
	const memory = 4 << 30
	k, sys, proc := newFake(), newFakeSys(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(proc, "meminfo"), []byte(fmt.Sprintf("MemTotal:       %d kB\nMemFree:  1 kB\n", memory>>10)), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := newTracker(Config{SysBlock: sys.dir, Proc: proc, Settle: time.Millisecond}.withDefaults(), k, "boot-1")
	defer tr.Close()
	r := rand.New(rand.NewSource(1))
	const size = 64 * int64(tib)
	ws := map[string][]wrote{}
	toks := map[string][]string{}
	most := maxPages
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("sd%c", 'a'+i)
		sys.disk(name, fmt.Sprintf("8:%d", 16*i))
		sys.file(name+"/size", fmt.Sprint(size/512))
		if err := tr.Add(name); err != nil {
			t.Fatal(err)
		}
		if tr.most > most {
			t.Fatalf("%d disks: %d pages for a set, before it were %d", i+1, tr.most, most)
		}
		most = tr.most
		for c := 0; c <= fineCuts; c++ {
			tr.mu.Lock()
			for n, d := range tr.disks {
				for j := 0; j < 7000; j++ {
					w := wrote{uint64(r.Int63n(size/4096)) * 4096, 4096, len(toks[n]) + 1}
					ws[n] = append(ws[n], w)
					d.cur.own.mark(w.off, w.n)
				}
			}
			tr.mu.Unlock()
			for n := range tr.disks {
				tok, err := tr.Cut(n)
				if err != nil {
					t.Fatal(err)
				}
				toks[n] = append(toks[n], tok)
			}
		}
		if got, may := pagesOf(tr)*pageBytes, int(recordMost(memory)); got > may && most > minPages {
			t.Fatalf("%d disks: the record takes %d KiB, may take %d", i+1, got>>10, may>>10)
		} else if most == minPages && got > (i+1)*21<<20 {
			t.Fatalf("%d disks: the record takes %d KiB", i+1, got>>10)
		}
	}
	if most != minPages {
		t.Fatalf("5 disks: %d pages for a set", most)
	}
	for n, ts := range toks {
		for c := len(ts) - fineCuts - 1; c < len(ts); c++ {
			got, err := tr.Since(n, ts[c])
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range ws[n] {
				if w.gen > c+1 && !holds(got, w) {
					t.Fatalf("%s: from cut %d: the write at %d is not in the answer", n, c+1, w.off)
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
	tr, _, _ := startFake(t)
	c := mustCut(t, tr)
	const n = maxExtents + maxExtents/4
	tr.mu.Lock()
	d := tr.disks["sda"]
	d.size = 100 << 30
	d.cur.begun = newBitmap(0)
	for i := uint64(0); i < n; i++ {
		d.cur.own.mark(i*4*Granularity, 512)
		d.cur.begun.mark(i*4*Granularity, 512)
	}
	d.cur.own.mark(90<<30, 512)
	tr.mu.Unlock()
	mustCut(t, tr)
	tr.mu.Lock()
	written, begun, err := tr.since("sda", c)
	tr.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	w, b := written.extents(100<<30), begun.extents(100<<30)
	if len(w) > maxExtents || len(b) > maxExtents {
		t.Fatalf("%d and %d areas named", len(w), len(b))
	}
	for i := uint64(0); i < n; i += 1001 {
		if p := (wrote{off: i * 4 * Granularity, n: 512}); !holds(w, p) || !holds(b, p) {
			t.Fatalf("place %d is gone", i)
		}
	}
	if !holds(w, wrote{off: 90 << 30, n: 512}) || holds(b, wrote{off: 90 << 30, n: 512}) {
		t.Fatal("the write that had begun before")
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
