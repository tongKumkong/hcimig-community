package track

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// mounts stands for the file systems that are mounted: one on sda1, unless a
// test says otherwise.
type mounts struct {
	now   []Mounted
	asked int
}

func onSda1(id string) Mounted {
	return Mounted{ID: id, On: map[string][]transfer.Extent{"sda": {ext(1<<20, 1<<30-1<<20)}}}
}

func startMounted(t *testing.T) (*Tracker, *fakeKernel, *fakeSys, *mounts) {
	t.Helper()
	k, sys, m := newFake(), newFakeSys(t), &mounts{now: []Mounted{onSda1("a")}}
	cfg := Config{SysBlock: sys.dir, DrainTimeout: 2 * time.Second, Settle: time.Millisecond, Logf: func(string, ...interface{}) {},
		Mounted: func(disks []string) []Mounted {
			if !reflect.DeepEqual(disks, []string{"sda"}) {
				t.Errorf("asked for the file systems on %q", disks)
			}
			m.asked++
			return m.now
		}}
	tr := newTracker(cfg.withDefaults(), k, "boot-1")
	t.Cleanup(func() { tr.Close() })
	if err := tr.ping(time.Second); err != nil {
		t.Fatal(err)
	}
	if err := tr.Add("sda"); err != nil {
		t.Fatal(err)
	}
	return tr, k, sys, m
}

const mib = 1 << 20

// The night's fstrim gives up all free space. The next copy reads what was
// written and nothing else; the places are named apart until they are written
// to again, and the kernel's counters, which count discards, still agree.
func TestWhatAMountedFileSystemDiscardsIsNoWrite(t *testing.T) {
	tr, k, sys, _ := startMounted(t)
	t1 := mustCut(t, tr)
	k.emit(
		bio("8,0", "D", 300*2048, 200*2048), // 200 MiB at 300 MiB
		rq("8,0", "D", 300*2048, 200*2048),
		bio("8,1", "DS", 599*2048, 2048), // through the partition: at 600 MiB
		bio("8,0", "W", 10*2048, 8),
		rq("8,0", "W", 10*2048, 8),
	)
	sys.counters(8, 200*2048)
	t2 := mustCut(t, tr)
	if got, err := tr.Since("sda", t1); err != nil || !reflect.DeepEqual(got, []transfer.Extent{ext(10*mib, Granularity)}) {
		t.Fatalf("written: %v %v", got, err)
	}
	if got, want := tr.Discarded("sda"), []transfer.Extent{ext(300*mib, 200*mib), ext(600*mib, mib)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("discarded: %v, want %v", got, want)
	}
	k.emit(bio("8,0", "W", 400*2048+100, 8), rq("8,0", "W", 400*2048+100, 8))
	sys.counters(16, 200*2048)
	t3 := mustCut(t, tr)
	at := int64(400*mib + 100*512/Granularity*Granularity)
	if got, err := tr.Since("sda", t2); err != nil || !reflect.DeepEqual(got, []transfer.Extent{ext(at, 2*Granularity)}) {
		t.Fatalf("written later: %v %v", got, err)
	}
	// Only what was written of that block is copied: the rest reads otherwise still.
	if got, want := tr.Discarded("sda"), []transfer.Extent{ext(300*mib, 200*mib), ext(600*mib, mib)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("discarded, and written in one place since: %v, want %v", got, want)
	}
	// Two copies back: both writes, and no more.
	if got, err := tr.Since("sda", t1); err != nil || len(got) != 2 {
		t.Fatalf("written since the first cut: %v %v", got, err)
	}
	// All of it is written, with the end of the one before and the start of the next.
	k.emit(bio("8,0", "W", 400*2048-8, 1032), rq("8,0", "W", 400*2048-8, 1032), bio("8,0", "W", 400*2048+1024, 1032), rq("8,0", "W", 400*2048+1024, 1032))
	sys.counters(16+2064, 200*2048)
	mustCut(t, tr)
	if got, err := tr.Since("sda", t3); err != nil || !reflect.DeepEqual(got, []transfer.Extent{ext(400*mib-Granularity, mib+2*Granularity)}) {
		t.Fatalf("written all over: %v %v", got, err)
	}
	if got, want := tr.Discarded("sda"), []transfer.Extent{ext(300*mib, 100*mib), ext(401*mib, 99*mib), ext(600*mib, mib)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("discarded and not written all over since: %v, want %v", got, want)
	}
}

