package track

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// Sample lines of trace_pipe. The formats come from the TP_printk of
// include/trace/events/block.h at each version (3.10, 4.18 and 5.15 share
// them for these two events; current mainline adds the I/O priority to the
// request events); the lines marked "real" were printed by a 6.8 kernel
// (Ubuntu 6.8.0-117, a virtio disk whose partition vdb1 was written: the
// events name the whole disk 253,16 with sectors counted from its start).
// Task names may contain spaces and a dash and digits.
var sampleLines = []struct {
	kernel, line string
	want         event
}{
	{"3.10", "     jbd2/sda1-8-412   [001] ....  1234.567890: block_bio_queue: 8,0 WS 4196352 + 8 [jbd2/sda1-8]",
		event{kindBioQueue, 8, 0, "WS", 4196352, 8}},
	{"3.10", "          <idle>-0     [000] ..s.  1234.568012: block_rq_complete: 8,0 WS () 4196352 + 8 [0]",
		event{kindRqComplete, 8, 0, "WS", 4196352, 8}},
	{"3.10 SCSI pass-through", "          <idle>-0     [000] ..s.  1234.9: block_rq_complete: 8,0 N (12 00 00 00 24 00) 0 + 0 [0]",
		event{kindRqComplete, 8, 0, "N", 0, 0}},
	{"3.10 discard", "   fstrim-999   [003] ....  55.1: block_bio_queue: 8,16 W 2048 + 4194304 [fstrim]",
		event{kindBioQueue, 8, 16, "W", 2048, 4194304}},
	{"4.18", "     kworker/0:1H-310   [000] d.s.    33.100100: block_rq_complete: 252,0 W () 2048 + 16 [0]",
		event{kindRqComplete, 252, 0, "W", 2048, 16}},
	{"4.18 flush", "   kworker/1:1H-311   [001] ....    33.2: block_rq_complete: 252,0 FF () 18446744073709551615 + 0 [0]",
		event{kindRqComplete, 252, 0, "FF", 18446744073709551615, 0}},
	{"5.15", "   Web Content-4321  [002] .....   123.400001: block_bio_queue: 259,0 WFS 9437184 + 8 [Web Content]",
		event{kindBioQueue, 259, 0, "WFS", 9437184, 8}},
	{"5.15 write-zeroes", "   mkfs.ext4-77  [000] .....   12.0: block_bio_queue: 252,16 N 0 + 65528 [mkfs.ext4]",
		event{kindBioQueue, 252, 16, "N", 0, 65528}},
	{"5.15 discard", "          <idle>-0       [001] d.h1.   99.1: block_rq_complete: 8,0 D () 8192 + 2048 [0]",
		event{kindRqComplete, 8, 0, "D", 8192, 2048}},
	{"6.8 (real)", "     jbd2/vdb1-8-823     [003] ..... 81289.612150: block_bio_queue: 253,16 WSM 38048808 + 8 [jbd2/vdb1-8]",
		event{kindBioQueue, 253, 16, "WSM", 38048808, 8}},
	{"6.8 (real)", "          <idle>-0       [000] ..s1. 81289.612013: block_rq_complete: 253,16 WS () 41333968 + 16 [0]",
		event{kindRqComplete, 253, 16, "WS", 41333968, 16}},
	{"6.8 (real) end of a flush sequence", "              sh-262653  [000] d.s1. 81289.611902: block_rq_complete: 253,16 WSM () 38048800 + 0 [0]",
		event{kindRqComplete, 253, 16, "WSM", 38048800, 0}},
	{"6.8 (real) flush", "              sh-262653  [000] ..s.. 81289.611901: block_rq_complete: 253,16 FF () 18446744073709551615 + 0 [0]",
		event{kindRqComplete, 253, 16, "FF", 18446744073709551615, 0}},
	{"mainline with I/O priority", "          <idle>-0       [002] ..s1. 9.13: block_rq_complete: 259,0 WS () 1050624 + 8 none,0,0 [0]",
		event{kindRqComplete, 259, 0, "WS", 1050624, 8}},
	{"5.10 (real) a RAID 0 hands on", "     python3-412     [001] .....    88.412001: block_bio_remap: 254,0 WS 416 + 8 <- (9,0) 800",
		event{kindRemap, 254, 0, "WS", 416, 8}},
	{"mainline read", "   cat-55  [000] ..... 9.2: block_rq_complete: 259,0 RA () 64 + 248 be,4,0 [0]",
		event{kindRqComplete, 259, 0, "RA", 64, 248}},
}

// Every kernel's form of the events is read the same way: device,
// rwbs, start sector and number of sectors, whatever lies between them.
func TestParseLinesOfSeveralKernels(t *testing.T) {
	for _, c := range sampleLines {
		ev, known, ok := parseEvent(c.line)
		if !known || !ok {
			t.Errorf("%s: not read (known=%v ok=%v): %s", c.kernel, known, ok, c.line)
			continue
		}
		if ev != c.want {
			t.Errorf("%s: %+v, want %+v", c.kernel, ev, c.want)
		}
	}
	// Other lines are not ours.
	for _, l := range []string{
		"  bash-1 [000] ..... 1.0: tracing_mark_write: hello",
		"  bash-1 [000] ..... 1.0: block_bio_backmerge: 8,0 W 2048 + 8 [bash]",
		"",
	} {
		if _, known, _ := parseEvent(l); known {
			t.Errorf("taken for one of ours: %q", l)
		}
	}
	// Ours, but in a form that cannot be read: the caller counts it lost.
	for _, l := range []string{
		"  x-1 [000] ..... 1.0: block_bio_queue: 8,0 W 2048 8 [x]",
		"  x-1 [000] ..... 1.0: block_bio_queue: 8:0 W 2048 + 8 [x]",
		"  x-1 [000] ..... 1.0: block_rq_complete: 8,0 w () 2048 + 8 [0]",
	} {
		if _, known, ok := parseEvent(l); !known || ok {
			t.Errorf("unreadable line not flagged (known=%v ok=%v): %q", known, ok, l)
		}
	}
	if n, ok := lostEvents("CPU:3 [LOST 120 EVENTS]"); !ok || n != 120 {
		t.Errorf("LOST line: %d %v", n, ok)
	}
	if n, ok := lostEvents("CPU:3 [LOST EVENTS]"); !ok || n != 1 {
		t.Errorf("LOST line without a count: %d %v", n, ok)
	}
	for rwbs, read := range map[string]bool{"R": true, "RA": true, "RS": true, "RM": true, "W": false, "WS": false, "FWS": false, "D": false, "N": false, "FF": false, "WFS": false} {
		if isRead(rwbs) != read {
			t.Errorf("isRead(%q) = %v", rwbs, !read)
		}
	}
}

