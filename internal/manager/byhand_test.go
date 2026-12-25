package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A migration is a restart: what somebody once started by hand is said before
// it, in the check before starting and again, as it is then, at the cutover.
func TestWhatDoesNotStartByItselfIsSaid(t *testing.T) {
	byHand := []inventory.ByHand{{What: "app.service (java, port 8080)", Fix: "systemctl enable app.service"}, {What: "container web (example/web:1)", Fix: "docker update --restart unless-stopped web"}}
	line := func(mc *inventory.Machine) (out string) {
		for _, l := range Preflight(mc) {
			if strings.Contains(l, "it will not run on the new VM") {
				out += l
			}
		}
		return out
	}
	if l := line(&inventory.Machine{Platform: "linux", ByHand: byHand}); !strings.Contains(l, "app.service (java, port 8080): systemctl enable app.service; container web") {
		t.Errorf("%q", l)
	}
	if l := line(&inventory.Machine{Platform: "linux"}); l != "" {
		t.Errorf("nothing found, and said: %q", l)
	}

	m, _ := testManager(t)
	n := agentOf(t, m, "app01", "02:00:00:00:00:32", "linux", false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, _ := m.cutoverRoles(&Job{SourceNode: n.ID}); len(r) != 0 {
		t.Errorf("nothing found: %+v", r)
	}
	for len(byHand) < byHandShort+2 {
		byHand = append(byHand, byHand[1])
	}
	n.Machine.ByHand = byHand
	r, _ := m.cutoverRoles(&Job{SourceNode: n.ID})
	if len(r) != 1 || r[0].Kind != "by-hand" || !strings.HasPrefix(r[0].Label, "app.service (java, port 8080): systemctl enable") || !strings.HasSuffix(r[0].Label, "; 2 more") || !strings.Contains(r[0].Note, r[0].Label) {
		t.Errorf("%+v", r)
	}
}