// What a copy left out as free reads otherwise than on the new VM, and no write was
// missed: it is named with what was discarded, until all of a block is written.
func TestWhatACopyLeftOutIsNamedAsDiscarded(t *testing.T) {
	tr, k, sys, _ := startMounted(t)
	t1 := mustCut(t, tr)
	tr.LeftOut("sda", []transfer.Extent{ext(100*mib, 50*mib), ext(700*mib, mib)})
	tr.LeftOut("sdz", []transfer.Extent{ext(0, mib)}) // a disk without a record
	if got, want := tr.Discarded("sda"), []transfer.Extent{ext(100*mib, 50*mib), ext(700*mib, mib)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("left out: %v, want %v", got, want)
	}
	k.emit(bio("8,0", "W", 120*2048, 8), rq("8,0", "W", 120*2048, 8))
	sys.counters(8, 0)
	mustCut(t, tr)
	if got, err := tr.Since("sda", t1); err != nil || !reflect.DeepEqual(got, []transfer.Extent{ext(120*mib, Granularity)}) {
		t.Fatalf("written: %v %v", got, err)
	}
	if got, want := tr.Discarded("sda"), []transfer.Extent{ext(100*mib, 50*mib), ext(700*mib, mib)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("left out, and written in one place since: %v, want %v", got, want)
	}
	k.emit(bio("8,0", "W", 120*2048, 2048), rq("8,0", "W", 120*2048, 2048))
	sys.counters(8+2048, 0)
	mustCut(t, tr)
	if got, want := tr.Discarded("sda"), []transfer.Extent{ext(100*mib, 20*mib), ext(121*mib, 29*mib), ext(700*mib, mib)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("left out and not written all over since: %v, want %v", got, want)
	}
}

// What is written and discarded between two copies, in either order, was
// written: the record does not say which came first on the disk.
func TestADiscardTakesNoWriteOutOfTheRecord(t *testing.T) {
	for _, l := range [][]string{
		{bio("8,0", "W", 20*2048, 8), bio("8,0", "D", 20*2048, 2048)},
		{bio("8,0", "D", 20*2048, 2048), bio("8,0", "W", 20*2048, 8)},
	} {
		tr, k, sys, _ := startMounted(t)
		t1 := mustCut(t, tr)
		k.emit(l...)
		sys.counters(0, 0)
		mustCut(t, tr)
		if got, err := tr.Since("sda", t1); err != nil || !reflect.DeepEqual(got, []transfer.Extent{ext(20*mib, Granularity)}) {
			t.Errorf("%q: written: %v %v", l, got, err)
		}
		if got := tr.Discarded("sda"); !reflect.DeepEqual(got, []transfer.Extent{ext(20*mib, mib)}) {
			t.Errorf("%q: discarded: %v", l, got)
		}
	}
}

// Every discard that may stand for zeros somebody counts on is a write.
func TestDiscardsThatCountAsWrites(t *testing.T) {
	const at, n = 40 * 2048, 2 * 2048
	place := ext(40*mib, 2*mib)
	for name, c := range map[string]struct {
		before, during func(*fakeSys, *mounts)
		line           string
	}{
		"no file system there":        {before: func(_ *fakeSys, m *mounts) { m.now = nil }},
		"half of it outside of one":   {before: func(_ *fakeSys, m *mounts) { m.now[0].On["sda"][0].Offset = 41 * mib }},
		"over the border of two":      {before: func(_ *fakeSys, m *mounts) { m.now = twoOnSda(41 * mib) }},
		"mounted after the copy":      {before: func(_ *fakeSys, m *mounts) { m.now = nil }, during: func(_ *fakeSys, m *mounts) { m.now = []Mounted{onSda1("a")} }},
		"not mounted any more":        {during: func(_ *fakeSys, m *mounts) { m.now = nil }},
		"mounted again":               {during: func(_ *fakeSys, m *mounts) { m.now = []Mounted{onSda1("b")} }},
		"its volume lies elsewhere":   {during: func(_ *fakeSys, m *mounts) { m.now = []Mounted{twoOnSda(500 * mib)[0]} }},
		"the disk promises zeros":     {before: func(s *fakeSys, _ *mounts) { s.file("sda/queue/discard_zeroes_data", "1") }},
		"it began to promise them":    {during: func(s *fakeSys, _ *mounts) { s.file("sda/queue/discard_zeroes_data", "1") }},
		"a secure erase":              {line: bio("8,0", "DE", at, n)},
		"a write of zeros":            {line: bio("8,0", "N", at, n)},
		"a kernel that shows it as W": {line: bio("8,0", "WS", at, n)},
	} {
		tr, k, sys, m := startMounted(t)
		if c.before != nil {
			c.before(sys, m)
		}
		t1 := mustCut(t, tr)
		if c.during != nil {
			c.during(sys, m)
		}
		if c.line == "" {
			c.line = bio("8,0", "D", at, n)
		}
		k.emit(c.line)
		mustCut(t, tr)
		if got, err := tr.Since("sda", t1); err != nil || !reflect.DeepEqual(got, []transfer.Extent{place}) {
			t.Errorf("%s: written: %v %v", name, got, err)
		}
		if got := tr.Discarded("sda"); len(got) != 0 {
			t.Errorf("%s: discarded: %v", name, got)
		}
	}
	// A larger volume still has all it had.
	tr, k, _, m := startMounted(t)
	m.now = []Mounted{twoOnSda(500 * mib)[0]}
	t1 := mustCut(t, tr)
	m.now = []Mounted{onSda1(m.now[0].ID)}
	k.emit(bio("8,0", "D", at, n))
	mustCut(t, tr)
	if got, err := tr.Since("sda", t1); err != nil || len(got) != 0 {
		t.Errorf("in a volume that was made larger: written: %v %v", got, err)
	}
}

