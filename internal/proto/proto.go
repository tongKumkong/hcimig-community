// Package proto is the wire protocol shared by the sender (agent), the
// receiver (destination boot image) and the manager relay.
//
// Transport: TCP + TLS 1.2+. The TLS certificate is self-signed and is NOT
// trusted by itself; both ends prove knowledge of the per-job token with an
// HMAC that also covers the certificate fingerprint, so a man in the middle
// presenting another certificate fails the handshake.
//
// After the handshake the stream is a sequence of frames:
//
//	[1 byte type][4 byte big-endian length][payload]
//
// 'J' = JSON control message, 'D' = one data block, 'H' = block hashes.
//
// Only the Go standard library is used, and the code is kept compatible with
// Go 1.20 so the agent can also be built for old Windows and Linux releases.
package proto

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	// Version of the wire protocol. Both ends must match.
	Version = 1

	FrameJSON   = 'J'
	FrameData   = 'D'
	FrameHashes = 'H'

	// HashSize is the number of bytes of SHA-256 kept per block.
	HashSize = 16

	// MaxFrame bounds a single frame so a corrupt length cannot exhaust memory.
	MaxFrame = 80 << 20

	// MaxHandshakeFrame bounds a frame read before the other end proved the
	// job token: the handshake messages are a few hundred bytes, so a peer
	// without the token cannot make either end set aside more than this.
	MaxHandshakeFrame = 4 << 10

	// Data frame flags.
	FlagRaw     = 0
	FlagDeflate = 1
	FlagZero    = 2
	// FlagOutside is added to one of them for a block that the source's
	// record of writes did not name; only to a receiver that takes it.
	FlagOutside = 0x80

	dataHeaderSize = 2 + 1 + 1 + 8 + 4 + HashSize

	RoleSender   = "sender"
	RoleReceiver = "receiver"
)

// Hash is a truncated SHA-256 of one block.
type Hash [HashSize]byte

// HashBlock returns the block hash used for change detection.
func HashBlock(p []byte) Hash {
	s := sha256.Sum256(p)
	var h Hash
	copy(h[:], s[:HashSize])
	return h
}

// DataHeader precedes the payload of a data frame.
type DataHeader struct {
	Disk   uint16
	Flags  uint8
	Offset uint64
	RawLen uint32
	Hash   Hash
}

// Conn frames messages on top of a net.Conn. Writes are serialized, so
// several goroutines may send frames; only one goroutine may read.
// Security says how the connection is protected, for people: "TLS 1.3", or
// "" for a connection that is not TLS (tests).
func (c *Conn) Security() string {
	tc, ok := c.c.(*tls.Conn)
	if !ok {
		if d, isDL := c.c.(*deadlineConn); isDL {
			tc, ok = d.Conn.(*tls.Conn)
		}
	}
	if !ok {
		return ""
	}
	switch tc.ConnectionState().Version {
	case tls.VersionTLS13:
		return "TLS 1.3"
	case tls.VersionTLS12:
		return "TLS 1.2"
	}
	return "TLS"
}

type Conn struct {
	c      net.Conn
	dl     *deadlineConn
	br     *bufio.Reader
	bw     *bufio.Writer
	wmu    sync.Mutex
	hdr    [5]byte
	kaOnce sync.Once
}

// NewConn wraps an established (and normally authenticated) connection.
func NewConn(c net.Conn) *Conn {
	dl := &deadlineConn{Conn: c}
	return &Conn{c: dl, dl: dl, br: bufio.NewReaderSize(dl, 256<<10), bw: bufio.NewWriterSize(dl, 256<<10)}
}

func (c *Conn) Close() error {
	if c.dl != nil {
		if w := c.dl.way.Load(); w != nil {
			w.remember()
		}
	}
	return c.c.Close()
}

