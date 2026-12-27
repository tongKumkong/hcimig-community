package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// stateBytes: everything the manager keeps of its state on disk, for the
// tests that look for what must never be there (passwords, keys).
func stateBytes(t *testing.T, dir string) []byte {
	t.Helper()
	var all bytes.Buffer
	if b, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil {
		all.Write(b)
	}
	filepath.Walk(filepath.Join(dir, stateDir), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			b, _ := os.ReadFile(p)
			all.Write(b)
			all.WriteByte('\n')
		}
		return nil
	})
	return all.Bytes()
}

func startOn(t *testing.T, dir string) (*Manager, error) {
	t.Helper()
	m, err := New(Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err == nil {
		t.Cleanup(m.Close)
	}
	return m, err
}

// fillJobs adds n jobs with their source nodes. m.mu held.
func fillJobs(m *Manager, n int) {
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("j%09d", i)
		src := fmt.Sprintf("s%09d", i)
		m.Nodes[src] = &Node{ID: src, Kind: "agent", Name: fmt.Sprintf("app-%05d", i), LastSeen: time.Now(), JobID: id}
		m.Jobs[id] = &Job{ID: id, Name: fmt.Sprintf("app-%05d_20261203-0900", i), SourceNode: src, Destination: "manual", State: "synced",
			Created: time.Now(), Passes: []Pass{{Start: time.Now(), OK: true, Compared: 1 << 30}}}
	}
	m.save()
}

// A save writes the files of what changed, not the state: one job's
// change is one small file; the index only when the list or the rest
// changed; a node that only reported in is not written again at once.
func TestSaveWritesOnlyWhatChanged(t *testing.T) {
	dir := t.TempDir()
	m, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	fillJobs(m, 2000)
	m.mu.Unlock()
	m.Flush()
	if st := m.sf.last; st.Files < 4000 || !st.Index {
		t.Fatalf("first save after the fill: %+v", st)
	}
	m.mu.Lock()
	j := m.Jobs["j000000042"]
	j.IntervalMin = 30
	m.Nodes["s000000007"].LastSeen = time.Now().Add(time.Second) // alive, nothing else
	m.save()
	m.mu.Unlock()
	m.Flush()
	if st := m.sf.last; st.Files != 1 || st.Index || st.Bytes > 4096 {
		t.Fatalf("one job changed: %+v", st)
	}
	b, err := os.ReadFile(filepath.Join(dir, stateDir, "jobs", "j000000042.json"))
	if err != nil || !bytes.Contains(b, []byte(`"interval_min":30`)) {
		t.Fatalf("job file: %v %s", err, b)
	}
	// Deleted: out of the index, then its file goes.
	m.mu.Lock()
	delete(m.Jobs, "j000000043")
	m.save()
	m.mu.Unlock()
	m.Flush()
	if st := m.sf.last; !st.Index {
		t.Fatalf("a job removed and the index not written: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir, stateDir, "jobs", "j000000043.json")); !os.IsNotExist(err) {
		t.Fatalf("the removed job's file is still there: %v", err)
	}
	m.Close()
	m2, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.Jobs) != 1999 || m2.Jobs["j000000042"].IntervalMin != 30 || m2.Jobs["j000000043"] != nil || len(m2.Nodes) < 2000 {
		t.Fatalf("read back: %d jobs, %d nodes", len(m2.Jobs), len(m2.Nodes))
	}
}

// The single-file layout is read and converted once; the old file is kept
// until the next start; an older release finds a sentence, not a state,
// and refuses to start (it would start empty).
func TestOldLayoutIsConvertedOnce(t *testing.T) {
	dir := t.TempDir()
	old := map[string]interface{}{
		"manager_id": "0a1b2c3d", "admin": strings.Repeat("a", 32),
		"nodes": map[string]interface{}{"s1": map[string]interface{}{"id": "s1", "kind": "agent", "name": "web01", "job_id": "j1"}},
		"jobs": map[string]interface{}{"j1": map[string]interface{}{"id": "j1", "name": "web01_20261203-0900", "source_node": "s1", "destination": "manual", "state": "synced",
			"log": []string{"12-03 09:00:00 one line"}}},
	}
	b, _ := json.Marshal(old)
	os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600)
	m, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.Jobs["j1"] == nil || m.Nodes["s1"] == nil || m.ID != "0a1b2c3d" {
		t.Fatalf("not read: %+v", m.Jobs)
	}
	if kept, err := os.ReadFile(filepath.Join(dir, splitBackup)); err != nil || !bytes.Equal(kept, b) {
		t.Fatalf("the old file is not kept: %v", err)
	}
	stub, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	if string(stub) != stateStub {
		t.Fatalf("state.json: %s", stub)
	}
	// What an older release does with state.json: it cannot read it, so it
	// stops instead of starting with nothing.
	var older Manager
	if err := json.Unmarshal(stub, &older); err == nil {
		t.Fatal("an older release would read the sentence as an empty state")
	}
	if !strings.Contains(string(stub), "This release cannot read it: start the release that wrote it, or a newer one") {
		t.Fatalf("the sentence: %s", stub)
	}
	for _, f := range []string{"index.json", "jobs/j1.json", "nodes/s1.json"} {
		if _, err := os.Stat(filepath.Join(dir, stateDir, f)); err != nil {
			t.Fatal(err)
		}
	}
	m.Close()
	// The next start reads the new layout and lets the old file go.
	m2, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Jobs["j1"] == nil || m2.Admin != strings.Repeat("a", 32) {
		t.Fatalf("second start: %+v", m2.Jobs)
	}
	if _, err := os.Stat(filepath.Join(dir, splitBackup)); !os.IsNotExist(err) {
		t.Fatalf("the old file is still kept after a start in the new layout: %v", err)
	}
	m2.Close()
	// A state written by a newer release (a later format) is refused.
	idx := filepath.Join(dir, stateDir, "index.json")
	ib, _ := os.ReadFile(idx)
	os.WriteFile(idx, bytes.Replace(ib, []byte(`"state_format":2`), []byte(`"state_format":3`), 1), 0o600)
	if _, err := startOn(t, dir); err == nil || !strings.Contains(err.Error(), "written by a newer release (state format 3, this one reads 2)") {
		t.Fatalf("newer format: %v", err)
	}
	// The index lost while state.json is the sentence: refused, not empty.
	os.Remove(idx)
	if _, err := startOn(t, dir); err == nil || !strings.Contains(err.Error(), "restore a backup") {
		t.Fatalf("no index: %v", err)
	}
}

