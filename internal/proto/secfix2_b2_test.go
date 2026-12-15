package proto

import (
	"encoding/binary"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A peer that has not proved the job token cannot make either end of a
// handshake set aside more than a handshake needs: a frame header that
// announces a large first frame is refused before anything that size is
// allocated, on the server side and on the client side.
func TestHandshakeFirstFrameIsSmall(t *testing.T) {
	big := uint32(MaxFrame) // allowed for a block, never for a handshake
	header := func() []byte {
		h := make([]byte, 5)
		h[0] = FrameJSON
		binary.BigEndian.PutUint32(h[1:], big)
		return h
	}
	heap := func() uint64 {
		runtime.GC()
		var s runtime.MemStats
		runtime.ReadMemStats(&s)
		return s.TotalAlloc
	}

	// The server side (the manager's relay, a new VM's own listener).
	a, b := net.Pipe()
	lookups := 0
	before := heap()
	done := make(chan error, 1)
	go func() {
		_, _, err := ServerHandshakeWithin(NewConn(b), "fp", func(string, string) (string, bool) { lookups++; return "t", true }, 2*time.Second)
		done <- err
	}()
	a.Write(header())
	err := <-done
	grew := heap() - before
	a.Close()
	if err == nil || !strings.Contains(err.Error(), "too large") || lookups != 0 {
		t.Fatalf("server: err=%v lookups=%d", err, lookups)
	}
	if grew > 8<<20 {
		t.Fatalf("server: %d bytes allocated for a refused first frame", grew)
	}

	// The client side (a sender or a receiver that dialled something that
	// is not the manager).
	was := HandshakeTimeout
	HandshakeTimeout = 2 * time.Second
	defer func() { HandshakeTimeout = was }()
	a, b = net.Pipe()
	before = heap()
	go func() {
		pc := NewConn(b)
		var h authHello
		pc.ReadJSON(&h)
		b.Write(header())
	}()
	err = ClientHandshake(NewConn(a), RoleSender, "job", "t", "fp")
	grew = heap() - before
	a.Close()
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("client: err=%v", err)
	}
	if grew > 8<<20 {
		t.Fatalf("client: %d bytes allocated for a refused first frame", grew)
	}
}

// After the handshake the same connection carries frames up to MaxFrame:
// the bound is for the handshake only.
func TestAfterHandshakeLargeFramesStillPass(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	srv := make(chan error, 1)
	var sc *Conn
	go func() {
		sc = NewConn(b)
		_, _, err := ServerHandshake(sc, "fp", func(string, string) (string, bool) { return "tok", true })
		srv <- err
	}()
	cc := NewConn(a)
	if err := ClientHandshake(cc, RoleSender, "job", "tok", "fp"); err != nil {
		t.Fatal(err)
	}
	if err := <-srv; err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 1<<20) // a block frame far above the handshake bound
	go func() {
		cc.WriteData(&DataHeader{Disk: 1}, payload)
		cc.Flush()
	}()
	typ, p, err := sc.ReadFrame(nil)
	if err != nil || typ != FrameData || len(p) != len(payload)+dataHeaderSize {
		t.Fatalf("data frame after the handshake: %v %q %d", err, typ, len(p))
	}
}
