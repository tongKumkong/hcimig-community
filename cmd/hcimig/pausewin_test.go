package main

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// closedPort: an address where nothing listens (the new VM's receiver is
// gone): every connection is refused at once.
func closedPort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := l.Addr().String()
	l.Close()
	return a
}

// The lab, 2026-12-11: a final copy whose connection was refused kept the
// Linux source's writes paused while it tried 20 times over a quarter of
// an hour. Now: one short window, then the writes go on, the manager is told
// why, and the final copy ends as failed with a reason the manager knows.
func TestPausedSourceDoesNotWaitOnRetries(t *testing.T) {
	defer func(a, b time.Duration) { pausedReconnect, pausedRetryStep = a, b }(pausedReconnect, pausedRetryStep)
	pausedReconnect, pausedRetryStep = 400*time.Millisecond, 50*time.Millisecond
	var said bytes.Buffer
	lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said})
	var released int32
	pz := newPauseWatch(func() { atomic.AddInt32(&released, 1) })
	start := time.Now()
	_, err := sendWithRetryCtl(lt, closedPort(t), "j1", "tok", &inventory.Machine{}, nil, transfer.SendOptions{Final: true}, 20, lt.Step("pass.copy", nil), nil, pz, nil)
	took := time.Since(start)
	if err == nil || !transfer.IsPausedLost(err.Error()) {
		t.Fatalf("the final copy ends with %v", err)
	}
	if took > 5*time.Second {
		t.Fatalf("the writes stayed paused for %s: the retries were waited for", took)
	}
	if atomic.LoadInt32(&released) != 1 || pz.paused() || !pz.wasReleased() {
		t.Fatalf("released %d times, paused %v", released, pz.paused())
	}
	out := said.String()
	if !strings.Contains(out, "is tried again for 400ms at most") || !strings.Contains(out, "this machine's writes go on now") {
		t.Fatalf("what the agent said:\n%s", out)
	}
}

// A relay answers while the new VM behind it is gone: it passes each
// handshake, waits for the new VM and closes, or says nothing for a long time.
// Every such try began the window anew, and the writes stayed paused through
// all of them.
func TestARelayWithoutANewVMDoesNotKeepTheWritesPaused(t *testing.T) {
	defer func(a, b time.Duration) { pausedReconnect, pausedRetryStep = a, b }(pausedReconnect, pausedRetryStep)
	pausedReconnect, pausedRetryStep = 600*time.Millisecond, 20*time.Millisecond
	cert, fp, err := proto.SelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	const tok = "tok-relay-0123456789a"
	img := randImage(t, t.TempDir(), 1<<20)
	for _, waits := range []time.Duration{300 * time.Millisecond, time.Minute} {
		waits := waits
		ln, err := tls.Listen("tcp", "127.0.0.1:0", proto.ServerTLS(cert))
		if err != nil {
			t.Fatal(err)
		}
		over := make(chan struct{})
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					if _, _, err := proto.ServerHandshake(proto.NewConn(c), fp, func(string, string) (string, bool) { return tok, true }); err == nil {
						select {
						case <-time.After(waits):
						case <-over:
						}
					}
				}()
			}
		}()
		f := &pausingSource{img: img}
		a := agentFlags{blockKB: 256, workers: 2}
		o := a.sendOptions(nil)
		o.Final = true
		lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: io.Discard})
		done := make(chan error, 1)
		go func() {
			_, err := runPassCtl(lt.With("job1", 3), f.pass(), ln.Addr().String(), "job1", tok, true, nil, o, 20, nil, newPassCtl("job1", 3))
			done <- err
		}()
		select {
		case err = <-done:
		case <-time.After(8 * time.Second):
			t.Errorf("a relay that waits %s: the writes are still paused", waits)
		}
		close(over)
		ln.Close()
		if t.Failed() {
			return
		}
		f.mu.Lock()
		held := f.released.Sub(f.openedAt)
		f.mu.Unlock()
		if err == nil || !transfer.IsPausedLost(err.Error()) || held > 3*time.Second {
			t.Fatalf("a relay that waits %s: the writes were paused for %s, and the copy ends with %v", waits, held, err)
		}
	}
}

// Every disk is stored, and the pause is kept until the source is off the
// network. A break while the new VM adapts the system does not end it: the new
// VM takes the next connection and answers when it is through, which may be
// after more than one window. Nor does the answer, which was taken for one to
// an earlier order: that ends a pause (managed.go), because the machine wrote
// in between.
func TestAKeptPauseOutlivesABreakInTheAdaptation(t *testing.T) {
	defer func(a, b time.Duration) { pausedReconnect, pausedRetryStep = a, b }(pausedReconnect, pausedRetryStep)
	pausedReconnect, pausedRetryStep = 250*time.Millisecond, 20*time.Millisecond
	dir := t.TempDir()
	d, err := transfer.OpenImage(randImage(t, dir, 1<<20), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	tgt, err := transfer.OpenImageTarget(filepath.Join(dir, "out.img"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer tgt.Close()
	var f *forwarder
	var before int32 // connections until the break
	r := &transfer.Receiver{Disks: []transfer.TargetDisk{tgt}, Finalize: func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
		atomic.StoreInt32(&before, atomic.LoadInt32(&f.tunnels))
		f.kill()
		f.start(t)
		time.Sleep(800 * time.Millisecond)
		return "adapted", nil
	}}
	const tok = "tok-kept-0123456789ab"
	f = newForwarder(t, e2eServe(t, r, "job1", tok))
	var released int32
	pz := newPauseWatch(func() { atomic.AddInt32(&released, 1) })
	defer pz.gone()
	a := agentFlags{blockKB: 256, workers: 2}
	o := a.sendOptions(nil)
	o.Final, o.Stored = true, func() {}
	lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: io.Discard})
	res, err := sendWithRetryCtl(lt, f.addr, "job1", tok, &inventory.Machine{Hostname: "db01", Disks: []inventory.Disk{d.Info()}}, []transfer.SourceDisk{d}, o, 20, lt.Step("pass.copy", nil), nil, pz, nil)
	if n := atomic.LoadInt32(&f.tunnels) - atomic.LoadInt32(&before); err != nil || !res.FinalizeOK || res.AlreadyFinal || n != 1 {
		t.Fatalf("the final copy ends with %v, %+v after %d connections since the break", err, res, n)
	}
	if atomic.LoadInt32(&released) != 0 || pz.wasReleased() {
		t.Fatal("the writes were let go on while the new VM adapted the system")
	}
}

// Every disk stored already (the pause kept until the source is off the
// network): the writes go on and the copy is not failed for it.
func TestPausedLostAfterEveryDiskStoredLetsGoAndGoesOn(t *testing.T) {
	var said bytes.Buffer
	lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said})
	var released int32
	pz := newPauseWatch(func() { atomic.AddInt32(&released, 1) })
	if err := pz.letGo(lt, nil, true); err != nil {
		t.Fatal(err)
	}
	if released != 1 || pz.paused() || !strings.Contains(said.String(), "the pause is not kept") {
		t.Fatalf("released %d, paused %v:\n%s", released, pz.paused(), said.String())
	}
	var nilWatch *pauseWatch
	if nilWatch.paused() || nilWatch.wasReleased() {
		t.Fatal("no pause: nothing is paused")
	}
}
