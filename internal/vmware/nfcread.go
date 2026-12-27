package vmware

// Reading a disk over the ESXi host's NFC service (port 902), the channel
// VMware's own disk library uses for its NBD/NBDSSL transports.
//
// ESXi 7.0 and later refuse to hand out a running VM's disk files through
// the datastore file URL (/folder): HTTP 500 with an empty body, also for
// the base disk that a snapshot froze (Broadcom KB 335038; seen at a site
// on ESXi 8.0.3 on 2026-12-08, and on a second ESXi 8.0.3 the same day,
// before and after a snapshot). The same base disk opens read-only over
// NFC and reads by offset (proven on that second host: 512 bytes at 0 and
// 1 MiB at 4 GiB of a running VM's frozen base disk). So a disk that /folder
// refuses is read over NFC, with the same snapshot, the same changed-block
// tracking and the same read-ahead; /folder stays the way for everything
// it serves (powered-off VMs, ESXi 6.x). ESXi before 6.7 cannot be read this
// way (oldhost.go).
//
// The host serves one session one buffer after the other, 64 KiB each when
// nothing else is asked for, however many requests are in flight on it: one
// read of the storage per 64 KiB. So a session asks for the buffers VMware
// found fastest (4 of 1 MiB), and a disk is read with more than one session
// where that pays. All of it comes out of the host's NFC memory, 96 MB that
// backups and clones live on too:
//
//   - A copy starts with one session, tries two and then four, and keeps a
//     step only when the host then delivers at least half as much again
//     (raTune, the rule of the manager's own pace).
//   - Four sessions are 16 MiB. The more copies read from the host, the fewer
//     each may have (Options.HostCopies): 32 MiB for four copies together.
//     On a host with less memory (Small) a copy has one.
//   - A disk that is not being read has no session: the disks of a VM are
//     read one after the other.
//   - A host that ends a session or takes none gets fewer for the rest of
//     the copy, and at last the one plain session every host serves.
//
// The NFC client is OpenVDDK's (internal/vmware/nfc, Apache-2.0). The
// ticket comes from NfcGetVmFiles, a call outside VMware's public WSDL that
// VMware's own library makes: on an ESXi host signed in to directly, and on
// vCenter.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/vmware/nfc"
)

const (
	nfcBufSize  = 1 << 20     // the host's buffers for one session ...
	nfcBufCount = 4           // ... and their number: 4 MiB of its NFC memory
	nfcSessions = 4           // sessions of one copy at most
	nfcPiece    = nfc.IOChunk // bytes asked for in one request
	nfcGain     = 1.5         // twice the sessions must read this much faster
)

// nfcIdle: a disk that nothing was read from for this long gives its
// sessions back.
var nfcIdle = 3 * time.Second

// nfcGone: this long at most a new session waits for those being closed, on a
// host that is short of memory for them.
var nfcGone = 2 * time.Second

// nfcConn is what a disk read over NFC needs of a session (tests replace it).
type nfcConn interface {
	// Start sends one read request. wait returns when nothing writes into
	// buf any more: with nil all of it is there.
	Start(handle, off uint64, buf []byte) (wait func() error, err error)
	// Err is what the session failed with, nil while it works.
	Err() error
	CloseDisk(handle uint64) error
	Close() error
	// Small: a host with little NFC memory.
	Small() bool
}

type nfcSession struct{ *nfc.Conn }

// Small: a host before 7.0 (6.7 answers NFC version 2, 7.0 answers 5) has 32
// or 48 MB of NFC memory, not 96.
func (s nfcSession) Small() bool { return s.Version < 5 }

func (s nfcSession) Start(handle, off uint64, buf []byte) (func() error, error) {
	op, err := s.ReadStart(handle, off, buf)
	if err != nil {
		return nil, err
	}
	return op.Wait, nil
}

