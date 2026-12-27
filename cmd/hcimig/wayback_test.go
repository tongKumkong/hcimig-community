package main

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// relayLike does what the manager's relay does (internal/manager/server.go): it makes the
// handshake with the source by itself, takes its first word, and waits for so long for the new VM.
func relayLike(t *testing.T, recv, job, tok string, here func() bool, waits time.Duration) string {
	t.Helper()
	cert, fp, err := proto.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ln := e2eListen(t)
	t.Cleanup(func() { ln.Close() })
	splice := func(c net.Conn) {
		defer c.Close()
		pc := proto.NewConn(tls.Server(c, proto.ServerTLS(cert)))
		if _, _, err := proto.ServerHandshake(pc, fp, func(_, j string) (string, bool) { return tok, j == job }); err != nil {
			return
		}
		typ, hello, err := pc.ReadFrame(nil)
		if err != nil {
			return
		}
		for end := time.Now().Add(waits); !here(); time.Sleep(2 * time.Millisecond) {
			if time.Now().After(end) {
				return
			}
		}
		d, dfp, err := proto.DialTLS(recv, 5*time.Second)
		if err != nil {
			return
		}
		defer d.Close()
		dc := proto.NewConn(d)
		if proto.ClientHandshake(dc, proto.RoleSender, job, tok, dfp) != nil || dc.WriteFrame(typ, hello) != nil {
			return
		}
		go func() { io.Copy(pc.Raw(), dc.Buffered()); c.Close() }()
		io.Copy(dc.Raw(), pc.Buffered())
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go splice(c)
		}
	}()
	return ln.Addr().String()
}

// The new VM starts again in the middle of a copy and is away for a while; its own line is in
// order, or comes back a little later than the VM (a firewall that learns it again). The rest of
// the copy, and it can be terabytes, must not stay with the manager's relay because the new VM was
// met there first; and nothing says "reconnected" while there is no new VM: that word took the
// warning away at each try, and a cutover whose new VM was gone was told to nobody.
// All times are a hundredth of the product's.
func TestACopyGoesBackToTheNewVMsOwnLine(t *testing.T) {
	defer func(a, b time.Duration) { retryStep, wayBackAfter = a, b }(retryStep, wayBackAfter)
	retryStep = 50 * time.Millisecond
	for _, c := range []struct {
		name        string
		away, later time.Duration // of the new VM; its own line after it
		look        time.Duration
		met         bool // it is met at the relay first
	}{
		{"away for 40 seconds", 400 * time.Millisecond, 0, time.Hour, false},
		{"away for 80 seconds", 800 * time.Millisecond, 0, time.Hour, false},
		{"away for three minutes", 1800 * time.Millisecond, 0, time.Hour, false},
		{"its own line comes later", 700 * time.Millisecond, 900 * time.Millisecond, 200 * time.Millisecond, true},
	} {
		c := c // its listener may still read it when the next one runs
		wayBackAfter = c.look
		var said bytes.Buffer
		tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: &said})
		trace.SetDefault(tl)
		dir := t.TempDir()
		img, out := randImage(t, dir, 48<<20), filepath.Join(dir, "out.img")
		const tok = "tok-back-0123456789ab"
		recv := e2eReceiver(t, out, 48<<20, "job1", tok)
		var backAt int64 // when the new VM is there again (0: it was never away)
		here := func(more time.Duration) bool {
			at := atomic.LoadInt64(&backAt)
			return at == 0 || time.Now().UnixNano() > at+int64(more)
		}
		ln := e2eListen(t)
		t.Cleanup(func() { ln.Close() })
		go func() {
			for {
				in, err := ln.Accept()
				if err != nil {
					return
				}
				if !here(c.later) {
					in.Close()
					continue
				}
				go func() {
					defer in.Close()
					d, err := net.Dial("tcp", recv)
					if err != nil {
						return
					}
					defer d.Close()
					go io.Copy(in, d)
					if atomic.LoadInt64(&backAt) == 0 {
						if n, _ := io.CopyN(d, in, 2<<20); n == 2<<20 {
							atomic.StoreInt64(&backAt, time.Now().Add(c.away).UnixNano())
						}
						return
					}
					io.Copy(d, in)
				}()
			}
		}()
		direct := ln.Addr().String()
		relay := relayLike(t, recv, "job1", tok, func() bool { return here(0) }, 200*time.Millisecond)
		ctl := newPassCtl("job1", 1)
		ctl.ways, ctl.relay = []string{direct, relay}, relay
		var over atomic.Value
		over.Store("")
		a := agentFlags{blockKB: 256, workers: 2}
		o := a.sendOptions(func(p transfer.Progress) {
			if p.Mode != "" {
				over.Store(p.Mode)
			}
		})
		if c.met {
			o.LimitBytesPerSec = 12 << 20 // it is looked for once a second at most
		}
		res, err := runPassCtl(tl.With("job1", 1), imageSource(img), direct, "job1", tok, false, nil, o, 20, nil, ctl)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		want, _ := os.ReadFile(img)
		if got, _ := os.ReadFile(out); !bytes.Equal(want, got) {
			t.Fatalf("%s: the new disk differs from the source", c.name)
		}
		if m := over.Load(); m != "direct" {
			t.Errorf("%s: the copy ended over %q", c.name, m)
		}
		sent := int64(0)
		for _, d := range res.Disks {
			sent += d.SentBytes
		}
		if sent > 52<<20 { // what was under way when a line broke
			t.Errorf("%s: %d MiB sent for a disk of 48", c.name, sent>>20)
		}
		record := said.String()
		if met := strings.Contains(record, "reconnected to "+relay); met != c.met || !strings.Contains(record, "the new VM answers at "+direct+" again: the copy goes on there") || !strings.Contains(record, "through the manager relay "+relay) {
			t.Errorf("%s: met at the relay: %v\n%s", c.name, met, strings.ReplaceAll(strings.ReplaceAll(record, direct, "DIRECT"), relay, "RELAY"))
		}
	}
}
