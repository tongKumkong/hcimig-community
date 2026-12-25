package transfer

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"

	"hcimig/internal/inventory"
)

// A source disk with places that cannot be read (4 KiB each), and the next
// copy after one that met them.

var errMedium = errors.New("input/output error")

type badPlaces struct {
	mu sync.Mutex
	at map[int64]bool // offsets, multiples of 4 KiB
}

func (b *badPlaces) set(off int64, bad bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.at == nil {
		b.at = map[int64]bool{}
	}
	if bad {
		b.at[off] = true
	} else {
		delete(b.at, off)
	}
}

func (b *badPlaces) in(off, n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for a := off &^ 4095; a < off+n && len(b.at) > 0; a += 4096 {
		if b.at[a] {
			return true
		}
	}
	return false
}

type badView struct {
	*memView
	bad  *badPlaces
	full int64 // whole blocks read
}

func (v *badView) ReadErrorsFatal() bool { return false }
func (v *badView) ReadAt(p []byte, off int64) (int, error) {
	if len(p) > 4096 {
		atomic.AddInt64(&v.full, 1)
	}
	if v.bad.in(off, int64(len(p))) {
		return 0, errMedium
	}
	return v.memView.ReadAt(p, off)
}

const unreadBS = 64 << 10

// unreadWorld: a source of two disks and the new VM.
type unreadWorld struct {
	t    *testing.T
	r    *Receiver
	src  [2]*memSource
	bad  [2]*badPlaces
	tgt  [2]*memTarget
	memo *PassMemo
	n    int64 // blocks of a disk
	view [2]*badView
}

func newUnreadWorld(t *testing.T, blocks int64, seed int64) *unreadWorld {
	w := &unreadWorld{t: t, n: blocks}
	block := make([]byte, unreadBS)
	rand.New(rand.NewSource(seed)).Read(block)
	var disks []TargetDisk
	for i := range w.src {
		data := bytes.Repeat(block, int(blocks)) // and no two blocks the same
		for b := int64(0); b < blocks; b++ {
			binary.LittleEndian.PutUint64(data[b*unreadBS+100:], uint64(b*2+int64(i)))
		}
		w.src[i] = &memSource{data: make([]byte, len(data))}
		w.src[i].write(0, data)
		w.bad[i] = &badPlaces{}
		w.tgt[i] = &memTarget{name: fmt.Sprintf("/dev/vd%c", 'a'+i), data: make([]byte, len(data))}
		disks = append(disks, w.tgt[i])
	}
	w.r = &Receiver{Disks: disks}
	return w
}

// unchecked: the first block from here on that is no check block.
func (w *unreadWorld) unchecked(b int64) int64 {
	for hasBlock(checkBlocks(w.n), b) {
		b++
	}
	return b
}

// pass runs a copy; live: the source runs (nothing says it is unchanged).
func (w *unreadWorld) pass(live bool, change func(o *SendOptions)) (*SendResult, error) {
	w.t.Helper()
	var disks []SourceDisk
	for i := range w.src {
		var on func()
		if live {
			on = func() {}
		}
		w.view[i] = &badView{memView: w.src[i].open(fmt.Sprintf("sd%c", 'a'+i), i, on, fmt.Sprintf("d%d", i)), bad: w.bad[i]}
		disks = append(disks, w.view[i])
	}
	o := SendOptions{BlockSize: unreadBS, Workers: 3, FixedCompression: true, Last: w.memo}
	if change != nil {
		change(&o)
	}
	res, err := memPass(w.t, w.r, disks, o)
	if err == nil && !o.Final {
		// As the manager keeps it: through JSON.
		w.memo = nil
		if res.Memo != nil {
			b, _ := json.Marshal(res.Memo)
			w.memo = &PassMemo{}
			if err := json.Unmarshal(b, w.memo); err != nil {
				w.t.Fatal(err)
			}
		}
	}
	return res, err
}

func (w *unreadWorld) must(live bool, change func(o *SendOptions)) *SendResult {
	w.t.Helper()
	res, err := w.pass(live, change)
	if err != nil {
		w.t.Fatal(err)
	}
	return res
}

func (w *unreadWorld) same() bool {
	return bytes.Equal(w.src[0].data, w.tgt[0].snapshot()) && bytes.Equal(w.src[1].data, w.tgt[1].snapshot())
}

