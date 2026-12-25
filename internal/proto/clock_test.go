package proto

import (
	"crypto/tls"
	"net"
	"testing"
	"time"
)

// A node whose clock is years off still connects to the pinned manager:
// the fingerprint decides, not the certificate's dates.
func TestPinnedTLSIgnoresTheClock(t *testing.T) {
	cert, fp, err := SelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", ServerTLS(cert))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.(*tls.Conn).Handshake()
			c.Close()
		}
	}()
	for _, off := range []time.Duration{-30 * 365 * 24 * time.Hour, 30 * 365 * 24 * time.Hour} {
		cfg := PinnedTLS(fp)
		cfg.Time = func() time.Time { return time.Now().Add(off) }
		c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", ln.Addr().String(), cfg)
		if err != nil {
			t.Fatalf("clock %s off: %v", off, err)
		}
		c.Close()
	}
	// The pin still holds. One certificate in 256 begins with 00 itself.
	wrong := "00" + fp[2:]
	if wrong == fp {
		wrong = "01" + fp[2:]
	}
	if c, err := tls.Dial("tcp", ln.Addr().String(), PinnedTLS(wrong)); err == nil {
		c.Close()
		t.Fatal("a wrong pin must fail")
	}
}
