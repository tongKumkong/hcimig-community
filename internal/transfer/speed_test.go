package transfer

import (
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// A copy that runs goes another way as soon as it is told: a limit that comes in the middle
// holds from there on, and one that is lifted holds nothing up any more. All of it arrives.
func TestTheSpeedChangesWhileTheCopyRuns(t *testing.T) {
	defer func(d time.Duration) { speedEvery = d }(speedEvery)
	speedEvery = 5 * time.Millisecond
	const size = 24 << 20
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	data := make([]byte, size)
	rand.New(rand.NewSource(11)).Read(data)
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name        string
		first, then Speed
		after       time.Duration
		least, most time.Duration
	}{
		{"lifted", Speed{BytesPerSec: 1 << 20}, Speed{}, 300 * time.Millisecond, 300 * time.Millisecond, 8 * time.Second},
		{"comes later", Speed{BytesPerSec: 80 << 20}, Speed{BytesPerSec: 20 << 20}, 100 * time.Millisecond, 700 * time.Millisecond, 8 * time.Second},
	} {
		dst := filepath.Join(dir, "dst")
		os.Remove(dst)
		tgt, err := OpenImageTarget(dst, size)
		if err != nil {
			t.Fatal(err)
		}
		begun := time.Now()
		var asked int32
		var limit interface{} // as the record says it at the begin
		record := trace.New(trace.Options{Stderr: io.Discard, Sink: func(e *trace.Event) {
			if e.Step == "disk.open" && e.Ph == "start" {
				limit = e.F["limit_bytes_per_s"]
			}
		}})
		runPass(t, &Receiver{Disks: []TargetDisk{tgt}}, []string{src}, SendOptions{BlockSize: 256 << 10, Workers: 3, Trace: record, Yield: true, Line: proto.GiveHalf, LimitBytesPerSec: 1, Speed: func() Speed {
			atomic.AddInt32(&asked, 1)
			if time.Since(begun) < c.after {
				return c.first
			}
			return c.then
		}})
		took := time.Since(begun)
		tgt.Close()
		same(t, src, dst, size)
		if took < c.least || took > c.most || asked < 3 {
			t.Errorf("%s: %v, asked %d times", c.name, took, asked)
		}
		if limit != c.first.BytesPerSec {
			t.Errorf("%s: the record says that it began with %v", c.name, limit)
		}
	}
}

