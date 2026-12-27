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

	"hcimig/internal/inventory"
)

// trackDisk is a source whose platform records what is written
// (ChangeTracker): it answers with what the test says was written.
type trackDisk struct {
	*FileDisk
	token   string
	written map[string][]Extent // since token -> areas
	fail    bool
	asked   []string
	_       [0]atomic.Int64 // align32
	reads   int64
	bytes   int64
	mu      sync.Mutex
	offs    []int64
}

func (d *trackDisk) ChangeToken() string { return d.token }
func (d *trackDisk) ChangedSince(token string) ([]Extent, error) {
	d.asked = append(d.asked, token)
	if d.fail {
		return nil, errors.New("tracking was reset")
	}
	ext, ok := d.written[token]
	if !ok {
		return nil, errors.New("unknown change id")
	}
	return ext, nil
}
func (d *trackDisk) ReadAt(p []byte, off int64) (int, error) {
	atomic.AddInt64(&d.reads, 1)
	atomic.AddInt64(&d.bytes, int64(len(p)))
	d.mu.Lock()
	d.offs = append(d.offs, off)
	d.mu.Unlock()
	return d.FileDisk.ReadAt(p, off)
}

// A later pass of a source that keeps running reads only what was written
// since the pass before, whatever the size of the disk: the platform says
// where (VMware changed-block tracking). That is what keeps a cutover
// short. The answer is taken only when the destination still holds the last
// pass (its seal), and it is tested: check blocks outside the reported
// areas are compared, and one difference there means everything is compared.
func TestOnlyWrittenAreasAreReadAgain(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 64 << 20 // 1024 blocks
	const blocks = size / bs
	src := mkImage(t, dir, "s.img", size, 11)
	dstPath := filepath.Join(dir, "t.img")
	open := func(token string, written map[string][]Extent) *trackDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return &trackDisk{FileDisk: fd, token: token, written: written}
	}
	td, err := OpenImageTarget(dstPath, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	poke := func(off int64, b byte) {
		f, err := os.OpenFile(src, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte{b, b ^ 0x5a, 1, 2, 3}, off); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		return "adapted", nil
	}}
	o := SendOptions{BlockSize: bs, Workers: 4}

	// 1. First copy: everything is read; the memo carries the change token.
	d := open("c1", nil)
	res, _ := passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dstPath, size)
	if d.reads != blocks || len(d.asked) != 0 {
		t.Fatalf("first pass: %d reads (want %d), asked %v", d.reads, blocks, d.asked)
	}
	memo := res.Memo
	if memo == nil || len(memo.Changes) != 1 || memo.Changes[0] != "c1" {
		t.Fatalf("first pass left no change token in its memo: %+v", memo)
	}

	// 2. Three places written (two of them in neighbouring blocks, one area
	// reported twice and out of order): only those places and the check
	// blocks are read, and the destination ends up identical.
	poke(100*bs+17, 0xa1)
	poke(101*bs+5, 0xa2)
	poke(700*bs+bs-3, 0xa3) // crosses into block 701
	d = open("c2", map[string][]Extent{"c1": {
		{Offset: 700*bs + bs - 3, Length: 5},
		{Offset: 100*bs + 17, Length: 5},
		{Offset: 101 * bs, Length: 4096},
		{Offset: 100 * bs, Length: 512},
	}})
	o.Last = memo
	var progMu sync.Mutex
	var prog []Progress
	o.Progress = func(p Progress) { progMu.Lock(); prog = append(prog, p); progMu.Unlock() }
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	o.Progress = nil
	same(t, src, dstPath, size)
	st := res.Disks[0]
	// Progress counts what this pass compares, not the whole disk: it ends
	// at 100 % of what is read, and never passes it on the way.
	if len(prog) == 0 {
		t.Fatal("no progress reported")
	}
	last := prog[len(prog)-1]
	if want := d.bytes; last.TotalSize != want || last.TotalDone != want {
		t.Fatalf("closing progress %d of %d, want %d of %d (the bytes read, not the disk size)", last.TotalDone, last.TotalSize, want, want)
	}
	for _, p := range prog {
		if p.TotalSize >= size || p.TotalDone > p.TotalSize {
			t.Fatalf("progress %d of %d in a pass that reads %d blocks of a %d-byte disk", p.TotalDone, p.TotalSize, d.reads, int64(size))
		}
	}
	if len(d.asked) != 1 || d.asked[0] != "c1" {
		t.Fatalf("the platform was asked %v, want once since c1", d.asked)
	}
	if st.Written != 4 || st.SentBlocks != 4 {
		t.Fatalf("written areas: %d blocks reported, %d sent; want 4 and 4 (%+v)", st.Written, st.SentBlocks, st)
	}
	read := d.reads - 4 // the written places, and later their blocks whole, to test the report
	if max := int64(unchangedCheck + 4); read > max || read < unchangedCheck {
		t.Fatalf("delta pass read %d blocks, want the %d check blocks and the 4 written ones", read, unchangedCheck)
	}
	if st.NotRead != blocks-read {
		t.Fatalf("not read: %d, want %d", st.NotRead, blocks-read)
	}
	if res.SourceUnchanged {
		t.Fatal("a pass that sent blocks must not be called unchanged")
	}
	if res.Memo == nil || res.Memo.Changes[0] != "c2" || res.Memo.Seal == memo.Seal {
		t.Fatalf("the delta pass must leave a new memo: %+v", res.Memo)
	}
	stale := memo
	memo = res.Memo

	// 3. Nothing written at all: only the check blocks are read.
	d = open("c3", map[string][]Extent{"c2": nil})
	o.Last = memo
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	if st := res.Disks[0]; d.reads != unchangedCheck || st.SentBlocks != 0 || st.NotRead != blocks-unchangedCheck {
		t.Fatalf("nothing written: %d reads, stats %+v", d.reads, st)
	}
	memo = res.Memo

	// 4. A memo the destination no longer holds (its seal is older): the
	// platform's answer is not used, everything is compared.
	poke(300*bs, 0xb1)
	d = open("c4", map[string][]Extent{"c1": nil, "c3": {{Offset: 300 * bs, Length: 5}}})
	o.Last = stale
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dstPath, size)
	if d.reads != blocks || len(d.asked) != 0 {
		t.Fatalf("stale memo: %d reads (want all %d), asked %v", d.reads, blocks, d.asked)
	}
	memo = res.Memo

	// 5. The platform cannot answer: everything is compared, nothing lost.
	poke(301*bs, 0xb2)
	d = open("c5", nil)
	d.fail = true
	o.Last = memo
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dstPath, size)
	if d.reads != blocks || res.Disks[0].SentBlocks != 1 {
		t.Fatalf("no answer: %d reads (want all %d), %d sent (want 1)", d.reads, blocks, res.Disks[0].SentBlocks)
	}
	memo = res.Memo

	// 6. The platform's answer is wrong: a block it does not report was
	// written. Block 0 is always a check block, so this one is caught, and
	// then every block is compared: the other unreported write arrives too.
	poke(9, 0xc1)
	poke(555*bs+9, 0xc2)
	poke(40*bs, 0xc3)
	d = open("c6", map[string][]Extent{"c5": {{Offset: 40 * bs, Length: 5}}})
	o.Last = memo
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dstPath, size)
	if st := res.Disks[0]; st.SentBlocks != 3 || st.NotRead != 0 || st.Written != 0 {
		t.Fatalf("wrong answer: stats %+v, want 3 sent and nothing skipped", st)
	}
	// Such a pass says so and leaves no memo: whoever runs the passes does
	// not believe this source again.
	if !res.ReportWrong || res.Memo != nil {
		t.Fatalf("a pass that caught a wrong report: ReportWrong=%v memo=%+v", res.ReportWrong, res.Memo)
	}
	// (This test goes on with a fresh full pass, as after such a finding.)
	d = open("c6b", nil)
	o.Last = nil
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	if res.ReportWrong || res.Memo == nil {
		t.Fatalf("a plain full pass: ReportWrong=%v memo=%+v", res.ReportWrong, res.Memo)
	}
	memo = res.Memo

	// 7. The final pass (cutover) works the same way and adapts the guest.
	poke(900*bs, 0xd1)
	d = open("c7", map[string][]Extent{"c6b": {{Offset: 900 * bs, Length: 5}}})
	o.Last, o.Final = memo, true
	res, fin := passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dstPath, size)
	if !fin || !res.FinalizeOK || res.Disks[0].SentBlocks != 1 || d.reads > unchangedCheck+2 {
		t.Fatalf("final delta pass: finalized=%v ok=%v sent=%d reads=%d", fin, res.FinalizeOK, res.Disks[0].SentBlocks, d.reads)
	}
	if res.Memo != nil {
		t.Fatal("a final pass leaves no memo: the guest was adapted, the destination is no longer a copy")
	}
}

