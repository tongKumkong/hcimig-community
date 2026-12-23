package manager

import (
	"hcimig/internal/nutanix"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func TestShortCutoverField(t *testing.T) {
	m := &Manager{Nodes: map[string]*Node{}}
	hv := &Node{ID: "n1", Machine: &inventory.Machine{Platform: "hyperv", Tracking: &inventory.Tracking{Short: false, How: "Hyper-V resilient change tracking",
		Why: "this VM's configuration version is 5.0: every copy compares the whole disk; upgrade the configuration version"}}}
	s := m.shortCutover(hv, nil)
	if s == nil || s.Short || !strings.Contains(s.Why, "5.0") || !s.Proven {
		t.Fatalf("%+v", s)
	}
	// A source that can, whose last copy left a record: short, reads "written".
	// (A Nutanix VM: its tracking follows its setting, auto by default.)
	nx := &Node{ID: "n2", Machine: &inventory.Machine{Platform: "nutanix", Tracking: &inventory.Tracking{Short: true, How: "Nutanix changed regions", Why: "x"}}}
	m.Nodes["n2"] = nx
	end := time.Now().Add(-90 * time.Second)
	j := &Job{ID: "j", SourceNode: "n2", State: "synced", Passes: []Pass{{OK: true, Start: end.Add(-30 * time.Second), Seconds: 30}},
		Memo: &transfer.PassMemo{Tokens: []string{""}, Changes: []string{"nutanix-crt1 snap=a"}}}
	s = m.shortCutover(nx, j)
	if !s.Short || s.Reads != "written" {
		t.Fatalf("%+v", s)
	}
	f := m.forecastFor(j)
	if f.Reads != "written" || f.How != nutanix.PDTrackingHow || f.LastCopyAt == nil || f.LastCopyAgeS < 85 || f.LastCopyAgeS > 100 {
		t.Fatalf("forecast %+v", f)
	}
	// The same source whose last copy could not use it: not short, and why.
	j.Memo.Changes = []string{""}
	s = m.shortCutover(nx, j)
	if s.Short || s.Reads != "all" || !strings.Contains(s.Why, nutanix.PDTrackingHow+" was not available") {
		t.Fatalf("%+v", s)
	}
	// VMware with change tracking switched off in Settings.
	vm := &Node{Machine: &inventory.Machine{Platform: "vmware", Tracking: &inventory.Tracking{Short: true, How: "VMware changed-block tracking", Why: "y"}}}
	m.Options.NoChangeTracking = true
	if s := m.shortCutover(vm, nil); s.Short || !strings.Contains(s.Why, "switched off in Settings") {
		t.Fatalf("%+v", s)
	}
	// Kinds whose reader says nothing: by kind.
	// Linux's block trace counts as proven since 2026-12-21 (a site
	// migration), the Windows agent's since 2026-12-23 (the owner's word).
	for _, p := range []string{"linux", "windows"} {
		if s := m.shortCutover(&Node{Machine: &inventory.Machine{Platform: p}}, nil); s == nil || !s.Short || !s.Proven || s.Record != RecordTrusted {
			t.Fatalf("%s: %+v", p, s)
		}
	}
	if m.shortCutover(&Node{}, nil) != nil {
		t.Fatal("no machine, no field")
	}
}
