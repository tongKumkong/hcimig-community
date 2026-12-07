package manager

import (
	"strings"
	"testing"

	"hcimig/internal/platform"
	"hcimig/internal/transfer"
)

// short_cutover and cutover-check say the same, from the same rule, and the
// field is there as soon as the inventory is known, even one that says
// nothing of its tracking (the lab: an off VM showed short_cutover null and
// "not yet proven" while cutover-check said trusted, proven).
func TestShortCutoverAndCutoverCheckAgree(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "off-1", &Origin{Site: "local", Connection: "vc"})
	n.Machine.Tracking = nil // an inventory stored before the field existed
	if s := m.shortCutover(n, nil); s == nil || s.How == "" {
		t.Fatalf("before a job: %+v", s)
	}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// Before a copy the record in question is the one of a running VM
	// (written areas): both say what the table of proven records says. An
	// unproven one is "checked", a proven one "trusted" (VMware's was
	// proven on the lab on 2026-12-03).
	proven := platform.RecordProven("vmware", platform.RecordWrites)
	mode := RecordChecked
	if proven {
		mode = RecordTrusted
	}
	row, c := m.shortCutover(n, j), m.cutoverCheckOf(j)
	if row == nil || row.Proven != proven || row.Record != mode || c.Record.Mode != row.Record || c.Record.Proven != row.Proven {
		t.Fatalf("before a copy (proven %v): row %+v, check %+v", proven, row, c.Record)
	}
	// An off VM's copy left the unchanged check: proven, trusted, in both,
	// and no "not yet proven" in the words.
	j.Memo = &transfer.PassMemo{Tokens: []string{"t0"}}
	row, c = m.shortCutover(n, j), m.cutoverCheckOf(j)
	if row == nil || !row.Proven || row.Record != RecordTrusted || c.Record.Mode != row.Record || !c.Record.Proven || c.Short == nil || c.Short.Proven != row.Proven {
		t.Fatalf("after a copy of an off VM: row %+v, check %+v", row, c.Record)
	}
	if strings.Contains(strings.ToLower(row.Why), "not yet proven") {
		t.Fatalf("words: %s", row.Why)
	}
}