// DrainPeer reads and throws away what the peer still sends, until the peer
// closes its side or wait has passed. The side that says the last word of a
// session calls it before it closes: closing a connection that still holds
// unread input (a keepalive ping that arrived while this side was busy)
// resets it, and a reset can take the last word away from the peer before
// it was read. Seen on the lab on 2026-12-03: the new VM adapted the guest
// for 14 s, answered "done" and closed; the Windows sender got "forcibly
// closed by the remote host" instead of the answer.
func (c *Conn) DrainPeer(wait time.Duration) {
	deadline := time.Now().Add(wait)
	raw := c.c
	if c.dl != nil {
		raw = c.dl.Conn // one deadline for the whole wait, not one per read
	}
	c.br.Discard(c.br.Buffered())
	buf := make([]byte, 4096)
	for {
		raw.SetReadDeadline(deadline)
		if _, err := raw.Read(buf); err != nil {
			return
		}
	}
}
func (c *Conn) RemoteAddr() net.Addr { return c.c.RemoteAddr() }
func (c *Conn) Raw() net.Conn        { return c.c }

// Buffered returns the reader, for a relay that must forward bytes already
// read past the handshake.
func (c *Conn) Buffered() *bufio.Reader { return c.br }

func (c *Conn) writeFrame(typ byte, parts ...[]byte) error {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	if n > MaxFrame {
		return fmt.Errorf("frame too large: %d", n)
	}
	var h [5]byte
	h[0] = typ
	binary.BigEndian.PutUint32(h[1:], uint32(n))
	if _, err := c.bw.Write(h[:]); err != nil {
		return err
	}
	for _, p := range parts {
		if _, err := c.bw.Write(p); err != nil {
			return err
		}
	}
	return nil
}

// WriteJSON sends a control message and flushes.
func (c *Conn) WriteJSON(v interface{}) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.writeFrame(FrameJSON, b); err != nil {
		return err
	}
	return c.bw.Flush()
}

// WriteFrame sends a frame as it was read (ReadFrame), and flushes: for a relay
// that looks at a message before it hands it on.
func (c *Conn) WriteFrame(typ byte, p []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.writeFrame(typ, p); err != nil {
		return err
	}
	return c.bw.Flush()
}

// WriteData sends one data block. It does not flush; call Flush when a batch
// is complete.
func (c *Conn) WriteData(h *DataHeader, payload []byte) error {
	var b [dataHeaderSize]byte
	binary.BigEndian.PutUint16(b[0:], h.Disk)
	b[2] = h.Flags
	binary.BigEndian.PutUint64(b[4:], h.Offset)
	binary.BigEndian.PutUint32(b[12:], h.RawLen)
	copy(b[16:], h.Hash[:])
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.writeFrame(FrameData, b[:], payload)
}

// WriteHashes sends the hashes of consecutive blocks starting at startBlock.
func (c *Conn) WriteHashes(disk uint16, startBlock uint64, hashes []byte) error {
	var b [12]byte
	binary.BigEndian.PutUint16(b[0:], disk)
	binary.BigEndian.PutUint64(b[4:], startBlock)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.writeFrame(FrameHashes, b[:], hashes); err != nil {
		return err
	}
	return c.bw.Flush()
}

// Flush pushes buffered frames to the network.
func (c *Conn) Flush() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.bw.Flush()
}

// ReadFrame reads the next frame. get is called with the payload length and
// must return a buffer of at least that size (it lets the caller pool
// buffers); nil means allocate.
func (c *Conn) ReadFrame(get func(n int) []byte) (typ byte, payload []byte, err error) {
	return c.readFrameMax(get, MaxFrame)
}

// readFrameMax is ReadFrame with its own bound on the payload length. The
// length is checked before anything is allocated for it.
func (c *Conn) readFrameMax(get func(n int) []byte, max int) (typ byte, payload []byte, err error) {
	var n int
	for {
		if _, err = io.ReadFull(c.br, c.hdr[:]); err != nil {
			return 0, nil, err
		}
		typ = c.hdr[0]
		n = int(binary.BigEndian.Uint32(c.hdr[1:]))
		if typ != FramePing || n != 0 {
			break
		}
	}
	if n > max {
		return 0, nil, fmt.Errorf("frame too large: %d", n)
	}
	if get != nil {
		payload = get(n)[:n]
	} else {
		payload = make([]byte, n)
	}
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return 0, nil, err
	}
	return typ, payload, nil
}

// ReadJSON reads a frame that must be a JSON control message.
func (c *Conn) ReadJSON(v interface{}) error {
	return c.readJSONMax(v, MaxFrame)
}

// readHandshake reads a handshake message: a JSON frame of at most
// MaxHandshakeFrame bytes.
func (c *Conn) readHandshake(v interface{}) error {
	return c.readJSONMax(v, MaxHandshakeFrame)
}

