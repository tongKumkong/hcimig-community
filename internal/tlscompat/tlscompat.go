// Package tlscompat lets hcimig talk to platforms whose TLS is older than
// what Go offers by default. Each kind of old server fails a modern
// handshake its own way:
//
//   - it offers only RSA key exchange (TLS_RSA_WITH_AES_*) and answers
//     "handshake failure" (a Sangfor platform on 6.11.3, 2026-12-04);
//   - it offers only those and closes the connection without a word, "EOF"
//     (VMware ESXi 6.0 and its vCenter, 2026-12-21);
//   - it cannot read a large ClientHello (the post-quantum key share) and
//     hangs up (old load balancers and firewalls);
//   - it speaks only TLS 1.0 or 1.1 (ESXi 5.x-era stacks, old iLO / iDRAC).
//
// So a connection climbs a ladder, one step at a time and only when the
// server refuses or hangs up during the handshake (never when the host is
// down or the certificate is refused):
//
//	Modern       Go's own settings: TLS 1.2/1.3, its secure suites
//	OlderSuites  the RSA AES suites added after those, the classic key
//	             shares only (a small ClientHello), still TLS 1.2 or later
//	OldProtocol  TLS 1.0 and 1.1 allowed as well (AES-CBC suites)
//
// RC4 and 3DES are never offered. The certificate checks of the caller's
// configuration (a pinned fingerprint) apply on every step. The step that
// worked is remembered per address, so later connections go straight to
// it, and is said once (OnLegacy) so the operator knows the platform is old.
package tlscompat

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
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

// Level is a step of the ladder.
type Level int

const (
	Modern Level = iota
	OlderSuites
	OldProtocol
	levels // how many steps there are
)

// String says the step in a sentence the log can carry.
func (l Level) String() string {
	switch l {
	case OlderSuites:
		return "only TLS cipher suites with RSA key exchange or a small handshake; hcimig connects to it with those (AES, TLS 1.2, its certificate still checked)"
	case OldProtocol:
		return "only TLS 1.0 or 1.1; hcimig connects to it with those (AES, never RC4 or 3DES, its certificate still checked)"
	}
	return "modern TLS"
}

// classicCurves: key shares without the post-quantum one, whose size some
// old servers and middleboxes cannot take.
var classicCurves = []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}

var (
	mu     sync.Mutex
	legacy = map[string]Level{} // host:port that needed a step above Modern
	notify func(addr string, l Level)
)

// OnLegacy sets what is called (once per address and step) when a server
// is reached only on a step above Modern: the manager logs it.
func OnLegacy(f func(addr string, l Level)) {
	mu.Lock()
	notify = f
	mu.Unlock()
}

// Legacy reports whether addr (host:port) needed a step above Modern.
func Legacy(addr string) bool { return LevelOf(addr) > Modern }

// LevelOf: the step that last worked for addr (Modern when none did).
func LevelOf(addr string) Level {
	mu.Lock()
	defer mu.Unlock()
	return legacy[addr]
}

// Remember records that addr needed step l, and says it the first time.
// For connections not made through Dial too (the NFC service of an ESXi
// host).
func Remember(addr string, l Level) {
	mu.Lock()
	old := legacy[addr]
	if l > Modern {
		legacy[addr] = l
	} else {
		delete(legacy, addr)
	}
	f := notify
	mu.Unlock()
	if l > Modern && l != old && f != nil {
		f(addr, l)
	}
}

// Step: cfg as it is used on step l of the ladder.
func Step(cfg *tls.Config, l Level) *tls.Config {
	if l <= Modern {
		return cfg
	}
	c := cfg.Clone()
	var ids []uint16
	for _, s := range tls.CipherSuites() {
		ids = append(ids, s.ID)
	}
	c.CipherSuites = append(ids, rsaKex...)
	c.CurvePreferences = classicCurves
	if l >= OldProtocol {
		c.MinVersion, c.MaxVersion = tls.VersionTLS10, tls.VersionTLS12
	} else if c.MinVersion < tls.VersionTLS12 {
		c.MinVersion = tls.VersionTLS12
	}
	return c
}

// Order: the steps to try for addr, the remembered one first, then the
// others upwards (a platform that was updated goes back down by itself on
// the next refusal).
func Order(addr string) []Level {
	first := LevelOf(addr)
	out := []Level{first}
	for l := Modern; l < levels; l++ {
		if l != first {
			out = append(out, l)
		}
	}
	return out
}

// LadderError: every step was refused. It reads as the first refusal (the
// one that says most), followed by what else was tried.
type LadderError struct {
	First error
	Last  error
}

func (e *LadderError) Error() string {
	return e.First.Error() + " (tried again with the RSA cipher suites and a small handshake, and with TLS 1.0/1.1: " + e.Last.Error() + ")"
}

func (e *LadderError) Unwrap() error { return e.First }

// refused: the server ended the handshake for want of a common suite or
// version (not a certificate the pin refused). A server that closes the
// connection once it has read the ClientHello counts too: ESXi 6.0 says
// nothing and hangs up ("EOF"), where a newer one would send the alert. A
// failure to connect at all ("connection refused", a time-out) does not
// count, so a host that is down is not tried twice.
func refused(err error) bool {
	if err == nil {
		return false
	}
	// By its text: tls.AlertError is not in the older Go the legacy build
	// uses.
	s := err.Error()
	return strings.Contains(s, "handshake failure") || strings.Contains(s, "protocol version") ||
		strings.Contains(s, "insufficient security") || strings.Contains(s, "no cipher suite") ||
		HungUp(err)
}

// HungUp: the server closed or reset the connection during the handshake
// without a TLS alert.
func HungUp(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	s := err.Error()
	return strings.HasSuffix(s, "EOF") || strings.Contains(s, "connection reset") ||
		strings.Contains(s, "forcibly closed") // Windows
}

// Dial makes a TLS connection to addr (host:port) with cfg, climbing the
// ladder above when the server refuses or hangs up.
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
	var first, last error
	tried := 0
	for i, l := range Order(addr) {
		tried++
		conn, err := dialOnce(ctx, d, network, addr, Step(c, l))
		if err == nil {
			if i > 0 {
				Remember(addr, l)
			}
			return conn, nil
		}
		if first == nil {
			first = err
		}
		last = err
		if !refused(err) || ctx.Err() != nil {
			break
		}
	}
	switch {
	case tried > 1 && !refused(last):
		return nil, last // a later step reached it and found the real reason (a pin it refused)
	case tried > 1:
		return nil, &LadderError{First: first, Last: last}
	}
	return nil, first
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
