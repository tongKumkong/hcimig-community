package main

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// invWatch keeps the manager's picture of this machine fresh.
//
// An agent used to take its inventory once, when it started. What the
// manager says before a migration (the pre-check of a new job) came from
// there, so a RAID set that lost a member, or a disk added since, was not
// known until somebody restarted the agent (the lab, 2026-12-06: an md set
// marked failed, and the job made right after called it whole). The agent
// now looks again from time to time while no copy runs, and sends the
// inventory with its next poll when anything in it differs from what the
// manager has. A reader of a VM through its platform does the same
// (platformReader).
//
// How often: every invEvery, and never more than one part in twenty of the
// time spent looking, so a machine on which the look is slow (many disks,
// a busy system) is asked less often. The readers of one connection share a
// pace, which the manager says with its polls (its restpace.go): a thousand of
// them that each look every five minutes are three looks a second.
//
// The look runs beside the polls, which wait only a moment for it: an order
// may be waiting. On the lab (2026-12-25) a Windows whose disk was busy took
// tens of seconds for the look that was due right after the final copy, and
// the order to shut down lay at the manager for 42 of them.
type invWatch struct {
	take func() (*inventory.Machine, error)
	// look: take, for a look that nobody asked for; it may show for a while
	// what the last take saw where the machine itself has not changed. nil: take.
	look func() (*inventory.Machine, error)
	idle func() bool // false while a copy, an update or the removal runs

	mu   sync.Mutex
	run  *invRun // the look under way, or seen and not yet handed over
	sent []byte  // the inventory the manager has, as JSON
	// A look that nobody asked for comes at next, and not before gap has passed
	// since the last one, or the registration (seen; zero: it is due).
	next, seen time.Time
	gap        time.Duration
	// every: the pace of a platform's readers (0: this machine has none, or the
	// manager is older). They start together, with their manager or collector,
	// and are asked together for a wave of new migrations. After such a moment
	// each waits for a part of that time that is its own, beside invEvery, so
	// that they do not look together for ever after. 0: the last look was one
	// that nobody asked for, and the next one comes after the whole of it.
	every time.Duration
	part  float64
	// asked: the manager asked for a look now (it makes a job for this
	// machine): the next poll carries the inventory, changed or not.
	asked bool
	// refused: the last copy was refused for its disks (the source's disks
	// are not the ones the earlier copies read). Every look is sent,
	// changed or not, until the next copy starts: the manager tells the
	// job "copy again: the disks fit now" from a look, and a disk added
	// and removed again between two looks is otherwise no change at all
	// (the lab, 2026-12-11).
	refused bool
	// signIn: the platform refused the sign-in this reader was started
	// with (its words, until the manager has them); quiet: no look is
	// taken any more, for that reason or because the manager said so.
	// Every look with a refused sign-in is one more failure on the
	// account, and all readers of a connection share it (2026-12-22: 50
	// readers after a password change, about 600 failures an hour).
	signIn string
	quiet  bool
}

// invRun is one look at the machine.
type invRun struct {
	asked bool          // sent, changed or not
	done  chan struct{} // closed when what follows is there
	m     *inventory.Machine
	err   error
	took  time.Duration
}

// lookMost, askedMost: how long a poll waits for a look, and for one that the
// manager asked for. A look that takes longer goes with the next poll after it.
var (
	lookMost  = 2 * time.Second
	askedMost = 15 * time.Second
)

// begin starts a look.
func (w *invWatch) begin() *invRun {
	w.mu.Lock()
	defer w.mu.Unlock()
	run := &invRun{asked: w.asked || w.refused, done: make(chan struct{})}
	take := w.take
	if w.look != nil && !run.asked {
		take = w.look
	}
	w.run, w.asked = run, false
	go func() {
		defer close(run.done)
		t0 := time.Now()
		run.m, run.err = take()
		run.took = time.Since(t0)
	}()
	return run
}

// settle: a copy begins. A look under way ends first (both read the same disks,
// or use one session with the platform), and what it saw is not sent during the
// copy: the machine is looked at again after it.
func (w *invWatch) settle() {
	w.mu.Lock()
	run := w.run
	w.mu.Unlock()
	if run == nil {
		return
	}
	select {
	case <-run.done:
	case <-time.After(2 * time.Minute): // it hangs: the copy does not
	}
	w.mu.Lock()
	if w.run == run {
		w.run, w.next, w.seen, w.asked = nil, time.Time{}, time.Time{}, w.asked || run.asked
	}
	w.mu.Unlock()
}

// finalOver: a final copy ended. The next order takes this machine off, and no
// look that nobody asked for keeps its disks busy meanwhile.
func (w *invWatch) finalOver() {
	w.mu.Lock()
	if t := time.Now().Add(invEvery); w.next.Before(t) {
		w.next = t
	}
	w.mu.Unlock()
}

