package transfer

import (
	"bytes"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// readCounter counts the bytes read from a source disk.
type readCounter struct {
	SourceDisk
	n *int64
}

func (d readCounter) ReadAt(p []byte, off int64) (int, error) {
	atomic.AddInt64(d.n, int64(len(p)))
	return d.SourceDisk.ReadAt(p, off)
}

// A pass whose connection breaks half way connects again and compares from
// the first block. What the earlier attempt delivered must not be read from
// the source a second time (on a large disk that is hours): the pass
// remembers what it read, and a block the destination already holds in that
// form is skipped. Blocks that had not arrived are read and sent, and the
// destination ends up identical to the source. Without the memory the second
// attempt reads everything (the old behaviour, still right, only slow).
func TestAttemptAfterALostConnectionReadsOnlyWhatIsMissing(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 8 << 20
	const blocks = size / bs
	srcPath := mkImage(t, dir, "s.img", size, 5)
	m := &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}
	run := func(name string, seen *Seen) (int64, *SendResult) {
		fd, err := OpenImage(srcPath, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer fd.Close()
		dst := filepath.Join(dir, name+".img")
		td, err := OpenImageTarget(dst, size)
		if err != nil {
			t.Fatal(err)
		}
		defer td.Close()
		r := &Receiver{Disks: []TargetDisk{td}}
		attempt := func(d SourceDisk) (*SendResult, error) {
			snd, rcv, err := pair(t, "secret", "secret")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
			res, err := Send(snd, m, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 1, Seen: seen})
			snd.Close()
			<-done
			return res, err
		}
		// First attempt: the source stops answering at block 90 (a read
		// over a network that fails ends the attempt, like a lost link).
		if _, err := attempt(strictDisk{&badDisk{FileDisk: fd, badAt: 90*bs + 100}}); err == nil {
			t.Fatalf("%s: the first attempt was meant to fail", name)
		}
		// Second attempt, same receiver, same memory.
		var read int64
		res, err := attempt(readCounter{fd, &read})
		if err != nil {
			t.Fatalf("%s: second attempt: %v", name, err)
		}
		a, _ := os.ReadFile(srcPath)
		b, _ := os.ReadFile(dst)
		if !bytes.Equal(a, b) {
			t.Fatalf("%s: the destination differs from the source after the second attempt", name)
		}
		return read / bs, res
	}

	all, res := run("plain", nil)
	if all < blocks || res.Disks[0].Resumed != 0 {
		t.Fatalf("without a memory: %d blocks read (disk has %d), resumed %d", all, blocks, res.Disks[0].Resumed)
	}
	few, res := run("remembering", NewSeen())
	st := res.Disks[0]
	if st.Resumed < 60 || few > blocks-60 {
		t.Fatalf("with a memory: %d of %d blocks read again, %d counted as delivered earlier; want at least 60 skipped", few, blocks, st.Resumed)
	}
	if few+st.Resumed < blocks {
		t.Fatalf("with a memory: %d read + %d skipped do not cover the %d blocks", few, st.Resumed, blocks)
	}
	t.Logf("second attempt read %d of %d blocks without a memory, %d with one", all, blocks, few)
}

// The memory is per block size and per disk size: anything else is not used.
func TestSeenFitsOnlyItsOwnPass(t *testing.T) {
	s := NewSeen()
	s.fit(1 << 20)
	h := proto.HashBlock([]byte("x"))
	s.put(0, 10<<20, 10, 3, h)
	if got, ok := s.get(0, 10<<20, 3); !ok || !sameSeen(got, h) {
		t.Fatal("a remembered block is not found")
	}
	if _, ok := s.get(0, 10<<20, 4); ok {
		t.Fatal("a block that was never read is reported as remembered")
	}
	if _, ok := s.get(0, 11<<20, 3); ok {
		t.Fatal("a disk of another size got another disk's memory")
	}
	if _, ok := s.get(1, 10<<20, 3); ok {
		t.Fatal("another disk got this disk's memory")
	}
	s.fit(1 << 20)
	if _, ok := s.get(0, 10<<20, 3); !ok {
		t.Fatal("the same block size again lost the memory")
	}
	s.fit(64 << 10)
	if _, ok := s.get(0, 10<<20, 3); ok {
		t.Fatal("another block size kept the memory")
	}
}
