package transfer

import (
	"bytes"
	"math/rand"
	"reflect"
	"sync"
	"testing"
)

func TestCoveredByAndZeroFree(t *testing.T) {
	ext := []Extent{{100, 50}, {200, 100}}
	for _, c := range []struct {
		off, ln int64
		want    bool
	}{{100, 50, true}, {110, 10, true}, {99, 10, false}, {140, 20, false}, {200, 100, true}, {250, 51, false}, {0, 10, false}, {400, 1, false}} {
		if got := coveredBy(ext, c.off, c.ln); got != c.want {
			t.Errorf("coveredBy(%d,%d) = %v", c.off, c.ln, got)
		}
	}
	p := bytes.Repeat([]byte{7}, 200)
	if !zeroFree(p, ext, 90) { // p covers 90..290
		t.Fatal("nothing found")
	}
	for i, v := range p {
		at := int64(90 + i)
		free := at >= 100 && at < 150 || at >= 200 && at < 300
		if free != (v == 0) {
			t.Fatalf("byte at %d: %d", at, v)
		}
	}
	if zeroFree(make([]byte, 10), ext, 160) {
		t.Fatal("found free bytes between the extents")
	}
}

func TestChecksMoveOffFreeSpace(t *testing.T) {
	const bs = 10
	// Blocks 2-4 wholly free, block 5 partly (50..55), block 9 partly.
	free := []Extent{{20, 35}, {95, 3}}
	got := checksOffFree([]int64{0, 2, 3, 6, 9}, free, bs, 12)
	// In input order: 0 stays; 2 -> 6 (the first block after the free
	// range); 3 -> 6, taken, so 7; 6 is taken twice over, so 8; 9 is partly
	// free -> 10.
	want := []int64{0, 6, 7, 8, 10}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// Nothing after the free range: the last blocks before it, as long as there are
	// any (block 2 is free in part). Those that find none are dropped.
	if got := checksOffFree([]int64{0, 3, 7, 11, 5}, []Extent{{25, 95}}, bs, 12); !reflect.DeepEqual(got, []int64{0, 1}) {
		t.Fatalf("got %v", got)
	}
	// Nothing but free space: one is left.
	if got := checksOffFree([]int64{3, 7}, []Extent{{0, 120}}, bs, 12); !reflect.DeepEqual(got, []int64{3}) {
		t.Fatalf("got %v", got)
	}
	// Any order, any free space: none in free space that has a place elsewhere, none
	// twice, and as many as there can be.
	r := rand.New(rand.NewSource(1))
	for run := 0; run < 2000; run++ {
		n := int64(1 + r.Intn(40))
		var free []Extent
		for at := int64(r.Intn(60)); at < n*bs; at += int64(1 + r.Intn(90)) {
			e := Extent{at, int64(1 + r.Intn(80))}
			free, at = append(free, e), at+e.Length
		}
		var checks []int64
		for _, b := range r.Perm(int(n))[:1+r.Intn(int(n))] {
			checks = append(checks, int64(b))
		}
		can := 0
		for b := int64(0); b < n; b++ {
			if !overlaps(free, b*bs, bs) {
				can++
			}
		}
		if len(free) == 0 || can > len(checks) {
			can = len(checks)
		}
		got, seen := checksOffFree(checks, free, bs, n), map[int64]bool{}
		for _, b := range got {
			if b < 0 || b >= n || seen[b] || can > 0 && overlaps(free, b*bs, bs) {
				t.Fatalf("%v of %d blocks, free %v: got %v", checks, n, free, got)
			}
			seen[b] = true
		}
		if len(got) != can && !(can == 0 && len(got) == 1) {
			t.Fatalf("%v of %d blocks, free %v: got %v, %d could be", checks, n, free, got, can)
		}
	}
	// No free space: the list is returned as it is (unsorted, as before).
	in := []int64{5, 1}
	if got := checksOffFree(in, nil, bs, 12); !reflect.DeepEqual(got, in) {
		t.Fatalf("got %v", got)
	}
}

