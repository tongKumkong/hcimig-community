package main

import (
	"testing"
	"time"

	"hcimig/internal/source"
)

// The poll says who is signed in as last asked, with the time gone since; a
// Windows that does not answer any more is not quoted.
func TestSignedInWord(t *testing.T) {
	t0 := time.Unix(1800000000, 0)
	at := func(d time.Duration) func() time.Time { return func() time.Time { return t0.Add(d) } }
	p := &peopleHere{}
	if w := p.word(t0); w != nil {
		t.Fatalf("before it was asked: %+v", w)
	}
	p.look(func() (source.SignedIn, bool) { return source.SignedIn{People: 2, Idle: 90 * time.Second}, true }, at(0))
	if w := p.word(t0.Add(30 * time.Second)); w == nil || w.People != 2 || w.IdleS != 120 {
		t.Fatalf("%+v", w)
	}
	if w := p.word(t0.Add(time.Hour)); w != nil {
		t.Fatalf("an answer an hour old is quoted: %+v", w)
	}
	p.look(func() (source.SignedIn, bool) { return source.SignedIn{People: 1, Idle: -1}, true }, at(time.Hour))
	if w := p.word(t0.Add(time.Hour)); w == nil || w.People != 1 || w.IdleS != -1 {
		t.Fatalf("no time known: %+v", w)
	}
	p.look(func() (source.SignedIn, bool) { return source.SignedIn{}, false }, at(time.Hour))
	if w := p.word(t0.Add(time.Hour)); w != nil {
		t.Fatalf("Windows did not say: %+v", w)
	}
}
