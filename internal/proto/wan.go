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
	// tight: the shorter idle time while the link is watched tightly
	// (Conn.Tighten; 0: not). heard: when a read last brought bytes
	// (UnixNano), whatever the mode.
	tight  int64
	heard  int64
	await  int64                   // the shorter idle time of a wait for the other end alone (Conn.Await; 0: none)
	brisk  int64                   // pings every TightPingEvery (Conn.Brisk)
	way    atomic.Pointer[lineWay] // how the writes share the line (giveway.go); nil: as TCP has it
	shared bool                    // ShareLine was called
}

// limit: the idle time of a call now (0: none).
func (d *deadlineConn) limit() time.Duration {
	t := atomic.LoadInt64(&d.idle)
	if t > 0 {
		for _, s := range []int64{atomic.LoadInt64(&d.tight), atomic.LoadInt64(&d.await)} {
			if s > 0 && s < t {
				t = s
			}
		}
	}
	return time.Duration(t)
}

func (d *deadlineConn) Read(p []byte) (int, error) {
	if t := d.limit(); t > 0 {
		d.Conn.SetReadDeadline(time.Now().Add(t))
	}
	n, err := d.Conn.Read(p)
	if n > 0 {
		atomic.StoreInt64(&d.heard, time.Now().UnixNano())
	}
	return n, err
}

func (d *deadlineConn) Write(p []byte) (int, error) {
	if w := d.way.Load(); w != nil {
		return w.write(d.put, p)
	}
	return d.put(p)
}

func (d *deadlineConn) put(p []byte) (int, error) {
	if t := d.limit(); t > 0 {
		d.Conn.SetWriteDeadline(time.Now().Add(t))
	}
	return d.Conn.Write(p)
}

// Watching a link tightly (the lab, release 141: a final copy whose
// connection was blackholed while the source's writes were paused noticed it
// only at the 60 s idle time, and its 30 s window to reconnect came on top:
// the writes stayed paused for 1 min 44 s). While a side's work holds
// something up for as long as the link lives (a source whose writes are
// paused), Tighten makes a dead link known sooner:
//   - pings every TightPingEvery instead of every `every`;
//   - a read or write that makes no progress for the tight idle time fails
//     (the other end pings every 15 s: the tight idle time must stay above
//     that, TightIdle);
//   - on Linux, the kernel gives up on data not acknowledged for
//     TightUserTimeout (TCP_USER_TIMEOUT), and probes an idle link every
//     TightPingEvery: a direct link that is cut is noticed within about
//     TightPingEvery + TightUserTimeout. Through a relay the first hop's
//     kernel may be fine while the far side is gone; the idle time covers
//     that.
//
// Loosen puts the ordinary limits back (and gives a call that waits now the
// ordinary time again).
var (
	TightPingEvery   = 5 * time.Second
	TightIdle        = 20 * time.Second
	TightUserTimeout = 10 * time.Second
)

// Tighten watches the link tightly from now on (see above).
func (c *Conn) Tighten() {
	if c.dl == nil {
		return
	}
	atomic.StoreInt64(&c.dl.tight, int64(TightIdle))
	tcpWatch(c.dl.Conn, TightPingEvery, TightUserTimeout)
}

// Loosen ends Tighten.
func (c *Conn) Loosen() {
	if c.dl == nil || atomic.SwapInt64(&c.dl.tight, 0) == 0 {
		return
	}
	tcpWatch(c.dl.Conn, keepAlive, 0)
	if t := time.Duration(atomic.LoadInt64(&c.dl.idle)); t > 0 {
		now := time.Now()
		c.dl.Conn.SetReadDeadline(now.Add(t))
		c.dl.Conn.SetWriteDeadline(now.Add(t))
	}
}

// Await: from now on this side only waits for a word of the other one, which works for minutes
// and pings meanwhile (Brisk). Silence for d is a dead connection. (Not Tighten: that one ends
// when the writes of the source go on, and that is where such a wait begins. The lab, 2026-12-27:
// a connection that went silent at that moment was noticed after the full minute. The answer had
// been there for 35 seconds.)
func (c *Conn) Await(d time.Duration) {
	if c.dl == nil {
		return
	}
	atomic.StoreInt64(&c.dl.await, int64(d))
	if t := c.dl.limit(); t > 0 {
		c.dl.Conn.SetReadDeadline(time.Now().Add(t)) // also for the read that waits now
	}
}

// Brisk: this side works for minutes while the other one waits, and says every TightPingEvery
// that it is there.
func (c *Conn) Brisk() {
	if c.dl != nil {
		atomic.StoreInt64(&c.dl.brisk, 1)
	}
}

// Heard: when a read on this connection last brought bytes (zero: never).
func (c *Conn) Heard() time.Time {
	if c.dl == nil {
		return time.Time{}
	}
	if n := atomic.LoadInt64(&c.dl.heard); n > 0 {
		return time.Unix(0, n)
	}
	return time.Time{}
}

// tcpConnOf finds the TCP connection under c (TLS, buffered); nil if none.
func tcpConnOf(c net.Conn) *net.TCPConn {
	for i := 0; i < 8 && c != nil; i++ {
		switch v := c.(type) {
		case *net.TCPConn:
			return v
		case *tls.Conn:
			c = v.NetConn()
		case *bufConn:
			c = v.Conn
		case *deadlineConn:
			c = v.Conn
		case interface{ NetConn() net.Conn }:
			c = v.NetConn()
		default:
			return nil
		}
	}
	return nil
}

// tcpWatch sets the TCP keep-alive period and, where the system has it,
// the user timeout (0: the system's own) of the connection under c.
func tcpWatch(c net.Conn, keep, user time.Duration) {
	tc := tcpConnOf(c)
	if tc == nil {
		return
	}
	tc.SetKeepAlive(true)
	tc.SetKeepAlivePeriod(keep)
	setUserTimeout(tc, user)
}

// StartKeepalive sends a ping frame every `every` (TightPingEvery while
// Tighten holds) and makes the connection fail after `idle` without
// progress in either direction of a call. It stops by itself when a write
// fails (the connection was closed).
func (c *Conn) StartKeepalive(every, idle time.Duration) {
	if c.dl == nil || every <= 0 || idle <= 0 {
		return
	}
	atomic.StoreInt64(&c.dl.idle, int64(idle))
	tick, tight := every, TightPingEvery
	if tight > 0 && tight < tick {
		tick = tight
	}
	c.kaOnce.Do(func() {
		go func() {
			t := time.NewTicker(tick)
			defer t.Stop()
			last := time.Now()
			for now := range t.C {
				gap := every
				if tight > 0 && (atomic.LoadInt64(&c.dl.tight) > 0 || atomic.LoadInt64(&c.dl.brisk) > 0) {
					gap = tight
				}
				if now.Sub(last) < gap-tick/2 {
					continue
				}
				last = now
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