func twoOnSda(border int64) []Mounted {
	return []Mounted{
		{ID: "a", On: map[string][]transfer.Extent{"sda": {ext(1*mib, border-1*mib)}}},
		{ID: "c", On: map[string][]transfer.Extent{"sda": {ext(border, 1<<30-border)}}},
	}
}

// The end of a final copy does not read a discarded place again, but it hears
// of the discard: a place that was read after the moment and discarded in
// between does not show what the moment's file system still had there.
func TestStepNamesADiscardAsBegunOnly(t *testing.T) {
	tr, k, _, m := startMounted(t)
	c0 := mustCut(t, tr)
	asked := m.asked
	k.emit(bio("8,0", "W", 50*2048, 8), rq("8,0", "W", 50*2048, 8))
	s1 := mustStep(t, tr, c0)
	if m.asked != asked {
		t.Error("a step without a discard asks for the mounted file systems")
	}
	k.emit(bio("8,0", "D", 50*2048, 16))
	s2 := mustStep(t, tr, s1.Token)
	if len(s2.Written) != 0 || !reflect.DeepEqual(s2.Begun, []transfer.Extent{ext(50*mib, 2*Granularity)}) {
		t.Fatalf("a discard since the step before: written %v, begun %v", s2.Written, s2.Begun)
	}
	if got := tr.Discarded("sda"); !reflect.DeepEqual(got, []transfer.Extent{ext(50*mib, mib)}) {
		t.Errorf("discarded: %v", got)
	}
	// The file system is gone at the next step: what was discarded meanwhile
	// may be another's zeros.
	k.emit(bio("8,0", "D", 60*2048, 2048))
	m.now = nil
	if s3 := mustStep(t, tr, s2.Token); !reflect.DeepEqual(s3.Written, []transfer.Extent{ext(60*mib, mib)}) {
		t.Fatalf("written: %v", s3.Written)
	}
}

// A disk that takes several pieces in one request (NVMe) reports them, when it
// is done, as one piece from the first on, as long as all together. That is
// neither a write nor a discard of what lies there.
func TestADoneRequestOfSeveralDiscards(t *testing.T) {
	tr, k, sys, _ := startMounted(t)
	t1 := mustCut(t, tr)
	k.emit(bio("8,0", "D", 70*2048, 2048), bio("8,0", "D", 90*2048, 4*2048), rq("8,0", "D", 70*2048, 5*2048))
	sys.counters(0, 5*2048)
	mustCut(t, tr)
	if got, err := tr.Since("sda", t1); err != nil || len(got) != 0 {
		t.Fatalf("written: %v %v", got, err)
	}
	if got, want := tr.Discarded("sda"), []transfer.Extent{ext(70*mib, mib), ext(90*mib, 4*mib)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("discarded: %v, want %v", got, want)
	}
}

