// Package iscsitest runs a fake iSCSI target in the test process, for tests
// of code that reads disks through package iscsi.
//
// The target listens on 127.0.0.1, serves read-only LUNs from byte slices
// and implements what a read-only initiator uses: SendTargets discovery,
// login without authentication (optionally behind a portal that redirects,
// as a Nutanix Data Services IP does), REPORT LUNS, READ CAPACITY(16/10),
// TEST UNIT READY and READ(16). It accepts any initiator name and records
// the names it saw.
//
// It also checks the initiator on every PDU: CmdSN order, the command
// window, no Write bit, no immediate data, no Data-Out, only read-only SCSI
// operations. Every violation is reported with t.Errorf when the target is
// closed.
//
// It has its own small PDU codec on purpose, so a mistake in package
// iscsi's encoding cannot hide by being made on both sides.
package iscsitest

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"net"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// DefaultTargetName is the target name used when Config.TargetName is
// empty. It has the shape of a Nutanix volume group target.
const DefaultTargetName = "iqn.2010-06.com.nutanix:volumegroup-00000000-0000-4000-8000-000000000001-tgt0"

// TargetInfo is one entry of the SendTargets answer.
type TargetInfo struct {
	Name      string
	Addresses []string // "host:port,tag"
}

// Config describes the fake target. Only TargetName and LUNs matter for
// most tests; the rest provokes the situations a real target can create.
type Config struct {
	TargetName string            // default DefaultTargetName
	LUNs       map[uint64][]byte // backing data per LUN; never written. nil: no target of its own, only those of AddTarget
	BlockSizes map[uint64]int    // block size per LUN (default 512); data length must be a multiple

	// Redirect adds a second listener that acts as the portal: it
	// answers discovery itself and redirects every normal login to the
	// target listener. Addr returns the portal then.
	Redirect bool
	// RedirectFrom is the same as Redirect (an earlier name).
	RedirectFrom bool
	// RedirectAddress is the TargetAddress the portal redirects to
	// (default the target listener's address with tag 1). Set it to a
	// made-up address and map it in the initiator's Dial function to test
	// address remapping, or map it back to the portal to test a loop.
	RedirectAddress   string
	RedirectPermanent bool // status 0x0102 instead of 0x0101

	RequireCHAP      bool // refuse logins without authentication (status 0x0201)
	CHAPAnswerReject bool // with RequireCHAP: answer AuthMethod=Reject instead of failing the login

	// MaxRecvDataSegmentLength is what the target declares and the largest
	// data segment it puts in a Data-In PDU (default 8192; never more than
	// the initiator declared). Values that are not a multiple of 4 test
	// padding.
	MaxRecvDataSegmentLength int
	MaxBurstLength           int  // largest MaxBurstLength the target accepts (default 262144)
	CommandWindow            int  // commands the initiator may have outstanding (default 16)
	StatusInDataIn           bool // status in the last Data-In instead of a SCSI Response
	NoReadCapacity16         bool // READ CAPACITY(16) fails with ILLEGAL REQUEST
	LoginTextChunk           int  // split login answers into PDUs of this many text bytes (C bit)
	TextChunk                int  // split the SendTargets answer the same way
	ProposeVendorKey         bool // propose X-com.example.Probe=Yes in the operational stage
	// Targets is the discovery answer. Default: every target served, at
	// the target listener's address.
	Targets []TargetInfo

	NOPInterval    time.Duration    // send NOP-In pings this often
	ReadDelay      time.Duration    // each READ waits a random time up to this, so answers come out of order
	FixedReadDelay time.Duration    // each READ waits exactly this long
	LoginsAllowed  int              // refuse normal logins after this many with status 0x0301 (0 = no limit)
	UnitAttentions int              // answer this many READs with UNIT ATTENTION
	BadBlocks      map[uint64]int64 // a READ covering this LBA of the LUN fails with MEDIUM ERROR

	// The READ with this number (counting from 1 over the target's life)
	// drops its connection after the first Data-In PDU / makes that
	// connection stop answering / is followed by an asynchronous logout
	// request.
	DropAtRead        int
	SilentAtRead      int
	AsyncLogoutAtRead int
}

// Target is a running fake target.
type Target struct {
	t      testing.TB
	cfg    Config
	ln     net.Listener // the target
	portal net.Listener // the redirecting portal, or nil

	unitAttention int32
	readCount     int32
	cutReads      int32

	mu          sync.Mutex
	logins      int // normal sessions that reached full feature phase
	attempts    int // normal login attempts on the target listener
	discoveries int
	redirects   int
	logouts     int
	nopReplies  int
	nopOuts     int
	rc10        int
	maxRead     int
	maxInFlight int
	vendor      string
	names       []string
	problems    []string
	conns       map[net.Conn]bool
	fconns      map[*fconn]bool
	tsih        uint16
	closed      bool
	wg          sync.WaitGroup
	served      []served // in the order they were added
}

