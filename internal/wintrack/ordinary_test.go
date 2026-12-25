package wintrack

import (
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"
)

// diskProviderRec is a write as Microsoft-Windows-Kernel-Disk tells it: its
// event 11, version 0.
func diskProviderRec(disk uint32, off, n uint64, ts int64) Record {
	return Record{Provider: KernelDiskGUID, ID: opDiskWrite, Time: ts, Data: DiskIoWritePayload(disk, off, uint32(n))}
}

func TestDecodeDiskProvider(t *testing.T) {
	r := diskProviderRec(3, 4096, 8192, 77)
	if ev, k := decode(r); k != recWrite || ev != (Event{Disk: 3, Offset: 4096, Length: 8192, Time: 77}) {
		t.Fatalf("write: %v %+v", k, ev)
	}
	read := r
	read.ID, read.Opcode = opDiskRead, opDiskWrite // its opcodes say nothing here
	if _, k := decode(read); k != recOther {
		t.Fatalf("a read: %v", k)
	}
	r.Data = r.Data[:diskIoMin-1]
	if _, k := decode(r); k != recBad {
		t.Fatalf("a short one: %v", k)
	}
	// One of the kernel's own events is still told by its opcode.
	if _, k := decode(Record{Provider: DiskIoGUID, ID: opDiskWrite, Version: 2, Data: DiskIoWritePayload(1, 0, 512)}); k != recOther {
		t.Fatalf("the kernel's own: %v", k)
	}
}

// An ordinary session is used when it shows the test write, once, and only for
// a disk that counts its writes itself. The kernel's sessions are as before.
func TestOrdinarySessionIsBelievedOnlyWithProof(t *testing.T) {
	for _, c := range []struct {
		echo     string
		ordinary bool
		want     string // why it is not used; "": it is
	}{
		{"disk provider", true, ""},
		{"ok", true, ""},
		{"none", true, "showed no write"},
		{"twice", true, "2105344 bytes where 1052672 were written"},
		{"twice", false, ""},
	} {
		f := newFake()
		f.echo, f.ordinary = c.echo, c.ordinary
		tr := newTracker(Config{SelfTestTimeout: 100 * time.Millisecond, Settle: time.Microsecond})
		f.t = tr
		err := tr.begin(f)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || !f.closed) {
			t.Fatalf("%q, ordinary %v: %v, closed %v", c.echo, c.ordinary, err, f.closed)
		}
		if c.want != "" {
			continue
		}
		f.noCount = true
		err = tr.Add(1, gib)
		_, cerr := tr.Cut(1)
		if refused := err != nil && cerr != nil && strings.Contains(err.Error(), "its own write counters could not be read"); refused != c.ordinary || !refused && (err != nil || cerr != nil) {
			t.Fatalf("%q, ordinary %v, a disk without counters: %v, %v", c.echo, c.ordinary, err, cerr)
		}
		f.noCount = false
		if err := tr.Add(1, gib); err != nil {
			t.Fatalf("the same disk with counters: %v", err)
		}
		tr.Close()
	}
}

// Whatever the disk provider leaves out, and however busy the disk is: a write
// is in the answer, or there is no answer. Random writes, also while the disk
// is added, while a still moment is looked for and while a cut drains. A
// provider that shows every write is never doubted, and one that says that it
// lost some is believed again afterwards.
func TestAWriteTheDiskProviderLeavesOutEndsTheRecord(t *testing.T) {
	const complete, silent, says = 0, 1, 2
	type write struct{ off, n uint64 }
	type token struct {
		name string
		from int // the first write that its answers must hold
	}
	var answers, refused [3]int
	for seed := int64(0); seed < 300; seed++ {
		r := rand.New(rand.NewSource(seed))
		kind, oneTry := int(seed%3), seed%7 == 0
		cfg := Config{Settle: time.Microsecond, StillLimit: time.Minute}
		if oneTry {
			cfg.StillLimit = 1 // a disk that is hardly ever still
		}
		f := newFake()
		f.echo, f.ordinary = "disk provider", true
		tr, _ := start(t, f, cfg)
		var all []write
		put := func() {
			w := write{uint64(r.Intn(gib/512-16)) * 512, uint64(1+r.Intn(16)) * 512}
			all = append(all, w)
			lost := kind != complete && r.Intn(20) == 0
			f.mu.Lock()
			f.counts[1] += w.n
			if lost && kind == says {
				f.lostN++
			}
			f.mu.Unlock()
			if !lost {
				tr.Record(diskProviderRec(1, w.off, w.n, f.now()))
			}
		}
		busy, drains := 0.5, -1
		f.onRead = func() {
			if r.Float64() < busy {
				put()
			}
		}
		f.onMarker = func() {
			if drains < 0 {
				drains = len(all)
			}
			for r.Float64() < busy {
				put()
			}
		}
		for tr.Add(1, gib) != nil {
		}
		var tokens []token
		for cut := 0; cut < 6; cut++ {
			busy, drains = float64(r.Intn(4))/4, -1
			before := len(all) // these are on the disk that the copy reads
			name, err := tr.Cut(1)
			if err != nil && kind != silent {
				t.Fatalf("seed %d: the disk is no longer tracked: %v", seed, err)
			}
			for _, tok := range tokens {
				ext, err := tr.Since(1, tok.name)
				if err != nil {
					refused[kind]++
					if kind == complete && !oneTry {
						t.Fatalf("seed %d: a trace that shows every write is doubted: %v", seed, err)
					}
					continue
				}
				answers[kind]++
				for _, w := range all[tok.from:before] {
					i := sort.Search(len(ext), func(i int) bool { return uint64(ext[i].Offset+ext[i].Length) > w.off })
					if i == len(ext) || uint64(ext[i].Offset) > w.off || uint64(ext[i].Offset+ext[i].Length) < w.off+w.n {
						t.Fatalf("seed %d: the write of %d bytes at %d is not in the answer", seed, w.n, w.off)
					}
				}
			}
			if err != nil {
				break // every copy compares this disk now
			}
			tokens = append(tokens, token{name, drains})
			for i := r.Intn(12); i > 0; i-- {
				put()
			}
		}
		tr.Close()
	}
	if answers[complete] < 1000 || answers[silent] < 80 || answers[says] < 100 || refused[complete] < 50 || refused[silent] < 50 || refused[says] < 100 {
		t.Fatalf("answers %v, refused %v: the model proves little", answers, refused)
	}
}
