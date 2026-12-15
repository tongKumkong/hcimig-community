package main

import (
	"io"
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
