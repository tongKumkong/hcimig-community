//go:build linux

package track

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"hcimig/internal/transfer"
)

// On a real kernel (scripts/test-track-linux.sh): a disk that is made larger
// while its writes are recorded stays the same device, and what is written
// behind its old end is in the answer.
func TestRealKernelADiskMadeLarger(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if os.Getenv("HCIMIG_TRACK_TEST_DISK") != "" {
		t.Skip("only a loop device can be made larger here")
	}
	name, node, _ := loopDisk(t)
	if _, _, err := findTracefs(Config{}); err != nil {
		t.Skipf("no tracefs: %v", err)
	}
	tr, err := Start(Config{PerfEvents: true, Instance: "hcimig-test-grown", Logf: t.Logf})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer tr.Close()
	add := func() string { // as every copy does
		t.Helper()
		if err := tr.Add(name); err != nil {
			t.Fatal(err)
		}
		tok, err := tr.Cut(name)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	add()

	const loopSetCapacity = 0x4C07
	f, err := os.OpenFile(node, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img := readTrim(filepath.Join("/sys/block", name, "loop", "backing_file"))
	if err := syscall.Truncate(img, 128<<20); err != nil {
		t.Fatal(err)
	}
	if err := ioctl(f.Fd(), loopSetCapacity, 0); err != nil {
		t.Fatalf("LOOP_SET_CAPACITY: %v", err)
	}
	copied := add() // the whole disk was compared
	directWrite(t, node, 100<<20, 4096)
	add()
	got, err := tr.Since(name, copied)
	if err != nil || len(got) != 1 || got[0] != (transfer.Extent{Offset: 100 << 20, Length: 4096}) {
		t.Fatalf("written since the copy: %v (%v)", got, err)
	}
}
