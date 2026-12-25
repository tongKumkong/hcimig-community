package inventory

import (
	"fmt"
	"strconv"
)

// DynamicMemory: a VM that its platform gives more memory, and takes it back,
// while it runs (Hyper-V). All in MB; 0: not known.
type DynamicMemory struct {
	// Startup: what the VM starts with, the least its system boots on.
	Startup int64 `json:"startup_mb"`
	// Most: the most it had, or asked for, whenever somebody looked. 0: it
	// was never seen running.
	Most    int64 `json:"most_mb,omitempty"`
	Maximum int64 `json:"maximum_mb,omitempty"`
}

// Need: the fixed size that does the same work: the most the VM was seen
// with, at least what it starts with, never more than its maximum.
func (d *DynamicMemory) Need() int64 {
	n := d.Most
	if d.Maximum > 0 && n > d.Maximum {
		n = d.Maximum
	}
	if n < d.Startup {
		n = d.Startup
	}
	return n
}

// With is the same VM with a look that saw it with most MB.
func (d *DynamicMemory) With(most int64) *DynamicMemory {
	c := *d
	if most > c.Most {
		c.Most = most
	}
	return &c
}

// Unknown: how much the VM uses was never seen.
func (d *DynamicMemory) Unknown() bool { return d != nil && d.Most == 0 }

// Note says which size the new VM gets, and why.
func (d *DynamicMemory) Note() string {
	limit := ""
	if d.Maximum > 0 {
		limit = "; its maximum is " + GB(d.Maximum)
	}
	if d.Unknown() {
		return fmt.Sprintf("dynamic memory, and the VM is off: how much it uses is not known. The new VM gets what this VM starts with, %s%s. Set the memory of the new VM in Settings before it is made, or let this VM run on Hyper-V for a while first", GB(d.Startup), limit)
	}
	return fmt.Sprintf("dynamic memory: the new VM gets %s, the most this VM was seen with (it starts with %s%s)", GB(d.Need()), GB(d.Startup), limit)
}

// GB writes an amount of memory in MB as people say it: "24 GB", "1.5 GB".
func GB(mb int64) string {
	return strconv.FormatFloat(float64((mb*10+512)/1024)/10, 'f', -1, 64) + " GB"
}
