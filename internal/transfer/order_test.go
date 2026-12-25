package transfer

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// One block, one frame, one outcome. The receiver writes frames on several
// goroutines; two frames of one block in flight used to race on the disk
// and on the block table (the race detector saw it in
// TestOnlyWrittenAreasAreReadAgain): the sender sent a check block that
// differed, then, comparing the whole disk because the platform's report
// was wrong, sent the same block again.

// countTarget is a destination disk that counts the frames written per
// block and can hold a write back (delay).
type countTarget struct {
	*FileDisk
	bs    int64
	mu    sync.Mutex
	n     map[int64]int
	delay func(b int64, nth int) time.Duration
}

func (c *countTarget) note(off int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == nil {
		c.n = map[int64]int{}
	}
	c.n[off/c.bs]++
	return c.n[off/c.bs]
}

func (c *countTarget) WriteAt(p []byte, off int64) (int, error) {
	nth := c.note(off)
	if c.delay != nil {
		if d := c.delay(off/c.bs, nth); d > 0 {
			time.Sleep(d)
		}
	}
	return c.FileDisk.WriteAt(p, off)
}

func (c *countTarget) Zero(off, n int64) error {
	nth := c.note(off)
	if c.delay != nil {
		if d := c.delay(off/c.bs, nth); d > 0 {
			time.Sleep(d)
		}
	}
	return c.FileDisk.Zero(off, n)
}

func (c *countTarget) reset() map[int64]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.n
	c.n = nil
	return n
}

// liveDisk is a changed-block-tracking source that keeps running: after the
// first read of block `changeAt` in a pass, the guest writes that block.
type liveDisk struct {
	*trackDisk
	path     string
	bs       int64
	changeAt int64
	once     sync.Once
}

func (d *liveDisk) ReadAt(p []byte, off int64) (int, error) {
	n, err := d.trackDisk.ReadAt(p, off)
	if off/d.bs == d.changeAt {
		d.once.Do(func() {
			f, _ := os.OpenFile(d.path, os.O_RDWR, 0)
			f.WriteAt([]byte("written by the guest during the pass"), d.changeAt*d.bs+20)
			f.Close()
		})
	}
	return n, err
}

// tableMatches: every block the receiver's table calls known has the hash
// of what the destination holds.
func tableMatches(t *testing.T, r *Receiver, td TargetDisk, dst string, bs int) {
	t.Helper()
	r.mu.Lock()
	tab := r.tables[td.Name()]
	r.mu.Unlock()
	if tab == nil {
		t.Fatal("no table")
	}
	data, _ := os.ReadFile(dst)
	zh := newZeroHashes(bs)
	tab.mu.Lock()
	defer tab.mu.Unlock()
	for b := range tab.hashes {
		if !tab.known[b] {
			continue
		}
		off := int64(b) * int64(bs)
		end := off + int64(bs)
		if end > int64(len(data)) {
			end = int64(len(data))
		}
		p := data[off:end]
		var h proto.Hash
		if IsZero(p) {
			h = zh.of(len(p))
		} else {
			h = proto.HashBlock(p)
		}
		if h != tab.hashes[b] {
			t.Fatalf("block %d: the table says %x, the destination holds %x", b, tab.hashes[b][:6], h[:6])
		}
	}
}

func openTrack(t *testing.T, src, token string, written map[string][]Extent) *trackDisk {
	fd, err := OpenImage(src, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fd.Close() })
	return &trackDisk{FileDisk: fd, token: token, written: written}
}

// (1) Two frames of one block with different content, back to back, the
// first one's write held back: the disk ends with the second frame's
// content and the table with its hash.
func TestTwoFramesOfOneBlockLandInArrivalOrder(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 64 << 20
	src := mkImage(t, dir, "s.img", size, 21)
	dst := filepath.Join(dir, "t.img")
	fd, err := OpenImageTarget(dst, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fd.Close() })
	td := &countTarget{FileDisk: fd, bs: bs}
	r := &Receiver{Disks: []TargetDisk{td}}
	o := SendOptions{BlockSize: bs, Workers: 4}
	res, _ := passDisks(t, r, []SourceDisk{openTrack(t, src, "c1", nil)}, o)
	same(t, src, dst, size)

	// Block 0 (a check block) is written but not reported: the report is
	// wrong, the whole disk is compared. Meanwhile the guest writes block 0
	// again, so its second look differs from the first: two frames. The
	// first one's write is slow.
	f, _ := os.OpenFile(src, os.O_RDWR, 0)
	f.WriteAt([]byte("unreported"), 9)
	f.WriteAt([]byte("reported"), 300*bs)
	f.Close()
	td.reset()
	td.delay = func(b int64, nth int) time.Duration {
		if b == 0 && nth == 1 {
			return 300 * time.Millisecond
		}
		return 0
	}
	d := &liveDisk{trackDisk: openTrack(t, src, "c2", map[string][]Extent{"c1": {{Offset: 300 * bs, Length: 8}}}), path: src, bs: bs, changeAt: 0}
	o.Last = res.Memo
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	if n := td.reset()[0]; n != 2 {
		t.Fatalf("block 0 was written %d times; this test needs 2 frames (report wrong + guest write)", n)
	}
	if !res.ReportWrong {
		t.Fatal("the wrong report was not caught")
	}
	same(t, src, dst, size)
	tableMatches(t, r, td, dst, bs)
}

