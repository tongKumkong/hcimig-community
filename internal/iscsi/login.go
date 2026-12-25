package iscsi

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Config says where and how to log in.
type Config struct {
	// Portal is host:port of the portal used for discovery and login. The
	// port is 3260 when it is left out.
	Portal string
	// InitiatorName is our iSCSI name (iqn....). The target must allow it.
	InitiatorName string
	// Target is the full target name. When it is empty, Dial runs
	// discovery and picks the one target whose name contains TargetHint.
	Target     string
	TargetHint string
	// Dial opens every TCP connection, also the ones to addresses a login
	// redirect names, so tests and tunnels can remap addresses here. The
	// default is a plain TCP dial.
	Dial func(ctx context.Context, addr string) (net.Conn, error)
	// Timeout bounds each login step and each command (default 30s). A
	// command that gets no answer in time ends the connection, and the
	// command is retried on a new login.
	Timeout time.Duration
	// Relogin is how long a session whose connection was lost keeps trying
	// to log in again, with growing pauses (default 3 minutes). A storage
	// cluster needs time to move a target to another controller: Nutanix
	// names 15 to 20 s for it. After that the session is over (LostError).
	Relogin time.Duration
	// QueueDepth is the number of commands in flight per session (default 8).
	QueueDepth int
	// KeepAlive is how long the connection may be idle before we send a
	// NOP-Out ping to check that the target is still there (default 15s;
	// negative turns the pings off).
	KeepAlive time.Duration
	// Logf receives progress and warnings. Nil discards them.
	Logf func(format string, args ...interface{})
}

const (
	defaultPort       = "3260"
	ourMaxRecvDSL     = 262144
	ourMaxBurst       = 16776192 // the largest value RFC 7143 allows
	ourFirstBurst     = 65536
	maxRedirects      = 5
	maxLoginExchanges = 16
)

// ErrCHAPRequired is wrapped by the error returned when the target refuses
// a login without authentication. CHAP is not implemented yet.
var ErrCHAPRequired = errors.New("the target requires CHAP authentication, which this initiator does not support yet")

var errSessionClosed = errors.New("iscsi: the session is closed")

func (c Config) normalized() (Config, error) {
	if strings.TrimSpace(c.Portal) == "" {
		return c, errors.New("iscsi: no portal address was given")
	}
	p, err := withDefaultPort(strings.TrimSpace(c.Portal))
	if err != nil {
		return c, err
	}
	c.Portal = p
	if strings.TrimSpace(c.InitiatorName) == "" {
		return c, errors.New("iscsi: no initiator name was given; set one such as iqn.2010-06.com.example:reader")
	}
	if c.Timeout <= 0 {
		c.Timeout = 30 * time.Second
	}
	if c.QueueDepth <= 0 {
		c.QueueDepth = 8
	}
	if c.Relogin <= 0 {
		c.Relogin = 3 * time.Minute
	}
	if c.KeepAlive == 0 {
		c.KeepAlive = 15 * time.Second
	}
	if c.Logf == nil {
		c.Logf = func(string, ...interface{}) {}
	}
	if c.Dial == nil {
		d := &net.Dialer{KeepAlive: 30 * time.Second}
		c.Dial = func(ctx context.Context, addr string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", addr)
		}
	}
	return c, nil
}

// withDefaultPort returns host:port, adding port 3260 when there is none.
// IPv6 addresses may come with or without brackets.
func withDefaultPort(a string) (string, error) {
	if a == "" {
		return "", errors.New("iscsi: empty address")
	}
	if h, p, err := net.SplitHostPort(a); err == nil {
		if p == "" {
			p = defaultPort
		}
		if h == "" {
			return "", fmt.Errorf("iscsi: the address %q has no host", a)
		}
		return net.JoinHostPort(h, p), nil
	}
	h := strings.TrimSuffix(strings.TrimPrefix(a, "["), "]")
	return net.JoinHostPort(h, defaultPort), nil
}

// parseTargetAddress turns a TargetAddress value ("host:port,tag", the port
// and the tag optional) into host:port.
func parseTargetAddress(v string) (string, error) {
	v = strings.TrimSpace(v)
	if i := strings.LastIndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	if v == "" {
		return "", errors.New("iscsi: the target sent an empty TargetAddress")
	}
	return withDefaultPort(v)
}

func newISID() [6]byte {
	var isid [6]byte
	if _, err := rand.Read(isid[1:4]); err != nil {
		// A fixed qualifier still works; the ISID only has to be stable
		// for this session.
		copy(isid[1:4], []byte{0x68, 0x63, 0x69})
	}
	isid[0] = 0x80 // type 10b: random
	return isid
}

