package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// M: an older agent that runs as the service is asked to update itself
// between copies, never during one; a copy waits for an update under way
// (not a cutover); the update ends when it reports the new version; a copy
// on an older agent says so on the job.
func TestAgentUpdatesItselfBetweenCopies(t *testing.T) {
	m, _ := testManager(t)
	m.cfg.Version = "2026.12.03.0900"
	reg := func(ver string, service bool) *Node {
		n, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "web01", Version: ver, Service: service,
			Machine: &inventory.Machine{Hostname: "web01", NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:31"}}}}, "192.0.2.31", m.AgentKey, false)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	cmds := func(n *Node) []string {
		q, err := m.poll(n.ID, n.Secret, nil, time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range q {
			out = append(out, c.Cmd)
		}
		return out
	}

	// Not the service (run in a terminal): never asked.
	n := reg("2026.12.03.0133", false)
	if c := cmds(n); len(c) != 0 {
		t.Fatalf("an agent in a terminal was asked: %v", c)
	}
	// The service, while a copy runs from it: not asked.
	n = reg("2026.12.03.0133", true)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State = "syncing"
	m.mu.Unlock()
	if c := cmds(n); len(c) != 0 {
		t.Fatalf("asked during a copy: %v", c)
	}
	// Between copies: asked once, with the manager's version.
	m.mu.Lock()
	j.State = "synced"
	m.mu.Unlock()
	if c := cmds(n); len(c) != 1 || c[0] != "update" {
		t.Fatalf("between copies: %v", c)
	}
	if c := cmds(n); len(c) != 0 {
		t.Fatalf("asked again at once: %v", c)
	}
	// A copy waits for it.
	m.mu.Lock()
	why := m.agentUpdateGate(m.Nodes[n.ID])
	m.mu.Unlock()
	if !strings.Contains(why, "is updating itself to 2026.12.03.0900") {
		t.Fatalf("gate: %q", why)
	}
	// It reports in on the new version: done.
	n = reg("2026.12.03.0900", true)
	m.mu.Lock()
	u, why := m.Nodes[n.ID].Updating, m.agentUpdateGate(m.Nodes[n.ID])
	m.mu.Unlock()
	if u != nil || why != "" {
		t.Fatalf("after the update: %+v %q", u, why)
	}
	// Development builds are never compared.
	m.cfg.Version = "dev"
	n = reg("2026.12.03.0133", true)
	if c := cmds(n); len(c) != 0 {
		t.Fatalf("a development manager asked: %v", c)
	}
}
