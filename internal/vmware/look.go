package vmware

// What a reader asks of vSphere while it copies nothing. Every VM has a reader of
// its own, so what each asks at every look is asked hundreds of times. A whole
// inventory is about ten questions: the VM, its advanced settings, its host, the names
// of its networks and datastores and their free space, the start list of its host. One
// that waits asks for the VM alone, and for the rest when the VM is not as it was.

import (
	"fmt"
	"reflect"
	"time"

	"hcimig/internal/inventory"
)

// lookRest: how long what does not belong to the VM itself is taken as it was. A copy
// reads it itself, and so does a look that somebody asked for (Inventory).
const lookRest = 7 * 24 * time.Hour

// SessionIdle: vSphere ends a session that asked nothing for so long.
const SessionIdle = 30 * time.Minute

// looked is the last whole inventory of a VM, and what vSphere said of the VM then.
type looked struct {
	vm  string
	raw map[string]*node
	m   *inventory.Machine
	at  time.Time
}

// LookAgain is Inventory for a reader that waits.
func (c *Client) LookAgain(vm string) (*inventory.Machine, error) {
	l := c.looked.Load()
	if l == nil || l.vm != vm || time.Since(l.at) > lookRest {
		return c.Inventory(vm)
	}
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	if time.Since(time.Unix(c.asked.Load(), 0)) >= SessionIdle {
		// The session is over: a question would be refused first.
		if err := c.relogin(ctx, c.generation()); err != nil {
			return nil, err
		}
	}
	p, err := c.props(ctx, vmRef(vm), vmPaths...)
	if err != nil {
		return nil, fmt.Errorf("vmware: reading VM %s: %w", vm, err)
	}
	if delete(p, "recentTask"); !reflect.DeepEqual(p, l.raw) {
		return c.Inventory(vm)
	}
	return l.m.Copy(), nil
}
