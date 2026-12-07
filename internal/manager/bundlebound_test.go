package manager

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// A manager with many nodes: the bundle takes the nodes that wrote last,
// fewer events of each, and names the others.
func TestManagerBundleIsBounded(t *testing.T) {
	m := managerAt(t, t.TempDir(), false)
	for i := 0; i < mbundleMaxNodes+50; i++ {
		for k := 0; k < 3; k++ {
			m.store.append(&trace.Event{T: time.Now(), Seq: uint64(k + 1), Level: trace.Info, NodeID: fmt.Sprintf("n%03d", i), Msg: "x"})
		}
	}
	for k := 0; k < mbundleMaxNodeEvent+10; k++ {
		m.store.append(&trace.Event{T: time.Now(), Seq: uint64(k + 10), Level: trace.Info, NodeID: "n249", Msg: "busy"})
	}
	m.store.closeAll()
	tmp := t.TempDir()
	order, err := m.prepareManagerBundle(tmp)
	if err != nil {
		t.Fatal(err)
	}
	nodes := 0
	for _, f := range order {
		if strings.HasPrefix(f, "node-") {
			nodes++
		}
	}
	if nodes != mbundleMaxNodes || !strings.Contains(strings.Join(order, " "), "nodes-omitted.txt") {
		t.Fatalf("%d node files", nodes)
	}
	if n := len(readEvents(t, filepath.Join(tmp, "node-n249.jsonl"))); n != mbundleMaxNodeEvent {
		t.Fatalf("busy node: %d events", n)
	}
	b, _ := os.ReadFile(filepath.Join(tmp, "nodes-omitted.txt"))
	if !strings.HasPrefix(string(b), "50 nodes") {
		t.Fatalf("omitted: %.80s", b)
	}
}
