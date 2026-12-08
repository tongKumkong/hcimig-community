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
// it serves (powered-off VMs, ESXi 6.x).
//
// The NFC client is OpenVDDK's (internal/vmware/nfc, Apache-2.0). The
// ticket comes from NfcGetVmFiles, a call outside VMware's public WSDL that
// VMware's own library makes: on an ESXi host signed in to directly, and on
// vCenter.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/vmware/nfc"
)

// nfcConn is what a disk read over NFC needs of a session (tests replace it).
type nfcConn interface {
	Read(handle, off uint64, buf []byte) error
	Err() error
	CloseDisk(handle uint64) error
	Close() error
}

// nfcOpen opens an NFC session for vm and the disk at path ("[ds]
// dir/name.vmdk", its descriptor) read-only. Tests replace it.
var nfcOpen = func(c *Client, vm moRef, path string) (nfcConn, uint64, string, error) {
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	t, err := c.nfcTicket(ctx, vm)
	if err != nil {
		return nil, 0, "", err
	}
	addr := t.Host
	if addr == "" {
		addr = c.host()
	}
	where := fmt.Sprintf("%s:%d", addr, t.Port)
	if t.Port == 0 {
		where = addr + ":902"
	}
	// NBDSSL: the disk data runs inside TLS pinned to the host's
	// certificate (the ticket's thumbprint, which came over the signed-in
	// and pinned vSphere session).
	conn, err := nfc.Dial(ctx, addr, t, nfc.Options{Client: "hcimig", Operation: "nbdmode", SSL: true})
	if err != nil {
		return nil, 0, where, err
	}
	h, err := conn.OpenDisk(path)
	if err != nil {
		conn.Close()
		return nil, 0, where, fmt.Errorf("opening %s read-only: %w", path, err)
	}
	return conn, h, where, nil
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
	svc := moRef{Type: "NfcService", Value: "ha-nfc-service"}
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

// nfcDisk is one disk opened over NFC. Reads run concurrently on one
// session (it keeps several requests in flight); a session that fails is
// opened again with a new ticket.
type nfcDisk struct {
	c    *Client
	vm   moRef
	path string

	mu     sync.Mutex
	conn   nfcConn
	h      uint64
	where  string
	opens  int
	closed bool
}

func openNFCDisk(c *Client, vm moRef, path string) (*nfcDisk, error) {
	n := &nfcDisk{c: c, vm: vm, path: path}
	if _, err := n.session(nil); err != nil {
		return n, err // n.where says where it tried
	}
	return n, nil
}

// session returns the open session, opening a new one when there is none
// or when the one the caller saw (bad) failed.
func (n *nfcDisk) session(bad nfcConn) (nfcConn, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return nil, ErrClosed
	}
	if n.conn != nil && n.conn != bad && n.conn.Err() == nil {
		return n.conn, nil
	}
	if n.conn != nil {
		n.conn.Close()
		n.conn = nil
	}
	conn, h, where, err := nfcOpen(n.c, n.vm, n.path)
	if where != "" {
		n.where = where
	}
	if err != nil {
		return nil, fmt.Errorf("NFC (%s): %w", orStr(n.where, "port 902"), err)
	}
	n.conn, n.h = conn, h
	n.opens++
	if n.opens > 1 {
		n.c.logf("vmware: NFC session for %s opened again (%d sessions so far)", n.path, n.opens)
	}
	return conn, nil
}

const nfcSector = 512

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
	var conn nfcConn
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(n.c.backoff << uint(attempt))
		}
		if conn, err = n.session(conn); err != nil {
			if errors.Is(err, ErrClosed) {
				break
			}
			continue
		}
		n.mu.Lock()
		h := n.h
		n.mu.Unlock()
		if err = conn.Read(h, uint64(off), buf); err == nil {
			break
		}
		if conn.Err() == nil {
			// The host refused this read and the session goes on: another
			// session would be refused the same.
			break
		}
	}
	n.c.noteRead("nfc:"+n.path, off, len(buf), time.Since(start), err)
	if err != nil {
		return fmt.Errorf("reading bytes %d-%d over NFC: %w", off, off+int64(len(buf))-1, err)
	}
	return nil
}

// close ends the session (before the snapshot is removed: an open disk
// would keep the base disk busy).
func (n *nfcDisk) close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	if n.conn != nil {
		if n.conn.Err() == nil {
			n.conn.CloseDisk(n.h)
		}
		n.conn.Close()
		n.conn = nil
	}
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

// nfcReachable is a quick look whether the host's NFC port answers, for
// the words of an error.
func nfcReachable(where string) string {
	if where == "" {
		return ""
	}
	conn, err := net.DialTimeout("tcp", where, 5*time.Second)
	if err != nil {
		return fmt.Sprintf(" (%s does not answer from here: %v; open TCP port 902 from this machine to the ESXi host)", where, err)
	}
	conn.Close()
	return ""
}