// A crash after the job files and before the index: a job changed then
// keeps its change, a job created then is not there (nobody was told it
// was), and the manager starts.
func TestCrashBetweenJobFileAndIndex(t *testing.T) {
	dir := t.TempDir()
	m, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	fillJobs(m, 10)
	m.mu.Unlock()
	m.Flush()
	m.Close()
	// The crashed save, by hand: one job changed and one created, their
	// files written, the index not.
	m, err = startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Jobs["j000000003"].IntervalMin = 15
	m.Jobs["jnew000001"] = &Job{ID: "jnew000001", Name: "new_20261203-0901", Destination: "manual", State: "new"}
	m.mu.Unlock()
	files, _, _, _, _ := m.sweep(false)
	m.mu.Unlock()
	if len(files) != 2 {
		t.Fatalf("%d files to write", len(files))
	}
	for _, f := range files {
		if err := writeAside(f.path, f.b); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(f.path+".tmp", f.path); err != nil {
			t.Fatal(err)
		}
	}
	// The process dies here: nothing more is written.
	m.sv.mu.Lock()
	m.sv.closed = true
	m.sv.mu.Unlock()
	liveManagers.Delete(dir)
	m2, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.Jobs) != 10 || m2.Jobs["j000000003"].IntervalMin != 15 || m2.Jobs["jnew000001"] != nil {
		t.Fatalf("after the crash: %d jobs, %+v", len(m2.Jobs), m2.Jobs["j000000003"])
	}
	if _, err := os.Stat(filepath.Join(dir, stateDir, "jobs", "jnew000001.json")); !os.IsNotExist(err) {
		t.Fatalf("the unconfirmed job's file stays: %v", err)
	}
}

// A job file that cannot be read: the manager starts with the others,
// names the job in its log and in GET /api/manager, and keeps the file.
func TestCorruptJobFile(t *testing.T) {
	dir := t.TempDir()
	m, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	fillJobs(m, 5)
	m.mu.Unlock()
	m.Flush()
	m.Close()
	p := filepath.Join(dir, stateDir, "jobs", "j000000002.json")
	os.WriteFile(p, []byte(`{"id":"j000000002","name":`), 0o600) // torn by a disk fault
	log := &lockedBuf{}
	m2, err := New(Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: log})
	if err != nil {
		t.Fatalf("the manager did not start: %v", err)
	}
	t.Cleanup(m2.Close)
	if len(m2.Jobs) != 4 || m2.Jobs["j000000002"] != nil {
		t.Fatalf("%d jobs", len(m2.Jobs))
	}
	m2.mu.Lock()
	v := m2.managerView()
	m2.mu.Unlock()
	if u, _ := v["unreadable"].([]string); len(u) != 1 || u[0] != "job app-00002_20261203-0900 (j000000002)" {
		t.Fatalf("/api/manager: %v", v["unreadable"])
	}
	ents, _ := os.ReadDir(filepath.Join(dir, stateDir, "jobs"))
	kept := false
	for _, e := range ents {
		kept = kept || strings.HasPrefix(e.Name(), "j000000002.json.unreadable-")
	}
	if !kept {
		t.Fatal("the unreadable file was not kept")
	}
	if s := log.String(); !strings.Contains(s, "job app-00002_20261203-0900 (j000000002) could not be read from state/jobs/j000000002.json") {
		t.Fatalf("log: %.2000s", s)
	}
}

// lockedBuf: a log the manager writes from its goroutines and the test
// reads (under its lock: the race detector).
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Close waits for a write that began before it: what it wrote afterwards lay in
// a directory that was being taken away, or beside a manager started anew there.
func TestCloseWaitsForTheWriteThatRuns(t *testing.T) {
	m, _ := testManager(t)
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	m.sv.mu.Lock()
	m.sv.writing = true
	m.sv.mu.Unlock()
	closed := make(chan struct{})
	go func() { m.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("closed while a write was under way")
	case <-time.After(50 * time.Millisecond):
	}
	m.sv.mu.Lock()
	m.sv.writing = false
	m.sv.cond.Broadcast()
	m.sv.mu.Unlock()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("not closed after the write had ended")
	}
}
