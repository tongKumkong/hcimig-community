package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/sockets"
	"hcimig/internal/trace"
)

// The pause kept until this machine is off the network (the manager's side
// and the reasons: manager/pausehold.go).
//
// A final copy ordered with HoldPause does not let the writes go on when it
// ends: the pause is parked here (parkPause). The order that ends the
// cutover for the source (shut down, or go off the network) then takes the
// network cards down first, while nothing can be written, and releases the
// pause only after that (offWhilePaused).
//
// A pause that is parked is never left to the manager alone. It ends by
// itself (watch) when the manager has not answered for pauseNoContact, when
// no order came for pauseHoldMax, when another copy is ordered, when this
// program is stopped (onSignal), and, by the guard process every pause has,
// at the pause's own time limit and when this program dies.

const (
	pauseHoldMax   = 15 * time.Minute
	pauseNoContact = 2 * time.Minute
	// pausedOffDelay is what the manager is told: the cards are down within
	// this time (it is the time the word needs to reach the manager).
	pausedOffDelay = 3 * time.Second
)

// heldPause is one pause that outlived its copy.
type heldPause struct {
	job     string
	pass    int
	since   time.Time
	release func()       // lets the writes go on; harmless when called again
	held    func() error // nil: the pause is in place; else why it is not
	gone    chan struct{}
	unhook  func()
}

var pauseKept struct {
	sync.Mutex
	p *heldPause
}

// mgrContact is when the manager last answered a poll (Unix nanoseconds),
// mgrAway that it did not answer the last one.
var (
	mgrContact int64
	mgrAway    int32
)

func managerAnswered() {
	atomic.StoreInt64(&mgrContact, time.Now().UnixNano())
	atomic.StoreInt32(&mgrAway, 0)
}

func managerSilent() { atomic.StoreInt32(&mgrAway, 1) }

// parkPause keeps a pause after its copy. release must be safe to call
// more than once.
func parkPause(lt *trace.Logger, job string, pass int, release func(), held func() error) {
	p := &heldPause{job: job, pass: pass, since: time.Now(), release: release, held: held, gone: make(chan struct{})}
	pauseKept.Lock()
	old := pauseKept.p
	pauseKept.p = p
	pauseKept.Unlock()
	if old != nil {
		old.end()
		old.release()
	}
	p.unhook = onSignal(func() { releasePause(nil, "hcimig is being stopped on this machine", trace.Warn) })
	if atomic.LoadInt32(&mgrAway) == 0 {
		managerAnswered()
	} // else it was away as the copy ended: the time counts from its last word
	lt.Event(trace.Info, "source.freeze", fmt.Sprintf("the copy is complete and this machine's writes stay paused, as chosen, until it is taken off the network. "+
		"They go on by themselves when the manager is not reached for %s, when no order comes for %s, and when hcimig is stopped here", pauseNoContact, pauseHoldMax),
		trace.F{"no_contact_s": int(pauseNoContact.Seconds()), "max_s": int(pauseHoldMax.Seconds())})
	go p.watch(2 * time.Second)
}

func (p *heldPause) end() {
	select {
	case <-p.gone:
	default:
		close(p.gone)
	}
	if p.unhook != nil {
		go p.unhook() // not from inside the signal handler's own lock
	}
}

// pauseIsKept: a pause is parked for job now.
func pauseIsKept(job string) bool {
	pauseKept.Lock()
	defer pauseKept.Unlock()
	return pauseKept.p != nil && pauseKept.p.job == job
}

// takePause hands the parked pause over, once. only: that one and no other
// (nil: whichever is parked).
func takePause(only *heldPause) *heldPause {
	pauseKept.Lock()
	p := pauseKept.p
	if p == nil || (only != nil && p != only) {
		pauseKept.Unlock()
		return nil
	}
	pauseKept.p = nil
	pauseKept.Unlock()
	p.end()
	return p
}

// releasePause lets the writes go on and says why; false: nothing was
// parked. lt nil: the process's own trail.
func releasePause(only *heldPause, why string, lvl string) bool {
	p := takePause(only)
	if p == nil {
		return false
	}
	p.release()
	msg := fmt.Sprintf("this machine's writes go on (they were paused for %s after the final copy): %s", time.Since(p.since).Round(time.Second), why)
	logf("%s", msg)
	tl().With(p.job, p.pass).Event(lvl, "source.thaw", msg, trace.F{"paused_after_copy_s": int(time.Since(p.since).Seconds()), "why": why})
	return true
}

// overdue says why a parked pause must end now ("": it may go on).
func (p *heldPause) overdue(now, contact time.Time) string {
	if err := p.held(); err != nil {
		return "the pause had ended already before any order came (" + err.Error() + ")"
	}
	if now.Sub(p.since) > pauseHoldMax {
		return fmt.Sprintf("no order to go off the network came from the manager for %s. If the cutover goes on, what is written here from now on is not on the new VM", pauseHoldMax)
	}
	if now.Sub(contact) > pauseNoContact {
		return fmt.Sprintf("the manager was not reached for %s. If the cutover goes on, what is written here from now on is not on the new VM", pauseNoContact)
	}
	return ""
}

