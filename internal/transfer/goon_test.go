package transfer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// goDisk: a source with an optional state token and record of writes,
// counting its reads; cut is called once after cutAt reads (the pass is
// broken off there, as a pause or a lost link does).
type goDisk struct {
	*FileDisk
	token   string
	change  string
	written map[string][]Extent
	_       [0]atomic.Int64 // align32
	reads   int64
	cutAt   int64
	cut     func()
	once    sync.Once
}

func (d *goDisk) StateToken() string  { return d.token }
func (d *goDisk) ChangeToken() string { return d.change }
func (d *goDisk) ChangedSince(token string) ([]Extent, error) {
	if ext, ok := d.written[token]; ok {
		return ext, nil
	}
	return nil, errors.New("unknown change id")
}

// askDisk: a goDisk whose ChangedSince also lays out the pass (VMware); the
// question to go on must come through AskChangedSince.
type askDisk struct {
	*goDisk
	asked, planned int
}

func (d *askDisk) ChangedSince(token string) ([]Extent, error) {
	d.planned++
	return d.goDisk.ChangedSince(token)
}
func (d *askDisk) AskChangedSince(token string) ([]Extent, error) {
	d.asked++
	return d.goDisk.ChangedSince(token)
}

func TestGoingOnOnlyAsksTheRecordOfWrites(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	const blocks = size / bs
	src, dst, r, open := goOnWorld(t)
	o := SendOptions{BlockSize: bs, Workers: 1}
	d := open()
	d.change, d.cutAt = "cid-1", blocks*3/4
	u := brokenPass(t, r, d, o)
	poke(t, src, 4*bs+10)

	d = open()
	d.change = "cid-2"
	d.written = map[string][]Extent{"cid-1": {{Offset: 4 * bs, Length: bs}}}
	a := &askDisk{goDisk: d}
	o.Before, o.Seen = u, NewSeen()
	passDisks(t, r, []SourceDisk{a}, o)
	same(t, src, dst, size)
	if a.asked != 1 || a.planned != 0 {
		t.Fatalf("going on asked %d time(s) and laid out the pass %d time(s); want 1 and 0 (the pass compares in full: no last pass)", a.asked, a.planned)
	}
	if d.reads > blocks/2 {
		t.Fatalf("read %d of %d blocks: the stopped part was read again", d.reads, blocks)
	}
}

func (d *goDisk) ReadAt(p []byte, off int64) (int, error) {
	if n := atomic.AddInt64(&d.reads, 1); d.cut != nil && n == d.cutAt {
		d.once.Do(d.cut)
	}
	return d.FileDisk.ReadAt(p, off)
}

// brokenPass runs a pass that is cut off after d.cutAt reads; it returns
// what the pass compared, as the reading program keeps it.
func brokenPass(t *testing.T, r *Receiver, d *goDisk, o SendOptions) *Unfinished {
	t.Helper()
	return brokenDisk(t, r, d, d, o)
}

// brokenDisk: the same for a source disk built on d.
func brokenDisk(t *testing.T, r *Receiver, d *goDisk, src SourceDisk, o SendOptions) *Unfinished {
	t.Helper()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer rcv.Close()
		r.Serve(rcv)
	}()
	d.cut = func() { snd.Close() }
	o.Seen = NewSeen()
	_, err = Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, []SourceDisk{src}, o)
	snd.Close()
	wg.Wait()
	if err == nil {
		t.Fatal("the cut pass ended well")
	}
	u := Unfinish(o.Seen, []SourceDisk{src}, time.Now())
	if u == nil {
		t.Fatal("the cut pass kept nothing of what it compared")
	}
	return u
}

func goOnWorld(t *testing.T) (src, dst string, r *Receiver, open func() *goDisk) {
	dir := t.TempDir()
	const size = 64 << 20
	src = mkImage(t, dir, "s.img", size, 11)
	dst = filepath.Join(dir, "t.img")
	td, err := OpenImageTarget(dst, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	r = &Receiver{Disks: []TargetDisk{td}}
	open = func() *goDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return &goDisk{FileDisk: fd}
	}
	return
}

// The lab, release 144: a 60 GiB compare of a powered-off VMware VM was
// paused after 43.8 GiB, and the next pass compared all 60 GiB again.
// When the source is provably in the same state (same state token), the
// next pass does not read again what the stopped one compared.
func TestStoppedCompareGoesOnWhereTheSourceIsTheSame(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	const blocks = size / bs
	src, dst, r, open := goOnWorld(t)
	var lines []string
	var mu sync.Mutex
	o := SendOptions{BlockSize: bs, Workers: 1, Logf: func(f string, a ...interface{}) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, a...))
		mu.Unlock()
	}}
	d := open()
	d.token, d.cutAt = "off-A", blocks*3/4
	u := brokenPass(t, r, d, o)
	if u.Bytes() < size/2 {
		t.Fatalf("the cut pass kept %d bytes, want most of the disk", u.Bytes())
	}
	read := human(u.Bytes())

	d = open()
	d.token = "off-A"
	o.Before, o.Seen = u, NewSeen()
	passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dst, size)
	if d.reads > blocks/2 {
		t.Fatalf("the next pass read %d of %d blocks: it compared from the first block again", d.reads, blocks)
	}
	all := strings.Join(lines, "\n")
	if !strings.Contains(all, "goes on from there") || !strings.Contains(all, "same state as then") {
		t.Fatalf("no line says the copy goes on, and why:\n%s", all)
	}
	// R4c, the lab, release 144: the figure is what the stopped pass read
	// (its disk line's "compared" also counts what it did not read), and
	// the line says so.
	if !strings.Contains(all, "had read "+read+" of the source that a later copy can go by") || strings.Contains(all, "had compared") {
		t.Fatalf("the figure of the stopped pass:\n%s", all)
	}
}