// served is one target name and its LUNs.
type served struct {
	name string
	luns map[uint64][]byte
	at   string // where the portal redirects its logins
}

// AddTarget serves another target name on the same listeners, as a storage
// cluster does that shows every volume through one portal. at is the
// address the portal redirects its logins to ("": Config.RedirectAddress).
func (tg *Target) AddTarget(name string, luns map[uint64][]byte, at string) {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	if at == "" {
		at = tg.cfg.RedirectAddress
	}
	tg.served = append(tg.served, served{name, luns, at})
}

// find is the target of a login; nil: not served here.
func (tg *Target) find(name string) *served {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	for i := range tg.served {
		if tg.served[i].name == name {
			return &tg.served[i]
		}
	}
	return nil
}

// targets is the discovery answer.
func (tg *Target) targets() []TargetInfo {
	if tg.cfg.Targets != nil {
		return tg.cfg.Targets
	}
	tg.mu.Lock()
	defer tg.mu.Unlock()
	var l []TargetInfo
	for _, s := range tg.served {
		l = append(l, TargetInfo{Name: s.name, Addresses: []string{tg.ln.Addr().String() + ",1"}})
	}
	return l
}

// Start starts a fake target and closes it when the test ends.
func Start(t testing.TB, cfg Config) *Target {
	t.Helper()
	if cfg.TargetName == "" {
		cfg.TargetName = DefaultTargetName
	}
	if cfg.MaxRecvDataSegmentLength <= 0 {
		cfg.MaxRecvDataSegmentLength = 8192
	}
	if cfg.MaxBurstLength <= 0 {
		cfg.MaxBurstLength = 262144
	}
	if cfg.CommandWindow <= 0 {
		cfg.CommandWindow = 16
	}
	for lun, data := range cfg.LUNs {
		if bs := blockSize(&cfg, lun); bs <= 0 || len(data)%bs != 0 || len(data) == 0 {
			t.Fatalf("iscsitest: LUN %d holds %d bytes, not a whole number of %d-byte blocks", lun, len(data), bs)
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("iscsitest: %v", err)
	}
	tg := &Target{t: t, cfg: cfg, ln: ln, unitAttention: int32(cfg.UnitAttentions),
		conns: map[net.Conn]bool{}, fconns: map[*fconn]bool{}}
	if tg.cfg.RedirectAddress == "" {
		tg.cfg.RedirectAddress = ln.Addr().String() + ",1"
	}
	if cfg.LUNs != nil {
		tg.AddTarget(cfg.TargetName, cfg.LUNs, "")
	}
	if cfg.Redirect || cfg.RedirectFrom {
		if tg.portal, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			ln.Close()
			t.Fatalf("iscsitest: %v", err)
		}
		tg.wg.Add(1)
		go tg.serve(tg.portal, true)
	}
	tg.wg.Add(1)
	go tg.serve(ln, false)
	t.Cleanup(tg.Close)
	return tg
}

func blockSize(cfg *Config, lun uint64) int {
	if bs, ok := cfg.BlockSizes[lun]; ok {
		return bs
	}
	return 512
}

// Addr is the address an initiator should use as its portal: the
// redirecting portal with Redirect, else the target itself.
func (tg *Target) Addr() string {
	if tg.portal != nil {
		return tg.portal.Addr().String()
	}
	return tg.ln.Addr().String()
}

// TargetAddr is the address of the target listener (where redirects lead).
func (tg *Target) TargetAddr() string { return tg.ln.Addr().String() }

// Name is the target name.
func (tg *Target) Name() string { return tg.cfg.TargetName }

// Close stops the target, closes every connection and reports protocol
// violations it saw with t.Errorf. It is safe to call more than once.
func (tg *Target) Close() {
	tg.mu.Lock()
	if tg.closed {
		tg.mu.Unlock()
		return
	}
	tg.closed = true
	for c := range tg.conns {
		c.Close()
	}
	tg.mu.Unlock()
	tg.ln.Close()
	if tg.portal != nil {
		tg.portal.Close()
	}
	tg.wg.Wait()
	tg.mu.Lock()
	defer tg.mu.Unlock()
	for _, p := range tg.problems {
		tg.t.Errorf("iscsitest: target %s: %s", tg.cfg.TargetName, p)
	}
}

// DropConnections closes every open connection, as a crashed controller
// would. The target keeps listening.
func (tg *Target) DropConnections() {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	for c := range tg.conns {
		c.Close()
	}
}

// CutReads: from now on (on) every READ ends its connection after the first
// piece of its answer; logins go on working.
func (tg *Target) CutReads(on bool) {
	n := int32(0)
	if on {
		n = 1
	}
	atomic.StoreInt32(&tg.cutReads, n)
}

// Silence makes every open connection stop answering without closing it,
// as a dead network path would.
func (tg *Target) Silence() {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	for fc := range tg.fconns {
		fc.smu.Lock()
		fc.silent = true
		fc.smu.Unlock()
	}
}

func (tg *Target) get(p *int) int {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	return *p
}

