package manager

import (
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// The lab, 2026-12-22: the install command run again on a machine that had
// been migrated before gave it an older record of itself, and the migration
// just set up for it lost its source.
func TestInstalledAgainTakesTheRecordAMigrationWaitsFor(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	code, _, err := m.installCode(nil, "", "24h", 24*time.Hour)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	reg := func(id, secret string) *Node {
		t.Helper()
		n, err := m.registerWith(&RegisterReq{ID: id, Secret: secret, Kind: "agent", Name: "app9", Version: "test",
			Machine: &inventory.Machine{Hostname: "app9", MachineID: "dmi=app9;mid=9", NICs: []inventory.NIC{{Name: "eth0", MAC: "02:00:00:00:09:09"}}}}, "192.0.2.90", code, false)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	old := reg("", "")
	m.mu.Lock()
	old.JobID, old.LastSeen = "was", time.Now().Add(-time.Minute*30)
	m.Jobs["was"] = &Job{ID: "was", Name: "app9-old", State: "done", SourceNode: old.ID}
	waits := &Node{ID: "waits", Kind: "agent", Name: "app9", JobID: "now", LastSeen: time.Now().Add(-time.Hour), Machine: old.Machine, Remote: old.Remote, wake: make(chan struct{}, 1)}
	m.Nodes["waits"] = waits
	m.Jobs["now"] = &Job{ID: "now", Name: "app9", State: "ready", SourceNode: "waits"}
	m.mu.Unlock()
	n := reg("", "")
	if n.ID != "waits" {
		t.Fatalf("taken for %s, want the record an unfinished migration waits for", n.ID)
	}
	// With its own identity (the agent keeps it) it stays who it is, online or not.
	if again := reg(n.ID, n.Secret); again.ID != "waits" {
		t.Fatalf("with its own identity: %s", again.ID)
	}
}
