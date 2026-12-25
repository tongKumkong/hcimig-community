package main

import (
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// safeBuf: a log buffer read while the logger writes.
type safeBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// blackhole stands between the sender and the new VM like a link that goes
// silent: until cut it forwards both ways; from then on nothing goes
// through, and nothing is refused or closed either. What the sender writes
// is taken and thrown away (the first hop of a relay that still answers),
// and new connections are taken and never answered.
func blackhole(t *testing.T, to string) (addr string, cut func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var dead int32
	var mu sync.Mutex
	var held []net.Conn
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
	})
	pipe := func(dst, src net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 && atomic.LoadInt32(&dead) == 0 {
				dst.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
			if atomic.LoadInt32(&dead) == 1 {
				go io.Copy(io.Discard, c) // taken, never answered
				continue
			}
			d, err := net.Dial("tcp", to)
			if err != nil {
				c.Close()
				continue
			}
			mu.Lock()
			held = append(held, d)
			mu.Unlock()
			go pipe(d, c)
			go pipe(c, d)
		}
	}()
	return ln.Addr().String(), func() { atomic.StoreInt32(&dead, 1) }
}

// pausingSource: a source whose opening pauses its writes (as a Linux
// agent's freeze does), with when it was opened and released.
type pausingSource struct {
	img                string
	opens, releases    int32
	mu                 sync.Mutex
	openedAt, released time.Time
	onOpen             func()
}

func (f *pausingSource) pass() *passSource {
	ps := &passSource{inventory: func() (*inventory.Machine, error) { return &inventory.Machine{Hostname: "fake"}, nil },
		pauses: func(quiesce bool) bool { return quiesce }}
	ps.open = func(tl *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		atomic.AddInt32(&f.opens, 1)
		if f.onOpen != nil {
			f.onOpen()
		}
		d, err := transfer.OpenImage(f.img, 0)
		if err != nil {
			return nil, nil, nil, err
		}
		f.mu.Lock()
		f.openedAt = time.Now()
		f.mu.Unlock()
		ps.held = func() error { return nil } // paused: nothing runs out by itself here
		return &inventory.Machine{Hostname: "fake", Disks: []inventory.Disk{d.Info()}}, []transfer.SourceDisk{d}, func() error {
			if atomic.AddInt32(&f.releases, 1) == 1 {
				f.mu.Lock()
				f.released = time.Now()
				f.mu.Unlock()
			}
			return d.Close()
		}, nil
	}
	return ps
}

// L2 (b), the lab on release 141: the automatic try of a final copy paused
// the source's writes again although the link to the new VM was still down
// (it paused, then waited on its dial: 49 s). Now nothing is paused before a
// connection to the new VM has passed the handshake: with the link down,
// refused or silent, the source is never opened.
func TestNoPauseBeforeTheNewVMAnswers(t *testing.T) {
	defer func(a time.Duration, b time.Duration) { retryStep, preDialFor = a, b }(retryStep, preDialFor)
	retryStep, preDialFor = 20*time.Millisecond, 200*time.Millisecond
	dir := t.TempDir()
	img := randImage(t, dir, 1<<20)
	silent, cut := blackhole(t, closedPort(t))
	cut()
	for name, target := range map[string]string{"refused": closedPort(t), "silent": silent} {
		var said safeBuf
		lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said})
		f := &pausingSource{img: img}
		a := agentFlags{blockKB: 256, workers: 2}
		o := a.sendOptions(nil)
		o.Final = true
		_, err := runPassCtl(lt.With("job1", 2), f.pass(), target, "job1", "tok-pause-0123456789", true, nil, o, 2, nil, newPassCtl("job1", 2))
		if err == nil || !strings.Contains(err.Error(), "This machine's writes were not paused") {
			t.Fatalf("%s: the pass ends with %v", name, err)
		}
		if n := atomic.LoadInt32(&f.opens); n != 0 {
			t.Fatalf("%s: the source was opened (its writes paused) %d time(s) with no link to the new VM", name, n)
		}
		if out := said.String(); !strings.Contains(out, "attempt 2 of 2") || !strings.Contains(out, "This machine's writes are not paused") {
			t.Fatalf("%s: what the agent said:\n%s", name, out)
		}
	}
}