// (2) A write racing the hash answer on one block: the table holds what is
// on the disk (the writer's hash), never the hash of what the reader saw.
func TestWriteRacingTheHasherOnOneBlock(t *testing.T) {
	tab := &table{blockSize: 4096, hashes: make([]proto.Hash, 4), known: make([]bool, 4), unsynced: make([]uint64, 1)}
	old, cur := proto.HashBlock([]byte("old")), proto.HashBlock([]byte("new"))

	// The hasher starts reading block 1; a frame for it arrives and is
	// written; the hasher then stores what it read (old): ignored.
	if !tab.beginHash(1) {
		t.Fatal("an unknown block is hashed")
	}
	prev, me := tab.beginWrite(1)
	if prev != nil {
		t.Fatal("no earlier frame")
	}
	tab.endWrite(1, me, true, cur, nil)
	tab.endHash(1, true, old)
	if !tab.known[1] || tab.hashes[1] != cur {
		t.Fatalf("block 1: known=%v hash=%x, want the writer's", tab.known[1], tab.hashes[1][:4])
	}

	// A frame in flight: the hasher waits for it and does not read the disk.
	_, me = tab.beginWrite(2)
	got := make(chan bool)
	go func() { got <- tab.beginHash(2) }()
	select {
	case <-got:
		t.Fatal("the hasher read a block while it was being written")
	case <-time.After(50 * time.Millisecond):
	}
	tab.endWrite(2, me, true, cur, nil)
	if <-got || tab.hashes[2] != cur {
		t.Fatal("after the write the writer's hash is the answer")
	}

	// A failed write: the block is unknown again and is read.
	_, me = tab.beginWrite(3)
	tab.endWrite(3, me, false, cur, nil)
	if tab.known[3] || !tab.beginHash(3) {
		t.Fatal("a block whose write failed must be read again")
	}
	tab.endHash(3, true, old)
	if tab.hashes[3] != old {
		t.Fatal("hash of a block read after a failed write")
	}

	// Frames of one block: each waits for the one before.
	p1, a := tab.beginWrite(0)
	p2, b := tab.beginWrite(0)
	if p1 != nil || p2 != a {
		t.Fatal("the second frame must wait for the first")
	}
	tab.endWrite(0, a, true, old, nil)
	tab.endWrite(0, b, true, cur, nil)
	if tab.hashes[0] != cur || len(tab.inflight) != 0 {
		t.Fatalf("last frame's hash: %x, in flight %d", tab.hashes[0][:4], len(tab.inflight))
	}
}

// (3) The sender sends a block at most once in a pass: with an extent list
// that overlaps itself and repeats areas, and when a wrong report makes it
// compare the whole disk after the check blocks.
func TestOneFramePerBlockAndPass(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 64 << 20
	src := mkImage(t, dir, "s.img", size, 22)
	dst := filepath.Join(dir, "t.img")
	fd, err := OpenImageTarget(dst, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fd.Close() })
	td := &countTarget{FileDisk: fd, bs: bs}
	r := &Receiver{Disks: []TargetDisk{td}}
	o := SendOptions{BlockSize: bs, Workers: 4}
	res, _ := passDisks(t, r, []SourceDisk{openTrack(t, src, "c1", nil)}, o)
	td.reset()
	poke := func(off int64) {
		f, _ := os.OpenFile(src, os.O_RDWR, 0)
		f.WriteAt([]byte{0xee, 0x11, byte(off)}, off)
		f.Close()
	}
	// Overlapping and repeated areas, all reported.
	poke(50*bs + 3)
	poke(51 * bs)
	poke(90*bs + bs - 1)
	ext := []Extent{{Offset: 50 * bs, Length: 2 * bs}, {Offset: 50*bs + 3, Length: 3}, {Offset: 51 * bs, Length: 1}, {Offset: 90*bs + bs - 1, Length: 2},
		{Offset: 50 * bs, Length: 2 * bs}, {Offset: 90 * bs, Length: bs}}
	o.Last = res.Memo
	res, _ = passDisks(t, r, []SourceDisk{openTrack(t, src, "c2", map[string][]Extent{"c1": ext})}, o)
	same(t, src, dst, size)
	for b, n := range td.reset() {
		if n > 1 {
			t.Fatalf("overlapping extents: block %d written %d times", b, n)
		}
	}
	// A wrong report: check blocks differ, everything is compared.
	poke(0 + 40)
	poke(1023*bs + 7) // the last block: a check block too
	poke(600 * bs)
	o.Last = res.Memo
	res, _ = passDisks(t, r, []SourceDisk{openTrack(t, src, "c3", map[string][]Extent{"c2": {{Offset: 600 * bs, Length: 3}}})}, o)
	same(t, src, dst, size)
	if !res.ReportWrong {
		t.Fatal("wrong report not caught")
	}
	for b, n := range td.reset() {
		if n > 1 {
			t.Fatalf("wrong report: block %d written %d times in one pass", b, n)
		}
	}
	if st := res.Disks[0]; st.SentBlocks != 3 {
		t.Fatalf("sent %d blocks, want 3 (each once): %+v", st.SentBlocks, st)
	}
	tableMatches(t, r, td, dst, bs)
}