func (c *Conn) readJSONMax(v interface{}, max int) error {
	typ, p, err := c.readFrameMax(nil, max)
	if err != nil {
		return err
	}
	if typ != FrameJSON {
		return fmt.Errorf("expected control message, got frame type %q", typ)
	}
	return json.Unmarshal(p, v)
}

// ParseData splits a data frame payload into header and block payload.
func ParseData(p []byte) (DataHeader, []byte, error) {
	var h DataHeader
	if len(p) < dataHeaderSize {
		return h, nil, errors.New("short data frame")
	}
	h.Disk = binary.BigEndian.Uint16(p[0:])
	h.Flags = p[2]
	h.Offset = binary.BigEndian.Uint64(p[4:])
	h.RawLen = binary.BigEndian.Uint32(p[12:])
	copy(h.Hash[:], p[16:16+HashSize])
	return h, p[dataHeaderSize:], nil
}

// ParseHashes splits a hashes frame payload.
func ParseHashes(p []byte) (disk uint16, startBlock uint64, hashes []byte, err error) {
	if len(p) < 12 || (len(p)-12)%HashSize != 0 {
		return 0, 0, nil, errors.New("bad hashes frame")
	}
	return binary.BigEndian.Uint16(p[0:]), binary.BigEndian.Uint64(p[4:]), p[12:], nil
}

// ---------------------------------------------------------------------------
// TLS + token handshake

// SelfSigned returns a fresh in-memory certificate and its fingerprint.
func SelfSigned() (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "hcimig"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"hcimig"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	sum := sha256.Sum256(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, hex.EncodeToString(sum[:]), nil
}

// ServerTLS returns a server config for cert.
func ServerTLS(cert tls.Certificate) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
}

// DialTLS connects and returns the connection plus the fingerprint of the
// certificate the peer presented. The certificate is verified afterwards by
// the token handshake (ClientHandshake), not by a CA.
func DialTLS(addr string, timeout time.Duration) (*tls.Conn, string, error) {
	d := &net.Dialer{Timeout: timeout, KeepAlive: keepAlive}
	c, err := tls.DialWithDialer(d, "tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	if err != nil {
		return nil, "", err
	}
	st := c.ConnectionState()
	if len(st.PeerCertificates) == 0 {
		c.Close()
		return nil, "", errors.New("peer sent no certificate")
	}
	sum := sha256.Sum256(st.PeerCertificates[0].Raw)
	return c, hex.EncodeToString(sum[:]), nil
}

type authHello struct {
	V     int    `json:"v"`
	Role  string `json:"role"`
	Job   string `json:"job"`
	Nonce string `json:"nonce"`
}

type authReply struct {
	Nonce string `json:"nonce,omitempty"`
	MAC   string `json:"mac,omitempty"`
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
}

func authMAC(token, side, cnonce, snonce, fp, job, role string) string {
	m := hmac.New(sha256.New, []byte(token))
	fmt.Fprintf(m, "hcimig-auth-v1|%s|%s|%s|%s|%s|%s", side, cnonce, snonce, fp, job, role)
	return hex.EncodeToString(m.Sum(nil))
}

func nonce() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// NewToken returns a random token suitable for a job or an enrollment secret.
func NewToken() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// ClientHandshake authenticates both ends with the job token. fp is the
// fingerprint of the certificate the server presented (from DialTLS).
func ClientHandshake(c *Conn, role, job, token, fp string) error {
	cn := nonce()
	c.c.SetDeadline(time.Now().Add(HandshakeTimeout))
	defer c.c.SetDeadline(time.Time{})
	if err := c.WriteJSON(authHello{V: Version, Role: role, Job: job, Nonce: cn}); err != nil {
		return err
	}
	var r authReply
	if err := c.readHandshake(&r); err != nil {
		return fmt.Errorf("handshake: %v", err)
	}
	if r.Error != "" {
		return fmt.Errorf("handshake refused: %s", r.Error)
	}
	want := authMAC(token, "server", cn, r.Nonce, fp, job, role)
	if !hmac.Equal([]byte(want), []byte(r.MAC)) {
		return errors.New("handshake: the other end does not know the token (wrong token, wrong job, or the connection is being intercepted)")
	}
	if err := c.WriteJSON(authReply{MAC: authMAC(token, "client", cn, r.Nonce, fp, job, role)}); err != nil {
		return err
	}
	var ok authReply
	if err := c.readHandshake(&ok); err != nil {
		return fmt.Errorf("handshake: %v", err)
	}
	if !ok.OK {
		return fmt.Errorf("handshake refused: %s", ok.Error)
	}
	return nil
}

