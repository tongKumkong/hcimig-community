package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A new VM started hours after its final copy (a hand-over to SCP that
// failed, then "handover" again or "start-anyway"), while the source still
// reports in: the job says the new VM holds the source as of the final copy.
// Soon after the final copy, or with the source silent, nothing is said.
func TestLateStartSaysTheNewVMHoldsTheFinalCopy(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	src := mapNode(m, "src", "app-1", &Origin{Site: "local", Connection: "vc"})
	src.Power, src.PowerAt = "on", time.Now()
	j := &Job{ID: "jfinalage1", SourceNode: "src", Destination: "d", State: "done"}
	m.Jobs[j.ID] = j
	j.Passes = []Pass{{Start: time.Now().Add(-3 * time.Hour), Seconds: 60, OK: true, Final: true}}
	if w := m.noteFinalAge(j, "start-anyway"); !strings.Contains(w, "what it wrote since is not on the new VM") {
		t.Fatalf("hours later: %q", w)
	}
	if !strings.Contains(fullLogTextLocked(m, j), "cutover.final-age") && !strings.Contains(fullLogTextLocked(m, j), "holds the source as it was") {
		t.Fatal("not in the job's log")
	}
	j.Passes[0].Start = time.Now().Add(-2 * time.Minute)
	if w := m.noteFinalAge(j, "start-anyway"); w != "" {
		t.Fatalf("minutes later: %q", w)
	}
	j.Passes[0].Start = time.Now().Add(-3 * time.Hour)
	src.LastSeen = time.Now().Add(-24 * time.Hour)
	if w := m.noteFinalAge(j, "handover"); w != "" {
		t.Fatalf("the source is silent: %q", w)
	}
	// A VM that is read through its platform is no running one because its reader reports in.
	src.LastSeen, src.VMRef = time.Now(), "vm-7"
	for _, c := range []struct {
		power string
		said  bool
	}{{"", false}, {"off", false}, {"on", true}} {
		src.Power, src.PowerAt = c.power, time.Now()
		if w := m.noteFinalAge(j, "handover"); (w != "") != c.said {
			t.Errorf("a VM whose power is %q: %q", c.power, w)
		}
	}
	// Nor is a machine whose boot image does.
	src.VMRef, src.Machine = "", &inventory.Machine{BootImage: true}
	if w := m.noteFinalAge(j, "handover"); w != "" {
		t.Errorf("a machine in the boot image: %q", w)
	}
}

func fullLogTextLocked(m *Manager, j *Job) string { return strings.Join(m.fullLog(j), "\n") }
