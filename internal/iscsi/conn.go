package iscsi

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// params are the values negotiated at login that matter after it.
type params struct {
	maxBurst      int // bytes per Data-In sequence
	firstBurst    int
	targetRecvDSL int // the largest data segment the target accepts from us
	tpgt          string
	alias         string
}

// task is one request waiting for its answer.
type task struct {
	itt       uint32
	fixedITT  bool   // keep itt (text continuation uses the same tag)
	buf       []byte // Data-In lands here
	got       int    // Data-In bytes received
	status    byte
	response  byte
	flags     byte
	residual  uint32
	sense     []byte
	resp      *pdu // text and logout answers, copied
	done      chan struct{}
	finished  bool
	abandoned bool // the caller gave up; the tag stays reserved until the answer
	err       error
}

func newTask(buf []byte) *task { return &task{buf: buf, done: make(chan struct{})} }

// connError marks a failure of the connection itself, as opposed to an
// answer from the target. Commands that fail with it may be retried on a
// new login.
type connError struct {
	addr string
	err  error
}

func (e *connError) Error() string {
	return fmt.Sprintf("iscsi: the connection to %s failed: %v", e.addr, e.err)
}
func (e *connError) Unwrap() error { return e.err }

// conn is one logged-in connection in full feature phase. One goroutine
// reads and dispatches answers by initiator task tag; senders take turns
// on sendMu.
type conn struct {
	cfg    *Config
	nc     net.Conn
	br     *bufio.Reader
	addr   string
	target string
	tsih   uint16
	p      params

	sendMu sync.Mutex // one PDU on the wire at a time, in CmdSN order

	mu        sync.Mutex
	cmdSN     uint32 // next CmdSN to use
	expCmdSN  uint32
	maxCmdSN  uint32
	expStatSN uint32
	nextITT   uint32
	tasks     map[uint32]*task
	windowCh  chan struct{} // closed and replaced when the window moves
	err       error         // set once, when the connection ends
	closing   bool          // we are logging out or closing on purpose
	draining  error         // the target asked us to go; no new commands
	lastRecv  time.Time
	done      chan struct{}
}

func (c *conn) start() {
	go c.readLoop()
	if c.cfg.KeepAlive > 0 {
		go c.keepAlive()
	}
}

func (c *conn) connErr(err error) error { return &connError{addr: c.addr, err: err} }

// failed returns the error the connection ended with, or nil.
func (c *conn) failed() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// fail ends the connection: every waiting request gets err.
func (c *conn) fail(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = err
	for _, t := range c.tasks {
		c.finish(t, err)
	}
	close(c.windowCh)
	close(c.done)
	c.mu.Unlock()
	c.nc.Close()
}

// close ends the connection on purpose.
func (c *conn) close() {
	c.mu.Lock()
	c.closing = true
	c.mu.Unlock()
	c.fail(errSessionClosed)
}

// finish completes a task. c.mu must be held.
func (c *conn) finish(t *task, err error) {
	if t.finished && !t.abandoned {
		return
	}
	delete(c.tasks, t.itt)
	if t.finished {
		return // abandoned: nobody waits
	}
	t.finished = true
	t.err = err
	close(t.done)
}

// window takes ExpCmdSN and MaxCmdSN from an answer. c.mu must be held.
func (c *conn) window(exp, max uint32) {
	if c.err != nil || snLess(max, exp-1) {
		return // RFC 7143 4.2.2.1: ignore an invalid window
	}
	moved := false
	if snLess(c.expCmdSN, exp) {
		c.expCmdSN = exp
		moved = true
	}
	if snLess(c.maxCmdSN, max) {
		c.maxCmdSN = max
		moved = true
	}
	if moved {
		close(c.windowCh)
		c.windowCh = make(chan struct{})
	}
}

// stat takes the StatSN of an answer that carries status. c.mu must be held.
func (c *conn) stat(sn uint32) {
	if !snLess(sn, c.expStatSN) {
		c.expStatSN = sn + 1
	}
}

