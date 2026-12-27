package transfer

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// shortOutage makes a source that does not answer wait for d instead of a
// minute, in this test.
func shortOutage(t *testing.T, d time.Duration) {
	limit, step := outageLimit, outageStep
	outageLimit, outageStep = d, 5*time.Millisecond
	t.Cleanup(func() { outageLimit, outageStep = limit, step })
}

// partDisk is a disk in memory that is put together as a Windows disk is: the
// partition table and the tail from the disk itself, the volume between them
// from its shadow copy. fails says which reads fail.
type partDisk struct {
	data  []byte
	vol   Extent
	_     [0]atomic.Int64 // align32
	reads int64
	fails func(n, off, ln int64) bool // the n-th read, of ln bytes at off
	gone  bool                        // Windows says that the shadow copy no longer exists
}

func (d *partDisk) Info() inventory.Disk {
	return inventory.Disk{Name: "PhysicalDrive0", Size: int64(len(d.data)), Ident: "d0"}
}
func (d *partDisk) ReadAt(p []byte, off int64) (int, error) {
	if d.fails(atomic.AddInt64(&d.reads, 1), off, int64(len(p))) {
		return 0, errors.New("the system cannot find the file specified")
	}
	return copy(p, d.data[off:]), nil
}

// askedDisk can say which device a place comes from.
type askedDisk struct{ *partDisk }

func (d askedDisk) AskPart(off int64) PartAnswer {
	if off < d.vol.Offset || off >= d.vol.Offset+d.vol.Length {
		return PartAnswer{}
	}
	_, err := d.ReadAt(make([]byte, 4096), d.vol.Offset)
	return PartAnswer{What: "the shadow copy of D:", Why: "Windows drops a shadow copy when its storage area is full", Gone: d.gone && err != nil, Err: err}
}

func newPartDisk(fails func(n, off, ln int64) bool) *partDisk {
	const size = 16 << 20
	d := &partDisk{data: make([]byte, size), vol: Extent{Offset: 1 << 20, Length: size - 2<<20}, fails: fails}
	rand.New(rand.NewSource(7)).Read(d.data)
	return d
}

// Windows drops the shadow copy of a volume while a copy reads it (its storage
// area is full, volsnap 36, or cannot grow in time, volsnap 25). The disk's
// partition table and its tail do not come from the shadow copy and still
// answer. Until 2026-12-24 that made every place of the volume a bad sector:
// what the new VM held of it was overwritten with zeros, in a copy that ended
// well.
func TestADroppedShadowCopyIsNotCopiedAsZeros(t *testing.T) {
	for _, gone := range []bool{true, false} { // Windows says that the device is no longer there; it only fails
		shortOutage(t, 100*time.Millisecond)
		d := newPartDisk(nil)
		d.gone = gone
		d.fails = func(n, off, ln int64) bool { return n > 40 && off >= d.vol.Offset && off < d.vol.Offset+d.vol.Length }
		tg := &memTarget{name: "vda", data: append([]byte(nil), d.data...)} // the good copy before
		_, err := memPass(t, &Receiver{Disks: []TargetDisk{tg}}, []SourceDisk{askedDisk{d}}, SendOptions{BlockSize: 64 << 10, Workers: 4})
		var g *SourceGoneError
		if !errors.As(err, &g) || g.Gone != gone || !IsSourceGone(err) {
			t.Fatalf("gone %v: the copy ended with %v", gone, err)
		}
		for _, w := range []string{"the shadow copy of D: can no longer be read", "storage area is full", "Nothing was replaced by zeros"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("the reason does not say %q: %v", w, err)
			}
		}
		if !bytes.Equal(tg.data, d.data) {
			t.Fatalf("gone %v: good data on the new VM was overwritten", gone)
		}
	}
}

// The storage does not answer for a moment (a path that fails over) and comes
// back: nothing is missing, and it is no damaged disk. Until 2026-12-24 an
// ordinary copy lost its record on it, and a final copy was refused.
func TestAShortOutageLosesNothing(t *testing.T) {
	const bs = 64 << 10
	var from atomic.Int64
	outage := func(d time.Duration) func(n, off, ln int64) bool {
		return func(n, off, ln int64) bool {
			if n < 40 {
				return false
			}
			from.CompareAndSwap(0, time.Now().UnixNano())
			return time.Since(time.Unix(0, from.Load())) < d
		}
	}
	for _, c := range []struct {
		name  string
		fails func(n, off, ln int64) bool
		waits bool
	}{
		{"300 ms without the storage", outage(300 * time.Millisecond), true},
		// Over before the source is asked: the block and its 16 pieces fail.
		{"over at once", func(n, off, ln int64) bool { return n >= 40 && n < 40+17 }, false},
	} {
		for _, parts := range []bool{false, true} {
			shortOutage(t, 20*time.Second)
			from.Store(0)
			d := newPartDisk(c.fails)
			var src SourceDisk = d
			if parts {
				src = askedDisk{d}
			}
			workers := 4
			if !c.waits {
				workers = 1 // the reads are counted
			}
			tg := &memTarget{name: "vda", data: make([]byte, len(d.data))}
			lt := trace.New(trace.Options{Stderr: io.Discard})
			res, err := memPass(t, &Receiver{Disks: []TargetDisk{tg}}, []SourceDisk{src}, SendOptions{BlockSize: bs, Workers: workers, Final: true, Trace: lt})
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if res.Disks[0].ReadErrors != 0 || !bytes.Equal(tg.data, d.data) {
				t.Fatalf("%s: %d read errors, the same data: %v", c.name, res.Disks[0].ReadErrors, bytes.Equal(tg.data, d.data))
			}
			n, back := 0, 0
			for _, e := range lt.Recent(1000) {
				if strings.Contains(e.Msg, "does not answer") {
					n++
				}
				if strings.Contains(e.Msg, "answers again") {
					back++
				}
			}
			if c.waits != (n == 1 && back == 1) {
				t.Errorf("%s: said %d times that it waits, %d times that it is over", c.name, n, back)
			}
		}
	}
}

