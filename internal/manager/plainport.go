package manager

// One port, two kinds of caller. Everything the manager says goes over TLS,
// except one thing: the agent's program file for a system whose own download
// program cannot speak TLS 1.2 (a Windows 7 or Server 2008 R2 without its
// updates, found on the lab on 2026-12-14). The agent brings its own TLS,
// but it has to get there first. Such a system fetches /dl/auto over plain
// HTTP on the same port, so no firewall rule changes. Nothing secret is in
// that request or its answer (the same file is handed out over HTTPS to
// anybody who asks), and the install command, which came from the console,
// runs the file only when its SHA-256 is one of this manager's builds. The
// join code and all else is refused here.

import (
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

// tlsRecord is the first byte of every TLS connection (a handshake record).
const tlsRecord = 0x16

// portSplit hands the connections of one listener to two servers by their
// first byte. A caller that says nothing is closed after wait.
type portSplit struct {
	net.Listener
	wait  time.Duration
	tls   chan net.Conn
	plain chan net.Conn
	done  chan struct{}
	once  sync.Once
	err   error
}

func splitPort(ln net.Listener, wait time.Duration) (tlsSide, plainSide net.Listener) {
	s := &portSplit{Listener: ln, wait: wait, tls: make(chan net.Conn), plain: make(chan net.Conn), done: make(chan struct{})}
	go s.loop()
	return &splitSide{s, s.tls}, &splitSide{s, s.plain}
}

func (s *portSplit) stop(err error) { s.once.Do(func() { s.err = err; close(s.done) }) }

func (s *portSplit) loop() {
	delay := 5 * time.Millisecond
	for {
		c, err := s.Listener.Accept()
		if err != nil {
			// Out of file handles and the like passes: wait, as net/http does.
			var ne net.Error
			if errors.As(err, &ne) && ne.Temporary() { //nolint:staticcheck // what net/http itself asks
				select {
				case <-time.After(delay):
				case <-s.done:
					return
				}
				if delay *= 2; delay > time.Second {
					delay = time.Second
				}
				continue
			}
			s.stop(err)
			return
		}
		delay = 5 * time.Millisecond
		go s.sort(c)
	}
}

func (s *portSplit) sort(c net.Conn) {
	var b [1]byte
	c.SetReadDeadline(time.Now().Add(s.wait))
	if _, err := io.ReadFull(c, b[:]); err != nil {
		c.Close()
		return
	}
	c.SetReadDeadline(time.Time{})
	to := s.plain
	if b[0] == tlsRecord {
		to = s.tls
	}
	select {
	case to <- &peekedConn{Conn: c, first: b[:]}:
	case <-s.done:
		c.Close()
	}
}

// splitSide is the listener one of the two servers uses. Closing either
// closes the port.
type splitSide struct {
	s  *portSplit
	ch chan net.Conn
}

func (l *splitSide) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.s.done:
		return nil, l.s.err
	}
}

func (l *splitSide) Close() error {
	l.s.stop(net.ErrClosed)
	return l.s.Listener.Close()
}

func (l *splitSide) Addr() net.Addr { return l.s.Listener.Addr() }

// peekedConn gives back the byte that was read to look at it.
type peekedConn struct {
	net.Conn
	first []byte
}

func (c *peekedConn) Read(p []byte) (int, error) {
	if len(c.first) > 0 && len(p) > 0 {
		n := copy(p, c.first)
		c.first = c.first[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

// NetConn is the connection underneath (as tls.Conn has it).
func (c *peekedConn) NetConn() net.Conn { return c.Conn }

// bareConn: the connection the listener accepted, under TLS and the peek.
func bareConn(c net.Conn) net.Conn {
	for {
		u, ok := c.(interface{ NetConn() net.Conn })
		if !ok {
			return c
		}
		c = u.NetConn()
	}
}

// plainServer answers the callers without TLS: the agent's program file and
// nothing else.
func (m *Manager) plainServer(headerWait time.Duration, lg *log.Logger) *http.Server {
	srv := &http.Server{Handler: http.HandlerFunc(m.hPlain), ReadHeaderTimeout: headerWait, MaxHeaderBytes: 16 << 10,
		ConnContext: withConn, ErrorLog: lg}
	srv.SetKeepAlivesEnabled(false)
	return srv
}

func (m *Manager) hPlain(w http.ResponseWriter, r *http.Request) {
	pubStrangerLimits(w, r)
	r.Body = http.MaxBytesReader(w, r.Body, 0)
	if r.URL.Path == "/dl/auto" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		m.hAutoDownload(w, r)
		return
	}
	http.Error(w, "hcimig: this port speaks HTTPS: use https:// in the address", http.StatusBadRequest)
}
