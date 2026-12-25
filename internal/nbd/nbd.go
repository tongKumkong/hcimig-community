// Package nbd is a small read-only client for the Network Block Device
// protocol (fixed newstyle negotiation, simple and structured replies).
//
// It also speaks three options that Sangfor's platforms add to the
// protocol for reading a VM disk from a snapshot (their numbers and
// payloads are in the libnbd source that Sangfor publishes with its backup
// kit under the LGPL; nothing of that code is here):
//
//   - a token, sent before any other option: the port answers only to the
//     reader that the platform gave the token to;
//   - "skip zero": areas that hold nothing are answered as a hole, not as
//     megabytes of zeros;
//   - a reply chunk that says "these bytes are zeros".
//
// A server that knows none of them (an ordinary NBD server) works too.
//
// Reads of several goroutines are on their way at the same time over the one
// connection, as the protocol allows: a server answers them in any order.
// Until 2026-12-24 each one waited for the answer to the one before, so a disk
// gave one block for every trip over the network, whatever the storage could
// do.
package nbd

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const (
	magicInit       = "NBDMAGIC"
	magicOpt        = "IHAVEOPT"
	magicOptReply   = 0x3e889045565a9
	magicRequest    = 0x25609513
	magicSimple     = 0x67446698
	magicStructured = 0x668e33ef

	flagFixedNewstyle = 1 << 0
	flagNoZeroes      = 1 << 1

	optExportName      = 1
	optStartTLS        = 5
	optGo              = 7
	optStructuredReply = 8
	// Sangfor's additions count down from the top of the option space.
	optToken    = 0xFFFFFFFF
	optSkipZero = 0xFFFFFFFD

	repAck           = 1
	repInfo          = 3
	repErrBit        = 1 << 31
	repErrUnsup      = repErrBit | 1
	repErrTokenWrong = 0xFFFFFFFF

	infoExport    = 0
	infoBlockSize = 3

	cmdRead = 0
	cmdDisc = 2

	chunkNone       = 0
	chunkOffsetData = 1
	chunkOffsetHole = 2
	chunkReadZero   = 0x7FFF // Sangfor: offset, length; the bytes are zeros
	chunkErrBit     = 1 << 15
	chunkFlagDone   = 1 << 0

	// maxOptReply bounds what a server may send in answer to an option.
	maxOptReply = 64 << 10
	// defaultMaxRead is one request when the server names no limit.
	defaultMaxRead = 4 << 20
	// capMaxRead keeps one request (and one retry after a broken link)
	// small whatever the server allows.
	capMaxRead = 8 << 20
)

// ErrToken: the server refused the token (it is wrong, or the platform has
// taken the disk away from this reader).
var ErrToken = errors.New("nbd: the server refused the read token")

// Error is an error number the server answered a read with.
type Error struct {
	Errno uint32
	Text  string
}

func (e *Error) Error() string {
	name := map[uint32]string{1: "not permitted", 5: "input/output error", 12: "out of memory", 22: "invalid request", 28: "no space", 75: "value too large", 95: "not supported", 108: "the server is shutting down"}[e.Errno]
	if name == "" {
		name = fmt.Sprintf("error %d", e.Errno)
	}
	if e.Text != "" {
		return "nbd: " + name + ": " + e.Text
	}
	return "nbd: " + name
}

