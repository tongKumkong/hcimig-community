package proto

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeLink is a link and the kernel's side of a connection over it.
type fakeLink struct {
	t       time.Time
	in      linkInfo
	name    string
	listed  bool
	cubic   float64 // MB/s that get through
	bbr     float64
	loss    int64 // packets lost of 10,000
	queue   time.Duration
	bufNeed int // below this the send buffer holds it up
	noForce bool
	named   []string // what was set, in order
}

func (f *fakeLink) info() (linkInfo, bool) { return f.in, true }
func (f *fakeLink) control() string        { return f.name }
func (f *fakeLink) setControl(n string) error {
	f.name = n
	f.named = append(f.named, n)
	return nil
}
func (f *fakeLink) offers(n string) bool { return f.listed && n == "bbr" }
func (f *fakeLink) setBuffer(n int) error {
	if f.noForce {
		return errors.New("operation not permitted")
	}
	f.in.buf = n
	return nil
}

// run lets d pass while the copy sends for share of the time; what the
// tuner said comes back.
func (f *fakeLink) run(l *LinkTuner, d time.Duration, share float64) (said []string) {
	sent := l.sent
	for ; d > 0; d -= 2 * time.Second {
		f.t = f.t.Add(2 * time.Second)
		rate := f.cubic
		if f.name == "bbr" {
			rate = f.bbr
		}
		if f.in.buf < f.bufNeed {
			rate = rate * float64(f.in.buf) / float64(f.bufNeed)
			f.in.short += time.Duration(share * 1.8 * float64(time.Second))
		}
		n := int64(rate * 1e6 * 2 * share)
		f.in.acked += n
		f.in.segs += n / 1448
		f.in.lost += n / 1448 * f.loss / 10000
		f.in.busy += time.Duration(share * 2 * float64(time.Second))
		f.in.rtt = f.in.best + f.queue
		sent += time.Duration(share * 8 * float64(time.Second)) // four workers
		if s := l.Step(sent); s != "" {
			said = append(said, s)
		}
	}
	return said
}

func newFakeLink() (*fakeLink, *LinkTuner) {
	f := &fakeLink{t: time.Unix(1e9, 0), name: "cubic", listed: true, cubic: 3, bbr: 100, loss: 30, in: linkInfo{best: 9 * time.Millisecond, buf: 4 << 20}}
	return f, &LinkTuner{k: f, now: func() time.Time { return f.t }}
}

// A link that loses packets: a copy crawled at 3 MB/s where 100 fit.
func TestLossyLinkGoesByBBR(t *testing.T) {
	f, l := newFakeLink()
	said := f.run(l, time.Minute, 1)
	if f.name != "bbr" || len(said) != 2 || !strings.Contains(said[0], "BBR is tried in place of cubic") || !strings.Contains(said[1], "100.0 MB/s get through (3.0 with cubic)") {
		t.Fatalf("%s, said %q", f.name, said)
	}
	slow, sl := newFakeLink() // so slow that one decimal would be 0
	slow.cubic, slow.bbr, slow.loss = 0.03, 0.2, 5000
	if said := slow.run(sl, time.Minute, 1); len(said) != 2 || !strings.Contains(said[0], ", 0.03 MB/s get through") || !strings.Contains(said[1], "0.2 MB/s get through (0.03 with cubic)") {
		t.Errorf("a slow link: %q", said)
	}
	if said = f.run(l, time.Hour, 1); len(said) != 0 || len(f.named) != 1 {
		t.Fatalf("kept, and then: %q %v", said, f.named)
	}
}

