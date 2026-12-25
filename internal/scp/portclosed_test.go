package scp_test

// A disk port of a cluster node that closes its connection in the ordinary
// way (its process ends or is restarted, the platform ends the backup lock:
// the kernel sends FIN) while the disk is being read. Everything here is the
// real code: scp.OpenSource, the NBD client, transfer.Send and the receiver.
// Until 2026-12-24 the reader took the end of the connection for the end of
// the disk: the rest went over as zeros, and the copy said it went well.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/nbd"
	"hcimig/internal/proto"
	"hcimig/internal/scp"
	"hcimig/internal/transfer"
)

// closingPort is a plain NBD server over data. The first connection is closed
// after it has answered closeAfter requests; later ones are served to the end.
type closingPort struct {
	data       []byte
	closeAfter int64 // 0: never
	tls        *tls.Config
	// closeOn: the first connection is closed after it has answered
	// closeOnN reads that begin at one of these places.
	closeOn  map[int64]bool
	closeOnN int
	conns    int64
	reads    int64
}

func (z *closingPort) start(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go z.serve(c, atomic.AddInt64(&z.conns, 1))
		}
	}()
	return ln.Addr().String()
}

func (z *closingPort) serve(c net.Conn, nth int64) {
	raw := c
	defer raw.Close() // the TCP connection only: no TLS close_notify, as when a process ends
	c.Write(append([]byte("NBDMAGICIHAVEOPT"), 0, 3))
	var b4 [4]byte
	if _, err := io.ReadFull(c, b4[:]); err != nil {
		return
	}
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
		if opt == 1 { // EXPORT_NAME
			b := make([]byte, 10)
			binary.BigEndian.PutUint64(b, uint64(len(z.data)))
			c.Write(b)
			break
		}
		r := make([]byte, 20)
		binary.BigEndian.PutUint64(r, 0x3e889045565a9)
		binary.BigEndian.PutUint32(r[8:], opt)
		if opt == 5 && z.tls != nil { // STARTTLS
			binary.BigEndian.PutUint32(r[12:], 1)
			c.Write(r)
			tc := tls.Server(raw, z.tls)
			if tc.Handshake() != nil {
				return
			}
			c = tc
			continue
		}
		binary.BigEndian.PutUint32(r[12:], 1<<31|1) // unsupported
		c.Write(r)
	}
	hits := 0
	for n := int64(0); ; n++ {
		if z.closeAfter > 0 && nth == 1 && n == z.closeAfter {
			return // an ordinary close: FIN
		}
		var rq [28]byte
		if _, err := io.ReadFull(c, rq[:]); err != nil {
			return
		}
		if binary.BigEndian.Uint16(rq[6:]) == 2 {
			return
		}
		atomic.AddInt64(&z.reads, 1)
		off := int64(binary.BigEndian.Uint64(rq[16:]))
		ln := int64(binary.BigEndian.Uint32(rq[24:]))
		b := make([]byte, 16, 16+ln)
		binary.BigEndian.PutUint32(b, 0x67446698)
		copy(b[8:], rq[8:16])
		c.Write(append(b, z.data[off:off+ln]...))
		if z.closeOn[off] && nth == 1 {
			if hits++; hits == z.closeOnN {
				return // an ordinary close: FIN
			}
		}
	}
}

// portTLS: how the reader connects to the port (nil: in the clear).
var portTLS *tls.Config

func portPair(t *testing.T) (snd, rcv *proto.Conn) {
	t.Helper()
	cert, fp, err := proto.SelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", proto.ServerTLS(cert))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := make(chan *proto.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- nil
			return
		}
		pc := proto.NewConn(c)
		proto.ServerHandshake(pc, fp, func(role, job string) (string, bool) { return "secret", true })
		ch <- pc
	}()
	c, seen, err := proto.DialTLS(ln.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	snd = proto.NewConn(c)
	if err := proto.ClientHandshake(snd, proto.RoleSender, "job1", "secret", seen); err != nil {
		t.Fatal(err)
	}
	return snd, <-ch
}

