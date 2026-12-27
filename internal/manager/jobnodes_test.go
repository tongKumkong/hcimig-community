package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// A machine's own answer is all that its page has of the source and of the new
// VM. Without the agent's files the page said of every agent that it was too old
// to be removed; without what the agent knows, the Cut over dialog of a Linux
// machine offered no services to stop.
func TestAMachinesAnswerHasAllItsPageReadsOfTheSource(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	now := time.Now()
	m.mu.Lock()
	m.Nodes["s1"] = &Node{ID: "s1", Kind: "agent", Name: "app01", LastSeen: now, Secret: "a-secret", NextSecret: "b-secret", JobID: "j1", IPs: []string{"192.0.2.1"},
		Machine: &inventory.Machine{Platform: "linux", OS: "Linux"}, Status: []byte(`{"x":1}`), Service: true, Knows: []string{"services-back", "late-stop"},
		AgentFiles: &inventory.AgentFiles{OS: "linux", Program: "/usr/local/bin/hcimig"}, Updating: &AgentUpdate{To: "2026.12.26.0001"}, Removal: &Removal{State: "partial"},
		SetBack: &SetBack{From: "192.0.2.1"}, SignedIn: &NodePeople{People: 2}, OpenFiles: &OpenFiles{Files: 1}, Power: "on", Rest: &now, WAN: true, ClockOffMS: 90000, ClockAt: &now, wake: make(chan struct{}, 1)}
	m.Nodes["r1"] = &Node{ID: "r1", Kind: "receiver", Name: "hcimig-1", LastSeen: now, Secret: "c-secret", JobID: "j1", DiskMB: []int64{1024}, DiskData: []bool{true}, wake: make(chan struct{}, 1)}
	m.Nodes["r2"] = &Node{ID: "r2", Kind: "receiver", Name: "hcimig-2", LastSeen: now, Secret: "d-secret", IPs: []string{"192.0.2.9"}, DiskMB: []int64{1024}, DiskData: []bool{true}, wake: make(chan struct{}, 1)}
	m.Jobs["j1"] = &Job{ID: "j1", Name: "app01", SourceNode: "s1", Receiver: "r1", State: "synced", Destination: "manual", Token: "t-secret", Spec: &dest.VMSpec{Name: "app01"}, Created: now}
	m.mu.Unlock()

	code, jv := api(t, m, srv, "GET", "/api/jobs/j1", nil)
	rows := map[string]map[string]interface{}{}
	for _, n := range jv["nodes"].([]interface{}) {
		row := n.(map[string]interface{})
		rows[row["id"].(string)] = row
	}
	if code != 200 || len(rows) != 2 {
		t.Fatalf("%d: %v", code, jv["nodes"])
	}
	for _, k := range []string{"ips", "machine", "status", "service", "knows", "agent_files", "uninstall_command", "updating", "removal", "set_back", "signed_in", "open_files", "power", "reader_ended", "wan", "clock_off_ms", "clock_at"} {
		if rows["s1"][k] == nil {
			t.Errorf("the source comes without %q", k)
		}
	}
	if rows["r1"]["disk_data"] == nil {
		t.Error("the new VM comes without what is on its disks")
	}
	// A new VM that is free to be picked: whether its disks are empty is what a
	// person must know of it.
	_, nv := api(t, m, srv, "GET", "/api/nodes?free=1&kind=receiver", nil)
	free := nv["nodes"].([]interface{})
	if len(free) != 1 || free[0].(map[string]interface{})["disk_data"] == nil || free[0].(map[string]interface{})["ips"] == nil {
		t.Errorf("a free new VM: %v", free)
	}
	for _, row := range rows {
		for k, v := range row {
			if s, _ := v.(string); strings.Contains(k, "secret") || strings.HasSuffix(s, "-secret") {
				t.Errorf("a secret goes out as %q", k)
			}
		}
	}
}
