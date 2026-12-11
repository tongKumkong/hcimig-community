package vmware

// Free space of the datastores a snapshot grows on (internal/spaceguard).
//
// A snapshot's delta files are created next to the disk they belong to, so
// each disk's datastore counts; the VM's snapshot directory (the memory-less
// snapshot's small state file, and the deltas when the VM was set up to keep
// them there) counts when it is another one. Datastores the VM only uses
// for something else (an ISO in its CD drive) do not.
//
// vCenter does not keep a datastore's free space current: it refreshes the
// number now and then (every half hour by default) and when certain tasks
// end. A delta that grows for an hour is not seen in it. So a look whose
// numbers are old asks for a refresh first (RefreshDatastore, which needs
// no more than read access); a refresh somebody else caused a moment ago is
// not repeated, which keeps many readers of one datastore from each asking
// for their own.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/spaceguard"
)

// spaceFresh: numbers younger than this are taken as they are.
var spaceFresh = 90 * time.Second

// spaceState is what a reader remembers of the stores between two looks.
type spaceState struct {
	mu     sync.Mutex
	stamps map[string]string // datastore -> info.timestamp at the last look
	at     time.Time         // when that was
	// refreshRefused: the account may not refresh (said once).
	refreshRefused bool
}

// snapStores: the datastores a snapshot of v grows on.
func (v *vmInfo) snapStores() (refs []moRef, snapDir string) {
	seen := map[string]bool{}
	for _, d := range v.Devices.disks {
		if d.Datastore.Value != "" && !seen[d.Datastore.Value] {
			seen[d.Datastore.Value] = true
			refs = append(refs, d.Datastore)
		}
	}
	if name, _, err := parseDSPath(v.SnapDir); err == nil {
		snapDir = name
	}
	// The snapshot directory's datastore is known by name only: it is one
	// of the VM's datastores, read with the others and kept by its name.
	for _, r := range v.AllStores {
		if !seen[r.Value] {
			seen[r.Value] = true
			refs = append(refs, r)
		}
	}
	return refs, snapDir
}

// storeSpace reads capacity and free space of the stores a snapshot of v
// grows on, in one property read for all of them; old numbers are
// refreshed first and read once more.
func (c *Client) storeSpace(ctx context.Context, v *vmInfo, st *spaceState) ([]spaceguard.Store, error) {
	refs, snapDir := v.snapStores()
	if len(refs) == 0 {
		return nil, nil
	}
	diskStore := map[string]bool{}
	for _, d := range v.Devices.disks {
		diskStore[d.Datastore.Value] = true
	}
	var objs strings.Builder
	for _, r := range refs {
		objs.WriteString(objSpec(r, false, ""))
	}
	spec := propSpec("Datastore", "summary.name", "summary.type", "summary.capacity", "summary.freeSpace", "summary.accessible", "info.timestamp") + objs.String()
	type row struct {
		ref   moRef
		s     spaceguard.Store
		stamp string
	}
	read := func() ([]row, error) {
		res, err := c.retrieve(ctx, spec)
		if err != nil {
			return nil, fmt.Errorf("reading the free space of the datastores: %w", err)
		}
		var out []row
		for _, oc := range res {
			name := oc.Props["summary.name"].str()
			if !diskStore[oc.Ref.Value] && (snapDir == "" || name != snapDir) {
				continue // a datastore the VM only uses for something else
			}
			if a := oc.Props["summary.accessible"]; a != nil && !a.bool() {
				continue // nothing can be said of it; the disk reads will say so
			}
			out = append(out, row{ref: oc.Ref, stamp: oc.Props["info.timestamp"].str(),
				s: spaceguard.Store{Name: name, Capacity: oc.Props["summary.capacity"].int64(), Free: oc.Props["summary.freeSpace"].int64()}})
		}
		return out, nil
	}
	rows, err := read()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	st.mu.Lock()
	var old []row
	for _, r := range rows {
		if st.oldLocked(r.ref.Value, r.stamp, now) {
			old = append(old, r)
		}
	}
	refused := st.refreshRefused
	st.mu.Unlock()
	if len(old) > 0 && !refused {
		refreshed := false
		for _, r := range old {
			if _, err := c.call(ctx, "RefreshDatastore", r.ref.xml("_this")); err != nil {
				if IsFault(err, "NoPermission", "NotSupported", "MethodNotFound", "RestrictedVersion") {
					st.mu.Lock()
					st.refreshRefused = true
					st.mu.Unlock()
					c.logf("vmware: the free space of datastore %q cannot be refreshed with this account (%v): vCenter's own numbers are used, which can be up to half an hour old", r.s.Name, err)
					break
				}
				c.logf("vmware: refreshing the free space of datastore %q: %v (the numbers vCenter has are used)", r.s.Name, err)
				continue
			}
			refreshed = true
		}
		if refreshed {
			if again, err := read(); err == nil {
				rows = again
			}
		}
	}
	st.mu.Lock()
	if st.stamps == nil {
		st.stamps = map[string]string{}
	}
	oldStamp := map[string]string{}
	for _, r := range old {
		oldStamp[r.ref.Value] = r.stamp
	}
	out := make([]spaceguard.Store, 0, len(rows))
	for _, r := range rows {
		// Old, and still the stamp it had before a refresh was asked for
		// (or none could be asked for): the numbers may not be current.
		if was, wasOld := oldStamp[r.ref.Value]; wasOld {
			r.s.Stale = st.refreshRefused || r.stamp == "" || r.stamp == was
		}
		st.stamps[r.ref.Value] = r.stamp
		out = append(out, r.s)
	}
	st.at = now
	st.mu.Unlock()
	return out, nil
}