// UnreachableError: a TCP connection to Addr could not be made. Redirected:
// Addr is where the portal sent the login, not the portal itself (on
// Nutanix, the controller VM that serves this volume group).
type UnreachableError struct {
	Addr       string
	Redirected bool
	Err        error
}

func (e *UnreachableError) Error() string {
	return fmt.Sprintf("iscsi: could not connect to %s: %v. Check the address and that this machine can reach its TCP port", e.Addr, e.Err)
}

func (e *UnreachableError) Unwrap() error { return e.Err }

// login logs in at the portal and follows redirects, at most maxRedirects.
func login(ctx context.Context, cfg *Config, isid [6]byte, discovery bool, target string) (*conn, error) {
	addr := cfg.Portal
	chain := []string{addr}
	for redirects := 0; ; redirects++ {
		c, redirect, err := loginOnce(ctx, cfg, addr, isid, discovery, target)
		if err != nil {
			var ue *UnreachableError
			if redirects > 0 && errors.As(err, &ue) {
				ue.Redirected = true
			}
			return nil, err
		}
		if redirect == "" {
			return c, nil
		}
		chain = append(chain, redirect)
		if redirects >= maxRedirects {
			return nil, fmt.Errorf("iscsi: the login was redirected %d times (%s); stopping to avoid a redirect loop. Check the portal address and the storage cluster's network settings", redirects+1, strings.Join(chain, " -> "))
		}
		cfg.Logf("iscsi: %s redirected the login to %s", addr, redirect)
		addr = redirect
	}
}

type loginConn struct {
	cfg       *Config
	ctx       context.Context
	nc        net.Conn
	br        *bufio.Reader
	addr      string
	isid      [6]byte
	cmdSN     uint32
	expStatSN uint32
	scratch   []byte
}

func (l *loginConn) deadline() {
	d := time.Now().Add(l.cfg.Timeout)
	if cd, ok := l.ctx.Deadline(); ok && cd.Before(d) {
		d = cd
	}
	_ = l.nc.SetDeadline(d)
}

// exchange sends one login request and returns the target's answer. When
// the target splits its text over several PDUs (C bit), the empty requests
// that fetch the rest are sent here and the text is joined.
func (l *loginConn) exchange(csg, nsg byte, kvs []kv) (pdu, []kv, error) {
	data := encodeText(kvs)
	if len(data) > 8192 {
		return pdu{}, nil, fmt.Errorf("our login text is %d bytes, more than the 8192 a target must accept", len(data))
	}
	var all []byte
	cont := false
	for {
		var p pdu
		p.bhs[0] = flagImmediate | opLoginReq
		p.bhs[1] = csg << 2
		if !cont {
			p.bhs[1] |= flagTransit | nsg
			p.data = data
		}
		copy(p.bhs[8:14], l.isid[:])
		p.put16(14, 0) // TSIH 0: a new session
		p.put32(16, 0) // ITT
		p.put32(24, l.cmdSN)
		p.put32(28, l.expStatSN)
		l.deadline()
		if _, err := l.nc.Write(p.marshal()); err != nil {
			return pdu{}, nil, l.ioErr("sending a login request", err)
		}
		r, err := readPDU(l.br, &l.scratch)
		if err != nil {
			return pdu{}, nil, l.ioErr("waiting for the login answer", err)
		}
		if r.opcode() != opLoginResp {
			return pdu{}, nil, fmt.Errorf("the target answered the login with an unexpected PDU (opcode 0x%02x)", r.opcode())
		}
		if r.bhs[3] != 0 {
			return pdu{}, nil, fmt.Errorf("the target speaks iSCSI version %d; only version 0 (RFC 7143) is supported", r.bhs[3])
		}
		l.expStatSN = r.u32(24) + 1
		all = append(all, r.data...)
		if len(all) > maxText {
			return pdu{}, nil, errors.New("the target's login text is larger than 16 MiB")
		}
		r.data = nil
		if r.flags()&flagContinue != 0 && r.bhs[36] == 0 {
			cont = true
			continue
		}
		out, err := decodeText(all)
		return r, out, err
	}
}