// The per-CPU statistics are read as the kernel prints them; anything
// overwritten or dropped counts as lost.
func TestParseCPUStats(t *testing.T) {
	st, err := parseCPUStats("entries: 3\noverrun: 2\ncommit overrun: 1\nbytes: 400\noldest event ts:  80.5\nnow ts: 81.0\ndropped events: 4\nread events: 77\n")
	if err != nil || st.entries != 3 || st.lost != 7 || !st.haveRead || st.read != 77 {
		t.Fatalf("%+v %v", st, err)
	}
	st, err = parseCPUStats("entries: 0\noverrun: 0\ncommit overrun: 0\nbytes: 0\n")
	if err != nil || st.haveRead {
		t.Fatalf("old kernel's stats: %+v %v", st, err)
	}
	if _, err := parseCPUStats("overrun: 0\n"); err == nil {
		t.Fatal("stats without entries accepted")
	}
}

// Written byte ranges become 4 KiB areas: partial areas are widened,
// adjacent ones joined, the last cut at the end of the disk, pages of the
// sparse map crossed.
func TestBitmapAreas(t *testing.T) {
	b := newBitmap(0)
	b.mark(512, 512)                        // inside area 0
	b.mark(Granularity, 1)                  // area 1, joins area 0
	b.mark(10*Granularity-512, 1024)        // areas 9 and 10
	b.mark(pageBits*Granularity-4096, 8192) // across a page boundary
	b.mark(5000*Granularity, 200*Granularity)
	b.mark(0, 0) // nothing
	size := int64(5100) * Granularity
	got := b.extents(size)
	want := []transfer.Extent{
		ext(0, 2*Granularity),
		ext(9*Granularity, 2*Granularity),
		ext((pageBits-1)*Granularity, 2*Granularity),
		ext(5000*Granularity, 100*Granularity), // cut at the end of the disk
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	// A disk whose size is not a multiple of an area.
	c := newBitmap(0)
	c.mark(1<<20, 1<<20)
	if e := c.extents(1<<20 + 512); !reflect.DeepEqual(e, []transfer.Extent{ext(1<<20, 512)}) {
		t.Fatalf("odd size: %v", e)
	}
	u := newBitmap(0)
	u.or(b)
	u.or(c)
	if len(u.extents(1<<40)) != 5 {
		t.Fatalf("union: %v", u.extents(1<<40))
	}
}

// ---------------------------------------------------------------------------
// A stand-in for the kernel

type fakeKernel struct {
	pr *io.PipeReader
	pw *io.PipeWriter

	mu      sync.Mutex
	stats   []cpuStat
	markErr error
	swallow bool              // markers never reach the pipe
	before  func(msg string)  // runs before a marker is written
	extra   map[string]string // marker message -> lines written in the same chunk after it
	marks   []string
	closed  bool
	room    func() int // what grow gives; nil: there is no room
	grown   int        // how often it was asked
	above   []devNum   // whose remaps it shows
	noRemap error
	looks   [][]bool // the CPUs that each look at the buffers named
	onLook  func()   // runs before one
	isOld   bool     // a kernel without instances (perf_linux.go)
}

func newFake() *fakeKernel {
	pr, pw := io.Pipe()
	return &fakeKernel{pr: pr, pw: pw, stats: make([]cpuStat, 2)}
}

func (k *fakeKernel) pipe() io.Reader { return k.pr }

func (k *fakeKernel) old() bool { return k.isOld }

// emit writes lines into the pipe as one chunk (the reader gets them in one
// read, as long as they fit its buffer).
func (k *fakeKernel) emit(lines ...string) {
	k.pw.Write([]byte(strings.Join(lines, "\n") + "\n"))
}

func (k *fakeKernel) mark(msgs ...string) error {
	for _, m := range msgs {
		if err := k.markOne(m); err != nil {
			return err
		}
	}
	return nil
}

func (k *fakeKernel) markOne(msg string) error {
	k.mu.Lock()
	err, before, after := k.markErr, k.before, k.extra[msg]
	k.marks = append(k.marks, msg)
	k.mu.Unlock()
	if err != nil {
		return err
	}
	if before != nil {
		before(msg)
	}
	k.mu.Lock()
	swallow := k.swallow
	k.mu.Unlock()
	if swallow {
		return nil
	}
	done := make(chan struct{})
	go func() {
		chunk := "  hcimig-9 [000] ..... 1.0: tracing_mark_write: " + msg + "\n"
		if after != "" {
			chunk += after + "\n"
		}
		k.pw.Write([]byte(chunk))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
	return nil
}

func (k *fakeKernel) cpuStats(only []bool) ([]cpuStat, error) {
	k.mu.Lock()
	k.looks = append(k.looks, only)
	on := k.onLook
	k.mu.Unlock()
	if on != nil {
		on()
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	st := append([]cpuStat(nil), k.stats...)
	for c := range st {
		if only != nil && !only[c] {
			st[c] = cpuStat{}
		}
	}
	return st, nil
}

func (k *fakeKernel) grow() (kb int, tried bool) {
	k.mu.Lock()
	k.grown++
	k.mu.Unlock()
	if k.room == nil {
		return 0, false
	}
	return k.room(), true
}

func (k *fakeKernel) remaps(from []devNum) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.noRemap == nil {
		k.above = append([]devNum(nil), from...)
	}
	return k.noRemap
}

func (k *fakeKernel) close() error {
	k.mu.Lock()
	k.closed = true
	k.mu.Unlock()
	k.pw.Close()
	return nil
}

func (k *fakeKernel) describe() string { return "fake" }

// fakeSys lays out /sys/block for one disk "sda" (8:0, 1 GiB) with one
// partition sda1 (8:1) starting at sector 2048.
type fakeSys struct {
	t    *testing.T
	dir  string
	w, d uint64 // sectors written and discarded, as the kernel counts them
}

func newFakeSys(t *testing.T) *fakeSys {
	s := &fakeSys{t: t, dir: t.TempDir()}
	s.file("sda/dev", "8:0")
	s.file("sda/size", "2097152")
	s.file("sda/queue/iostats", "1")
	s.file("sda/inflight", "       0        0")
	s.file("sda/holders/.keep", "")
	s.file("sda/sda1/partition", "1")
	s.file("sda/sda1/dev", "8:1")
	s.file("sda/sda1/start", "2048")
	s.counters(0, 0)
	return s
}

func (s *fakeSys) file(rel, v string) {
	p := filepath.Join(s.dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		s.t.Fatal(err)
	}
	// In one step, as the kernel's files change: a reader never sees a
	// file half written.
	if err := os.WriteFile(p+".new", []byte(v+"\n"), 0o644); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Rename(p+".new", p); err != nil {
		s.t.Fatal(err)
	}
}

// counters sets the kernel's sector counters of sda.
func (s *fakeSys) counters(written, discarded uint64) {
	s.w, s.d = written, discarded
	s.file("sda/stat", fmt.Sprintf("100 0 800 10 50 0 %d 20 0 30 30 5 0 %d 1 0 0", written, discarded))
}

func startFake(t *testing.T) (*Tracker, *fakeKernel, *fakeSys) {
	t.Helper()
	k := newFake()
	sys := newFakeSys(t)
	var logs []string
	var lmu sync.Mutex
	cfg := Config{SysBlock: sys.dir, DrainTimeout: 2 * time.Second, Settle: time.Millisecond,
		Logf: func(f string, a ...interface{}) { lmu.Lock(); logs = append(logs, fmt.Sprintf(f, a...)); lmu.Unlock() }}
	tr := newTracker(cfg.withDefaults(), k, "boot-1")
	t.Cleanup(func() {
		tr.Close()
		if t.Failed() {
			lmu.Lock()
			t.Log(strings.Join(logs, "\n"))
			lmu.Unlock()
		}
	})
	if err := tr.ping(time.Second); err != nil {
		t.Fatal(err)
	}
	if err := tr.Add("sda"); err != nil {
		t.Fatal(err)
	}
	return tr, k, sys
}

func bio(dev, rwbs string, sector, n uint64) string {
	return fmt.Sprintf("  writer-77 [001] ..... 5.0: block_bio_queue: %s %s %d + %d [writer]", dev, rwbs, sector, n)
}

// remap: the md set 9:0 hands a bio on.
func remap(dev, rwbs string, sector, n, from uint64) string {
	return fmt.Sprintf("  writer-77 [001] ..... 5.0: block_bio_remap: %s %s %d + %d <- (9,0) %d", dev, rwbs, sector, n, from)
}

func rq(dev, rwbs string, sector, n uint64) string {
	return fmt.Sprintf("  <idle>-0 [001] ..s1. 5.1: block_rq_complete: %s %s () %d + %d [0]", dev, rwbs, sector, n)
}

func mustCut(t *testing.T, tr *Tracker) string {
	t.Helper()
	tok, err := tr.Cut("sda")
	if err != nil || tok == "" {
		t.Fatalf("cut: %q %v", tok, err)
	}
	return tok
}

func ext(off, n int64) transfer.Extent { return transfer.Extent{Offset: off, Length: n} }

// The heart of it: the writes between two cuts are what Since answers with
// the first cut's token: writes of the whole disk and of a partition (at
// the partition's place on the disk), not reads, not other disks. A
// generation with no writes answers "nothing". Asking with the latest
// cut's token answers "nothing" too.
func TestWrittenBetweenCuts(t *testing.T) {
	tr, k, sys := startFake(t)
	t1 := mustCut(t, tr)
	k.emit(
		bio("8,0", "WS", 0, 8),       // 4 KiB at 0
		rq("8,0", "WS", 0, 8),        // the same, completed
		bio("8,0", "R", 4096, 2048),  // a read: nothing
		bio("8,0", "RA", 8192, 2048), // read-ahead: nothing
		bio("8,16", "W", 0, 999999),  // another disk: nothing
		bio("8,1", "W", 128, 8),      // the partition: disk sector 2048+128
		bio("8,0", "D", 1<<20, 4096), // discard of 2 MiB at 512 MiB
		bio("8,0", "N", 1<<19, 128),  // write-zeroes, 64 KiB at 256 MiB
		bio("8,0", "FF", 0, 0),       // a flush: nothing
	)
	// What the reader gets to only during the cut counts after it as well.
	if err := tr.ping(time.Second); err != nil {
		t.Fatal(err)
	}
	sys.counters(8+8+4096+128, 0)
	t2 := mustCut(t, tr)
	got, err := tr.Since("sda", t1)
	if err != nil {
		t.Fatal(err)
	}
	want := []transfer.Extent{
		ext(0, Granularity),
		ext((2048+128)*512/Granularity*Granularity, Granularity),
		ext(1<<28, 64<<10),
		ext(1<<29, 2<<20),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("written between the cuts:\n got %v\nwant %v", got, want)
	}
	if e, err := tr.Since("sda", t2); err != nil || len(e) != 0 || e == nil {
		t.Fatalf("since the latest cut: %v %v", e, err)
	}
	t3 := mustCut(t, tr)
	if e, err := tr.Since("sda", t2); err != nil || len(e) != 0 {
		t.Fatalf("a generation without writes: %v %v", e, err)
	}
	// Two generations back: the union.
	if e, err := tr.Since("sda", t1); err != nil || !reflect.DeepEqual(e, want) {
		t.Fatalf("union of two generations: %v %v", e, err)
	}
	_ = t3
}

// A token is only accepted from this run of the tracker on this boot, for
// this disk, and while its generations are still kept.
func TestTokensFromElsewhereAreRefused(t *testing.T) {
	tr, _, _ := startFake(t)
	tok := mustCut(t, tr)
	other := strings.Replace(tok, "sess="+tr.sess, "sess=0123456789abcdef", 1)
	if _, err := tr.Since("sda", other); err == nil {
		t.Fatal("a token of another run was accepted")
	}
	if _, err := tr.Since("sda", strings.Replace(tok, "boot=boot-1", "boot=boot-0", 1)); err == nil {
		t.Fatal("a token of another boot was accepted")
	}
	if _, err := tr.Since("sda", strings.Replace(tok, "dev=8:0", "dev=8:16", 1)); err == nil {
		t.Fatal("a token of another disk was accepted")
	}
	if _, err := tr.Since("sda", strings.Replace(tok, "cut=1", "cut=9", 1)); err == nil {
		t.Fatal("a token of a cut that never happened was accepted")
	}
	if _, err := tr.Since("sda", "linux-writes v1|boot=x"); err == nil {
		t.Fatal("a foreign token was accepted")
	}
	// keepCuts generations after the token's cut are still enough...
	for i := 0; i < keepCuts; i++ {
		mustCut(t, tr)
	}
	if _, err := tr.Since("sda", tok); err != nil {
		t.Fatalf("a token whose generations are all kept: %v", err)
	}
	// ...one more, and the first of them is gone.
	mustCut(t, tr)
	if _, err := tr.Since("sda", tok); err == nil {
		t.Fatal("a token older than what is kept was accepted")
	}
}

// Lost events (a LOST line in the pipe, or the per-CPU counters of
// overwritten events) make the generations they fall in unknown; the
// generations after them are believed again.
func TestLostEventsMakeAGenerationUnknown(t *testing.T) {
	tr, k, sys := startFake(t)
	k.emit(rq("8,0", "FF", 0, 0)) // a request-based disk: nothing is carried
	t1 := mustCut(t, tr)
	k.emit(bio("8,0", "W", 0, 8), "CPU:1 [LOST 3 EVENTS]")
	sys.counters(8, 0)
	t2 := mustCut(t, tr)
	if _, err := tr.Since("sda", t1); err == nil || !strings.Contains(err.Error(), "lost") {
		t.Fatalf("lost events, still an answer: %v", err)
	}
	k.emit(bio("8,0", "W", 8, 8))
	sys.counters(16, 0)
	t3 := mustCut(t, tr)
	if e, err := tr.Since("sda", t2); err != nil || len(e) != 1 {
		t.Fatalf("the generation after the loss: %v %v", e, err)
	}
	// Now the kernel overwrites events without a LOST line reaching us.
	k.mu.Lock()
	k.stats[1].lost += 5
	k.mu.Unlock()
	mustCut(t, tr)
	if _, err := tr.Since("sda", t3); err == nil {
		t.Fatal("overwritten events, still an answer")
	}
	if _, err := tr.Since("sda", t1); err == nil {
		t.Fatal("an answer across a lost generation")
	}
	// A line of ours that cannot be read counts as lost.
	t5 := mustCut(t, tr)
	k.emit("  x-1 [000] ..... 1.0: block_bio_queue: 8,0 W ??? + 8 [x]")
	mustCut(t, tr)
	if _, err := tr.Since("sda", t5); err == nil {
		t.Fatal("an unreadable event, still an answer")
	}
}

// What a lost event wrote is missing in the trace's sum for good, while the
// kernel counts on. That gap is the loss, no kernel that hides writes. Until
// 2026-12-24 one burst of writes ended the tracking of the disk, and every
// later pass compared all of it.
func TestALossDoesNotEndTheRecord(t *testing.T) {
	tr, k, sys := startFake(t)
	t1 := mustCut(t, tr)
	k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8), "CPU:1 [LOST 300 EVENTS]")
	sys.counters(8+800, 0) // the lost ones wrote 800 sectors
	t2 := mustCut(t, tr)
	if _, err := tr.Since("sda", t1); err == nil || !strings.Contains(err.Error(), "lost") {
		t.Fatalf("lost events, still an answer: %v", err)
	}
	k.emit(bio("8,0", "W", 1024, 8), rq("8,0", "W", 1024, 8))
	sys.counters(8+800+8, 0)
	mustCut(t, tr)
	if e, err := tr.Since("sda", t2); err != nil || !reflect.DeepEqual(e, []transfer.Extent{ext(1024*512, Granularity)}) {
		t.Fatalf("after the loss: %v %v", e, err)
	}
	// A kernel that hides writes is still found out.
	sys.counters(8+800+8+4096, 0)
	if _, err := tr.Cut("sda"); err == nil {
		t.Fatal("cut accepted although the counters are ahead of the trace")
	}
}