// Logins counts normal sessions that completed their login.
func (tg *Target) Logins() int { return tg.get(&tg.logins) }

// Discoveries counts SendTargets requests.
func (tg *Target) Discoveries() int { return tg.get(&tg.discoveries) }

// Redirects counts logins the portal redirected.
func (tg *Target) Redirects() int { return tg.get(&tg.redirects) }

// Logouts counts logout requests.
func (tg *Target) Logouts() int { return tg.get(&tg.logouts) }

// Reads counts READ(16) commands received.
func (tg *Target) Reads() int { return int(atomic.LoadInt32(&tg.readCount)) }

// NOPReplies counts answers to the target's NOP-In pings.
func (tg *Target) NOPReplies() int { return tg.get(&tg.nopReplies) }

// NOPOuts counts pings the initiator started.
func (tg *Target) NOPOuts() int { return tg.get(&tg.nopOuts) }

// ReadCapacity10s counts READ CAPACITY(10) commands.
func (tg *Target) ReadCapacity10s() int { return tg.get(&tg.rc10) }

// MaxReadBytes is the largest READ(16) transfer seen.
func (tg *Target) MaxReadBytes() int { return tg.get(&tg.maxRead) }

// MaxInFlight is the largest number of commands outstanding at once on one
// connection.
func (tg *Target) MaxInFlight() int { return tg.get(&tg.maxInFlight) }

// UnitAttentionsLeft is how many UNIT ATTENTION answers are still to come.
func (tg *Target) UnitAttentionsLeft() int { return int(atomic.LoadInt32(&tg.unitAttention)) }

// VendorKeyAnswer is what the initiator answered to ProposeVendorKey.
func (tg *Target) VendorKeyAnswer() string {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	return tg.vendor
}

// InitiatorNames lists the initiator names seen at login, each once, in
// the order they first appeared.
func (tg *Target) InitiatorNames() []string {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	return append([]string(nil), tg.names...)
}

func (tg *Target) problem(format string, args ...interface{}) {
	tg.mu.Lock()
	tg.problems = append(tg.problems, fmt.Sprintf(format, args...))
	tg.mu.Unlock()
}

func (tg *Target) serve(ln net.Listener, portal bool) {
	defer tg.wg.Done()
	for {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		fc := &fconn{tg: tg, nc: nc, br: bufio.NewReader(nc), portal: portal, statSN: 1000, initRecv: 8192, nops: map[uint32]string{}}
		tg.mu.Lock()
		if tg.closed {
			tg.mu.Unlock()
			nc.Close()
			return
		}
		tg.conns[nc] = true
		tg.fconns[fc] = true
		tg.wg.Add(1)
		tg.mu.Unlock()
		go func() {
			defer tg.wg.Done()
			fc.serve()
			fc.cmds.Wait()
			nc.Close()
			tg.mu.Lock()
			delete(tg.conns, nc)
			delete(tg.fconns, fc)
			tg.mu.Unlock()
		}()
	}
}

// --- a minimal PDU codec, independent of package iscsi ---

const (
	opNOPOut    = 0x00
	opSCSICmd   = 0x01
	opLoginReq  = 0x03
	opTextReq   = 0x04
	opDataOut   = 0x05
	opLogoutReq = 0x06
	opNOPIn     = 0x20
	opSCSIResp  = 0x21
	opLoginResp = 0x23
	opTextResp  = 0x24
	opDataIn    = 0x25
	opLogoutRsp = 0x26
	opAsync     = 0x32

	reserved = 0xffffffff
)

type pdu struct {
	h    [48]byte
	data []byte
}

func (p *pdu) op() byte              { return p.h[0] & 0x3f }
func (p *pdu) immediate() bool       { return p.h[0]&0x40 != 0 }
func (p *pdu) u32(o int) uint32      { return binary.BigEndian.Uint32(p.h[o:]) }
func (p *pdu) set32(o int, v uint32) { binary.BigEndian.PutUint32(p.h[o:], v) }
func (p *pdu) set16(o int, v uint16) { binary.BigEndian.PutUint16(p.h[o:], v) }
func (p *pdu) itt() uint32           { return p.u32(16) }

func readPDU(r io.Reader) (*pdu, error) {
	p := &pdu{}
	if _, err := io.ReadFull(r, p.h[:]); err != nil {
		return nil, err
	}
	ahs := int(p.h[4]) * 4
	n := int(p.h[5])<<16 | int(p.h[6])<<8 | int(p.h[7])
	buf := make([]byte, ahs+n+(4-n%4)%4)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	p.data = buf[ahs : ahs+n]
	return p, nil
}

func (p *pdu) bytes() []byte {
	n := len(p.data)
	p.h[4], p.h[5], p.h[6], p.h[7] = 0, byte(n>>16), byte(n>>8), byte(n)
	out := make([]byte, 48+n+(4-n%4)%4)
	copy(out, p.h[:])
	copy(out[48:], p.data)
	return out
}

type kv struct{ k, v string }

