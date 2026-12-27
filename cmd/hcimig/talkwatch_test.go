package main

import (
	"testing"
	"time"

	"hcimig/internal/sockets"
)

// An hour that was watched whole goes to the manager with the next poll, until it has
// it; nothing is read before the manager asks, and nothing is said of an hour in which
// this machine stood still, or of which only the end was seen.
func TestTalkWatch(t *testing.T) {
	now := time.Date(2026, 12, 21, 7, 40, 30, 0, time.UTC)
	reads, takes := 0, time.Duration(0)
	w := &talkWatch{now: func() time.Time { return now }, read: func(*sockets.Tally) { reads++; now = now.Add(takes) }}
	run := func(until string) {
		t.Helper()
		end, err := time.Parse("2006-01-02 15:04", "2026-12-"+until)
		if err != nil {
			t.Fatal(err)
		}
		for now.Before(end) {
			now = now.Add(w.step())
		}
	}
	waiting := func() (l []string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, h := range w.over {
			l = append(l, h.began.Format("02 15h"))
		}
		return l
	}
	is := func(what string, want ...string) {
		t.Helper()
		got := waiting()
		same := len(got) == len(want)
		for i := range want {
			same = same && got[i] == want[i]
		}
		if !same {
			t.Fatalf("%s: %v, want %v", what, got, want)
		}
	}
	run("21 07:45")
	if s, _ := w.word(now); s != nil || reads != 0 {
		t.Fatalf("read %d times before anybody asked", reads)
	}
	w.wanted(true)
	run("21 09:05")
	is("the hour of which only the end was seen does not count", "21 08h")
	if reads < 75 || reads > 85 {
		t.Errorf("%d readings in 80 minutes, want one a minute", reads)
	}
	s, said := w.word(now)
	if s == nil || s.AgoS < 3890 || s.AgoS > 3990 {
		t.Fatalf("%+v", s)
	}
	run("21 10:05") // the poll that carried it failed
	is("it waits", "21 08h", "21 09h")
	said()
	said() // (the same word twice takes nothing else away)
	is("the manager has it", "21 09h")
	now = now.Add(2 * time.Hour) // the machine was suspended from 10:05 to 12:05
	run("21 13:05")
	is("not an hour with a gap in it", "21 09h", "21 12h")
	run("21 13:20")
	now = now.Add(20 * time.Minute)
	run("21 15:05")
	is("nor one that was watched from its middle on", "21 09h", "21 12h", "21 14h")
	// Where a reading takes long, there are fewer; the hours still count.
	reads, takes = 0, 2*time.Second
	run("21 20:59")
	if reads > 12 {
		t.Errorf("%d readings of 2 s each in six hours", reads)
	}
	is("rare readings", "21 09h", "21 12h", "21 14h", "21 15h", "21 16h", "21 17h", "21 18h", "21 19h")
	takes = 0
	run("24 12:00")
	if n := len(waiting()); n != talkHours {
		t.Errorf("%d hours wait for a manager that is away", n)
	}
	w.wanted(false)
	is("the manager wants nothing any more")
	w.step()
	w.wanted(true)
	run("24 13:05")
	is("asked again", "24 12h")
}