// Options controls Dial.
type Options struct {
	// Export is the export name ("" is the default export).
	Export string
	// Token is sent first when not empty (Sangfor platforms).
	Token string
	// TLS upgrades the connection before anything else is said. The
	// server must then offer it; a server that does not is an error.
	TLS *tls.Config
	// SkipZero asks for holes instead of zeros. A server that does not
	// know the option is not an error.
	SkipZero bool
	// DialTimeout bounds connecting and the negotiation (default 30 s).
	// IOTimeout: when nothing came for this long while reads wait for their
	// answer, the connection is given up (default 2 minutes).
	DialTimeout time.Duration
	IOTimeout   time.Duration
	// Dial replaces net.Dialer.DialContext (tests, tunnels).
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Conn is one opened export. ReadAt may be called from several goroutines:
// their requests are open at the same time.
type Conn struct {
	c          net.Conn
	size       int64
	maxRead    int64
	structured bool
	skipZero   bool
	ioTimeout  time.Duration

	sending sync.Mutex // one request is written at a time

	mu        sync.Mutex
	handle    uint64
	open      map[uint64]*request // sent, or about to be, and not answered
	answering bool                // answers runs
	err       error               // set once the connection is unusable
}

// request is one read that waits for its answer. Only the goroutine that reads
// the answers writes into p, and it ends the request (done), also when the
// connection breaks: whoever waits may use p for something else right after.
type request struct {
	p      []byte
	off    int64
	zeroed bool  // p was set to zeros: structured replies may leave out what is zero
	said   error // an error chunk of its reply
	err    error
	done   chan struct{}
}

// Size is the size of the export in bytes.
func (c *Conn) Size() int64 { return c.size }

// Structured reports whether the server sends structured replies, and
// SkipsZero whether it agreed to answer empty areas as holes.
func (c *Conn) Structured() bool { return c.structured }
func (c *Conn) SkipsZero() bool  { return c.skipZero }

func orDur(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// Dial connects to addr ("host:port") and opens the export.
func Dial(ctx context.Context, addr string, o Options) (*Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, orDur(o.DialTimeout, 30*time.Second))
	defer cancel()
	dial := o.Dial
	if dial == nil {
		d := &net.Dialer{KeepAlive: 30 * time.Second}
		dial = d.DialContext
	}
	nc, err := dial(dctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if dl, ok := dctx.Deadline(); ok {
		nc.SetDeadline(dl)
	}
	c := &Conn{c: nc, maxRead: defaultMaxRead, ioTimeout: orDur(o.IOTimeout, 2*time.Minute)}
	if err := c.negotiate(o); err != nil {
		c.c.Close()
		return nil, err
	}
	c.c.SetDeadline(time.Time{})
	return c, nil
}

func (c *Conn) sendOpt(opt uint32, data []byte) error {
	b := make([]byte, 16+len(data))
	copy(b, magicOpt)
	binary.BigEndian.PutUint32(b[8:], opt)
	binary.BigEndian.PutUint32(b[12:], uint32(len(data)))
	copy(b[16:], data)
	_, err := c.c.Write(b)
	return err
}

// optReply reads one reply to opt.
func (c *Conn) optReply(opt uint32) (typ uint32, data []byte, err error) {
	var h [20]byte
	if _, err = io.ReadFull(c.c, h[:]); err != nil {
		return 0, nil, err
	}
	if binary.BigEndian.Uint64(h[:]) != magicOptReply {
		return 0, nil, errors.New("nbd: not an option reply")
	}
	if got := binary.BigEndian.Uint32(h[8:]); got != opt {
		return 0, nil, fmt.Errorf("nbd: reply to option %d while waiting for %d", got, opt)
	}
	typ = binary.BigEndian.Uint32(h[12:])
	n := binary.BigEndian.Uint32(h[16:])
	if n > maxOptReply {
		return 0, nil, fmt.Errorf("nbd: option reply of %d bytes", n)
	}
	data = make([]byte, n)
	_, err = io.ReadFull(c.c, data)
	return typ, data, err
}

func optErr(what string, typ uint32, data []byte) error {
	text := string(data)
	if len(text) > 200 {
		text = text[:200]
	}
	return fmt.Errorf("nbd: %s refused (reply %#x) %s", what, typ, text)
}

func (c *Conn) negotiate(o Options) error {
	var hello [18]byte
	if _, err := io.ReadFull(c.c, hello[:]); err != nil {
		return fmt.Errorf("nbd: no greeting: %w", err)
	}
	if string(hello[:8]) != magicInit || string(hello[8:16]) != magicOpt {
		return errors.New("nbd: not an NBD server (or one that only speaks the old protocol)")
	}
	sflags := binary.BigEndian.Uint16(hello[16:])
	if sflags&flagFixedNewstyle == 0 {
		return errors.New("nbd: the server does not speak fixed newstyle")
	}
	cflags := uint32(flagFixedNewstyle)
	noZeroes := sflags&flagNoZeroes != 0
	if noZeroes {
		cflags |= flagNoZeroes
	}
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], cflags)
	if _, err := c.c.Write(b4[:]); err != nil {
		return err
	}

	if o.TLS != nil {
		if err := c.sendOpt(optStartTLS, nil); err != nil {
			return err
		}
		typ, data, err := c.optReply(optStartTLS)
		if err != nil {
			return err
		}
		if typ != repAck {
			return optErr("encryption", typ, data)
		}
		tc := tls.Client(c.c, o.TLS)
		if err := tc.Handshake(); err != nil {
			return fmt.Errorf("nbd: TLS: %w", err)
		}
		c.c = tc
	}

	if o.Token != "" {
		if err := c.sendOpt(optToken, []byte(o.Token)); err != nil {
			return err
		}
		typ, data, err := c.optReply(optToken)
		if err != nil {
			return err
		}
		switch {
		case typ == repAck:
		case typ == repErrTokenWrong:
			return ErrToken
		case typ == repErrUnsup:
			// an ordinary NBD server: it has no token to check
		default:
			return optErr("the read token", typ, data)
		}
	}

	if err := c.sendOpt(optStructuredReply, nil); err != nil {
		return err
	}
	typ, _, err := c.optReply(optStructuredReply)
	if err != nil {
		return err
	}
	c.structured = typ == repAck

	if o.SkipZero && c.structured {
		if err := c.sendOpt(optSkipZero, nil); err != nil {
			return err
		}
		typ, _, err := c.optReply(optSkipZero)
		if err != nil {
			return err
		}
		c.skipZero = typ == repAck
	}

	// GO: name length, name, number of information requests (none).
	name := []byte(o.Export)
	body := make([]byte, 4+len(name)+2)
	binary.BigEndian.PutUint32(body, uint32(len(name)))
	copy(body[4:], name)
	if err := c.sendOpt(optGo, body); err != nil {
		return err
	}
	seen := false
	for {
		typ, data, err := c.optReply(optGo)
		if err != nil {
			return err
		}
		switch {
		case typ == repInfo && len(data) >= 2:
			switch binary.BigEndian.Uint16(data) {
			case infoExport:
				if len(data) < 12 {
					return errors.New("nbd: short export information")
				}
				c.size = int64(binary.BigEndian.Uint64(data[2:]))
				seen = true
			case infoBlockSize:
				if len(data) >= 14 {
					if m := int64(binary.BigEndian.Uint32(data[10:])); m > 0 {
						c.maxRead = m
					}
				}
			}
		case typ == repAck:
			if !seen {
				return errors.New("nbd: the server opened the export without saying its size")
			}
			if c.maxRead > capMaxRead {
				c.maxRead = capMaxRead
			}
			if c.size < 0 {
				return errors.New("nbd: export size out of range")
			}
			return nil
		case typ == repErrUnsup:
			return c.exportName(name, noZeroes)
		default:
			return optErr("opening the export", typ, data)
		}
	}
}