func (l *loginConn) ioErr(what string, err error) error {
	if l.ctx.Err() != nil {
		return l.ctx.Err()
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("%s: no answer within %s", what, l.cfg.Timeout)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// loginOnce logs in at one address. It returns either a connection in full
// feature phase or the address the target redirected us to.
func loginOnce(ctx context.Context, cfg *Config, addr string, isid [6]byte, discovery bool, target string) (*conn, string, error) {
	dctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	nc, err := cfg.Dial(dctx, addr)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", &UnreachableError{Addr: addr, Err: err}
	}
	ok := false
	// Cancelling ctx during the login unblocks the reads and writes.
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			_ = nc.SetDeadline(time.Unix(1, 0))
		case <-stop:
		}
	}()
	defer func() {
		close(stop)
		<-stopped
		if !ok {
			nc.Close()
		}
	}()

	l := &loginConn{cfg: cfg, ctx: ctx, nc: nc, br: bufio.NewReaderSize(nc, 64<<10), addr: addr, isid: isid, cmdSN: 1}
	kind := "Normal"
	if discovery {
		kind = "Discovery"
	}
	keys := []kv{{"InitiatorName", cfg.InitiatorName}, {"SessionType", kind}}
	if !discovery {
		keys = append(keys, kv{"TargetName", target})
	}
	keys = append(keys, kv{"AuthMethod", "None"})

	sent := map[string]bool{}
	p := params{maxBurst: 262144, firstBurst: 65536, targetRecvDSL: 8192}
	csg, nsg := byte(0), byte(1)
	var final pdu
	for step := 0; ; step++ {
		if step >= maxLoginExchanges {
			return nil, "", fmt.Errorf("iscsi: the login to %s did not finish after %d exchanges", addr, step)
		}
		for _, k := range keys {
			sent[k.key] = true
		}
		r, kvs, err := l.exchange(csg, nsg, keys)
		if err != nil {
			return nil, "", fmt.Errorf("iscsi: login to %s failed: %w", addr, err)
		}
		cls, det := r.bhs[36], r.bhs[37]
		if cls == 1 {
			ta, _ := lookup(kvs, "TargetAddress")
			if ta == "" {
				return nil, "", fmt.Errorf("iscsi: %s redirected the login (status 0x01%02x) without naming a new address", addr, det)
			}
			to, err := parseTargetAddress(ta)
			if err != nil {
				return nil, "", err
			}
			return nil, to, nil
		}
		if cls != 0 {
			return nil, "", loginStatusError(addr, cfg.InitiatorName, target, discovery, cls, det)
		}
		keys = nil
		for _, k := range kvs {
			ans, err := applyKey(&p, k, sent)
			if err != nil {
				return nil, "", fmt.Errorf("iscsi: login to %s failed: %w", addr, err)
			}
			if ans != nil {
				keys = append(keys, *ans)
			}
		}
		if r.flags()&flagTransit == 0 {
			continue // the target wants another exchange in this stage
		}
		next := r.bhs[1] & 0x03
		if next == 3 {
			if csg == 0 && !discovery {
				// Allowed, but then the operational keys keep their
				// defaults. Say so, as that is unusual.
				cfg.Logf("iscsi: %s skipped the operational negotiation; using the protocol defaults", addr)
			}
			final = r
			break
		}
		if next != 1 || csg != 0 {
			return nil, "", fmt.Errorf("iscsi: login to %s failed: the target moved to an unexpected login stage %d", addr, next)
		}
		csg, nsg = 1, 3
		keys = append(keys, operationalKeys(discovery)...)
	}

	_ = nc.SetDeadline(time.Time{})
	c := &conn{
		cfg:       cfg,
		nc:        nc,
		br:        l.br,
		addr:      addr,
		target:    target,
		tsih:      final.u16(14),
		p:         p,
		cmdSN:     final.u32(28),
		expCmdSN:  final.u32(28),
		maxCmdSN:  final.u32(32),
		expStatSN: l.expStatSN,
		tasks:     map[uint32]*task{},
		windowCh:  make(chan struct{}),
		done:      make(chan struct{}),
		lastRecv:  time.Now(),
	}
	ok = true
	c.start()
	return c, "", nil
}

func operationalKeys(discovery bool) []kv {
	keys := []kv{
		{"HeaderDigest", "None"},
		{"DataDigest", "None"},
		{"MaxRecvDataSegmentLength", strconv.Itoa(ourMaxRecvDSL)},
	}
	if discovery {
		return keys
	}
	return append(keys,
		kv{"MaxConnections", "1"},
		kv{"InitialR2T", "Yes"},
		kv{"ImmediateData", "No"},
		kv{"MaxBurstLength", strconv.Itoa(ourMaxBurst)},
		kv{"FirstBurstLength", strconv.Itoa(ourFirstBurst)},
		kv{"DefaultTime2Wait", "2"},
		kv{"DefaultTime2Retain", "0"},
		kv{"MaxOutstandingR2T", "1"},
		kv{"DataPDUInOrder", "Yes"},
		kv{"DataSequenceInOrder", "Yes"},
		kv{"ErrorRecoveryLevel", "0"},
	)
}