// ServerHandshake authenticates a client. lookup returns the token for the
// job and role the client announced. fp is the server's own certificate
// fingerprint. It returns the role and job of the authenticated client.
func ServerHandshake(c *Conn, fp string, lookup func(role, job string) (string, bool)) (role, job string, err error) {
	return ServerHandshakeWithin(c, fp, lookup, HandshakeTimeout)
}

// HandshakeTimeout bounds the token handshake of a data connection.
var HandshakeTimeout = 30 * time.Second

// ServerHandshakeWithin is ServerHandshake with its own time limit (the
// manager gives connections from the internet only a few seconds).
func ServerHandshakeWithin(c *Conn, fp string, lookup func(role, job string) (string, bool), d time.Duration) (role, job string, err error) {
	c.c.SetDeadline(time.Now().Add(d))
	defer c.c.SetDeadline(time.Time{})
	var h authHello
	if err = c.readHandshake(&h); err != nil {
		return "", "", err
	}
	if h.V != Version {
		c.WriteJSON(authReply{Error: fmt.Sprintf("protocol version %d not supported (this end speaks %d)", h.V, Version)})
		return "", "", fmt.Errorf("protocol version mismatch: %d", h.V)
	}
	token, ok := lookup(h.Role, h.Job)
	if !ok || token == "" {
		c.WriteJSON(authReply{Error: "unknown job"})
		return "", "", fmt.Errorf("unknown job %q (role %s)", h.Job, h.Role)
	}
	sn := nonce()
	if err = c.WriteJSON(authReply{Nonce: sn, MAC: authMAC(token, "server", h.Nonce, sn, fp, h.Job, h.Role)}); err != nil {
		return "", "", err
	}
	var r authReply
	if err = c.readHandshake(&r); err != nil {
		return "", "", err
	}
	want := authMAC(token, "client", h.Nonce, sn, fp, h.Job, h.Role)
	if !hmac.Equal([]byte(want), []byte(r.MAC)) {
		c.WriteJSON(authReply{Error: "bad token"})
		return "", "", errors.New("client failed token check")
	}
	if err = c.WriteJSON(authReply{OK: true}); err != nil {
		return "", "", err
	}
	return h.Role, h.Job, nil
}

// CertFiles are the two files LoadOrCreateCert keeps in dir.
func CertFiles(dir string) (crt, key string) {
	return filepath.Join(dir, "manager.crt"), filepath.Join(dir, "manager.key")
}

// LoadOrCreateCert returns a certificate stored in dir, creating it on first
// use, so the fingerprint that nodes pin stays the same across restarts.
func LoadOrCreateCert(dir string) (tls.Certificate, string, error) {
	cf, kf := CertFiles(dir)
	if c, err := tls.LoadX509KeyPair(cf, kf); err == nil {
		sum := sha256.Sum256(c.Certificate[0])
		return c, hex.EncodeToString(sum[:]), nil
	}
	cert, fp, err := SelfSigned()
	if err != nil {
		return cert, "", err
	}
	kb, err := x509.MarshalECPrivateKey(cert.PrivateKey.(*ecdsa.PrivateKey))
	if err != nil {
		return cert, "", err
	}
	if err := os.WriteFile(cf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o644); err != nil {
		return cert, "", err
	}
	if err := os.WriteFile(kf, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return cert, "", err
	}
	return cert, fp, nil
}

// PinnedTLS returns a client config that accepts exactly the certificate
// with the given SHA-256 fingerprint. With an empty pin any certificate is
// accepted (first contact on a trusted network only).
func PinnedTLS(pin string) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if pin == "" {
				return nil
			}
			if len(raw) == 0 {
				return errors.New("no certificate")
			}
			sum := sha256.Sum256(raw[0])
			if hex.EncodeToString(sum[:]) != pin {
				return errors.New("the manager certificate does not match the pinned fingerprint")
			}
			return nil
		},
	}
}
