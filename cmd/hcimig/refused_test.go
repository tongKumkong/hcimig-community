package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRefusedProgramNamesTheWay(t *testing.T) {
	const prog = "/usr/local/sbin/hcimig"
	mounts := "22 1 8:2 / / rw,relatime shared:1 - xfs /dev/sda2 rw\n" +
		"40 22 8:3 / /home rw,nosuid,nodev,noexec shared:2 - xfs /dev/sda3 rw\n"
	for _, c := range []struct {
		name  string
		files map[string]string
		prog  string
		want  string
	}{
		{"fapolicyd", map[string]string{"proc/812/comm": "fapolicyd\n", "proc/1/comm": "systemd\n", "proc/self/mountinfo": mounts}, prog,
			"fapolicyd-cli --file add " + prog + " && fapolicyd-cli --update; then run the install from there"},
		{"kysec", map[string]string{"proc/1/comm": "systemd\n", "usr/sbin/kysec_set": ""}, prog, "kysec_set -n exectl -v trusted " + prog + "; then"},
		{"noexec", map[string]string{"proc/self/mountinfo": mounts}, "/home/ops/hcimig", "The file system at /home is mounted noexec"},
		{"a folder beside it", map[string]string{"proc/self/mountinfo": mounts}, "/homes/hcimig", "Its administrator has to allow"},
		{"mounted over", map[string]string{"proc/self/mountinfo": mounts + "41 22 8:4 / /home rw,relatime shared:3 - xfs /dev/sda4 rw\n"}, "/home/ops/hcimig", "Its administrator has to allow"},
		{"nothing known", nil, prog, "Its administrator has to allow"},
	} {
		root := t.TempDir()
		for n, b := range c.files {
			p := filepath.Join(root, n)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := whyRefused(root, c.prog); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestOnlyARefusalStopsTheInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes")
	}
	dir := t.TempDir()
	file := func(name, text string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := runsHere(dir, file("refused", "#!/bin/sh\nexit 0\n", 0o644)); err == nil || !strings.Contains(err.Error(), "this server refuses to run "+dir) {
		t.Errorf("refused: %v", err)
	}
	if err := runsHere(dir, file("runs", "#!/bin/sh\nexit 0\n", 0o755)); err != nil {
		t.Errorf("runs: %v", err)
	}
	if err := runsHere(dir, file("fails", "#!/bin/sh\nexit 1\n", 0o755)); err != nil {
		t.Errorf("fails for its own reason: %v", err)
	}
}