// fsView is a source disk with a file system that reports its free space,
// read like a Windows volume through a shadow copy: what the free clusters
// hold changes from one view to the next (VSS does not keep free space),
// and it is not zeros.
type fsView struct {
	*memView
	free  []Extent
	noise int64 // a different value per view: what free space reads as
	mu    sync.Mutex
	reads []Extent
}

func (v *fsView) Allocated() ([]Extent, bool) { return nil, false } // not a platform's list of unused areas
func (v *fsView) StateToken() string          { return "" }         // a running machine
func (v *fsView) FreeAreas() []Extent         { return v.free }
func (v *fsView) ReadAt(p []byte, off int64) (int, error) {
	n, err := v.memView.ReadAt(p, off)
	v.mu.Lock()
	v.reads = append(v.reads, Extent{off, int64(len(p))})
	v.mu.Unlock()
	for _, e := range v.free {
		for a := e.Offset; a < e.Offset+e.Length; a++ {
			if a >= off && a < off+int64(n) {
				p[a-off] = byte(a*31+v.noise) | 1
			}
		}
	}
	return n, err
}

var _ FreeSpaceHinter = (*fsView)(nil)

// The checks below: what the destination holds is the source's used bytes
// exactly and zeros in its free space.
func checkFSCopy(t *testing.T, src *memSource, free []Extent, tg *memTarget) {
	t.Helper()
	got := tg.snapshot()
	src.mu.RLock()
	defer src.mu.RUnlock()
	isFree := func(a int64) bool {
		for _, e := range free {
			if a >= e.Offset && a < e.Offset+e.Length {
				return true
			}
		}
		return false
	}
	for a := int64(0); a < int64(len(src.data)); a++ {
		want := src.data[a]
		if isFree(a) {
			want = 0
		}
		if got[a] != want {
			t.Fatalf("destination byte %d: %d, want %d (free: %v)", a, got[a], want, isFree(a))
		}
	}
}

func fsSource(size int64, seed int64) *memSource {
	s := &memSource{data: make([]byte, size)}
	r := rand.New(rand.NewSource(seed))
	b := make([]byte, size)
	r.Read(b)
	s.write(0, b)
	return s
}

// Free space is not read, the destination gets zeros there and the exact
// data elsewhere (also in blocks that are partly free, and with free ranges
// that start and end anywhere), and a second pass whose free space reads
// differently sends nothing.
func TestFreeSpaceIsSkippedAndStable(t *testing.T) {
	const bs = 64 << 10
	size := int64(8<<20 + 3*512) // not a multiple of the block size
	src := fsSource(size, 1)
	free := []Extent{
		{1<<20 + 1536, 2<<20 - 1536}, // starts inside a block, ends on a boundary
		{5<<20 + 700, 8300},          // inside one block
		{6 << 20, 1<<20 + 4096},      // ends inside a block
		{size - 1000, 1000},          // the end of the disk, a short last block
	}
	tg := &memTarget{name: "/dev/vda", data: make([]byte, size)}
	rand.New(rand.NewSource(2)).Read(tg.data) // a reused destination
	r := &Receiver{Disks: []TargetDisk{tg}}

	v1 := &fsView{memView: src.open("disk0", 0, nil, "fs"), free: free, noise: 11}
	res, err := memPass(t, r, []SourceDisk{v1}, SendOptions{BlockSize: bs, Workers: 3, Compress: true})
	if err != nil {
		t.Fatal(err)
	}
	checkFSCopy(t, src, free, tg)
	memTableMatches(t, r, tg, size)
	// No read touches a block that lies wholly in free space.
	for _, rd := range v1.reads {
		if coveredBy(free, rd.Offset, rd.Length) {
			t.Fatalf("read at %d (%d bytes) lies wholly in free space", rd.Offset, rd.Length)
		}
	}
	// Wholly free blocks: 1 MiB+64K..3 MiB (31), 6 MiB..7 MiB (16); the
	// others are partly free.
	if st := res.Disks[0]; st.FSFree != 31+16 || st.Unallocated != 0 || st.UnusedRead != 0 {
		t.Fatalf("stats %+v", st)
	}

	// The second pass: the free space reads as something else; nothing is
	// sent (a full compare, no record).
	v2 := &fsView{memView: src.open("disk0", 0, nil, "fs"), free: free, noise: 99}
	res, err = memPass(t, r, []SourceDisk{v2}, SendOptions{BlockSize: bs, Workers: 3, Compress: true, NoRecord: true})
	if err != nil {
		t.Fatal(err)
	}
	if st := res.Disks[0]; st.SentBlocks+st.ZeroBlocks != 0 {
		t.Fatalf("the second pass sent %d blocks (%+v)", st.SentBlocks+st.ZeroBlocks, st)
	}
	// And a verify (the receiver reads its disk again) agrees.
	v3 := &fsView{memView: src.open("disk0", 0, nil, "fs"), free: free, noise: 5}
	res, err = memPass(t, r, []SourceDisk{v3}, SendOptions{BlockSize: bs, Workers: 2, Rehash: true})
	if err != nil {
		t.Fatal(err)
	}
	if st := res.Disks[0]; st.SentBlocks+st.ZeroBlocks != 0 {
		t.Fatalf("the verify sent %d blocks (%+v)", st.SentBlocks+st.ZeroBlocks, st)
	}
}