// D4a, the lab, release 146: a copy that went on from a paused one said
// "the copy paused at ..." and in its next line "the part the stopped copy
// compared": one word for one copy.
func TestGoOnLinesNameTheEarlierCopyOneWay(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	const blocks = size / bs
	_, _, r, open := goOnWorld(t)
	var lines []string
	var mu sync.Mutex
	o := SendOptions{BlockSize: bs, Workers: 1, Logf: func(f string, a ...interface{}) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, a...))
		mu.Unlock()
	}}
	d := open()
	d.token, d.cutAt = "off-A", blocks*3/4
	u := brokenPass(t, r, d, o)
	d = open()
	d.token = "off-A"
	o.Before, o.Seen, o.Earlier = u, NewSeen(), &EarlierPass{At: time.Now(), How: "paused"}
	passDisks(t, r, []SourceDisk{d}, o)
	all := strings.Join(lines, "\n")
	if !strings.Contains(all, "the copy paused at") || !strings.Contains(all, "the part the paused copy compared") || strings.Contains(all, "stopped copy") {
		t.Fatalf("the words for the earlier copy:\n%s", all)
	}
}

// A running source without a record of writes: what the stopped pass read
// belongs to a state that is gone; everything is compared again, and the
// line says why. A write made meanwhile reaches the new VM.
func TestStoppedCompareStartsAgainWithoutProof(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	const blocks = size / bs
	src, dst, r, open := goOnWorld(t)
	var lines []string
	o := SendOptions{BlockSize: bs, Workers: 1, Logf: func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) }}
	d := open()
	d.cutAt = blocks * 3 / 4
	u := brokenPass(t, r, d, o)
	poke(t, src, 4*bs+10)

	d = open()
	o.Before, o.Seen = u, NewSeen()
	passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dst, size)
	if d.reads != blocks {
		t.Fatalf("read %d of %d blocks: a running source without a record must be compared in full", d.reads, blocks)
	}
	if all := strings.Join(lines, "\n"); !strings.Contains(all, "none of it is used") || !strings.Contains(all, "keeps no record of where") {
		t.Fatalf("no line says why the stopped compare is not used:\n%s", all)
	}
}

// A running source with a record of writes: the stopped pass's part is
// used but for what the record names as written since; that is read again
// and reaches the new VM.
func TestStoppedCompareGoesOnWithTheRecordOfWrites(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	const blocks = size / bs
	src, dst, r, open := goOnWorld(t)
	var lines []string
	o := SendOptions{BlockSize: bs, Workers: 1, Logf: func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) }}
	d := open()
	d.change, d.cutAt = "cid-1", blocks*3/4
	u := brokenPass(t, r, d, o)
	poke(t, src, 4*bs+10)

	d = open()
	d.change = "cid-2"
	d.written = map[string][]Extent{"cid-1": {{Offset: 4 * bs, Length: bs}}}
	o.Before, o.Seen = u, NewSeen()
	passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dst, size)
	if d.reads > blocks/2 {
		t.Fatalf("read %d of %d blocks: the record covers the gap, the stopped part is not read again", d.reads, blocks)
	}
	if all := strings.Join(lines, "\n"); !strings.Contains(all, "record of writes names what was written since") {
		t.Fatalf("no line says the record covers the gap:\n%s", all)
	}

	// The same with a record that is not proven (Sample): not used.
	d = open()
	d.change, d.cutAt = "cid-3", blocks*3/4
	u = brokenPass(t, r, d, o)
	d = open()
	d.change = "cid-4"
	d.written = map[string][]Extent{"cid-3": {}}
	o.Before, o.Seen, o.Sample = u, NewSeen(), 4
	passDisks(t, r, []SourceDisk{d}, o)
	if d.reads != blocks {
		t.Fatalf("an unproven record: read %d of %d blocks, want all", d.reads, blocks)
	}
}