// One place of the first disk cannot be read. The next copy reads that block
// again and what was written, not both disks from end to end; when the place
// can be read again, it is copied and forgotten.
func TestAnUnreadablePlaceDoesNotCostTheRecord(t *testing.T) {
	for _, live := range []bool{true, false} {
		w := newUnreadWorld(t, 400, 1)
		at := w.unchecked(200)*unreadBS + 8192
		w.bad[0].set(at, true)
		if res := w.must(live, nil); res.Disks[0].ReadErrors != 1 {
			t.Fatalf("first copy: %d unreadable pieces", res.Disks[0].ReadErrors)
		}
		w.src[0].write(w.unchecked(300)*unreadBS+5, []byte("new"))
		w.src[1].write(w.unchecked(310)*unreadBS+5, []byte("new"))
		res := w.must(live, nil)
		if res.Disks[0].ReadErrors != 1 || res.ReportWrong {
			t.Fatalf("live %v: %d unreadable pieces, record wrong: %v", live, res.Disks[0].ReadErrors, res.ReportWrong)
		}
		for i, most := range []int64{unchangedCheck + 2, unchangedCheck + 1} {
			if n := atomic.LoadInt64(&w.view[i].full); n > most {
				t.Fatalf("live %v: disk %d: %d blocks read, want at most %d", live, i, n, most)
			}
		}
		// All but the 4 KiB is there, and there are zeros.
		want := append([]byte(nil), w.src[0].data...)
		copy(want[at:at+4096], make([]byte, 4096))
		if !bytes.Equal(want, w.tgt[0].snapshot()) || !bytes.Equal(w.src[1].data, w.tgt[1].snapshot()) {
			t.Fatal("the new VM does not hold what could be read")
		}
		// The cutover is refused, without reading everything.
		_, err := w.pass(live, func(o *SendOptions) { o.Final = true })
		if !IsUnreadable(err) {
			t.Fatalf("live %v: a final copy with the place unread: %v", live, err)
		}
		if n := atomic.LoadInt64(&w.view[0].full); n > unchangedCheck+1 {
			t.Fatalf("live %v: %d blocks read for the refusal", live, n)
		}
		// The place heals: copied, and no longer on the list.
		w.bad[0].set(at, false)
		res = w.must(live, nil)
		if res.Disks[0].ReadErrors != 0 || res.ReportWrong || !w.same() || res.Disks[0].NotRead == 0 {
			t.Fatalf("live %v: healed: %+v, the same: %v", live, res.Disks[0], w.same())
		}
		w.must(live, nil)
		if n := atomic.LoadInt64(&w.view[0].full); n != unchangedCheck {
			t.Fatalf("live %v: %d blocks read after the place healed, want the %d check blocks", live, n, unchangedCheck)
		}
		if _, err := w.pass(live, func(o *SendOptions) { o.Final = true }); err != nil || !w.same() {
			t.Fatalf("live %v: the final copy: %v", live, err)
		}
	}
}

// A release that does not know the list must not take such a memo for a
// complete copy: it reads everything, as before.
func TestAMemoWithUnreadPlacesIsNothingToAnOlderRelease(t *testing.T) {
	w := newUnreadWorld(t, 400, 2)
	w.bad[1].set(77*unreadBS, true)
	w.must(true, nil)
	if w.memo == nil {
		t.Fatal("no memo")
	}
	var old struct {
		Seal string `json:"seal"`
	}
	b, _ := json.Marshal(w.memo)
	json.Unmarshal(b, &old)
	if old.Seal != "" {
		t.Fatal("an older release would skip the unread place")
	}
	// The same after a manager of that release kept it: it drops what it
	// does not know.
	for _, spoil := range []func(m *PassMemo){
		func(m *PassMemo) { m.Unread = nil },
		func(m *PassMemo) { m.Unread = m.Unread[:1] },
		func(m *PassMemo) { m.SealUnread = "" },
	} {
		m := *w.memo
		spoil(&m)
		res, err := w.pass(true, func(o *SendOptions) { o.Last = &m })
		if err != nil || res.Disks[1].NotRead != 0 || res.Disks[1].ReadErrors != 1 {
			t.Fatalf("%v, %d blocks not read, %d unreadable", err, res.Disks[1].NotRead, res.Disks[1].ReadErrors)
		}
	}
}

