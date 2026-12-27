package main

import (
	"sync"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/signedin"
	"hcimig/internal/source"
)

// peopleHere is the last word of this Windows on who works with it: who is signed
// in to it, and what other machines have open in its shared folders. It is asked
// beside the polls, once a minute: a Windows that takes its time to answer holds
// no poll up.
type peopleHere struct {
	mu   sync.Mutex
	at   time.Time // zero: it has not said anything
	s    signedin.State
	open source.OpenFiles // counted when "next" was set; none: it did not say
	next time.Time        // when they are counted again
}

const (
	peopleEvery = time.Minute
	// openShare: the pause between two counts of the open files is at least so many
	// times as long as one took (a second, with a hundred thousand open).
	openShare = 1000
)

func (p *peopleHere) look(ask func() (signedin.State, bool), now func() time.Time) {
	s, ok := ask()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at = (time.Time{}); ok {
		p.at, p.s = now(), s
	}
}

func (p *peopleHere) count(ask func() (source.OpenFiles, bool), now func() time.Time) {
	begun := now()
	if begun.Before(p.next) {
		return
	}
	open, ok := ask()
	end := now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open = (source.OpenFiles{}); ok {
		p.open = open
	}
	p.next = end.Add(openShare * end.Sub(begun))
}

// files is what the next poll says of the open files; nil: none are open, or it is not known.
func (p *peopleHere) files(now time.Time) *manager.OpenFiles {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open.Files == 0 || now.Sub(p.next) > 5*peopleEvery {
		return nil
	}
	return &manager.OpenFiles{Files: p.open.Files, Computers: p.open.Computers}
}

// word is what the next poll says of who is signed in; nil: nothing.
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
func watchPeople() *peopleHere {
	p := &peopleHere{}
	go func() {
		for {
			p.look(signedin.Now, time.Now)
			p.count(source.OpenFilesNow, time.Now)
			time.Sleep(peopleEvery)
		}
	}()
	return p
}
