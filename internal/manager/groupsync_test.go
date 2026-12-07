package manager

import (
	"os"
	"path/filepath"
	"testing"
)

// A crash inside a group write, after the files were written aside and
// before any was renamed: every job is its old whole file, the .tmp files
// are not read, and the next save of the same jobs replaces them.
func TestCrashInsideAGroupWriteKeepsTheOldFiles(t *testing.T) {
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
	m, err = startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	for _, id := range []string{"j000000003", "j000000004", "j000000005"} {
		m.Jobs[id].IntervalMin = 15
	}
	m.mu.Unlock()
	files, _, _, _, _ := m.sweep(false)
	m.mu.Unlock()
	if len(files) != 3 {
		t.Fatalf("%d files to write", len(files))
	}
	for _, f := range files {
		if err := writeAside(f.path, f.b); err != nil {
			t.Fatal(err)
		}
	}
	// The process dies here: written aside, not renamed.
	m.sv.mu.Lock()
	m.sv.closed = true
	m.sv.mu.Unlock()
	liveManagers.Delete(dir)
	m2, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.Jobs) != 10 {
		t.Fatalf("%d jobs", len(m2.Jobs))
	}
	for _, id := range []string{"j000000003", "j000000004", "j000000005"} {
		if m2.Jobs[id].IntervalMin == 15 {
			t.Fatalf("%s: the change that was never confirmed is there", id)
		}
	}
	// The next save writes them whole again.
	m2.mu.Lock()
	m2.Jobs["j000000004"].IntervalMin = 20
	m2.save()
	m2.mu.Unlock()
	m2.Flush()
	if _, err := os.Stat(filepath.Join(dir, stateDir, "jobs", "j000000004.json.tmp")); !os.IsNotExist(err) {
		t.Fatalf("the aside file stays: %v", err)
	}
}