// The events of what the kernel has counted already may still be in its
// buffers when the reader does not get to them in time. They come later.
func TestALateReaderDoesNotEndTheRecord(t *testing.T) {
	tr, k, sys := startFake(t)
	tr.cfg.DrainTimeout = 50 * time.Millisecond
	t1 := mustCut(t, tr)
	k.mu.Lock()
	k.stats[0].entries = 2
	k.mu.Unlock()
	sys.counters(8, 0)
	t2 := mustCut(t, tr)
	if _, err := tr.Since("sda", t1); err == nil {
		t.Fatal("the buffers were not read empty, still an answer")
	}
	k.mu.Lock()
	k.stats[0].entries = 0
	k.mu.Unlock()
	k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))
	mustCut(t, tr)
	if e, err := tr.Since("sda", t2); err != nil || len(e) != 1 {
		t.Fatalf("read a little later: %v %v", e, err)
	}
}

// On a machine whose CPUs are all busy the reader needs longer than the limit
// for what a burst left. As long as it gets on it is waited for: a record given
// up costs a compare of whole disks, and a final copy its end.
func TestASlowReaderIsWaitedFor(t *testing.T) {
	tr, k, sys := startFake(t)
	tr.cfg.DrainTimeout = 60 * time.Millisecond
	t1 := mustCut(t, tr)
	k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))
	k.mu.Lock()
	k.stats[1].haveRead, k.stats[1].entries = true, 9
	k.mu.Unlock()
	go func() { // one event in 20 ms: three times the limit
		for i := 0; i < 9; i++ {
			time.Sleep(20 * time.Millisecond)
			k.mu.Lock()
			k.stats[1].entries--
			k.stats[1].read++
			k.mu.Unlock()
		}
	}()
	sys.counters(8, 0)
	began := time.Now()
	mustCut(t, tr)
	if e, err := tr.Since("sda", t1); err != nil || len(e) != 1 {
		t.Fatalf("a reader that got on all the time was given up: %v %v", e, err)
	}
	if d := time.Since(began); d < 170*time.Millisecond {
		t.Fatalf("the cut did not wait for it: %s", d)
	}
}

