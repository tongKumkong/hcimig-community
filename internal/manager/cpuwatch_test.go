package manager

import (
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// A copy whose sender spends most of its time hashing and compressing, for
// long enough, is flagged with whose CPU it is; short or balanced passes
// are not, and the flag goes when another stage leads.
func TestCPUBound(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "syncing", Destination: "manual", Path: "auto",
		Spec: &dest.VMSpec{Name: "j1"}, PassNo: 1}
	m.Jobs["j1"] = j
	packed := &transfer.Progress{ReadMS: 40000, PackMS: 200000, SendMS: 20000}
	for _, tc := range []struct {
		n    *Node
		who  string
		name string
	}{
		{&Node{Kind: "agent", Machine: &inventory.Machine{Platform: "nutanix"}}, "manager", ""},
		{&Node{Kind: "agent", Via: "hcimig-collector-ab12", Machine: &inventory.Machine{Platform: "nutanix"}}, "collector", "hcimig-collector-ab12"},
		{&Node{Kind: "hyperv-host", Name: "HV01"}, "hyperv-host", "HV01"},
		{&Node{Kind: "agent", Machine: &inventory.Machine{Platform: "linux"}}, "source", ""},
	} {
		j.CPUBound = nil
		m.cpuWatch(j, tc.n, packed)
		if j.CPUBound == nil || j.CPUBound.Who != tc.who || j.CPUBound.Name != tc.name || j.CPUBound.Pct != 76 {
			t.Fatalf("%s: %+v", tc.who, j.CPUBound)
		}
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "held back by the source machine's own CPU") {
		t.Fatalf("not in the job log: %v", j.Log)
	}
	n := &Node{Kind: "agent", Machine: &inventory.Machine{Platform: "vmware"}}
	// Short so far: not judged.
	j.CPUBound = nil
	m.cpuWatch(j, n, &transfer.Progress{ReadMS: 1000, PackMS: 60000, SendMS: 1000})
	if j.CPUBound != nil {
		t.Fatal("flagged after one minute")
	}
	// Reading leads: not CPU-bound; a flag already there goes.
	m.cpuWatch(j, n, packed)
	m.cpuWatch(j, n, &transfer.Progress{ReadMS: 400000, PackMS: 200000, SendMS: 20000})
	if j.CPUBound != nil {
		t.Fatal("still flagged while reading the source is the slow part")
	}
}
