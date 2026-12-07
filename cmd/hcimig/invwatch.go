package main

import (
	"bytes"
	"encoding/json"
	"sync"
	"time"

	"hcimig/internal/inventory"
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
// manager has.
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
	wait := w.sent == nil || now.Before(w.next)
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
	if err != nil || m == nil {
		return nil, nil // the next look says it; the manager keeps what it has
	}
	b, err := json.Marshal(m)
	if err != nil || bytes.Equal(b, w.sent) {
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