func encodeText(kvs []kv) []byte {
	var b bytes.Buffer
	for _, p := range kvs {
		b.WriteString(p.k + "=" + p.v)
		b.WriteByte(0)
	}
	return b.Bytes()
}

func decodeText(b []byte) ([]kv, error) {
	var out []kv
	for _, f := range bytes.Split(b, []byte{0}) {
		if len(f) == 0 {
			continue
		}
		i := bytes.IndexByte(f, '=')
		if i <= 0 {
			return nil, fmt.Errorf("malformed text %q", f)
		}
		out = append(out, kv{string(f[:i]), string(f[i+1:])})
	}
	return out, nil
}

func value(kvs []kv, k string) string {
	for _, p := range kvs {
		if p.k == k {
			return p.v
		}
	}
	return ""
}

func less(a, b uint32) bool { return a != b && int32(a-b) < 0 }

// lunNumber decodes peripheral and flat space LUN addresses.
func lunNumber(b []byte) (uint64, bool) {
	if binary.BigEndian.Uint64(b)&0x0000ffffffffffff != 0 {
		return 0, false
	}
	switch b[0] >> 6 {
	case 0:
		return uint64(b[1]), b[0] == 0
	case 1:
		return uint64(b[0]&0x3f)<<8 | uint64(b[1]), true
	}
	return 0, false
}

func putLUN(b []byte, n uint64) {
	if n < 256 {
		b[1] = byte(n)
		return
	}
	b[0], b[1] = 0x40|byte(n>>8), byte(n)
}

// --- one connection ---

type fconn struct {
	tg       *Target
	nc       net.Conn
	br       *bufio.Reader
	portal   bool
	wmu      sync.Mutex
	cmds     sync.WaitGroup
	discover bool
	initRecv int
	maxBurst int
	luns     map[uint64][]byte // of the target logged in to

	smu        sync.Mutex
	statSN     uint32
	expCmdSN   uint32
	base       uint32
	completed  uint32
	maxGranted uint32
	inFlight   int
	silent     bool
	nops       map[uint32]string
	nopTTT     uint32

	pendingText []byte
	textITT     uint32
	textTTT     uint32
}

func (fc *fconn) write(p *pdu) {
	fc.wmu.Lock()
	defer fc.wmu.Unlock()
	_, _ = fc.nc.Write(p.bytes())
}

// seq fills StatSN (advancing it when status is set), ExpCmdSN and
// MaxCmdSN. done marks the end of a command that took a CmdSN, which opens
// the window by one.
func (fc *fconn) seq(p *pdu, status, done bool) {
	fc.smu.Lock()
	defer fc.smu.Unlock()
	if done {
		fc.completed++
		fc.inFlight--
	}
	p.set32(24, fc.statSN)
	if status {
		fc.statSN++
	}
	p.set32(28, fc.expCmdSN)
	max := fc.base + fc.completed + uint32(fc.tg.cfg.CommandWindow) - 1
	if less(fc.maxGranted, max) {
		fc.maxGranted = max
	}
	p.set32(32, max)
}

func (fc *fconn) isSilent() bool {
	fc.smu.Lock()
	defer fc.smu.Unlock()
	return fc.silent
}

func (fc *fconn) serve() {
	if !fc.login() {
		return
	}
	stop := make(chan struct{})
	defer close(stop)
	if fc.tg.cfg.NOPInterval > 0 {
		go fc.pinger(stop)
	}
	for {
		p, err := readPDU(fc.br)
		if err != nil {
			return
		}
		if fc.isSilent() {
			continue
		}
		op := p.op()
		if op == opSCSICmd || op == opTextReq || ((op == opLogoutReq || op == opNOPOut) && !p.immediate()) {
			if !fc.takeCmdSN(p.u32(24)) {
				return
			}
		}
		switch op {
		case opSCSICmd:
			if p.h[1]&0x20 != 0 {
				fc.tg.problem("a SCSI command arrived with the Write bit set")
			}
			if len(p.data) != 0 {
				fc.tg.problem("a SCSI command arrived with immediate data")
			}
			var cdb [16]byte
			copy(cdb[:], p.h[32:48])
			lun, ok := lunNumber(p.h[8:16])
			if !ok {
				fc.tg.problem("unexpected LUN format % x", p.h[8:16])
			}
			itt, edtl := p.itt(), p.u32(20)
			fc.cmds.Add(1)
			go func() {
				defer fc.cmds.Done()
				fc.scsi(itt, lun, cdb, edtl)
			}()
		case opNOPOut:
			fc.nopOut(p)
		case opTextReq:
			fc.text(p)
		case opLogoutReq:
			fc.tg.mu.Lock()
			fc.tg.logouts++
			fc.tg.mu.Unlock()
			fc.cmds.Wait()
			r := &pdu{}
			r.h[0], r.h[1] = opLogoutRsp, 0x80
			r.set32(16, p.itt())
			fc.seq(r, true, !p.immediate())
			fc.write(r)
			return
		case opDataOut:
			fc.tg.problem("the initiator sent write data (Data-Out)")
			return
		default:
			fc.tg.problem("unexpected PDU opcode 0x%02x in full feature phase", op)
			return
		}
	}
}

