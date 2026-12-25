package transfer

import (
	"bytes"
	"errors"
	"math/rand"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// flushTarget is a Linux block device written through the system's cache, page
// by page: WriteAt puts the data there and succeeds, Sync writes it back. A
// write-back that fails (fail: what was written at these offsets, each once) is
// told by one Sync; the pages then count as clean and read as what was
// written, while the device keeps what it held.
type flushTarget struct {
	mu     sync.Mutex
	stable []byte
	cache  map[int64][]byte // the pages, by their offset
	dirty  map[int64]bool   // those that wait to be written back
	from   map[int64]int64  // the write that a page holds: its offset
	fail   map[int64]bool
	noDrop bool // the cache cannot be dropped (no right to)
	down   bool // no write-back works, and every Sync has something to say
}

const flushPage = 4096

func newFlushTarget(n int, fail ...int64) *flushTarget {
	d := &flushTarget{stable: make([]byte, n), cache: map[int64][]byte{}, dirty: map[int64]bool{}, from: map[int64]int64{}, fail: map[int64]bool{}}
	for _, off := range fail {
		d.fail[off] = true
	}
	return d
}

func (d *flushTarget) Name() string { return "/dev/vda" }
func (d *flushTarget) Size() int64  { return int64(len(d.stable)) }

// pages gives f, for every page that p at off touches, the bytes of the cache
// and those of p.
func (d *flushTarget) pages(p []byte, off int64, f func(page int64, c, p []byte)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for len(p) > 0 {
		at := off &^ (flushPage - 1)
		if d.cache[at] == nil {
			end := at + flushPage
			if end > d.Size() {
				end = d.Size()
			}
			d.cache[at] = append([]byte(nil), d.stable[at:end]...)
		}
		c := d.cache[at][off-at:]
		if len(c) > len(p) {
			c = c[:len(p)]
		} else if len(c) == 0 {
			panic("past the end of the disk")
		}
		f(at, c, p[:len(c)])
		p, off = p[len(c):], off+int64(len(c))
	}
}
func (d *flushTarget) ReadAt(p []byte, off int64) (int, error) {
	d.pages(p, off, func(_ int64, c, p []byte) { copy(p, c) })
	return len(p), nil
}
func (d *flushTarget) WriteAt(p []byte, off int64) (int, error) {
	d.pages(p, off, func(page int64, c, p []byte) {
		copy(c, p)
		d.dirty[page], d.from[page] = true, off
	})
	return len(p), nil
}
func (d *flushTarget) Zero(off, n int64) error {
	_, err := d.WriteAt(make([]byte, n), off)
	return err
}
func (d *flushTarget) Sync() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var err error
	if d.down {
		err = errors.New("input/output error")
	}
	var lost []int64
	for page := range d.dirty {
		if d.fail[d.from[page]] || d.down {
			lost = append(lost, d.from[page])
			err = errors.New("input/output error")
		} else {
			copy(d.stable[page:], d.cache[page])
		}
		delete(d.dirty, page)
	}
	for _, off := range lost {
		delete(d.fail, off)
	}
	return err
}
func (d *flushTarget) DropCache() error {
	if err := d.Sync(); err != nil {
		return &FlushError{Err: err}
	}
	if d.noDrop {
		return errors.New("operation not permitted")
	}
	d.mu.Lock()
	d.cache = map[int64][]byte{}
	d.mu.Unlock()
	return nil
}

// A part of a block was written and the disk did not take it: the block is in
// doubt like one that was written as a whole.
func TestAPartThatTheDiskDidNotTake(t *testing.T) {
	tab := &table{blockSize: 4096, hashes: make([]proto.Hash, 70), known: make([]bool, 70), unsynced: make([]uint64, 2)}
	_, me := tab.beginWrite(66)
	tab.endWrite(66, me, true, proto.Hash{1}, nil)
	tab.synced()
	_, me = tab.beginWrite(66)
	tab.endWrite(66, me, true, proto.Hash{}, &Extent{Offset: 66 << 20, Length: 4096}) // a part of it
	if n := tab.lost(true); n != 1 || !tab.known[66] || tab.hashes[66] != (proto.Hash{}) {
		t.Fatalf("%d block(s) in doubt; known %v, hash %x: a read from the cache would call it copied", n, tab.known[66], tab.hashes[66])
	}
}

func (d *flushTarget) differs(t *testing.T, want []byte, bs int) (n int) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	for off := 0; off < len(want); off += bs {
		if !bytes.Equal(d.stable[off:off+bs], want[off:off+bs]) {
			n++
		}
	}
	return n
}