func portPass(t *testing.T, r *rig, addr string, rv *transfer.Receiver, target string, o transfer.SendOptions) (*transfer.SendResult, error, int) {
	t.Helper()
	so := r.opts(scp.SourceOptions{EnableTracking: true, Owner: "0a0a0a0a"})
	so.DialDisk = func(ctx context.Context, _ string, no nbd.Options) (scp.DiskConn, error) {
		return nbd.Dial(ctx, addr, nbd.Options{TLS: portTLS})
	}
	s, err := r.c.OpenSource(context.Background(), r.vm, so)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if rv.Disks == nil {
		td, err := transfer.OpenImageTarget(target, s.Disks[0].Info().Size)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { td.Close() })
		rv.Disks = []transfer.TargetDisk{td}
	}
	snd, rcv := portPair(t)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); defer rcv.Close(); rv.Serve(rcv) }()
	if o.BlockSize == 0 {
		o.BlockSize = 1 << 20
	}
	o.Workers = 4
	res, err := transfer.Send(snd, s.Machine, s.Disks, o)
	snd.Close()
	wg.Wait()
	got, rerr := os.ReadFile(target)
	if rerr != nil {
		t.Fatal(rerr)
	}
	bad := 0
	for off := 0; off < len(r.data); off += 1 << 20 {
		if !bytes.Equal(got[off:off+1<<20], r.data[off:off+1<<20]) {
			bad++
		}
	}
	return res, err, bad
}

// wentOn: the port was connected to again after it had closed, and the disk
// of the new VM is the source's.
func (z *closingPort) wentOn(t *testing.T, what string, res *transfer.SendResult, err error, bad int) {
	t.Helper()
	if err != nil || bad != 0 || res.Disks[0].ReadErrors != 0 || atomic.LoadInt64(&z.conns) < 2 {
		t.Fatalf("%s: %v, %d of 64 blocks are not the source's, %d connections to the port, %+v", what, err, bad, atomic.LoadInt64(&z.conns), res)
	}
}

func TestPortThatClosesDuringACopy(t *testing.T) {
	cert, _, err := proto.SelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	for _, secure := range []bool{false, true} {
		var srv *tls.Config
		portTLS = nil
		if secure {
			srv, portTLS = &tls.Config{Certificates: []tls.Certificate{cert}}, &tls.Config{InsecureSkipVerify: true}
		}
		r := newRig(t)
		rand.New(rand.NewSource(3)).Read(r.data)
		r.f.SetAllocated(r.vm, "ide0", [2]int64{0, diskBytes})
		img := filepath.Join(t.TempDir(), "new-vm.img")
		rv := &transfer.Receiver{}
		first := &closingPort{data: r.data, tls: srv, closeAfter: 40}
		res, err, bad := portPass(t, r, first.start(t), rv, img, transfer.SendOptions{})
		first.wentOn(t, "the first copy", res, err, bad)
		if res.Memo == nil {
			t.Fatal("the first copy keeps no memo")
		}
		// Its check blocks read as zeros too: the record was called wrong
		// and the new VM's whole disk was overwritten with zeros.
		final := &closingPort{data: r.data, tls: srv, closeAfter: 12}
		res, err, bad = portPass(t, r, final.start(t), rv, img, transfer.SendOptions{Final: true, Last: res.Memo})
		final.wentOn(t, "the final copy", res, err, bad)
	}
	portTLS = nil
}

// A copy between the first and the last: the guest wrote 40 places, and the
// port closes in the middle of them. The check blocks are none of them, so a
// final copy after it did not find out.
func TestPortThatClosesDuringACopyBetween(t *testing.T) {
	const bs = 64 << 10
	r := newRig(t)
	rnd := rand.New(rand.NewSource(3))
	rnd.Read(r.data)
	r.f.SetAllocated(r.vm, "ide0", [2]int64{0, diskBytes})
	img := filepath.Join(t.TempDir(), "new-vm.img")
	rv := &transfer.Receiver{}
	good := &closingPort{data: r.data}
	res, err, bad := portPass(t, r, good.start(t), rv, img, transfer.SendOptions{BlockSize: bs})
	if err != nil || bad != 0 {
		t.Fatalf("first copy: %v, %d blocks differ", err, bad)
	}
	check := map[int64]bool{}
	for i := int64(0); i < 256; i++ {
		check[i*1023/255] = true
	}
	on := map[int64]bool{}
	for b := int64(500); len(on) < 40; b++ {
		if !check[b] {
			rnd.Read(r.data[b*bs : (b+1)*bs])
			r.f.GuestWrites(r.vm, "ide0", b*bs, bs)
			on[b*bs] = true
		}
	}
	p := &closingPort{data: r.data, closeOn: on, closeOnN: 20}
	res, err, bad = portPass(t, r, p.start(t), rv, img, transfer.SendOptions{BlockSize: bs, Last: res.Memo})
	p.wentOn(t, "the copy between", res, err, bad)
	if res.Disks[0].SentBlocks != 40 {
		t.Fatalf("sent %d blocks for 40 that were written", res.Disks[0].SentBlocks)
	}
}