// A source that comes over a network that people need is read no faster than its copy may
// send, also where nothing has to be sent.
func TestALimitHoldsForWhatIsReadOverTheNetwork(t *testing.T) {
	const size = 4 << 20
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	data := make([]byte, size)
	rand.New(rand.NewSource(12)).Read(data)
	for _, p := range []string{src, dst} {
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, reads := range []bool{false, true} {
		tgt, err := OpenImageTarget(dst, size)
		if err != nil {
			t.Fatal(err)
		}
		var last Progress
		begun := time.Now()
		runPass(t, &Receiver{Disks: []TargetDisk{tgt}}, []string{src}, SendOptions{BlockSize: 256 << 10, Workers: 3, Speed: func() Speed { return Speed{BytesPerSec: 8 << 20, Reads: reads} },
			Progress: func(p Progress) {
				if p.Phase == "syncing" {
					last = p
				}
			}})
		took := time.Since(begun)
		tgt.Close()
		if reads != (took > 350*time.Millisecond) || reads != (last.TurnMS > 300) || last.SentBytes != 0 {
			t.Errorf("reading counts (%v): %v, %+v", reads, took, last)
		}
	}
}

// A change reaches all that goes by the speed: the reading of the disks, the pace of each one that
// is open, also where a person chose the number of reads, and the tries with several of them.
func TestAChangeOfTheSpeedReachesAllThatGoesByIt(t *testing.T) {
	const size = 1 << 20
	f, err := OpenImage(mkImage(t, t.TempDir(), "src", size, 7), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	near, far := net.Pipe()
	defer near.Close()
	defer far.Close()
	is := Speed{BytesPerSec: 5 << 20}
	s := &sender{c: proto.NewConn(near), workers: true, o: SendOptions{Workers: 2, LimitBytesPerSec: 1, Speed: func() Speed { return is }}}
	if s.takeSpeed(); s.o.LimitBytesPerSec != 5<<20 {
		t.Errorf("it begins with %d bytes a second", s.o.LimitBytesPerSec)
	}
	sd := &sendDisk{src: &sharedImage{FileDisk: f}, size: size}
	end := s.startPace(sd)
	if sd.pace == nil {
		t.Fatal("nothing could have this disk give way later")
	}
	yields := func() bool {
		sd.pace.mu.Lock()
		defer sd.pace.mu.Unlock()
		return sd.pace.yield
	}
	rate := func() float64 {
		s.now.reads.mu.Lock()
		defer s.now.reads.mu.Unlock()
		return s.now.reads.rate
	}
	if s.goAs(Speed{BytesPerSec: 20 << 20, Reads: true}); rate() != 20<<20 || yields() || s.now.turns != 1 {
		t.Errorf("a higher limit: it reads %.0f bytes a second, gives way %v, tries anew %d times", rate(), yields(), s.now.turns)
	}
	if s.goAs(Speed{Yield: true}); rate() != 0 || !yields() || s.now.turns != 2 {
		t.Errorf("none, and it gives way: it reads %.0f bytes a second, gives way %v, tries anew %d times", rate(), yields(), s.now.turns)
	}
	if end(); len(s.now.paces) != 0 {
		t.Error("a disk that is done still hears of it")
	}

	// One that a platform hands out gives way to who uses its storage as well, or to nobody.
	s.goAs(Speed{Line: proto.TakeAll})
	sd = &sendDisk{src: handedOut{f}, size: size}
	defer s.startPace(sd)()
	full := func() bool {
		sd.pace.mu.Lock()
		defer sd.pace.mu.Unlock()
		return sd.pace.o.Full
	}
	begins := full()
	s.goAs(Speed{Line: proto.GiveWay})
	then := full()
	if s.goAs(Speed{Line: proto.TakeAll}); !begins || then || !full() {
		t.Errorf("a platform's disk at full speed: %v at its beginning, then automatic: %v, then full speed: %v", begins, then, full())
	}
}

// What a pace knew of others is looked at anew when the machine's programs come first from now on.
func TestAPaceThatGivesWayNowLooksForOthersAnew(t *testing.T) {
	p := newReadPace(PaceConfig{Disk: &sharedDisk{}, Size: 1 << 30, Start: 8})
	p.known, p.busy = true, 7
	p.SetYield(true)
	if p.turnTo(); p.known || p.busy != 0 || !p.asks() {
		t.Errorf("known %v, busy %v, it asks the disk %v", p.known, p.busy, p.asks())
	}
	p.known = true
	if p.turnTo(); !p.known {
		t.Error("nothing has changed since then")
	}
}

// A reader that waits for a low limit goes on soon after that is lifted, or the copy is over.
func TestAReaderThatWaitsHearsOfAnotherLimit(t *testing.T) {
	defer func(d time.Duration) { speedEvery = d }(speedEvery)
	speedEvery = 2 * time.Millisecond
	for _, what := range []string{"the limit is lifted", "the copy is over"} {
		l := &readLimit{}
		l.set(Speed{BytesPerSec: 1000, Reads: true}, time.Now())
		l.turn(20000, time.Now()) // twenty seconds
		begun := time.Now()
		late := func() bool { return time.Since(begun) > 20*time.Millisecond }
		took := l.wait(1, func() bool {
			if late() && what == "the limit is lifted" {
				l.set(Speed{}, time.Now())
			}
			return late() && what == "the copy is over"
		})
		if took < 15*time.Millisecond || took > 5*time.Second {
			t.Errorf("%s: it waited %v", what, took)
		}
	}
}

// The clock of a reading limit: no more than it says over any while, what was read before a
// change counts on, and the time in which somebody waited is known.
func TestReadLimit(t *testing.T) {
	now := time.Unix(1e9, 0)
	l := &readLimit{}
	l.set(Speed{BytesPerSec: 1 << 20}, now)
	if d := l.turn(8<<20, now); d != 0 || l.turn(8<<20, now) != 0 {
		t.Fatalf("reading does not count, and it waits %v", d)
	}
	l.set(Speed{BytesPerSec: 1 << 20, Reads: true}, now)
	read := 0
	for i := 0; i < 1000; i++ {
		for l.turn(64<<10, now) == 0 {
			read += 64 << 10
		}
		now = now.Add(10 * time.Millisecond)
	}
	if read < 10<<20 || read > 10<<20+200<<10 {
		t.Fatalf("%d bytes in 10 s at 1 MiB a second", read)
	}
	now = now.Add(time.Second)
	l.turn(4<<20, now)
	if d := l.turn(1, now); d < 3800*time.Millisecond || d > 4*time.Second {
		t.Fatalf("4 MiB were read, and the next waits %v", d)
	}
	l.set(Speed{BytesPerSec: 4 << 20, Reads: true}, now)
	if d := l.turn(1, now); d < 950*time.Millisecond || d > time.Second {
		t.Fatalf("at four times the limit the next waits %v", d)
	}
	if l.set(Speed{}, now); l.turn(1<<30, now) != 0 {
		t.Fatal("a limit that is gone holds up")
	}
	l.waits(1, now)
	l.waits(1, now.Add(time.Second))
	l.waits(-1, now.Add(2*time.Second))
	if d := l.heldFor(now.Add(3 * time.Second)); d != 3*time.Second {
		t.Fatalf("held for %v", d)
	}
	l.waits(-1, now.Add(4*time.Second))
	if d := l.heldFor(now.Add(9 * time.Second)); d != 4*time.Second {
		t.Fatalf("held for %v", d)
	}
}

// For how much of the time a limit held the copy up is said of each report anew.
func TestWhatALimitHeldUp(t *testing.T) {
	now, told := time.Unix(1e9, 0), &linkTold{}
	say := func(after, line, reads time.Duration) int {
		now = now.Add(after)
		u := told.use(proto.LineShare{Turn: line, Held: line}, 0, reads, now, nil)
		if u == nil {
			return 0
		}
		return u.Limited
	}
	const s = time.Second
	for i, c := range []struct {
		after, line, reads time.Duration
		want               int
	}{{0, 9 * s, 0, 0}, {2 * s, 10 * s, 0, 50}, {2 * s, 10 * s, 2 * s, 100}, {2 * s, 10 * s, 2 * s, 0}, {2 * s, 13 * s, 2 * s, 100}} {
		if got := say(c.after, c.line, c.reads); got != c.want {
			t.Errorf("report %d: %d of 100, want %d", i+1, got, c.want)
		}
	}
}

// A machine's own programs come first from the moment on in which that is wanted, and no
// longer from the moment in which it is not: the reads at once go up again.
func TestAPaceTurnsToAnotherManner(t *testing.T) {
	quickPace(t)
	d := &sharedDisk{load: func() (DiskLoad, bool) { return DiskLoad{}, false }}
	d.ask = func() (time.Duration, error) {
		if atomic.LoadInt32(&d.reading) > 0 {
			return 60 * time.Millisecond, nil
		}
		return time.Millisecond, nil
	}
	p := NewReadPace(PaceConfig{Disk: d, Size: 1 << 30, Start: 8})
	defer p.Close()
	quit := make(chan struct{})
	defer close(quit)
	for w := 0; w < 12; w++ {
		go func(w int) {
			for i := 0; ; i++ {
				select {
				case <-quit:
					return
				default:
				}
				p.Begin(int64(w+12*i) << 20)
				d.read()
				p.End(1<<20, 200*time.Microsecond)
			}
		}(w)
	}
	until := func(what string, is func(PaceStats, bool) bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if is(p.Stats(), p.asks()) {
				return
			}
		}
		t.Fatalf("%s: %+v, small reads %v", what, p.Stats(), p.asks())
	}
	until("nobody comes first", func(s PaceStats, asks bool) bool { return s.AtOnce >= 4 && !asks })
	p.SetYield(true)
	until("its programs come first now", func(s PaceStats, asks bool) bool { return s.AtOnce == 1 && asks })
	p.SetYield(false)
	until("no longer", func(s PaceStats, asks bool) bool { return s.AtOnce >= 2 && !asks && s.Share == 1 })
}

// What a pace found with another number of disks it found in the manner of then. It does not
// bring that manner back.
func TestAnotherMannerHoldsWithAnyNumberOfDisks(t *testing.T) {
	p := newReadPace(PaceConfig{Disk: &sharedDisk{}, Size: 1 << 30, Start: 4, Yield: true})
	p.Among(1)
	p.Among(2)
	p.holds, p.doubt = true, true
	p.SetYield(false)
	p.turnTo()
	if p.holds || p.doubt {
		t.Error("what was said of the machine's writes in the other manner still counts")
	}
	p.heeds(time.Now(), &sideLook{known: true, sideHeld: sideHeld{x: 20, on: paceFlow{secs: 1, writes: 50, took: 20 * time.Millisecond}, off: paceFlow{secs: 1, writes: 100, took: time.Millisecond}}})
	if p.gaveWay != 0 {
		t.Error("a look that began in the other manner still counts")
	}
	if p.Among(1); p.c.yield || p.c.others {
		t.Error("one disk again, and the machine's programs come first again")
	}
}
