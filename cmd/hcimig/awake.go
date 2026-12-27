package main

import (
	"sync"
	"time"

	"hcimig/internal/trace"
)

// A PC goes to sleep while it is copied: Windows takes the keyboard and the
// mouse for somebody at work, not a disk, a processor or the network. So the
// agent asks Windows to stay awake as long as a copy or a compare runs (a
// power request; "powercfg /requests" names it), and before it while the manager says
// that a copy of this machine is to begin by itself: in a long line of machines its
// turn comes hours after the last key was pressed. The request belongs to this
// process and ends with it, however it ends, and nothing in a power plan is
// changed. A person who sends the machine to sleep or closes the lid still
// does so, and on its battery Windows drops the request some minutes after
// the time at which it would have slept.

// awakeAfterFinal: after a final copy the machine still waits for its last
// order (switch off, or off the network), and stays awake for it so long at
// most.
const awakeAfterFinal = 30 * time.Minute

// awakeAfterWait: the manager says no more that a copy is to begin. It begins now, and
// asks for itself in a moment (hold); or the manager is restarted, and says it again.
const awakeAfterWait = 5 * time.Minute

// awake is one request for all copies that run at a time.
type awake struct {
	mu    sync.Mutex
	users int
	waits bool   // a copy is to begin (toCome); one of the users
	end   func() // withdraws the request; nil: none stands

	ask     func() (end func(), err error) // a nil end: nothing to ask on this system
	battery func() bool                    // the machine runs on its battery
	later   func(time.Duration, func())
}

var stayAwake = &awake{ask: askAwake, battery: onBattery, later: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}

// hold keeps the machine awake for one copy; what it returns ends that.
func (a *awake) hold(lt *trace.Logger, final bool) (release func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.take(lt, "the copy runs"); err != nil {
		lt.Event(trace.Warn, "source.awake", "Windows does not take the request to stay awake for this copy ("+err.Error()+"): if this machine goes to sleep, the copy goes on when it is awake again", nil)
	}
	if a.battery() {
		lt.Event(trace.Warn, "source.awake", "this machine runs on its battery: connect its power supply, or it may go to sleep in the middle of the copy", nil)
	}
	return func() {
		if final {
			a.later(awakeAfterFinal, a.drop)
			return
		}
		a.drop()
	}
}

// toCome keeps the machine awake while a copy of it is to begin by itself, as each answer
// of the manager says; without an answer it is not.
func (a *awake) toCome(is bool, lt *trace.Logger) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if is == a.waits {
		return
	}
	if a.waits = is; !is {
		a.later(awakeAfterWait, a.drop)
	} else if err := a.take(lt, "its copy waits to begin"); err != nil {
		lt.Event(trace.Debug, "source.awake", "Windows does not take the request to stay awake until the copy begins: "+err.Error(), nil)
	}
}

// take is one more user of the request. a.mu held.
func (a *awake) take(lt *trace.Logger, while string) error {
	a.users++
	if a.end != nil {
		return nil
	}
	end, err := a.ask()
	if err == nil && end != nil {
		a.end = end
		lt.Event(trace.Debug, "source.awake", "this machine is asked not to go to sleep while "+while, nil)
	}
	return err
}

func (a *awake) drop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.users--; a.users == 0 && a.end != nil {
		a.end()
		a.end = nil
	}
}
