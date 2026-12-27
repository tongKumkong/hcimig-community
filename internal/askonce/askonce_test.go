package askonce

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestASlowPlatformIsAskedLessOften(t *testing.T) {
	for took, want := range map[time.Duration]time.Duration{0: 2, 1: 2, 3: 3, 9: 9, 13: 10, 60: 10} {
		if got := Pause(2*time.Second, took*time.Second); got != want*time.Second {
			t.Errorf("after an answer that took %d s: %s", took, got)
		}
	}
}

func TestOneAnswerForAllWhoAsk(t *testing.T) {
	var a Answers[string]
	ctx, n := context.Background(), 0
	get := func(rule Rule) string {
		v, err := a.Get(ctx, "list?x=1", rule, 0, func() (string, error) { n++; return fmt.Sprint("answer ", n), nil })
		if err != nil {
			t.Error(err)
		}
		return v
	}
	older := func(d time.Duration) { a.all["list?x=1"].asked = a.all["list?x=1"].asked.Add(-d) }
	for _, c := range []struct {
		what string
		rule Rule
		want string
		then func()
	}{
		{"the first", Lists, "answer 1", nil},
		{"the next", Lists, "answer 1", func() { older(20 * time.Second) }},
		{"later", Lists, "answer 1", nil},
		{"later, for the room", Room, "answer 2", func() { older(5 * time.Second) }},
		{"the room, a moment ago", Room, "answer 2", nil},
		{"asked for anew", Anew, "answer 3", nil},
		{"in a check that began before", Since(time.Now().Add(-time.Minute)), "answer 3", func() { older(2 * time.Minute) }},
		{"in one that began after it", Since(time.Now().Add(-time.Minute)), "answer 4", nil},
		{"which serves the others", Lists, "answer 4", func() { older(2 * time.Minute) }},
		{"a minute later", Lists, "answer 5", func() { older(2 * time.Minute); a.all["list?x=1"].took = 15 * time.Second }},
		{"of a slow platform", Lists, "answer 5", func() {
			if a.Old("other", time.Now()) || !a.Old("list", time.Now()) || a.Old("", time.Now()) {
				t.Error("which answers are old")
			}
		}},
		{"after a change", Lists, "answer 6", nil},
	} {
		if got := get(c.rule); got != c.want {
			t.Errorf("%s: %s, not %s", c.what, got, c.want)
		}
		if c.then != nil {
			c.then()
		}
	}
}

// Many come while the platform is asked. An answer that was asked for before a change does not
// serve who comes after it, and no failure is waited for twice.
func TestWhoComesWhileItIsAsked(t *testing.T) {
	type said struct {
		v   int
		err error
	}
	var a Answers[int]
	var mu sync.Mutex
	asked, answer := make(chan struct{}, 9), make(chan said)
	n := 0
	ask := func() (int, error) {
		mu.Lock()
		n++
		mu.Unlock()
		asked <- struct{}{}
		s := <-answer
		return s.v, s.err
	}
	got := make(chan said, 9)
	come := func(ctx context.Context, patience time.Duration) {
		go func() {
			v, err := a.Get(ctx, "k", Lists, patience, ask)
			got <- said{v, err}
		}()
	}
	waiting := func(want int) { // all but the one who asks are at the turn, or on their way to it
		time.Sleep(time.Duration(want) * 5 * time.Millisecond)
	}
	bg := context.Background()

	come(bg, 0)
	<-asked
	for i := 0; i < 5; i++ {
		come(bg, 0)
	}
	waiting(5)
	answer <- said{v: 7}
	for i := 0; i < 6; i++ {
		if s := <-got; s != (said{v: 7}) {
			t.Errorf("%+v", s)
		}
	}
	if n != 1 {
		t.Errorf("asked %d times", n)
	}

	// Changed while it was asked: who asked gets the answer, the next one asks again.
	a.Old("", time.Now())
	come(bg, 0)
	<-asked
	a.Old("", time.Now())
	answer <- said{v: 8}
	if s := <-got; s.v != 8 {
		t.Errorf("%+v", s)
	}
	come(bg, 0)
	<-asked
	answer <- said{v: 9}
	if s := <-got; s.v != 9 {
		t.Errorf("after the change: %+v", s)
	}

	// The platform is silent: one waits for it, and the one with more patience once more.
	a.Old("", time.Now())
	silent := errors.New("no answer")
	come(bg, time.Minute)
	<-asked
	come(bg, 0)
	come(bg, time.Minute)
	come(bg, time.Hour)
	waiting(3)
	answer <- said{err: silent}
	<-asked
	answer <- said{v: 10}
	failed, fine := 0, 0
	for i := 0; i < 4; i++ {
		if s := <-got; s.err == silent {
			failed++
		} else if s.v == 10 {
			fine++
		}
	}
	if failed < 1 || fine < 1 || failed+fine != 4 {
		t.Errorf("%d failed and %d got the answer", failed, fine)
	}

	// Nobody waits longer than his own time, and its end is nobody else's failure.
	a.Old("", time.Now())
	short, end := context.WithCancel(bg)
	come(short, 0)
	<-asked
	other, stop := context.WithCancel(bg)
	come(other, 0)
	stop()
	if s := <-got; s.err != context.Canceled {
		t.Errorf("%+v", s)
	}
	come(bg, 0)
	waiting(1)
	end()
	answer <- said{err: context.Canceled}
	if s := <-got; s.err == nil {
		t.Errorf("%+v", s)
	}
	<-asked
	answer <- said{v: 11}
	if s := <-got; s.v != 11 {
		t.Errorf("%+v", s)
	}
}

// Not much is lost after the end of a shutdown, however long it took, and one that takes an
// hour is not asked for every half second of it.
func TestTheEndOfAShutdownIsSeenSoon(t *testing.T) {
	const least, most = 500 * time.Millisecond, 2 * time.Second
	for _, c := range []struct {
		takes, late time.Duration
		looks       int
	}{
		{3 * time.Second, least, 7},
		{10 * time.Second, 700 * time.Millisecond, 21},
		{30 * time.Second, 2 * time.Second, 39},
		{time.Hour, 2 * time.Second, 1830},
	} {
		at, looks := time.Duration(0), 1
		for ; at < c.takes; looks++ {
			at += Ending(at, least, most, 20*time.Millisecond)
		}
		if at-c.takes > c.late || looks > c.looks {
			t.Errorf("a guest that takes %v: seen %v later, with %d looks", c.takes, at-c.takes, looks)
		}
	}
	for took, want := range map[time.Duration]time.Duration{time.Second: time.Second, time.Minute: most} {
		if got := Ending(3*time.Second, least, most, took); got != want {
			t.Errorf("a platform that needs %v for an answer is asked again after %v", took, got)
		}
	}
}
