package nbd

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// fakeServer is an NBD server over one byte slice. It can behave like a
// Sangfor disk port (token, skip zero, structured replies) or like a plain
// server that knows none of that.
type fakeServer struct {
	data       []byte
	token      string // "" = the token option is unknown to this server
	structured bool
	skipZero   bool // the option is known
	noGo       bool // GO unknown: the client must fall back
	tls        *tls.Config
	failAt     int64 // a read touching this offset answers EIO (0 = never)
	zeroChunk  bool  // answer empty areas with Sangfor's chunk type, not a hole

	ln    net.Listener
	reads int64
	holes int64
}

func (f *fakeServer) start(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.ln = ln
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return ln.Addr().String()
}

func (f *fakeServer) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	hello := append([]byte("NBDMAGICIHAVEOPT"), 0, 3)
	c.Write(hello)
	var b4 [4]byte
	if _, err := io.ReadFull(c, b4[:]); err != nil {
		return
	}
	reply := func(opt, typ uint32, data []byte) {
		b := make([]byte, 20+len(data))
		binary.BigEndian.PutUint64(b, magicOptReply)
		binary.BigEndian.PutUint32(b[8:], opt)
		binary.BigEndian.PutUint32(b[12:], typ)
		binary.BigEndian.PutUint32(b[16:], uint32(len(data)))
		copy(b[20:], data)
		c.Write(b)
	}
	tokenOK := f.token == ""
	structured, skip := false, false
	for {
		var h [16]byte
		if _, err := io.ReadFull(c, h[:]); err != nil {
			return
		}
		opt := binary.BigEndian.Uint32(h[8:])
		body := make([]byte, binary.BigEndian.Uint32(h[12:]))
		if _, err := io.ReadFull(c, body); err != nil {
			return
		}
		switch {
		case opt == optStartTLS && f.tls != nil:
			reply(opt, repAck, nil)
			tc := tls.Server(c, f.tls)
			if tc.Handshake() != nil {
				return
			}
			c = tc
		case opt == optToken && f.token != "":
			if string(body) != f.token {
				reply(opt, repErrTokenWrong, nil)
				return
			}
			tokenOK = true
			reply(opt, repAck, nil)
		case opt == optStructuredReply && f.structured:
			structured = true
			reply(opt, repAck, nil)
		case opt == optSkipZero && f.skipZero:
			skip = true
			reply(opt, repAck, nil)
		case opt == optGo && !f.noGo:
			if !tokenOK {
				reply(opt, repErrBit|2, []byte("no token"))
				return
			}
			info := make([]byte, 12)
			binary.BigEndian.PutUint64(info[2:], uint64(len(f.data)))
			reply(opt, repInfo, info)
			bs := make([]byte, 14)
			binary.BigEndian.PutUint16(bs, infoBlockSize)
			binary.BigEndian.PutUint32(bs[2:], 1)
			binary.BigEndian.PutUint32(bs[6:], 4096)
			binary.BigEndian.PutUint32(bs[10:], 64<<10) // small, so reads are split
			reply(opt, repInfo, bs)
			reply(opt, repAck, nil)
			f.transmit(c, structured, skip)
			return
		case opt == optExportName:
			b := make([]byte, 10)
			binary.BigEndian.PutUint64(b, uint64(len(f.data)))
			c.Write(b) // the client said NO_ZEROES
			f.transmit(c, false, false)
			return
		default:
			reply(opt, repErrUnsup, []byte("Unsupported option"))
		}
	}
}

