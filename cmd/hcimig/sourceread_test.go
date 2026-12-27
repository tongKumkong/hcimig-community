package main

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/source"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// netDisk stands for a disk read through a platform's API (a strict
// reader): one place of it cannot be delivered, every time.
type netDisk struct {
	transfer.SourceDisk
	badAt int64
	fails *int32
}

func (d netDisk) ReadErrorsFatal() bool { return true }
func (d netDisk) ReadAt(p []byte, off int64) (int, error) {
	if off <= d.badAt && d.badAt < off+int64(len(p)) {
		atomic.AddInt32(d.fails, 1)
		return 0, errors.New("reading response body: unexpected EOF")
	}
	return d.SourceDisk.ReadAt(p, off)
}

// A source platform that fails at one place of a disk again and again is
// not a lost connection: after three attempts in a row that ended there,
// the pass stops and names the source (on the lab, 2026-12-05, such a pass
// was tried 21 times over 27 minutes and reported as a lost connection).
func TestSourceThatFailsAtOnePlaceEndsThePass(t *testing.T) {
	defer func(d time.Duration) { retryStep = d }(retryStep)
	retryStep = 10 * time.Millisecond
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	dir := t.TempDir()
	img := randImage(t, dir, 8<<20)
	const tok = "tok-read-0123456789ab"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 8<<20, "job1", tok)
	a := agentFlags{blockKB: 256, workers: 2}
	var fails int32
	src := &passSource{inventory: func() (*inventory.Machine, error) { return &inventory.Machine{Hostname: "fake"}, nil },
		open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			d, err := transfer.OpenImage(img, 0)
			if err != nil {
				return nil, nil, nil, err
			}
			return &inventory.Machine{Hostname: "fake", Disks: []inventory.Disk{d.Info()}},
				[]transfer.SourceDisk{netDisk{SourceDisk: d, badAt: 5<<20 + 100, fails: &fails}}, d.Close, nil
		}}
	t0 := time.Now()
	_, err := runPassCtl(tl.With("job1", 1), src, addr, "job1", tok, false, nil, a.sendOptions(nil), 20, nil, newPassCtl("job1", 1))
	if err == nil {
		t.Fatal("the pass ended well although the source could not deliver a block")
	}
	msg := err.Error()
	if !strings.Contains(msg, "3 times in a row at the same place") || !strings.Contains(msg, "the source's side") || strings.Contains(msg, "giving up after") {
		t.Fatalf("the error does not name the source as the cause: %v", err)
	}
	if n := atomic.LoadInt32(&fails); n != sameReadFailures {
		t.Fatalf("the bad place was read %d times; want %d attempts, then the end", n, sameReadFailures)
	}
	if time.Since(t0) > 20*time.Second {
		t.Fatalf("took %s", time.Since(t0))
	}
}

// An image sent without --name is called like its file: it was called like this computer.
func TestAnImageIsNotCalledLikeThisComputer(t *testing.T) {
	image, own := localSource(source.Options{Images: []string{"/exports/web01.raw"}}).name, localSource(source.Options{}).name
	if image != "web01" || own != "" {
		t.Errorf("an image file is called %q, this computer %q", image, own)
	}
}