func (c *conn) allocITT() uint32 {
	for {
		c.nextITT++
		if c.nextITT == reservedTag {
			continue
		}
		if _, busy := c.tasks[c.nextITT]; !busy {
			return c.nextITT
		}
	}
}

// send puts one request on the wire. A non-immediate request waits until
// the target's command window has room for it. When t is not nil it is
// registered under a new tag (or its fixed one) before the PDU is sent.
func (c *conn) send(ctx context.Context, t *task, immediate bool, build func(p *pdu, itt, cmdSN, expStatSN uint32)) error {
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		c.mu.Lock()
		if c.err != nil {
			err := c.err
			c.mu.Unlock()
			return err
		}
		if immediate || !snLess(c.maxCmdSN, c.cmdSN) {
			c.mu.Unlock()
			c.sendMu.Lock()
			c.mu.Lock()
			if c.err != nil {
				err := c.err
				c.mu.Unlock()
				c.sendMu.Unlock()
				return err
			}
			if !immediate && snLess(c.maxCmdSN, c.cmdSN) {
				c.mu.Unlock()
				c.sendMu.Unlock()
				continue // someone else took the last slot
			}
			itt := uint32(reservedTag)
			if t != nil {
				if !t.fixedITT {
					t.itt = c.allocITT()
				}
				itt = t.itt
				c.tasks[itt] = t
			}
			cmdSN := c.cmdSN
			if !immediate {
				c.cmdSN++
			}
			exp := c.expStatSN
			c.mu.Unlock()

			var p pdu
			build(&p, itt, cmdSN, exp)
			_ = c.nc.SetWriteDeadline(time.Now().Add(c.cfg.Timeout))
			_, err := c.nc.Write(p.marshal())
			c.sendMu.Unlock()
			if err != nil {
				c.fail(c.connErr(fmt.Errorf("sending a request: %w", err)))
				return c.failed()
			}
			return nil
		}
		ch := c.windowCh
		c.mu.Unlock()
		if timer == nil {
			timer = time.NewTimer(c.cfg.Timeout)
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			c.fail(c.connErr(fmt.Errorf("the target kept its command window closed for %s", c.cfg.Timeout)))
			return c.failed()
		}
	}
}

// wait waits for the answer to t. When the caller's context ends, the task
// is abandoned: its tag stays reserved until the target answers, and the
// answer is dropped. When no answer comes within the timeout, the
// connection is taken to be dead and ended.
func (c *conn) wait(ctx context.Context, t *task, what string) error {
	timer := time.NewTimer(c.cfg.Timeout)
	defer timer.Stop()
	select {
	case <-t.done:
		return t.err
	case <-ctx.Done():
		c.mu.Lock()
		if !t.finished {
			t.finished = true
			t.abandoned = true
			t.buf = nil
		}
		c.mu.Unlock()
		select {
		case <-t.done:
			return t.err
		default:
			return ctx.Err()
		}
	case <-timer.C:
		select {
		case <-t.done:
			return t.err
		default:
		}
		c.fail(c.connErr(fmt.Errorf("%s got no answer within %s", what, c.cfg.Timeout)))
		<-t.done
		return t.err
	}
}

// usable says whether new commands may start on the connection.
func (c *conn) usable() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.err != nil:
		return c.err
	case c.closing:
		return errSessionClosed
	case c.draining != nil:
		return c.draining
	}
	return nil
}

