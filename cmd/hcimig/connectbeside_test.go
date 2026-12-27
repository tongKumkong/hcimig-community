package main

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// closedConn says when it is closed.
type closedConn struct {
	net.Conn
	closed *int32
}

func (c closedConn) Close() error { atomic.StoreInt32(c.closed, 1); return c.Conn.Close() }

// The final copy of a VM read through its platform connects to the new VM while the platform
// opens the disks. It connected after that, with the source off: over a distance, or through the
// relay, a second more of every cutover.
func TestAFinalCopyConnectsWhileTheDisksAreOpened(t *testing.T) {
	const tok = "tok-beside-0123456789"
	old := dataDial
	t.Cleanup(func() { dataDial = old })
	defer func(d time.Duration) { retryStep = d }(retryStep)
	retryStep = time.Minute // an attempt after a pause would show
	for i, c := range []struct {
		name             string
		final            bool
		failOnce         bool  // the attempt beside the opening does not get through
		opening          error // what the opening ends with
		atOpen, atTheEnd int32 // connections asked for when the disks are open, and when the copy is done
	}{
		{"final copy", true, false, nil, 1, 1},
		{"no connection at first", true, true, nil, 1, 2},
		{"disks not opened", true, false, errors.New("the snapshot was refused"), 1, 1},
		{"any other copy", false, false, nil, 0, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			var dials, closed int32
			job := fmt.Sprint("beside", i)
			dataDial = func(addr string, d time.Duration) (net.Conn, string, error) {
				if atomic.AddInt32(&dials, 1) == 1 && c.failOnce {
					return nil, "", errors.New("no route to host")
				}
				l, fp, err := old(addr, d)
				if err != nil {
					return nil, "", err
				}
				return closedConn{l, &closed}, fp, nil
			}
			var said safeBuf
			lt := trace.New(trace.Options{Node: "col01", Role: "source", Stderr: &said})
			dir := t.TempDir()
			img := randImage(t, dir, 2<<20)
			addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 2<<20, job, tok)
			var atOpen int32
			f := &pausingSource{img: img}
			src := f.pass()
			src.pauses, src.checkFirst = nil, true
			open := src.open
			src.open = func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
				for end := time.Now().Add(time.Second); atomic.LoadInt32(&dials) == 0 && time.Now().Before(end); {
					time.Sleep(5 * time.Millisecond)
				}
				atOpen = atomic.LoadInt32(&dials)
				if c.opening != nil {
					return nil, nil, nil, c.opening
				}
				return open(tl, quiesce, disks)
			}
			a := agentFlags{blockKB: 256, workers: 2, final: c.final}
			res, err := runPassCtl(lt.With(job, 1), src, addr, job, tok, false, nil, a.sendOptions(nil), 2, nil, newPassCtl(job, 1))
			if !errors.Is(err, c.opening) || (res == nil) != (err != nil) {
				t.Fatalf("result %v, error %v; said:\n%s", res != nil, err, said.String())
			}
			if n := atomic.LoadInt32(&dials); atOpen != c.atOpen || n != c.atTheEnd {
				t.Errorf("connections asked for: %d when the disks were open, %d in all; want %d and %d", atOpen, n, c.atOpen, c.atTheEnd)
			}
			for end := time.Now().Add(5 * time.Second); atomic.LoadInt32(&closed) == 0; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the connection was left open")
				}
			}
			if c.opening == nil && strings.Count(said.String(), "connected to ") != 1 {
				t.Errorf("said of the connection:\n%s", said.String())
			}
		})
	}
}
