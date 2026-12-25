package nutanix

// What a reader asks of Prism while it copies nothing. Every VM has a reader of
// its own, so a call that lists the whole cluster is made hundreds of times: a
// reader that knows its VM's id asks for that VM alone, and one that waits asks
// for the lists only when the VM's own description has changed, or once an hour.

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// lookLists: how long the networks, volume groups and protection domains that
// Look saw last are taken as they were. A copy reads them itself, and so does a
// look that somebody asked for (Inventory).
const lookLists = time.Hour

// looked is the last whole inventory of a VM.
type looked struct {
	vm  string
	cfg vmConfig
	m   *inventory.Machine
	at  time.Time
}

// copyOf: whoever gets a machine may write to it and its disks.
func copyOf(m *inventory.Machine) *inventory.Machine {
	c := *m
	c.Disks = append([]inventory.Disk(nil), m.Disks...)
	return &c
}

// FindVM finds the VM with this uuid or, among all of the cluster, the only one
// with this name.
func (c *Client) FindVM(ctx context.Context, ref string) (*VMSummary, error) {
	if len(ref) == 36 && strings.Count(ref, "-") == 4 {
		v, err := c.vmConfig(ctx, strings.ToLower(ref))
		if err == nil {
			return v.summary(), nil
		}
		if !IsStatus(err, 404) {
			return nil, err
		}
	}
	vms, err := c.allVMs(ctx)
	if err != nil {
		return nil, err
	}
	var found *vmConfig
	n := 0
	for i := range vms {
		if vms[i].Name == ref {
			found = &vms[i]
			n++
		}
	}
	switch {
	case n == 0:
		return nil, fmt.Errorf("nutanix: no VM named %q (use its UUID or exact name; --list-vms shows them)", ref)
	case n > 1:
		return nil, fmt.Errorf("nutanix: %d VMs are named %q; use the UUID", n, ref)
	}
	return found.summary(), nil
}

// Look is Inventory for a reader that waits.
func (c *Client) Look(ctx context.Context, vm string) (*inventory.Machine, error) {
	c.kmu.Lock()
	l := c.last
	c.kmu.Unlock()
	if l.m == nil || l.vm != vm || time.Since(l.at) > lookLists {
		return c.InventoryContext(ctx, vm)
	}
	v, err := c.vmConfig(ctx, vm)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(*v, l.cfg) {
		return c.InventoryContext(ctx, vm)
	}
	return copyOf(l.m), nil
}