// model is a disk with a file system at work on it, discards and all, and next
// to it a program that clears places of its own with discards and counts on the
// zeros. The events of a write and of a discard come when it is handed over and
// again when it is done, which can be after a cut. For what the file system
// discards the disk gives zeros, the old data or something new.
type model struct {
	k    *fakeKernel
	tr   *Tracker
	rnd  *rand.Rand
	src  []int  // what each place holds; 0: zeros
	used []bool // somebody counts on it
	next int
	gave int // what a discard leaves: 0 zeros, 1 anything, 2 what was there
	late []string
}

// 256 places of 4 KiB, four in a row at the start of each block from the second
// on: the first 160 are the file system's.
const (
	places   = 256
	fsPlaces = 160
	perBlock = 4
)

func placeAt(i int) int64 { return int64(1+i/perBlock)*mib + int64(i%perBlock)*Granularity }

func newModel(t *testing.T, rnd *rand.Rand) *model {
	m := &model{k: newFake(), rnd: rnd, src: make([]int, places), used: make([]bool, places), next: 1000, gave: rnd.Intn(3)}
	fs := []Mounted{{ID: "a", On: map[string][]transfer.Extent{"sda": {ext(mib, fsPlaces/perBlock*mib)}}}}
	m.tr = newTracker(Config{SysBlock: newFakeSys(t).dir, DrainTimeout: 5 * time.Second, Settle: time.Microsecond,
		Mounted: func([]string) []Mounted { return fs }, Logf: func(string, ...interface{}) {}}.withDefaults(), m.k, "boot-1")
	if err := m.tr.Add("sda"); err != nil {
		t.Fatal(err)
	}
	for i := range m.src {
		m.src[i], m.used[i] = 1+rnd.Intn(1000), rnd.Intn(2) == 0 || i >= fsPlaces
	}
	return m
}

func (m *model) event(rwbs string, i int) {
	at := uint64(placeAt(i) / 512)
	m.k.emit(bio("8,0", rwbs, at, 8))
	m.late = append(m.late, rq("8,0", rwbs, at, 8))
}

func (m *model) work(n int) {
	for ; n > 0; n-- {
		i := m.rnd.Intn(places)
		if m.rnd.Intn(4) == 0 && len(m.late) > 0 {
			m.k.emit(m.late...)
			m.late = nil
		}
		switch {
		case i >= fsPlaces && m.rnd.Intn(3) == 0: // cleared by the program
			m.src[i] = 0
			m.event("D", i)
		case i < fsPlaces && m.used[i] && m.rnd.Intn(2) == 0: // deleted
			m.used[i] = false
		case i < fsPlaces && !m.used[i] && m.rnd.Intn(2) == 0: // trimmed
			m.event("DS", i)
			if m.gave < 2 {
				m.src[i] = -m.gave * m.rnd.Intn(1000)
			}
		default:
			m.next++
			m.src[i], m.used[i] = m.next, true
			m.event("W", i)
		}
	}
}

// named: the places that lie in areas; with blocks, the places of every block
// that they touch, as a copy reads them.
func named(l []transfer.Extent, blocks bool) map[int]bool {
	in := map[int]bool{}
	for i := 0; i < places; i++ {
		o, n := placeAt(i), int64(Granularity)
		if blocks {
			o, n = o/mib*mib, mib
		}
		for _, e := range l {
			in[i] = in[i] || o < e.Offset+e.Length && e.Offset < o+n
		}
	}
	return in
}

// wrong: a place that is in use and not the same on the new VM; "": none.
func wrong(src, dst []int, used []bool) string {
	for i := range src {
		if used[i] && dst[i] != src[i] {
			return fmt.Sprintf("place %d is in use and holds %d, the new VM has %d", i, src[i], dst[i])
		}
	}
	return ""
}

func models(t *testing.T, run func(m *model) error) {
	seed := time.Now().UnixNano()
	rnd := rand.New(rand.NewSource(seed))
	for i := 0; i < 80; i++ {
		m := newModel(t, rnd)
		err := run(m)
		m.tr.Close()
		if err != nil {
			t.Fatalf("seed %d, run %d (a discard leaves %d): %v", seed, i, m.gave, err)
		}
	}
}