func (fc *fconn) takeCmdSN(sn uint32) bool {
	fc.smu.Lock()
	defer fc.smu.Unlock()
	if sn != fc.expCmdSN {
		fc.tg.problem("CmdSN %d arrived, expected %d", sn, fc.expCmdSN)
		return false
	}
	if less(fc.maxGranted, sn) {
		fc.tg.problem("CmdSN %d is beyond the granted MaxCmdSN %d", sn, fc.maxGranted)
	}
	fc.expCmdSN++
	fc.inFlight++
	fc.tg.mu.Lock()
	if fc.inFlight > fc.tg.maxInFlight {
		fc.tg.maxInFlight = fc.inFlight
	}
	fc.tg.mu.Unlock()
	return true
}

func (fc *fconn) pinger(stop chan struct{}) {
	tick := time.NewTicker(fc.tg.cfg.NOPInterval)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		if fc.isSilent() {
			continue
		}
		fc.smu.Lock()
		fc.nopTTT++
		ttt := 0x100 + fc.nopTTT
		data := "ping-" + strconv.Itoa(int(ttt)) // not a multiple of 4: padding
		fc.nops[ttt] = data
		fc.smu.Unlock()
		p := &pdu{data: []byte(data)}
		p.h[0], p.h[1] = opNOPIn, 0x80
		p.set32(16, reserved)
		p.set32(20, ttt)
		fc.seq(p, false, false)
		fc.write(p)
	}
}

func (fc *fconn) nopOut(p *pdu) {
	tg := fc.tg
	if ttt := p.u32(20); ttt != reserved {
		fc.smu.Lock()
		want, ok := fc.nops[ttt]
		delete(fc.nops, ttt)
		fc.smu.Unlock()
		switch {
		case !ok:
			tg.problem("NOP-Out answers unknown TTT 0x%x", ttt)
		case string(p.data) != want:
			tg.problem("NOP-Out echoed %q, sent %q", p.data, want)
		case p.itt() != reserved:
			tg.problem("NOP-Out answer has ITT 0x%x, must be 0xffffffff", p.itt())
		case !p.immediate():
			tg.problem("NOP-Out answer is not immediate")
		}
		tg.mu.Lock()
		tg.nopReplies++
		tg.mu.Unlock()
		return
	}
	if p.itt() == reserved {
		return
	}
	tg.mu.Lock()
	tg.nopOuts++
	tg.mu.Unlock()
	r := &pdu{}
	r.h[0], r.h[1] = opNOPIn, 0x80
	r.set32(16, p.itt())
	r.set32(20, reserved)
	fc.seq(r, true, !p.immediate())
	fc.write(r)
}

func (fc *fconn) text(p *pdu) {
	tg := fc.tg
	if !fc.discover {
		tg.problem("text request in a normal session")
	}
	if ttt := p.u32(20); ttt == reserved {
		kvs, _ := decodeText(p.data)
		if value(kvs, "SendTargets") != "All" {
			tg.problem("text request without SendTargets=All: %v", kvs)
		}
		var all []kv
		for _, t := range tg.targets() {
			all = append(all, kv{"TargetName", t.Name})
			for _, a := range t.Addresses {
				all = append(all, kv{"TargetAddress", a})
			}
		}
		fc.pendingText = encodeText(all)
		fc.textITT = p.itt()
		tg.mu.Lock()
		tg.discoveries++
		tg.mu.Unlock()
	} else if ttt != fc.textTTT || p.itt() != fc.textITT || len(p.data) != 0 {
		tg.problem("bad text continuation: TTT 0x%x (want 0x%x), ITT 0x%x (want 0x%x), %d bytes", ttt, fc.textTTT, p.itt(), fc.textITT, len(p.data))
	}
	chunk := fc.pendingText
	if tg.cfg.TextChunk > 0 && len(chunk) > tg.cfg.TextChunk {
		chunk = chunk[:tg.cfg.TextChunk]
	}
	fc.pendingText = fc.pendingText[len(chunk):]
	r := &pdu{data: append([]byte(nil), chunk...)}
	r.h[0] = opTextResp
	r.set32(16, p.itt())
	if len(fc.pendingText) > 0 {
		r.h[1] = 0x40 // C
		fc.textTTT++
		r.set32(20, fc.textTTT)
	} else {
		r.h[1] = 0x80 // F
		r.set32(20, reserved)
	}
	fc.seq(r, true, true)
	fc.write(r)
}

