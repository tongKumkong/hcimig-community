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

// The manager's export holds every machine's copy log of the last 24 hours
// (owner 2026-12-09: one export with everything; a machine's own export
// stays that machine only): a folder per machine, the quiet ones left out,
// the ones past the cap named.
func TestManagerBundleHasMachineTrails(t *testing.T) {
	m := managerAt(t, t.TempDir(), false)
	m.mu.Lock()
	for _, id := range []string{"ja", "jb", "jold"} {
		m.Jobs[id] = &Job{ID: id, Name: "mig " + id, State: "synced", SourceNode: "s1"}
	}
	m.mu.Unlock()
	for _, id := range []string{"ja", "jb", "jold"} {
		m.store.append(&trace.Event{T: time.Now(), Seq: 1, Level: trace.Info, Job: id, Step: "pass.done", Msg: "pass done for " + id + " token=secret-value-1234567890"})
	}
	m.store.closeAll()
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(m.store.jobPath("jold"), old, old); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	order, err := m.prepareManagerBundle(tmp)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(order, " ")
	for _, want := range []string{"machines/mig-ja-ja/trail.txt", "machines/mig-ja-ja/steps.txt", "machines/mig-ja-ja/job.json", "machines/mig-jb-jb/trail.txt"} {
		if !strings.Contains(all, want) {
			t.Fatalf("%s is not in the export: %s", want, all)
		}
	}
	if strings.Contains(all, "jold") || strings.Contains(all, "trail.jsonl") || strings.Contains(all, "machines-omitted.txt") {
		t.Fatalf("a quiet machine, the JSON trail or an omitted list is in the export: %s", all)
	}
	b, _ := os.ReadFile(filepath.Join(tmp, "machines/mig-ja-ja/trail.txt"))
	if !strings.Contains(string(b), "pass done for ja") || strings.Contains(string(b), "pass done for jb") {
		t.Fatalf("trail of ja: %s", b)
	}
	// It goes into the archive under its folder.
	var buf strings.Builder
	if err := writeBundleFiles(&buf, tmp, "x", order); err != nil {
		t.Fatal(err)
	}
	// Past the cap: the one that wrote last stays, the other is named.
	oldMax := mbundleMaxJobs
	mbundleMaxJobs = 1
	defer func() { mbundleMaxJobs = oldMax }()
	tmp2 := t.TempDir()
	order, err = m.prepareManagerBundle(tmp2)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range order {
		if strings.HasSuffix(f, "/trail.txt") {
			n++
		}
	}
	om, _ := os.ReadFile(filepath.Join(tmp2, "machines-omitted.txt"))
	if n != 1 || !strings.HasPrefix(string(om), "1 machines") {
		t.Fatalf("%d trails, omitted: %.80s", n, om)
	}
	// A machine's own export still has its whole trail in both forms.
	tmp3 := t.TempDir()
	snap, _ := m.snapshot("ja")
	if err := m.prepareBundle(tmp3, "ja", snap); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"trail.jsonl", "trail.txt", "steps.txt", "manager-tail.jsonl"} {
		if _, err := os.Stat(filepath.Join(tmp3, f)); err != nil {
			t.Fatalf("machine export: %v", err)
		}
	}
}
