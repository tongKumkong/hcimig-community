package main

import (
	"sync"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/source"
)

// peopleHere is the last word of this Windows on who is signed in to it. It is
// asked beside the polls, once a minute: a Windows that takes its time to
// answer holds no poll up.
type peopleHere struct {
	mu sync.Mutex
	at time.Time // zero: it has not said anything
	s  source.SignedIn
}

const peopleEvery = time.Minute

func (p *peopleHere) look(ask func() (source.SignedIn, bool), now func() time.Time) {
	s, ok := ask()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at = (time.Time{}); ok {
		p.at, p.s = now(), s
	}
}

// word is what the next poll says of it; nil: nothing.
func (p *peopleHere) word(now time.Time) *manager.SignedIn {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() || now.Sub(p.at) > 5*peopleEvery {
		return nil // too old to say who is there now
	}
	w := &manager.SignedIn{People: p.s.People, IdleS: -1}
	if p.s.Idle >= 0 {
		w.IdleS = int64((p.s.Idle + now.Sub(p.at)) / time.Second)
	}
	return w
}

// watchPeople asks for as long as this program runs.
func watchPeople() func() *manager.SignedIn {
	p := &peopleHere{}
	go func() {
		for {
			p.look(source.SignedInNow, time.Now)
			time.Sleep(peopleEvery)
		}
	}()
	return func() *manager.SignedIn { return p.word(time.Now()) }
}
