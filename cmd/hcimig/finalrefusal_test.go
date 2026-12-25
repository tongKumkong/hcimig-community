package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// A copy refused because the source's disks are not those the earlier
// copies read ends at once: one attempt, the snapshot released at once, an
// error the manager does not take for a lost connection. On the lab
// (2026-12-10) it was tried 20 more times over 15 minutes, each attempt
// checking the snapshot it already held, and the manager then scheduled
// "connection lost — trying again (1 of 5)".
func TestRefusedDiskSetEndsThePassAtOnce(t *testing.T) {
	defer func(d time.Duration) { retryStep = d }(retryStep)
	retryStep = 5 * time.Second // far more than one attempt takes, also on a busy machine: a second one shows
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	dir := t.TempDir()
	img := randImage(t, dir, 4<<20)
	const tok = "tok-final-0123456789a"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 4<<20, "job1", tok)
	a := agentFlags{blockKB: 256, workers: 2}
	var opens, closes int32
	src := &passSource{inventory: func() (*inventory.Machine, error) { return &inventory.Machine{Hostname: "fake"}, nil },
		open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			atomic.AddInt32(&opens, 1)
			d, err := transfer.OpenImage(img, 0)
			if err != nil {
				return nil, nil, nil, err
			}
			return &inventory.Machine{Hostname: "fake", Disks: []inventory.Disk{d.Info()}}, []transfer.SourceDisk{d},
				func() error { atomic.AddInt32(&closes, 1); return d.Close() }, nil
		}}
	o := a.sendOptions(nil)
	// The earlier copies read two disks; the source has one now.
	o.Expect = []transfer.DiskRef{{Name: "src.img", Size: 4 << 20}, {Name: "Hard disk 2", Size: 1 << 30}}
	t0 := time.Now()
	_, err := runPassCtl(tl.With("job1", 1), src, addr, "job1", tok, false, nil, o, 2, nil, newPassCtl("job1", 1))
	if err == nil {
		t.Fatal("the pass ended well although the disk set differs")
	}
	if !strings.Contains(err.Error(), transfer.DiskSetChanged) || strings.Contains(err.Error(), "giving up after") {
		t.Fatalf("not the refusal itself: %v", err)
	}
	if !transfer.IsFinal(err) {
		t.Fatalf("the refusal is not marked final: %v", err)
	}
	if took := time.Since(t0); took >= retryStep {
		t.Fatalf("the pass took %s: it was tried again", took)
	}
	if o, c := atomic.LoadInt32(&opens), atomic.LoadInt32(&closes); o != 1 || c != 1 {
		t.Fatalf("source opened %d times, released %d times; want 1 and 1", o, c)
	}
}

// A source that was set back to a snapshot with its memory goes on with the
// copy that it was at then. The new VM has had a later one: the source hears so
// at its first try, lets go of what it holds, and nothing of the older state is
// written (the lab, release 184: it was).
func TestACopyThatIsOverEndsAtTheSourceToo(t *testing.T) {
	defer func(d time.Duration) { retryStep = d }(retryStep)
	retryStep = 5 * time.Second // a second try shows
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	dir := t.TempDir()
	const size = 4 << 20
	img, out, tok := randImage(t, dir, size), filepath.Join(dir, "out.img"), "tok-over-0123456789ab"
	addr := e2eReceiver(t, out, size, "job1", tok)
	closed := 0
	src := &passSource{inventory: func() (*inventory.Machine, error) { return &inventory.Machine{Hostname: "fake"}, nil },
		open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			d, err := transfer.OpenImage(img, 0)
			if err != nil {
				return nil, nil, nil, err
			}
			return &inventory.Machine{Hostname: "fake", Disks: []inventory.Disk{d.Info()}}, []transfer.SourceDisk{d}, func() error { closed++; return d.Close() }, nil
		}}
	copyNo := func(n int) error {
		a := agentFlags{blockKB: 256, workers: 2}
		o := a.sendOptions(nil)
		o.Pass = n
		_, err := runPassCtl(tl.With("job1", n), src, addr, "job1", tok, false, nil, o, 2, nil, newPassCtl("job1", n))
		return err
	}
	if err := copyNo(2); err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(out)
	if err := os.WriteFile(img, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	err := copyNo(1)
	if err == nil || !transfer.IsNotOrdered(err.Error()) || strings.Contains(err.Error(), "giving up after") {
		t.Fatalf("copy 1 after copy 2: %v", err)
	}
	if took := time.Since(t0); took >= retryStep || closed != 2 {
		t.Errorf("it took %s, and the source was let go %d times of 2", took, closed)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, want) {
		t.Error("the older state was written over the later copy")
	}
	if err := copyNo(3); err != nil {
		t.Fatalf("the next copy: %v", err)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, make([]byte, size)) {
		t.Error("the next copy did not bring the state of the source")
	}
}

// sickTarget is a disk of the new VM with a place that gives an error when a
// whole block is read.
type sickTarget struct {
	transfer.TargetDisk
	at int64
}

func (d sickTarget) ReadAt(p []byte, off int64) (int, error) {
	if off <= d.at && d.at < off+int64(len(p)) && len(p) >= 256<<10 {
		return 0, errors.New("input/output error")
	}
	return d.TargetDisk.ReadAt(p, off)
}

// The new VM cannot finish a final copy whose source was released already: its
// new disk gives an error where nothing was copied. The next attempt heard
// only that the new VM holds no result, and "the final copy has to be run
// again" stood in the job: true as often as somebody did it.
func TestTheNewVMsReasonOutlivesTheRelease(t *testing.T) {
	defer func(d time.Duration) { retryStep = d }(retryStep)
	retryStep = 10 * time.Millisecond
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	dir := t.TempDir()
	img := randImage(t, dir, 1<<20)
	const size = 32 << 20
	if err := os.Truncate(img, size); err != nil { // the rest is empty, and is not sent
		t.Fatal(err)
	}
	tgt, err := transfer.OpenImageTarget(filepath.Join(dir, "out.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	defer tgt.Close()
	r := &transfer.Receiver{Disks: []transfer.TargetDisk{sickTarget{tgt, 20 << 20}}}
	r.NewDisks()
	const tok = "tok-reason-0123456789"
	addr := e2eServe(t, r, "job1", tok)
	a := agentFlags{blockKB: 256, workers: 2}
	o := a.sendOptions(nil)
	o.Final = true
	_, err = runPassCtl(tl.With("job1", 1), imageSource(img), addr, "job1", tok, true, nil, o, 2, nil, newPassCtl("job1", 1))
	if err == nil || !strings.Contains(err.Error(), "could not be read through where nothing was copied") {
		t.Fatalf("the reason of the new VM is lost: %v", err)
	}
}

// The words of every final refusal are known as final, also as text, and
// a lost connection is not.
func TestFinalRefusalsByTheirWords(t *testing.T) {
	final := []string{
		transfer.DiskSetChanged + " (new: Hard disk 2)",
		"waiting for the destination to accept the disks: receiver: the source has 2 disks but the destination only has 1",
		"receiver: no destination disk is large enough for source disk 0 (sda, 100 bytes)",
		"receiver: source disk 1 is 2147483648 bytes, destination /dev/vdb is only 1073741824",
		"receiver: sender speaks protocol 9, receiver speaks 10",
	}
	for _, s := range final {
		if !transfer.IsFinalText(s) {
			t.Errorf("not final: %s", s)
		}
	}
	for _, s := range []string{"connection reset by peer", "giving up after 21 attempts: i/o timeout", "receiver: connection closed"} {
		if transfer.IsFinalText(s) {
			t.Errorf("final: %s", s)
		}
	}
}
