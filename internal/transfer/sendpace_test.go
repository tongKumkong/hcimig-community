package transfer

import (
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// sharedImage is an image that counts how many reads run at once and says that a
// small read takes very long from the first one on.
type sharedImage struct {
	*FileDisk
	reading, most, probes int32
}

func (d *sharedImage) ReadAt(p []byte, off int64) (int, error) {
	n := atomic.AddInt32(&d.reading, 1)
	defer atomic.AddInt32(&d.reading, -1)
	for {
		m := atomic.LoadInt32(&d.most)
		if n <= m || atomic.CompareAndSwapInt32(&d.most, m, n) {
			break
		}
	}
	time.Sleep(300 * time.Microsecond)
	return d.FileDisk.ReadAt(p, off)
}

func (d *sharedImage) ProbeRead(int64) (time.Duration, error) {
	if atomic.AddInt32(&d.probes, 1) > paceProbes {
		return 80 * time.Millisecond, nil
	}
	return time.Millisecond, nil // the first look, before the first read
}

func (d *sharedImage) DiskLoad() (DiskLoad, bool) { return DiskLoad{}, false }

// pacedPass sends d to a fresh destination and returns the pass's figures.
func pacedPass(t *testing.T, d *sharedImage, o SendOptions) (*SendResult, string) {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "dst")
	tgt, err := OpenImageTarget(dst, d.Size())
	if err != nil {
		t.Fatal(err)
	}
	defer tgt.Close()
	snd, rcv, err := pair(t, "tok", "tok")
	if err != nil {
		t.Fatal(err)
	}
	r := &Receiver{Disks: []TargetDisk{tgt}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "ok", nil }}
	done := make(chan error, 1)
	go func(c *proto.Conn) { defer c.Close(); _, err := r.Serve(c); done <- err }(rcv)
	res, err := Send(snd, &inventory.Machine{Hostname: "src"}, []SourceDisk{d}, o)
	snd.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return res, dst
}

// A machine at work is read with one read at once to begin with, and gives
// way; its final copy and a source nobody uses are read with all workers at
// once from the start. Every byte arrives either way.
func TestPassReadsAtThePaceOfTheDisk(t *testing.T) {
	quickPace(t)
	paceEvery.look = time.Minute
	const size = 24 << 20
	src := mkImage(t, t.TempDir(), "src", size, 7)
	for _, c := range []struct {
		name        string
		o           SendOptions
		least, most int32
	}{
		{"at work", SendOptions{Yield: true}, 1, 1},
		{"its final copy", SendOptions{Final: true}, 4, 16},
		{"nobody there, workers chosen by hand", SendOptions{Workers: 3}, 1, 3},
		{"at work, workers chosen by hand", SendOptions{Workers: 2, Yield: true}, 1, 1},
	} {
		paceKept.Delete(paceKey{src, size})
		f, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		d := &sharedImage{FileDisk: f}
		res, dst := pacedPass(t, d, c.o)
		f.Close()
		if got := d.most; got < c.least || got > c.most {
			t.Errorf("%s: %d reads at once, want %d to %d", c.name, got, c.least, c.most)
		}
		if (d.probes > 0) != c.o.Yield {
			t.Errorf("%s: %d small reads", c.name, d.probes)
		}
		if res.Disks[0].ReadErrors != 0 {
			t.Errorf("%s: %d read errors", c.name, res.Disks[0].ReadErrors)
		}
		same(t, src, dst, size)
	}
}

// What a disk took is remembered for the next copy: a short one begins there,
// at half of it when the machine is at work.
func TestPaceIsKeptForTheNextCopy(t *testing.T) {
	const size = 1 << 20
	src := mkImage(t, t.TempDir(), "src", size, 7)
	f, err := OpenImage(src, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	key := paceKey{src, size}
	defer paceKept.Delete(key)
	for _, c := range []struct {
		kept  int
		yield bool
		want  int
	}{{0, true, 1}, {12, true, 6}, {1, true, 1}, {0, false, 8}, {4, false, 8}, {16, false, 16}} {
		paceKept.Delete(key)
		if c.kept > 0 {
			paceKept.Store(key, c.kept)
		}
		s := &sender{o: SendOptions{Workers: 8}, now: speedNow{is: Speed{Yield: c.yield}}}
		sd := &sendDisk{src: &sharedImage{FileDisk: f}, size: size}
		end := s.startPace(sd)
		if got := sd.paceStats().AtOnce; got != c.want {
			t.Errorf("the last copy ended with %d reads at once (yield %v): this one begins with %d, want %d", c.kept, c.yield, got, c.want)
		}
		end()
		if v, ok := paceKept.Load(key); c.kept > 0 && (!ok || v.(int) != c.kept) {
			t.Errorf("a copy too short to say anything changed what is kept from %d to %v", c.kept, v)
		}
	}
}

// handedOut is an image that a platform hands out.
type handedOut struct{ *FileDisk }

func (handedOut) SharedStorage() {}

// A disk that a platform hands out begins with two reads at once, or with what
// the last copy found, and never asks the disk how others fare.
func TestPaceOfADiskThatAPlatformHandsOut(t *testing.T) {
	const size = 1 << 20
	src := mkImage(t, t.TempDir(), "src", size, 7)
	f, err := OpenImage(src, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	key := paceKey{src, size}
	defer paceKept.Delete(key)
	for _, c := range []struct{ kept, byHand, want int }{{0, 0, 2}, {6, 0, 6}, {0, 5, 0}} {
		paceKept.Delete(key)
		if c.kept > 0 {
			paceKept.Store(key, c.kept)
		}
		s := &sender{o: SendOptions{Workers: 8}, workers: c.byHand > 0}
		sd := &sendDisk{src: handedOut{f}, size: size}
		end := s.startPace(sd)
		if got := sd.paceStats().AtOnce; got != c.want {
			t.Errorf("%+v: begins with %d reads at once", c, got)
		}
		end()
	}
}