// A check block that can no longer be read says nothing against the record,
// and the new VM keeps what the last copy brought there: it had the data.
func TestACheckBlockThatCannotBeRead(t *testing.T) {
	for _, live := range []bool{true, false} {
		w := newUnreadWorld(t, 400, 3)
		w.must(live, nil)
		b := checkBlocks(w.n)[100]
		w.bad[0].set(b*unreadBS+4096, true)
		w.src[1].write(w.unchecked(310)*unreadBS, []byte("new"))
		res := w.must(live, nil)
		if res.ReportWrong || res.Disks[0].NotRead == 0 || res.Disks[0].ReadErrors != 0 || !w.same() {
			t.Fatalf("live %v: record wrong: %v, %+v, the same: %v", live, res.ReportWrong, res.Disks[0], w.same())
		}
		if _, err := w.pass(live, func(o *SendOptions) { o.Final = true }); err != nil || !w.same() {
			t.Fatalf("live %v: a final copy that lacks nothing: %v", live, err)
		}
		// Written since, and not readable: that is missing. Beside what was
		// written it is not.
		for _, beside := range []int64{4096, 0} {
			w = newUnreadWorld(t, 400, 3)
			w.must(live, nil)
			w.src[0].write(b*unreadBS, []byte("new"))
			w.bad[0].set(b*unreadBS+beside, true)
			if res = w.must(live, nil); res.ReportWrong || (res.Disks[0].ReadErrors == 1) != (beside == 0) || beside != 0 && !w.same() {
				t.Fatalf("live %v: a block that was written and cannot be read at %d: %+v", live, beside, res.Disks[0])
			}
		}
	}
}

// A place that healed is sent although the record does not name it. When
// that copy breaks off, it is no evidence against the record.
func TestAHealedPlaceIsNoEvidenceAgainstTheRecord(t *testing.T) {
	w := newUnreadWorld(t, 400, 4)
	at := w.unchecked(200) * unreadBS
	w.bad[0].set(at, true)
	w.must(true, nil)
	w.bad[0].set(at, false)
	w.src[1].write(w.unchecked(310)*unreadBS, []byte("new"))
	atomic.StoreInt32(&w.tgt[1].failNext, 1) // the second disk, after the first was copied
	if _, err := w.pass(true, nil); err == nil {
		t.Fatal("the copy with a failed write ended well")
	}
	if !bytes.Equal(w.src[0].data, w.tgt[0].snapshot()) {
		t.Fatal("the healed place was not copied before the copy broke off")
	}
	res := w.must(true, nil)
	if res.ReportWrong || res.Disks[0].NotRead == 0 || !w.same() {
		t.Fatalf("record wrong: %v, %+v, the same: %v", res.ReportWrong, res.Disks[0], w.same())
	}
}

// hollow is a disk of zeros, as a source and as the new VM's.
type hollow struct {
	size int64
	bad  badPlaces
}

func (d *hollow) Info() inventory.Disk {
	return inventory.Disk{Name: "sda", Size: d.size, SectorSize: 512}
}
func (d *hollow) Name() string { return "/dev/vda" }
func (d *hollow) Size() int64  { return d.size }
func (d *hollow) ReadAt(p []byte, off int64) (int, error) {
	if d.bad.in(off, int64(len(p))) {
		return 0, errMedium
	}
	copy(p, zeroBlock)
	return len(p), nil
}
func (d *hollow) WriteAt(p []byte, off int64) (int, error) { return len(p), nil }
func (d *hollow) Zero(off, n int64) error                  { return nil }
func (d *hollow) Sync() error                              { return nil }

// More places than a memo carries: everything is compared, as before.
func TestTooManyUnreadPlaces(t *testing.T) {
	src := &hollow{size: (2*unreadMost + 100) * unreadBS}
	for i := int64(0); i <= unreadMost; i++ {
		src.bad.set(i*2*unreadBS+4096, true)
	}
	r := &Receiver{Disks: []TargetDisk{&hollow{size: src.size}}}
	for _, most := range []int64{unreadMost + 1, unreadMost} {
		res, err := memPass(t, r, []SourceDisk{src}, SendOptions{BlockSize: unreadBS, Workers: 4})
		if err != nil || res.Disks[0].ReadErrors != most || (res.Memo != nil) != (most <= unreadMost) {
			t.Fatalf("%d places: %v, %d unreadable, a memo: %v", most, err, res.Disks[0].ReadErrors, res.Memo != nil)
		}
		src.bad.set(4096, false)
	}
}