// A file deleted between two passes: its clusters become free without
// being written, so the record of written areas does not name them and the
// destination still holds the old data there. Neither the check blocks of a
// pass that relies on the record nor a compare-everything copy may call the
// record wrong for that; a write the record really missed in used space is
// still caught.
func TestFreedSpaceDoesNotMakeTheRecordWrong(t *testing.T) {
	const bs = 64 << 10
	size := int64(8 << 20) // 128 blocks: every block is a check block
	src := fsSource(size, 3)
	tg := &memTarget{name: "/dev/vda", data: make([]byte, size)}
	r := &Receiver{Disks: []TargetDisk{tg}}
	free := []Extent{{6 << 20, 1 << 20}}
	view := func(noise int64) *fsView {
		return &fsView{memView: src.open("disk0", 0, nil, "fs"), free: free, noise: noise}
	}
	res, err := memPass(t, r, []SourceDisk{view(1)}, SendOptions{BlockSize: bs, Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	checkFSCopy(t, src, free, tg)

	// The file at 2 MiB..2.5 MiB+1000 is deleted: the file system writes its
	// own records (logged) and frees the clusters (not written).
	src.write(100<<10, []byte("the file system's bitmap and file records"))
	free = append([]Extent{{2 << 20, 512<<10 + 1000}}, free...)
	res, err = memPass(t, r, []SourceDisk{view(2)}, SendOptions{BlockSize: bs, Workers: 2, Last: res.Memo, Sample: 50})
	if err != nil {
		t.Fatal(err)
	}
	if res.ReportWrong || res.Disks[0].RecordMissed != 0 || res.Disks[0].Written == 0 {
		t.Fatalf("a pass on the record: %+v (report wrong %v)", res.Disks[0], res.ReportWrong)
	}
	memo := res.Memo

	// The compare before a cutover (everything compared, the record asked).
	src.write(200<<10, []byte("more records"))
	res, err = memPass(t, r, []SourceDisk{view(3)}, SendOptions{BlockSize: bs, Workers: 2, Last: memo, Audit: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.ReportWrong || res.Disks[0].RecordMissed != 0 {
		t.Fatalf("the compare called the record wrong: %+v", res.Disks[0])
	}
	checkFSCopy(t, src, free, tg) // the freed space is zeros now
	memTableMatches(t, r, tg, size)

	// A write the record does not know of, in used space, is still found.
	src.mu.Lock()
	copy(src.data[4<<20:], "written behind the record's back")
	src.mu.Unlock()
	res, err = memPass(t, r, []SourceDisk{view(4)}, SendOptions{BlockSize: bs, Workers: 2, Last: res.Memo})
	if err != nil {
		t.Fatal(err)
	}
	if !res.ReportWrong {
		t.Fatalf("a missed write in used space was not caught: %+v", res.Disks[0])
	}
	checkFSCopy(t, src, free, tg)
}
