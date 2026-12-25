package source

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/transfer"
)

// A shadow copy service that does not answer.
//
// Nearly every call of a shadow copy session goes to another program, the
// service "Volume Shadow Copy", and waits for its answer for ever. Until
// 2026-12-24 so did a copy. While it was being opened a person could stop it,
// and the agent was free ten minutes later. At the end of a final copy nobody
// could: the new VM was adapted, the agent never said that the copy was over,
// and the services stopped for it stayed off until the agent was ended by hand.
//
// Now each call has a limit. One that passes it is left to its thread, and the
// whole session with it: when it does come back, the thread gives up what it
// holds and ends. Until then the service is asked nothing more, and a copy goes
// on as on a machine that gives no shadow copies.

// First values.
const (
	// shadowCallMost: a call that does nothing that grows with the machine; the
	// first one starts the service.
	shadowCallMost = 3 * time.Minute
	// shadowWorkMost: a shadow copy made through WMI, or shadow copies deleted
	// with all the room they took. Longer, because the next copy that finds the
	// service still at it gets no shadow copy.
	shadowWorkMost = 10 * time.Minute
)

// errNoAnswer: the service did not answer within after (0: it still owes the
// answer to an earlier call).
type errNoAnswer struct{ after time.Duration }

func (e *errNoAnswer) Error() string {
	if e.after == 0 {
		return "Windows' shadow copy service has still not answered an earlier call of hcimig"
	}
	return fmt.Sprintf("Windows' shadow copy service did not answer within %s", e.after)
}

func noAnswer(err error) bool {
	var e *errNoAnswer
	return errors.As(err, &e)
}

// shadowOwed: calls that were given up and have not come back.
var shadowOwed atomic.Int32

// shadowAnswers: why the service is not asked anything now (nil: it is).
func shadowAnswers() error {
	if shadowOwed.Load() > 0 {
		return &errNoAnswer{}
	}
	return nil
}

// awaitAnswer waits for what comes back, at most this long.
func awaitAnswer[T any](back <-chan T, most time.Duration) (a T, err error) {
	t := time.NewTimer(most)
	defer t.Stop()
	select {
	case a = <-back:
		return a, nil
	case <-t.C:
	}
	shadowOwed.Add(1)
	go func() {
		<-back
		shadowOwed.Add(-1)
	}()
	return a, &errNoAnswer{most}
}

// shadowThread is the caller's side of the one thread that makes the calls of
// a session.
type shadowThread struct {
	calls  chan func()
	done   chan struct{} // closed when the thread has let everything go
	lost   error         // a call did not come back: the thread is still in it
	closed bool
}

func newShadowThread() shadowThread {
	return shadowThread{calls: make(chan func()), done: make(chan struct{})}
}

// opened waits until the thread says how the opening went.
func (t *shadowThread) opened(ready <-chan error, most time.Duration) error {
	err, late := awaitAnswer(ready, most)
	if late != nil {
		t.lost = late
		t.close(0)
		return late
	}
	return err
}

// serve makes the calls, on the thread, until the session is closed.
func (t *shadowThread) serve() {
	for f := range t.calls {
		f()
	}
}

// onThread has f run on t's thread and gives what it gives. f shares nothing
// with its caller, who may be gone when it ends.
func onThread[T any](t *shadowThread, most time.Duration, f func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	var none T
	switch {
	case t.closed:
		return none, errors.New("the shadow copy session is closed")
	case t.lost != nil:
		return none, t.lost
	}
	back := make(chan answer, 1)
	t.calls <- func() {
		v, err := f()
		back <- answer{v, err}
	}
	a, late := awaitAnswer(back, most)
	if late != nil {
		t.lost = late
		return none, late
	}
	return a.v, a.err
}

// close ends the session. The thread lets everything go, and that is waited
// for unless it is still in a call that did not come back.
func (t *shadowThread) close(most time.Duration) {
	if t.closed {
		return
	}
	t.closed = true
	close(t.calls)
	if t.lost == nil {
		_, t.lost = awaitAnswer(t.done, most)
	}
}

// cannotBegin: why a final copy does not begin, before anything is done to the
// machine for it (nil: it may). need: the volumes that the copy before had a
// shadow copy of (Options.NeedShadow). Without one, a person has accepted that
// they are read while Windows runs, and the final copy does so beside another
// program's shadow copy as well: ask, which is askShadow, is not needed then.
// The manager tries again by itself for a while when the service does not
// answer, as with another program's shadow copy: the answer may still come, or
// a person restarts the service.
func cannotBegin(need []string, ask func() error) error {
	if len(need) == 0 {
		return nil
	}
	err := ask()
	if noAnswer(err) {
		return fmt.Errorf("%s: %v. If that stays so, restart the service \"Volume Shadow Copy\" on it, or the machine when that service does not stop. "+
			"The copy before this one had a shadow copy of %s. Nothing was read, and nothing was done to this machine", transfer.HeldText, err, strings.Join(need, "; "))
	}
	return busyError(err)
}

// deleteShadows deletes the shadow copies of these ids, one by one, and returns
// those that are still there: they stay on record for the next copy to try.
// Once the service does not answer, the others are not tried.
func deleteShadows(ids []string, del func(id string) error, logf func(string, ...interface{})) (left []string) {
	for i, id := range ids {
		err := del(id)
		if err == nil {
			continue
		}
		logf("WARNING: the shadow copy %s could not be deleted (%v). It stays on this machine and takes up room there until the next copy deletes it; by hand: vssadmin delete shadows /shadow=%s", id, err, id)
		if noAnswer(err) {
			return append(left, ids[i:]...)
		}
		left = append(left, id)
	}
	return left
}
