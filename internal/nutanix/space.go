package nutanix

// The free space of the storage containers of a VM's disks
// (internal/spaceguard).
//
// A snapshot keeps the old content of every block that the VM overwrites, for
// a day and more during a first copy, and the snapshots a later copy compares
// with stay between two copies too (pd.go). A cluster whose storage is 95 %
// full takes no more writes, and every VM on it stops. So the floor lies above
// that mark, and a copy that finds a container under it also gives up the
// snapshots kept for this VM.

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"

	"hcimig/internal/spaceguard"
)

// readOnlyPct: with less than this share free the cluster takes no writes
// (Nutanix KB 2018, 14549).
const readOnlyPct = 5

// stat reads one of the container's usage_stats; false when it is not there
// (Prism gives -1 for a number it does not have).
func (d containerDTO) stat(name string) (int64, bool) {
	raw, ok := d.UsageStats[name]
	if !ok {
		return 0, false
	}
	var n num
	if json.Unmarshal(raw, &n) != nil || n < 0 {
		return 0, false
	}
	return int64(n), true
}

// store is the container as the guard judges it: what its VMs can use or,
// where the cluster does not say that, the raw storage, which also holds the
// second copy of every block. Free space and size are always of one kind. A
// container that does not give both has no size, and is not judged.
func (d containerDTO) store() spaceguard.Store {
	s := spaceguard.Store{Name: d.Name, Kind: "storage container"}
	for _, kind := range []string{"storage.user_", "storage."} {
		free, ok := d.stat(kind + "free_bytes")
		if !ok {
			continue
		}
		size, _ := d.stat(kind + "capacity_bytes")
		if size == 0 {
			if used, ok := d.stat(kind + "usage_bytes"); ok {
				size = free + used
			}
		}
		if size > 0 {
			s.Free, s.Capacity, s.ReadOnly = free, size, size/100*readOnlyPct
			break
		}
	}
	return s
}

// space reads the containers of these disks.
func (c *Client) space(ctx context.Context, disks []vdisk) ([]spaceguard.Store, error) {
	var l struct {
		Entities []containerDTO `json:"entities"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/storage_containers", nil, nil, &l); err != nil {
		return nil, fmt.Errorf("reading the free space of the storage containers: %w", err)
	}
	of := map[string]bool{}
	for _, d := range disks {
		of[d.Container] = true
	}
	out := []spaceguard.Store{}
	for _, e := range l.Entities {
		if (e.UUID != "" && of[e.UUID]) || (e.AltUUID != "" && of[e.AltUUID]) {
			out = append(out, e.store())
		}
	}
	return out, nil
}

// checkSpace is the look before a snapshot: what it found, and the refusal. A
// look that cannot be made is not a refusal.
func (c *Client) checkSpace(ctx context.Context, v *vmInfo, cfg spaceguard.Config, final bool) ([]spaceguard.Store, *spaceguard.LowError) {
	if !v.running() {
		return nil, nil // it writes nothing: its snapshot does not grow
	}
	stores, err := c.space(ctx, v.disks)
	if err != nil {
		c.logf("nutanix: %v; the copy goes on without", err)
		return nil, nil
	}
	low := spaceguard.CheckBefore(cfg, v.cfg.Name, stores)
	if low != nil {
		low.Final, low.SnapWord = final, "snapshot"
	}
	return stores, low
}

// CheckSpace is that look alone, for a final copy that changes something on
// the source first: a *spaceguard.LowError, or nil.
func (c *Client) CheckSpace(ctx context.Context, vm string, cfg spaceguard.Config, final bool) error {
	vc, err := c.vmConfig(ctx, vm)
	if err != nil {
		return nil
	}
	v := &vmInfo{cfg: *vc}
	v.disks, _, _ = sortedDisks(vc)
	if _, low := c.checkSpace(ctx, v, cfg, final); low != nil {
		return low
	}
	return nil
}

// Space reads the containers again while this session holds a snapshot; nil
// when nothing grows.
func (s *Session) Space() ([]spaceguard.Store, error) {
	if len(s.spaceBefore) == 0 || atomic.LoadInt32(&s.closed) != 0 {
		return nil, nil
	}
	return s.c.space(s.ctx, s.spaceDisks)
}

// SpaceBefore is what the look before the snapshot found (nil: no look).
func (s *Session) SpaceBefore() []spaceguard.Store { return s.spaceBefore }
