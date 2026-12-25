package main

import (
	"sync"
	"time"

	"hcimig/internal/trace"
)

// A PC goes to sleep while it is copied: Windows takes the keyboard and the
// mouse for somebody at work, not a disk, a processor or the network. So the
// agent asks Windows to stay awake as long as a copy or a compare runs (a
// power request; "powercfg /requests" names it). The request belongs to this
// process and ends with it, however it ends, and nothing in a power plan is
// changed. A person who sends the machine to sleep or closes the lid still
// does so, and on its battery Windows drops the request some minutes after
// the time at which it would have slept.

// awakeAfterFinal: after a final copy the machine still waits for its last
// order (switch off, or off the network), and stays awake for it so long at
// most.
const awakeAfterFinal = 30 * time.Minute

// awake is one request for all copies that run at a time.
type awake struct {
	mu    sync.Mutex
	users int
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
	a.users++
	if a.end == nil {
		end, err := a.ask()
		if err != nil {
			lt.Event(trace.Warn, "source.awake", "Windows does not take the request to stay awake for this copy ("+err.Error()+"): if this machine goes to sleep, the copy goes on when it is awake again", nil)
		} else if end != nil {
			a.end = end
			lt.Event(trace.Debug, "source.awake", "this machine is asked not to go to sleep while the copy runs", nil)
		}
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

func (a *awake) drop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.users--; a.users == 0 && a.end != nil {
		a.end()
		a.end = nil
	}
}
