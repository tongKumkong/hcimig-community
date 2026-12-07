package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// A verify copy that is lost (the lab: its collector was replaced under
// it) is retried by itself as a verify again, and its result is recorded
// once, by the copy that ended well.
func TestLostVerifyIsRetriedAsAVerify(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now()}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "web01", SourceNode: "s", Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t",
		Passes: []Pass{{Start: time.Now().Add(-time.Hour), OK: true}}}
	m.Jobs["j1"] = j
	m.track(j)
	m.mu.Unlock()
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
	if err := m.Action("j1", "verify", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := syncCmd(); !c.Rehash {
		t.Fatal("verify: not a compare-everything copy")
	}
	m.passDone(j, nil, "the reader was restarted while the pass ran: connection reset by peer")
	if j.RetryAt == nil || !j.RehashNext {
		t.Fatalf("the lost verify is not retried as a verify: retry %v, rehash_next %v (%s)", j.RetryAt, j.RehashNext, j.Detail)
	}
	past := m.now().Add(-time.Second)
	j.RetryAt = &past
	m.runRetry(j)
	if c := syncCmd(); !c.Rehash || c.Last != nil {
		t.Fatalf("the automatic retry: rehash %v, memo %+v", c.Rehash, c.Last)
	}
	m.passDone(j, &transfer.SendResult{Disks: []transfer.DiskStats{{Size: 60 << 30}}}, "")
	if j.RehashNext || !j.Passes[len(j.Passes)-1].Rehash || !j.Passes[len(j.Passes)-1].OK {
		t.Fatalf("after the retry: rehash_next %v, last pass %+v", j.RehashNext, j.Passes[len(j.Passes)-1])
	}
	results := 0
	for _, e := range m.tr.Recent(2000) {
		if e.Job == "j1" && e.Step == "copy.verify" && e.Ph == trace.PhOK {
			results++
			if !strings.Contains(e.Msg, "compared every block: 60") || !strings.Contains(e.Msg, "differences repaired: 0") {
				t.Errorf("result: %s", e.Msg)
			}
		}
	}
	if results != 1 {
		t.Fatalf("%d copy.verify results recorded, want 1", results)
	}
}