// nfcOpen opens an NFC session for vm and the disk at path ("[ds]
// dir/name.vmdk", its descriptor) read-only. Tests replace it.
var nfcOpen = func(ctx context.Context, c *Client, vm moRef, path string, o nfc.Options) (nfcConn, uint64, string, error) {
	conn, where, err := c.nfcSession(ctx, vm, o)
	if err != nil {
		return nil, 0, where, err
	}
	h, err := conn.OpenDiskContext(ctx, path)
	if err != nil {
		conn.Close()
		return nil, 0, where, fmt.Errorf("opening %s read-only: %w", path, err)
	}
	return nfcSession{conn}, h, where, nil
}

// nfcSession opens a session with the NFC service of the VM's host, without a
// disk. where: the address it was asked at.
func (c *Client) nfcSession(ctx context.Context, vm moRef, o nfc.Options) (conn *nfc.Conn, where string, err error) {
	t, err := c.nfcTicket(ctx, vm)
	if err != nil {
		return nil, "", err
	}
	// NBDSSL: the disk data runs inside TLS pinned to the host's
	// certificate (the ticket's thumbprint, which came over the signed-in
	// and pinned vSphere session).
	o.Client, o.Operation, o.SSL = "hcimig", "nbdmode", true
	return c.connectNFC(ctx, vm, t, o)
}

// host is the address of the vSphere server signed in to, without a port.
func (c *Client) host() string {
	u, err := url.Parse(c.base)
	if err != nil {
		return ""
	}
	return strings.Trim(u.Hostname(), "[]")
}

// nfcTicket asks for a one-time NFC ticket for the VM's files: the NFC
// service as RetrieveInternalContent names it ("ha-nfc-service" on ESXi,
// "nfcService" on vCenter when it names none), then NfcGetVmFiles.
func (c *Client) nfcTicket(ctx context.Context, vm moRef) (nfc.Ticket, error) {
	svc, known := c.nfcSvc.Load().(moRef)
	if !known {
		svc = moRef{Type: "NfcService", Value: "ha-nfc-service"}
		if c.sc.About.APIType == "VirtualCenter" {
			svc.Value = "nfcService"
		}
		if r, err := c.call(ctx, "RetrieveInternalContent", moRef{Type: "ServiceInstance", Value: "ServiceInstance"}.xml("_this")); err == nil {
			if n := r.path("returnval", "nfcService"); n != nil && strings.TrimSpace(n.Text) != "" {
				svc = n.ref()
				if svc.Type == "" {
					svc.Type = "NfcService"
				}
			}
			c.nfcSvc.Store(svc)
		}
	}
	r, err := c.call(ctx, "NfcGetVmFiles", svc.xml("_this")+vm.xml("vm"))
	if err != nil {
		return nfc.Ticket{}, fmt.Errorf("asking for an NFC ticket (NfcGetVmFiles): %w", err)
	}
	rv := r.child("returnval")
	if rv == nil || rv.str("sessionId") == "" {
		return nfc.Ticket{}, errors.New("the server gave no NFC ticket")
	}
	return nfc.Ticket{
		Host:          rv.str("host"),
		Port:          int(rv.int64("port")),
		SSLThumbprint: rv.str("sslThumbprint"),
		Service:       rv.str("service"),
		SessionID:     rv.str("sessionId"),
	}, nil
}

// nfcPass is what the disks of one copy share.
type nfcPass struct {
	c    *Client
	vm   moRef
	stop <-chan struct{} // closed when the copy is over: nothing is waited for any more

	mu    sync.Mutex
	most  int64 // sessions one disk may have
	disks []*nfcDisk
	// plain: the host took no session with buffers of our size or with the
	// zeros left out. The plain session is what every host serves.
	plain bool
	takes bool // it took one with them in this copy
	// ending: sessions being closed; ended is closed after the last of them
	// (nil: there is none).
	ending int
	ended  chan struct{}
	short  time.Time // when the host last ended a session itself
}

// newNFCPass: copies is how many copies read from the VM's host at the same
// time, this one with it (0: not known).
func newNFCPass(c *Client, vm moRef, stop <-chan struct{}, copies int) *nfcPass {
	p := &nfcPass{c: c, vm: vm, stop: stop, most: nfcSessions}
	if copies > 1 {
		if p.most = int64(nfcSessions / copies); p.most < 1 {
			p.most = 1
		}
	}
	return p
}