// BBR was kept, and later less gets through than with what was there before:
// it is given up, and tried again after a while. A time with little to send
// says nothing about it.
func TestBBRIsGivenUpWhenItNoLongerHelps(t *testing.T) {
	f, l := newFakeLink()
	f.run(l, time.Minute, 1)
	f.bbr = 0.8
	if f.run(l, 10*time.Minute, 0.3); f.name != "bbr" {
		t.Fatal("given up for a time without much to send")
	}
	if said := f.run(l, 30*time.Second, 1); f.name != "cubic" || len(said) != 1 || !strings.Contains(said[0], "no longer") || !strings.Contains(said[0], "0.8 MB/s, 3.0 with cubic") {
		t.Fatalf("%s, said %q", f.name, said)
	}
	f.bbr = 100
	if f.run(l, 9*time.Minute, 1); f.name != "cubic" {
		t.Fatal("tried again at once")
	}
	if f.run(l, 2*time.Minute, 1); f.name != "bbr" {
		t.Fatal("not tried again")
	}
	// One slow window between good ones is no reason.
	for i := 0; i < 20; i++ {
		f.bbr = 1
		f.run(l, 6*time.Second, 1)
		f.bbr = 100
		f.run(l, 12*time.Second, 1)
	}
	if f.name != "bbr" {
		t.Fatal("given up for single slow moments")
	}
}

func TestBBRIsNotUsedWhereItMustNot(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *fakeLink)
		share  float64
	}{
		"not there: naming it could load a module": {func(f *fakeLink) { f.listed = false }, 1},
		"no loss":                        {func(f *fakeLink) { f.loss = 0 }, 1},
		"a full link: a queue builds up": {func(f *fakeLink) { f.queue = 20 * time.Millisecond }, 1},
		"sending is not the slow part":   {func(*fakeLink) {}, 0.3},
		"already chosen by the system":   {func(f *fakeLink) { f.name = "bbr" }, 1},
	} {
		f, l := newFakeLink()
		c.change(f)
		if f.run(l, 10*time.Minute, c.share); len(f.named) != 0 {
			t.Errorf("%s: %v was set", name, f.named)
		}
	}
}

// A link that is slow in itself: the trial is taken back, and the pauses
// between two trials grow.
func TestATrialThatBringsNothingIsTakenBack(t *testing.T) {
	f, l := newFakeLink()
	f.cubic, f.bbr = 10, 11
	said := f.run(l, time.Minute, 1)
	if f.name != "cubic" || len(said) != 2 || !strings.Contains(said[1], "11.0 MB/s, 10.0 with cubic before): cubic is used again") {
		t.Fatalf("%s, said %q", f.name, said)
	}
	f.run(l, 6*time.Hour, 1)
	if n := len(f.named); f.name != "cubic" || n < 6 || n > 12 {
		t.Fatalf("set %d times in six hours: %v", n, f.named)
	}
	// Nothing to send during a trial says nothing about it: it goes on
	// until there is, but not for ever.
	f, l = newFakeLink()
	f.run(l, 10*time.Second, 1)
	if f.name != "bbr" {
		t.Fatal("no trial")
	}
	if f.run(l, 20*time.Second, 0); f.name != "bbr" {
		t.Fatal("a trial was judged by a time without anything to send")
	}
	if f.run(l, time.Minute, 0); f.name != "cubic" {
		t.Fatal("a trial without an end")
	}
}

// A long way: the send buffer grows while the kernel says that it holds the
// connection up, and no further.
func TestTheSendBufferGrowsOnALongWay(t *testing.T) {
	f, l := newFakeLink()
	f.loss, f.bufNeed, f.in.best = 0, 13<<20, 100*time.Millisecond
	if said := f.run(l, 5*time.Minute, 1); f.in.buf != 16<<20 || len(said) != 2 {
		t.Fatalf("buffer %d MiB, said %q", f.in.buf>>20, said)
	}
	f, l = newFakeLink()
	f.loss, f.bufNeed = 0, 1<<30
	if f.run(l, 10*time.Minute, 1); f.in.buf != linkBufMax {
		t.Fatalf("buffer %d MiB", f.in.buf>>20)
	}
	f, l = newFakeLink()
	f.loss, f.bufNeed, f.noForce = 0, 1<<30, true
	if said := f.run(l, 10*time.Minute, 1); f.in.buf != 4<<20 || len(said) != 0 {
		t.Fatalf("not allowed: buffer %d MiB, said %q", f.in.buf>>20, said)
	}
	var none *LinkTuner
	none.Step(time.Second) // a system that says nothing
}
