// Package tlscompat lets hcimig talk to platforms whose web server offers
// only TLS cipher suites with RSA key exchange (TLS_RSA_WITH_AES_*): Go
// leaves those out by default, and such a server ends the handshake with
// "remote error: tls: handshake failure" before anything is sent (seen
// with a Sangfor platform on 6.11.3, 2026-12-04).
//
// The normal secure suites are always tried first. Only when a server
// refuses them is that address tried again with the RSA AES suites added
// (never RC4 or 3DES), still TLS 1.2 or later, and remembered so later
// connections go straight to it. The certificate checks of the caller's
// configuration (a pinned fingerprint) apply either way.
package tlscompat

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// rsaKex: the RSA key exchange suites added for a server that offers
// nothing else. AES only: no RC4, no 3DES.
var rsaKex = []uint16{
	tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_RSA_WITH_AES_128_CBC_SHA256,
	tls.TLS_RSA_WITH_AES_128_CBC_SHA,
	tls.TLS_RSA_WITH_AES_256_CBC_SHA,
}

var (
	mu     sync.Mutex
	legacy = map[string]bool{} // host:port that needed the RSA suites
	notify func(addr string)
)

// OnLegacy sets what is called (once per address) when a server is
// reached only with the RSA suites: the manager logs it.
func OnLegacy(f func(addr string)) {
	mu.Lock()
	notify = f
	mu.Unlock()
}

// Legacy reports whether addr (host:port) needed the RSA suites.
func Legacy(addr string) bool {
	mu.Lock()
	defer mu.Unlock()
	return legacy[addr]
}

// withRSA: cfg with the RSA AES suites after the normal secure ones.
func withRSA(cfg *tls.Config) *tls.Config {
	c := cfg.Clone()
	var ids []uint16
	for _, s := range tls.CipherSuites() {
		ids = append(ids, s.ID)
	}
	c.CipherSuites = append(ids, rsaKex...)
	if c.MinVersion < tls.VersionTLS12 {
		c.MinVersion = tls.VersionTLS12
	}
	return c
}

// refused: the server ended the handshake for want of a common suite or
// version (not a network error, not a certificate the pin refused).
func refused(err error) bool {
	if err == nil {
		return false
	}
	// By its text: tls.AlertError is not in the older Go the legacy build
	// uses.
	s := err.Error()
	return strings.Contains(s, "handshake failure") || strings.Contains(s, "protocol version") ||
		strings.Contains(s, "insufficient security") || strings.Contains(s, "no cipher suite")
}

// Dial makes a TLS connection to addr (host:port) with cfg, falling back
// to the RSA AES suites when the server refuses the normal ones.
func Dial(ctx context.Context, d *net.Dialer, network, addr string, cfg *tls.Config) (*tls.Conn, error) {
	if cfg == nil {
		cfg = &tls.Config{}
	}
	c := cfg
	if c.ServerName == "" {
		c = cfg.Clone()
		if h, _, err := net.SplitHostPort(addr); err == nil {
			c.ServerName = h
		}
	}
	if Legacy(addr) {
		return dialOnce(ctx, d, network, addr, withRSA(c))
	}
	conn, err := dialOnce(ctx, d, network, addr, c)
	if err == nil || !refused(err) {
		return conn, err
	}
	conn, err2 := dialOnce(ctx, d, network, addr, withRSA(c))
	if err2 != nil {
		return nil, err // the first reason is the one that says most
	}
	mu.Lock()
	first := !legacy[addr]
	legacy[addr] = true
	f := notify
	mu.Unlock()
	if first && f != nil {
		f(addr)
	}
	return conn, nil
}

func dialOnce(ctx context.Context, d *net.Dialer, network, addr string, cfg *tls.Config) (*tls.Conn, error) {
	if d == nil {
		d = &net.Dialer{}
	}
	td := &tls.Dialer{NetDialer: d, Config: cfg}
	conn, err := td.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return conn.(*tls.Conn), nil
}

// Transport makes t dial TLS with cfg and the fallback above (direct
// connections; a request through a proxy is dialled by t as before). The
// connect and the handshake keep a time limit of 30 s each attempt, as
// the transports' own settings did.
func Transport(t *http.Transport, cfg *tls.Config) *http.Transport {
	t.TLSClientConfig = cfg
	t.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		return Dial(ctx, &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}, network, addr, cfg)
	}
	return t
}
