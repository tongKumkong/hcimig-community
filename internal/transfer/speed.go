package transfer

import (
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/proto"
)

// How a copy goes may change while it runs: a person sets another speed, the
// clock comes to other hours, another copy that shares a limit begins or ends.
// Whoever orders the copy knows (SendOptions.Speed); the copy asks for it all the
// time, and nothing of it is begun anew because of a change.

// Speed is how a copy goes at the moment.
type Speed struct {
	Yield bool         // SendOptions.Yield
	Line  proto.Manner // SendOptions.Line
	// BytesPerSec: SendOptions.LimitBytesPerSec. Reads: no more than that is read
	// either, because the disks come over a network that people need.
	BytesPerSec int64
	Reads       bool
}

// speedEvery: so often the copy asks how it is to go.
var speedEvery = 500 * time.Millisecond

// speedNow keeps what holds now. mu is also held while a pace begins or ends, so
// that none misses a change.
type speedNow struct {
	mu    sync.Mutex
	is    Speed
	paces map[*ReadPace]bool // true: of the machine's own disks; false: of those that a platform hands out
	reads readLimit
	// turns: so often what was found about several disks at once was no longer worth
	// anything (sideJudge.anew; atomic). least: the lowest limit since then, 0: none.
	turns int32
	least int64
}

// next: n holds from now on. was: what held; changed: it is another one. mu held.
func (w *speedNow) next(n Speed) (was Speed, changed bool) {
	was = w.is
	if n == was {
		return was, false
	}
	w.is = n
	if n.Yield != was.Yield || w.least > 0 && (n.BytesPerSec == 0 || n.BytesPerSec >= 2*w.least) {
		// Within its limit no other disk brought anything, or for the machine's own programs
		// it was too much.
		atomic.AddInt32(&w.turns, 1)
		w.least = 0
	}
	if b := n.BytesPerSec; b > 0 && (w.least == 0 || b < w.least) {
		w.least = b
	}
	return was, true
}

// yields: the machine's own programs come first now.
func (w *speedNow) yields() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.is.Yield
}

// takeSpeed: how the pass begins. The options say it from here on, for all that is
// decided once.
func (s *sender) takeSpeed() {
	if s.o.Speed != nil {
		n := s.o.Speed()
		s.o.Yield, s.o.Line, s.o.LimitBytesPerSec, s.now.is = n.Yield, n.Line, n.BytesPerSec, n
	} else {
		s.now.is = Speed{Yield: s.o.Yield, Line: s.o.Line, BytesPerSec: s.o.LimitBytesPerSec}
	}
	s.now.least = s.now.is.BytesPerSec
	s.c.ShareLine(s.now.is.Line, s.now.is.BytesPerSec)
	s.now.reads.set(s.now.is, time.Now())
}

// followSpeed keeps to what is said while the pass runs, until stop.
func (s *sender) followSpeed() (stop func()) {
	if s.o.Speed == nil {
		return func() {}
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(speedEvery)
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-t.C:
				s.goAs(s.o.Speed())
			}
		}
	}()
	return func() {
		close(quit)
		<-done
	}
}

// goAs: the copy goes this way from now on.
func (s *sender) goAs(n Speed) {
	s.now.mu.Lock()
	defer s.now.mu.Unlock()
	was, changed := s.now.next(n)
	if !changed {
		return
	}
	s.c.ShareLine(n.Line, n.BytesPerSec)
	s.now.reads.set(n, time.Now())
	for p, own := range s.now.paces {
		if !own {
			p.SetFull(n.Line == proto.TakeAll)
		} else if n.Yield != was.Yield {
			p.SetYield(n.Yield)
		}
	}
}

// readLimit holds the reading of all disks of a pass to so many bytes a second.
type readLimit struct {
	mu   sync.Mutex
	rate float64 // 0: none
	next time.Time
	// waiting: so many readers wait, the first since from. held: the time in which one did.
	waiting int
	from    time.Time
	held    time.Duration
}

func (l *readLimit) set(n Speed, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	was := l.rate
	if l.rate = 0; n.Reads {
		l.rate = float64(n.BytesPerSec)
	}
	if d := l.next.Sub(now); d > 0 && l.rate > 0 {
		l.next = now.Add(time.Duration(float64(d) * was / l.rate)) // what was read still counts
	}
}

// readBurst: what a reader that comes late may make up for.
const readBurst = 100 * time.Millisecond

// turn: n bytes may be read now, or after a wait.
func (l *readLimit) turn(n int, now time.Time) (wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rate <= 0 {
		return 0
	}
	if d := l.next.Sub(now); d > 0 {
		return d
	}
	if at := now.Add(-readBurst); l.next.Before(at) {
		l.next = at
	}
	l.next = l.next.Add(time.Duration(float64(n) / l.rate * float64(time.Second)))
	return 0
}

// wait returns when n bytes may be read, or the copy is over, and says how long that took.
func (l *readLimit) wait(n int, over func() bool) (took time.Duration) {
	if l == nil {
		return 0
	}
	began := time.Now()
	d := l.turn(n, began)
	if d <= 0 {
		return 0
	}
	l.waits(1, began)
	for d > 0 && !over() {
		if d > speedEvery {
			d = speedEvery // the limit may be another one by then
		}
		time.Sleep(d)
		d = l.turn(n, time.Now())
	}
	now := time.Now()
	l.waits(-1, now)
	return now.Sub(began)
}

func (l *readLimit) waits(by int, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiting == 0 {
		l.from = now
	}
	if l.waiting += by; l.waiting == 0 {
		l.held += now.Sub(l.from)
	}
}

// heldFor: the time in which the limit held a reader up, until now.
func (l *readLimit) heldFor(now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiting > 0 {
		return l.held + now.Sub(l.from)
	}
	return l.held
}
