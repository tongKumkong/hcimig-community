package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// On Windows itself (the lab): the lock file is held shared with nobody, a
// second taker is refused and a look from outside says it is held; once
// the holder closes it, Windows deletes it and it is free again.
func TestLockFileHeldOnWindows(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent.lock")
	h, err := openLockFile(p, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openLockFile(p, true); err == nil || !lockFileHeld(err) {
		t.Fatalf("a second holder: %v", err)
	}
	if _, err := openLockFile(p, false); err == nil || !lockFileHeld(err) {
		t.Fatalf("a look from outside: %v", err)
	}
	syscall.CloseHandle(h)
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("the lock file stayed after its holder closed it: %v", err)
	}
	if _, err := openLockFile(p, false); err == nil || lockFileHeld(err) {
		t.Fatalf("free again: %v", err)
	}
	// A named lock that does not exist is no earlier build's service.
	if earlierBuildRuns(`Global\hcimig-test-no-such-lock`, true) {
		t.Fatal("a lock that does not exist counts as a running service")
	}
}
