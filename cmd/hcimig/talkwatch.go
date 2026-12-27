package main

import (
	"math/rand"
	"sync"
	"time"

	"hcimig/internal/sockets"
)

// talkWatch notes which machines are connected to this one, and which ones it calls,
// hour by hour and for as long as the manager asks for it (manager/talks.go). An hour
// that is over goes with a poll of the ten minutes after it, each machine at a time of
// its own: a manager may have thousands of them. The last two days wait for a manager
// that is away.
//
// One reading of the system's tables takes 7 ms of one processor on a small server and
// 0.2 s with 50,000 connections (measured, 2026-12-26). The pause after it is
// talkShare times as long, and a minute at least.
type talkWatch struct {
	now  func() time.Time
	read func(*sockets.Tally)
	late time.Duration // so long after its end an hour goes to the manager

	// Only of the goroutine that reads:
	sum   sockets.Tally
	hour  time.Time     // the hour that is being added up
	since time.Time     // from when on it was watched without a gap
	last  time.Time     // the last reading; zero: none
	pause time.Duration // after it

	mu    sync.Mutex
	asked bool
	over  []talkHour // the hours that the manager does not have yet, the oldest first
}

type talkHour struct {
	began time.Time
	talks *sockets.Talks
}

const (
	talkShare = 1000
	talkHours = 48 // so many wait
	talkUsers = 4000
	talkCalls = 1000
	// talkGap: a reading that comes so much later than planned means that the machine
	// stood still. talkWhole: an hour counts when it was watched from its first
	// quarter on: of half an hour nobody knows who was there in the other half.
	talkGap   = 5 * time.Minute
	talkWhole = 15 * time.Minute
)

func watchTalks() *talkWatch {
	w := &talkWatch{now: time.Now, read: (*sockets.Tally).Read, late: time.Duration(rand.Int63n(int64(10 * time.Minute)))}
	go func() {
		for {
			time.Sleep(w.step())
		}
	}()
	return w
}

// step makes a reading, where one is wanted, and says how long to wait for the next.
func (w *talkWatch) step() time.Duration {
	w.mu.Lock()
	asked := w.asked
	w.mu.Unlock()
	if !asked {
		w.sum.Fresh()
		w.hour, w.last = time.Time{}, time.Time{}
		return time.Minute
	}
	now := w.now()
	if w.last.IsZero() || now.Sub(w.last) > w.pause+talkGap {
		w.since = now
	}
	if hour := now.UTC().Truncate(time.Hour); !hour.Equal(w.hour) {
		if !w.hour.IsZero() && w.since.Sub(w.hour) <= talkWhole {
			w.keep()
		}
		w.sum.Fresh()
		w.hour = hour
	}
	w.read(&w.sum)
	w.last, w.pause = now, talkShare*w.now().Sub(now)
	if w.pause < time.Minute {
		w.pause = time.Minute
	}
	if w.pause > time.Hour {
		w.pause = time.Hour
	}
	return w.pause
}

func (w *talkWatch) keep() {
	t, _, _ := w.sum.Talks(talkUsers, talkCalls)
	if t == nil {
		t = &sockets.Talks{} // nobody was there: that is worth knowing too
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.over = append(w.over, talkHour{w.hour, t}); len(w.over) > talkHours {
		w.over = w.over[1:]
	}
}

// word: the oldest hour that the manager does not have (nil: none), and what to call
// when it has it.
func (w *talkWatch) word(now time.Time) (*sockets.Talks, func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.over) == 0 || now.Sub(w.over[0].began) < time.Hour+w.late {
		return nil, nil
	}
	h := w.over[0]
	t := *h.talks
	t.AgoS = int64(now.Sub(h.began) / time.Second)
	return &t, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if len(w.over) > 0 && w.over[0].talks == h.talks {
			w.over = w.over[1:]
		}
	}
}

// wanted takes the manager's word, which stands in every answer to a poll. An older
// manager says nothing, and nothing is read for it.
func (w *talkWatch) wanted(yes bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.asked = yes; !yes {
		w.over = nil
	}
}
