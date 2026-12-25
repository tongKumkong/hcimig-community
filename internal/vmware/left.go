package vmware

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// Left: what err (of Session.Close or Open) says stays on the VM.
func (e *LeftError) Left() []inventory.Left {
	if e.Disks {
		return []inventory.Left{{Kind: "disks", Name: e.Snapshot}}
	}
	return []inventory.Left{{Kind: "snapshot", Name: e.Snapshot}}
}

// RemoveLeft tries once more to take off a VM what an earlier session could
// not: hcimig's snapshot, found by its name, or files VMware did not merge.
// What is not there any more is done. It returns what stays.
//
// Not while another program is at work on the VM: a backup reads the files
// that this would merge, and what it does at its end merges them as well.
func (c *Client) RemoveLeft(vm string, left []inventory.Left, logf func(string, ...interface{})) ([]inventory.Left, error) {
	ctx, cancel := ctxTimeout(5 * time.Minute)
	defer cancel()
	v, err := c.vmInfo(ctx, vm)
	if err != nil {
		return left, err
	}
	doing := c.atWork(ctx, v, true)
	for _, sn := range v.Snapshots {
		if doing == "" && !strings.HasPrefix(sn.Name, SnapshotPrefix) && v.young(sn) {
			doing = fmt.Sprintf("it has snapshot %q, taken less than a day ago", sn.Name)
		}
	}
	notNow := func() error { return fmt.Errorf("another program is at work on VM %q: %s", v.Name, doing) }
	return inventory.TidyEach(left, func(l inventory.Left) error {
		if l.Kind == "disks" {
			if doing != "" {
				if need, err := c.needsConsolidation(v.Ref); err != nil || !need {
					return err
				}
				return notNow()
			}
			if err := c.consolidate(v.Ref, 2*time.Hour, logf); err != nil {
				return c.leftOver(LeftError{VM: vm, Snapshot: l.Name, Disks: true, Err: err})
			}
			return nil
		}
		for _, sn := range v.Snapshots {
			if sn.Name == l.Name && strings.HasPrefix(sn.Name, SnapshotPrefix) {
				if doing != "" {
					return notNow()
				}
				return c.removeSnapshot(v.Ref, sn.Ref, sn.Name, 2*time.Hour, logf)
			}
		}
		return nil
	})
}