// A disk without request events: a lost write may still have been on its way
// when the pass read its place, and nothing carries it over. The pass after
// that one is not told that nothing was written.
func TestALossOnABioBasedDiskReachesIntoTheNextGeneration(t *testing.T) {
	tr, k, sys := startFake(t)
	mustCut(t, tr)
	k.emit(bio("8,0", "W", 0, 8), "CPU:1 [LOST 3 EVENTS]")
	sys.counters(8+24, 0)
	soon := []string{mustCut(t, tr), mustCut(t, tr)}
	later(tr)
	after := mustCut(t, tr)
	for i, tok := range soon {
		if _, err := tr.Since("sda", tok); err == nil {
			t.Fatalf("%d cut(s) after the loss: an answer that may lack a write", i+1)
		}
	}
	mustCut(t, tr)
	if _, err := tr.Since("sda", after); err != nil {
		t.Fatalf("long after the loss: %v", err)
	}
}

// After a loss the kernel gets a larger buffer, once for each loss. Some
// kernels record nothing while they do that, and do not say so: what is written
// meanwhile is in no trusted generation, and no sign of a kernel that hides
// writes.
func TestMoreRoomAfterALoss(t *testing.T) {
	tr, k, sys := startFake(t)
	for f, v := range map[string]string{"dev": "8:16", "size": "2097152", "queue/iostats": "1", "inflight": "0 0",
		"stat": "0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0"} {
		sys.file("sdb/"+f, v)
	}
	if err := tr.Add("sdb"); err != nil {
		t.Fatal(err)
	}
	k.emit(rq("8,0", "FF", 0, 0), rq("8,16", "FF", 0, 0)) // both are request-based
	written := uint64(0)
	k.room = func() int {
		written += 64 // on both disks, and no event of it
		sys.counters(written, 0)
		sys.file("sdb/stat", fmt.Sprintf("0 0 0 0 0 0 %d 0 0 0 0 0 0 0 0 0 0", written))
		return 32768
	}
	lose := func() {
		k.mu.Lock()
		k.stats[1].lost += 5
		k.mu.Unlock()
	}
	grown := func(want int) {
		t.Helper()
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.grown != want {
			t.Fatalf("asked for more room %d time(s), want %d", k.grown, want)
		}
	}
	mustCut(t, tr)
	grown(0)
	lose()
	a1 := mustCut(t, tr)
	grown(1)
	b1, err := tr.Cut("sdb") // the same loss, in its generation too
	if err != nil {
		t.Fatal(err)
	}
	grown(1)
	a2 := mustCut(t, tr)
	b2, err := tr.Cut("sdb")
	if err != nil {
		t.Fatal(err)
	}
	for disk, tok := range map[string]string{"sda": a1, "sdb": b1} {
		if _, err := tr.Since(disk, tok); err != nil {
			t.Fatalf("%s: the generation after the loss: %v", disk, err)
		}
	}
	// This time only sda is cut after the loss, and sdb began a generation
	// with it: that one lacks what is written while the buffer is enlarged.
	k.mu.Lock()
	k.before = func(string) { k.mu.Lock(); k.stats[1].lost += 5; k.before = nil; k.mu.Unlock() }
	k.mu.Unlock()
	if _, err := tr.Cut("sdb"); err != nil { // lost during this cut: in both of its generations
		t.Fatal(err)
	}
	b3, err := tr.Cut("sdb")
	if err != nil {
		t.Fatal(err)
	}
	lose()
	mustCut(t, tr)
	if _, err := tr.Cut("sdb"); err != nil {
		t.Fatalf("what was written while the buffer was enlarged was held against the kernel: %v", err)
	}
	for disk, tok := range map[string]string{"sda": a2, "sdb": b3} {
		if _, err := tr.Since(disk, tok); err == nil {
			t.Fatalf("%s: an answer across a loss", disk)
		}
	}
	if _, err := tr.Since("sdb", b2); err == nil {
		t.Fatal("sdb: an answer across two losses")
	}
}

