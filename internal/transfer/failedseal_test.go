package transfer

import (
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// failAfter is a strict source (read through a platform's API) whose reads
// fail from one place of the disk on: the pass ends with an error after
// it has written what came before.
type failAfter struct {
	*stateDisk
	at   int64
	wait func() // before the failing read: until the new VM holds a block of this pass
}

func (d failAfter) ReadErrorsFatal() bool { return true }
func (d failAfter) ReadAt(p []byte, off int64) (int, error) {
	if off >= d.at {
		if d.wait != nil {
			d.wait()
		}
		return 0, errors.New("reading response body: unexpected EOF")
	}
	return d.stateDisk.ReadAt(p, off)
}

func passMayFail(t *testing.T, r *Receiver, disks []SourceDisk, o SendOptions) (*SendResult, error) {
	t.Helper()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer rcv.Close()
		r.Serve(rcv)
	}()
	res, err := Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, disks, o)
	snd.Close()
	wg.Wait()
	return res, err
}

// The memo of the last good pass may be kept through a failed one (the
// manager and the reader do so since the lab of 2026-12-10, where a copy
// refused before it sent anything made the next one compare 60 GiB in
// full): the new VM's seal is what decides. A refused pass leaves it, so
// the next pass reads only what it must; a failed pass that wrote a block
// has dropped it, and the next one also compares the blocks it wrote
// (GoodCopy).
func TestFailedPassLeavesTheSealOnlyWhenNothingWasWritten(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 32 << 20
	const blocks = size / bs
	src := mkImage(t, dir, "s.img", size, 11)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	defer td.Close()
	r := &Receiver{Disks: []TargetDisk{td}}
	open := func(token string) *stateDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return &stateDisk{FileDisk: fd, token: token}
	}
	o := SendOptions{BlockSize: bs, Workers: 2}
	res, err := passMayFail(t, r, []SourceDisk{open("A")}, o)
	if err != nil || res.Memo == nil {
		t.Fatalf("first pass: %v, memo %+v", err, res)
	}
	memo := res.Memo

	// Refused before anything was sent: the seal stays.
	refused := o
	refused.Expect = []DiskRef{{Name: "s.img", Size: size}, {Name: "Hard disk 2", Size: 1 << 30}}
	if _, err := passMayFail(t, r, []SourceDisk{open("A")}, refused); !IsFinal(err) {
		t.Fatalf("the refused pass: %v", err)
	}
	o.Last = memo
	d := open("A")
	res, err = passMayFail(t, r, []SourceDisk{d}, o)
	if err != nil || !res.SourceUnchanged || d.reads != unchangedCheck {
		t.Fatalf("after a refused pass the memo did not hold: %v, unchanged %v, %d reads", err, res != nil && res.SourceUnchanged, d.reads)
	}
	memo = res.Memo

	// The source changes; a pass writes that and then fails: the seal is gone.
	// Eight blocks of random data: more than the connection's buffer, so
	// they reach the new VM before the read that fails.
	fresh := make([]byte, 8*bs)
	rand.New(rand.NewSource(5)).Read(fresh)
	fresh[5], fresh[6], fresh[7], fresh[8] = 1, 2, 3, 4
	f, _ := os.OpenFile(src, os.O_RDWR, 0)
	defer f.Close()
	before := make([]byte, len(fresh))
	f.ReadAt(before, 3*bs)
	f.WriteAt(fresh, 3*bs)
	written := func() {
		b := make([]byte, 4)
		// Up to 30 s: with every package's tests running at once the new
		// VM's side has taken longer than 5 s to write it (the check of
		// release 143).
		for i := 0; i < 3000; i++ {
			if td.ReadAt(b, 3*bs+5); b[0] == 1 && b[3] == 4 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("the failing pass never wrote the changed block")
	}
	o.Last = nil
	if _, err := passMayFail(t, r, []SourceDisk{failAfter{stateDisk: open("B"), at: size - bs, wait: written}}, o); err == nil {
		t.Fatal("the pass that should fail half way ended well")
	}
	if r.currentSeal() != "" {
		t.Fatal("the new VM's seal outlived a block")
	}
	// The source is put back to the state of the old memo, and says so: the
	// check blocks are read, and the blocks the failed pass wrote.
	f.WriteAt(before, 3*bs)
	want, reached := map[int64]bool{}, 0
	for _, b := range checkBlocks(blocks) {
		want[b] = true
	}
	r.atRest(func() {
		r.since.by[td.Name()].wrote.each(func(b int64) {
			// The last ones may have been cut off with the connection.
			if want[b] = true; b < 3 || b > 10 {
				t.Fatalf("block %d was not sent and counts as written", b)
			}
			reached++
		})
	})
	if reached == 0 {
		t.Fatal("no block counts as written")
	}
	o.Last = memo
	d = open("A")
	res, err = passMayFail(t, r, []SourceDisk{d}, o)
	if err != nil || res.SourceUnchanged || d.reads != int64(len(want)) {
		t.Fatalf("after a pass that wrote and failed: %v, unchanged %v, %d reads (want %d)", err, res != nil && res.SourceUnchanged, d.reads, len(want))
	}
	same(t, src, filepath.Join(dir, "t.img"), size)
}

// The disks a copy leaves out because the job chose others reach its
// result, and not the new VM.
func TestDisksLeftOutAreInTheResult(t *testing.T) {
	dir := t.TempDir()
	const size = 4 << 20
	src := mkImage(t, dir, "s.img", size, 3)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	defer td.Close()
	fd, err := OpenImage(src, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	r := &Receiver{Disks: []TargetDisk{td}}
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rcv.Close()
		r.Serve(rcv)
	}()
	m := &inventory.Machine{Hostname: "t", OS: "t", Firmware: "bios", NotCopied: []inventory.Disk{{Name: "Hard disk 3", Size: 2 << 30}}}
	res, err := Send(snd, m, []SourceDisk{fd}, SendOptions{BlockSize: 64 << 10, Workers: 2})
	snd.Close()
	<-done
	if err != nil || len(res.Left) != 1 || res.Left[0].Name != "Hard disk 3" || res.Left[0].Size != 2<<30 {
		t.Fatalf("%v, left %+v", err, res)
	}
	if st := r.Status(); st.Machine != nil && len(st.Machine.NotCopied) != 0 {
		t.Fatal("the new VM was told of disks it does not get")
	}
}
