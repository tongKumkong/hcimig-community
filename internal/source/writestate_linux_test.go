//go:build linux

package source

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// The state of a local disk is named by what the kernel has written to it
// since this boot. Same counters, same token: the disk is not read again at
// the next pass. Any write or discard gives a new token; unreadable or
// unfinished counters give none (everything is compared).
func TestWriteStateFollowsTheKernelsCounters(t *testing.T) {
	if _, err := os.Stat("/proc/sys/kernel/random/boot_id"); err != nil {
		t.Skip("no boot id on this system")
	}
	sys := t.TempDir()
	d := inventory.Disk{Name: "sda", Path: "/dev/sda", Size: 64 << 30}
	stat := func(name, line string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(sys, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sys, name, "stat"), []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	//                reads........... writes.......... fl times... discards........ flush
	const idle = "  5123 12 409600 3000  88 4 7040 120  0 2900 3120  3 0 2048 10  7 30"
	stat("sda", idle)
	a := writeState(sys, d)
	if a == "" || !strings.Contains(a, "|sda|") || !strings.Contains(a, "w=88/7040") || !strings.Contains(a, "d=3/2048") {
		t.Fatalf("token of an idle disk: %q", a)
	}
	// Reading the disk (what a pass does) does not change it.
	stat("sda", "  9999 12 999999 9000  88 4 7040 120  0 5900 6120  3 0 2048 10  7 30")
	if b := writeState(sys, d); b != a {
		t.Fatalf("reads changed the token:\n%s\n%s", a, b)
	}
	// One more write request, the same sectors total (a rewrite) or more.
	stat("sda", "  5123 12 409600 3000  89 4 7048 121  0 2900 3120  3 0 2048 10  7 30")
	if b := writeState(sys, d); b == a || b == "" {
		t.Fatalf("a write did not change the token: %q", b)
	}
	// A discard (TRIM) changes the content too.
	stat("sda", "  5123 12 409600 3000  88 4 7040 120  0 2900 3120  4 0 4096 11  7 30")
	if b := writeState(sys, d); b == a || b == "" {
		t.Fatalf("a discard did not change the token: %q", b)
	}
	// A request on its way to the disk: no proof.
	stat("sda", "  5123 12 409600 3000  88 4 7040 120  1 2900 3120  3 0 2048 10  7 30")
	if b := writeState(sys, d); b != "" {
		t.Fatalf("a request in flight still gave a token: %q", b)
	}
	// An old kernel without discard counters still gives a token.
	stat("sda", "  5123 12 409600 3000  88 4 7040 120  0 2900 3120")
	if b := writeState(sys, d); b == "" || !strings.Contains(b, "w=88/7040|d=-") {
		t.Fatalf("old kernel: %q", b)
	}
	// Garbage, a missing file, a disk without a size: no proof.
	stat("sda", "not numbers at all 1 2 3 4 5 6 7 8")
	if b := writeState(sys, d); b != "" {
		t.Fatalf("garbage gave a token: %q", b)
	}
	if b := writeState(sys, inventory.Disk{Name: "sdz", Size: 1 << 30}); b != "" {
		t.Fatalf("a disk without counters gave a token: %q", b)
	}
	// A disk whose writes the kernel was told not to count: its counters
	// never move, so they prove nothing (2026-12-22: such a disk was called
	// unchanged at every copy, also the last one).
	stat("sda", idle)
	if err := os.MkdirAll(filepath.Join(sys, "sda", "queue"), 0o755); err != nil {
		t.Fatal(err)
	}
	for on, want := range map[string]bool{"0\n": false, "1\n": true} {
		if err := os.WriteFile(filepath.Join(sys, "sda", "queue", "iostats"), []byte(on), 0o644); err != nil {
			t.Fatal(err)
		}
		if b := writeState(sys, d); (b != "") != want {
			t.Fatalf("iostats %q: token %q", on, b)
		}
	}
	if b := writeState(sys, inventory.Disk{Name: "sda"}); b != "" {
		t.Fatalf("a disk without a size gave a token: %q", b)
	}
	// A disk that came in the place of another has the same name, perhaps the
	// same size, and counters that begin at 0, as those of a disk that nobody
	// writes to: on a server started from the boot image that is every disk.
	// The kernel numbers the disks it finds (Linux 5.15 and later).
	put := func(name, v string) {
		if err := os.WriteFile(filepath.Join(sys, "sda", name), []byte(v+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("queue/iostats", "1")
	stat("sda", "  5123 12 409600 3000  0 0 0 0  0 2900 3120  0 0 0 0  0 0")
	put("diskseq", "9")
	was := writeState(sys, d)
	if b := writeState(sys, d); was == "" || b != was {
		t.Fatalf("the same disk: %q, then %q", was, b)
	}
	put("diskseq", "12")
	if b := writeState(sys, d); b == "" || b == was {
		t.Fatalf("another disk of the same name and size, never written to: %q (before it %q)", b, was)
	}
	// Another disk, and a device whose name has a slash (cciss/c0d0).
	stat("cciss!c0d0", idle)
	c := writeState(sys, inventory.Disk{Name: "cciss/c0d0", Size: 64 << 30})
	if c == "" || c == a {
		t.Fatalf("second disk: %q (first %q)", c, a)
	}
}
