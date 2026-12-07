package proto

// Pieces for nodes at other sites: join codes, keep-alive frames and dialing
// the manager's public listener (optionally through an HTTP proxy).

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------------------
// Join codes: one-time enrolment credentials made by an admin. 128 random
// bits, written as hj1-xxxxx-xxxxx-xxxxx-xxxxx-xxxxxx (base32, no 0/1/8/9).

const joinPrefix = "hj1"

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewJoinCode returns a fresh join code in its display form.
func NewJoinCode() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	s := strings.ToLower(b32.EncodeToString(b)) // 26 characters
	var parts []string
	for len(s) > 6 {
		parts = append(parts, s[:5])
		s = s[5:]
	}
	parts = append(parts, s)
	return joinPrefix + "-" + strings.Join(parts, "-")
}

// NormJoinCode returns the canonical form of a join code typed by a person
// (case, spaces and dashes do not matter), or "" if s is not a join code.
func NormJoinCode(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.NewReplacer("-", "", " ", "", "\t", "").Replace(s)
	if !strings.HasPrefix(s, joinPrefix) || len(s) != len(joinPrefix)+26 {
		return ""
	}
	if _, err := b32.DecodeString(strings.ToUpper(s[len(joinPrefix):])); err != nil {
		return ""
	}
	return s
}

// IsJoinCode reports whether s looks like a join code (not whether it is valid).
func IsJoinCode(s string) bool { return NormJoinCode(s) != "" }

// HashJoinCode is what the manager stores instead of the code.
func HashJoinCode(s string) string {
	n := NormJoinCode(s)
	if n == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("hcimig-join-v1|" + n))
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// Keep-alive: once both ends of a session agreed (transfer hello), each sends
// an empty FramePing every few seconds and a read or write that makes no
// progress for the idle time fails, so a silently dead link (NAT dropped the
// mapping, cable pulled at the far site) is noticed within about a minute.

// FramePing carries nothing; ReadFrame skips it.
const FramePing = 'P'

// deadlineConn sets a fresh deadline before every read and write while idle > 0.
type deadlineConn struct {
	net.Conn
	idle int64 // time.Duration, atomic
}

func (d *deadlineConn) Read(p []byte) (int, error) {
	if t := atomic.LoadInt64(&d.idle); t > 0 {
		d.Conn.SetReadDeadline(time.Now().Add(time.Duration(t)))
	}
	return d.Conn.Read(p)
}

func (d *deadlineConn) Write(p []byte) (int, error) {
	if t := atomic.LoadInt64(&d.idle); t > 0 {
		d.Conn.SetWriteDeadline(time.Now().Add(time.Duration(t)))
	}
	return d.Conn.Write(p)
}

// StartKeepalive sends a ping frame every `every` and makes the connection
// fail after `idle` without progress in either direction of a call. It stops
// by itself when a write fails (the connection was closed).
func (c *Conn) StartKeepalive(every, idle time.Duration) {
	if c.dl == nil || every <= 0 || idle <= 0 {
		return
	}
	atomic.StoreInt64(&c.dl.idle, int64(idle))
	c.kaOnce.Do(func() {
		go func() {
			t := time.NewTicker(every)
			defer t.Stop()
			for range t.C {
				c.wmu.Lock()
				err := c.writeFrame(FramePing)
				if err == nil {
					err = c.bw.Flush()
				}
				c.wmu.Unlock()
				if err != nil {
					return
				}
			}
		}()
	})
}

// ---------------------------------------------------------------------------
// Dialing through the manager's public listener and through proxies.

// RelayUpgrade is the protocol name of the relay on the public listener.
const RelayUpgrade = "hcimig-relay/1"

// IsUpgradeAddr reports whether a relay address is an https:// URL on the
// manager's public listener (as opposed to a raw host:port).
func IsUpgradeAddr(addr string) bool { return strings.HasPrefix(strings.ToLower(addr), "https://") }

// SplitPin separates "...#sha256=<fp>" into the URL and the pinned fingerprint.
func SplitPin(u string) (string, string) {
	if i := strings.Index(u, "#sha256="); i >= 0 {
		return u[:i], strings.ToLower(u[i+8:])
	}
	return u, ""
}

// keepAlive is the TCP keep-alive period of every long connection.
const keepAlive = 15 * time.Second

// bufConn is a connection whose first bytes were already read into r.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufConn) Read(p []byte) (int, error) {
	if b.r != nil && b.r.Buffered() > 0 {
		return b.r.Read(p)
	}
	return b.Conn.Read(p)
}

// WithBuffered returns c reading first what br already holds.
func WithBuffered(c net.Conn, br *bufio.Reader) net.Conn {
	if br == nil || br.Buffered() == 0 {
		return c
	}
	return &bufConn{Conn: c, r: br}
}

// ProxyLabel describes a proxy without its password, for messages.
func ProxyLabel(p *url.URL) string {
	if p == nil {
		return ""
	}
	return p.Scheme + "://" + p.Host
}

