package transfer

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A final pass tells its caller that every disk is stored BEFORE the new VM
// adapts the guest, so that the source is not held (frozen, or with its
// snapshot) through the adaptation. A copy pass never does: it has no
// adaptation, and its source is released when it ends.
func TestStoredComesBeforeTheAdaptation(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 4 << 20
	src := mkImage(t, dir, "s.img", size, 77)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	var stored, adapting int32
	var storedDuringAdapt bool
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		atomic.StoreInt32(&adapting, 1)
		if atomic.LoadInt32(&stored) != 1 {
			t.Error("the adaptation began before the sender was told that every disk is stored")
		}
		return "adapted", nil
	}}
	o := SendOptions{BlockSize: bs, Workers: 2, Pass: 1, Stored: func() {
		storedDuringAdapt = atomic.LoadInt32(&adapting) == 1
		atomic.AddInt32(&stored, 1)
	}}
	if _, _ = passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o); atomic.LoadInt32(&stored) != 0 {
		t.Fatal("a copy pass called Stored: only the final pass releases its source early")
	}
	o.Final, o.Pass, o.FinalID = true, 2, "final-a"
	res, _ := passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o)
	if !res.FinalizeOK || atomic.LoadInt32(&stored) != 1 || storedDuringAdapt {
		t.Fatalf("final pass: adapted %v, Stored called %d times, during the adaptation %v; want once, before it", res.FinalizeOK, stored, storedDuringAdapt)
	}
}

// An attempt that comes after the source was released reads nothing: it
// gets the answer of its final pass when the new VM holds it, and an error
// that says the pass has to be run again when it does not. Without this a
// retry would have read a released source and sent whatever came back.
func TestAttemptAfterReleaseOnlyFetchesTheAnswer(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 4 << 20
	src := mkImage(t, dir, "s.img", size, 78)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	adapted := 0
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		adapted++
		return "adapted", nil
	}}
	o := SendOptions{BlockSize: bs, Workers: 2, Final: true, Pass: 3, FinalID: "final-a"}
	if res, _ := passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o); !res.FinalizeOK {
		t.Fatal("the final pass must work")
	}
	// The same final pass again, its source gone: the answer, nothing read.
	r.over = 0 // as if it had not read its answer above: else it were over (passover.go)
	gone := &goneDisk{SourceDisk: mustOpen(t, src)}
	o.ResumeFinal, o.SourceReleased = true, true
	res, _ := passDisks(t, r, []SourceDisk{gone}, o)
	if !res.FinalizeOK || adapted != 1 || atomic.LoadInt64(&gone.reads) != 0 {
		t.Fatalf("answer fetched: ok %v, adapted %d times, %d reads of the released source; want ok, 1, 0", res.FinalizeOK, adapted, gone.reads)
	}
	// Another final pass: the new VM holds no answer for it.
	o.Pass, o.FinalID = 4, "final-b"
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
	_, serr := Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, []SourceDisk{gone}, o)
	snd.Close()
	wg.Wait()
	if !IsReleased(serr) {
		t.Fatalf("an attempt after the release without a stored answer: %v; want a ReleasedError", serr)
	}
	if adapted != 1 || atomic.LoadInt64(&gone.reads) != 0 {
		t.Fatalf("adapted %d times, %d reads of the released source; want 1 and 0", adapted, gone.reads)
	}
}

// goneDisk counts reads of a source that must not be read any more.
type goneDisk struct {
	SourceDisk
	_     [0]atomic.Int64 // align32
	reads int64
}

func (g *goneDisk) ReadAt(p []byte, off int64) (int, error) {
	atomic.AddInt64(&g.reads, 1)
	return g.SourceDisk.ReadAt(p, off)
}

// A source that was not held for the whole read (its freeze ran out by the
// time limit) must not be cut over on: the final pass ends with the error
// before the new VM is asked to adapt anything, and the source is not
// reported as "stored".
func TestFinalPassStopsWhenTheSourceWasNotHeld(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 4 << 20
	src := mkImage(t, dir, "s.img", size, 79)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	var adapted, stored int32
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		atomic.AddInt32(&adapted, 1)
		return "adapted", nil
	}}
	lost := errors.New("the freeze ran out")
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); defer rcv.Close(); r.Serve(rcv) }()
	var asked int32 // also asked once a second while the copy runs
	o := SendOptions{BlockSize: bs, Workers: 2, Final: true, Pass: 2, FinalID: "final-h",
		Held:   func() error { atomic.AddInt32(&asked, 1); return lost },
		Stored: func() { atomic.AddInt32(&stored, 1) }}
	_, err = Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, []SourceDisk{mustOpen(t, src)}, o)
	snd.Close()
	wg.Wait()
	if !errors.Is(err, lost) || atomic.LoadInt32(&asked) < 1 || atomic.LoadInt32(&adapted) != 0 || atomic.LoadInt32(&stored) != 0 {
		t.Fatalf("error %v, asked %d times, adapted %d, stored %d; want the freeze error, at least 1, 0, 0", err, asked, adapted, stored)
	}
	// Held and still in place: the pass goes through, asked once.
	atomic.StoreInt32(&asked, 0)
	o.Held = func() error { atomic.AddInt32(&asked, 1); return nil }
	o.FinalID = "final-i"
	if res, _ := passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o); !res.FinalizeOK || atomic.LoadInt32(&asked) < 1 || atomic.LoadInt32(&stored) != 1 {
		t.Fatalf("a held source: adapted %v, asked %d, stored %d", res.FinalizeOK, asked, stored)
	}
}

// The freeze runs out while the final copy still reads: the copy ends within
// about a second of that moment, not after it has read the whole disk (the
// lab, 2026-12-05: a CentOS 6 final copy read on for a minute after the
// source was writing again).
func TestFinalPassEndsWhenTheFreezeRunsOut(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 32 << 20 // 512 blocks at 20 ms each, two at a time: about 5 s
	fd, err := OpenImage(mkImage(t, dir, "s.img", size, 83), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	slow := &slowDisk{FileDisk: fd}
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	var adapted int32
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		atomic.AddInt32(&adapted, 1)
		return "adapted", nil
	}}
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); defer rcv.Close(); r.Serve(rcv) }()
	lost := errors.New("the freeze ran out")
	start := time.Now()
	o := SendOptions{BlockSize: bs, Workers: 2, Final: true, Pass: 2, FinalID: "final-j",
		Held: func() error {
			if time.Since(start) > 300*time.Millisecond {
				return lost
			}
			return nil
		}}
	_, err = Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, []SourceDisk{slow}, o)
	took := time.Since(start)
	snd.Close()
	wg.Wait()
	if !errors.Is(err, lost) || took > 3*time.Second || atomic.LoadInt32(&slow.reads) >= 500 || atomic.LoadInt32(&adapted) != 0 {
		t.Fatalf("error %v after %s and %d reads, adapted %d; want the freeze error within about a second, well before all 512 reads, nothing adapted", err, took, slow.reads, adapted)
	}
}
