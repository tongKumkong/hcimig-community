//go:build linux && (amd64 || arm64)

package proto

import (
	"io"
	"net"
	"testing"
	"time"
)

// What is read from the kernel's own structure is what happened on the
// connection.
func TestTheKernelSaysWhatAConnectionDid(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan int64, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- -1
			return
		}
		defer c.Close()
		n, _ := io.Copy(io.Discard, io.LimitReader(c, 24<<20))
		got <- n
	}()
	c, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	l := NewConn(c).LinkTuner()
	if l == nil {
		t.Skip("this kernel says too little about a connection")
	}
	was, _ := l.k.info()
	if _, err := c.Write(make([]byte, 24<<20)); err != nil {
		t.Fatal(err)
	}
	if n := <-got; n != 24<<20 {
		t.Fatalf("%d bytes arrived", n)
	}
	var in linkInfo
	for end := time.Now().Add(2 * time.Second); in.acked-was.acked < 24<<20 && time.Now().Before(end); time.Sleep(time.Millisecond) {
		in, _ = l.k.info()
	}
	if n := in.acked - was.acked; n != 24<<20 {
		t.Fatalf("%d bytes acknowledged", n)
	}
	if in.segs < 100 || in.segs > 24<<20/500 || in.lost > in.segs || in.rtt <= 0 || in.rtt > time.Second || in.best <= 0 || in.best > in.rtt+time.Second || in.buf < 4096 {
		t.Fatalf("%+v", in)
	}
	if in.busy <= 0 || in.busy > 10*time.Second || in.short < 0 || in.short > in.busy {
		t.Fatalf("busy %s, held up by the buffer %s", in.busy, in.short)
	}
	from := l.k.control()
	if !l.k.offers(from) || l.k.offers("no-such-control") {
		t.Fatalf("in use: %q", from)
	}
	if l.k.offers("reno") {
		if err := l.k.setControl("reno"); err != nil || l.k.control() != "reno" {
			t.Fatalf("%v, in use: %q", err, l.k.control())
		}
	}
	if err := l.k.setBuffer(8 << 20); err == nil {
		if in, _ = l.k.info(); in.buf != 8<<20 {
			t.Fatalf("a buffer of 8 MiB is %d bytes", in.buf)
		}
	}
}