func (p *nfcPass) disk(path string) *nfcDisk {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := &nfcDisk{p: p, path: path, tune: raTune{key: "nfc:" + path, sessions: p.most}}
	p.disks = append(p.disks, n)
	return n
}

// close ends every session (before the snapshot is removed: an open disk
// would keep the base disk busy).
func (p *nfcPass) close() {
	p.mu.Lock()
	disks := p.disks
	p.mu.Unlock()
	for _, n := range disks {
		n.close()
	}
}

// fewer: the host gave n sessions of this copy and no more (its NFC memory is
// short); none: not one with buffers of our size either.
func (p *nfcPass) fewer(n int64, why error) {
	p.mu.Lock()
	if n < 1 {
		n, p.plain = 1, true
	}
	p.most = n
	disks, plain := p.disks, p.plain
	p.mu.Unlock()
	for _, d := range disks {
		d.tune.back(n, n)
	}
	how := ""
	if plain {
		how = " with the host's own buffer size"
	}
	p.c.logf("vmware: the host gives this copy no more NFC sessions: %d at once%s from here on: %v", n, how, why)
}

// leaves and left count the sessions that are being closed.
func (p *nfcPass) leaves() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ending++; p.ended == nil {
		p.ended = make(chan struct{})
	}
}

func (p *nfcPass) left() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ending--; p.ending == 0 {
		close(p.ended)
		p.ended = nil
	}
}

// room waits before a disk without any session gets one, when the host has
// ended a session of this copy itself: its memory for them is short, and it
// has that of a session back only when that is closed. After it, no less than
// the pause after a failed read. Without this, each request of a read opens a
// session of its own at once and loses it, on a host whose memory a backup
// needs.
func (p *nfcPass) room() {
	p.mu.Lock()
	short, ended := p.short, p.ended
	p.mu.Unlock()
	if short.IsZero() {
		return
	}
	ctx, cancel := stopCtx(context.Background(), p.stop)
	defer cancel()
	if ended != nil {
		t := time.NewTimer(nfcGone)
		defer t.Stop()
		select {
		case <-ended:
		case <-t.C:
		case <-ctx.Done():
			return
		}
	}
	if d := p.c.backoff - time.Since(short); d > 0 {
		sleepCtx(ctx, d)
	}
}

// open opens one session with the disk at path in it. more: it is not the
// only one, and not worth having in a plain form.
func (p *nfcPass) open(path string, more bool) (*nfcLink, string, error) {
	base, bcancel := ctxTimeout(2 * time.Minute)
	defer bcancel()
	ctx, cancel := stopCtx(base, p.stop)
	defer cancel()
	p.mu.Lock()
	plain := p.plain
	p.mu.Unlock()
	var refused error
	for {
		var o nfc.Options
		if !plain {
			o = nfc.Options{AIOBufSize: nfcBufSize, AIOBufCount: nfcBufCount, SkipZeros: true}
		}
		conn, h, where, err := nfcOpen(ctx, p.c, p.vm, path, o)
		p.mu.Lock()
		if err == nil {
			if !plain {
				p.takes = true
			} else if !p.plain {
				p.plain = true
				p.c.logf("vmware: the host opens no NFC session with 4 buffers of 1 MiB (%v), but one with its own: that is used for the rest of this copy", refused)
			}
			if p.most > 1 && conn.Small() {
				p.most = 1
				for _, d := range p.disks {
					d.tune.back(1, 1)
				}
			}
			p.mu.Unlock()
			return &nfcLink{conn: conn, h: h, plain: plain}, where, nil
		}
		// Is it what was asked for? The host says no, or, as an old one may
		// when it does not know the question, breaks the connection off.
		no := errors.Is(err, nfc.ErrRefused) || errors.Is(err, nfc.ErrProtocol) ||
			!p.takes && where != "" && !errors.Is(err, nfc.ErrConnect) && !errors.Is(err, nfc.ErrTLS) && !errors.Is(err, nfc.ErrOldHost)
		p.mu.Unlock()
		if plain || more || !no || ctx.Err() != nil {
			return nil, where, err
		}
		plain, refused = true, err
	}
}

