package main

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

type connTo struct {
	net.Conn
	ip string
}

func (c connTo) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.ParseIP(c.ip), Port: 443} }

// A name that cannot be looked up any more is dialled at its last address; any
// other failure stays one.
func TestDialsTheLastAddressOfAName(t *testing.T) {
	var asked []string
	noNames, down := false, false
	l := &lastAddr{dial: func(_ context.Context, _, addr string) (net.Conn, error) {
		asked = append(asked, addr)
		switch {
		case down:
			return nil, &net.OpError{Op: "dial", Err: errors.New("connection refused")}
		case noNames && !strings.HasPrefix(addr, "192."):
			return nil, &net.OpError{Op: "dial", Err: &net.DNSError{Err: "server misbehaving", Name: "manager.example"}}
		}
		return connTo{ip: "192.0.2.7"}, nil
	}}
	dial := func(addr string) error {
		asked = nil
		_, err := l.DialContext(context.Background(), "tcp", addr)
		return err
	}
	noNames = true
	if err := dial("manager.example:443"); err == nil || len(asked) != 1 {
		t.Fatalf("never seen before: %v, asked %v", err, asked)
	}
	noNames = false
	if err := dial("manager.example:443"); err != nil {
		t.Fatal(err)
	}
	noNames = true
	if err := dial("manager.example:443"); err != nil || strings.Join(asked, " ") != "manager.example:443 192.0.2.7:443" {
		t.Fatalf("its DNS server is stopped: %v, asked %v", err, asked)
	}
	if err := dial("other.example:443"); err == nil {
		t.Fatal("another name took the address")
	}
	down = true
	if err := dial("manager.example:443"); err == nil || len(asked) != 1 {
		t.Fatalf("it refuses: %v, asked %v", err, asked)
	}
	if err := dial("192.0.2.7:443"); err == nil || len(asked) != 1 {
		t.Fatalf("an address: %v, asked %v", err, asked)
	}
}