// scsi runs one read-only SCSI command and returns the finished task.
func (c *conn) scsi(ctx context.Context, lun uint64, cdb []byte, buf []byte) (*task, error) {
	if err := checkCDB(cdb); err != nil {
		return nil, err
	}
	if err := c.usable(); err != nil {
		return nil, err
	}
	t := newTask(buf)
	err := c.send(ctx, t, false, func(p *pdu, itt, cmdSN, exp uint32) {
		p.bhs[0] = opSCSICmd
		p.bhs[1] = flagFinal | attrSimple
		if len(buf) > 0 {
			p.bhs[1] |= flagRead
		}
		encodeLUN(p.bhs[8:16], lun)
		p.put32(16, itt)
		p.put32(20, uint32(len(buf)))
		p.put32(24, cmdSN)
		p.put32(28, exp)
		copy(p.bhs[32:48], cdb)
	})
	if err != nil {
		return nil, err
	}
	if err := c.wait(ctx, t, opName(cdb)); err != nil {
		return nil, err
	}
	return t, nil
}

// ping sends a NOP-Out that the target must answer.
func (c *conn) ping(ctx context.Context) error {
	t := newTask(nil)
	err := c.send(ctx, t, true, func(p *pdu, itt, cmdSN, exp uint32) {
		p.bhs[0] = flagImmediate | opNOPOut
		p.bhs[1] = flagFinal
		p.put32(16, itt)
		p.put32(20, reservedTag)
		p.put32(24, cmdSN)
		p.put32(28, exp)
	})
	if err != nil {
		return err
	}
	return c.wait(ctx, t, "a NOP-Out ping")
}

// answerNOP answers a NOP-In ping from the target.
func (c *conn) answerNOP(lun [8]byte, ttt uint32, data []byte) {
	if len(data) > c.p.targetRecvDSL {
		data = data[:c.p.targetRecvDSL]
	}
	err := c.send(context.Background(), nil, true, func(p *pdu, _, cmdSN, exp uint32) {
		p.bhs[0] = flagImmediate | opNOPOut
		p.bhs[1] = flagFinal
		copy(p.bhs[8:16], lun[:])
		p.put32(16, reservedTag)
		p.put32(20, ttt)
		p.put32(24, cmdSN)
		p.put32(28, exp)
		p.data = data
	})
	if err != nil && c.usable() == nil {
		c.cfg.Logf("iscsi: could not answer a ping from %s: %v", c.addr, err)
	}
}

func (c *conn) keepAlive() {
	iv := c.cfg.KeepAlive
	tick := time.NewTicker(iv / 2)
	defer tick.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-tick.C:
		}
		c.mu.Lock()
		idle := time.Since(c.lastRecv)
		quiet := c.closing || c.draining != nil
		c.mu.Unlock()
		if quiet || idle < iv {
			continue
		}
		// A missing answer ends the connection inside wait.
		_ = c.ping(context.Background())
	}
}

// textRequest sends a Text Request and collects the whole answer, fetching
// continuation PDUs with the target transfer tag as RFC 7143 requires.
func (c *conn) textRequest(ctx context.Context, kvs []kv) ([]kv, error) {
	if err := c.usable(); err != nil {
		return nil, err
	}
	data := encodeText(kvs)
	ttt := uint32(reservedTag)
	var itt uint32
	var all []byte
	for round := 0; ; round++ {
		t := newTask(nil)
		d := data
		if round > 0 {
			t.itt, t.fixedITT, d = itt, true, nil
		}
		tt := ttt
		err := c.send(ctx, t, false, func(p *pdu, pitt, cmdSN, exp uint32) {
			p.bhs[0] = opTextReq
			p.bhs[1] = flagFinal
			p.put32(16, pitt)
			p.put32(20, tt)
			p.put32(24, cmdSN)
			p.put32(28, exp)
			p.data = d
		})
		if err != nil {
			return nil, err
		}
		itt = t.itt
		if err := c.wait(ctx, t, "the text request"); err != nil {
			return nil, err
		}
		r := t.resp
		all = append(all, r.data...)
		if len(all) > maxText {
			return nil, errors.New("iscsi: the target's text answer is larger than 16 MiB")
		}
		if r.flags()&flagFinal != 0 && r.flags()&flagContinue == 0 {
			return decodeText(all)
		}
		ttt = r.u32(20)
	}
}

