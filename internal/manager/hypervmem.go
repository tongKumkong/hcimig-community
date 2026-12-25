package manager

// The memory of a Hyper-V VM with dynamic memory (inventory.DynamicMemory).
//
// The new VM has a fixed size, so it gets the most the source was seen with.
// A host's list and a reader's look each know what they saw since they were
// started; the manager keeps the most of all looks: over their restarts, for
// a VM that is off by now, and while it waits for its wave.

import (
	"fmt"
	"strings"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// hostMemory takes a new list of VMs of a Hyper-V host. m.mu held.
func (m *Manager) hostMemory(n *Node) {
	h := collectorStatus(n).Host
	if h == nil || h.ListError != "" || h.ListedAt.IsZero() {
		return
	}
	var c *Connection
	for _, x := range m.Conns {
		if x.Kind == "hyperv" && x.Collector != nil && x.Collector.NodeID == n.ID {
			c = x
		}
	}
	if c == nil {
		return
	}
	// A new map: a VM that is not on the host any more is forgotten, and a
	// reader of the old map is not disturbed.
	most := map[string]int64{}
	changed := false
	for _, v := range h.VMs {
		if v.Dynamic == nil {
			continue
		}
		id := strings.ToLower(v.ID)
		if mb := v.Dynamic.With(c.MemMost[id]).Most; mb > 0 {
			most[id] = mb
			changed = changed || mb != c.MemMost[id]
		}
	}
	if changed || len(most) != len(c.MemMost) {
		c.MemMost = most
		m.save()
	}
}

// memorySeen: the machine as its reader reported it, with the most memory its
// VM was ever seen with. mc is not changed. m.mu held.
func (m *Manager) memorySeen(n *Node, mc *inventory.Machine) *inventory.Machine {
	if mc == nil || mc.Dynamic == nil {
		return mc
	}
	d := mc.Dynamic
	if n.Machine != nil && n.Machine.Dynamic != nil {
		d = d.With(n.Machine.Dynamic.Most)
	}
	if c := m.Conns[n.Conn]; c != nil {
		d = d.With(c.MemMost[strings.ToLower(n.VMRef)])
	}
	if *d == *mc.Dynamic {
		return mc
	}
	c := *mc
	c.Dynamic, c.MemoryMB = d, d.Need()
	c.Notes = append([]string(nil), mc.Notes...)
	for i := range c.Notes {
		if c.Notes[i] == mc.Dynamic.Note() {
			c.Notes[i] = d.Note()
		}
	}
	return &c
}

// memoryFollows: until its new VM is made, a machine's size follows what its
// source was seen with since it was set up, unless a person gave it another
// one. m.mu held; whether anything changed.
func (m *Manager) memoryFollows(j *Job, was, is *inventory.Machine) bool {
	if j == nil || j.Spec == nil || j.State != "new" || j.VM != nil || j.AskedVM != nil || was == nil || is == nil || is.Dynamic == nil {
		return false
	}
	had, needs := dest.MemoryFor(was.MemoryMB), dest.MemoryFor(is.MemoryMB)
	if needs <= had || j.Spec.MemoryMB != had {
		return false
	}
	j.Spec.MemoryMB = needs
	msg := fmt.Sprintf("the new VM gets %s of memory instead of %s: with its dynamic memory the source was seen with more since this migration was set up", inventory.GB(needs), inventory.GB(had))
	j.logStep(trace.Info, "job.option", trace.PhOK, msg, trace.F{"memory_mb": needs, "memory_mb_before": had, "dynamic_memory": is.Dynamic})
	return true
}

// memoryUnseen: the line of a VM in a list whose memory nobody has seen.
func memoryUnseen(d *inventory.DynamicMemory) string {
	max := ""
	if d.Maximum > 0 {
		max = fmt.Sprintf(" (its maximum is %s)", inventory.GB(d.Maximum))
	}
	return fmt.Sprintf("dynamic memory, and off: %s is what it starts with, not what it uses%s", inventory.GB(d.Startup), max)
}
