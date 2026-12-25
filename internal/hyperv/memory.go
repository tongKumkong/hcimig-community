package hyperv

import (
	"strings"

	"hcimig/internal/inventory"
)

// Dynamic memory.
//
// The startup memory of such a VM is only what its system boots on, 2 GB for
// a database server that works with 24. What it has now and what it asks for
// go up and down with its work, so the most it was seen with counts: the
// host lists its VMs every few minutes, a reader looks at its VM as often,
// and the manager keeps the figure over restarts of both.

// mostSeen takes one look at a VM (what it has now and what its guest asks
// for now, in bytes; both 0 while it is off) and returns the most it was seen
// with since this program started, in MB, in steps of 512 as VMs are made: a
// VM that breathes is no news every few minutes.
func (c *Client) mostSeen(id string, assigned, demand num) int64 {
	n := int64(assigned)
	if d := int64(demand); d > n && n > 0 {
		n = d
	}
	n = (n>>20 + 511) / 512 * 512
	id = strings.ToLower(id)
	c.mostMu.Lock()
	defer c.mostMu.Unlock()
	if n <= c.most[id] {
		return c.most[id]
	}
	if c.most == nil {
		c.most = map[string]int64{}
	}
	c.most[id] = n
	return n
}

func dynamicMemory(startup, maximum num, most int64) *inventory.DynamicMemory {
	return &inventory.DynamicMemory{Startup: int64(startup) >> 20, Maximum: int64(maximum) >> 20, Most: most}
}