// logout ends the session politely.
func (c *conn) logout(ctx context.Context) error {
	c.mu.Lock()
	c.closing = true
	c.mu.Unlock()
	t := newTask(nil)
	err := c.send(ctx, t, true, func(p *pdu, itt, cmdSN, exp uint32) {
		p.bhs[0] = flagImmediate | opLogoutReq
		p.bhs[1] = flagFinal // reason 0: close the session
		p.put32(16, itt)
		p.put32(24, cmdSN)
		p.put32(28, exp)
	})
	if err == nil {
		err = c.wait(ctx, t, "the logout request")
	}
	if err == nil && t.resp.bhs[2] != 0 {
		err = fmt.Errorf("iscsi: %s refused the logout (response %d)", c.addr, t.resp.bhs[2])
	}
	return err
}

func (c *conn) readLoop() {
	var scratch []byte
	for {
		p, err := readPDU(c.br, &scratch)
		if err != nil {
			c.mu.Lock()
			closing, draining := c.closing, c.draining
			c.mu.Unlock()
			switch {
			case closing:
				c.fail(errSessionClosed)
			case draining != nil:
				c.fail(draining)
			case err == io.EOF:
				c.fail(c.connErr(errors.New("the target closed the connection")))
			default:
				c.fail(c.connErr(err))
			}
			return
		}
		if err := c.handle(&p); err != nil {
			c.fail(c.connErr(err))
			return
		}
	}
}

// handle dispatches one PDU from the target. An error is a protocol
// violation that ends the connection.
func (c *conn) handle(p *pdu) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastRecv = time.Now()
	switch p.opcode() {
	case opDataIn:
		c.window(p.u32(28), p.u32(32))
		fl := p.flags()
		if fl&flagStatus != 0 {
			c.stat(p.u32(24))
		}
		t := c.tasks[p.itt()]
		if t == nil {
			return nil // an answer to an abandoned command
		}
		if !t.abandoned {
			off := uint64(p.u32(40))
			if off+uint64(len(p.data)) > uint64(len(t.buf)) {
				return fmt.Errorf("the target sent %d bytes at offset %d for a command that asked for %d bytes", len(p.data), off, len(t.buf))
			}
			copy(t.buf[off:], p.data)
			t.got += len(p.data)
		}
		if fl&flagStatus != 0 {
			t.status, t.flags, t.residual = p.bhs[3], fl, p.u32(44)
			c.finish(t, nil)
		}
	case opSCSIResp:
		c.window(p.u32(28), p.u32(32))
		c.stat(p.u32(24))
		t := c.tasks[p.itt()]
		if t == nil {
			return nil
		}
		t.response, t.status, t.flags, t.residual = p.bhs[2], p.bhs[3], p.flags(), p.u32(44)
		if len(p.data) >= 2 {
			n := int(binary.BigEndian.Uint16(p.data))
			if n > len(p.data)-2 {
				n = len(p.data) - 2
			}
			t.sense = append([]byte(nil), p.data[2:2+n]...)
		}
		c.finish(t, nil)
	case opNOPIn:
		c.window(p.u32(28), p.u32(32))
		if itt := p.itt(); itt != reservedTag {
			c.stat(p.u32(24))
			if t := c.tasks[itt]; t != nil {
				c.finish(t, nil)
			}
		}
		if ttt := p.u32(20); ttt != reservedTag {
			var lun [8]byte
			copy(lun[:], p.bhs[8:16])
			go c.answerNOP(lun, ttt, append([]byte(nil), p.data...))
		}
	case opTextResp, opLogoutResp:
		c.window(p.u32(28), p.u32(32))
		c.stat(p.u32(24))
		if t := c.tasks[p.itt()]; t != nil {
			t.resp = &pdu{bhs: p.bhs, data: append([]byte(nil), p.data...)}
			c.finish(t, nil)
		}
	case opAsync:
		c.window(p.u32(28), p.u32(32))
		c.stat(p.u32(24))
		c.async(p)
	case opReject:
		c.window(p.u32(28), p.u32(32))
		c.stat(p.u32(24))
		reason := rejectReason(p.bhs[2])
		if len(p.data) >= bhsLen {
			if t := c.tasks[be32(p.data[16:])]; t != nil {
				c.finish(t, fmt.Errorf("iscsi: %s rejected the request: %s", c.addr, reason))
				return nil
			}
		}
		c.cfg.Logf("iscsi: %s rejected a PDU: %s", c.addr, reason)
	case opR2T:
		return errors.New("the target asked for write data (R2T), but this initiator never writes")
	case opTaskMgmtResp:
		c.cfg.Logf("iscsi: %s sent a task management answer that nobody asked for; ignored", c.addr)
	default:
		return fmt.Errorf("the target sent a PDU with unexpected opcode 0x%02x", p.opcode())
	}
	return nil
}

