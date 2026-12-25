package source

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// What the kernel counts on a disk is read from its stat file; one that was
// told not to count says so instead of showing an idle disk.
func TestDiskLoad(t *testing.T) {
	sys := t.TempDir()
	put := func(p, s string) {
		p = filepath.Join(sys, p)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
	}
	put("sda/stat", "    1001       20    64000     3003     4004       50    60600     7007        0     8008     9009\n") // kernel 2.6.32
	put("sda/queue/iostats", "1\n")
	put("vdb/stat", "    1001       20    64000     3003     4005       50    60600     7007        0     8008     9009       10       11       12       13       14       15\n")
	put("sdc/stat", "    1001       20    64000     3003     4004       50    60600     7007        0     8008     9009\n")
	put("sdc/queue/iostats", "0\n")
	put("cciss!c0d0/stat", "       1        0        8        0        2        0        0        0        0        0        0\n")
	put("sdd/stat", "1 2\n")
	put("vdb/inflight", "       3        2\n")
	put("sde/stat", "       1        0        8        0       30        0        0      900        5        0        0\n") // no file inflight
	put("sdf/stat", "       1        0        8        0       12        0        0      100        4        0        0\n")
	put("sdf/inflight", "       0        0\n") // a driver that does not count there
	put("md0/stat", "       1        0       16        0        7        0        0        0        0        0        0\n")
	for _, c := range []struct {
		disk string
		want transfer.DiskLoad
		ok   bool
	}{
		{"sda", transfer.DiskLoad{Writes: 4004, ReadBytes: 64000 * 512, Timed: true, WriteMS: 7007}, true},
		{"vdb", transfer.DiskLoad{Writes: 4005, ReadBytes: 64000 * 512, Timed: true, WriteMS: 7007, Waiting: 2}, true},
		{"sde", transfer.DiskLoad{Writes: 30, ReadBytes: 8 * 512, Timed: true, WriteMS: 900, Waiting: 5}, true},
		{"sdf", transfer.DiskLoad{Writes: 12, ReadBytes: 8 * 512, Timed: true, WriteMS: 100, Waiting: 4}, true},
		{"sdc", transfer.DiskLoad{}, false},
		{"cciss/c0d0", transfer.DiskLoad{Writes: 2, ReadBytes: 8 * 512, Timed: true}, true},
		{"sdd", transfer.DiskLoad{}, false},
		{"gone", transfer.DiskLoad{}, false},
	} {
		if got, ok := diskLoad(sys, c.disk); got != c.want || ok != c.ok {
			t.Errorf("%s: %+v, %v; want %+v, %v", c.disk, got, ok, c.want, c.ok)
		}
	}
	// A RAID set that is read as a plain disk: what its disks count of the writes.
	set := inventory.Disk{Name: "md0", Plain: &inventory.PlainDisk{Kind: "md", Dev: "/dev/md0", Under: []string{"sde", "sdf"}}}
	if got, ok := loadOf(sys, set); !ok || got != (transfer.DiskLoad{Writes: 42, ReadBytes: 16 * 512, Timed: true, WriteMS: 1000, Waiting: 9}) {
		t.Errorf("a set: %+v, %v", got, ok)
	}
	set.Plain.Under = append(set.Plain.Under, "sdc")
	if got, ok := loadOf(sys, set); ok {
		t.Errorf("a set with a disk that nobody counts: %+v", got)
	}
}

// The small reads that tell how long the machine's programs wait read the
// disk itself.
func TestProbeRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "disk")
	img := make([]byte, 64<<10)
	copy(img[8192:], "here")
	if err := os.WriteFile(p, img, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := transfer.OpenImage(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d := &localDisk{FileDisk: f}
	took, err := d.ProbeRead(8192)
	if err != nil || took <= 0 || len(d.probe) != transfer.ProbeBytes || !bytes.HasPrefix(d.probe, []byte("here")) {
		t.Fatalf("read %q in %v (%v)", d.probe[:4], took, err)
	}
}