func (p *heldPause) watch(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-p.gone:
			return
		case <-t.C:
		}
		if why := p.overdue(time.Now(), time.Unix(0, atomic.LoadInt64(&mgrContact))); why != "" {
			releasePause(p, why, trace.Warn)
			return
		}
	}
}

// heldFinalPlan decides how a final copy that is to keep its pause is run
// when it may repeat an earlier try of the same cutover (resume: the
// manager's order says so; kept: the pause of that try is still parked
// here).
//
// A try that finished its copy leaves the new VM adapted, and the receiver
// hands that result out again instead of copying (transfer.Msg.ResumeFinal).
// That is only the copy of this machine as it is NOW when nothing was
// written here since: when the pause is still kept. Then nothing is paused
// anew (the pause stays as it is) and the result is fetched. When the pause
// is gone (it ended by itself, the first try failed, hcimig was restarted),
// the machine has been written to since: the earlier result is not taken,
// everything written meanwhile is copied under a new pause and the new VM is
// adapted again. Seen on the lab, 2026-12-10: the manager, cut off for four
// minutes, repeated the final copy two minutes after the pause had ended by
// itself; the earlier result was handed out, and what the source had
// confirmed in those two minutes was not on the new VM.
func heldFinalPlan(freeze, resume, kept bool) (quiesce, resumeFinal bool, note string) {
	switch {
	case kept:
		return false, resume, "this order repeats the final copy of a cutover whose pause is still kept here: nothing was written on this machine since that copy, so nothing is paused anew and the pause stays as it is"
	case resume:
		return freeze, false, "the final copy is made again from the start, although an earlier try of this cutover may have finished one: this machine's writes were let go in between, and the pause was to be kept until it is off the network. " +
			"What was written meanwhile is copied now, under a new pause, and the new VM is adapted again"
	}
	return freeze, false, ""
}

// pausedOff is what offWhilePaused does, step by step (replaced in tests).
type pausedOff struct {
	cards     func() ([]string, error)                // this machine's network cards
	say       func(then string, cards []string) error // tell the manager, before the network is gone
	down      func(cards []string) (left []string)    // take them down, writing nothing
	stay      func() error                            // after the release: the services stopped for the final copy stay stopped
	persist   func(then string) error                 // after the release: keep them down
	uninstall func()                                  // remove hcimig (nil: it stays)
	shutdown  func() error                            // shut the machine down (then == "shutdown")
}

// offWhilePaused carries out the order that ends the cutover for a source
// whose pause is parked. In this order: the manager is told, what the programs had
// opened to other machines is closed, the cards go down, the writes are released, it is written down that the stopped services stay
// stopped, the cards are kept down by the system's own network service, hcimig
// removes itself, the machine shuts down.
// false: no pause was parked, or it could not be used: the caller goes the
// usual way (the pause is released by then).
func offWhilePaused(lt *trace.Logger, then string, do pausedOff) bool {
	pauseKept.Lock()
	p := pauseKept.p
	pauseKept.Unlock()
	if p == nil {
		return false
	}
	cards, err := do.cards()
	if err == nil && len(cards) == 0 {
		err = fmt.Errorf("this machine shows no network card of its own")
	}
	if err == nil {
		err = p.held()
	}
	if err != nil {
		releasePause(p, "the pause could not be kept until the network cards are down ("+err.Error()+"): what reached this machine between now and its going off the network is not on the new VM", trace.Warn)
		return false
	}
	if takePause(p) == nil {
		return false // it ended by itself this moment
	}
	if err := do.say(then, cards); err != nil {
		logf("the manager could not be told that this machine goes off the network now: %v", err)
	}
	left := do.down(cards)
	tDown := time.Now()
	p.release()
	tFree := time.Now()
	if len(left) > 0 {
		// The network may still be there to say it.
		lt.Event(trace.Warn, "power.source-off", "not every network card went down while the writes were paused: "+strings.Join(left, ", ")+
			"; the pause is released and they are taken down by the system's network service now", trace.F{"left": left})
	}
	// With the moments, to the millisecond: this line is the machine's own
	// record of the order of the two (it stays here: nothing reports any more).
	const ms = "15:04:05.000"
	logf("network cards down at %s (%s); the writes were let go at %s, after %s of pause since the final copy", tDown.Format(ms), strings.Join(cards, ", "), tFree.Format(ms), tFree.Sub(p.since).Round(time.Second))
	if do.stay != nil {
		if err := do.stay(); err != nil {
			logf("the services stopped for the final copy stay stopped as long as this program runs: %v", err)
		}
	}
	if err := do.persist(then); err != nil {
		logf("keeping the network cards down: %v", err)
	}
	if do.uninstall != nil {
		do.uninstall()
	}
	if then == "shutdown" {
		if err := do.shutdown(); err != nil {
			logf("this machine did not accept the shutdown: %v. It is off the network; shut it down yourself", err)
		}
	}
	return true
}

