package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The command as finalize.sh calls it. What it does to a volume: internal/source.
func TestNTFSJournalCommand(t *testing.T) {
	name := filepath.Join(t.TempDir(), "disk")
	fat := make([]byte, 1<<20)
	copy(fat[3:], "MSDOS5.0")
	if err := os.WriteFile(name, fat, 0600); err != nil {
		t.Fatal(err)
	}
	if line, code := ntfsJournalRun([]string{name}); line != "none" || code != 0 {
		t.Errorf("a volume that is not NTFS: %q, %d", line, code)
	}
	copy(fat[3:], "NTFS    ")
	os.WriteFile(name, fat, 0600)
	if line, code := ntfsJournalRun([]string{name}); code != 1 || line != "its boot sector makes no sense" {
		t.Errorf("a broken volume: %q, %d", line, code)
	}
	if line, code := ntfsJournalRun([]string{name + ".none"}); code != 1 || !strings.Contains(line, "no such file") {
		t.Errorf("no such device: %q, %d", line, code)
	}
	if line, code := ntfsJournalRun(nil); code != 2 || !strings.HasPrefix(line, "usage:") {
		t.Errorf("without a device: %q, %d", line, code)
	}
}
