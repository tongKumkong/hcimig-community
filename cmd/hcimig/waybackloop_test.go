package main

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// ownLine is the new VM's own line: to gives where a connection goes now ("" closes it), and
// for how long it lives (0: as long as it likes).
func ownLine(t *testing.T, to func() (addr string, lives time.Duration, bytes int64)) string {
	ln := e2eListen(t)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer in.Close()
				addr, lives, most := to()
				if addr == "" {
					return
				}
				d, err := net.Dial("tcp", addr)
				if err != nil {
					return
				}
				defer d.Close()
				if lives > 0 {
					time.AfterFunc(lives, func() { in.Close(); d.Close() })
				}
				go func() { io.Copy(in, d); in.Close() }()
				if most > 0 {
					io.CopyN(d, in, most)
					return
				}
				io.Copy(d, in)
			}()
		}
	}()
	return ln.Addr().String()
}

// The copy runs well over the relay. At the new VM's old address another new VM answers by now
// (its lease went there), which refuses the token of this copy.
func TestNoWayBackToAnotherMachine(t *testing.T) {
	defer func(a, b time.Duration) { retryStep, wayBackAfter = a, b }(retryStep, wayBackAfter)
	retryStep = 50 * time.Millisecond
	for _, look := range []time.Duration{time.Hour, 100 * time.Millisecond} {
		wayBackAfter = look
		dir := t.TempDir()
		img, out := randImage(t, dir, 48<<20), filepath.Join(dir, "out.img")
		const tok = "tok-back-0123456789ab"
		recv := e2eReceiver(t, out, 48<<20, "job1", tok)
		other := e2eReceiver(t, filepath.Join(dir, "other.img"), 48<<20, "job2", "tok-other-0123456789")
		var cut, onRelay int32
		direct := ownLine(t, func() (string, time.Duration, int64) {
			switch {
			case atomic.LoadInt32(&onRelay) == 1:
				return other, 0, 0
			case atomic.CompareAndSwapInt32(&cut, 0, 1), atomic.LoadInt32(&cut) == 0:
				return recv, 0, 2 << 20
			}
			return "", 0, 0
		})
		relay := relayLike(t, recv, "job1", tok, func() bool { atomic.StoreInt32(&onRelay, 1); return true }, 200*time.Millisecond)
		ctl := newPassCtl("job1", 1)
		ctl.ways, ctl.relay = []string{direct, relay}, relay
		fl := agentFlags{blockKB: 256, workers: 2}
		o := fl.sendOptions(nil)
		o.LimitBytesPerSec = 12 << 20
		var said heard
		lt := trace.New(trace.Options{Node: "t", Role: "source", Stderr: &said})
		_, err := runPassCtl(lt.With("job1", 1), imageSource(img), direct, "job1", tok, false, nil, o, 20, nil, ctl)
		want, _ := os.ReadFile(img)
		got, _ := os.ReadFile(out)
		if err != nil || !bytes.Equal(want, got) {
			t.Errorf("looked back after %s: the disks are equal: %v; the copy ended with: %v", look, bytes.Equal(want, got), err)
		}
		for _, l := range strings.Split(said.String(), "\n") {
			if strings.Contains(l, "FAILED") && strings.Contains(l, "can be reached at") {
				t.Errorf("looked back after %s: no failure, but said to be one: %s", look, l)
			}
		}
	}
}

type slowTarget struct {
	transfer.TargetDisk
	mu   sync.Mutex
	read int64
}

func (d *slowTarget) ReadAt(p []byte, off int64) (int, error) {
	d.mu.Lock()
	time.Sleep(time.Duration(int64(len(p)) * int64(125*time.Millisecond) >> 20)) // 8 MiB/s: 48 MiB in 6 s
	d.mu.Unlock()
	atomic.AddInt64(&d.read, int64(len(p)))
	return d.TargetDisk.ReadAt(p, off)
}

// A compare of the whole disk (rehash). The new VM's own line takes connections and cuts each after
// a moment; the relay is in order. The new VM needs longer for its disk than the pause between two looks.
func TestAWholeCompareIsNotBegunAgain(t *testing.T) {
	defer func(a, b, c time.Duration) { retryStep, wayBackAfter, wayBackMost = a, b, c }(retryStep, wayBackAfter, wayBackMost)
	retryStep = 50 * time.Millisecond
	for _, look := range []time.Duration{time.Hour, 100 * time.Millisecond} {
		wayBackAfter, wayBackMost = look, look
		dir := t.TempDir()
		img, out := randImage(t, dir, 48<<20), filepath.Join(dir, "out.img")
		const tok = "tok-back-0123456789ab"
		tgt, err := transfer.OpenImageTarget(out, 48<<20)
		if err != nil {
			t.Fatal(err)
		}
		defer tgt.Close()
		data, _ := os.ReadFile(img)
		if _, err := tgt.WriteAt(data, 0); err != nil {
			t.Fatal(err)
		}
		slow := &slowTarget{TargetDisk: tgt}
		recv := e2eServe(t, &transfer.Receiver{Disks: []transfer.TargetDisk{slow}}, "job1", tok)
		direct := ownLine(t, func() (string, time.Duration, int64) { return recv, 300 * time.Millisecond, 0 })
		relay := relayLike(t, recv, "job1", tok, func() bool { return true }, 200*time.Millisecond)
		ctl := newPassCtl("job1", 1)
		ctl.ways, ctl.relay = []string{direct, relay}, relay
		fl := agentFlags{blockKB: 256, workers: 2, rehash: true}
		o := fl.sendOptions(nil)
		var said heard
		lt := trace.New(trace.Options{Node: "t", Role: "source", Stderr: &said})
		done := make(chan error, 1)
		start := time.Now()
		go func() {
			_, err := runPassCtl(lt.With("job1", 1), imageSource(img), direct, "job1", tok, false, nil, o, 20, nil, ctl)
			done <- err
		}()
		select {
		case err := <-done:
			if got, _ := os.ReadFile(out); err != nil || !bytes.Equal(got, data) {
				t.Errorf("looked back after %s: ended after %s with: %v; the disks are equal: %v", look, time.Since(start).Round(time.Second), err, bytes.Equal(got, data))
			}
		case <-time.After(40 * time.Second):
			t.Errorf("looked back after %s: not ended after 40 s; the new VM read %d MiB of a disk of 48, %d times back to its own line", look, atomic.LoadInt64(&slow.read)>>20, strings.Count(said.String(), "again: the copy goes on there"))
		}
	}
}

type heard struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *heard) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *heard) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }
