package vmware

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// A running VM with one disk on the fake server, copied by the engine. The
// disk is small and so are its blocks and the chunks read ahead, so that
// the numbers of a large disk show: 1024 blocks, 16 to a chunk.
const (
	rigSize  = 64 << 20
	rigBlock = 64 << 10
	rigChunk = 1 << 20
)

type passRig struct {
	t      *testing.T
	f      *fakeVC
	c      *Client
	data   []byte
	target string
	td     *cutTarget
	recv   *transfer.Receiver // the new VM: it knows which copy it holds
	memo   *transfer.PassMemo
}

func newPassRig(t *testing.T) *passRig {
	t.Helper()
	oldChunk := raSize
	readAhead, raSize = true, rigChunk
	t.Cleanup(func() { readAhead, raSize = false, oldChunk })
	r := &passRig{t: t, f: newFake(t), data: make([]byte, rigSize)}
	for off := 0; off < rigSize; off += 4096 {
		r.data[off] = byte(off>>12) | 1
	}
	vm := &fakeVM{id: "vm-7", name: "db01", power: "poweredOn", guest: "Ubuntu Linux (64-bit)", firmware: "bios", cpus: 2, mem: 2048, tools: "guestToolsRunning",
		ctrls: ctrlXML("ParaVirtualSCSIController", 1000, 0, "SCSI controller 0"),
		disks: []fakeDisk{{key: 2000, ctrl: 1000, unit: 0, label: "Hard disk 1", file: "[datastore 1] db01/db01.vmdk", capacity: rigSize}}}
	r.f.addVM(vm)
	r.f.addDiskFiles("datastore 1", "db01/db01.vmdk", r.data)
	r.f.cbtAreas[2000] = []transfer.Extent{{Offset: 0, Length: rigSize}}
	r.f.cbtSince = map[string]map[int][]transfer.Extent{}
	r.c = connect(t, r.f)
	r.target = filepath.Join(t.TempDir(), "t.img")
	td, err := transfer.OpenImageTarget(r.target, rigSize)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	r.td = &cutTarget{TargetDisk: td}
	r.recv = &transfer.Receiver{Disks: []transfer.TargetDisk{r.td}}
	return r
}

func (r *passRig) open() *Session {
	r.t.Helper()
	s, err := r.c.Open("vm-7", Options{EnableCBT: true})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { s.Close() })
	return s
}

// send runs one try of a pass; cut > 0: the connection ends after so many
// blocks were written on the new VM.
func (r *passRig) send(s *Session, o transfer.SendOptions, cut int64) (*transfer.SendResult, error) {
	r.t.Helper()
	snd, rcv, err := pair(r.t, "secret", "secret")
	if err != nil {
		r.t.Fatal(err)
	}
	r.td.mu.Lock()
	r.td.left, r.td.cut = cut, func() { rcv.Close() }
	r.td.mu.Unlock()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer rcv.Close()
		r.recv.Serve(rcv)
	}()
	o.BlockSize, o.Workers = rigBlock, 4
	res, err := transfer.Send(snd, s.Machine, s.Disks, o)
	snd.Close()
	wg.Wait()
	return res, err
}

type cutTarget struct {
	transfer.TargetDisk
	mu   sync.Mutex
	left int64 // blocks until cut; 0: never
	cut  func()
}

func (c *cutTarget) WriteAt(p []byte, off int64) (int, error) {
	c.mu.Lock()
	if c.left--; c.left == 0 {
		c.cut()
	}
	c.mu.Unlock()
	return c.TargetDisk.WriteAt(p, off)
}

// first makes the first copy and returns the change id it read.
func (r *passRig) first() string {
	r.t.Helper()
	s := r.open()
	id := s.Disks[0].(*Disk).ChangeToken()
	res, err := r.send(s, transfer.SendOptions{}, 0)
	if err != nil || res.Memo == nil {
		r.t.Fatalf("the first copy: %v", err)
	}
	r.memo = res.Memo
	if err := s.Close(); err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *passRig) equal() {
	r.t.Helper()
	got, err := os.ReadFile(r.target)
	if err != nil {
		r.t.Fatal(err)
	}
	for off := 0; off < rigSize; off += 4096 {
		if got[off] != r.data[off] || got[off+1] != r.data[off+1] {
			r.t.Fatalf("the new VM differs at %d", off)
		}
	}
}

