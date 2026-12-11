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
	// Started outside hcimig since: it is not said to be off.
	j.SrcStarted = &SrcStarted{Seen: time.Now()}
	if got := m.lookUnseen(j, src, false); strings.Contains(got, "off already") {
		t.Errorf("started since: %q", got)
	}
}