func (fc *fconn) login() bool {
	tg := fc.tg
	cfg := &tg.cfg
	var isid [6]byte
	stage := byte(0)
	first, vendorAsked := true, false
	for {
		p, err := readPDU(fc.br)
		if err != nil {
			return false
		}
		if p.op() != opLoginReq {
			tg.problem("expected a login request, got opcode 0x%02x", p.op())
			return false
		}
		if !p.immediate() {
			tg.problem("login request without the immediate bit")
		}
		if p.h[1]&0x40 != 0 {
			tg.problem("the initiator split its login text")
			return false
		}
		csg, nsg, transit := (p.h[1]>>2)&3, p.h[1]&3, p.h[1]&0x80 != 0
		cur := stage
		if first {
			copy(isid[:], p.h[8:14])
			fc.base = p.u32(24)
			fc.expCmdSN = fc.base
			fc.maxGranted = fc.base + uint32(cfg.CommandWindow) - 1
			if isid[0]>>6 != 2 {
				tg.problem("ISID type is %d, want 2 (random)", isid[0]>>6)
			}
			first = false
		}
		if binary.BigEndian.Uint16(p.h[14:]) != 0 {
			tg.problem("login with TSIH %d, want 0", binary.BigEndian.Uint16(p.h[14:]))
		}
		if csg != stage {
			tg.problem("login request in stage %d, expected %d", csg, stage)
			return false
		}
		kvs, err := decodeText(p.data)
		if err != nil {
			tg.problem("login text: %v", err)
			return false
		}
		var answer []kv
		outT, outNSG := false, byte(0)
		switch stage {
		case 0:
			fc.discover = value(kvs, "SessionType") == "Discovery"
			name := value(kvs, "InitiatorName")
			if name == "" {
				tg.problem("login without InitiatorName")
			}
			tg.mu.Lock()
			seen := false
			for _, n := range tg.names {
				seen = seen || n == name
			}
			if !seen && name != "" {
				tg.names = append(tg.names, name)
			}
			tg.mu.Unlock()
			if !fc.discover {
				if fc.portal {
					tg.mu.Lock()
					tg.redirects++
					tg.mu.Unlock()
					status, at := uint16(0x0101), cfg.RedirectAddress
					if cfg.RedirectPermanent {
						status = 0x0102
					}
					if to := tg.find(value(kvs, "TargetName")); to != nil {
						at = to.at
					}
					fc.answer(p, isid, status, false, cur, 0, []kv{{"TargetAddress", at}}, 0)
					return false
				}
				to := tg.find(value(kvs, "TargetName"))
				if to == nil {
					fc.answer(p, isid, 0x0203, false, cur, 0, nil, 0)
					return false
				}
				fc.luns = to.luns
				tg.mu.Lock()
				tg.attempts++
				n := tg.attempts
				tg.mu.Unlock()
				if cfg.LoginsAllowed > 0 && n > cfg.LoginsAllowed {
					fc.answer(p, isid, 0x0301, false, cur, 0, nil, 0)
					return false
				}
			}
			if cfg.RequireCHAP {
				if cfg.CHAPAnswerReject {
					fc.answer(p, isid, 0, false, cur, 0, []kv{{"AuthMethod", "Reject"}}, 0)
					continue // the initiator has to give up
				}
				fc.answer(p, isid, 0x0201, false, cur, 0, nil, 0)
				return false
			}
			if v := value(kvs, "AuthMethod"); v != "None" {
				tg.problem("AuthMethod=%q offered, want None", v)
			}
			answer = []kv{{"AuthMethod", "None"}, {"TargetPortalGroupTag", "1"}, {"TargetAlias", "fake"}}
			if transit && nsg == 1 {
				outT, outNSG, stage = true, 1, 1
			}
		case 1:
			for _, k := range kvs {
				switch k.k {
				case "HeaderDigest", "DataDigest":
					if k.v != "None" {
						tg.problem("%s=%s offered", k.k, k.v)
					}
					answer = append(answer, kv{k.k, "None"})
				case "MaxRecvDataSegmentLength":
					fc.initRecv, _ = strconv.Atoi(k.v)
					answer = append(answer, kv{k.k, strconv.Itoa(cfg.MaxRecvDataSegmentLength)})
				case "MaxBurstLength":
					n, _ := strconv.Atoi(k.v)
					if n > cfg.MaxBurstLength {
						n = cfg.MaxBurstLength
					}
					fc.maxBurst = n
					answer = append(answer, kv{k.k, strconv.Itoa(n)})
				case "FirstBurstLength":
					answer = append(answer, kv{k.k, "65536"})
				case "ImmediateData":
					if k.v != "No" {
						tg.problem("ImmediateData=%s offered, want No", k.v)
					}
					answer = append(answer, k)
				case "ErrorRecoveryLevel", "MaxConnections", "InitialR2T", "DefaultTime2Wait",
					"DefaultTime2Retain", "MaxOutstandingR2T", "DataPDUInOrder", "DataSequenceInOrder":
					answer = append(answer, k)
				case "X-com.example.Probe":
					tg.mu.Lock()
					tg.vendor = k.v
					tg.mu.Unlock()
				default:
					answer = append(answer, kv{k.k, "NotUnderstood"})
				}
			}
			if cfg.ProposeVendorKey && !vendorAsked && !fc.discover {
				vendorAsked = true
				answer = append(answer, kv{"X-com.example.Probe", "Yes"})
				fc.answer(p, isid, 0, false, cur, 0, answer, 0)
				continue
			}
			if transit && nsg == 3 {
				outT, outNSG = true, 3
			}
		}
		tsih := uint16(0)
		if outT && outNSG == 3 {
			tg.mu.Lock()
			tg.tsih++
			tsih = tg.tsih
			if !fc.discover {
				tg.logins++
			}
			tg.mu.Unlock()
			if fc.maxBurst == 0 {
				fc.maxBurst = 262144
			}
		}
		fc.answer(p, isid, 0, outT, cur, outNSG, answer, tsih)
		if outT && outNSG == 3 {
			return true
		}
	}
}

