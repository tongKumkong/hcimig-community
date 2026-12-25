package main

// The reader's word on a source it shut down, or took off the network, before
// a final copy.
//
// The manager puts the source back when the cutover does not happen, so it
// has to have that word. Until 2026-12-24 it was given up after five tries in
// ten seconds: a manager that was started again in that moment never knew,
// said "nothing was done to the source", and the source stayed off. Now the
// tries go on beside the copy, and the report of the copy's end says it once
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
}

// done notes what was done for a pass of job. The cards of several tries add
// up: a second one finds them disconnected and names none.
func (w *offWord) done(job string, pass int, what string, cards []manager.NetCard) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.job != job || w.what != what {
		w.cards = nil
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

// mayStillEnd: an order to shut the source down has no known end. w.mu held.
func (w *offWord) mayStillEnd() bool { return w.what == "unknown" || w.what == "unsure" }

// back: the source is as it was (started again, its cards connected).
func (w *offWord) back() {
	w.mu.Lock()
	w.job, w.pass, w.what, w.cards = "", 0, "", nil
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
		r.SourceOff = true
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

// offWordTries, offWordPause: how often and how fast the word is tried while
// the copy waits for it; after that the tries go on beside the copy.
var offWordTries, offWordPause = 5, 2 * time.Second

// tell gives the manager the word on what was done to src before the final
// copy of cmd.
func (c *mgrClient) tell(src *passSource, cmd manager.Command, what string, cards []manager.NetCard) {
	src.off.done(cmd.Job, cmd.Pass, what, cards)
	r := manager.Report{Job: cmd.Job, Pass: cmd.Pass}
	src.off.say(cmd.Job, cmd.Pass, &r)
	try := func() bool { return c.post("/api/node/report", r, nil, false) == nil }
	for i := 0; i < offWordTries; i++ {
		if try() {
			return
		}
		time.Sleep(offWordPause)
	}
	logf("the manager could not be told yet that the source is %s: the copy goes on, and the manager is told as soon as it answers", map[string]string{"off": "off", "was-off": "off", "net-off": "off the network"}[what])
	go func() {
		b := &backoff{min: offWordPause, max: time.Minute}
		for i := 0; i < 80; i++ {
			if try() {
				return
			}
			time.Sleep(pause(errors.New("not reached"), b))
		}
	}()
}
