package main

// A source VM that was told to shut down and does not come to the end of it.
//
// Windows installs its updates, and roles or features that were changed, while it
// shuts down. On a slow disk that takes longer than the ten minutes that hcimig
// gave a guest: on VMware and Nutanix its power was cut in the middle, and the new
// VM started from updates that were half installed; on Hyper-V and SCP the final
// copy read the disks while the guest still wrote them. A database that writes out
// what it holds is no different.
//
// So a guest that had its time and still works is waited for: its platform shows
// what its processors and its disks do. One that does nothing hangs, and is
// treated as before. How long a guest may take is not for this program to say: the
// manager sends how long the cutover has time (Command.OffWait), and hears every
// half minute how long it has taken and whether the system works, for the page. A
// person can have the power cut (manager.CmdCutPower), or stop the cutover.

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

var (
	offUsual = manager.OffUsual
	// offLookEvery: how often that is looked at, and told to the manager.
	offLookEvery = 30 * time.Second
	// offJudged: the time that a judgement is about, so that a pause between two
	// steps of its work does not count as the end of it; and how long its
	// platform may be silent before nothing is known of the source.
	offJudged = 5 * time.Minute
	// goesOffMost: for how long at most a source that works is watched for its end
	// after the cutover was given up. One that never took the order works on.
	goesOffMost = 3 * time.Hour
)

// stillFunc is asked by a platform's shutdown when the guest had its time and
// its VM still runs. off: it is off now. An error: it is to be left as it is.
// Neither: the platform does what it does with a guest that hangs.
type stillFunc = func() (off bool, err error)

// Both leave the source as it is, still at its shutdown: no final copy may read
// it.
var (
	errOffOver   = errors.New("the time of this cutover was over")
	errOffSilent = errors.New("its platform does not say whether it is off")
)

// powerWanted: how many orders wait for srcPower. A wait for the source's end
// gives way to them.
var powerWanted atomic.Int32

// takePower takes srcPower for an order about the source's power.
func takePower() {
	powerWanted.Add(1)
	srcPower.Lock()
	powerWanted.Add(-1)
}

// offWait is one wait for the source VM to be off.
type offWait struct {
	src     *passSource
	cmd     manager.Command // the order it belongs to
	stopped func() bool     // nil: only another order ends it
	began   time.Time       // this wait
	since   time.Time       // when the source was told to shut down
	told    bool            // by an earlier order, and nobody heard that it is off

	mu    sync.Mutex
	loads []offLoad

	cutting sync.Mutex // held while a person's order to cut the power is carried out
	person  bool       // that is how it went off
}

type offLoad struct {
	at time.Time
	platform.Load
}

func newOffWait(src *passSource, cmd manager.Command, stopped func() bool) *offWait {
	now := time.Now()
	w := &offWait{src: src, cmd: cmd, stopped: stopped, began: now, since: now}
	if at := src.off.toldAt(cmd.Job); !at.IsZero() {
		w.since, w.told = at, true
	} else if cmd.OffTold > 0 {
		w.since, w.told = now.Add(-time.Duration(cmd.OffTold)*time.Second), true
	}
	return w
}

// shutDown has the source shut down through its platform and waits until it is
// off. cut: its power was cut, and why. srcPower is held.
//
// One that was told before may be in the middle of its shutdown. Its guest tools
// end early in that, so it would look like one that cannot be asked, and lose its
// power: what it does is looked at first.
func (w *offWait) shutDown(sp *trace.Span) (cut *manager.PowerCut, err error) {
	still := func() (bool, error) { return w.still(sp) }
	w.told = w.told && w.cmd.OffWait != 0
	if !w.told {
		w.since = time.Now()
	}
	defer w.watch()()
	why, off := "", false
	if w.told {
		sp.Infof("the source was told to shut down %s ago already, and nothing says that it is off: hcimig looks first whether its system still works", minutes(time.Since(w.since)))
		if off, err = still(); off {
			w.src.holdOff()
		}
	}
	if !off && err == nil {
		why, err = w.src.shutdown(still)
	}
	w.cutting.Lock()
	switch {
	case w.person:
		why = platform.CutOrdered
	case w.told && why != "":
		why = platform.CutLate
	}
	w.cutting.Unlock()
	if why != "" {
		cut = &manager.PowerCut{Why: why, After: int(time.Since(w.since) / time.Second)}
	}
	return cut, err
}

// holdOff is for a source that went off by an order of before, when nobody waited for
// it any more, or whose order ended with an error: if it is off, nothing starts it
// again with its host (staysOff).
func (ps *passSource) holdOff() {
	if ps.staysOff == nil || ps.isOff == nil {
		return
	}
	if off, err := ps.isOff(); err == nil && off {
		ps.staysOff()
	}
}

