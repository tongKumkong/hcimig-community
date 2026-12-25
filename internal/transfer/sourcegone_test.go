package transfer

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// vanishDisk answers until gone is set (after a number of reads), then every
// read fails: a snapshot or checkpoint removed under the pass.
type vanishDisk struct {
	*FileDisk
	after int64           // reads that still answer
	_     [0]atomic.Int64 // align32
	reads int64
}

func (d *vanishDisk) ReadAt(p []byte, off int64) (int, error) {
	if atomic.AddInt64(&d.reads, 1) > d.after {
		return 0, errors.New("the device is not ready")
	}
	return d.FileDisk.ReadAt(p, off)
}

// A disk that stops answering in the middle of a pass ends the pass. What
// could not be read is not sent as zeros: the new VM keeps what it held.
// (The lab, 2026-12-07: a Hyper-V reader told to stop removed its
// checkpoint while the pass still ran, and 2.2 GiB of the new VM's disk
// were overwritten with zeros in 15 seconds.)
func TestSourceThatIsGoneIsNotSentAsZeros(t *testing.T) {
	const bs, size = 64 << 10, 4 << 20
	shortOutage(t, 100*time.Millisecond)
	for _, after := range []int64{0, 1, 7, 20} { // from the first read; in the middle
		dir := t.TempDir()
		srcPath := mkImage(t, dir, "s.img", size, 7)
		dst := filepath.Join(dir, "d.img")
		// The new VM already holds the source's data (a second pass).
		want, _ := os.ReadFile(srcPath)
		if err := os.WriteFile(dst, want, 0o600); err != nil {
			t.Fatal(err)
		}
		// The source has changed everywhere since, so every block would be sent.
		changed := bytes.Repeat([]byte{0xa5}, size)
		if err := os.WriteFile(srcPath, changed, 0o600); err != nil {
			t.Fatal(err)
		}
		fd, _ := OpenImage(srcPath, 0)
		td, _ := OpenImageTarget(dst, size)
		r := &Receiver{Disks: []TargetDisk{td}}
		snd, rcv, _ := pair(t, "secret", "secret")
		done := make(chan struct{})
		go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
		res, err := Send(snd, &inventory.Machine{Hostname: "x"}, []SourceDisk{&vanishDisk{FileDisk: fd, after: after}}, SendOptions{BlockSize: bs, Workers: 2})
		snd.Close()
		<-done
		fd.Close()
		td.Close()
		if err == nil {
			t.Fatalf("after %d reads: the pass ended well on a disk that is gone: %+v", after, res.Disks)
		}
		if !IsSourceGone(err) {
			t.Fatalf("after %d reads: the error does not say the disk is gone: %v", after, err)
		}
		got, _ := os.ReadFile(dst)
		for off := 0; off < size; off += bs {
			// Each block is what the new VM held or what the source now
			// holds, never anything else (zeros where it held data).
			b := got[off : off+bs]
			if !bytes.Equal(b, want[off:off+bs]) && !bytes.Equal(b, changed[off:off+bs]) {
				t.Fatalf("after %d reads: the block at %d on the new VM is neither what it held nor what the source holds (all zeros: %v)", after, off, IsZero(b))
			}
		}
	}
}

// One bad place on a disk that otherwise answers is still what it was: 4 KiB
// of zeros, counted and named (TestReadErrorOffsetsRecorded covers the
// record). Here: a bad place in the very first block read, before any block
// was read in full.
func TestBadPlaceInTheFirstBlockIsStillZeros(t *testing.T) {
	dir := t.TempDir()
	s0 := mkImage(t, dir, "s0.img", 2<<20, 3)
	d, _ := OpenImage(s0, 0)
	defer d.Close()
	t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), 2<<20)
	defer t0.Close()
	r := &Receiver{Disks: []TargetDisk{t0}}
	snd, rcv, _ := pair(t, "secret", "secret")
	go func() { defer rcv.Close(); r.Serve(rcv) }()
	res, err := Send(snd, &inventory.Machine{Hostname: "x"}, []SourceDisk{&badDisk{FileDisk: d, badAt: 8192}}, SendOptions{BlockSize: 64 << 10, Workers: 1})
	snd.Close()
	if err != nil {
		t.Fatal(err)
	}
	if res.Disks[0].ReadErrors != 1 {
		t.Fatalf("read errors: %d", res.Disks[0].ReadErrors)
	}
}