func TestUnreadPlacesAreCollectedWithinBounds(t *testing.T) {
	const bs, n = 1 << 20, 200000
	rnd := rand.New(rand.NewSource(1))
	// One range that cannot be read, found by workers in some order.
	sd := &sendDisk{size: n * bs}
	for b := int64(0); b < n; b += 8 {
		for _, k := range rnd.Perm(8) {
			sd.noteUnread((b+int64(k))*bs, bs)
		}
	}
	if got := normExtents(sd.unread, sd.size); sd.unreadMany || len(got) != 1 || got[0] != (Extent{0, n * bs}) || cap(sd.unread) > 16*unreadMost {
		t.Fatalf("one range: %d areas, too many: %v, room for %d", len(got), sd.unreadMany, cap(sd.unread))
	}
	// Places all over the disk.
	sd = &sendDisk{size: n * bs}
	for b := int64(0); b < n; b += 2 {
		sd.noteUnread(b*bs, bs)
	}
	if got := normExtents(sd.unread, sd.size); len(got) <= unreadMost || cap(sd.unread) > 16*unreadMost {
		t.Fatalf("scattered: %d areas (at most %d make a memo), room for %d", len(got), unreadMost, cap(sd.unread))
	}
}

var unreadSeeds = flag.Int("unread.seeds", 3, "random jobs of TestUnreadablePlacesRandomJobs")

// Random jobs: places go bad and heal, the source runs or is off, copies
// break off, some compare everything. A copy that ended well and reports
// nothing unreadable left the new VM complete, whatever is unreadable now;
// one that reports some left everything but blocks with such places right.
func TestUnreadablePlacesRandomJobs(t *testing.T) {
	for seed := int64(1); seed <= int64(*unreadSeeds); seed++ {
		rnd := rand.New(rand.NewSource(seed))
		w := newUnreadWorld(t, 270+rnd.Int63n(100), seed)
		var said []string
		say := func(f string, a ...interface{}) { said = append(said, fmt.Sprintf(f, a...)) }
		for step := 0; step < 14; step++ {
			for k := rnd.Intn(5); k > 0; k-- {
				d := rnd.Intn(2)
				off := rnd.Int63n(w.n*unreadBS-9000) &^ 4095
				if rnd.Intn(3) == 0 { // near a check block
					off = checkBlocks(w.n)[rnd.Intn(len(checkBlocks(w.n)))] * unreadBS
				}
				switch rnd.Intn(4) {
				case 0, 1:
					p := make([]byte, 1+rnd.Intn(9000))
					rnd.Read(p)
					if off+int64(len(p)) > w.n*unreadBS {
						p = p[:100]
					}
					w.src[d].write(off, p)
					say("write disk %d block %d", d, off/unreadBS)
				case 2:
					w.bad[d].set(off, true)
					say("bad disk %d block %d", d, off/unreadBS)
				case 3:
					w.bad[d].mu.Lock()
					for a := range w.bad[d].at {
						delete(w.bad[d].at, a)
						say("healed disk %d block %d", d, a/unreadBS)
						break
					}
					w.bad[d].mu.Unlock()
				}
			}
			live := rnd.Intn(2) == 0
			if rnd.Intn(4) == 0 {
				atomic.StoreInt32(&w.tgt[rnd.Intn(2)].failNext, 1)
				say("a write fails")
			}
			audit, sample := rnd.Intn(6) == 0, rnd.Intn(20)
			res, err := w.pass(live, func(o *SendOptions) { o.Audit, o.Rehash, o.Sample = audit, audit, sample })
			for _, g := range w.tgt {
				atomic.StoreInt32(&g.failNext, 0)
			}
			if err != nil {
				say("copy (live %v, audit %v) broke off: %v", live, audit, err)
				continue
			}
			say("copy (live %v, audit %v): %d and %d unreadable, not read %d and %d", live, audit, res.Disks[0].ReadErrors, res.Disks[1].ReadErrors, res.Disks[0].NotRead, res.Disks[1].NotRead)
			if res.ReportWrong {
				t.Fatalf("seed %d: a right record was called wrong: %q", seed, said)
			}
			for d := range w.src {
				got := w.tgt[d].snapshot()
				for b := int64(0); b < w.n; b++ {
					if bytes.Equal(got[b*unreadBS:(b+1)*unreadBS], w.src[d].data[b*unreadBS:(b+1)*unreadBS]) {
						continue
					}
					if res.Disks[d].ReadErrors == 0 || !w.bad[d].in(b*unreadBS, unreadBS) {
						t.Fatalf("seed %d: disk %d block %d is not on the new VM, and nothing says so: %q", seed, d, b, said)
					}
				}
			}
		}
	}
}
