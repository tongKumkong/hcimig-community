package scp

// The free space of the datastores a snapshot grows on (internal/spaceguard).
//
// While the platform holds a snapshot of a running VM, what the VM writes goes
// to a new file on the datastore of each of its disks, for as long as the copy
// runs. A datastore that fills up suspends VMs, not only the one being copied.
// SCP lists every datastore with its size and what is used of it, and each disk
// of a VM's record says which one it lies on.

import (
	"context"
	"errors"
	"sort"
	"time"

	"hcimig/internal/spaceguard"
)

// storesSeen is what SCP said of a pool's datastores, or why it did not.
type storesSeen struct {
	pool string
	at   time.Time
	all  []Datastore
	err  error
}

// datastores are those of a pool, read again when they were read longer ago
// than age.
func (c *Client) datastores(ctx context.Context, pool string, age time.Duration) ([]Datastore, error) {
	c.seenMu.Lock()
	s := c.seen
	c.seenMu.Unlock()
	if s == nil || s.pool != pool || time.Since(s.at) >= age {
		s = &storesSeen{pool: pool, at: time.Now()}
		s.all, s.err = c.Datastores(ctx, pool)
		c.seenMu.Lock()
		c.seen = s
		c.seenMu.Unlock()
	}
	return s.all, s.err
}

// stores says the free space of the datastores that a snapshot of s grows on:
// those of its disks, as it was at most age ago (0: read now). Of a shared or
// physical disk there is no snapshot.
func (c *Client) stores(ctx context.Context, s Server, age time.Duration) ([]spaceguard.Store, error) {
	on, kept := map[string]bool{}, s.keptDisks()
	for _, d := range s.Disks {
		at := d.StorageID
		if at == "" && s.PoolID != "" { // the clusters' datastores often have the same name
			at = d.StorageName
		}
		if at != "" && kept.what(d.ID) == "" {
			on[at] = true
		}
	}
	if len(on) == 0 {
		return nil, errors.New("SCP does not say on which datastore the VM's disks are")
	}
	all, err := c.datastores(ctx, s.PoolID, age)
	if err != nil {
		return nil, err
	}
	var out []spaceguard.Store
	for _, d := range all {
		if (on[d.ID] || on[d.Name]) && d.TotalMB > 0 {
			out = append(out, spaceguard.Store{Name: d.Name, Capacity: d.TotalMB << 20, Free: d.FreeMB() << 20})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("SCP does not list the datastores of the VM's disks to this account")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// SetSpace gives the client the floor for the notes of SourceInventory (nil: no
// notes).
func (c *Client) SetSpace(cfg *spaceguard.Config) {
	if cfg != nil {
		cp := *cfg
		cfg = &cp
	}
	c.space.Store(cfg)
}

// spaceNotes: a line for each datastore under the floor that a running VM has a
// disk on (shown when a machine is added).
func (c *Client) spaceNotes(ctx context.Context, s Server, age time.Duration) (notes []string) {
	cfg, _ := c.space.Load().(*spaceguard.Config)
	if cfg == nil || s.Off() {
		return nil
	}
	stores, err := c.stores(ctx, s, age)
	if err != nil {
		return nil
	}
	for _, st := range stores {
		if n := spaceguard.Note(*cfg, st); n != "" {
			notes = append(notes, n)
		}
	}
	return notes
}

// CheckSpace looks at the datastores a snapshot of the VM would grow on, before
// anything is done for a copy: a *spaceguard.LowError when one is under the
// floor and the VM runs. A look that cannot be made is not a refusal.
func (c *Client) CheckSpace(ctx context.Context, id string, cfg spaceguard.Config, final bool) error {
	s, err := c.Server(ctx, id)
	if err != nil || s.Off() {
		return nil
	}
	stores, err := c.stores(ctx, s, 0)
	if err != nil {
		return nil
	}
	if low := spaceguard.CheckBefore(cfg, s.Name, stores); low != nil {
		low.Final = final
		return low
	}
	return nil
}

// Space reads the free space of the datastores this pass's snapshot grows on.
// nil when nothing grows: a VM that is off, or a pass that is closed.
func (s *SourceSession) Space() ([]spaceguard.Store, error) {
	if s.ctx.Err() != nil || s.Server.Off() {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
	defer cancel()
	stores, err := s.c.stores(ctx, s.Server, 0)
	if s.ctx.Err() != nil {
		return nil, nil // closed meanwhile
	}
	return stores, err
}

// SpaceBefore is what the look before the snapshot found (nil: no look).
func (s *SourceSession) SpaceBefore() []spaceguard.Store { return s.spaceBefore }