// With the link up, the source is paused only after the new VM answered,
// and the copy goes through on that same connection.
func TestPauseComesAfterTheHandshake(t *testing.T) {
	var said safeBuf
	lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said})
	dir := t.TempDir()
	img := randImage(t, dir, 2<<20)
	const tok = "tok-order-0123456789a"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 2<<20, "job1", tok)
	f := &pausingSource{img: img}
	var before string
	f.onOpen = func() { before = said.String() }
	a := agentFlags{blockKB: 256, workers: 2}
	if _, err := runPassCtl(lt.With("job1", 1), f.pass(), addr, "job1", tok, true, nil, a.sendOptions(nil), 2, nil, newPassCtl("job1", 1)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(before, "the new VM answered, so this machine's writes can be paused for the copy") {
		t.Fatalf("the source was opened before the new VM answered; said until then:\n%s", before)
	}
	if atomic.LoadInt32(&f.opens) != 1 || atomic.LoadInt32(&f.releases) != 1 {
		t.Fatalf("opened %d, released %d", f.opens, f.releases)
	}
}

// L2 (a), the lab on release 141: a final copy whose link was blackholed
// while the source's writes were paused noticed it only at the 60 s idle
// time, and its 30 s window came on top (1 min 44 s paused). Now the link
// is watched tightly while paused and the window counts from when the new
// VM was last heard: the writes go on about one window after the link went
// silent. The ordinary idle time (transfer.PingIdle, 60 s) is left as it is
// here: the old code takes more than a minute.
func TestPausedBlackholeReleasedWithinTheWindow(t *testing.T) {
	defer func(a, b time.Duration) { pausedReconnect, pausedRetryStep = a, b }(pausedReconnect, pausedRetryStep)
	defer func(a, b, c time.Duration) { proto.TightIdle, proto.TightPingEvery, proto.TightUserTimeout = a, b, c }(proto.TightIdle, proto.TightPingEvery, proto.TightUserTimeout)
	defer func(a time.Duration) { transfer.PingEvery = a }(transfer.PingEvery)
	pausedReconnect, pausedRetryStep = 1500*time.Millisecond, 50*time.Millisecond
	transfer.PingEvery = 100 * time.Millisecond // the new VM's pings (15 s in real life)
	proto.TightIdle, proto.TightPingEvery, proto.TightUserTimeout = 400*time.Millisecond, 50*time.Millisecond, 300*time.Millisecond
	var said safeBuf
	lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said})
	trace.SetDefault(lt)
	dir := t.TempDir()
	const size = 32 << 20
	img := randImage(t, dir, size)
	const tok = "tok-hole-0123456789ab"
	recv := e2eReceiver(t, filepath.Join(dir, "out.img"), size, "job1", tok)
	addr, cut := blackhole(t, recv)
	f := &pausingSource{img: img}
	var cutAt atomic.Value
	a := agentFlags{blockKB: 256, workers: 2, limitMbps: 40}
	o := a.sendOptions(func(p transfer.Progress) {
		if p.TotalDone > 2<<20 && cutAt.Load() == nil {
			cutAt.Store(time.Now())
			cut()
		}
	})
	o.Final = true
	done := make(chan error, 1)
	go func() {
		_, err := runPassCtl(lt.With("job1", 3), f.pass(), addr, "job1", tok, true, nil, o, 20, nil, newPassCtl("job1", 3))
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("the pass still runs 20 s after the link went silent: the writes stay paused\n%s", said.String())
	}
	if err == nil || !transfer.IsPausedLost(err.Error()) {
		t.Fatalf("the final copy ends with %v", err)
	}
	at, _ := cutAt.Load().(time.Time)
	f.mu.Lock()
	rel := f.released
	f.mu.Unlock()
	if at.IsZero() || rel.IsZero() {
		t.Fatalf("cut %v released %v", at, rel)
	}
	took := rel.Sub(at)
	t.Logf("the link went silent; the writes went on %s later (window %s, tight idle %s)", took.Round(time.Millisecond), pausedReconnect, proto.TightIdle)
	if took > pausedReconnect+time.Second {
		t.Fatalf("the writes went on %s after the link went silent; want about the window (%s)\n%s", took, pausedReconnect, said.String())
	}
	if !strings.Contains(said.String(), "counted from when the new VM was last heard") {
		t.Fatalf("what the agent said:\n%s", said.String())
	}
}