// A copy by the record goes on from one that was stopped. That one had read the
// check blocks already, which test the record: they are read again. The record
// left out what was written after the stopped copy had read it, and one of those
// places is in a check block: nothing counts any more that was taken over on the
// record's word.
func TestGoingOnStillTestsTheRecord(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	src, dst, r, open := goOnWorld(t)
	o := SendOptions{BlockSize: bs, Workers: 1}
	d := open()
	d.change = "cid-1"
	first, _ := passDisks(t, r, []SourceDisk{d}, o)
	o.Last = first.Memo

	var named []Extent
	for b := int64(100); b < 200; b++ {
		poke(t, src, b*bs+10)
		named = append(named, Extent{Offset: b * bs, Length: bs})
	}
	d = open()
	d.change, d.written = "cid-2", map[string][]Extent{"cid-1": named}
	d.cutAt = unchangedCheck + 50
	u := brokenPass(t, r, d, o)

	check := checkBlocks(size / bs)[200]
	poke(t, src, check*bs+5000)
	poke(t, src, 101*bs+5000) // the stopped copy has brought what was there before
	d = open()
	d.change, d.written = "cid-3", map[string][]Extent{"cid-1": named, "cid-2": {}}
	o.Before, o.Seen, o.Final = u, NewSeen(), true
	res, _ := passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dst, size)
	if !res.ReportWrong {
		t.Fatalf("the record left out a write in block %d, a check block, and counts as right: %+v", check, res.Disks)
	}
}

// The same where the copy that goes on compares every block. What it finds
// changed in a check block it has sent, so no later copy would see it. And it
// may end early itself, before it has judged that.
func TestGoingOnWholeTestsTheRecord(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	const blocks = size / bs
	for _, twice := range []bool{false, true} {
		src, dst, r, open := goOnWorld(t)
		o := SendOptions{BlockSize: bs, Workers: 1}
		d := open()
		d.change, d.cutAt = "cid-1", blocks*3/4
		o.Before = brokenPass(t, r, d, o)
		check := checkBlocks(blocks)[50]
		poke(t, src, check*bs+5000)
		poke(t, src, (check+1)*bs+5000)
		d = open()
		d.change, d.written = "cid-2", map[string][]Extent{"cid-1": {}}
		if twice {
			d.cutAt = 100
			o.Before = brokenPass(t, r, d, o)
			d = open()
			d.change, d.written = "cid-3", map[string][]Extent{"cid-2": {}}
		}
		o.Seen = NewSeen()
		res, _ := passDisks(t, r, []SourceDisk{d}, o)
		same(t, src, dst, size)
		if !res.ReportWrong || res.Memo != nil {
			t.Errorf("twice %v: the record left out a write in block %d, a check block, and counts as right: %+v", twice, check, res.Disks)
		}
	}
}

// Reach: how far a stopped pass got on each disk, for a record on the
// source's side (a Hyper-V reference point kept for going on).
func TestUnfinishedReach(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	_, _, r, open := goOnWorld(t)
	d := open()
	d.cutAt = size / bs / 4
	u := brokenPass(t, r, d, SendOptions{BlockSize: bs, Workers: 1})
	re := u.Reach()
	if len(re) != 1 || re[0].Kept != u.Bytes() || re[0].UpTo < re[0].Kept || re[0].UpTo > size || re[0].UpTo%bs != 0 {
		t.Fatalf("reach %+v, kept %d", re, u.Bytes())
	}
	if (*Unfinished)(nil).Reach() != nil {
		t.Fatal("nothing kept, something reached")
	}
}

func poke(t *testing.T, path string, off int64) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("written while paused"), off); err != nil {
		t.Fatal(err)
	}
}

// muteDisk is a disk of the new VM that is not read to its end: from the block
// at from on, the new VM never says what it holds.
type muteDisk struct {
	TargetDisk
	from  int64
	until chan struct{}
}

func (d *muteDisk) ReadAt(p []byte, off int64) (int, error) {
	if off >= d.from {
		<-d.until
		return 0, errors.New("the copy is over")
	}
	return d.TargetDisk.ReadAt(p, off)
}

// How far a copy got decides whether the machine is given up when its copies
// are ended again and again (manager/spacefloor.go), so it is what the new VM
// is known to hold: a block counts when the new VM has said what it has there
// (it is the same, or it is sent now), not when it was read from the source.
func TestABlockCountsWhenTheNewVMHasAnswered(t *testing.T) {
	const bs, answered = 64 << 10, 256
	_, _, r, open := goOnWorld(t)
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	r.Disks[0] = &muteDisk{r.Disks[0], answered * bs, over}
	d := open()
	// Its workers read on, a block each, and wait for the answer. There it ends.
	d.cutAt, d.cut = answered+4, func() { snd.Close(); close(over) }
	served := make(chan struct{})
	go func() {
		defer close(served)
		defer rcv.Close()
		r.Serve(rcv)
	}()
	var last Progress
	_, err = Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, []SourceDisk{d},
		SendOptions{BlockSize: bs, Workers: 8, Progress: func(p Progress) { last = p }})
	snd.Close()
	<-served
	if err == nil {
		t.Fatal("the cut copy ended well")
	}
	if read := atomic.LoadInt64(&d.reads); read < answered+4 || last.TotalDone > answered*bs || last.TotalDone < answered*bs/2 {
		t.Fatalf("%d blocks were read and the new VM answered for %d of them: %d count", read, answered, last.TotalDone/bs)
	}
}
