package main

// The reader's word on a source it shut down, or took off the network, before
// a final copy.
//
// The manager puts the source back when the cutover does not happen, so it
// has to have that word. Until 2026-12-24 it was given up after five tries in
// ten seconds: a manager that was started again in that moment never knew,
// said "nothing was done to the source", and the source stayed off. Now the
// tries are made beside the copy, and the report of the copy's end says it once
// more (manager.Report.SourceDone).
//
// This program also remembers what it did itself: a second try of the same
// cutover finds the source off, and that is not "off already, not by hcimig".

import (
	"errors"
	"sync"
	"time"

	"hcimig/internal/manager"
)

// offWord is what was done to the source for a job's cutover.
type offWord struct {
	mu    sync.Mutex
	job   string
	pass  int
	what  string            // "off" | "was-off" | "net-off" | "unknown" (it may be off) | "unsure" (its shutdown failed, and may still end); "": nothing
	cards []manager.NetCard // net-off: every card this program disconnected for job
	cut   *manager.PowerCut // off: its power was cut
	told  time.Time         // unknown: told to shut down then
}

// done notes what was done for a pass of job. The cards of several tries add
// up: a second one finds them disconnected and names none. So does one that finds
// the source off: how it went off stays.
func (w *offWord) done(job string, pass int, what string, cards []manager.NetCard, cut *manager.PowerCut) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.job != job || w.what != what {
		w.cards, w.cut = nil, nil
	}
	if cut != nil {
		w.cut = cut
	}
	for _, c := range cards {
		known := false
		for _, k := range w.cards {
			known = known || k.ID == c.ID
		}
		if !known {
			w.cards = append(w.cards, c)
		}
	}
	w.job, w.pass, w.what = job, pass, what
}

// shutFor: this program shut the source down for that job's cutover, or gave
// the order and does not know what became of it, and has not started it again.
func (w *offWord) shutFor(job string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.job == job && (w.what == "off" || w.mayStillEnd())
}

// mayGoOff: this program told the source to shut down for that job's cutover, and
// it may go off yet.
func (w *offWord) mayGoOff(job string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.job == job && w.mayStillEnd()
}

// netOffFor: this program told the manager that cards of the source are off for
// that job's cutover, and has not connected them again.
func (w *offWord) netOffFor(job string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.job == job && w.what == "net-off"
}

// didFirst: what cmd orders of the source before this final copy has been done, so
// that the manager orders nothing of it after the copy.
func (w *offWord) didFirst(cmd manager.Command) bool {
	if !cmd.ShutdownFirst && !cmd.DisconnectFirst {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.job != cmd.Job || w.pass != cmd.Pass {
		return false
	}
	return cmd.ShutdownFirst && (w.what == "off" || w.what == "was-off") || cmd.DisconnectFirst && w.what == "net-off"
}

// mayStillEnd: an order to shut the source down has no known end. w.mu held.
func (w *offWord) mayStillEnd() bool { return w.what == "unknown" || w.what == "unsure" }

// stillAt: the source was told to shut down for a pass of job, and nobody saw the
// end of it.
func (w *offWord) stillAt(job string, pass int, told time.Time) {
	w.done(job, pass, "unknown", nil, nil)
	w.mu.Lock()
	w.told = told
	w.mu.Unlock()
}

// toldAt: when that was; zero: nothing is known of such an order.
func (w *offWord) toldAt(job string) time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.job != job || w.what != "unknown" {
		return time.Time{}
	}
	return w.told
}

// back: the source is as it was (started again, its cards connected).
func (w *offWord) back() {
	w.mu.Lock()
	w.job, w.pass, w.what, w.cards, w.cut = "", 0, "", nil, nil
	w.mu.Unlock()
}

// say puts the word on what was done for a pass into a report; it returns
// which it is, "nothing" when nothing was done. A shutdown that may still end
// is said by the later copies of that cutover too: one that is refused before
// it touches the source would have the order forgotten.
func (w *offWord) say(job string, pass int, r *manager.Report) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.job != job || w.pass != pass && !w.mayStillEnd() {
		return "nothing"
	}
	switch w.what {
	case "off":
		r.SourceOff, r.SourceCut = true, w.cut
	case "was-off":
		r.SourceWasOff = true
	case "net-off":
		r.SourceNetOff = &manager.NetOff{Cards: append([]manager.NetCard(nil), w.cards...)}
	case "unknown", "unsure":
	default:
		return "nothing"
	}
	return w.what
}

// offWordTries, offWordPause: how often and how fast the word is tried at first;
// after that with longer and longer pauses.
var offWordTries, offWordPause = 5, 2 * time.Second

// tell gives the manager the word on what was done to src before the final
// copy of cmd. The copy does not wait for it: a manager that does not answer
// would keep the source off for minutes.
func (c *mgrClient) tell(src *passSource, cmd manager.Command, what string, cards []manager.NetCard, cut *manager.PowerCut) {
	src.off.done(cmd.Job, cmd.Pass, what, cards, cut)
	go func() {
		b := &backoff{min: offWordPause, max: time.Minute}
		for i := 1; i <= offWordTries+80; i++ {
			r := manager.Report{Job: cmd.Job, Pass: cmd.Pass}
			if src.off.say(cmd.Job, cmd.Pass, &r) != what {
				return // it is as it was again, or a later copy has its own word
			}
			if c.post("/api/node/report", r, nil, false) == nil {
				return
			}
			wait := offWordPause
			if i >= offWordTries {
				wait = pause(errors.New("not reached"), b)
			}
			if i == offWordTries {
				logf("the manager could not be told yet that the source is %s: the copy goes on, and the manager is told as soon as it answers", map[string]string{"off": "off", "was-off": "off", "net-off": "off the network"}[what])
			}
			time.Sleep(wait)
		}
	}()
}
