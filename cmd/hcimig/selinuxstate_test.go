package main

import (
	"os"
	"path/filepath"
	"testing"
)

// SELinux's state is read where old systems keep it too (/selinux).
func TestSelinuxState(t *testing.T) {
	d := t.TempDir()
	newPlace, oldPlace := filepath.Join(d, "sys-enforce"), filepath.Join(d, "old-enforce")
	files := []string{newPlace, oldPlace}
	if got := selinuxState(files); got != "off" {
		t.Fatalf("no file: %q", got)
	}
	os.WriteFile(oldPlace, []byte("1\n"), 0o600)
	if got := selinuxState(files); got != "enforcing" {
		t.Fatalf("old place, enforcing: %q", got)
	}
	os.WriteFile(newPlace, []byte("0"), 0o600)
	if got := selinuxState(files); got != "permissive" {
		t.Fatalf("the first file that exists counts: %q", got)
	}
}
