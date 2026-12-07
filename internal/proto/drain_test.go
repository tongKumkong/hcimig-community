package proto

import (
	"net"
	"testing"
	"time"
)

// DrainPeer returns when the peer closes, having thrown away what was still
// unread, and gives up after its wait when the peer never closes.
func TestDrainPeer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dial := func() (net.Conn, *Conn) {
		a, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		b, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		return a, NewConn(b)
	}

	// The peer sends pings, reads the last word, then closes.
	peer, c := dial()
	pc := NewConn(peer)
	pc.StartKeepalive(5*time.Millisecond, time.Minute)
	time.Sleep(40 * time.Millisecond) // pings pile up unread
	if err := c.WriteJSON(map[string]string{"op": "done"}); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		var m map[string]string
		for {
			if err := pc.ReadJSON(&m); err != nil {
				got <- err
				return
			}
			if m["op"] == "done" {
				peer.Close()
				got <- nil
				return
			}
		}
	}()
	start := time.Now()
	c.DrainPeer(20 * time.Second)
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("waited %s although the peer closed", d)
	}
	if err := <-got; err != nil {
		t.Fatalf("the peer did not get the last word: %v", err)
	}
	c.Close()

	// A peer that never closes: the wait ends by itself.
	peer2, c2 := dial()
	defer peer2.Close()
	start = time.Now()
	c2.DrainPeer(150 * time.Millisecond)
	if d := time.Since(start); d < 100*time.Millisecond || d > 5*time.Second {
		t.Fatalf("waited %s for a peer that never closes, want about 150ms", d)
	}
	c2.Close()
}