// answer sends a login response, in several PDUs with the C bit when
// LoginTextChunk is set. Between the pieces the initiator must send empty
// requests with T=0.
func (fc *fconn) answer(req *pdu, isid [6]byte, status uint16, transit bool, csg, nsg byte, kvs []kv, tsih uint16) {
	text := encodeText(kvs)
	for {
		chunk, more := text, false
		if n := fc.tg.cfg.LoginTextChunk; n > 0 && len(text) > n && status == 0 {
			chunk, more = text[:n], true
		}
		text = text[len(chunk):]
		r := &pdu{data: chunk}
		r.h[0] = opLoginResp
		r.h[1] = csg << 2
		if more {
			r.h[1] |= 0x40
		} else if transit {
			r.h[1] |= 0x80 | nsg
		}
		copy(r.h[8:14], isid[:])
		r.set16(14, tsih)
		r.set32(16, req.itt())
		r.h[36], r.h[37] = byte(status>>8), byte(status)
		fc.smu.Lock()
		r.set32(24, fc.statSN)
		fc.statSN++
		r.set32(28, fc.expCmdSN)
		r.set32(32, fc.maxGranted)
		fc.smu.Unlock()
		fc.write(r)
		if !more {
			return
		}
		p, err := readPDU(fc.br)
		if err != nil {
			return
		}
		if p.op() != opLoginReq || len(p.data) != 0 || p.h[1]&0x80 != 0 {
			fc.tg.problem("after a login answer with the C bit the initiator must send an empty request with T=0 (got opcode 0x%02x, %d bytes, flags 0x%02x)", p.op(), len(p.data), p.h[1])
			return
		}
	}
}

func (fc *fconn) sense(itt uint32, key, asc, ascq byte, descriptor bool) {
	var s []byte
	if descriptor {
		s = []byte{0x72, key, asc, ascq, 0, 0, 0, 0}
	} else {
		s = make([]byte, 18)
		s[0], s[2], s[7], s[12], s[13] = 0x70, key, 10, asc, ascq
	}
	r := &pdu{data: append([]byte{0, byte(len(s))}, s...)}
	r.h[0], r.h[1], r.h[3] = opSCSIResp, 0x80, 0x02
	r.set32(16, itt)
	fc.seq(r, true, true)
	fc.write(r)
}

// data sends data in Data-In PDUs and then the status. With dropAfter > 0
// the connection is closed after that many PDUs.
func (fc *fconn) data(itt uint32, data []byte, edtl uint32, dropAfter int) {
	cfg := &fc.tg.cfg
	n := len(data)
	if uint32(n) > edtl {
		n = int(edtl)
	}
	size := cfg.MaxRecvDataSegmentLength
	if size > fc.initRecv {
		size = fc.initRecv
	}
	residual := edtl - uint32(n)
	sn := uint32(0)
	for off := 0; off < n; {
		end := off + size
		if end > n {
			end = n
		}
		last := end == n
		r := &pdu{data: data[off:end]}
		r.h[0] = opDataIn
		if last {
			r.h[1] = 0x80
		}
		r.set32(16, itt)
		r.set32(20, reserved)
		r.set32(36, sn)
		r.set32(40, uint32(off))
		if last && cfg.StatusInDataIn {
			r.h[1] |= 0x01
			if residual > 0 {
				r.h[1] |= 0x02
				r.set32(44, residual)
			}
			fc.seq(r, true, true)
		} else {
			fc.seq(r, false, false)
		}
		fc.write(r)
		sn++
		if dropAfter > 0 && int(sn) >= dropAfter {
			fc.nc.Close()
			return
		}
		if last && cfg.StatusInDataIn {
			return
		}
		off = end
	}
	r := &pdu{}
	r.h[0], r.h[1] = opSCSIResp, 0x80
	if residual > 0 {
		r.h[1] |= 0x02
		r.set32(44, residual)
	}
	r.set32(16, itt)
	r.set32(36, sn)
	fc.seq(r, true, true)
	fc.write(r)
}