// pausedOffHere is offWhilePaused on a real machine, for the manager's
// "uninstall" (uninstall true), "shutdown-source" and "disconnect-source".
// When it returns true and uninstall was asked, the caller exits.
func pausedOffHere(c *mgrClient, st *agentBusy, files *inventory.AgentFiles, src *passSource, cmd manager.Command, uninstall bool) bool {
	if !pauseIsKept(cmd.Job) {
		if cmd.Paused {
			// The manager's record says "still paused": it is not.
			tl().With(cmd.Job, cmd.Pass).Event(trace.Warn, "source.freeze", "this order found the writes going on already: the pause was not kept until now (the lines above say when it ended and why). "+
				"What reached this machine since then is not on the new VM. It goes off the network the usual way now", nil)
		}
		return false
	}
	lt := tl().With(cmd.Job, cmd.Pass)
	then := "shutdown"
	if cmd.Disconnect || cmd.Cmd == "disconnect-source" {
		then = "disconnect"
	}
	if !shutsDownThisMachine(src) {
		releasePause(nil, "this order is not for this machine itself", trace.Warn)
		return false
	}
	do := pausedOff{
		cards: ownCards,
		say: func(then string, cards []string) error {
			if uninstall {
				st.mu.Lock()
				st.uninstalling = true // no copy starts from here on
				st.mu.Unlock()
			}
			sp := lt.Step("power.source-off", trace.F{"os": runtime.GOOS, "how": then, "paused": true, "cards": cards})
			sp.Set("off_in_s", int(pausedOffDelay/time.Second))
			msg := fmt.Sprintf("this machine takes its network cards (%s) down within %s, while its writes are still paused as they were for the final copy, and lets the writes go on only then: no write that this machine confirmed to anyone over the network after the final copy is missing on the new VM, except what a program keeps only in memory (what waited to be written during the pause is written here then, unanswered)",
				strings.Join(cards, ", "), pausedOffDelay)
			if uninstall {
				msg += ". Then hcimig removes itself"
			}
			if then == "shutdown" {
				msg += ". Then the machine shuts down, as any shutdown does: what it writes by itself until it is off is not on the new VM"
			} else {
				msg += ". The machine keeps running with its networking switched off; to go back: nmcli networking on (where NetworkManager runs), or ip link set dev <card> up"
			}
			sp.EndMsg(nil, msg)
			var err error
			if uninstall {
				res := &manager.UninstallResult{State: "after-off", Shutdown: "requested", ShutdownIn: int(pausedOffDelay / time.Second),
					Detail: "hcimig removes itself once this machine is off the network; it cannot report from there"}
				if then == "disconnect" {
					res.Then = "disconnect"
				}
				err = uninstallReport(c, cmd.Job, res) // sends the trail first
			} else {
				err = c.flushLogs(pausedOffDelay)
			}
			return err
		},
		down: func(cards []string) []string {
			n, again := sockets.HangUp()
			defer again()
			if n > 0 {
				logf("%d connections that programs of this machine had opened to other machines are closed", n)
			}
			return cardsDown(cards)
		},
		stay: func() error { return servicesStayOff(cmd.Job) },
		persist: func(then string) error {
			if !uninstall {
				c.takeSecret("") // the writes go on now (this order runs in the goroutine of loop)
			}
			out, err := exec.Command("/bin/sh", "-c", cardsStayDown(then)).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		},
		shutdown: func() error {
			_, statErr := os.Stat("/run/systemd/system")
			_, err := shutThisComputerDown(runtime.GOOS, statErr == nil, func(name string, args ...string) error { return exec.Command(name, args...).Run() })
			return err
		},
	}
	if uninstall {
		do.uninstall = func() {
			logf("removing hcimig from this machine (the manager cannot be told the outcome: this machine is off the network)")
			u := &uninstaller{files: files, closeSpool: func() { tl().CloseSpool() }, removeProgram: removeRunningProgram, lt: lt, step: "cleanup.agent", sweep: hcimigFoldersHere(), goesOff: true}
			printUninstall(u.run())
		}
	}
	return offWhilePaused(lt, then, do)
}

// cardsStayDown is run after the pause is released: the system's own
// network service is told, so that it does not bring a card up again.
// "disconnect": for good, as without a pause (linuxCardsOff). "shutdown":
// until the machine is off only, so that a source that is started again
// one day has its network as it was.
func cardsStayDown(then string) string {
	if then == "disconnect" {
		return linuxCardsOff
	}
	return `for d in /sys/class/net/*; do n=${d##*/}; [ "$n" = lo ] && continue; [ -e "$d/device" ] || continue
if command -v nmcli >/dev/null 2>&1 && [ "$(nmcli -t -f RUNNING general 2>/dev/null)" = running ]; then nmcli -w 3 device disconnect "$n" >/dev/null 2>&1; fi
ip link set dev "$n" down; done`
}
