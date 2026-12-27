package transfer

// The sender's side of ReadPace: which disks are read by one, with how many
// reads at once a copy begins, and what the record says of it.

import (
	"fmt"
	"sync"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// paceKept: how many reads at once each disk of this machine took in the last
// copy of this process, so that the next one, which often reads little, does
// not begin at the bottom again.
var paceKept sync.Map // paceKey -> int

type paceKey struct {
	path string
	size int64
}

// startPace starts the pace of a disk that the machine's own programs use too
// (SharedDisk), or that a platform hands out (SharedStorage); any other source
// has a way of its own. It returns what ends it.
func (s *sender) startPace(sd *sendDisk) func() {
	d, own := sd.src.(SharedDisk)
	_, through := sd.src.(SharedStorage)
	s.now.mu.Lock()
	defer s.now.mu.Unlock()
	yield := s.now.is.Yield
	if !own && !through || s.workers && !yield && s.o.Speed == nil {
		return func() {}
	}
	key := paceKey{sd.src.Info().Path, sd.size}
	was := 0
	if v, ok := paceKept.Load(key); ok {
		was = v.(int)
	}
	o := PaceConfig{Disk: d, Size: sd.size, Start: s.o.Workers, Yield: yield && own, Watched: s.disks.watched, Through: !own,
		Full: s.o.Speed != nil && s.now.is.Line == proto.TakeAll, Say: func(first bool, msg string, f map[string]interface{}) {
			f["disk"] = sd.idx
			lvl := trace.Debug
			if first {
				lvl = trace.Info
				msg += s.hoursAt(sd, f)
			}
			sd.span.Event(lvl, msg, f)
		}}
	if o.Through {
		o.Start = 2
	}
	if s.workers {
		o.Most = s.o.Workers // chosen by hand
	}
	switch {
	case o.Yield:
		o.Start = was / 2 // the machine may be busier now
	case was > o.Start:
		o.Start = was
	}
	p := NewReadPace(o)
	if s.now.paces == nil {
		s.now.paces = map[*ReadPace]bool{}
	}
	s.now.paces[p] = own
	sd.mu.Lock()
	sd.pace = p
	if sd.fail != nil {
		p.Release()
	}
	p.Aside(sd.at == sideWaits) // it may have lost its place by now
	sd.mu.Unlock()
	return func() {
		s.now.mu.Lock()
		delete(s.now.paces, p)
		s.now.mu.Unlock()
		p.Close()
		if st := p.Stats(); st.Views > 0 {
			paceKept.Store(key, st.AtOnce)
		}
	}
}

// hoursAt says how long the rest of a disk takes at the speed that f names (mb_per_s),
// when that is long enough to matter to a person.
func (s *sender) hoursAt(sd *sendDisk, f map[string]interface{}) string {
	mb, _ := f["mb_per_s"].(float64)
	at := get(&sd.scan)
	left, ok := s.readLeft(sd, at)
	if !ok {
		left = get(&sd.plan) - at
	}
	if mb <= 0 || float64(left)/mb/1e6 < 600 {
		return ""
	}
	m := int(float64(left) / mb / 1e6 / 60)
	f["minutes_left"] = m
	return fmt.Sprintf(". At this speed the rest of the disk takes about %d h %02d min", m/60, m%60)
}

// readTurns is readFull at the pace of the disk: in one piece or in several,
// each when its turn has come. failed are the unreadable places; an error with
// none: the pass ended, or a strict source did not answer.
func (sd *sendDisk) readTurns(p []byte, off int64) (failed []int64, err error) {
	add(&sd.tTurn, int64(sd.limit.wait(len(p), func() bool { return sd.failed() != nil })))
	for len(p) > 0 {
		t0 := time.Now()
		n := sd.pace.Begin(off)
		add(&sd.tTurn, int64(time.Since(t0)))
		if n > len(p) {
			n = len(p)
		}
		if err := sd.failed(); err != nil {
			sd.pace.End(0, 0)
			return nil, err
		}
		t0 = time.Now()
		sd.open.asked()
		bad, err := readFull(sd.src, p[:n], off, sd.size, sd.strict)
		sd.readBack()
		took := time.Since(t0)
		sd.pace.End(n, took)
		if err == nil && sd.pace.through() && !IsZero(p[:n]) {
			sd.pace.Took(took)
		}
		add(&sd.tRead, int64(took))
		if err != nil {
			return nil, err
		}
		failed = append(failed, bad...)
		p, off = p[n:], off+int64(n)
	}
	return failed, nil
}

func (sd *sendDisk) paceStats() PaceStats {
	sd.mu.Lock()
	defer sd.mu.Unlock()
	return sd.pace.Stats()
}
