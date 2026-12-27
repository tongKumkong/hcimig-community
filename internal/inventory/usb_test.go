package inventory

import (
	"os"
	"path/filepath"
	"testing"
)

// A disk is on USB by where it is plugged in. /sys/block has a link to that place; an
// old kernel has the disk itself there, and the link to the place in it.
func TestOnUSB(t *testing.T) {
	sys := t.TempDir()
	link := func(from, to string) {
		for _, d := range []string{to, filepath.Dir(from)} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	at := func(p string) string { return filepath.Join(sys, "devices/pci0000:00", p) }
	link(filepath.Join(sys, "block/sda"), at("0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/block/sda"))
	link(filepath.Join(sys, "block/sdb"), at("0000:00:14.0/usb2/2-1/2-1:1.0/host6/target6:0:0/6:0:0:0/block/sdb"))
	link(filepath.Join(sys, "block/sdc/device"), at("0000:00:1d.7/usb1/1-3/1-3:1.0/host7/target7:0:0/7:0:0:0"))
	link(filepath.Join(sys, "block/sdd/device"), at("0000:00:1f.2/host1/target1:0:0/1:0:0:0"))
	for name, want := range map[string]bool{"sda": false, "sdb": true, "sdc": true, "sdd": false, "sde": false} {
		if got := OnUSB(filepath.Join(sys, "block", name)); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