// Copies that go by the record, some of which end early, after a first one that
// left out the blocks of which nothing is in use. They copy whole blocks, or only
// the places that the record names. The new VM holds what the source holds in every
// place that somebody counts on, and where they differ otherwise it is known that
// no write was missed.
func TestCopiesOfADiskWithDiscards(t *testing.T) {
	models(t, func(m *model) error {
		dst := append([]int(nil), m.src...)
		good, err := m.tr.Cut("sda")
		if err != nil {
			return err
		}
		for b := 0; b < fsPlaces; b += perBlock {
			some := false
			for _, u := range m.used[b : b+perBlock] {
				some = some || u
			}
			if !some {
				m.tr.LeftOut("sda", []transfer.Extent{ext(placeAt(b), mib)})
				copy(dst[b:b+perBlock], make([]int, perBlock))
			}
		}
		for pass := 0; pass < 6; pass++ {
			m.work(m.rnd.Intn(120))
			tok, err := m.tr.Cut("sda")
			if err != nil {
				return err
			}
			l, err := m.tr.Since("sda", good)
			if err != nil {
				return err
			}
			in, gone, ends := named(l, m.rnd.Intn(2) == 0), named(m.tr.Discarded("sda"), false), m.rnd.Intn(4) > 0
			for i := range dst {
				if in[i] && (ends || m.rnd.Intn(2) == 0) {
					dst[i] = m.src[i]
				}
			}
			if !ends {
				continue // the next copy asks from the last good one
			}
			good = tok
			if w := wrong(m.src, dst, m.used); w != "" {
				return fmt.Errorf("copy %d: %s", pass, w)
			}
			for i := range dst {
				if dst[i] != m.src[i] && !gone[i] {
					return fmt.Errorf("copy %d: place %d differs, and nothing says that it was discarded", pass, i)
				}
			}
		}
		return nil
	})
}

// The end of a final copy (transfer/settle.go): what was written is read again
// while the work goes on, until a round has read nothing that was touched since
// its moment. The new VM then holds what the source held at that moment,
// wherever it was in use then.
func TestOneMomentOfADiskWithDiscards(t *testing.T) {
	exact := 0
	models(t, func(m *model) error {
		dst := make([]int, places)
		since, err := m.tr.Cut("sda")
		if err != nil {
			return err
		}
		read := func(in map[int]bool, work int) {
			for i := range dst {
				if in == nil || in[i] {
					m.work(m.rnd.Intn(work + 1))
					dst[i] = m.src[i]
				}
			}
		}
		read(nil, 1)
		var was []int
		var wasUsed []bool
		var got map[int]bool
		for round := 0; round < 60; round++ {
			r := m.tr.Step([]string{"sda"}, []string{since})[0]
			if r.Err != nil {
				return r.Err
			}
			if since = r.Token; round > 0 {
				still := true
				for i, begun := range named(r.Begun, false) {
					still = still && !(begun && got[i])
				}
				if still {
					exact++
					if w := wrong(was, dst, wasUsed); w != "" {
						return fmt.Errorf("the moment of round %d: %s", round-1, w)
					}
					return nil
				}
			}
			was, wasUsed = append([]int(nil), m.src...), append([]bool(nil), m.used...)
			got = named(r.Written, false)
			read(got, 60/(round+20)/2)
			m.work(m.rnd.Intn(3))
		}
		return nil
	})
	if exact < 40 {
		t.Errorf("only %d of 80 came to a moment: the test shows little", exact)
	}
}

// Discards all over a large disk take no more memory than their blocks.
func TestDiscardsTakeLittleMemory(t *testing.T) {
	g := &gen{own: newBitmap(0), gone: newDiscards(), owners: []Mounted{{ID: "a", On: map[string][]transfer.Extent{"sda": {ext(0, 1<<44)}}}}}
	for off := uint64(0); off < 1<<44; off += 256 * mib {
		g.discard("sda", kindBioQueue, off, 255*mib)
	}
	if len(g.own.pages) != 0 || len(g.gone.pages) != 1<<44/(pageBits*discardGrain) {
		t.Fatalf("%d pages of writes, %d of discards", len(g.own.pages), len(g.gone.pages))
	}
	d := &disk{name: "sda", size: 1 << 44, gone: newDiscards()}
	d.discardsEnd(g, true)
	if got := (&Tracker{disks: map[string]*disk{"sda": d}}).Discarded("sda"); len(got) != 1<<44/(256*mib) || got[1] != ext(256*mib, 255*mib) {
		t.Fatalf("%d areas, the second %v", len(got), got[1])
	}
}