func (fc *fconn) scsi(itt uint32, lun uint64, cdb [16]byte, edtl uint32) {
	tg := fc.tg
	data, ok := fc.luns[lun]
	bs := blockSize(&tg.cfg, lun)
	switch cdb[0] {
	case 0x00: // TEST UNIT READY
		if !ok {
			fc.sense(itt, 0x5, 0x25, 0, false)
			return
		}
		fc.data(itt, nil, edtl, 0)
	case 0xa0: // REPORT LUNS
		var nums []uint64
		for n := range fc.luns {
			nums = append(nums, n)
		}
		sort.Slice(nums, func(a, b int) bool { return nums[a] < nums[b] })
		out := make([]byte, 8+8*len(nums))
		binary.BigEndian.PutUint32(out, uint32(8*len(nums)))
		for i, n := range nums {
			putLUN(out[8+8*i:], n)
		}
		if alloc := binary.BigEndian.Uint32(cdb[6:]); uint32(len(out)) > alloc {
			out = out[:alloc]
		}
		fc.data(itt, out, edtl, 0)
	case 0x9e: // SERVICE ACTION IN(16)
		if cdb[1]&0x1f != 0x10 {
			tg.problem("SERVICE ACTION IN with service action 0x%02x", cdb[1]&0x1f)
		}
		if !ok {
			fc.sense(itt, 0x5, 0x25, 0, false)
			return
		}
		if tg.cfg.NoReadCapacity16 {
			fc.sense(itt, 0x5, 0x20, 0, false)
			return
		}
		out := make([]byte, 32)
		binary.BigEndian.PutUint64(out, uint64(len(data)/bs-1))
		binary.BigEndian.PutUint32(out[8:], uint32(bs))
		fc.data(itt, out, edtl, 0)
	case 0x25: // READ CAPACITY(10)
		tg.mu.Lock()
		tg.rc10++
		tg.mu.Unlock()
		if !ok {
			fc.sense(itt, 0x5, 0x25, 0, false)
			return
		}
		out := make([]byte, 8)
		binary.BigEndian.PutUint32(out, uint32(len(data)/bs-1))
		binary.BigEndian.PutUint32(out[4:], uint32(bs))
		fc.data(itt, out, edtl, 0)
	case 0x88: // READ(16)
		fc.read(itt, lun, data, ok, bs, cdb, edtl)
	default:
		tg.problem("SCSI operation 0x%02x is not a read-only one", cdb[0])
		fc.sense(itt, 0x5, 0x20, 0, false)
	}
}

func (fc *fconn) read(itt uint32, lun uint64, data []byte, ok bool, bs int, cdb [16]byte, edtl uint32) {
	tg := fc.tg
	cfg := &tg.cfg
	if !ok {
		fc.sense(itt, 0x5, 0x25, 0, false)
		return
	}
	lba := binary.BigEndian.Uint64(cdb[2:])
	blocks := binary.BigEndian.Uint32(cdb[10:])
	n := int(blocks) * bs
	if uint32(n) != edtl {
		tg.problem("READ(16) of %d blocks with expected length %d", blocks, edtl)
	}
	if n > fc.maxBurst {
		tg.problem("READ(16) of %d bytes is larger than MaxBurstLength %d", n, fc.maxBurst)
	}
	tg.mu.Lock()
	if n > tg.maxRead {
		tg.maxRead = n
	}
	tg.mu.Unlock()
	no := int(atomic.AddInt32(&tg.readCount, 1))
	if no == cfg.SilentAtRead {
		fc.smu.Lock()
		fc.silent = true
		fc.smu.Unlock()
		return
	}
	if cfg.FixedReadDelay > 0 {
		time.Sleep(cfg.FixedReadDelay)
	}
	if cfg.ReadDelay > 0 {
		time.Sleep(time.Duration(rand.Int63n(int64(cfg.ReadDelay))))
	}
	if fc.isSilent() {
		return
	}
	if lba+uint64(blocks) > uint64(len(data)/bs) {
		fc.sense(itt, 0x5, 0x21, 0, false)
		return
	}
	if bad, has := cfg.BadBlocks[lun]; has && bad >= 0 && uint64(bad) >= lba && uint64(bad) < lba+uint64(blocks) {
		fc.sense(itt, 0x3, 0x11, 0, false)
		return
	}
	for {
		left := atomic.LoadInt32(&tg.unitAttention)
		if left <= 0 {
			break
		}
		if atomic.CompareAndSwapInt32(&tg.unitAttention, left, left-1) {
			fc.sense(itt, 0x6, 0x29, 0, true)
			return
		}
	}
	drop := 0
	if no == cfg.DropAtRead || atomic.LoadInt32(&tg.cutReads) != 0 {
		drop = 1
	}
	start := int(lba) * bs
	fc.data(itt, data[start:start+n], edtl, drop)
	if no == cfg.AsyncLogoutAtRead {
		r := &pdu{}
		r.h[0], r.h[1] = opAsync, 0x80
		r.set32(16, reserved)
		r.h[36] = 1                             // the target asks for a logout
		binary.BigEndian.PutUint16(r.h[42:], 2) // within 2 seconds
		fc.seq(r, true, false)
		fc.write(r)
	}
}
