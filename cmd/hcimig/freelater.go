package main

// What a final copy made on its source is removed after the copy has ended.
//
// A copy through a platform reads a snapshot (on Nutanix images too) and has it
// removed when the new VM has every disk. A platform can take long over that: it
// merges what the VM wrote meanwhile into its disks, and where a few seconds are
// usual one needed ten minutes. A final copy ended after it, and the new VM, which
// needs nothing of it, was started that much later.
//
// So a final copy ends once its source was looked at for what makes a copy
// worthless (somebody deleted the snapshot while it was read), and the removal goes
// on here. Only when the manager says that it orders nothing of the source after
// this copy (manager.Command.FreeLater): a platform may refuse to switch off a VM
// whose snapshot it is just removing.
//
// Until the removal is over no copy begins on this source (agentBusy.notNow), this
// program is not ended for a new sign-in or a new release, and a stop of it waits.
// The report of the copy names what is being removed, so that the manager has it
// looked for should this program be gone before the end (manager/srcleft.go). The
// end is told by itself.

import (
	"errors"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

// removal is what goes on after such a copy.
type removal struct {
	what []inventory.Left
	over chan struct{}
	left *manager.LeftWord // set before over is closed: what stays; nil: nothing
}

// lookedFunc is told by the closing of a source, before it removes what the copy
// made there: what makes the copy worthless (nil: nothing), and what is removed.
type lookedFunc func(bad error, what []inventory.Left)

func (f lookedFunc) tell(bad error, what []inventory.Left) {
	if f != nil {
		f(bad, what)
	}
}

// looks readies src for a final copy that does not wait for the removal. good gets
// what is removed, once it is known that nothing makes the copy worthless.
func (ps *passSource) looks() (good <-chan []inventory.Left) {
	ch := make(chan []inventory.Left, 1)
	ps.looked = func(bad error, what []inventory.Left) {
		if passInvalid(bad, true) {
			return // the end of the closing says it
		}
		select {
		case ch <- what:
		default:
		}
	}
	return ch
}

// endsBefore: the final copy ends now, and the removal goes on. free gives the
// source free, gone is closed when that is through. false: it is through, or the
// copy is worthless, or its source does not say before the end whether it is.
func (ps *passSource) endsBefore(lt *trace.Logger, good <-chan []inventory.Left, free func(), gone <-chan struct{}) bool {
	go free() // as a rule it has begun with the last disk
	select {
	case <-gone:
		return false
	default:
	}
	r := &removal{over: make(chan struct{})}
	select {
	case <-gone:
		return false
	case r.what = <-good:
	}
	ps.removal.Store(r)
	unhook := onSignal(free)
	go func() {
		<-gone
		unhook()
		ps.stood.Store(nil) // of a final copy: nobody asks for it
		r.left = ps.left.Swap(nil)
		close(r.over)
	}()
	lt.Event(trace.Info, "source.snapshot-remove", "the cutover does not wait until the source's platform has removed "+inventory.LeftNames(r.what)+": hcimig has it removed beside the start of the new VM", trace.F{"what": inventory.LeftNames(r.what)})
	return true
}

// removing: what goes on after the last final copy; nil: nothing does.
func (ps *passSource) removing() *removal {
	if r := ps.removal.Load(); r != nil && !r.ended() {
		return r
	}
	return nil
}

func (r *removal) ended() bool {
	select {
	case <-r.over:
		return true
	default:
		return false
	}
}

// word is what a report says of it now. going: its end is still to be told.
func (r *removal) word() (w *manager.LeftWord, going bool) {
	if !r.ended() {
		return &manager.LeftWord{Again: r.what, Going: true}, true
	}
	w = &manager.LeftWord{}
	if r.left != nil {
		*w = *r.left
	}
	w.Over = true
	return w, false
}

// removalAgain: how often an order that the platform refused is given again while
// the removal goes on.
var removalAgain = 10 * time.Second

// beside does something to the source at once, and again when its platform
// refuses it and the refusal can come from the removal. later: another order about
// the source's power came, and this one gives way.
func (ps *passSource) beside(sp *trace.Span, later func() bool, do func() error) error {
	for said := false; ; {
		r := ps.removing()
		err := do()
		if err == nil || r == nil || errors.Is(err, errStopped) || later() {
			return err
		}
		if !said {
			said = true
			sp.Infof("not done yet (%v): the source's platform is still removing %s. hcimig asks again until that is over, and once after it", err, inventory.LeftNames(r.what))
		}
		select {
		case <-r.over:
		case <-time.After(removalAgain):
		}
	}
}

func never() bool { return false }

// tellRemoved tells the manager how the removal after a final copy ended.
func (c *mgrClient) tellRemoved(st *agentBusy, src *passSource, cmd manager.Command, r *removal) {
	<-r.over
	c.flushLogs(5 * time.Second) // the manager reads the record with it
	w, _ := r.word()
	c.reportUntilHeard(manager.Report{Job: cmd.Job, Pass: cmd.Pass, SourceLeft: w})
	renewIfIdle(c, st, src) // asked for meanwhile
}