// nfcLink is one session with one disk open in it. Its fields but conn are
// under nfcDisk.mu.
type nfcLink struct {
	conn  nfcConn
	h     uint64
	plain bool
	out   int  // requests sent and not answered yet
	leave bool // gets no more of them, and is closed after the last
}

// nfcDisk is one disk read over NFC. Its reads run at the same time, spread
// over its sessions in requests of 1 MiB; what a session that failed had not
// answered is asked of the others or of a new one.
type nfcDisk struct {
	p    *nfcPass
	path string
	tune raTune // the number of sessions

	mu     sync.Mutex
	links  []*nfcLink
	first  *nfcOpening // the first session is being opened, by one reader for all
	adding bool        // further ones are, in the background
	closed bool
	opens  int
	where  string
	last   time.Time      // the last request or answer
	idle   *time.Timer    // rest; nil: nothing was read since the last one
	wg     sync.WaitGroup // sessions being opened or closed
}

type nfcOpening struct {
	done chan struct{}
	err  error
}

// link gives the session for the next request: of those open the one with
// the fewest out. The reader that finds none opens the first; big says that
// this is the copy reading, not a look, and further ones are worth opening.
func (n *nfcDisk) link(big bool) (*nfcLink, error) {
	want := n.tune.get()
	n.mu.Lock()
	defer n.mu.Unlock()
	for {
		if n.closed {
			return nil, ErrClosed
		}
		var best *nfcLink
		open := int64(0)
		for _, l := range n.links {
			if l.leave || l.conn.Err() != nil {
				n.settle(l)
				continue
			}
			if open++; open > want {
				l.leave = true // one more than wanted
				n.settle(l)
				open--
				continue
			}
			if best == nil || l.out < best.out {
				best = l
			}
		}
		if best != nil {
			n.last = time.Now()
			if n.idle == nil {
				n.idle = time.AfterFunc(nfcIdle, n.rest)
			}
			if big && open < want && !n.adding {
				n.adding = true
				n.wg.Add(1)
				go n.add()
			}
			best.out++
			return best, nil
		}
		o := n.first
		if o == nil {
			o = &nfcOpening{done: make(chan struct{})}
			n.first = o
			n.wg.Add(1)
			n.mu.Unlock()
			n.p.room()
			l, where, err := n.p.open(n.path, false)
			n.mu.Lock()
			n.take(l, where)
			n.first, o.err = nil, err
			close(o.done)
			n.wg.Done()
		} else {
			n.mu.Unlock()
			<-o.done
			n.mu.Lock()
		}
		if o.err != nil {
			if n.closed {
				return nil, ErrClosed
			}
			return nil, fmt.Errorf("NFC (%s): %w", orStr(n.where, "port 902"), o.err)
		}
	}
}

// take adds a session that was opened (nil: none was). n.mu held.
func (n *nfcDisk) take(l *nfcLink, where string) {
	if where != "" {
		n.where = where
	}
	if l == nil {
		return
	}
	n.opens++
	n.links = append(n.links, l)
	if n.closed {
		n.end(l)
	}
}

// add opens the sessions that are missing while the reads go on.
func (n *nfcDisk) add() {
	defer n.wg.Done()
	for {
		n.mu.Lock()
		if n.idle == nil {
			n.release() // the disk is not read any more
		}
		open := int64(0)
		for _, l := range n.links {
			if !l.leave {
				open++
			}
		}
		if n.closed || open == 0 || open >= n.tune.get() {
			n.adding = false
			n.mu.Unlock()
			n.tune.fresh() // measured from here on
			return
		}
		n.mu.Unlock()
		l, where, err := n.p.open(n.path, true)
		n.mu.Lock()
		n.take(l, where)
		if err == nil {
			n.mu.Unlock()
			continue
		}
		n.adding = false
		n.mu.Unlock()
		switch {
		case stopped(n.p.stop):
		case errors.Is(err, nfc.ErrRefused) || errors.Is(err, nfc.ErrProtocol):
			n.p.fewer(open, err)
		default:
			n.p.c.logf("vmware: no further NFC session for %s, %d go on: %v", n.path, open, err)
			n.tune.back(open, 0)
		}
		return
	}
}

