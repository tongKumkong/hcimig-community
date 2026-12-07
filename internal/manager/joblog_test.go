package manager

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A job's log is a file of its own: state.json does not carry it, the job
// keeps its end in memory, the whole log is in GET /api/jobs/{id}, the
// report and the backup; a state of an older build (logs inside) is read
// and its logs moved; a restore puts the files back.
func TestJobLogsLiveOutsideTheState(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	mapNode(m, "n1", "app-1", &Origin{Site: "local"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "n1", Destination: "hci-a"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	for i := 0; i < 120; i++ {
		j.logf("line %03d of the job's log", i)
	}
	m.save()
	m.mu.Unlock()
	m.Flush()
	st := stateBytes(t, m.cfg.DataDir)
	if strings.Contains(string(st), "of the job's log") {
		t.Fatal("state.json still carries the log")
	}
	m.mu.Lock()
	tail := len(j.Log)
	m.mu.Unlock()
	if tail != logTail {
		t.Fatalf("in memory: %d lines, want %d", tail, logTail)
	}
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	_, s := get(t, srv.URL+"/api/jobs/"+j.ID, hdr)
	if !strings.Contains(s, "line 000 of") || !strings.Contains(s, "line 119 of") {
		t.Fatalf("the whole log is not in the job: %.300s", s)
	}
	m.mu.Lock()
	j.logf("not written yet")
	full := m.fullLog(j)
	m.mu.Unlock()
	if !strings.HasSuffix(full[len(full)-1], "not written yet") || !strings.Contains(strings.Join(full, "\n"), "line 000 of") {
		t.Fatalf("whole log with unwritten lines: %d lines, last %q", len(full), full[len(full)-1])
	}
	// The backup carries the logs.
	_, s = get(t, srv.URL+"/api/backup", hdr)
	var b Backup
	if err := json.Unmarshal([]byte(s), &b); err != nil || len(b.JobLogs[j.ID]) < 120 {
		t.Fatalf("backup logs: %v %d", err, len(b.JobLogs[j.ID]))
	}
	// Restored on another data directory: the files come back.
	dir := t.TempDir()
	raw, _ := json.Marshal(b)
	os.WriteFile(filepath.Join(dir, "restore-pending.json"), raw, 0o600)
	if err := applyRestore(dir); err != nil {
		t.Fatal(err)
	}
	if ls := readLogFile(filepath.Join(dir, "joblogs", j.ID+".jsonl")); len(ls) < 120 {
		t.Fatalf("restored log: %d lines", len(ls))
	}
	// An older state, logs inside: read, the last lines kept in memory, the
	// rest moved to the file at the first save.
	m2, _ := testManager(t)
	m2.mu.Lock()
	old := &Job{ID: "oldjob0001", Name: "old", State: "done"}
	for i := 0; i < 50; i++ {
		old.Log = append(old.Log, fmt.Sprintf("old line %02d", i))
	}
	m2.Jobs[old.ID] = old
	m2.loadLogs()
	m2.save()
	m2.mu.Unlock()
	m2.Flush()
	if ls := readLogFile(m2.jobLogPath(old.ID)); len(ls) != 50 || ls[0] != "old line 00" {
		t.Fatalf("moved log: %d lines", len(ls))
	}
	m2.mu.Lock()
	n := len(old.Log)
	m2.mu.Unlock()
	if n != logTail {
		t.Fatalf("old job keeps %d lines in memory", n)
	}
	// A deleted job's log goes too.
	m2.mu.Lock()
	delete(m2.Jobs, old.ID)
	m2.forgetLog(old.ID)
	m2.save()
	m2.mu.Unlock()
	m2.Flush()
	if _, err := os.Stat(m2.jobLogPath(old.ID)); err == nil {
		t.Fatal("the log of a deleted job stays")
	}
	if validJobID("../x") || !validJobID(j.ID) {
		t.Fatal("job id check")
	}
}