// blocksAt: an announcement of blocks of n bytes.
func blocksAt(offs []int64, n int64) (l []transfer.Extent) {
	for _, off := range offs {
		l = append(l, transfer.Extent{Offset: off, Length: n})
	}
	return l
}

// nothingLeft: every announced block was taken, and its place is free. (A
// request counts as out until a moment after its block was handed over.)
func nothingLeft(t *testing.T, d *Disk) {
	t.Helper()
	var pre int
	var out, held int64
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		d.raMu.Lock()
		pre, out, held = len(d.pre), d.preInflight, d.preBuffered
		d.raMu.Unlock()
		if pre == 0 && out == 0 && held == 0 {
			return
		}
	}
	t.Errorf("left behind: %d blocks, %d requests, %d buffers", pre, out, held)
}

// A block announced to the source gets its memory when its fetch starts,
// not before: a later copy with 3 GiB of written blocks took 3 GiB, and the
// reader was killed on a collector with 4 GB (found on 2026-12-24 by
// reading the code and measured with it).
func TestAnnouncedBlocksGetTheirMemoryInTurn(t *testing.T) {
	r := newPassRig(t)
	s := r.open()
	d := s.Disks[0].(*Disk)
	var offs []int64
	for off := int64(0); off < rigSize; off += rigBlock {
		offs = append(offs, off)
	}
	opened := atomic.LoadInt64(&d.fetched)
	if opened > 1<<20 {
		t.Errorf("opening the disk asked for %d KiB", opened>>10)
	}
	held := func() (n int64) {
		d.raMu.Lock()
		defer d.raMu.Unlock()
		return int64(len(d.pre))
	}
	d.Prefetch(blocksAt(offs, rigBlock))
	most := held()
	var wg sync.WaitGroup
	var mu sync.Mutex
	next := int64(-1)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, rigBlock)
			for {
				i := atomic.AddInt64(&next, 1)
				if i >= int64(len(offs)) {
					return
				}
				if _, err := d.ReadAt(buf, offs[i]); err != nil {
					t.Error(err)
					return
				}
				if buf[0] != r.data[offs[i]] {
					t.Errorf("block at %d differs", offs[i])
				}
				h := held()
				mu.Lock()
				if h > most {
					most = h
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if limit := int64(raAheadMax + 1 + raKeepExtra); most > limit {
		t.Fatalf("%d of %d announced blocks were in memory at once, at most %d may be", most, len(offs), limit)
	}
	if got := atomic.LoadInt64(&d.fetched) - opened; got > rigSize {
		t.Errorf("fetched %d bytes for a disk of %d", got, int64(rigSize))
	}
	nothingLeft(t, d)
}

// A try ends with its connection and the next one announces again on the
// same open disk: what was fetched for the first and is read by both is not
// fetched twice, and what the second does not read holds no place (a few
// such blocks would stop the fetching ahead for good).
func TestAnnouncingAgain(t *testing.T) {
	r := newPassRig(t)
	s := r.open()
	d := s.Disks[0].(*Disk)
	var first, second []int64
	for b := int64(0); b < 512; b++ {
		first = append(first, b*rigBlock)
	}
	for b := int64(40); b < 512; b++ {
		if b >= 50 && b%2 == 0 {
			continue
		}
		second = append(second, b*rigBlock)
	}
	read := func(offs []int64) {
		t.Helper()
		buf := make([]byte, rigBlock)
		for _, off := range offs {
			if _, err := d.ReadAt(buf, off); err != nil || buf[0] != r.data[off] {
				t.Fatalf("block at %d: %v", off, err)
			}
		}
	}
	d.Prefetch(blocksAt(first, rigBlock))
	read(first[:40])
	time.Sleep(50 * time.Millisecond) // the next ones arrive, up to the limit
	before := atomic.LoadInt64(&d.fetched)
	d.Prefetch(blocksAt(second, rigBlock))
	read(second)
	n := (atomic.LoadInt64(&d.fetched) - before) / rigBlock
	if n >= int64(len(second)) || n < int64(len(second))-raAheadMax-1-raKeepExtra {
		t.Errorf("fetched %d blocks for %d announced, some of which were there", n, len(second))
	}
	nothingLeft(t, d)
}

// Small places are announced as they are, and each is one request of its own
// length: what lies around them is not asked of the server.
func TestSmallPlacesAreFetchedAsTheyAre(t *testing.T) {
	r := newPassRig(t)
	id := r.first()
	var areas []transfer.Extent
	for b := int64(1); b < 1024; b += 6 { // no check block among them but every fourth
		off := b*rigBlock + 8192
		r.data[off]++
		areas = append(areas, transfer.Extent{Offset: off, Length: 4096})
	}
	r.f.cbtSince[id] = map[int][]transfer.Extent{2000: areas}
	s := r.open()
	d := s.Disks[0].(*Disk)
	opened, reads := atomic.LoadInt64(&d.fetched), atomic.LoadInt64(&d.reads)
	res, err := r.send(s, transfer.SendOptions{Last: r.memo}, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.equal()
	// Sixteen of the blocks are read whole after that, to test the record.
	blocks, places := res.Disks[0].Sampled+16, int64(len(areas))
	if got, want := atomic.LoadInt64(&d.fetched)-opened, blocks*rigBlock+places*4096; got != want {
		t.Errorf("%d bytes asked of the server for %d places and %d blocks to compare, which are %d", got, places, blocks, want)
	}
	if n := atomic.LoadInt64(&d.reads) - reads; n != blocks+places {
		t.Errorf("%d requests for %d places and %d blocks", n, places, blocks)
	}
	nothingLeft(t, d)
}

// A copy that knows what was written and compares the whole disk all the
// same (asked for, or because a check block proved the record wrong) reads
// in large pieces, ahead, like a first copy. Until 2026-12-24 every block
// outside the record's areas was a request of its own: on the lab that is
// 8.5 MB/s instead of 60 to 100.
func TestAWholeCompareReadsAheadThoughTheRecordIsKnown(t *testing.T) {
	const chunks = rigSize / rigChunk
	t.Run("compare everything", func(t *testing.T) {
		r := newPassRig(t)
		id := r.first()
		r.data[5*rigBlock+1]++
		r.f.cbtSince[id] = map[int][]transfer.Extent{2000: {{Offset: 5 * rigBlock, Length: 4096}}}
		s := r.open()
		if _, err := r.send(s, transfer.SendOptions{Last: r.memo, Audit: true}, 0); err != nil {
			t.Fatal(err)
		}
		r.equal()
		if n := atomic.LoadInt64(&s.Disks[0].(*Disk).reads); n > chunks+8 {
			t.Errorf("%d requests for a disk of %d chunks", n, chunks)
		}
	})
	t.Run("a wrong record", func(t *testing.T) {
		r := newPassRig(t)
		id := r.first()
		r.data[1]++ // block 0 is a check block, and the record does not name it
		r.data[700*rigBlock+1]++
		r.f.cbtSince[id] = map[int][]transfer.Extent{2000: {{Offset: 5 * rigBlock, Length: 4096}}}
		s := r.open()
		res, err := r.send(s, transfer.SendOptions{Last: r.memo}, 0)
		if err != nil {
			t.Fatal(err)
		}
		r.equal()
		if !res.ReportWrong {
			t.Fatal("the wrong record was not found")
		}
		if n := atomic.LoadInt64(&s.Disks[0].(*Disk).reads); n > 256+chunks+16 {
			t.Errorf("%d requests: 256 check blocks and %d chunks are needed", n, chunks)
		}
	})
}

// The connection breaks in a later copy and the copy goes on over a new
// one, on the same open disk. What was delivered is not read again, and so
// not announced either: blocks nobody comes for would hold the places of
// the fetching ahead, and the rest would be read one by one. And only what
// is in question is read, not the whole disk (transfer.GoodCopy).
func TestARetryFetchesAheadAgain(t *testing.T) {
	for name, ln := range map[string]int64{"whole blocks": rigBlock, "small places": 4096} {
		t.Run(name, func(t *testing.T) {
			r := newPassRig(t)
			id := r.first()
			var areas []transfer.Extent
			for b := int64(0); b < 512; b++ { // half of the disk's blocks
				areas = append(areas, transfer.Extent{Offset: b * rigBlock, Length: ln})
				r.data[b*rigBlock+1]++
			}
			r.f.cbtSince[id] = map[int][]transfer.Extent{2000: areas}
			s := r.open()
			d := s.Disks[0].(*Disk)
			seen := transfer.NewSeen()
			if _, err := r.send(s, transfer.SendOptions{Last: r.memo, Seen: seen}, 300); err == nil {
				t.Fatal("the connection was to break")
			}
			before := atomic.LoadInt64(&d.fetched)
			res, err := r.send(s, transfer.SendOptions{Last: r.memo, Seen: seen}, 0)
			if err != nil {
				t.Fatal(err)
			}
			r.equal()
			done := res.Disks[0].Resumed
			if done < 100 {
				t.Fatalf("only %d blocks were taken over from the try before", done)
			}
			// The written blocks and the check blocks outside them, half of 256.
			need := 512 + 128 - done
			if ln < rigBlock {
				// A block of which the try before sent a place is compared whole,
				// and so are a few of the others (transfer/parts.go): the check
				// blocks are not read again.
				need = 512 + 16
			}
			if again := (atomic.LoadInt64(&d.fetched) - before) / rigBlock; again > need+8 {
				t.Errorf("the second try fetched %d blocks, %d were needed", again, need)
			}
			nothingLeft(t, d)
		})
	}
}

// A copy of the whole disk was paused after two thirds; the next one goes on from it.
// It asks the server for what is left, for the few blocks written since and for the check
// blocks, not once more for all that lies between them (the lab, 2026-12-25: 6 GiB
// read again of a VM of 6, of which 2.2 GiB had been compared).
func TestACopyThatGoesOnDoesNotReadTheRestAgain(t *testing.T) {
	r := newPassRig(t)
	s := r.open()
	id := s.Disks[0].(*Disk).ChangeToken()
	o := transfer.SendOptions{Seen: transfer.NewSeen()}
	const there = 700 // blocks that reach the new VM
	if _, err := r.send(s, o, there); err == nil {
		t.Fatal("the first copy was not cut off")
	}
	u := transfer.Unfinish(o.Seen, s.Disks, time.Now())
	if n := u.Bytes() / rigBlock; n < 600 {
		t.Fatalf("only %d blocks were compared", n)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var areas []transfer.Extent
	for b := int64(3); b < 600; b += 25 { // one block of every second chunk or so
		r.data[b*rigBlock] ^= 0x40
		areas = append(areas, transfer.Extent{Offset: b * rigBlock, Length: 4096})
	}
	r.f.cbtSince[id] = map[int][]transfer.Extent{2000: areas}
	s = r.open()
	d := s.Disks[0].(*Disk)
	opened := atomic.LoadInt64(&d.fetched)
	if _, err := r.send(s, transfer.SendOptions{Seen: transfer.NewSeen(), Before: u}, 0); err != nil {
		t.Fatal(err)
	}
	r.equal()
	// What is left (also what was on its way when the first copy was cut off), the
	// written blocks, the 256 check blocks, and the chunks at the seam.
	got, left := atomic.LoadInt64(&d.fetched)-opened, int64(rigSize-there*rigBlock)
	if most := left + int64(len(areas)+256)*rigBlock + 2*rigChunk; got > most {
		t.Errorf("%d KiB asked for, %d KiB were left to read: at most %d", got>>10, left>>10, most>>10)
	}
}
