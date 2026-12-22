package main

import (
	"bytes"
	"encoding/json"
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
// a busy system) is asked less often.
type invWatch struct {
	take func() (*inventory.Machine, error)
	idle func() bool // false while a copy, an update or the removal runs

	mu   sync.Mutex
	next time.Time
	sent []byte // the inventory the manager has, as JSON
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
	w.asked, w.refused, w.next = true, true, time.Time{}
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
	w.asked, w.next = true, time.Time{}
	w.mu.Unlock()
}

var invEvery = 5 * time.Minute

// registered: m was sent with the registration just now.
func (w *invWatch) registered(m *inventory.Machine, now time.Time) {
	b, _ := json.Marshal(m)
	w.mu.Lock()
	w.sent, w.next = b, now.Add(invEvery)
	w.mu.Unlock()
}

// due returns the machine's inventory when it is time to look and it is
// not what the manager has (and its JSON, for delivered); nil otherwise.
func (w *invWatch) due(now time.Time) (*inventory.Machine, []byte) {
	w.mu.Lock()
	wait := w.quiet || w.sent == nil || now.Before(w.next) && !w.asked
	asked := w.asked || w.refused
	w.mu.Unlock()
	if wait || (w.idle != nil && !w.idle()) {
		return nil, nil
	}
	t0 := time.Now()
	m, err := w.take()
	took := time.Since(t0)
	pause := invEvery
	if p := 20 * took; p > pause {
		pause = p
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.next = now.Add(pause)
	w.asked = false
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