// If the kernel counts more sectors written than the trace saw, the trace
// misses writes here: the disk is not believed again, ever.
func TestKernelCountersAheadOfTheTrace(t *testing.T) {
	tr, k, sys := startFake(t)
	t1 := mustCut(t, tr)
	k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))
	sys.counters(8, 0)
	mustCut(t, tr)
	if _, err := tr.Since("sda", t1); err != nil {
		t.Fatalf("trace and counters agree: %v", err)
	}
	// A discard the trace did not see.
	sys.counters(8, 4096)
	if _, err := tr.Cut("sda"); err == nil {
		t.Fatal("cut accepted although the counters are ahead")
	}
	if _, err := tr.Since("sda", t1); err == nil {
		t.Fatal("an answer for a disk the trace misses writes of")
	}
	if tok, err := tr.Cut("sda"); err == nil || tok != "" {
		t.Fatal("still a token after the disk was given up")
	}
}

// The trace may see more than the counters (a request in flight when
// tracking began completes, a read that 3.10 prints as N); that is no alarm.
// The larger of the two sums counts: a write submitted before tracking began
// is only seen completing.
func TestTraceAheadOfCountersIsFine(t *testing.T) {
	tr, k, sys := startFake(t)
	t1 := mustCut(t, tr)
	k.emit(rq("8,0", "W", 4096, 256), bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))
	sys.counters(256+8, 0)
	mustCut(t, tr)
	if e, err := tr.Since("sda", t1); err != nil || len(e) != 2 {
		t.Fatalf("%v %v", e, err)
	}
}

// What the kernels show of a command that a program made itself: until 4.10 the
// command, since then its size alone.
func TestOwnCommand(t *testing.T) {
	const none = "18446744073709551615"
	for _, c := range []struct {
		line       string
		own, wrote bool
	}{
		{"8,0 W (2a 00 00 00 10 00 00 00 08 00) 0 + 0 [0]", true, true}, // 3.10, sg_dd
		{"8,0 N (00 ..) 0 + 0 [0]", true, false},                        // is it there?
		{"8,0 WS (42 00 00 00 00 00 00 00 18 00) " + none + " + 0 [0]", true, true},
		{"8,0 WS (5f 01 00 ..) " + none + " + 0 [0]", true, false},                                    // a cluster's reservation
		{"8,0 W (85 08 0e 00 d6 00 01 00 e0 00 4f 00 c2 00 b0 00) " + none + " + 1 [0]", true, false}, // smartctl -x
		{"8,0 W (85 0c 0e 00 00 00 08 00 00 00 00 00 00 40 35 00) " + none + " + 8 [0]", true, true},  // an ATA write
		{"8,0 N () " + none + " + 1 [0]", true, false},                                                // 5.14, smartctl
		{"8,0 N () " + none + " + 128 none,0,0 [0]", true, true},
		{"8,0 FF () " + none + " + 0 [0]", false, false},
		{"8,0 N () 0 + 65528 [0]", false, false}, // zeroes at a place
		{"8,0 WS () 4196352 + 8 [0]", false, false},
		{"8,0 WS 0 + 0 [0]", false, false},
	} {
		line := "        (sd-pam)-812     [000] d.s..  1.0: block_rq_complete: " + c.line
		ev, known, ok := parseEvent(line)
		if own, wrote := ownCommand(line, ev); !known || !ok || own != c.own || wrote != c.wrote {
			t.Errorf("%s: a program's own %v, wrote %v (%v %v)", c.line, own, wrote, known, ok)
		}
	}
}

// Such a command has no place and is in no counter of the kernel. What looks after
// disks reads that way all day, also from a disk that nobody else uses: that is no
// write that something handed on, nor does it make up for one the trace missed.
// One that can have written leaves unknown what was written until then.
func TestCommandsThatProgramsMakeThemselves(t *testing.T) {
	tr, k, sys := startFake(t)
	c := mustCut(t, tr)
	var l []string
	for i := 0; i < 9000; i++ {
		l = append(l, rq("8,0", "N", noPlace, 1))
	}
	k.emit(append(l, bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))...)
	sys.counters(8, 0)
	s := mustStep(t, tr, c)
	if want := []transfer.Extent{ext(0, Granularity)}; s.Unseen != "" || !reflect.DeepEqual(s.Written, want) || tr.OwnWrites("sda") {
		t.Fatalf("small ones: %+v, can have written: %v", s, tr.OwnWrites("sda"))
	}
	k.emit(rq("8,0", "N", noPlace, 128))
	for i := 0; i < 5000 && !tr.OwnWrites("sda"); i++ { // what is read during a cut counts for both sides of it
		time.Sleep(time.Millisecond)
	}
	c = mustCut(t, tr)
	if _, err := tr.Since("sda", s.Token); err == nil || !strings.Contains(err.Error(), "command of its own") || !tr.OwnWrites("sda") {
		t.Fatalf("64 KiB at once: %v", err)
	}
	mustCut(t, tr)
	if e, err := tr.Since("sda", c); err != nil || len(e) != 0 {
		t.Fatalf("after it: %v %v", e, err)
	}
	sys.counters(16, 0)
	if _, err := tr.Cut("sda"); err == nil {
		t.Fatal("commands that the kernel does not count make up for a write the trace missed")
	}
}