// Two disks: one whose content cannot have changed (same state token) and
// one that was written to. The first is only checked, the second read where
// it was written.
func TestWrittenAreasPerDisk(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 32 << 20
	const blocks = size / bs
	srcA, srcB := mkImage(t, dir, "a.img", size, 1), mkImage(t, dir, "b.img", size+bs, 2)
	open := func(path, token, state string, w map[string][]Extent) SourceDisk {
		fd, err := OpenImage(path, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		td := &trackDisk{FileDisk: fd, token: token, written: w}
		if state != "" {
			return &struct {
				*trackDisk
				stateOnly
			}{td, stateOnly(state)}
		}
		return td
	}
	ta, err := OpenImageTarget(filepath.Join(dir, "ta.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	tb, err := OpenImageTarget(filepath.Join(dir, "tb.img"), size+bs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ta.Close(); tb.Close() })
	r := &Receiver{Disks: []TargetDisk{ta, tb}}
	o := SendOptions{BlockSize: bs, Workers: 4}
	res, _ := passDisks(t, r, []SourceDisk{open(srcA, "a1", "frozen", nil), open(srcB, "b1", "", nil)}, o)
	f, _ := os.OpenFile(srcB, os.O_RDWR, 0)
	f.WriteAt([]byte("changed"), 77*bs+1)
	f.Close()
	o.Last = res.Memo
	res, _ = passDisks(t, r, []SourceDisk{open(srcA, "a2", "frozen", map[string][]Extent{"a1": {{Offset: 0, Length: size}}}),
		open(srcB, "b2", "", map[string][]Extent{"b1": {{Offset: 77 * bs, Length: 100}}})}, o)
	same(t, srcA, filepath.Join(dir, "ta.img"), size)
	same(t, srcB, filepath.Join(dir, "tb.img"), size+bs)
	if a, b := res.Disks[0], res.Disks[1]; a.NotRead != blocks-unchangedCheck || a.Written != 0 || b.Written != 1 || b.SentBlocks != 1 || b.NotRead == 0 {
		t.Fatalf("per disk: unchanged disk %+v, written disk %+v", a, b)
	}
}

type stateOnly string

func (s stateOnly) StateToken() string { return string(s) }

// strictDisk is read over a network: a failed read is not a bad sector.
type strictDisk struct{ *badDisk }

func (strictDisk) ReadErrorsFatal() bool { return true }

// A source that is read over a network (a hypervisor) and fails to deliver
// a block stops the pass. It used to be treated like a damaged sector of a
// local disk: 4 KiB pieces retried one by one and, when they failed too,
// zeros written to the destination in place of the data.
func TestFailedNetworkReadStopsThePass(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 4 << 20
	src := mkImage(t, dir, "s.img", size, 3)
	fd, err := OpenImage(src, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	defer td.Close()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	r := &Receiver{Disks: []TargetDisk{td}}
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
	res, err := Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"},
		[]SourceDisk{strictDisk{&badDisk{FileDisk: fd, badAt: 20*bs + 100}}}, SendOptions{BlockSize: bs, Workers: 2})
	snd.Close()
	<-done
	if err == nil {
		t.Fatalf("the pass ended well although a block could not be read: %+v", res.Disks)
	}
	if !strings.Contains(err.Error(), "the source could not be read at 1.") || !strings.Contains(err.Error(), "nothing was replaced by zeros") {
		t.Fatalf("error does not say what happened: %v", err)
	}
	// The error says where, for the caller that counts failures at one
	// place (three in a row end the pass with the source named).
	var sre *SourceReadError
	if !errors.As(err, &sre) || sre.Offset != 20*bs {
		t.Fatalf("the error does not carry the place: %v (%+v)", err, sre)
	}
}

// H4, the lab 2026-12-11: after a copy that copied nothing the next one
// compared the whole of every disk and no line said why. Every copy that
// compares in full now says why, once, before it reads.
func TestCompareAllSaysWhy(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 4 << 20
	src := mkImage(t, dir, "s.img", size, 5)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "adapted", nil }}
	open := func(token string, written map[string][]Extent) SourceDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		if token == "-" {
			return fd // no record of writes at all
		}
		return &trackDisk{FileDisk: fd, token: token, written: written}
	}
	run := func(d SourceDisk, o SendOptions) (string, *SendResult) {
		var mu sync.Mutex
		var lines []string
		o.BlockSize, o.Workers = bs, 2
		o.Logf = func(f string, a ...interface{}) { mu.Lock(); lines = append(lines, fmt.Sprintf(f, a...)); mu.Unlock() }
		res, _ := passDisks(t, r, []SourceDisk{d}, o)
		return strings.Join(lines, "\n"), res
	}
	l, res := run(open("c1", nil), SendOptions{})
	if !strings.Contains(l, "comparing every disk in full: no earlier good copy onto this new VM is on record") {
		t.Fatalf("first copy:\n%s", l)
	}
	memo := res.Memo
	// Narrowed by the record: no such line.
	l, res = run(open("c2", map[string][]Extent{"c1": {{Offset: 0, Length: 512}}}), SendOptions{Last: memo})
	if strings.Contains(l, "in full") {
		t.Fatalf("a narrowed copy says it compares in full:\n%s", l)
	}
	memo = res.Memo
	// A verify.
	if l, res = run(open("c3", map[string][]Extent{"c2": nil}), SendOptions{Last: memo, Rehash: true}); !strings.Contains(l, "comparing every disk in full: the new VM's disks are read again") {
		t.Fatalf("verify:\n%s", l)
	}
	memo = res.Memo
	// The last copy left no point to ask from.
	m2 := *memo
	m2.Changes = []string{""}
	if l, res = run(open("c4", nil), SendOptions{Last: &m2}); !strings.Contains(l, "the last copy left no point") {
		t.Fatalf("no point:\n%s", l)
	}
	// A source without a record of writes.
	if l, res = run(open("-", nil), SendOptions{Last: res.Memo}); !strings.Contains(l, "without a record of what was written") {
		t.Fatalf("untracked:\n%s", l)
	}
	// Another seal: something wrote to the new VM since the last good copy.
	m3 := *res.Memo
	m3.Seal = "other"
	if l, _ = run(open("c5", nil), SendOptions{Last: &m3}); !strings.Contains(l, "not sealed as the last good copy left them") {
		t.Fatalf("seal:\n%s", l)
	}
}