// DialProxy opens a TCP tunnel to addr through an HTTP proxy (CONNECT), with
// basic authentication when the proxy URL carries a user. Error messages
// never contain the proxy password.
func DialProxy(proxy *url.URL, addr string, timeout time.Duration) (net.Conn, error) {
	if proxy.Scheme != "http" && proxy.Scheme != "" {
		return nil, fmt.Errorf("proxy %s: only http:// proxies are supported", ProxyLabel(proxy))
	}
	ph := proxy.Host
	if _, _, err := net.SplitHostPort(ph); err != nil {
		ph = net.JoinHostPort(ph, "80")
	}
	d := &net.Dialer{Timeout: timeout, KeepAlive: keepAlive}
	c, err := d.Dial("tcp", ph)
	if err != nil {
		return nil, fmt.Errorf("proxy %s: %v", ProxyLabel(proxy), err)
	}
	c.SetDeadline(time.Now().Add(timeout))
	req := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n"
	if proxy.User != nil {
		pw, _ := proxy.User.Password()
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(proxy.User.Username()+":"+pw)) + "\r\n"
	}
	req += "\r\n"
	if _, err := io.WriteString(c, req); err != nil {
		c.Close()
		return nil, fmt.Errorf("proxy %s: %v", ProxyLabel(proxy), err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("proxy %s: %v", ProxyLabel(proxy), err)
	}
	if resp.StatusCode != 200 {
		c.Close()
		return nil, fmt.Errorf("proxy %s refused the tunnel to %s: %s", ProxyLabel(proxy), addr, resp.Status)
	}
	c.SetDeadline(time.Time{})
	return WithBuffered(c, br), nil
}

// Dialer opens data connections for a node: plain host:port targets with TLS
// (destination VM, the manager's relay port on the LAN), or the manager's
// public listener (https://host:port/api/node/relay#sha256=...) with an HTTP
// upgrade, through a proxy when Proxy says so.
type Dialer struct {
	// Proxy returns the proxy for an https host:port (nil: direct).
	Proxy func(hostport string) (*url.URL, error)
	// Node returns "id:secret" of this node (the upgrade is node-authenticated).
	Node func() string
}

// Dial connects to addr and returns the connection and the fingerprint of
// the certificate the far end presented.
func (d *Dialer) Dial(addr string, timeout time.Duration) (net.Conn, string, error) {
	if !IsUpgradeAddr(addr) {
		c, fp, err := DialTLS(addr, timeout)
		if err != nil {
			return nil, "", err
		}
		return c, fp, nil
	}
	return d.upgrade(addr, timeout)
}

func (d *Dialer) upgrade(addr string, timeout time.Duration) (net.Conn, string, error) {
	raw, pin := SplitPin(addr)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, "", fmt.Errorf("bad relay address %q", raw)
	}
	if pin == "" {
		return nil, "", errors.New("the relay address has no #sha256= fingerprint; refusing to send this node's credentials")
	}
	host := u.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(host, "443")
	}
	var proxy *url.URL
	if d.Proxy != nil {
		if proxy, err = d.Proxy(host); err != nil {
			return nil, "", err
		}
	}
	var c net.Conn
	if proxy != nil {
		c, err = DialProxy(proxy, host, timeout)
	} else {
		c, err = (&net.Dialer{Timeout: timeout, KeepAlive: keepAlive}).Dial("tcp", host)
	}
	if err != nil {
		return nil, "", err
	}
	cfg := PinnedTLS(pin)
	cfg.ServerName = u.Hostname()
	tc := tls.Client(c, cfg)
	tc.SetDeadline(time.Now().Add(timeout))
	if err := tc.Handshake(); err != nil {
		c.Close()
		return nil, "", fmt.Errorf("TLS with %s: %v", host, err)
	}
	st := tc.ConnectionState()
	sum := sha256.Sum256(st.PeerCertificates[0].Raw)
	fp := hex.EncodeToString(sum[:])
	path := u.EscapedPath()
	if path == "" {
		path = "/api/node/relay"
	}
	node := ""
	if d.Node != nil {
		node = d.Node()
	}
	req := "GET " + path + " HTTP/1.1\r\nHost: " + u.Host + "\r\nConnection: Upgrade\r\nUpgrade: " + RelayUpgrade + "\r\nX-Hcimig-Node: " + node + "\r\n\r\n"
	if _, err := io.WriteString(tc, req); err != nil {
		tc.Close()
		return nil, "", err
	}
	br := bufio.NewReader(tc)
	resp, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		tc.Close()
		return nil, "", fmt.Errorf("relay upgrade at %s: %v", host, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		tc.Close()
		return nil, "", fmt.Errorf("the manager refused the relay at %s: %s %s", host, resp.Status, strings.TrimSpace(string(b)))
	}
	tc.SetDeadline(time.Time{})
	return WithBuffered(tc, br), fp, nil
}