func (f *fakeServer) transmit(c net.Conn, structured, skip bool) {
	for {
		var rq [28]byte
		if _, err := io.ReadFull(c, rq[:]); err != nil {
			return
		}
		if binary.BigEndian.Uint32(rq[:]) != magicRequest || binary.BigEndian.Uint16(rq[6:]) == cmdDisc {
			return
		}
		h := rq[8:16]
		off := int64(binary.BigEndian.Uint64(rq[16:]))
		n := int64(binary.BigEndian.Uint32(rq[24:]))
		atomic.AddInt64(&f.reads, 1)
		bad := f.failAt > 0 && off <= f.failAt && f.failAt < off+n
		if !structured {
			b := make([]byte, 16)
			binary.BigEndian.PutUint32(b, magicSimple)
			copy(b[8:], h)
			if bad {
				binary.BigEndian.PutUint32(b[4:], 5)
				c.Write(b)
				continue
			}
			c.Write(append(b, f.data[off:off+n]...))
			continue
		}
		chunk := func(flags, typ uint16, payload []byte) {
			b := make([]byte, 20+len(payload))
			binary.BigEndian.PutUint32(b, magicStructured)
			binary.BigEndian.PutUint16(b[4:], flags)
			binary.BigEndian.PutUint16(b[6:], typ)
			copy(b[8:], h)
			binary.BigEndian.PutUint32(b[16:], uint32(len(payload)))
			copy(b[20:], payload)
			c.Write(b)
		}
		if bad {
			msg := "disk read failed"
			p := make([]byte, 6+len(msg))
			binary.BigEndian.PutUint32(p, 5)
			binary.BigEndian.PutUint16(p[4:], uint16(len(msg)))
			copy(p[6:], msg)
			chunk(chunkFlagDone, chunkErrBit|1, p)
			continue
		}
		// In pieces of 4 KiB: a zero piece is a hole when the reader asked.
		const piece = 4096
		for at := off; at < off+n; at += piece {
			end := at + piece
			if end > off+n {
				end = off + n
			}
			d := f.data[at:end]
			if skip && bytes.Count(d, []byte{0}) == len(d) {
				atomic.AddInt64(&f.holes, 1)
				p := make([]byte, 12)
				binary.BigEndian.PutUint64(p, uint64(at))
				binary.BigEndian.PutUint32(p[8:], uint32(len(d)))
				typ := uint16(chunkOffsetHole)
				if f.zeroChunk {
					typ = chunkReadZero
				}
				chunk(0, typ, p)
				continue
			}
			p := make([]byte, 8+len(d))
			binary.BigEndian.PutUint64(p, uint64(at))
			copy(p[8:], d)
			chunk(0, chunkOffsetData, p)
		}
		chunk(chunkFlagDone, chunkNone, nil)
	}
}

// disk: 300 KiB with data at the start, a long empty middle and data at
// the end, of a size that is no multiple of anything.
func testDisk() []byte {
	d := make([]byte, 300<<10+123)
	for i := 0; i < 70<<10; i++ {
		d[i] = byte(i*7 + i>>8)
	}
	for i := len(d) - 50<<10; i < len(d); i++ {
		d[i] = byte(i*3 + 1)
	}
	return d
}

func readAll(t *testing.T, c *Conn) []byte {
	t.Helper()
	got := make([]byte, c.Size())
	// dirty buffer: what the server leaves out must come back as zeros
	for i := range got {
		got[i] = 0xEE
	}
	if n, err := c.ReadAt(got, 0); err != nil || int64(n) != c.Size() {
		t.Fatalf("read: %d bytes, %v", n, err)
	}
	return got
}

func TestSangforStylePort(t *testing.T) {
	for _, zeroChunk := range []bool{false, true} {
		f := &fakeServer{data: testDisk(), token: "t0ken-of-this-disk", structured: true, skipZero: true, zeroChunk: zeroChunk}
		addr := f.start(t)
		c, err := Dial(context.Background(), addr, Options{Token: "t0ken-of-this-disk", SkipZero: true})
		if err != nil {
			t.Fatal(err)
		}
		if c.Size() != int64(len(f.data)) || !c.Structured() || !c.SkipsZero() {
			t.Fatalf("size %d structured %v skip %v", c.Size(), c.Structured(), c.SkipsZero())
		}
		if got := readAll(t, c); !bytes.Equal(got, f.data) {
			t.Fatal("content differs")
		}
		if atomic.LoadInt64(&f.reads) < 4 {
			t.Errorf("a read larger than the server's limit was not split: %d requests", f.reads)
		}
		if atomic.LoadInt64(&f.holes) == 0 {
			t.Error("the empty middle was sent as data")
		}
		// the tail: a read past the end is cut and says so
		p := make([]byte, 1000)
		n, err := c.ReadAt(p, c.Size()-100)
		if n != 100 || err != io.EOF || !bytes.Equal(p[:100], f.data[len(f.data)-100:]) {
			t.Errorf("tail read: %d, %v", n, err)
		}
		if err := c.Close(); err != nil {
			t.Error(err)
		}
		if _, err := c.ReadAt(p, 0); err == nil {
			t.Error("read after Close worked")
		}
	}
}

