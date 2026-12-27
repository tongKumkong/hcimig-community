package main

import (
	"testing"
	"time"

	"hcimig/internal/signedin"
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
	p.look(func() (signedin.State, bool) { return signedin.State{People: 2, Idle: 90 * time.Second}, true }, at(0))
	if w := p.word(t0.Add(30 * time.Second)); w == nil || w.People != 2 || w.IdleS != 120 {
		t.Fatalf("%+v", w)
	}
	if w := p.word(t0.Add(time.Hour)); w != nil {
		t.Fatalf("an answer an hour old is quoted: %+v", w)
	}
	p.look(func() (signedin.State, bool) { return signedin.State{People: 1, Idle: -1}, true }, at(time.Hour))
	if w := p.word(t0.Add(time.Hour)); w == nil || w.People != 1 || w.IdleS != -1 {
		t.Fatalf("no time known: %+v", w)
	}
	p.look(func() (signedin.State, bool) { return signedin.State{}, false }, at(time.Hour))
	if w := p.word(t0.Add(time.Hour)); w != nil {
		t.Fatalf("Windows did not say: %+v", w)
	}
}

// So does what others have open in its shared folders. A count that takes long is made
// less often, and is good until the next one is due.
func TestOpenFilesWord(t *testing.T) {
	now := time.Unix(1800000000, 0)
	clock := func() time.Time { return now }
	p, asked := &peopleHere{}, 0
	count := func(o source.OpenFiles, ok bool, took time.Duration) {
		p.count(func() (source.OpenFiles, bool) { asked++; now = now.Add(took); return o, ok }, clock)
	}
	if w := p.files(now); w != nil {
		t.Fatalf("before it was asked: %+v", w)
	}
	count(source.OpenFiles{Files: 12, Computers: 3}, true, 10*time.Millisecond)
	if w := p.files(now); w == nil || w.Files != 12 || w.Computers != 3 {
		t.Fatalf("%+v", w)
	}
	now = now.Add(peopleEvery)
	count(source.OpenFiles{Files: 40000, Computers: 900}, true, time.Second)
	for i := 0; i < 16; i++ { // sixteen minutes: the pause after a count of one second
		now = now.Add(peopleEvery)
		count(source.OpenFiles{}, true, 0)
	}
	if w := p.files(now); asked != 2 || w == nil || w.Files != 40000 {
		t.Fatalf("asked %d times, says %+v", asked, w)
	}
	now = now.Add(peopleEvery)
	if count(source.OpenFiles{}, true, 0); asked != 3 || p.files(now) != nil {
		t.Fatalf("asked %d times, and all are closed: %+v", asked, p.files(now))
	}
	now = now.Add(peopleEvery)
	count(source.OpenFiles{Files: 1}, true, 0)
	if w := p.files(now.Add(time.Hour)); w != nil {
		t.Fatalf("a count an hour old is quoted: %+v", w)
	}
	if count(source.OpenFiles{Files: 5}, false, 0); p.files(now) != nil {
		t.Fatal("this Windows shares nothing, and files are counted")
	}
}

// What was open when the network was shut is in the record, and does not hold the final
// copy up when Windows does not answer.
func TestOpenFilesWhenTheNetworkIsShut(t *testing.T) {
	for want, o := range map[string]source.OpenFiles{
		"": {},
		"when this machine's network was shut, a file in its shared folders could be written to by another computer: one that was being written to at that moment may be damaged":    {Files: 1, Computers: 1},
		"when this machine's network was shut, 12 files in its shared folders could be written to by 3 other computers: one that was being written to at that moment may be damaged": {Files: 12, Computers: 3},
		"when this machine's network was shut, 2 files in its shared folders could be written to by others: one that was being written to at that moment may be damaged":             {Files: 2},
	} {
		if got := openWords(openNow(func() (source.OpenFiles, bool) { return o, true })); got != want {
			t.Errorf("%+v: %q", o, got)
		}
	}
	never := make(chan bool)
	defer close(never)
	begun := time.Now()
	if o := openNow(func() (source.OpenFiles, bool) { <-never; return source.OpenFiles{Files: 1}, true }); o.Files != 0 || time.Since(begun) > 10*time.Second {
		t.Errorf("%+v after %s", o, time.Since(begun))
	}
}
