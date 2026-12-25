package transfer

import (
	"math/rand"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A disk of a Linux source that is taken away while it is read (a SAN LUN
// after dev_loss_tmo, a hot-removed disk, a USB disk). The kernel sets the
// size of the block device to 0 (block/genhd.c: set_capacity(disk, 0)) and a
// read past the size returns 0 bytes and no error (block/fops.c: "if (pos >=
// size) return 0"). A file cut to 0 bytes under the open handle answers the
// same way. The reading code is FileDisk, the one the Linux agent uses.
type goesAway struct {
	*FileDisk
	left int64
}

func (d *goesAway) ReadAt(p []byte, off int64) (int, error) {
	if atomic.AddInt64(&d.left, -1) == 0 {
		d.FileDisk.F.Truncate(0)
	}
	return d.FileDisk.ReadAt(p, off)
}

func TestADiskThatIsTakenAwayIsNotCopiedAsZeros(t *testing.T) {
	shortOutage(t, 200*time.Millisecond)
	const bs = 64 << 10
	want := make([]byte, 8<<20)
	rand.New(rand.NewSource(5)).Read(want)
	path := filepath.Join(t.TempDir(), "disk")
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	src := &goesAway{FileDisk: &FileDisk{F: f, DiskInfo: inventory.Disk{Name: "sdb", Size: int64(len(want))}}, left: 50}
	tg := &memTarget{name: "vdb", data: make([]byte, len(want))}
	r := &Receiver{Disks: []TargetDisk{tg}}
	_, err = memPass(t, r, []SourceDisk{src}, SendOptions{BlockSize: bs, Workers: 4, Final: true})
	if !IsSourceGone(err) {
		t.Fatalf("a disk that is gone: %v", err)
	}
}

// Every read lies within the disk: one that ends early is a read that failed,
// whatever it says, and only the very end of a disk may be short.
func TestAReadThatEndsEarlyIsNotTheEndOfTheDisk(t *testing.T) {
	const size = 1 << 20
	for _, c := range []struct {
		name   string
		size   int64 // what the disk is said to have
		strict bool
		bad    bool
	}{
		{"ends 100 bytes early", size + 100, false, true},
		{"ends 100 bytes early, over a network", size + 100, true, true},
		{"ends where it should", size, false, false},
		{"ends where it should, over a network", size, true, false},
	} {
		d := &FileDisk{F: tempFile(t, size), DiskInfo: inventory.Disk{Size: c.size}}
		p := make([]byte, 65536)
		off := c.size - 65536
		if !c.bad {
			off += 4096 // reads past the end, as the last block of a disk may
		}
		bad, err := readFull(d, p, off, c.size, c.strict)
		if got := len(bad) > 0 || err != nil; got != c.bad || c.strict && c.bad && err == nil {
			t.Errorf("%s: bad pieces %v, %v", c.name, bad, err)
		}
	}
}

func tempFile(t *testing.T, size int64) *os.File {
	f, err := os.CreateTemp(t.TempDir(), "disk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return f
}