// async handles an Asynchronous Message. c.mu must be held.
func (c *conn) async(p *pdu) {
	event := p.bhs[36]
	switch event {
	case 0:
		var sense []byte
		if len(p.data) >= 2 {
			n := int(binary.BigEndian.Uint16(p.data))
			if n <= len(p.data)-2 {
				sense = p.data[2 : 2+n]
			}
		}
		c.cfg.Logf("iscsi: %s reported a SCSI event: %s", c.addr, describeSense(sense))
	case 1, 2, 3:
		why := map[byte]string{
			1: "the target asked this initiator to log out",
			2: "the target announced that it will drop this connection",
			3: "the target announced that it will drop all connections of the session",
		}[event]
		err := c.connErr(fmt.Errorf("%s (iSCSI asynchronous event %d)", why, event))
		if c.draining != nil || c.closing {
			return
		}
		c.draining = err
		c.cfg.Logf("iscsi: %s: %s; commands in flight will be retried on a new login", c.addr, why)
		go func() {
			if event == 1 {
				ctx, cancel := context.WithTimeout(context.Background(), c.cfg.Timeout)
				lerr := c.logoutDraining(ctx)
				cancel()
				if lerr != nil {
					c.cfg.Logf("iscsi: logging out of %s as asked: %v", c.addr, lerr)
				}
			}
			c.fail(err)
		}()
	case 4:
		c.cfg.Logf("iscsi: %s asked to renegotiate parameters; this initiator keeps the current ones", c.addr)
	default:
		c.cfg.Logf("iscsi: %s sent asynchronous event %d (code %d); ignored", c.addr, event, p.bhs[37])
	}
}

// logoutDraining logs out after the target asked for it. It does not mark
// the connection as closing, so the commands still in flight end with the
// retryable draining error.
func (c *conn) logoutDraining(ctx context.Context) error {
	t := newTask(nil)
	err := c.send(ctx, t, true, func(p *pdu, itt, cmdSN, exp uint32) {
		p.bhs[0] = flagImmediate | opLogoutReq
		p.bhs[1] = flagFinal
		p.put32(16, itt)
		p.put32(24, cmdSN)
		p.put32(28, exp)
	})
	if err == nil {
		err = c.wait(ctx, t, "the logout request")
	}
	return err
}

func rejectReason(r byte) string {
	names := map[byte]string{
		0x02: "data digest error",
		0x03: "SNACK reject",
		0x04: "protocol error",
		0x05: "command not supported",
		0x06: "immediate command rejected",
		0x07: "task in progress",
		0x08: "invalid data ack",
		0x09: "invalid PDU field",
		0x0a: "out of resources",
		0x0b: "negotiation reset",
		0x0c: "waiting for logout",
	}
	if n, ok := names[r]; ok {
		return fmt.Sprintf("%s (reason 0x%02x)", n, r)
	}
	return fmt.Sprintf("reason 0x%02x", r)
}