// exportName is the older way to open an export, for a server without GO.
func (c *Conn) exportName(name []byte, noZeroes bool) error {
	if err := c.sendOpt(optExportName, name); err != nil {
		return err
	}
	n := 10
	if !noZeroes {
		n += 124
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c.c, b); err != nil {
		return fmt.Errorf("nbd: opening the export: %w", err)
	}
	c.size = int64(binary.BigEndian.Uint64(b))
	if c.size < 0 {
		return errors.New("nbd: export size out of range")
	}
	return nil
}

// ReadAt reads len(p) bytes at off. Areas the server answers as holes are
// zeros in p.
func (c *Conn) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off > c.size {
		return 0, fmt.Errorf("nbd: read at %d outside the export (%d bytes)", off, c.size)
	}
	var eof error
	if int64(len(p)) > c.size-off {
		p = p[:c.size-off]
		eof = io.EOF
	}
	done := 0
	for done < len(p) {
		n := int64(len(p) - done)
		if n > c.maxRead {
			n = c.maxRead
		}
		if err := c.read(p[done:done+int(n)], off+int64(done)); err != nil {
			return done, err
		}
		done += int(n)
	}
	return done, eof
}

// fail marks the connection unusable: after a broken or misread reply the
// stream cannot be trusted to be at a reply boundary. The requests that are
// open are ended by answers, which meets the closed connection.
func (c *Conn) fail(err error) {
	if err == io.EOF {
		// The server closed the connection between two replies, as one that
		// ends in good order does. For a reader of a disk io.EOF is the end
		// of the disk, and this is not.
		err = fmt.Errorf("nbd: the server closed the connection: %w", io.ErrUnexpectedEOF)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		c.c.Close()
	}
}