// A cut that cannot drain the buffers, or whose marker never comes back,
// leaves the generation it ends unknown; the next one is fine.
func TestCutThatDoesNotDrain(t *testing.T) {
	tr, k, _ := startFake(t)
	t1 := mustCut(t, tr)
	k.mu.Lock()
	k.stats[0].entries = 7 // never read empty, no "read events" on this kernel
	k.mu.Unlock()
	t2 := mustCut(t, tr)
	if _, err := tr.Since("sda", t1); err == nil || !strings.Contains(err.Error(), "not read empty") {
		t.Fatalf("undrained cut: %v", err)
	}
	k.mu.Lock()
	k.stats[0] = cpuStat{entries: 7, read: 100, haveRead: true}
	k.mu.Unlock()
	go func() {
		time.Sleep(50 * time.Millisecond)
		k.mu.Lock()
		k.stats[0] = cpuStat{entries: 3, read: 107, haveRead: true} // the 7 were read, 3 new ones came
		k.mu.Unlock()
	}()
	t3 := mustCut(t, tr)
	if _, err := tr.Since("sda", t2); err != nil {
		t.Fatalf("drained by the count of read events: %v", err)
	}
	k.mu.Lock()
	k.stats[0] = cpuStat{}
	k.swallow = true
	k.mu.Unlock()
	mustCut(t, tr)
	if _, err := tr.Since("sda", t3); err == nil || !strings.Contains(err.Error(), "marker") {
		t.Fatalf("marker lost: %v", err)
	}
}

// Writes whose events come during a cut belong to both generations, so
// that the pass, which reads after the cut, misses nothing either way;
// writes after the chunk with the marker belong to the next one only.
func TestWritesDuringACutGoToBoth(t *testing.T) {
	tr, k, sys := startFake(t)
	k.emit(rq("8,0", "FF", 0, 0)) // a request-based disk: nothing is carried
	t1 := mustCut(t, tr)
	k.mu.Lock()
	k.before = func(msg string) {
		if strings.HasPrefix(msg, tr.tag) {
			k.emit(bio("8,0", "W", 0, 8)) // during the drain, before the marker
		}
	}
	k.extra = map[string]string{}
	k.mu.Unlock()
	// The marker of the next cut is number 3 (ping took 1, the first cut 2);
	// in the same chunk after it, one more write.
	k.mu.Lock()
	k.extra[tr.markMsg(3)] = bio("8,0", "W", 8, 8)
	k.mu.Unlock()
	sys.counters(16, 0)
	t2 := mustCut(t, tr)
	k.mu.Lock()
	k.before = nil
	k.mu.Unlock()
	k.emit(bio("8,0", "W", 1024, 8)) // after the cut
	sys.counters(24, 0)
	mustCut(t, tr)
	a, err := tr.Since("sda", t1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := tr.Since("sda", t2)
	if err != nil {
		t.Fatal(err)
	}
	if want := []transfer.Extent{ext(0, 2*Granularity), ext(1024*512, Granularity)}; !reflect.DeepEqual(a, want) {
		t.Fatalf("from the first cut: %v, want %v", a, want)
	}
	if want := []transfer.Extent{ext(0, 2*Granularity), ext(1024*512, Granularity)}; !reflect.DeepEqual(b, want) {
		t.Fatalf("from the second cut: %v, want %v (the writes during the cut must be here too)", b, want)
	}
}

// A disk that never shows request events (bio-based) gets no notice when a
// write reaches it: what the generation before wrote is carried into the
// next, in case it was still on its way when the pass read it.
func TestBioBasedDiskCarriesTheGenerationBefore(t *testing.T) {
	tr, k, sys := startFake(t)
	t1 := mustCut(t, tr)
	k.emit(bio("8,0", "W", 0, 8))
	sys.counters(8, 0)
	t2 := mustCut(t, tr)
	later(tr) // copies are minutes apart
	k.emit(bio("8,0", "W", 1024, 8))
	sys.counters(16, 0)
	t3 := mustCut(t, tr)
	later(tr)
	mustCut(t, tr)
	if e, _ := tr.Since("sda", t1); len(e) != 2 {
		t.Fatalf("from the first cut: %v", e)
	}
	if e, _ := tr.Since("sda", t2); !reflect.DeepEqual(e, []transfer.Extent{ext(0, Granularity), ext(1024*512, Granularity)}) {
		t.Fatalf("the areas of the generation before were not carried: %v", e)
	}
	// Two generations on, with nothing in flight at the cuts, they are gone.
	if e, _ := tr.Since("sda", t3); !reflect.DeepEqual(e, []transfer.Extent{ext(1024*512, Granularity)}) {
		t.Fatalf("carried too far: %v", e)
	}
	// A request-based disk carries nothing.
	k.emit(bio("8,0", "W", 4096, 8), rq("8,0", "W", 4096, 8))
	sys.counters(24, 0)
	t5 := mustCut(t, tr)
	mustCut(t, tr)
	if e, _ := tr.Since("sda", t5); len(e) != 0 {
		t.Fatalf("a request-based disk carried areas: %v", e)
	}
}

// "The kernel keeps no write counters for it" is judged over a whole
// interval between two cuts, not at the first cut a moment after tracking
// began: the trace sees a write when it is handed over, the kernel counts
// it when it is done.
func TestNoCountersIsJudgedOverAWholeInterval(t *testing.T) {
	tr, k, sys := startFake(t)
	// 2 MiB handed over right after the baseline, none of it done yet.
	k.emit(bio("8,0", "W", 0, 4096))
	t1 := mustCut(t, tr)
	// Done and counted by the next cut: the record is believed and right.
	sys.counters(4096, 0)
	mustCut(t, tr)
	if _, err := tr.Since("sda", t1); err != nil {
		t.Fatalf("after the first cut: %v", err)
	}

	// Counters that still stand a whole interval later, with writes shown
	// on their way: not judged yet.
	tr2, k2, sys2 := startFake(t)
	k2.emit(bio("8,0", "W", 0, 4096))
	mustCut(t, tr2)
	sys2.file("sda/inflight", "       0        3")
	mustCut(t, tr2)
	// Nothing on its way and still nothing counted: this disk's I/O is not
	// counted, the trace cannot be checked.
	sys2.file("sda/inflight", "       0        0")
	if _, err := tr2.Cut("sda"); err == nil || !strings.Contains(err.Error(), "keeps no write counters") {
		t.Fatalf("a disk whose counters never move: %v", err)
	}
}

// A dead reader (the pipe broke) means nothing is known any more.
func TestReaderDeath(t *testing.T) {
	tr, k, _ := startFake(t)
	t1 := mustCut(t, tr)
	mustCut(t, tr)
	if !strings.Contains(t1, "sess="+tr.Session()+"|") || tr.Session() == "" {
		t.Errorf("the session is %q, the token %q", tr.Session(), t1)
	}
	k.pw.CloseWithError(errors.New("device gone"))
	<-tr.readerDone
	if s := tr.Session(); s != "" {
		t.Errorf("a record that ended is named: %q", s)
	}
	if _, err := tr.Since("sda", t1); err == nil {
		t.Fatal("an answer after the reader died")
	}
	if _, err := tr.Cut("sda"); err == nil {
		t.Fatal("a cut after the reader died")
	}
}

// Disks whose writes the trace cannot see in full, or cannot be checked
// against the kernel's counters, are refused.
func TestDisksThatCannotBeTracked(t *testing.T) {
	tr, _, sys := startFake(t)
	sys.file("sdb/dev", "8:16")
	sys.file("sdb/size", "2097152")
	sys.file("sdb/stat", "0 0 0 0 0 0 0 0 0 0 0")
	sys.file("sdb/holders/dm-3/.keep", "")
	sys.file("dm-3/dm/uuid", "mpath-36000c29a")
	if err := tr.Add("sdb"); err == nil || !strings.Contains(err.Error(), "multipath") {
		t.Fatalf("multipath path: %v", err)
	}
	sys.file("sdc/dev", "8:32")
	sys.file("sdc/size", "2097152")
	sys.file("sdc/queue/iostats", "0")
	if err := tr.Add("sdc"); err == nil || !strings.Contains(err.Error(), "iostats") {
		t.Fatalf("no counters: %v", err)
	}
	// Its administrator switches them on, which the line in the log names: the
	// next copy starts its record, without a new start of the agent.
	sys.file("sdc/queue/iostats", "1")
	sys.file("sdc/stat", "0 0 0 0 0 0 0 0 0 0 0")
	if err := tr.Add("sdc"); err != nil {
		t.Fatalf("the counters are on now: %v", err)
	}
	// An LVM volume on a partition is no reason to refuse.
	sys.file("sdd/dev", "8:48")
	sys.file("sdd/size", "2097152")
	sys.file("sdd/stat", "0 0 0 0 0 0 0 0 0 0 0")
	sys.file("sdd/sdd1/partition", "1")
	sys.file("sdd/sdd1/dev", "8:49")
	sys.file("sdd/sdd1/start", "2048")
	sys.file("sdd/sdd1/holders/dm-0/.keep", "")
	sys.file("dm-0/dm/uuid", "LVM-abc")
	if err := tr.Add("sdd"); err != nil {
		t.Fatalf("LVM on a partition: %v", err)
	}
}

// A disk that is made larger while it is tracked (a virtual disk, a LUN: the
// kernel keeps the device). What is written behind its old end is in every
// answer after that: in the next copy's and at the end of a final copy.
func TestADiskMadeLargerIsAnsweredToItsNewEnd(t *testing.T) {
	tr, k, sys := startFake(t) // 1 GiB
	mustCut(t, tr)
	sys.file("sda/size", "4194304")       // 2 GiB
	if err := tr.Add("sda"); err != nil { // as every copy does before its cut
		t.Fatal(err)
	}
	t1 := mustCut(t, tr)
	k.emit(bio("8,0", "WS", 3<<20, 8), rq("8,0", "WS", 3<<20, 8))
	sys.counters(8, 0)
	step := tr.Step([]string{"sda"}, []string{t1})[0]
	want := []transfer.Extent{ext(3<<29, Granularity)}
	if step.Err != nil || !reflect.DeepEqual(step.Written, want) {
		t.Errorf("at the end of a final copy: %v (%v), want %v", step.Written, step.Err, want)
	}
	if got, err := tr.Since("sda", t1); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the next copy: %v (%v), want %v", got, err, want)
	}
}

