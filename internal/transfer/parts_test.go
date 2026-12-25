package transfer

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/proto"
)

// What goes in parts: every place the record names is in one of them, they
// do not touch each other, and a block of which much was written, or in many
// places, is copied whole.
func TestPartsOfABlock(t *testing.T) {
	const bs, size = 1 << 20, 5<<20 + 512*3
	named := func(l ...int64) (ext []Extent) {
		for i := 0; i < len(l); i += 2 {
			ext = append(ext, Extent{l[i], l[i+1]})
		}
		return ext
	}
	for _, c := range []struct {
		named []Extent
		b     int64
		parts []Extent
	}{
		{named(100, 5), 0, named(0, 4096)},
		{named(bs-1, 2), 0, named(bs-4096, 4096)},
		{named(bs-1, 2), 1, named(bs, 4096)},
		{named(8192, 1, 8192+4096+partCost, 1), 0, named(8192, 8192+partCost)},                  // so close that they are one
		{named(8192, 1, 8192+8192+partCost, 1), 0, named(8192, 4096, 8192+8192+partCost, 4096)}, // and not any more
		{named(0, 5*bs), 2, nil},
		{named(0, bs/2), 0, nil},
		{named(0, bs/2-partCost), 0, named(0, bs/2-partCost)},
		{named(5*bs+600, 1), 5, nil}, // the end of the disk: a short block
		{named(3*bs, 4096), 2, nil},
	} {
		if got := partsOf(c.named, c.b, bs, size); !sameExtents(got, c.parts) {
			t.Errorf("block %d of %v: %v, want %v", c.b, c.named, got, c.parts)
		}
	}
	rnd := rand.New(rand.NewSource(1))
	inParts := 0
	for i := 0; i < 3000; i++ {
		var ext []Extent
		for k := rnd.Intn(12); k >= 0; k-- {
			ext = append(ext, Extent{rnd.Int63n(size - 70000), 1 + rnd.Int63n(1<<uint(1+rnd.Intn(16)))})
		}
		ext = normExtents(ext, size)
		b := rnd.Int63n(6)
		parts := partsOf(ext, b, bs, size)
		if parts == nil {
			continue
		}
		inParts++
		cost, reads := int64(0), readsFor(parts)
		for k, p := range parts {
			cost += p.Length + partCost
			if p.Offset%4096 != 0 || p.Length%4096 != 0 && p.Offset+p.Length != size || p.Offset < b*bs || p.Offset+p.Length > (b+1)*bs ||
				k > 0 && p.Offset-parts[k-1].Offset-parts[k-1].Length <= partCost || !coveredBy(reads, p.Offset, p.Length) {
				t.Fatalf("parts %v of block %d for %v, read as %v", parts, b, ext, reads)
			}
		}
		if cost > bs/2 {
			t.Fatalf("%d parts of block %d cost %d", len(parts), b, cost)
		}
		inBlocks(ext, bs, func(off, n int64) {
			if off/bs == b && !coveredBy(parts, off, n) {
				t.Fatalf("%d bytes at %d are named and in none of %v", n, off, parts)
			}
		})
	}
	if inParts < 500 {
		t.Fatalf("only %d of the 3000 went in parts", inParts)
	}
}

func sameExtents(a, b []Extent) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// scattered: n blocks that are no check blocks.
func scattered(n int) (blocks []int64) {
	for b := int64(1); len(blocks) < n; b++ {
		if !hasBlock(checkBlocks(sinceN), b) {
			blocks = append(blocks, b)
		}
	}
	return blocks
}

// exact: the new VM is what the source is, and what its table says it is.
func (g *sinceRig) exact() {
	g.t.Helper()
	g.equal()
	memTableMatches(g.t, g.r, g.tg, int64(len(g.src.data)))
}

// A few bytes written to each of 300 blocks: only these places are read and
// sent, not 300 blocks. A new VM of before gets whole blocks.
func TestOnlyTheWrittenPlacesAreCopied(t *testing.T) {
	for _, older := range []bool{false, true} {
		g := newSinceRig(t)
		g.r.older = older
		g.change(scattered(300)...)
		v := g.open(nil)
		res, err := g.pass(v, SendOptions{Last: g.memo})
		if err != nil || res.ReportWrong {
			t.Fatalf("older %v: %v, %+v", older, err, res)
		}
		g.exact()
		st, each, tested, read := res.Disks[0], int64(4096), int64(partsTested), int64((300-partsTested)*4096+partsTested*sinceBS)
		if older {
			each, tested, read = sinceBS, 0, 0
		}
		if want := 300*each + (unchangedCheck+tested)*sinceBS; v.bytes != want || st.SentBytes != 300*each {
			t.Errorf("older %v: %d bytes read and %d sent, want %d and %d", older, v.bytes, st.SentBytes, want, 300*each)
		}
		if st.Written != 300 || st.SentBlocks != 300 || st.Sampled != unchangedCheck || st.NotRead != sinceN-unchangedCheck-300 || st.WrittenRead != read {
			t.Errorf("older %v: %+v", older, st)
		}
	}
}