// oldLocked: are the numbers that carry this stamp too old to be taken as
// they are? Judged without trusting that this machine's clock and the
// server's agree: a stamp that moved since the last look is new; one that
// did not move over a longer time is old. Only the first look compares the
// stamp with this machine's clock. st.mu held.
func (st *spaceState) oldLocked(ref, stamp string, now time.Time) bool {
	if stamp == "" {
		return true
	}
	if last, ok := st.stamps[ref]; ok {
		return last == stamp && now.Sub(st.at) >= spaceFresh
	}
	t, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return true
	}
	d := now.Sub(t)
	if d < 0 {
		d = -d
	}
	return d >= spaceFresh
}

// SetSpace gives the client the floor to hold notes of an inventory
// against (Inventory); nil: none are made.
func (c *Client) SetSpace(cfg *spaceguard.Config) {
	if cfg == nil {
		c.space.Store((*spaceguard.Config)(nil))
		return
	}
	cp := *cfg
	cp.Need = 0
	c.space.Store(&cp)
}

func (c *Client) spaceConfig() *spaceguard.Config {
	cfg, _ := c.space.Load().(*spaceguard.Config)
	return cfg
}

// spaceNotes: a line for each datastore of a running VM that is under the
// floor now. The numbers are vCenter's as they are (no refresh for a note).
func (c *Client) spaceNotes(ctx context.Context, v *vmInfo) []string {
	cfg := c.spaceConfig()
	if cfg == nil || v.Power == "poweredOff" || v.Template {
		return nil
	}
	st := &spaceState{refreshRefused: true} // read only
	stores, err := c.storeSpace(ctx, v, st)
	if err != nil {
		c.logf("vmware: %v (no note about free space for %q)", err, v.Name)
		return nil
	}
	var notes []string
	for _, s := range stores {
		if n := spaceguard.Note(*cfg, s); n != "" {
			notes = append(notes, n)
		}
	}
	return notes
}

// CheckSpace looks at the datastores a snapshot of the VM would grow on,
// before anything is done for a copy: a *spaceguard.LowError when one is
// under the floor and the VM runs (a VM that is off is read without a
// snapshot). A look that cannot be made is not a refusal.
func (c *Client) CheckSpace(vm string, cfg spaceguard.Config, final bool) error {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	v, err := c.vmInfo(ctx, vm)
	if err != nil || v.Power == "poweredOff" {
		return nil
	}
	stores, err := c.storeSpace(ctx, v, &spaceState{})
	if err != nil {
		return nil
	}
	if low := spaceguard.CheckBefore(cfg, v.Name, stores); low != nil {
		low.Final = final
		return low
	}
	return nil
}

// Space reads the free space of the datastores this session's snapshot
// grows on. nil when no snapshot is held (a VM that is off is read without
// one: nothing of hcimig's grows anywhere).
func (s *Session) Space() ([]spaceguard.Store, error) {
	if !s.taken || s.info == nil || atomic.LoadInt32(&s.closed) == 1 {
		return nil, nil
	}
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	return s.c.storeSpace(ctx, s.info, &s.space)
}

// SpaceBefore is what the look before the snapshot found (nil: no look).
func (s *Session) SpaceBefore() []spaceguard.Store { return s.spaceBefore }
