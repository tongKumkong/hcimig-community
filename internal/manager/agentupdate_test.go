package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// M: an older agent that runs as the service is asked to update itself
// between copies, never during one; a copy waits for an update under way (a
// cutover too: sourcewait_test.go); the update ends when it reports the new version; a copy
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
	// A copy the manager lost sight of and has a try planned for (its own
	// restart): it may still run on the agent, so not asked either; and
	// the try that is due while something makes the copy wait writes no
	// "started" line (the lab, release 145's start: one every 15 s).
	m.mu.Lock()
	at := time.Now().Add(time.Minute)
	j.State, j.LostPass, j.RetryAt, j.RetryNo, j.RetryMax = "failed", 1, &at, 1, 5
	m.mu.Unlock()
	if c := cmds(n); len(c) != 0 {
		t.Fatalf("asked while a lost copy may still run: %v", c)
	}
	m.mu.Lock()
	j.LostPass, j.RetryAt, j.RetryNo, j.RetryMax = 0, nil, 0, 0
	// Between copies: asked once, with the manager's version.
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
	why, _ := m.agentUpdateGate(m.Nodes[n.ID])
	m.mu.Unlock()
	if !strings.Contains(why, "is updating itself to 2026.12.03.0900") {
		t.Fatalf("gate: %q", why)
	}
	// An automatic try that is due meanwhile waits too, and does not say
	// that it started.
	m.mu.Lock()
	m.Nodes["rcv-u"] = &Node{ID: "rcv-u", Kind: "receiver", Name: "vm-u", LastSeen: time.Now(), Secret: "x", JobID: j.ID, IPs: []string{"192.0.2.77"}, wake: make(chan struct{}, 1)}
	j.Receiver = "rcv-u"
	due := time.Now().Add(-time.Second)
	j.State, j.RetryAt, j.RetryNo, j.RetryMax = "failed", &due, 1, 5
	before := len(j.Passes)
	m.runRetry(j)
	waits := j.State == "failed" && j.RetryAt != nil && len(j.Passes) == before && strings.Contains(j.Detail, "is updating itself") && !strings.Contains(strings.Join(j.Log, "\n"), "automatic try")
	said := fmt.Sprintf("state %q, retry %v, passes %d (before %d), detail %q\n%s", j.State, j.RetryAt != nil, len(j.Passes), before, j.Detail, strings.Join(j.Log, "\n"))
	j.State, j.RetryAt, j.RetryNo, j.RetryMax, j.Detail = "synced", nil, 0, 0, ""
	m.mu.Unlock()
	if !waits {
		t.Fatalf("a try that only waits: %s", said)
	}
	// It reports in on the new version: done.
	n = reg("2026.12.03.0900", true)
	m.mu.Lock()
	u := m.Nodes[n.ID].Updating
	why, _ = m.agentUpdateGate(m.Nodes[n.ID])
	m.mu.Unlock()
	if u != nil || why != "" {
		t.Fatalf("after the update: %+v %q", u, why)
	}
	// Development builds are never compared. (The copy that waited for the update had
	// begun with its end; no poll took the order for it, so this enrolment gives it again.)
	m.cfg.Version = "dev"
	n = reg("2026.12.03.0133", true)
	if c := cmds(n); strings.Join(c, " ") != "sync" {
		t.Fatalf("a development manager asked: %v", c)
	}
}

// The lab, 2026-12-25: a source was told to remove hcimig while it was off the
// network. It came back a day later with its agent, and from then on that old
// order counted as a copy that runs: its program stayed on the old release.
func TestAgentThatWasNotRemovedIsUpdated(t *testing.T) {
	m, _ := testManager(t)
	m.cfg.Version = "2026.12.03.0900"
	n, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "web01", Version: "2026.12.03.0133", Service: true,
		Machine: &inventory.Machine{Hostname: "web01", NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:31"}}}}, "192.0.2.31", m.AgentKey, false)
	if err != nil {
		t.Fatal(err)
	}
	asked := func(at time.Time) int {
		// (It was told again since it came back, and did not answer: removalAgain.)
		m.locked(func() { n.Removal, n.removalTold = &Removal{State: "unreachable", At: at}, removalTries })
		q, err := m.poll(n.ID, n.Secret, nil, time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		c := 0
		for _, o := range q {
			if o.Cmd == "update" {
				c++
			}
		}
		return c
	}
	if c := asked(time.Now()); c != 0 {
		t.Fatal("asked to update itself while it may be removing itself")
	}
	if c := asked(time.Now().Add(-removalWait - time.Second)); c != 1 {
		t.Fatalf("an agent that was not removed was asked %d times to update itself, want 1", c)
	}
}