// A record that names every place a little beside the truth: with whole
// blocks nobody noticed. Now some of these blocks are compared whole after
// their parts were sent, and then everything is.
func TestARecordThatIsALittleBeside(t *testing.T) {
	for _, live := range []func(){nil, func() {}} {
		g := newSinceRig(t)
		g.change(scattered(200)...)
		v := g.open(live)
		v.beside = 3 * 4096
		res, err := g.pass(v, SendOptions{Last: g.memo})
		if err != nil {
			t.Fatal(err)
		}
		if live != nil {
			// Written after the cut, perhaps: the next copy's record says.
			if st := res.Disks[0]; res.ReportWrong || len(st.CheckPending) != partsTested {
				t.Fatalf("a running source: called wrong %v, %d blocks wait for the next copy", res.ReportWrong, len(st.CheckPending))
			}
			if res, err = g.pass(g.open(live), SendOptions{Last: res.Memo}); err != nil {
				t.Fatal(err)
			}
		} else if st := res.Disks[0]; st.RecordMissed != 200 {
			t.Errorf("%d blocks missed by the record, want 200", st.RecordMissed)
		}
		if !res.ReportWrong || res.Memo != nil {
			t.Fatalf("the record was not called wrong: %+v", res.Disks)
		}
		g.exact()
	}
}