// hold: the connection's sign-in was refused, here or elsewhere: no more
// looks with it. A reader is started again for the next sign-in.
func (w *invWatch) hold() {
	w.mu.Lock()
	w.quiet = true
	w.mu.Unlock()
}

// signInRefused: the platform's words of a refusal the manager does not
// have yet ("" none).
func (w *invWatch) signInRefused() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.signIn
}

// signInSaid: the manager took them.
func (w *invWatch) signInSaid() {
	w.mu.Lock()
	w.signIn = ""
	w.mu.Unlock()
}

// diskSetRefused: a copy was just refused for its disks. The set seen now
// goes to the manager with the next poll, and every later look too, until
// the next copy starts (copyStarts).
func (w *invWatch) diskSetRefused() {
	w.mu.Lock()
	w.asked, w.refused = true, true
	w.mu.Unlock()
}

// copyStarts: a copy was ordered; looks are sent only when changed again.
func (w *invWatch) copyStarts() {
	w.mu.Lock()
	w.refused = false
	w.mu.Unlock()
}

// now: the manager asked for a look at once.
func (w *invWatch) now() {
	w.mu.Lock()
	w.asked = true
	w.mu.Unlock()
}

var invEvery = 5 * time.Minute

// pace: what the manager says of the looks at this reader's platform.
func (w *invWatch) pace(every time.Duration) {
	w.mu.Lock()
	w.every = every
	w.mu.Unlock()
}

// saw: the machine was looked at just now. w.mu held.
func (w *invWatch) saw(now time.Time, gap time.Duration, asked bool) {
	if w.seen, w.gap, w.part = now, gap, 0; asked {
		w.part = 1 - rand.Float64()
	}
}

// waits: no look that nobody asked for yet. While the last copy stands refused for
// the disks a person is at them, and waits for the word that they fit. w.mu held.
func (w *invWatch) waits(now time.Time) bool {
	gap := w.gap
	if w.every > 0 && !w.refused {
		d := w.every
		if w.part > 0 {
			d = invEvery + time.Duration(w.part*float64(w.every))
		}
		if d > gap {
			gap = d
		}
	}
	return now.Before(w.next) || now.Before(w.seen.Add(gap))
}

// registered: m was sent with the registration just now.
func (w *invWatch) registered(m *inventory.Machine, now time.Time) {
	b, _ := json.Marshal(m)
	w.mu.Lock()
	w.sent = b
	w.saw(now, invEvery, true)
	w.mu.Unlock()
}

// due returns the machine's inventory when it is time to look and it is
// not what the manager has (and its JSON, for delivered); nil otherwise, also
// while the look takes longer than a poll waits for it.
func (w *invWatch) due(now time.Time) (*inventory.Machine, []byte) {
	w.mu.Lock()
	run := w.run
	wait := w.quiet || w.sent == nil || run == nil && !w.asked && w.waits(now)
	w.mu.Unlock()
	if wait || (w.idle != nil && !w.idle()) {
		return nil, nil
	}
	if run == nil {
		run = w.begin()
	}
	most := lookMost
	if run.asked {
		most = askedMost
	}
	t := time.NewTimer(most)
	defer t.Stop()
	select {
	case <-run.done:
	case <-t.C:
		return nil, nil
	}
	m, err, pause := run.m, run.err, invEvery
	if p := 20 * run.took; p > pause {
		pause = p
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.run != run {
		return nil, nil // a copy began
	}
	asked := run.asked || w.refused
	w.run = nil
	w.saw(now, pause, run.asked)
	if refusedMark(err) != "" {
		w.quiet, w.signIn = true, trace.Redact(err.Error())
		return nil, nil
	}
	if err != nil || m == nil {
		return nil, nil // the next look says it; the manager keeps what it has
	}
	b, err := json.Marshal(m)
	if err != nil || bytes.Equal(b, w.sent) && !asked {
		return nil, nil
	}
	return m, b
}

// delivered: the manager took the inventory whose JSON is b.
func (w *invWatch) delivered(b []byte) {
	w.mu.Lock()
	w.sent = b
	w.mu.Unlock()
}

// ownDisks: this agent runs in the machine it migrates and reads that
// machine's own disks (not image files, not a VM through its platform,
// not started by a collector).
func ownDisks(a *agentFlags) bool {
	return a.via == "" && a.vsphere == "" && a.nutanix == "" && a.scp == "" && !a.hyperv && len(a.images) == 0
}

// platformReader: this reader reads a VM through its platform (vSphere,
// Hyper-V, Nutanix, SCP), by hand or started by a collector. Its look is a
// read of the VM's configuration over the platform's API. It used to be
// taken once, when the reader started: a disk added to the VM later was not
// known when the job was made, the new VM got too few disks, and adding the
// machine again read the same old record (the lab, 2026-12-10).
func platformReader(a *agentFlags) bool {
	return a.vsphere != "" || a.nutanix != "" || a.scp != "" || a.hyperv
}
