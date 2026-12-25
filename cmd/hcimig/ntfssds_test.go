package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The command around source.ZeroSDSGaps, on a volume that is no NTFS. What it does to one is
// tested there and, with the kernel's driver, in scripts/test-ntfs3-descriptors.sh.
func TestNTFSSDSCommand(t *testing.T) {
	disk := filepath.Join(t.TempDir(), "disk")
	if err := os.WriteFile(disk, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		line string
		code int
	}{
		{[]string{disk}, "none", 0},
		{nil, "usage: hcimig ntfs-sds DEVICE", 2},
	} {
		if line, code := ntfsSDSRun(c.args); line != c.line || code != c.code {
			t.Errorf("%v: %q, status %d", c.args, line, code)
		}
	}
	if line, code := ntfsSDSRun([]string{disk + "-gone"}); code != 1 || line == "" {
		t.Errorf("a volume that is not there: %q, status %d", line, code)
	}
}