// read sends one request and waits for its answer.
func (c *Conn) read(p []byte, off int64) error {
	r := &request{p: p, off: off, done: make(chan struct{})}
	c.mu.Lock()
	if c.err != nil {
		defer c.mu.Unlock()
		return c.err
	}
	c.handle++
	h := c.handle
	if c.open == nil {
		c.open = map[uint64]*request{}
	}
	c.open[h] = r
	if len(c.open) == 1 {
		c.c.SetReadDeadline(time.Now().Add(c.ioTimeout)) // nothing was waited for until now
	}
	if !c.answering {
		c.answering = true
		go c.answers()
	}
	c.mu.Unlock()
	if err := c.send(cmdRead, h, off, len(p), c.ioTimeout); err != nil {
		c.fail(err)
	}
	<-r.done
	return r.err
}

func (c *Conn) send(cmd uint16, h uint64, off int64, n int, limit time.Duration) error {
	var rq [28]byte
	binary.BigEndian.PutUint32(rq[:], magicRequest)
	binary.BigEndian.PutUint16(rq[6:], cmd)
	binary.BigEndian.PutUint64(rq[8:], h)
	binary.BigEndian.PutUint64(rq[16:], uint64(off))
	binary.BigEndian.PutUint32(rq[24:], uint32(n))
	c.sending.Lock()
	defer c.sending.Unlock()
	c.c.SetWriteDeadline(time.Now().Add(limit))
	_, err := c.c.Write(rq[:])
	return err
}

// answers reads what the server sends and ends the requests with it, until the
// connection is given up.
func (c *Conn) answers() {
	in := bufio.NewReaderSize(c.c, 64<<10)
	var err error
	for err == nil {
		err = c.answer(in)
	}
	c.fail(err)
	c.mu.Lock()
	open, why := c.open, c.err
	c.open = nil
	c.mu.Unlock()
	for _, r := range open {
		r.err = why
		close(r.done)
	}
}

// asked is the open request that a reply names. The server is at work: it gets
// the whole IOTimeout again.
func (c *Conn) asked(h uint64) (*request, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.open[h]
	if r == nil {
		return nil, errors.New("nbd: reply to another request")
	}
	c.c.SetReadDeadline(time.Now().Add(c.ioTimeout))
	return r, nil
}

// answered ends the request h, which r is.
func (c *Conn) answered(h uint64, r *request, err error) {
	c.mu.Lock()
	delete(c.open, h)
	if len(c.open) == 0 {
		c.c.SetReadDeadline(time.Time{}) // nothing is waited for
	}
	c.mu.Unlock()
	r.err = err
	close(r.done)
}