// Once the record of one disk was proven wrong, that of the next one is not
// gone by either: no block of it goes in parts.
func TestNoPartsAfterAWrongRecord(t *testing.T) {
	var srcs []*memSource
	r := &Receiver{Workers: 2}
	for i := int64(0); i < 2; i++ {
		src := &memSource{data: make([]byte, sinceN*sinceBS)}
		for b := int64(0); b < sinceN; b += 7 {
			src.write(b*sinceBS+100, []byte{byte(b), byte(i), 1})
		}
		srcs = append(srcs, src)
		r.Disks = append(r.Disks, &memTarget{name: fmt.Sprint("/dev/vd", i), data: make([]byte, len(src.data))})
	}
	hidden, beside := map[int64]bool{}, int64(0)
	open := func() (disks []SourceDisk) {
		for i, src := range srcs {
			v := &sinceView{memView: src.open(fmt.Sprint("disk", i), i, nil, "two"), hidden: hidden, beside: beside * int64(i)}
			v.state, v.alloc = "", nil
			disks = append(disks, v)
		}
		return disks
	}
	res, err := memPass(t, r, open(), SendOptions{BlockSize: sinceBS, Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	hidden[0], beside = true, 3*4096
	srcs[0].write(5, []byte("in a check block, and not in the record"))
	for _, b := range scattered(40) {
		srcs[1].write(b*sinceBS+17, []byte("the record names a place beside it"))
	}
	if res, err = memPass(t, r, open(), SendOptions{BlockSize: sinceBS, Workers: 2, Last: res.Memo}); err != nil || !res.ReportWrong {
		t.Fatalf("%v, %+v", err, res)
	}
	for i, src := range srcs {
		if !bytes.Equal(src.data, r.Disks[i].(*memTarget).snapshot()) {
			t.Errorf("disk %d is not what the source is", i)
		}
	}
}

// The connection breaks in the middle of the parts. What was written until
// then is compared whole by the next try and found there; nothing goes over
// twice but what was on its way.
func TestABreakInTheMiddleOfTheParts(t *testing.T) {
	g := newSinceRig(t)
	g.change(scattered(400)...)
	v, seen := g.open(nil), NewSeen()
	atomic.StoreInt32(&g.tg.cutIn, 150)
	first, err := g.pass(v, SendOptions{Last: g.memo, Seen: seen})
	if err == nil {
		t.Fatal("the connection did not break")
	}
	earlier := map[int]DiskStats{}
	AddEarlier(earlier, first)
	res, err := g.pass(v, SendOptions{Last: g.memo, Seen: seen})
	if err != nil || res.ReportWrong {
		t.Fatalf("the next try: %v, %+v", err, res)
	}
	g.exact()
	// Found delivered: the 150 and what else was on its way, beside the check
	// blocks.
	if d, n := Delivered(res), res.Disks[0].SentBlocks; n > 250 || d < 400-n {
		t.Errorf("%d blocks were found delivered and %d sent, of 400", d, n)
	}
	// (The part that the connection broke on is in the bytes, its block is not
	// among the blocks.)
	if st := WithEarlier(res.Disks, earlier)[0]; st.SentBlocks < 400 || st.SentBytes < st.SentBlocks*4096 || st.SentBytes > (st.SentBlocks+1)*4096 {
		t.Errorf("both tries: %d blocks, %d bytes", st.SentBlocks, st.SentBytes)
	}
	// Given up instead: the next copy has a record of its own.
	g.memo = res.Memo
	g.change(scattered(400)...)
	atomic.StoreInt32(&g.tg.cutIn, 77)
	if _, err = g.pass(g.open(nil), SendOptions{Last: g.memo}); err == nil {
		t.Fatal("the connection did not break")
	}
	g.change(3, 5, 900)
	if res, err = g.pass(g.open(nil), SendOptions{Last: g.memo}); err != nil || res.ReportWrong {
		t.Fatalf("the next copy: %v, %+v", err, res)
	}
	g.exact()
}

// When very many areas are asked for, those close to each other are one, and
// the new VM tells what lies between them too, as it was before the parts of
// it were sent. Such a block is compared whole.
func TestAHashToldBeforeThePartsIsNotUsedAfterThem(t *testing.T) {
	defer func(n int) { sinceMost = n }(sinceMost)
	sinceMost = 40
	g := newSinceRig(t)
	for b := int64(2); b < sinceN; b += 8 { // much is written there: whole blocks
		p := make([]byte, sinceBS*3/4)
		rand.New(rand.NewSource(b)).Read(p)
		g.src.write(b*sinceBS, p)
	}
	g.change(scattered(700)...)
	res, err := g.pass(g.open(nil), SendOptions{Last: g.memo})
	if err != nil || res.ReportWrong {
		t.Fatalf("%v, %+v", err, res)
	}
	g.exact()
}

// A block about which not only the record speaks is compared whole: a copy
// that did not end sent zeros for a place of it that could not be read, and
// the record does not name that place.
func TestABlockInDoubtDoesNotGoInParts(t *testing.T) {
	g := newSinceRig(t)
	const b = 7
	g.change(b)
	sd := &sendDisk{size: sinceN * sinceBS, bs: sinceBS, areas: []Extent{{b*sinceBS + 17, 100}}}
	s := &sender{bs: sinceBS, parts: true}
	if whole, parts := s.split(sd, []int64{b}, nil, false); len(whole) != 0 || !parts.has(b) {
		t.Fatalf("whole: %v", whole)
	}
	sd.doubt.set(b)
	if whole, parts := s.split(sd, []int64{b}, nil, false); len(whole) != 1 || parts.has(b) {
		t.Fatalf("in doubt, whole: %v", whole)
	}
	// The new VM holds something else in the rest of the block, and says that
	// a copy which did not end wrote there.
	g.r.atRest(func() {
		g.tg.WriteAt(make([]byte, 4096), b*sinceBS+40<<10)
		g.r.since.note(g.tg.Name(), b, sinceBS, false)
		g.r.setSeal("")
		g.r.tableOf(g.tg).known[b] = false
	})
	res, err := g.pass(g.open(nil), SendOptions{Last: g.memo})
	if err != nil || res.ReportWrong {
		t.Fatalf("%v, %+v", err, res)
	}
	g.exact()
}

// A place that the last copy could not read holds zeros on the new VM, and no
// record names it. The block goes whole, also when only a little was written
// beside that place.
func TestABlockWithAnUnreadPlaceGoesWhole(t *testing.T) {
	for _, live := range []bool{false, true} {
		w := newUnreadWorld(t, 400, 5)
		b := w.unchecked(100)
		w.bad[0].set(b*unreadBS+8192, true)
		w.must(live, nil)
		w.bad[0].set(b*unreadBS+8192, false)
		w.src[0].write(b*unreadBS+40960, []byte("beside it"))
		if res := w.must(live, nil); !w.same() || res.ReportWrong || len(res.Disks[0].CheckPending) > 0 {
			t.Errorf("live %v: the same: %v, record wrong: %v, %+v", live, w.same(), res.ReportWrong, res.Disks[0])
		}
	}
}

// slowTarget is a disk of the new VM that takes its time to write.
type slowTarget struct{ *memTarget }

func (d slowTarget) WriteAt(p []byte, off int64) (int, error) {
	time.Sleep(20 * time.Millisecond)
	return d.memTarget.WriteAt(p, off)
}

// The new VM is asked what the whole blocks hold while the last of their parts
// are still being written. It answers when they are written: what was there
// before would prove a good record wrong, and the whole disk be compared.
func TestTheTestOfPartsWaitsForTheirWrites(t *testing.T) {
	g := newSinceRig(t)
	g.r.atRest(func() { g.r.Disks = []TargetDisk{slowTarget{g.tg}} })
	g.change(scattered(partsTested)...)
	res, err := g.pass(g.open(nil), SendOptions{Last: g.memo})
	if err != nil || res.ReportWrong || res.Disks[0].SentBytes != partsTested*4096 {
		t.Fatalf("%v, %+v", err, res)
	}
	g.exact()
}

// Zeros that were written to a small place go too.
func TestZerosWrittenToASmallPlace(t *testing.T) {
	g := newSinceRig(t)
	for _, b := range scattered(3) {
		g.src.write(b*sinceBS+8192, make([]byte, 4096))
	}
	res, err := g.pass(g.open(nil), SendOptions{Last: g.memo})
	if err != nil || res.ReportWrong || res.Disks[0].ZeroBlocks != 3 {
		t.Fatalf("%v, %+v", err, res)
	}
	g.exact()
}

// What was sent of a block is read back between the copies like a whole one,
// and what the block holds is known after that.
func TestPartsAreReadBack(t *testing.T) {
	w := newBackWorld(t, 300)
	w.must()
	w.readBack()
	at := func(b int64) int64 { return b*backBS + 20<<10 }
	var small, untold []int64 // untold: not compared whole after their parts were sent
	for b := int64(10); len(small) < 2*partsTested; b++ {
		b = w.unchecked(b)
		small = append(small, b)
		w.src.write(at(b), []byte("a small place"))
	}
	w.must()
	tab := w.r.tableOf(w.tgt)
	for _, b := range small {
		if !tab.known[b] {
			untold = append(untold, b)
		}
	}
	if len(untold) != partsTested || tab.parts.n < partsTested || len(tab.parts.by) != tab.parts.n {
		t.Fatalf("%d blocks are not known as a whole, parts kept: %+v", len(untold), tab.parts)
	}
	lost := untold[3]
	w.tgt.damage(at(lost) + 5)
	w.readBack()
	for _, b := range small {
		if tab.known[b] != (b != lost) {
			t.Fatalf("after the reading back, block %d (%d was damaged): known %v", b, lost, tab.known[b])
		}
	}
	if tab.parts.n != 0 || len(tab.parts.by) != 0 {
		t.Fatalf("after the reading back: %+v", tab.parts)
	}
	if !strings.Contains(w.said.String(), "is not what a copy wrote there") {
		t.Fatal("the lost write was not said")
	}
	if res := w.must(); !w.same() || res.Disks[0].SentBlocks != 1 || res.ReportWrong {
		t.Fatalf("the next copy: same %v, %+v", w.same(), res.Disks[0])
	}
}

// The parts a table keeps: a later one takes the place of what it covers,
// one without a hash cannot be compared, and there are not more than so many.
func TestWrittenPartsKept(t *testing.T) {
	var w writtenParts
	h := proto.Hash{1}
	w.add(3, Extent{0, 4096}, h)
	w.add(3, Extent{8192, 4096}, h)
	w.add(3, Extent{4096, 4096}, h)
	w.add(9, Extent{0, 4096}, h)
	if w.n != 4 || len(w.by[3]) != 3 {
		t.Fatalf("%+v", w)
	}
	w.add(3, Extent{4096, 8192}, h)
	if w.n != 3 || len(w.by[3]) != 2 {
		t.Fatalf("covered: %+v", w)
	}
	w.add(3, Extent{0, 16384}, proto.Hash{})
	if w.n != 1 || len(w.by) != 1 {
		t.Fatalf("without a hash: %+v", w)
	}
	for b := int64(0); b < partsKept+50; b++ {
		w.add(100+b, Extent{0, 4096}, h)
	}
	if w.n != partsKept {
		t.Fatalf("%d parts kept", w.n)
	}
	for b := int64(0); b < partsKept+200; b++ {
		w.drop(b)
	}
	if w.n != 0 || len(w.by) != 0 {
		t.Fatalf("%d left", w.n)
	}
	// What a failed flush may have lost says nothing any more.
	tab := &table{blockSize: 64 << 10, hashes: make([]proto.Hash, 4), known: make([]bool, 4), unsynced: make([]uint64, 1)}
	_, me := tab.beginWrite(2)
	tab.endWrite(2, me, true, h, &Extent{2 << 16, 4096})
	if tab.parts.n != 1 || tab.lost(false) != 1 || tab.parts.n != 0 {
		t.Fatalf("after a failed flush: %+v", tab.parts)
	}
}
