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
// is checked by the manager's fingerprint, as always.
type lastAddr struct {
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
	mu   sync.Mutex
	at   map[string]string // name -> address
}

// last: the address a name had at the last connection ("": none yet).
func (l *lastAddr) last(name string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at[name]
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
