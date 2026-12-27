package main

import (
	"context"
	"errors"
	"net"
	"sync"
)

// lastAddr dials, and where a name cannot be looked up now it takes the address
// that name had at the last connection. A domain controller mostly asks itself
// for names, and its DNS service stops with its directory service: without this
// its agent would lose the manager in the middle of a cutover. Who answers there
// is checked by the manager's fingerprint, as always. That of the manager's name
// is in the node file too (nodeState.At), for a program that is started then.
type lastAddr struct {
	dial  func(ctx context.Context, network, addr string) (net.Conn, error)
	mu    sync.Mutex
	at    map[string]string // name -> address
	fresh bool              // one of them is new since news was asked
}

// last: the address a name had at the last connection ("": none yet).
func (l *lastAddr) last(name string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at[name]
}

// known: the address that name had when the program before this one was there.
func (l *lastAddr) known(name, addr string) {
	if addr != "" {
		l.mu.Lock()
		l.at = map[string]string{name: addr}
		l.mu.Unlock()
	}
}

// news: an address is new or changed since this was asked last.
func (l *lastAddr) news() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	is := l.fresh
	l.fresh = false
	return is
}

func (l *lastAddr) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := l.dial(ctx, network, addr)
	name, port, serr := net.SplitHostPort(addr)
	if serr != nil || net.ParseIP(name) != nil {
		return c, err
	}
	last := l.last(name)
	l.mu.Lock()
	if err == nil {
		if a, ok := c.RemoteAddr().(*net.TCPAddr); ok {
			if l.at == nil {
				l.at = map[string]string{}
			}
			l.fresh = l.fresh || l.at[name] != a.IP.String()
			l.at[name] = a.IP.String()
		}
	}
	l.mu.Unlock()
	var noName *net.DNSError
	if last != "" && errors.As(err, &noName) {
		return l.dial(ctx, network, net.JoinHostPort(last, port))
	}
	return c, err
}