// A flush that failed at the end of a copy: the blocks were in the table as
// copied, the next copy and the cutover left them out, and both ended well
// with the block missing on the new VM's disk.
func TestAFailedFlushIsCopiedAgain(t *testing.T) {
	const bs, blocks = 64 << 10, 64
	src := &memSource{data: make([]byte, blocks*bs)}
	rand.New(rand.NewSource(1)).Read(src.data)
	o := SendOptions{BlockSize: bs, Workers: 4}
	open := func() []SourceDisk { return []SourceDisk{src.open("disk0", 0, nil, "f")} }

	for _, noDrop := range []bool{false, true} {
		tg := newFlushTarget(len(src.data), 7*bs, 41*bs)
		tg.noDrop = noDrop
		r := &Receiver{Disks: []TargetDisk{tg}}
		if _, err := memPass(t, r, open(), o); err == nil || !strings.Contains(err.Error(), "write errors") || !strings.Contains(err.Error(), "did not take everything") {
			t.Fatalf("the copy whose flush fails: %v", err)
		}
		if n := tg.differs(t, src.data, bs); n != 2 {
			t.Fatalf("the test's disk lacks %d blocks, want 2", n)
		}
		res, err := memPass(t, r, open(), o)
		if err != nil {
			t.Fatal(err)
		}
		// The disk is read again and only what it lacks is sent; without a
		// way past the cache all of that copy's blocks are.
		want := int64(2)
		if noDrop {
			want = blocks
		}
		if n := tg.differs(t, src.data, bs); n != 0 || res.Disks[0].SentBlocks != want {
			t.Fatalf("cache cannot be dropped %v: %d block(s) differ after a copy that ended well, %d sent (want %d)", noDrop, n, res.Disks[0].SentBlocks, want)
		}
		// All is on the disk now: nothing is in doubt any more.
		if res, err = memPass(t, r, open(), o); err != nil || res.Disks[0].SentBlocks != 0 {
			t.Fatalf("the copy after it: %v, sent %d", err, res.Disks[0].SentBlocks)
		}
	}
}

// The write-back fails after a copy broke off, with nobody there to be told:
// a copy that compares everything reads the disk, not the cache.
func TestAFlushThatFailedUnheard(t *testing.T) {
	const bs, blocks = 64 << 10, 16
	src := &memSource{data: make([]byte, blocks*bs)}
	rand.New(rand.NewSource(2)).Read(src.data)
	open := func() []SourceDisk { return []SourceDisk{src.open("disk0", 0, nil, "f")} }
	tg := newFlushTarget(len(src.data), 3*bs)
	r := &Receiver{Disks: []TargetDisk{tg}}
	for off := 0; off < len(src.data); off += bs {
		tg.WriteAt(src.data[off:off+bs], int64(off))
	}
	res, err := memPass(t, r, open(), SendOptions{BlockSize: bs, Workers: 2, Rehash: true})
	if err != nil || res.Disks[0].SentBlocks != 1 || tg.differs(t, src.data, bs) != 0 {
		t.Fatalf("%v, sent %d, %d block(s) differ", err, res.Disks[0].SentBlocks, tg.differs(t, src.data, bs))
	}
	// Storage that takes nothing at all: said, not read through the cache.
	r.atRest(func() { tg.down = true })
	if _, err := memPass(t, r, open(), SendOptions{BlockSize: bs, Workers: 2, Rehash: true}); err == nil || !strings.Contains(err.Error(), "write errors") {
		t.Fatalf("a disk that takes nothing: %v", err)
	}
}

// What the adaptation wrote did not reach the disk: the cutover is told.
func TestAdaptationThatIsNotOnTheDisk(t *testing.T) {
	const bs = 64 << 10
	src := &memSource{data: make([]byte, 4*bs)}
	rand.New(rand.NewSource(3)).Read(src.data)
	tg := newFlushTarget(len(src.data))
	r := &Receiver{Disks: []TargetDisk{tg}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		tg.WriteAt(make([]byte, bs), 0)
		tg.mu.Lock()
		tg.fail[0] = true
		tg.mu.Unlock()
		return "adapted", nil
	}}
	res, err := memPass(t, r, []SourceDisk{src.open("disk0", 0, nil, "f")}, SendOptions{BlockSize: bs, Workers: 2, Final: true, FinalID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.FinalizeOK || !strings.Contains(res.FinalizeLog, "FINALIZE FAILED: write errors on /dev/vda") {
		t.Fatalf("ok %v, log %q", res.FinalizeOK, res.FinalizeLog)
	}
}