// ourValue is what we offer for an operational key, used to answer a key
// the target proposes before we did.
func ourValue(key string) (string, bool) {
	for _, k := range operationalKeys(false) {
		if k.key == key {
			return k.value, true
		}
	}
	return "", false
}

// applyKey takes one key from a login answer into p. It returns a pair to
// send back when the target proposed a key that we had not offered.
func applyKey(p *params, k kv, sent map[string]bool) (*kv, error) {
	v := k.value
	num := func() (int, bool) {
		n, err := strconv.Atoi(v)
		return n, err == nil && n > 0
	}
	switch k.key {
	case "AuthMethod":
		if v == "None" {
			return nil, nil
		}
		return nil, fmt.Errorf("%w (the target answered AuthMethod=%s)", ErrCHAPRequired, v)
	case "HeaderDigest", "DataDigest":
		if v == "None" || v == "Irrelevant" {
			return nil, nil
		}
		if !sent[k.key] {
			return &kv{k.key, "None"}, nil
		}
		return nil, fmt.Errorf("the target insists on %s=%s; this initiator supports only None", k.key, v)
	case "MaxRecvDataSegmentLength":
		if n, ok := num(); ok && n >= 512 && n <= 1<<24-1 {
			p.targetRecvDSL = n
		}
	case "MaxBurstLength":
		if n, ok := num(); ok && n >= 512 {
			if n > ourMaxBurst {
				n = ourMaxBurst
			}
			p.maxBurst = n
		}
		if !sent[k.key] {
			return &kv{k.key, strconv.Itoa(p.maxBurst)}, nil
		}
	case "FirstBurstLength":
		if n, ok := num(); ok && n >= 512 {
			p.firstBurst = n
		}
		if !sent[k.key] {
			return &kv{k.key, strconv.Itoa(ourFirstBurst)}, nil
		}
	case "ErrorRecoveryLevel":
		if !sent[k.key] {
			return &kv{k.key, "0"}, nil
		}
		if v != "0" {
			return nil, fmt.Errorf("the target insists on ErrorRecoveryLevel=%s; this initiator supports only 0", v)
		}
	case "MaxConnections", "InitialR2T", "ImmediateData", "DefaultTime2Wait", "DefaultTime2Retain",
		"MaxOutstandingR2T", "DataPDUInOrder", "DataSequenceInOrder":
		if !sent[k.key] {
			ours, _ := ourValue(k.key)
			return &kv{k.key, ours}, nil
		}
	case "TargetAlias":
		p.alias = v
	case "TargetPortalGroupTag":
		p.tpgt = v
	case "TargetAddress", "TargetName", "SessionType", "InitiatorName", "InitiatorAlias":
	default:
		if sent[k.key] || v == "NotUnderstood" || v == "Irrelevant" || v == "Reject" {
			return nil, nil
		}
		return &kv{k.key, "NotUnderstood"}, nil
	}
	return nil, nil
}

func loginStatusError(addr, initiator, target string, discovery bool, cls, det byte) error {
	what := "target " + target
	if discovery {
		what = "discovery"
	}
	code := uint16(cls)<<8 | uint16(det)
	var msg string
	switch code {
	case 0x0201:
		return fmt.Errorf("iscsi: %s refused the login to %s: authentication failed. This initiator logs in without authentication, so the target probably requires CHAP: %w", addr, what, ErrCHAPRequired)
	case 0x0202:
		msg = fmt.Sprintf("initiator %s is not allowed to use it. Allow this initiator name on the target (for a volume group: attach it as an external initiator) and try again", initiator)
	case 0x0203:
		msg = "the target does not exist on this portal. Check the target name, or run discovery to list the targets"
	case 0x0204:
		msg = "the target has been removed"
	case 0x0205:
		msg = "the target does not support iSCSI version 0"
	case 0x0206:
		msg = "the target has too many connections"
	case 0x0207:
		msg = "the target is missing a login parameter"
	case 0x0208:
		msg = "the target cannot add this connection to the session"
	case 0x0209:
		msg = "the target does not support this session type"
	case 0x020a:
		msg = "the session does not exist on the target"
	case 0x020b:
		msg = "the target found the login request invalid"
	case 0x0300:
		msg = "the target had an internal error. Try again; if it keeps failing, check the storage cluster's health"
	case 0x0301:
		msg = "the target service is unavailable. Try again later"
	case 0x0302:
		msg = "the target is out of resources. Try again later"
	default:
		msg = "unknown reason"
	}
	return fmt.Errorf("iscsi: %s refused the login to %s (status 0x%02x%02x): %s", addr, what, cls, det, msg)
}