// A bio-based disk (md, device-mapper) under load: writes handed over
// before the disk was registered are counted by the kernel when they are
// done, after the fixed pause. The baseline waits for them, so they do not
// look like writes the trace missed.
func TestBaselineWaitsForWritesOnTheirWay(t *testing.T) {
	k := newFake()
	sys := newFakeSys(t)
	stat := func(writes, sectors uint64) {
		sys.file("sda/stat", fmt.Sprintf("100 0 800 10 %d 0 %d 20 0 30 30 0 0 0 1 0 0", writes, sectors))
	}
	stat(50, 1000)
	sys.file("sda/inflight", "       0        3")
	cfg := Config{SysBlock: sys.dir, DrainTimeout: 2 * time.Second, Settle: time.Millisecond, SettleMax: 2 * time.Second,
		Logf: func(string, ...interface{}) {}}
	tr := newTracker(cfg.withDefaults(), k, "boot-1")
	defer tr.Close()
	if err := tr.ping(time.Second); err != nil {
		t.Fatal(err)
	}
	go func() {
		// The three writes land 60 ms later: 3072 sectors the trace never saw queued.
		time.Sleep(60 * time.Millisecond)
		stat(53, 1000+3072)
		sys.file("sda/inflight", "       0        0")
	}()
	t0 := time.Now()
	if err := tr.Add("sda"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d < 50*time.Millisecond || d > time.Second {
		t.Fatalf("the baseline was taken after %s", d)
	}
	tr.mu.Lock()
	d := tr.disks["sda"]
	why := crossCheck(d, 1000+3072, true, false)
	s0 := d.stat0
	tr.mu.Unlock()
	if s0 != 1000+3072 || why != "" {
		t.Fatalf("baseline %d, cross-check %q", s0, why)
	}
	// Nothing on its way: no longer than the fixed pause (startFake's case).
	// A disk that never stands still: bounded, and said.
	sys2 := newFakeSys(t)
	sys2.file("sda/inflight", "       0        9")
	var said []string
	var mu sync.Mutex
	cfg2 := Config{SysBlock: sys2.dir, DrainTimeout: 2 * time.Second, Settle: time.Millisecond, SettleMax: 40 * time.Millisecond,
		Logf: func(f string, a ...interface{}) { mu.Lock(); said = append(said, fmt.Sprintf(f, a...)); mu.Unlock() }}
	tr2 := newTracker(cfg2.withDefaults(), newFake(), "boot-1")
	defer tr2.Close()
	if err := tr2.ping(time.Second); err != nil {
		t.Fatal(err)
	}
	t0 = time.Now()
	if err := tr2.Add("sda"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	all := strings.Join(said, "\n")
	mu.Unlock()
	if d := time.Since(t0); d > time.Second || !strings.Contains(all, "9 write(s) were on their way") {
		t.Fatalf("after %s: %s", d, all)
	}
}

// A LUN is taken away and another one, a newer clone, gets its name and its
// device number, as a test database is refreshed. Kernels before 5.15 do not
// number their devices, and this one was written more than the one before.
func TestAnotherLUNUnderTheSameName(t *testing.T) {
	k, sys := newFake(), newFakeSys(t)
	sys.file("sda/device/wwid", "naa.60014050000000000000000000000001")
	tr := newTracker(Config{SysBlock: sys.dir, Settle: time.Millisecond}.withDefaults(), k, "boot-1")
	defer tr.Close()
	add := func() {
		t.Helper()
		if err := tr.Add("sda"); err != nil {
			t.Fatal(err)
		}
	}
	wrote := func(sector, total uint64) {
		k.emit(bio("8,0", "W", sector, 8), rq("8,0", "W", sector, 8))
		sys.counters(total, 0)
	}
	add()
	wrote(0, 8)
	copied := mustCut(t, tr)

	sys.file("sda/device/wwid", "naa.60014050000000000000000000000002")
	wrote(4096, 8)
	wrote(8192, 16)
	add()
	next := mustCut(t, tr)
	if got, err := tr.Since("sda", copied); err == nil {
		t.Fatalf("answered for another disk: %v", got)
	}
	wrote(12288, 24)
	add()
	mustCut(t, tr)
	if got, err := tr.Since("sda", next); err != nil || len(got) != 1 || got[0].Offset != 12288*512 {
		t.Fatalf("the new disk's own record: %v (%v)", got, err)
	}
}

// A device that was stopped and set up again under its name (a RAID set put
// together again, two sets that swapped their numbers) is a new device: what
// was written before is not known for it, and it is tracked anew instead of
// being given up for good (the lab: two renumbered sets were compared in full
// in every later pass). Old tokens never get an answer; a disk whose trace
// misses writes is still given up for good.
func TestAReplacedDeviceIsTrackedAnew(t *testing.T) {
	tr, k, sys := startFake(t)
	sys.file("sda/diskseq", "7")
	// The registration read no diskseq (the file came after): by counters.
	k.emit(bio("8,0", "W", 0, 8), rq("8,0", "W", 0, 8))
	sys.counters(8, 0)
	t1 := mustCut(t, tr)
	// Stopped and set up again: the kernel's counters start over.
	sys.counters(0, 0)
	if err := tr.Add("sda"); err != nil {
		t.Fatalf("add again: %v", err)
	}
	if _, err := tr.Since("sda", t1); err == nil || !strings.Contains(err.Error(), "set up again") {
		t.Fatalf("an old token after the device was replaced: %v", err)
	}
	t2 := mustCut(t, tr)
	if t2 == t1 {
		t.Fatal("the new device's token is the old one's")
	}
	if _, err := tr.Since("sda", t1); err == nil {
		t.Fatal("an old token got an answer after the first cut of the new device")
	}
	k.emit(bio("8,0", "W", 4096, 8), rq("8,0", "W", 4096, 8))
	sys.counters(8, 0)
	mustCut(t, tr)
	got, err := tr.Since("sda", t2)
	if err != nil || len(got) != 1 || got[0].Offset != 4096*512 {
		t.Fatalf("the new device's record: %v %v", got, err)
	}

	// Now with the kernel's device number (5.15 and newer): caught at Add
	// although the counters do not show it.
	t3 := mustCut(t, tr)
	sys.file("sda/diskseq", "9")
	if err := tr.Add("sda"); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Since("sda", t3); err == nil {
		t.Fatal("an old token after the kernel gave the name a new device")
	}
	t4 := mustCut(t, tr)

	// Replaced between Add and the cut: the cut says so with Replaced, a new
	// Add and cut give a token again.
	sys.counters(0, 0)
	_, err = tr.Cut("sda")
	var rep *Replaced
	if !errors.As(err, &rep) {
		t.Fatalf("cut of a replaced device: %v", err)
	}
	if err := tr.Add("sda"); err != nil {
		t.Fatal(err)
	}
	t5 := mustCut(t, tr)
	if _, err := tr.Since("sda", t4); err == nil {
		t.Fatal("an old token after a replacement seen at the cut")
	}

	// A trace that misses writes: given up for good, also after Add.
	sys.counters(4096, 0)
	if _, err := tr.Cut("sda"); err == nil || errors.As(err, &rep) {
		t.Fatalf("counters ahead of the trace: %v", err)
	}
	if err := tr.Add("sda"); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Cut("sda"); err == nil {
		t.Fatal("a disk the trace misses writes of was taken back")
	}
	_ = t5
}

// A kernel without instances names the moment of a cut by two marks. What it gives
// before the first belongs to the generation that ends and to no other, so that no
// pass reads again what the one before it has read; what it gives between them, to
// both; and what it gives after the second, to the one that begins.
func TestTheTwoMarksOfACut(t *testing.T) {
	const mib = 1 << 20
	for _, lose := range []bool{false, true} { // the first mark
		tr, k, sys := startFake(t)
		k.mu.Lock()
		k.isOld = true
		k.mu.Unlock()
		t0 := mustCut(t, tr)
		n := 0
		k.mu.Lock()
		k.before = func(m string) {
			k.emit(bio("8,0", "W", uint64(n)*mib/512, 8), rq("8,0", "W", uint64(n)*mib/512, 8))
			if n++; n == 2 != strings.HasPrefix(m, "hcimig-cut ") {
				t.Errorf("mark %d of a cut: %q", n, m)
			}
			k.mu.Lock()
			k.swallow = lose && n == 2
			k.mu.Unlock()
		}
		k.mu.Unlock()
		sys.counters(24, 0)
		t1 := mustCut(t, tr)
		k.mu.Lock()
		k.before = nil
		k.mu.Unlock()
		k.emit(bio("8,0", "W", 3*mib/512, 8), rq("8,0", "W", 3*mib/512, 8))
		sys.counters(32, 0)
		mustCut(t, tr)
		if n != 3 {
			t.Errorf("%d marks for a cut, want 3", n)
		}
		want := []transfer.Extent{ext(0, 4096), ext(mib, 4096), ext(2*mib, 4096), ext(3*mib, 4096)}
		if got, err := tr.Since("sda", t0); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("up to the second cut: %v (%v), want %v", got, err, want)
		}
		if want = want[2:]; lose { // the second has to do for both
			want = want[1:]
		}
		if got, err := tr.Since("sda", t1); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("since the first cut: %v (%v), want %v", got, err, want)
		}
	}
}

// Volumes and RAID sets of a kernel without instances count what is written to
// them, whatever queue/iostats says; another disk with a 0 there does not.
func TestCountersOfOldVolumes(t *testing.T) {
	for _, c := range []struct {
		kind string
		old  bool
		ok   bool
	}{{"dm", true, true}, {"md", true, true}, {"device", true, false}, {"dm", false, false}} {
		k, sys := newFake(), newFakeSys(t)
		k.isOld = c.old
		sys.file("sda/queue/iostats", "0")
		sys.file("sda/"+c.kind+"/x", "")
		tr := newTracker(Config{SysBlock: sys.dir, DrainTimeout: 2 * time.Second, Settle: time.Millisecond}.withDefaults(), k, "boot-1")
		if err := tr.Add("sda"); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
		tr.Close()
	}
}
