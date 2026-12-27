package main

// How fast an ordinary copy goes. The manager says it with the order, and again in its answers to
// the reports of the copy (manager/timeshare.go): the copy goes the way that it was told last, with
// the changes of the clock that came with it, also while it does not reach the manager.

import (
	"sync"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// copySpeed is what one copy was told. nil: a final copy, or a manager from before this. These
// keep to what their order says.
type copySpeed struct {
	own bool // it reads the disks of a machine whose programs come first (onProduction)

	mu    sync.Mutex
	said  manager.CopySpeed
	at    time.Time // when it was told: how long ago that is does not change with this machine's clock
	sent  int       // reports, and the last one of them whose answer was taken
	heard int
	lower func() // ends this program's normal priority; nil: it has not got it
	over  bool
}

func newCopySpeed(said *manager.CopySpeed, own bool) *copySpeed {
	s := &copySpeed{own: own, said: *said, at: time.Now()}
	s.now() // its priority holds for the opening of the disks too
	return s
}

// now is the way that the copy goes at this moment (SendOptions.Speed).
func (s *copySpeed) now() transfer.Speed {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.said.At(time.Since(s.at))
	// With nobody to give way to, this program runs at normal priority, as for a final copy.
	switch {
	case w.Full && s.lower == nil && !s.over:
		s.lower = prioNormal("a copy that gives way to nobody")
	case !w.Full && s.lower != nil:
		s.lower()
		s.lower = nil
	}
	n := transfer.Speed{Yield: s.own && !w.Full, Line: proto.GiveWay, BytesPerSec: manager.WireRate(w.Kbps), Reads: w.Reads}
	if w.Full {
		n.Line = proto.TakeAll
	}
	return n
}

// full: the copy gives way to nobody at this moment.
func (s *copySpeed) full() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.said.At(time.Since(s.at)).Full
}

// says puts into a report what the copy keeps to, and gives the report's number.
func (s *copySpeed) says(rep *manager.Report) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.said.At(time.Since(s.at))
	rep.Speed = &w
	s.sent++
	return s.sent
}

// hears takes the answer to report n. An answer that a later one has overtaken is old.
func (s *copySpeed) hears(n int, a *manager.CopySpeed) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n <= s.heard {
		return
	}
	if s.heard = n; a != nil {
		s.said, s.at = *a, time.Now()
	}
}

// end: the copy is over.
func (s *copySpeed) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over = true; s.lower != nil {
		s.lower()
		s.lower = nil
	}
}