// answer reads one reply, or one chunk of a structured one. An error means that
// the connection cannot be used any more.
func (c *Conn) answer(in io.Reader) error {
	var hdr [20]byte
	if _, err := io.ReadFull(in, hdr[:4]); err != nil {
		return err
	}
	switch binary.BigEndian.Uint32(hdr[:4]) {
	case magicSimple:
		if _, err := io.ReadFull(in, hdr[4:16]); err != nil {
			return unexpected(err)
		}
		h := binary.BigEndian.Uint64(hdr[8:])
		r, err := c.asked(h)
		if err != nil {
			return err
		}
		if e := binary.BigEndian.Uint32(hdr[4:]); e != 0 {
			c.answered(h, r, &Error{Errno: e})
			return nil
		}
		if _, err := io.ReadFull(in, r.p); err != nil {
			return unexpected(err)
		}
		c.answered(h, r, nil)
		return nil
	case magicStructured:
		if _, err := io.ReadFull(in, hdr[4:20]); err != nil {
			return unexpected(err)
		}
		h := binary.BigEndian.Uint64(hdr[8:])
		r, err := c.asked(h)
		if err != nil {
			return err
		}
		if err := r.chunk(in, binary.BigEndian.Uint16(hdr[6:]), int64(binary.BigEndian.Uint32(hdr[16:]))); err != nil {
			return unexpected(err)
		}
		if binary.BigEndian.Uint16(hdr[4:])&chunkFlagDone != 0 {
			c.answered(h, r, r.said)
		}
		return nil
	}
	return errors.New("nbd: not a reply")
}

// unexpected: the end of the stream inside a reply.
func unexpected(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// chunk reads the n bytes of one chunk of the request's reply.
func (r *request) chunk(in io.Reader, typ uint16, n int64) error {
	if !r.zeroed {
		for i := range r.p {
			r.p[i] = 0
		}
		r.zeroed = true
	}
	var b [12]byte
	switch {
	case typ == chunkNone:
		if n != 0 {
			return errors.New("nbd: an empty chunk with a payload")
		}
	case typ == chunkOffsetData:
		if n < 8 {
			return errors.New("nbd: short data chunk")
		}
		if _, err := io.ReadFull(in, b[:8]); err != nil {
			return err
		}
		n -= 8
		at, ok := inRequest(binary.BigEndian.Uint64(b[:]), uint64(n), r.off, len(r.p))
		if !ok {
			return errors.New("nbd: data outside the request")
		}
		if _, err := io.ReadFull(in, r.p[at:at+int(n)]); err != nil {
			return err
		}
	case typ == chunkOffsetHole || typ == chunkReadZero:
		if n != 12 {
			return errors.New("nbd: malformed hole chunk")
		}
		if _, err := io.ReadFull(in, b[:]); err != nil {
			return err
		}
		if _, ok := inRequest(binary.BigEndian.Uint64(b[:]), uint64(binary.BigEndian.Uint32(b[8:])), r.off, len(r.p)); !ok {
			return errors.New("nbd: hole outside the request")
		}
		// p is zeros there already
	case typ&chunkErrBit != 0:
		if n < 6 || n > maxOptReply {
			return errors.New("nbd: malformed error chunk")
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(in, b); err != nil {
			return err
		}
		e := &Error{Errno: binary.BigEndian.Uint32(b)}
		if tl := int(binary.BigEndian.Uint16(b[4:])); 6+tl <= len(b) {
			e.Text = string(b[6 : 6+tl])
		}
		if r.said == nil {
			r.said = e
		}
	default:
		return fmt.Errorf("nbd: reply chunk of unknown type %#x", typ)
	}
	return nil
}

// inRequest checks that a chunk of ln bytes at the export offset at lies
// inside the request of plen bytes at off, and gives its place in the
// request's buffer. The numbers come from the server: the check is done in
// unsigned arithmetic that cannot wrap, so no offset or length makes the
// caller slice outside the buffer.
func inRequest(at, ln uint64, off int64, plen int) (int, bool) {
	if off < 0 || plen < 0 || at < uint64(off) {
		return 0, false
	}
	rel := at - uint64(off)
	if rel > uint64(plen) || ln > uint64(plen)-rel {
		return 0, false
	}
	return int(rel), true
}

// Close tells the server the reader is done and closes the connection. Reads
// that still wait for their answer end with an error.
func (c *Conn) Close() error {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return nil
	}
	c.err = errors.New("nbd: closed")
	c.mu.Unlock()
	c.c.SetWriteDeadline(time.Now().Add(5 * time.Second)) // a request that is stuck on its way too
	c.send(cmdDisc, 0, 0, 0, 5*time.Second)
	return c.c.Close()
}
