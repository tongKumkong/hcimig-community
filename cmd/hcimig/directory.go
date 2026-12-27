package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

// The directory service of a domain controller around its final copy.
//
// It is stopped for that copy so that no other domain controller can hear of a
// change that the new VM does not have (manager/roles.go). But while it is
// stopped, Windows makes no shadow copy set of that machine and asks no
// application's writer (source/shadowset.go, noSetWhy): every volume is then
// read from a moment of its own. Where this machine's network is shut for the
// copy, both can be had: the network is shut first, and from then on nothing
// leaves this machine. The directory service runs on behind it while the set is
// made and read. It is stopped when every disk is on the new VM, beside the
// adaptation there, so that its stop takes no time of the cutover; and before
// anybody is told that the copy has ended. From there on it is a service like the
// others that were stopped for the copy: on the record, looked at, and started
// again when the cutover does not happen.
//
// Two things have to be true for that. The network was shut without a break
// from before the set until the service was stopped: else there is no cutover
// from that copy. And all volumes come from one set: the directory's database
// and its logs may lie on two of them, and read seconds apart while it writes
// they do not fit together. Where the network cannot be shut, or Windows makes
// no set, the service is stopped before anything is read.

// runningDirectory is the directory service of the machine of one final copy.
type runningDirectory struct {
	c    *mgrClient
	lt   *trace.Logger
	src  *passSource
	ctl  *passCtl
	opts map[string]string
	cmd  manager.Command // it alone is among its StopServices
	net  *shutNet        // the shut it runs on behind; nil: it is stopped

	mu      sync.Mutex
	over    bool          // the copy has ended: ahead begins nothing any more
	stopped chan struct{} // closed when the stop that ahead began has ended; nil: it began none
	err     error         // how that one ended
}

// netHoldsWait: how long the process that keeps the network shut may take to
// say that it still does.
const netHoldsWait = time.Minute

// takeDirectory takes the directory service out of the services that cmd has
// stopped before the copy. nil: it goes with them, because it is not named, or
// does not run (an earlier try stopped it, or a person did).
func takeDirectory(c *mgrClient, lt *trace.Logger, src *passSource, ctl *passCtl, cmd *manager.Command, opts map[string]string) *runningDirectory {
	if !hasName(cmd.StopServices, inventory.DirectoryService) || !canStopServices(src) {
		return nil
	}
	s, err := lookService(servicesHere(lt), inventory.DirectoryService)
	if err != nil || !s.Running {
		return nil // what is wrong with it is said when it is to be stopped
	}
	d := &runningDirectory{c: c, lt: lt, src: src, ctl: ctl, opts: opts, cmd: *cmd}
	d.cmd.StopServices = []string{inventory.DirectoryService}
	var before []string
	for _, n := range cmd.StopServices {
		if !strings.EqualFold(n, inventory.DirectoryService) {
			before = append(before, n)
		}
	}
	// What depends on it is stopped with it, but need not run that long. The
	// replication of SYSVOL (DFSR) must not: copied with its database open, it
	// can stay off on the new VM until a person switches it on (its event 2213).
	// Only the two run on that this machine itself asks for names and sign-ins.
	var with []string
	for _, n := range s.Deps {
		if !hasName([]string{"Kdc", "DNS"}, n) && !hasName(before, n) {
			with = append(with, n)
		}
	}
	if len(with) > 0 {
		lt.Event(trace.Info, "source.services", "these go with the chosen services, before the copy, because they depend on "+inventory.DirectoryService+": "+strings.Join(with, ", "), nil)
	}
	cmd.StopServices = append(before, with...)
	return d
}

// directoryInDoubt: the directory service is one of names, and nobody knows that
// it has been stopped since a final copy that ended well. It may have run on an
// open network, so what the new VM holds of an earlier try is not taken over.
func directoryInDoubt(names []string) bool {
	r := svcNow.Load()
	return hasName(names, inventory.DirectoryService) && (r == nil || r.Stage == svcInFinal || !hasName(r.Stopped, inventory.DirectoryService))
}

// begin is called when this machine's network was to be shut and nothing is
// read yet. An error: the final copy must not be made.
func (d *runningDirectory) begin() error {
	why := "could not be shut for the final copy"
	if d.net = netNow(); d.net != nil && d.net.job == d.cmd.Job {
		err := d.net.door.Holds(netHoldsWait)
		if err == nil {
			d.lt.Event(trace.Info, "source.services", inventory.DirectoryService+" runs on until the copy has ended: this machine's network is shut, so no other domain controller can hear of a change that the new VM does not have, and only while it runs Windows makes one shadow copy set of all volumes with the applications' writers. It is stopped before the cutover goes on", nil)
			return nil
		}
		why = "may not be shut (" + err.Error() + ")"
	}
	return d.first("this machine's network " + why + ", so it is stopped before anything is read")
}

