package manager

import (
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// The new VM's own processor decides, whatever made the VM: one that lacks
// what the system needs is said when the VM reports in, once, before
// anything is copied.
func TestNewVMsProcessorIsTooOld(t *testing.T) {
	m, js := gateRig(t, 1)
	m.mu.Lock()
	defer m.mu.Unlock()
	j, n := js[0], m.Nodes["r-a"]
	for _, c := range []struct {
		need, has int
		said      bool
	}{{0, 1, false}, {2, 0, false}, {2, 2, false}, {2, 3, false}, {2, 1, true}, {3, 2, true}} {
		j.Log, j.Receiver, j.State, n.JobID = nil, "", "provisioned", ""
		j.Spec, n.Hardware = &dest.VMSpec{Name: "a", CPULevel: c.need}, &inventory.Hardware{CPULevel: c.has}
		m.bind(j, n)
		m.bind(j, n)
		if got := strings.Count(strings.Join(j.Log, "\n"), "preflight: the new VM's processor has no "); got > 1 || (got == 1) != c.said {
			t.Errorf("needs %d, has %d: said %d times\n%s", c.need, c.has, got, strings.Join(j.Log, "\n"))
		}
	}
}
