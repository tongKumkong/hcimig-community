// Package askonce lets all who ask a platform the same question share its answer. A hundred
// new VMs on one platform are a hundred creations that ask for the same datastores, networks
// and images, at 1 to 3 s each (HCI and SCP 6.12). Pause is for those who have to ask again.
package askonce

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Rule says whether an answer still serves: how old it is, and how long the platform took to
// give it.
type Rule func(age, took time.Duration) bool

// How long an answer serves by Lists and by Room (variables for the tests).
var ListsFor, RoomFor = time.Minute, 10 * time.Second

// Lists is for what seldom changes. On a slow platform an answer serves ten times as long as
// it took.
func Lists(age, took time.Duration) bool { return age < ListsFor || age < 10*took }

// Room is for the room that is left. It decides whether a VM is made at all, while copies fill
// the datastore and other VMs the nodes: only an answer as good as new serves.
func Room(age, _ time.Duration) bool { return age < RoomFor }

// Anew has the platform asked, and the others get that answer.
func Anew(_, _ time.Duration) bool { return false }

// Since is for a check as a whole: nothing it says is older than the check, and each thing is
// asked for once in it.
func Since(began time.Time) Rule {
	return func(age, _ time.Duration) bool { return age < time.Since(began) }
}

// Pause is how long a loop waits before it asks again whether an order is through: least, or as
// long as the last answer took. A platform that is slow has half its time for others then. At
// most five times least: somebody waits for the end of that order, often with a source off.
func Pause(least, took time.Duration) time.Duration {
	switch {
	case took < least:
		return least
	case took > 5*least:
		return 5 * least
	}
	return took
}

// Ending is how long a loop waits before it asks again whether something has ended that takes
// seconds or an hour, a guest's shutdown for one: a sixteenth of the time it has taken, so
// that not much more than that is lost after its end, and nobody is asked every half second
// for an hour. Between least and most, and as long as the last answer took.
func Ending(gone, least, most, took time.Duration) time.Duration {
	p := gone / 16
	if p < took {
		p = took
	}
	switch {
	case p < least:
		return least
	case p > most:
		return most
	}
	return p
}

// Answers are what one platform told one account. The zero value is ready. An answer is
// shared: nobody changes it.
type Answers[T any] struct {
	mu  sync.Mutex
	all map[string]*answer[T]
}

type answer[T any] struct {
	turn chan struct{} // whose word is in it asks the platform; the others wait for that

	there bool
	value T
	asked time.Time
	took  time.Duration
	since time.Time // an answer to a question asked before then is old

	// The last failure, for those who waited for it: they do not wait as long once more.
	err      error
	failed   time.Time
	patience time.Duration
}

// Get gives the answer to the question key: one from before when rule lets it, else that of
// ask. patience: for how long ask asks again while the platform is silent.
func (a *Answers[T]) Get(ctx context.Context, key string, rule Rule, patience time.Duration, ask func() (T, error)) (T, error) {
	came := time.Now()
	var none T
	a.mu.Lock()
	e := a.all[key]
	if e == nil {
		if a.all == nil {
			a.all = map[string]*answer[T]{}
		}
		e = &answer[T]{turn: make(chan struct{}, 1)}
		a.all[key] = e
	}
	serves := func() bool { return e.there && rule(time.Since(e.asked)-e.took, e.took) }
	if serves() {
		defer a.mu.Unlock()
		return e.value, nil
	}
	a.mu.Unlock()
	select {
	case e.turn <- struct{}{}:
	case <-ctx.Done():
		return none, ctx.Err()
	}
	defer func() { <-e.turn }()
	a.mu.Lock()
	if serves() || e.there && e.asked.After(came) {
		defer a.mu.Unlock()
		return e.value, nil
	}
	if e.err != nil && e.failed.After(came) && e.patience >= patience {
		defer a.mu.Unlock()
		return none, e.err
	}
	a.mu.Unlock()
	asked := time.Now()
	v, err := ask()
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case err == nil:
		e.there, e.value, e.asked, e.took, e.err = !asked.Before(e.since), v, asked, time.Since(asked), nil
	case ctx.Err() == nil: // else it is the end of this one's time, not the platform's word
		e.err, e.failed, e.patience = err, time.Now(), patience
	}
	return v, err
}

// Old drops the answers to questions that begin so ("" = all) and were asked before then. It
// says whether there were any.
func (a *Answers[T]) Old(begin string, then time.Time) (some bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, e := range a.all {
		if !strings.HasPrefix(k, begin) {
			continue
		}
		some = some || e.there && e.asked.Before(then)
		e.there = e.there && !e.asked.Before(then)
		if e.since.Before(then) {
			e.since = then
		}
	}
	return some
}