// done: a request on l is over.
func (n *nfcDisk) done(l *nfcLink) {
	n.mu.Lock()
	defer n.mu.Unlock()
	l.out--
	n.last = time.Now()
	n.settle(l)
}

// settle closes l when it failed, or leaves and has nothing out any more.
// n.mu held.
func (n *nfcDisk) settle(l *nfcLink) {
	err := l.conn.Err()
	if err == nil && !(l.leave && l.out == 0) || !n.has(l) {
		return
	}
	n.end(l)
	if err == nil || n.closed {
		return
	}
	open := int64(0)
	for _, o := range n.links {
		if !o.leave {
			open++
		}
	}
	if errors.Is(err, nfc.ErrSessionEnded) {
		n.p.mu.Lock()
		n.p.short = time.Now()
		n.p.mu.Unlock()
		n.p.fewer(open, err)
		return
	}
	n.p.c.logf("vmware: an NFC session of %s ended, %d go on: %v", n.path, open, err)
}

func (n *nfcDisk) has(l *nfcLink) bool {
	for _, o := range n.links {
		if o == l {
			return true
		}
	}
	return false
}

// end closes a session; what is still out on it fails. n.mu held.
func (n *nfcDisk) end(l *nfcLink) {
	links := make([]*nfcLink, 0, len(n.links))
	for _, o := range n.links {
		if o != l {
			links = append(links, o)
		}
	}
	n.links = links
	n.wg.Add(1)
	n.p.leaves()
	go func() {
		defer n.wg.Done()
		defer n.p.left()
		if l.conn.Err() == nil {
			l.conn.CloseDisk(l.h)
		}
		l.conn.Close()
	}()
}

// rest gives the sessions back when nothing was read for a while. The next
// read opens them again.
func (n *nfcDisk) rest() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return
	}
	out := 0
	for _, l := range n.links {
		out += l.out
	}
	if left := nfcIdle - time.Since(n.last); out > 0 || left > 0 {
		if left <= 0 {
			left = nfcIdle
		}
		n.idle = time.AfterFunc(left, n.rest)
		return
	}
	n.idle = nil
	n.release()
}

// release closes the sessions as soon as nothing is out on them. n.mu held.
func (n *nfcDisk) release() {
	for _, l := range n.links {
		l.leave = true
		n.settle(l)
	}
}

// later: the disk was looked at, and is read when its turn comes.
func (n *nfcDisk) later() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.release()
}

func (n *nfcDisk) close() {
	n.mu.Lock()
	n.closed = true
	if n.idle != nil {
		n.idle.Stop()
	}
	for _, l := range n.links {
		n.end(l)
	}
	n.mu.Unlock()
	n.wg.Wait()
}

const nfcSector = 512

// nfcReq is one request: at most nfcPiece bytes at off.
type nfcReq struct {
	off int64
	buf []byte
}

// read fills buf from byte offset off of the disk. NFC reads whole sectors:
// an unaligned request is read through a larger aligned buffer.
func (n *nfcDisk) read(off int64, buf []byte) error {
	if off%nfcSector != 0 || len(buf)%nfcSector != 0 {
		lo := off - off%nfcSector
		hi := off + int64(len(buf))
		if r := hi % nfcSector; r != 0 {
			hi += nfcSector - r
		}
		tmp := make([]byte, hi-lo)
		if err := n.read(lo, tmp); err != nil {
			return err
		}
		copy(buf, tmp[off-lo:])
		return nil
	}
	start := time.Now()
	var left []nfcReq
	for i := 0; i < len(buf); i += nfcPiece {
		e := i + nfcPiece
		if e > len(buf) {
			e = len(buf)
		}
		left = append(left, nfcReq{off + int64(i), buf[i:e]})
	}
	big := len(buf) > lookPiece
	var err error
	for attempt := 0; ; attempt++ {
		var final bool
		if left, final, err = n.ask(left, big); err == nil || final || attempt >= n.p.c.retries {
			break
		}
		if !n.wait(attempt) {
			err = ErrClosed
			break
		}
	}
	took := time.Since(start)
	n.p.c.noteRead("nfc:"+n.path, off, len(buf), took, err)
	if err != nil {
		return fmt.Errorf("reading bytes %d-%d over NFC: %w", off, off+int64(len(buf))-1, err)
	}
	if big {
		if changed, now, rate := n.tune.done(int64(len(buf)), took, time.Now()); changed {
			n.p.c.logf("vmware: disk %s: %d NFC session(s) at once now (%s MB/s with the number before)", n.path, now, trace.Num(rate/1e6, 0))
		}
	}
	return nil
}

