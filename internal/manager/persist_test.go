package manager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type diskState struct {
	Nodes map[string]*Node `json:"nodes"`
	Jobs  map[string]*Job  `json:"jobs"`
}

func stateOnDisk(t *testing.T, m *Manager) diskState {
	t.Helper()
	dir := filepath.Join(m.cfg.DataDir, stateDir)
	b, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var idx struct {
		Jobs []struct {
			ID string `json:"id"`
		} `json:"jobs_index"`
		Nodes []string `json:"node_ids"`
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		t.Fatalf("index.json: %v", err)
	}
	st := diskState{Nodes: map[string]*Node{}, Jobs: map[string]*Job{}}
	for _, r := range idx.Jobs {
		var j Job
		b, err := os.ReadFile(filepath.Join(dir, "jobs", r.ID+".json"))
		if err != nil || json.Unmarshal(b, &j) != nil {
			t.Fatalf("job %s: %v", r.ID, err)
		}
		st.Jobs[r.ID] = &j
	}
	for _, id := range idx.Nodes {
		var n Node
		b, err := os.ReadFile(filepath.Join(dir, "nodes", id+".json"))
		if err != nil || json.Unmarshal(b, &n) != nil {
			t.Fatalf("node %s: %v", id, err)
		}
		st.Nodes[id] = &n
	}
	return st
}

// Many changes in a row are one write, and the lock is not held while the
// file is written; Flush puts everything on disk; the file reads back.
func TestChangesAreWrittenTogether(t *testing.T) {
	old := saveEvery
	saveEvery = time.Hour // only an explicit flush writes in this test
	defer func() { saveEvery = old }()
	m, _ := collectorManager(t, t.TempDir())
	src := agentWithFiles(t, m, "web01", "00:50:56:00:00:01", linuxFiles())
	before := atomic.LoadInt64(&writeCount)
	m.mu.Lock()
	for i := 0; i < 1000; i++ {
		m.save()
	}
	m.Nodes[src.ID].Name = "web01-renamed"
	m.save()
	m.mu.Unlock()
	m.Flush()
	if n := atomic.LoadInt64(&writeCount) - before; n > 2 {
		t.Fatalf("1,001 changes were %d writes", n)
	}
	if st := stateOnDisk(t, m); st.Nodes[src.ID] == nil || st.Nodes[src.ID].Name != "web01-renamed" {
		t.Fatal("the last change is not on disk after Flush")
	}
}

// A cutover's final pass reaches the source only once the state that
// ordered it is on disk, and a VM created on a destination is on disk
// before the job goes on.
func TestOrdersThatCannotBeTakenBackAreOnDiskFirst(t *testing.T) {
	old := saveEvery
	saveEvery = time.Hour
	defer func() { saveEvery = old }()
	m, _ := collectorManager(t, t.TempDir())
	src := agentWithFiles(t, m, "db01", "00:50:56:00:00:02", linuxFiles())
	j, _ := readyJob(t, m, src, &Job{Name: "db01"})
	if st := stateOnDisk(t, m); st.Jobs[j.ID] == nil || st.Jobs[j.ID].VM == nil {
		t.Fatal("the created VM is not on disk")
	}
	atOnce(m, j)
	if err := m.Action(j.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	cmds := pollCmds(t, m, src, nil)
	if len(cmds) != 1 || !cmds[0].Final {
		t.Fatalf("%+v", cmds)
	}
	if st := stateOnDisk(t, m); st.Jobs[j.ID].State != "cutover" {
		t.Fatalf("the final pass was handed over while the disk says %q", st.Jobs[j.ID].State)
	}
}

// A manager started again on the same directory in the same process takes
// over what the first had not written yet.
func TestRestartInProcessKeepsUnwrittenChanges(t *testing.T) {
	old := saveEvery
	saveEvery = time.Hour
	defer func() { saveEvery = old }()
	dir := t.TempDir()
	m, _ := collectorManager(t, dir)
	src := agentWithFiles(t, m, "app01", "00:50:56:00:00:03", linuxFiles())
	m2, _ := collectorManager(t, dir)
	if m2.Nodes[src.ID] == nil {
		t.Fatal("the node registered just before the restart is gone")
	}
}
