package main

import (
	"bytes"
	"io"
	"net"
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

// dropLink stands between the sender and the new VM like a line that
// drops: each connection is cut once the sender has put `after` bytes
// through it. One connection at a time, and the next is taken only when the
// receiving side has closed the one before: the sender's next attempt
// (milliseconds later in a test) never meets a receiver still busy with the
// old connection.
func dropLink(t *testing.T, to string, after int64) (addr string, conns *int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	conns = new(int32)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			atomic.AddInt32(conns, 1)
			d, err := net.Dial("tcp", to)
			if err != nil {
				c.Close()
				continue
			}
			back := make(chan struct{})
			go func() { io.Copy(c, d); close(back) }()
			io.CopyN(d, c, after)
			d.(*net.TCPConn).CloseWrite() // the receiver reads what went through, then the end
			select {
			case <-back: // the receiver closed its side
			case <-time.After(5 * time.Second):
			}
			d.Close()
			c.Close()
		}
	}()
	return ln.Addr().String(), conns
}

func imageSource(img string) *passSource {
	return &passSource{inventory: func() (*inventory.Machine, error) { return &inventory.Machine{Hostname: "fake"}, nil },
		open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			d, err := transfer.OpenImage(img, 0)
			if err != nil {
				return nil, nil, nil, err
			}
			return &inventory.Machine{Hostname: "fake", Disks: []inventory.Disk{d.Info()}}, []transfer.SourceDisk{d}, d.Close, nil
		}}
}

// A copy over a line that drops again and again, each time after some more
// of the disk went through, ends well however many drops there were: the
// attempts are counted only over drops in a row that brought nothing new.
// (On the lab, 2026-12-07, the second recovered outage of one copy began at
// "attempt 5 of 20": twenty short drops would have ended a long copy.)
func TestDropsThatWereRecoveredDoNotUseUpTheAttempts(t *testing.T) {
	defer func(d time.Duration) { retryStep = d }(retryStep)
	retryStep = 5 * time.Millisecond
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	dir := t.TempDir()
	img := randImage(t, dir, 8<<20)
	const tok = "tok-drop-0123456789ab"
	out := filepath.Join(dir, "out.img")
	recv := e2eReceiver(t, out, 8<<20, "job1", tok)
	addr, conns := dropLink(t, recv, 1<<20) // about four blocks per connection
	a := agentFlags{blockKB: 256, workers: 2}
	const retries = 3
	res, err := runPassCtl(tl.With("job1", 1), imageSource(img), addr, "job1", tok, false, nil, a.sendOptions(nil), retries, nil, newPassCtl("job1", 1))
	if err != nil {
		t.Fatalf("the copy gave up after %d connections although each one brought more of the disk: %v", atomic.LoadInt32(conns), err)
	}
	if n := atomic.LoadInt32(conns); n <= retries+1 {
		t.Fatalf("the line dropped only %d times: the test needs more drops than the %d attempts allowed in a row", n, retries+1)
	}
	want, _ := os.ReadFile(img)
	got, _ := os.ReadFile(out)
	if !bytes.Equal(want, got) {
		t.Fatal("the new disk differs from the source after the drops")
	}
	// The figures are those of the whole copy, not of what went through
	// after the last reconnect: every block of this disk differed and was
	// sent (on the lab the same day, 16 GiB sent over a line cut twice were
	// reported as "6.4 GiB changed").
	if len(res.Disks) != 1 {
		t.Fatalf("figures: %+v", res.Disks)
	}
	d := res.Disks[0]
	if d.SentBytes != 8<<20 || d.SentBlocks != 32 || d.Unchanged != 0 {
		t.Fatalf("the copy sent the whole 8 MiB disk in 32 blocks over %d connections, but reports %d bytes changed in %d blocks and %d blocks unchanged", atomic.LoadInt32(conns), d.SentBytes, d.SentBlocks, d.Unchanged)
	}
	if d.WireBytes < 8<<20 {
		t.Fatalf("%d bytes on the wire for 8 MiB of data that does not compress", d.WireBytes)
	}
}

// The live figures after a reconnect go on from what was sent before it.
func TestProgressAfterAReconnectGoesOn(t *testing.T) {
	var got []transfer.Progress
	report := func(p transfer.Progress) { got = append(got, p) }
	earlier := map[int]transfer.DiskStats{0: {Disk: 0, SentBytes: 40, WireBytes: 20}, 1: {Disk: 1, SentBytes: 700, WireBytes: 300}}
	f := progressWithEarlier(report, earlier)
	earlier[1] = transfer.DiskStats{} // the caller goes on changing its map
	f(transfer.Progress{Disk: 0, SentBytes: 5, WireBytes: 2})
	f(transfer.Progress{Disk: 1, SentBytes: 5, WireBytes: 2})
	if len(got) != 2 || got[0].SentBytes != 45 || got[0].WireBytes != 22 || got[1].SentBytes != 745 || got[1].WireBytes != 322 {
		t.Fatalf("figures: %+v", got)
	}
	if progressWithEarlier(nil, earlier) != nil {
		t.Fatal("a copy without a progress report got one")
	}
}

// A line that lets nothing through still ends the copy after the allowed
// attempts.
func TestDropsThatBringNothingStillEndTheCopy(t *testing.T) {
	defer func(d time.Duration) { retryStep = d }(retryStep)
	retryStep = 5 * time.Millisecond
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	dir := t.TempDir()
	img := randImage(t, dir, 8<<20)
	const tok = "tok-dead-0123456789ab"
	recv := e2eReceiver(t, filepath.Join(dir, "out.img"), 8<<20, "job1", tok)
	addr, conns := dropLink(t, recv, 0)
	a := agentFlags{blockKB: 256, workers: 2}
	const retries = 3
	_, err := runPassCtl(tl.With("job1", 1), imageSource(img), addr, "job1", tok, false, nil, a.sendOptions(nil), retries, nil, newPassCtl("job1", 1))
	if err == nil {
		t.Fatal("the copy ended well over a line that lets nothing through")
	}
	if !strings.Contains(err.Error(), "giving up after 4 attempts") {
		t.Fatalf("unexpected end: %v", err)
	}
	if n := atomic.LoadInt32(conns); n != retries+1 {
		t.Fatalf("%d connections; want %d", n, retries+1)
	}
}
