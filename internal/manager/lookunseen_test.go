package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// F9, the lab, release 145 (Hyper-V lane): a source that was off already
// before its final copy was said to be "still on its network" at the look
// for its addresses. It was off for the look, as one hcimig shut down.
func TestAddressLookOfASourceOffAlready(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Name: "s", Kind: "agent", VMRef: "vm-s", Machine: &inventory.Machine{Platform: "hyperv"}}
	j := &Job{ID: "j", SourceAfter: "shutdown", SrcWasOff: true, SrcOffFinal: "off"}
	got := m.lookUnseen(j, src, false)
	if strings.Contains(got, "still on its network") || !strings.Contains(got, "The source was off for this look (it was off already before the final copy)") {
		t.Errorf("off already: %q", got)
		return
	}
	// Its settings name VLANs, and not which address is in which.
	src.SeenWithin = &inventory.Within{Tagged: "10,20-22"}
	if got := m.lookUnseen(j, src, false); !strings.HasPrefix(got, ". It was asked without a VLAN number, so not in the tagged VLANs of this system (10, 20-22). The source was off for this look") {
		t.Errorf("addresses in VLANs: %q", got)
	}
	src.SeenWithin = nil
	// Started outside hcimig since: it is not said to be off.
	j.SrcStarted = &SrcStarted{Seen: time.Now()}
	if got := m.lookUnseen(j, src, false); strings.Contains(got, "off already") {
		t.Errorf("started since: %q", got)
	}
}