// still is the stillFunc of a shutdown.
func (w *offWait) still(sp *trace.Span) (off bool, err error) {
	if w.cmd.OffWait == 0 {
		return false, nil // a manager from before: it does not wait for longer
	}
	waits, silent := false, time.Time{}
	for ; ; time.Sleep(goesOffLook) {
		off, err := w.src.isOff()
		if err == nil && off {
			if waits {
				sp.Infof("the source went off by itself, %s after it was told to", minutes(time.Since(w.since)))
			}
			return true, nil
		}
		if w.givesWay() {
			return false, errStopped
		}
		if err != nil {
			if silent.IsZero() {
				silent = time.Now()
			}
			if time.Since(silent) >= offJudged {
				return false, fmt.Errorf("%w (%v)", errOffSilent, err)
			}
			continue
		}
		silent = time.Time{}
		gone, here := time.Since(w.since), time.Since(w.began)
		if gone < offUsual || here < offJudged {
			continue // its platform gave up sooner, or too little was seen of it
		}
		load := w.load()
		switch {
		case !load.Works():
			if !load.Known() {
				sp.Infof("its platform does not show what the system of the source does")
			}
			return false, nil
		case w.cmd.OffWait > 0 && here >= time.Duration(w.cmd.OffWait)*time.Second:
			return false, errOffOver
		case !waits:
			waits = true
			sp.Infof("the source was told to shut down %s ago and is still on. Its system works (%s), so its power is not cut: hcimig waits until it is off", minutes(gone), load)
		}
	}
}

// goesOff watches a source that runs although it was told to shut down, and may go
// off yet. over: it did (off), or it does not any more; else another order about
// its power came. srcPower is held.
func (w *offWait) goesOff() (off, over bool) {
	defer w.watch()()
	for ; ; time.Sleep(goesOffLook) {
		if off, err := w.src.isOff(); err == nil && off {
			return true, true
		}
		if w.givesWay() {
			return false, false
		}
		here := time.Since(w.began)
		if here >= goesOffFor && (w.cmd.OffWait == 0 || !w.load().Works() || here >= goesOffMost) {
			return false, true
		}
	}
}

func (w *offWait) givesWay() bool {
	return powerWanted.Load() > 0 || w.stopped != nil && w.stopped()
}

// load is what the source did in the last minutes that its platform shows, on
// the average.
func (w *offWait) load() platform.Load {
	w.mu.Lock()
	defer w.mu.Unlock()
	l := platform.NoLoad
	mean := func(of func(platform.Load) float64) float64 {
		sum, n := 0.0, 0.0
		for _, x := range w.loads {
			if v := of(x.Load); v >= 0 {
				sum, n = sum+v, n+1
			}
		}
		if n == 0 {
			return -1
		}
		return sum / n
	}
	l.CPUs = mean(func(l platform.Load) float64 { return l.CPUs })
	l.Writes = mean(func(l platform.Load) float64 { return l.Writes })
	if n := len(w.loads); n > 0 {
		l.Of = w.loads[n-1].Of
	}
	return l
}

// watch looks every half minute at what the source does and tells the manager,
// until end is called. A person's order to cut the power finds the wait by it.
func (w *offWait) watch() (end func()) {
	w.src.wait.Store(w)
	over, t, judged := make(chan struct{}), time.NewTicker(offLookEvery), offJudged
	go func() {
		defer t.Stop()
		for {
			select {
			case <-over:
				return
			case <-t.C:
			}
			w.look(judged)
			select {
			case <-over:
				return
			default:
				w.say("")
			}
		}
	}()
	return func() {
		close(over)
		w.src.wait.CompareAndSwap(w, nil)
	}
}

func (w *offWait) look(judged time.Duration) {
	if w.src.load == nil {
		return
	}
	l, err := w.src.load()
	if err != nil || !l.Known() {
		tl().With(w.cmd.Job, w.cmd.Pass).Event(trace.Debug, "source.look", fmt.Sprintf("the source's platform does not show what its system does: %v", err), nil)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	w.loads = append(w.loads, offLoad{now, l})
	for now.Sub(w.loads[0].at) > judged {
		w.loads = w.loads[1:]
	}
}

// say tells the manager how it stands. failed: why its power could not be cut.
func (w *offWait) say(failed string) {
	if w.src.report == nil || w.cmd.OffWait == 0 {
		return
	}
	l := w.load()
	w.src.report(manager.Report{Job: w.cmd.Job, Pass: w.cmd.Pass,
		OffWait: &manager.OffWait{S: int(time.Since(w.since) / time.Second), Works: l.Works(), Load: l.String(), CutFailed: failed}})
}

// cutPower carries out a person's order to cut the power of a source that is
// shutting down.
func cutPower(src *passSource, cmd manager.Command) {
	say := func(level, msg string) {
		tl().With(cmd.Job, cmd.Pass).Event(level, "power.source-cut", msg, trace.F{"source": src.name})
	}
	w := src.wait.Load()
	if w == nil || w.cmd.Job != cmd.Job || src.cut == nil {
		say(trace.Info, "the source is not shutting down any more: its power is not cut")
		return
	}
	w.cutting.Lock()
	defer w.cutting.Unlock()
	switch cut, err := src.cut(); {
	case err != nil:
		w.say(err.Error())
		say(trace.Warn, "the power of the source could not be cut, as a person had ordered: "+err.Error())
	case !cut:
		if !w.person { // ordered once more
			say(trace.Info, "the source had gone off by itself: its power is not cut")
		}
	default:
		w.person = true
		say(trace.Info, "the power of the source is cut, as a person ordered, "+minutes(time.Since(w.since))+" after it was told to shut down")
	}
}

// askedLate is for a platform that never cuts a guest's power by itself. Its order
// to shut down came back with err: a guest that was asked may be at it all the same.
func askedLate(err error, still stillFunc) (off bool, _ error) {
	if err == nil || errors.As(err, new(platform.NotAsked)) {
		return false, err
	}
	off, why := still()
	if off || why != nil {
		return off, why
	}
	return false, err
}

// minutes: "34 min".
func minutes(d time.Duration) string {
	return fmt.Sprintf("%d min", int(d.Round(time.Minute)/time.Minute))
}