// A place that fails while the rest of its volume answers is a bad place:
// zeros stand in for it, counted, as before. It is read once more than before,
// not waited for.
func TestABadPlaceOfAVolumeIsStillZeros(t *testing.T) {
	d := newPartDisk(nil)
	bad, hits := d.vol.Offset+5<<20+8192, 0
	d.fails = func(n, off, ln int64) bool {
		if off <= bad && bad < off+ln {
			hits++
			return true
		}
		return false
	}
	tg := &memTarget{name: "vda", data: make([]byte, len(d.data))}
	began := time.Now()
	res, err := memPass(t, &Receiver{Disks: []TargetDisk{tg}}, []SourceDisk{askedDisk{d}}, SendOptions{BlockSize: 64 << 10, Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	copy(d.data[bad:bad+4096], make([]byte, 4096))
	if res.Disks[0].ReadErrors != 1 || hits != 3 || !bytes.Equal(tg.data, d.data) || time.Since(began) > 10*time.Second {
		t.Fatalf("%d bad pieces, read %d times, the rest the same: %v, in %v", res.Disks[0].ReadErrors, hits, bytes.Equal(tg.data, d.data), time.Since(began))
	}
}

// A read that is neither answered nor refused. In the lab (2026-12-26) two
// copies of a Hyper-V VM stood still on one, the first for 50 minutes: their
// record repeated the same numbers and nothing said why.
func TestAReadThatIsNotAnsweredIsSaid(t *testing.T) {
	was := unansweredAfter
	unansweredAfter = 300 * time.Millisecond
	t.Cleanup(func() { unansweredAfter = was })
	free := make(chan struct{})
	d := newPartDisk(func(n, off, ln int64) bool {
		if n == 40 {
			<-free
		}
		return false
	})
	time.AfterFunc(7*time.Second, func() { close(free) }) // the record is written every 2 s
	tg := &memTarget{name: "vda", data: make([]byte, len(d.data))}
	lt := trace.New(trace.Options{Stderr: io.Discard})
	res, err := memPass(t, &Receiver{Disks: []TargetDisk{tg}}, []SourceDisk{d}, SendOptions{BlockSize: 64 << 10, Workers: 4, Trace: lt})
	if err != nil {
		t.Fatal(err)
	}
	if res.Disks[0].ReadErrors != 0 || !bytes.Equal(tg.data, d.data) {
		t.Fatalf("%d read errors, the same data: %v", res.Disks[0].ReadErrors, bytes.Equal(tg.data, d.data))
	}
	var said []string
	for _, e := range lt.Recent(1000) {
		if strings.Contains(e.Msg, "has not answered a read") && e.Level == "warn" || strings.Contains(e.Msg, "answered after") && e.Level == "info" {
			said = append(said, e.Msg)
		}
	}
	if len(said) != 2 || !strings.Contains(said[0], "has not answered") || !strings.Contains(said[1], "answered after") {
		t.Fatalf("said once that a read is not answered, and once that it was: %q", said)
	}
}

// A copy that is stopped, or whose connection ends, while it waits for its
// source ends at once.
func TestACopyThatWaitsForItsSourceCanBeStopped(t *testing.T) {
	d := newPartDisk(func(n, off, ln int64) bool { return n >= 40 })
	tg := &memTarget{name: "vda", data: make([]byte, len(d.data))}
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	go func() { defer rcv.Close(); (&Receiver{Disks: []TargetDisk{tg}}).Serve(rcv) }()
	time.AfterFunc(300*time.Millisecond, func() { snd.Close() })
	began := time.Now()
	_, err = Send(snd, &inventory.Machine{Hostname: "x"}, []SourceDisk{d}, SendOptions{BlockSize: 64 << 10, Workers: 4})
	if took := time.Since(began); err == nil || IsSourceGone(err) || took > 5*time.Second {
		t.Fatalf("after %v: %v", took, err)
	}
}