// ask sends the requests and waits until nothing writes into their buffers
// any more. left: those to be sent again; final: that would change nothing.
func (n *nfcDisk) ask(reqs []nfcReq, big bool) (left []nfcReq, final bool, err error) {
	type sent struct {
		nfcReq
		l    *nfcLink
		wait func() error
	}
	var out []sent
	fail := func(r nfcReq, l *nfcLink, e error) {
		left, err = append(left, r), e
		if l.conn.Err() == nil {
			// The host refused this read and the session goes on: another
			// session like it would be refused the same.
			final = final || !n.p.toPlain(l, e)
		}
	}
	for i, r := range reqs {
		l, e := n.link(big)
		if e != nil {
			left, err = append(left, reqs[i:]...), e
			// The very first session: not a break in a copy that runs.
			final = errors.Is(e, ErrClosed) || n.never()
			break
		}
		wait, e := l.conn.Start(l.h, uint64(r.off), r.buf)
		if e != nil {
			fail(r, l, e)
			n.done(l)
			continue
		}
		out = append(out, sent{r, l, wait})
	}
	for _, s := range out {
		if e := s.wait(); e != nil {
			fail(s.nfcReq, s.l, e)
		}
		n.done(s.l)
	}
	return left, final, err
}

// toPlain: a read refused in a session that asks for more than the plain
// one is asked again in a plain one. false: it was plain.
func (p *nfcPass) toPlain(l *nfcLink, why error) bool {
	if l.plain {
		return false
	}
	p.mu.Lock()
	was := p.plain
	p.plain = true
	disks := p.disks
	p.mu.Unlock()
	if !was {
		p.c.logf("vmware: the host refused a read (%v): asked again in a plain NFC session, as all reads of this copy from now on", why)
	}
	for _, n := range disks {
		n.mu.Lock()
		for _, o := range n.links {
			o.leave = o.leave || !o.plain
			n.settle(o)
		}
		n.mu.Unlock()
	}
	return true
}

// at says which host's NFC service the disk is, or was to be, read from.
func (n *nfcDisk) at() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.where
}

// never: no session of this disk was ever open.
func (n *nfcDisk) never() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.opens == 0
}

// wait before a request is sent again: not while other sessions go on, else
// longer each time. false: the copy is over.
func (n *nfcDisk) wait(attempt int) bool {
	n.mu.Lock()
	open := 0
	for _, l := range n.links {
		if !l.leave {
			open++
		}
	}
	n.mu.Unlock()
	if open > 0 {
		return !stopped(n.p.stop)
	}
	ctx, cancel := stopCtx(context.Background(), n.p.stop)
	defer cancel()
	return sleepCtx(ctx, n.p.c.backoff<<uint(attempt))
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// folderRefused: the datastore file URL refused the disk the way ESXi 7
// and later refuse a running VM's disks (a server error, not a missing
// file, a refused sign-in or a wrong size).
func folderRefused(err error) bool {
	if err == nil || errors.Is(err, ErrRangeIgnored) {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "HTTP 5")
}

// nfcFirst: this client saw /folder refuse a running VM's disk; its next
// running disks go to NFC at once instead of waiting through the retries.
func (c *Client) nfcFirst() bool { return atomic.LoadInt32(&c.preferNFC) != 0 }
