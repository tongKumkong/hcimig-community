package manager

import (
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// The copy that compares everything: the next copy re-reads the new VM's
// disks (Rehash) after a copy whose source report was caught wrong (such a
// copy sent some blocks twice), and when a person asks (action verify).
// It is cleared by a copy that ended well with it.
func TestVerifyCopyRereadsTheDestination(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now()}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t"}
	m.Jobs["j1"] = j
	syncCmd := func() Command {
		t.Helper()
		for _, c := range src.queue {
			if c.Cmd == "sync" {
				src.queue = nil
				return c
			}
		}
		t.Fatalf("no sync command queued: %+v", src.queue)
		return Command{}
	}
	start := func() Command {
		t.Helper()
		src.queue = nil
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		return syncCmd()
	}
	if c := start(); c.Rehash {
		t.Fatal("a plain copy re-reads the destination")
	}
	m.passDone(j, &transfer.SendResult{ReportWrong: true}, "")
	if !j.RehashNext {
		t.Fatal("after a wrong report the next copy must re-read the destination")
	}
	j.State = "ready"
	if c := start(); !c.Rehash || c.Last != nil {
		t.Fatalf("next copy: rehash %v, memo %+v", c.Rehash, c.Last)
	}
	m.passDone(j, nil, "connection lost") // not cleared by a failed copy
	if !j.RehashNext {
		t.Fatal("a failed verify copy must be repeated")
	}
	j.State = "ready"
	start()
	m.passDone(j, &transfer.SendResult{}, "")
	if j.RehashNext {
		t.Fatal("a verify copy that ended well clears the flag")
	}
	// Asked by a person.
	j.State, j.busy = "synced", ""
	m.mu.Unlock()
	err := m.Action("j1", "verify", "")
	m.mu.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if c := syncCmd(); !c.Rehash {
		t.Fatal("verify must send a copy that re-reads the destination")
	}
}