// apart is called when not every volume comes from one shadow copy set, before
// any of them is read. An error as with begin.
func (d *runningDirectory) apart() error {
	if d.net == nil {
		return nil
	}
	return d.first("the volumes of this machine are not all read from one shadow copy set, and its database and logs may lie on two of them. So it is stopped before anything is read")
}

// first stops it before the copy after all.
func (d *runningDirectory) first(why string) error {
	d.net = nil
	d.lt.Event(trace.Info, "source.services", inventory.DirectoryService+" does not run on during the copy: "+why, nil)
	d.ctl.servicesStop(true)
	defer d.ctl.servicesStop(false)
	return stopForFinal(d.c, d.lt, d.src, d.cmd, d.opts, d.ctl.stopped, false)
}

// stop stops it, and asks whether the network was shut until then. What
// happens to the network later does no harm.
func (d *runningDirectory) stop() error {
	d.ctl.servicesStop(true)
	defer d.ctl.servicesStop(false)
	if err := stopHere(d.lt, d.cmd, d.ctl.stopped, false); err != nil {
		return err
	}
	err := errors.New("it opened again")
	if netNow() == d.net {
		err = d.net.door.Holds(netHoldsWait)
	}
	if err != nil {
		return d.lt.Step("source.services", nil).End(openedMeanwhile(err))
	}
	return nil
}

// ahead is called when every disk is on the new VM and the shadow copies are
// gone: nothing is read here any more. What the stop came to is said by end.
func (d *runningDirectory) ahead() {
	d.mu.Lock()
	if d.over || d.net == nil {
		d.mu.Unlock()
		return
	}
	stopped := make(chan struct{})
	d.stopped = stopped
	d.mu.Unlock()
	d.err = d.stop()
	close(stopped)
}

// end is called when the copy is over, with how it ended. An error: nothing may
// be cut over from it. A stop that is still going on is waited for also when the
// copy has failed: it would else stop the service again that is started then.
func (d *runningDirectory) end(err error) error {
	d.mu.Lock()
	d.over = true
	stopped := d.stopped
	d.mu.Unlock()
	if stopped != nil {
		<-stopped
	}
	if err != nil {
		return err
	}
	if stopped == nil {
		d.err = d.stop()
	}
	return d.err
}

func openedMeanwhile(why error) error {
	return fmt.Errorf("this domain controller's network was not shut all the time during the final copy (%v), and its directory service (%s) ran. The other domain controllers may have changes from it that the copy does not hold, so there is no cutover from this copy. Cut over again", why, inventory.DirectoryService)
}

// voidCopy: nothing may be cut over from the final copy that runs, whatever it
// still reads.
type voidCopy struct{ error }

func (v voidCopy) Unwrap() error { return v.error }

// directoryEvery: how often a final copy looks whether it has become void.
var directoryEvery = 5 * time.Second

// directoryWatch ends the final copy of a domain controller as soon as nothing
// may be cut over from it any more: its directory service was stopped for it and
// runs again, or runs and the network has opened. This machine serves nobody
// until the copy ends.
type directoryWatch struct {
	lt    *trace.Logger
	d     *runningDirectory // nil: the service was stopped with the others
	names []string          // the services to stop
	job   string

	mu   sync.Mutex
	next time.Time
	err  error
}

// look is asked about once a second while the copy reads (transfer.SendOptions.Watch).
func (w *directoryWatch) look() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil || time.Now().Before(w.next) {
		return w.err
	}
	w.next = time.Now().Add(directoryEvery)
	var void error
	switch {
	case w.d != nil && w.d.net != nil:
		w.d.mu.Lock()
		if w.d.stopped == nil && netNow() != w.d.net {
			void = openedMeanwhile(errors.New("it opened again"))
		}
		w.d.mu.Unlock()
	case hasName(append(w.names[:len(w.names):len(w.names)], servicesStopped(w.job).Stopped...), inventory.DirectoryService):
		// (Not known is no reason to end it: the end of the copy asks again.)
		if up, err := servicesHere(w.lt).Runs(inventory.DirectoryService); err == nil && up {
			void = directoryUp()
		}
	}
	if void != nil {
		w.err = voidCopy{w.lt.Step("source.services", nil).End(void)}
	}
	return w.err
}