func TestWrongToken(t *testing.T) {
	f := &fakeServer{data: testDisk(), token: "right", structured: true}
	addr := f.start(t)
	_, err := Dial(context.Background(), addr, Options{Token: "wrong"})
	if !errors.Is(err, ErrToken) {
		t.Fatalf("got %v, want ErrToken", err)
	}
	if _, err := Dial(context.Background(), addr, Options{}); err == nil {
		t.Fatal("a reader without a token was let in")
	}
}

// An ordinary NBD server: no token, no structured replies; with and
// without the GO option.
func TestPlainServer(t *testing.T) {
	for _, noGo := range []bool{false, true} {
		f := &fakeServer{data: testDisk(), noGo: noGo}
		addr := f.start(t)
		c, err := Dial(context.Background(), addr, Options{Token: "ignored-by-this-server", SkipZero: true})
		if err != nil {
			t.Fatalf("noGo=%v: %v", noGo, err)
		}
		if c.Structured() || c.SkipsZero() {
			t.Errorf("noGo=%v: structured %v skip %v", noGo, c.Structured(), c.SkipsZero())
		}
		if got := readAll(t, c); !bytes.Equal(got, f.data) {
			t.Fatalf("noGo=%v: content differs", noGo)
		}
		c.Close()
	}
}

// A read the server answers with an error fails that read and leaves the
// connection usable.
func TestReadError(t *testing.T) {
	for _, structured := range []bool{false, true} {
		f := &fakeServer{data: testDisk(), structured: structured, failAt: 100 << 10}
		addr := f.start(t)
		c, err := Dial(context.Background(), addr, Options{})
		if err != nil {
			t.Fatal(err)
		}
		p := make([]byte, 8<<10)
		_, err = c.ReadAt(p, 96<<10)
		var ne *Error
		if !errors.As(err, &ne) || ne.Errno != 5 {
			t.Fatalf("structured=%v: got %v, want an I/O error", structured, err)
		}
		if structured && ne.Text != "disk read failed" {
			t.Errorf("error text %q", ne.Text)
		}
		if _, err := c.ReadAt(p, 0); err != nil || !bytes.Equal(p, f.data[:len(p)]) {
			t.Fatalf("structured=%v: read after an error: %v", structured, err)
		}
		c.Close()
	}
}

// A server that goes away in the middle of a reply: the read fails and so
// does every later one (the stream is no longer at a reply boundary).
func TestBrokenLink(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	f := &fakeServer{data: testDisk()}
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		pr, pw := net.Pipe()
		go f.serve(pw)
		go io.Copy(pr, c)
		// let the negotiation through, then cut after a few bytes of data
		buf := make([]byte, 1<<16)
		total := 0
		for {
			n, err := pr.Read(buf)
			if err != nil {
				c.Close()
				return
			}
			total += n
			if total > 2000 {
				c.Write(buf[:n/2])
				c.Close()
				return
			}
			c.Write(buf[:n])
		}
	}()
	c, err := Dial(context.Background(), ln.Addr().String(), Options{IOTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	p := make([]byte, 32<<10)
	if _, err := c.ReadAt(p, 0); err == nil {
		t.Fatal("a cut reply read as complete")
	}
	if _, err := c.ReadAt(p, 0); err == nil {
		t.Fatal("the connection was used again after a cut reply")
	}
}

func TestTLS(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "disk port"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	f := &fakeServer{data: testDisk(), token: "tk", structured: true, skipZero: true,
		tls: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	addr := f.start(t)
	c, err := Dial(context.Background(), addr, Options{Token: "tk", SkipZero: true, TLS: &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, c); !bytes.Equal(got, f.data) {
		t.Fatal("content differs")
	}
	c.Close()
	// a server certificate the reader was not told to trust
	if _, err := Dial(context.Background(), addr, Options{Token: "tk", TLS: &tls.Config{RootCAs: x509.NewCertPool(), ServerName: "127.0.0.1"}}); err == nil {
		t.Fatal("an untrusted certificate was accepted")
	}
	// a server without encryption when it was asked for
	plain := &fakeServer{data: testDisk()}
	if _, err := Dial(context.Background(), plain.start(t), Options{TLS: &tls.Config{RootCAs: pool}}); err == nil {
		t.Fatal("the reader went on in the clear")
	}
}