// cutDisk is a tracked source whose read at failAt fails like a lost link
// (StrictReader), ending the attempt.
type cutDisk struct {
	*trackDisk
	failAt int64
}

func (d *cutDisk) ReadAt(p []byte, off int64) (int, error) {
	if d.failAt >= 0 && off <= d.failAt && d.failAt < off+int64(len(p)) {
		return 0, errors.New("connection to the host lost")
	}
	return d.trackDisk.ReadAt(p, off)
}
func (d *cutDisk) ReadErrorsFatal() bool { return true }

// (4) Passes over random written areas (overlapping, repeated, sometimes
// missing one), a guest that writes during the pass, and a lost connection
// with a second attempt: after each pass the destination equals the source
// block for block, and the table equals the destination.
func TestRandomPassesKeepDestinationAndTableRight(t *testing.T) {
	const bs = 64 << 10
	const size = 32 << 20
	const nb = size / bs
	for seed := int64(1); seed <= 6; seed++ {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			dir := t.TempDir()
			src := mkImage(t, dir, "s.img", size, seed+100)
			dst := filepath.Join(dir, "t.img")
			fd, err := OpenImageTarget(dst, size)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { fd.Close() })
			td := &countTarget{FileDisk: fd, bs: bs, delay: func(b int64, nth int) time.Duration {
				if b%7 == 0 && nth == 1 {
					return 2 * time.Millisecond
				}
				return 0
			}}
			r := &Receiver{Disks: []TargetDisk{td}}
			o := SendOptions{BlockSize: bs, Workers: 1 + rng.Intn(6)}
			res, _ := passDisks(t, r, []SourceDisk{openTrack(t, src, "p0", nil)}, o)
			memo := res.Memo
			for pass := 1; pass <= 4; pass++ {
				tok := fmt.Sprintf("p%d", pass)
				prev := fmt.Sprintf("p%d", pass-1)
				var ext []Extent
				f, _ := os.OpenFile(src, os.O_RDWR, 0)
				for i := 0; i < 1+rng.Intn(12); i++ {
					off := rng.Int63n(size - 8)
					f.WriteAt([]byte{byte(rng.Intn(256)), byte(pass), 0x5a}, off)
					// Reported, in an area around it that may overlap others.
					k := rng.Int63n(bs)
					ext = append(ext, Extent{Offset: off - k, Length: k + 3 + rng.Int63n(2*bs)})
					if rng.Intn(3) == 0 {
						ext = append(ext, ext[rng.Intn(len(ext))]) // repeated
					}
				}
				if rng.Intn(3) == 0 {
					// A write the platform does not report, in block 0 (a
					// check block): caught, and the whole disk is compared.
					f.WriteAt([]byte{0xab, byte(pass)}, 100)
				}
				f.Close()
				o.Last = memo
				var d SourceDisk = openTrack(t, src, tok, map[string][]Extent{prev: ext})
				if rng.Intn(2) == 0 {
					d = &liveDisk{trackDisk: openTrack(t, src, tok, map[string][]Extent{prev: ext}), path: src, bs: bs, changeAt: rng.Int63n(nb)}
				}
				if rng.Intn(3) == 0 {
					// The link breaks during the pass; the next attempt
					// remembers what it read (Seen), as the manager does.
					o.Seen = NewSeen()
					cut := &cutDisk{trackDisk: openTrack(t, src, tok, map[string][]Extent{prev: ext}), failAt: rng.Int63n(size)}
					snd, rcv, err := pair(t, "secret", "secret")
					if err != nil {
						t.Fatal(err)
					}
					done := make(chan struct{})
					go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
					Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, []SourceDisk{cut}, o)
					snd.Close()
					<-done
				}
				res, _ = passDisks(t, r, []SourceDisk{d}, o)
				o.Seen = nil
				if lv, ok := d.(*liveDisk); ok {
					// The guest wrote during the pass: the next pass
					// reports it.
					ext = append(ext, Extent{Offset: lv.changeAt*bs + 20, Length: 40})
					res, _ = passDisks(t, r, []SourceDisk{openTrack(t, src, tok+"b", map[string][]Extent{tok: {{Offset: lv.changeAt*bs + 20, Length: 40}}})}, SendOptions{BlockSize: bs, Workers: o.Workers, Last: res.Memo})
				}
				a, _ := os.ReadFile(src)
				b, _ := os.ReadFile(dst)
				if !bytes.Equal(a, b[:size]) {
					for i := int64(0); i < nb; i++ {
						if !bytes.Equal(a[i*bs:(i+1)*bs], b[i*bs:(i+1)*bs]) {
							t.Fatalf("pass %d: block %d differs from the source", pass, i)
						}
					}
				}
				tableMatches(t, r, td, dst, bs)
				memo = res.Memo
				td.reset()
			}
		})
	}
}
