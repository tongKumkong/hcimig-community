package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// F5a, the lab, release 145: a cutover of a VM that was powered off, its
// source set to be left as it is, said "the machine keeps running" and,
// after the start, "the source keeps running, so both run it now". When
// hcimig knows the source is off, the record says so.
func TestASourceKnownOffIsNotSaidToRun(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Name: "s", Kind: "agent", VMRef: "vm-s", LastSeen: time.Now(), Machine: &inventory.Machine{Platform: "vmware"}}
	m.Nodes[src.ID] = src
	j := &Job{ID: "j", Name: "j", SourceNode: src.ID, SourceAfter: "keep", State: "done", StartDest: true, VM: &dest.VM{ID: "1", Name: "j"}}
	m.Jobs["j"] = j
	if got := m.srcMeanwhile(j); got != "the machine keeps running" {
		t.Errorf("nothing known: %q", got)
	}
	j.srcLooked = &SourceLook{On: false, State: "poweredOff", At: time.Now()}
	if got := m.srcMeanwhile(j); strings.Contains(got, "keeps running") || !strings.Contains(got, "the source is off") {
		t.Errorf("looked at, off: %q", got)
	}
	m.checkBegin(j, nil, true)
	if l := strings.Join(j.Log, "\n"); strings.Contains(l, "both run it now") || !strings.Contains(l, "runs on the new VM too") {
		t.Errorf("the note after the start:\n%s", l)
	}
	// Seen running since: it runs.
	j.SrcStarted = &SrcStarted{Seen: time.Now()}
	if got := m.srcMeanwhile(j); got != "the machine keeps running" {
		t.Errorf("started since: %q", got)
	}
}
