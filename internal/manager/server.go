package manager

import (
	"bytes"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/sockets"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

type parked struct {
	pc   *proto.Conn
	when time.Time
}

// Prepare loads the certificate so ManagerURL is valid without serving.
func (m *Manager) Prepare() error {
	_, _, err := m.loadCert()
	return err
}

// loadCert loads the certificate that every agent and boot image trusts, and
// makes it at the first start. It never replaces one silently: no installed
// agent accepts another. Files the system does not let the manager read end
// the start; files that are damaged are kept under another name and told.
func (m *Manager) loadCert() (tls.Certificate, string, error) {
	cf, kf := proto.CertFiles(m.cfg.DataDir)
	cb, cerr := os.ReadFile(cf)
	kb, kerr := os.ReadFile(kf)
	for _, err := range []error{cerr, kerr} {
		if err != nil && !os.IsNotExist(err) {
			return tls.Certificate{}, "", fmt.Errorf("the manager's certificate cannot be read: %v", err)
		}
	}
	if cerr == nil || kerr == nil {
		if _, bad := tls.X509KeyPair(cb, kb); bad != nil {
			stamp := time.Now().UTC().Format("20060102-150405")
			for _, p := range []string{cf, kf} {
				if err := os.Rename(p, p+".unreadable-"+stamp); err != nil && !os.IsNotExist(err) {
					return tls.Certificate{}, "", fmt.Errorf("the manager's certificate is damaged (%v) and cannot be put aside: %v", bad, err)
				}
			}
			m.mu.Lock()
			m.unreadable = append(m.unreadable, "the manager's certificate")
			m.mu.Unlock()
			m.tr.Event(trace.Error, "state.unreadable", fmt.Sprintf("the manager's certificate (manager.crt, manager.key) could not be used: %v. A new one was made: agents and boot images that trust the earlier one refuse this manager. The files were kept with the ending .unreadable-%s. Restore a backup of this manager, or put the two files back from a copy of the data disk, and restart it", bad, stamp), nil)
		}
	}
	cert, fp, err := proto.LoadOrCreateCert(m.cfg.DataDir)
	if err == nil {
		m.setCert(cert, fp)
	}
	return cert, fp, err
}

// Run serves the web console, the node API and the relay until it fails.
func (m *Manager) Run() error {
	cert, fp, err := m.loadCert()
	if err != nil {
		return err
	}
	rl, err := tls.Listen("tcp", fmt.Sprintf(":%d", m.cfg.RelayPort), proto.ServerTLS(cert))
	if err != nil {
		return fmt.Errorf("relay port: %v", err)
	}
	go func() {
		g := newPendingGate(relayPendingMax, relayPendingPerAddr)
		for {
			c, err := rl.Accept()
			if err != nil {
				return
			}
			addr := hostOf(c.RemoteAddr().String())
			if !g.enter(addr) {
				c.Close() // too many unfinished handshakes: the peer tries again
				continue
			}
			go m.relayConnThen(c, "raw", m.authTimeout, func() { g.leave(addr) })
		}
	}()
	go m.Scheduler()
	go m.watchReset(make(chan struct{}))
	m.applyWAN()

	srv := m.adminServer()
	m.logf("console  https://%s:%d   (certificate sha256 %s)", m.advertise(), m.cfg.HTTPPort, fp)
	m.logf("relay    %s", m.relayAddr())
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", m.cfg.HTTPPort))
	if err != nil {
		return err
	}
	tlsSide, plainSide := splitPort(ln, srv.ReadHeaderTimeout)
	go m.plainServer(srv.ReadHeaderTimeout, srv.ErrorLog).Serve(plainSide)
	return srv.ServeTLS(tlsSide, "", "")
}

// adminServer is that of the admin listener: the console certificate for browsers
// when one is set, the built-in one for every hcimig program (consolecert.go).
func (m *Manager) adminServer() *http.Server {
	return &http.Server{Handler: m.Handler(), TLSConfig: m.AdminTLS(),
		ReadHeaderTimeout: 20 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		ConnContext: withConn, ErrorLog: log.New(&adminErrLog{m: m}, "", 0)}
}

// setCert remembers the certificate (for the public listener and the pinned
// download commands).
func (m *Manager) setCert(cert tls.Certificate, fp string) {
	m.mu.Lock()
	m.fp, m.cert = fp, &cert
	if len(cert.Certificate) > 0 {
		m.spki = spkiOf(cert.Certificate[0])
	}
	m.syncImagePublic()
	m.mu.Unlock()
	m.ccMu.Lock()
	m.builtin = &cert
	m.ccMu.Unlock()
}

// Handler is the console, the admin API, the node API and the downloads.
func (m *Manager) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", m.hUI)
	mux.HandleFunc("/api/login", m.hLogin)
	mux.HandleFunc("/api/auth", m.hAuth)
	mux.HandleFunc("/api/setup", m.hSetup)
	mux.HandleFunc("/api/logout", m.admin(m.hLogout))
	mux.HandleFunc("/api/password", m.admin(m.hPassword))
	mux.HandleFunc("/api/tls", m.admin(m.hTLS))
	mux.HandleFunc("/api/state", m.admin(m.hState))
	mux.HandleFunc("/api/events", m.admin(m.hEvents))
	mux.HandleFunc("/api/jobs", m.admin(m.hJobs))
	mux.HandleFunc("/api/jobs/", m.admin(m.hJobAction))
	mux.HandleFunc("/api/destinations", m.admin(m.hDestinations))
	mux.HandleFunc("/api/destinations/", m.admin(m.hDestination))
	mux.HandleFunc("/api/nodes/", m.admin(m.hNodeDelete))
	mux.HandleFunc("/api/nodes", m.admin(m.hNodes))
	mux.HandleFunc("/api/enroll", m.admin(m.hEnrollInfo))
	mux.HandleFunc("/api/enroll/renew", m.admin(m.hEnrollRenew))
	mux.HandleFunc("/api/connections", m.admin(m.hConnections))
	mux.HandleFunc("/api/me", m.admin(m.hMe))
	mux.HandleFunc("/api/me/password", m.admin(m.hMePassword))
	mux.HandleFunc("/api/me/second-factor", m.admin(m.hMeFactor))
	mux.HandleFunc("/api/capabilities", m.admin(m.hCapabilities))
	mux.HandleFunc("/api/manager/network", m.admin(m.hNetwork))
	mux.HandleFunc("/api/manager/network/confirm", m.admin(m.hNetwork))
	mux.HandleFunc("/api/manager/address", m.admin(m.hAddress))
	mux.HandleFunc("/api/accounts", m.admin(m.hAccounts))
	mux.HandleFunc("/api/accounts/", m.admin(m.hAccounts))
	mux.HandleFunc("/api/archive", m.admin(m.hArchive))
	mux.HandleFunc("/api/archive/run", m.admin(m.hArchive))
	mux.HandleFunc("/api/backup", m.admin(m.hBackup))
	mux.HandleFunc("/api/restore", m.admin(m.hRestore))
	mux.HandleFunc("/api/connections/", m.admin(m.hConnection))
	mux.HandleFunc("/api/wan", m.admin(m.hWAN))
	mux.HandleFunc("/api/manager", m.admin(m.hManager))
	mux.HandleFunc("/api/audit", m.admin(m.hAudit))
	mux.HandleFunc("/api/machines", m.admin(m.hMachines))
	mux.HandleFunc("/api/machines/act", m.admin(m.hMachinesAct))
	mux.HandleFunc("/api/machines/act/", m.admin(m.hActOp))
	mux.HandleFunc("/api/mappings", m.admin(m.hMappings))
	mux.HandleFunc("/api/waves", m.admin(m.hWaves))
	mux.HandleFunc("/api/waves/", m.admin(m.hWaves))
	mux.HandleFunc("/api/app-groups", m.admin(m.hAppGroups))
	mux.HandleFunc("/api/app-groups/", m.admin(m.hAppGroups))
	mux.HandleFunc("/api/mappings/resolve", m.admin(m.hResolve))
	mux.HandleFunc("/api/mappings/networks", m.admin(m.hMappingNets))
	mux.HandleFunc("/api/jobs/batch", m.admin(m.hBatch))
	mux.HandleFunc("/api/jobs/batch/", m.admin(m.hBatch))
	mux.HandleFunc("/api/plans", m.admin(m.hPlans))
	mux.HandleFunc("/api/plans/", m.admin(m.hPlans))
	mux.HandleFunc("/api/summary", m.admin(m.hSummary))
	mux.HandleFunc("/api/options", m.admin(m.hOptions))
	mux.HandleFunc("/api/times", m.admin(m.hTimes))
	mux.HandleFunc("/api/times/ask", m.admin(m.hTimesAsk))
	mux.HandleFunc("/api/wan/codes", m.admin(m.hWANCodes))
	mux.HandleFunc("/api/wan/codes/", m.admin(m.hWANCodes))
	mux.HandleFunc("/api/node/register", m.hRegisterOn(false))
	mux.HandleFunc("/api/tools-report", m.hToolsReport)
	mux.HandleFunc("/api/node/child-code", m.hChildCode)
	mux.HandleFunc("/api/node/poll", m.hPoll)
	mux.HandleFunc("/api/node/report", m.hReport)
	mux.HandleFunc("/api/node/install", m.hNodeInstall)
	mux.HandleFunc("/api/node/logs", m.hNodeLogs)
	mux.HandleFunc(ToolsPath, m.hNodeTools)
	mux.HandleFunc("/api/node/role", m.hRoleOn(false))
	mux.HandleFunc("/api/node/look", m.hNodeLook)
	mux.HandleFunc("/dl/site.iso", m.admin(m.hSiteISO))
	mux.HandleFunc("/dl/auto", m.hAutoDownload)
	mux.HandleFunc("/dl/", m.hDownload)
	mux.HandleFunc("/api/bundle", m.admin(m.hManagerBundle))
	mux.HandleFunc("/api/migration-report", m.admin(m.hMigrationReport))
	mux.HandleFunc("/api/migration-report/open", m.admin(m.hReportOpen))
	mux.HandleFunc("/api/migration-report/marks", m.admin(m.hReportMarks))
	mux.HandleFunc("/api/report-settings", m.admin(m.hReportSettings))
	mux.HandleFunc("/api/notifications", m.admin(m.hNotifications))
	mux.HandleFunc("/api/notifications/", m.admin(m.hNotifications))
	mux.HandleFunc("/api/hooks", m.admin(m.hHooks))
	mux.HandleFunc("/api/hooks/", m.admin(m.hHooks))
	return withNow(mux)
}

// ---------------------------------------------------------------------------
// Relay: a receiver parks a connection here; a sender for the same job is
// spliced onto it. Both authenticate to the manager with the job token,
// which joins only the new VM bound to the job and the job's source while
// the job is not finished (jobtoken.go).

func (m *Manager) relayConn(c net.Conn, via string, hsTimeout time.Duration) {
	m.relayConnThen(c, via, hsTimeout, nil)
}

// relayConnThen is relayConn; handshaken (when set) is called as soon as
// the token handshake has ended, well or not.
func (m *Manager) relayConnThen(c net.Conn, via string, hsTimeout time.Duration, handshaken func()) {
	pc := proto.NewConn(c)
	var tok string
	role, job, err := proto.ServerHandshakeWithin(pc, m.fp, func(role, job string) (string, bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		t, ok := m.relayToken(job, role)
		tok = t
		return t, ok
	}, hsTimeout)
	if handshaken != nil {
		handshaken()
	}
	// still: the token proved is still the job's (it is renewed when the
	// new VM is replaced, perhaps while this connection was handshaking or
	// waiting). m.mu held.
	still := func() bool {
		t, ok := m.relayToken(job, role)
		return ok && t == tok
	}
	if err != nil {
		f := trace.F{"remote": c.RemoteAddr().String(), "via": via}
		if via == "public" {
			m.refuse(c.RemoteAddr().String(), "relay-handshake", fmt.Sprintf("relay: refused a connection from %s: %v", c.RemoteAddr(), err), f)
		} else {
			m.tr.Event(trace.Warn, "relay", fmt.Sprintf("relay: refused a connection from %s: %v", c.RemoteAddr(), err), f)
		}
		c.Close()
		return
	}
	lt := m.tr.With(job, m.passOf(job))
	if role == proto.RoleReceiver {
		m.mu.Lock()
		if !still() {
			m.mu.Unlock()
			lt.Event(trace.Warn, "relay", fmt.Sprintf("relay: refused a destination VM at %s: the job's token was renewed while it connected", c.RemoteAddr()), trace.F{"receiver_addr": c.RemoteAddr().String(), "via": via})
			c.Close()
			return
		}
		if old := m.parked[job]; old != nil {
			old.pc.Close()
		}
		m.parked[job] = &parked{pc: pc, when: time.Now()}
		m.mu.Unlock()
		lt.Event(trace.Debug, "relay", fmt.Sprintf("relay: destination VM %s is waiting for a sender", c.RemoteAddr()), trace.F{"receiver_addr": c.RemoteAddr().String(), "via": via})
		return // the connection stays open, owned by the parked map
	}
	// What the sender is here for is read before it takes the connection of the
	// new VM: a copy that nobody ordered does not get that far (notordered.go).
	c.SetReadDeadline(time.Now().Add(relayIdle))
	typ, hello, err := pc.ReadFrame(nil)
	c.SetReadDeadline(time.Time{})
	if err != nil {
		lt.Event(trace.Debug, "relay", fmt.Sprintf("relay: sender %s left before it said what it sends: %v", c.RemoteAddr(), err), trace.F{"sender_addr": c.RemoteAddr().String(), "via": via})
		c.Close()
		return
	}
	var r *parked
	var how proto.Manner
	for i := 0; i < 40 && r == nil; i++ {
		m.mu.Lock()
		if !still() {
			m.mu.Unlock()
			lt.Event(trace.Warn, "relay", fmt.Sprintf("relay: refused a sender at %s: the job's token was renewed or the job ended while it waited", c.RemoteAddr()), trace.F{"sender_addr": c.RemoteAddr().String(), "via": via})
			c.Close()
			return
		}
		if why := m.mayCopy(m.Jobs[job], hello, c.RemoteAddr().String()); why != nil {
			m.mu.Unlock()
			pc.WriteJSON(transfer.Msg{Op: "error", Error: why.Error()})
			pc.DrainPeer(10 * time.Second) // until it has read that
			c.Close()
			return
		}
		if r = m.parked[job]; r != nil {
			how = relayShares(m.takesAll(m.Jobs[job]), hello)
			delete(m.parked, job)
		}
		m.mu.Unlock()
		if r == nil {
			time.Sleep(500 * time.Millisecond)
		}
	}
	if r == nil {
		lt.Event(trace.Warn, "relay", fmt.Sprintf("relay: sender %s arrived but no destination VM was waiting for 20 s; is it booted and online?", c.RemoteAddr()),
			trace.F{"sender_addr": c.RemoteAddr().String(), "via": via})
		c.Close()
		return
	}
	sp := lt.Step("relay", trace.F{"sender_addr": c.RemoteAddr().String(), "receiver_addr": r.pc.RemoteAddr().String(), "via": via})
	m.logf("relay: job %s sender %s <-> receiver %s", job, c.RemoteAddr(), r.pc.RemoteAddr())
	r.pc.ShareLine(how, 0)
	over := make(chan struct{})
	go func() {
		// The sender goes another way when Times and speed say so; this end of its
		// way does then too.
		t := time.NewTicker(relayLook)
		defer t.Stop()
		for !saysFinal(hello) { // that one keeps to what it began with
			select {
			case <-over:
				return
			case <-t.C:
			}
			m.mu.Lock()
			now := relayShares(m.takesAll(m.Jobs[job]), hello)
			m.mu.Unlock()
			if now != how {
				how = now
				r.pc.ShareLine(how, 0)
			}
		}
	}()
	r.pc.WriteFrame(typ, hello) // when that fails, the copying below ends at once
	fwd, back, why := splice(pc, r.pc, relayIdle, func(said string) { sp.Event(trace.Debug, said, nil) })
	close(over)
	if l := r.pc.LineShare(); l.Gave > 0 {
		sp.Set("gave_way_s", int64(l.Gave.Seconds()))
	}
	sp.Set("bytes_to_receiver", fwd)
	sp.Set("bytes_to_sender", back)
	sp.Set("ended_by", why)
	sp.EndMsg(nil, fmt.Sprintf("relay session closed after %s (%s): %s to the destination VM, %s back", sp.Elapsed().Round(time.Second), why, humanBytes(fwd), humanBytes(back)))
}

// relayLook: how often the relay looks whether a copy goes another way now.
const relayLook = 5 * time.Second

// relayShares: how a copy that begins with hello shares the link from here to
// the new VM, which can be the narrow one. The sender does the same on its way to
// here. full: nobody else comes first (takesAll).
func relayShares(full bool, hello []byte) proto.Manner {
	switch {
	case full:
		return proto.TakeAll
	case saysFinal(hello):
		return proto.GiveHalf
	}
	return proto.GiveWay
}

// saysFinal: the copy that begins with hello is a final one.
func saysFinal(hello []byte) bool {
	var h struct {
		Final bool `json:"final"`
	}
	json.Unmarshal(hello, &h)
	return h.Final
}

// relayPendingMax, relayPendingPerAddr: how many connections to the relay
// port may be in their token handshake at once, in all and from one
// address. A handshake takes milliseconds, so these are reached only by a
// flood of connections that never prove a token; a peer turned away tries
// again (the new VM after 5 s, the source with its retries).
var relayPendingMax, relayPendingPerAddr = 1024, 128

// pendingGate counts unfinished handshakes, in all and per address.
type pendingGate struct {
	mu        sync.Mutex
	max, each int
	all       int
	by        map[string]int
}

func newPendingGate(max, each int) *pendingGate {
	return &pendingGate{max: max, each: each, by: map[string]int{}}
}

func (g *pendingGate) enter(addr string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.all >= g.max || g.by[addr] >= g.each {
		return false
	}
	g.all++
	g.by[addr]++
	return true
}

func (g *pendingGate) leave(addr string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.all--
	if g.by[addr]--; g.by[addr] <= 0 {
		delete(g.by, addr)
	}
}

// relayIdle: a relay pair with no byte in either direction for this long is
// closed (the ends ping every 15 s; older ends may be silent while the guest
// is adapted, hence the margin).
var relayIdle = 15 * time.Minute

// splice copies both ways until either side ends, then closes both at once.
// It returns the bytes each way and which side ended first. The way to the
// receiver is looked after like a source's own connection (proto.LinkTuner);
// said is told what was changed.
func splice(snd, rcv *proto.Conn, idle time.Duration, said func(string)) (fwd, back int64, why string) {
	type res struct {
		n   int64
		dir string
	}
	done := make(chan res, 2)
	var last int64 = time.Now().UnixNano()
	var sending int64 // nanoseconds spent in writing to the receiver
	cp := func(dst net.Conn, src io.Reader, dir string) {
		var n int64
		buf := make([]byte, 64<<10)
		for {
			k, err := src.Read(buf)
			if k > 0 {
				t0 := time.Now()
				atomic.StoreInt64(&last, t0.UnixNano())
				if _, werr := dst.Write(buf[:k]); werr != nil {
					break
				}
				if dir == "sender" {
					atomic.AddInt64(&sending, int64(time.Since(t0)))
				}
				n += int64(k)
			}
			if err != nil {
				break
			}
		}
		done <- res{n, dir}
	}
	go cp(rcv.Raw(), snd.Buffered(), "sender")
	go cp(snd.Raw(), rcv.Buffered(), "receiver")
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(idle / 10)
		defer t.Stop()
		link, look := rcv.LinkTuner(), time.NewTicker(2*time.Second)
		defer look.Stop()
		for {
			select {
			case <-stop:
				return
			case <-look.C:
				if s := link.Step(time.Duration(atomic.LoadInt64(&sending)) - rcv.LineShare().Turn); s != "" { // not what it was held back
					said(s)
				}
			case <-t.C:
				if time.Since(time.Unix(0, atomic.LoadInt64(&last))) > idle {
					snd.Close()
					rcv.Close()
					return
				}
			}
		}
	}()
	first := <-done
	snd.Close()
	rcv.Close()
	second := <-done
	close(stop)
	for _, r := range []res{first, second} {
		if r.dir == "sender" {
			fwd = r.n
		} else {
			back = r.n
		}
	}
	why = "the " + first.dir + " side closed"
	return
}

// reapParked closes receivers that waited at the relay longer than maxPark
// (a half-open pair is bounded; a live receiver simply parks again). m.mu held.
func (m *Manager) reapParked() {
	for job, p := range m.parked {
		if time.Since(p.when) > m.maxPark {
			p.pc.Close()
			delete(m.parked, job)
			m.tr.With(job, 0).Event(trace.Debug, "relay", fmt.Sprintf("relay: destination VM %s waited %s without a sender; closed (it parks again)", p.pc.RemoteAddr(), m.maxPark),
				trace.F{"receiver_addr": p.pc.RemoteAddr().String()})
		}
	}
}

// passOf returns the current pass number of a job (0 if unknown).
func (m *Manager) passOf(job string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.Jobs[job]; j != nil {
		return j.PassNo
	}
	return 0
}

// ---------------------------------------------------------------------------
// HTTP helpers

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	if packed(w) {
		var b bytes.Buffer
		json.NewEncoder(&b).Encode(v)
		writeEncoded(w, code, b.Bytes())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// wrongMethod answers 405 with a sentence that names the method or methods
// the call takes ("GET", "GET or POST"), and the same in Allow.
func wrongMethod(w http.ResponseWriter, takes string) {
	w.Header().Set("Allow", strings.ReplaceAll(takes, " or ", ", "))
	fail(w, http.StatusMethodNotAllowed, fmt.Errorf("this call takes %s only", takes))
}

// noSuchCall answers 404 for a path under a known call that names nothing
// the manager has (an unknown sub-path or action), with a sentence.
func noSuchCall(w http.ResponseWriter, r *http.Request, has string) {
	msg := "there is no call " + r.URL.Path
	if has != "" {
		msg += ": " + has
	}
	fail(w, http.StatusNotFound, errors.New(msg))
}

// andList says names as a sentence does: "a, b and c".
func andList(l []string) string {
	if len(l) < 2 {
		return strings.Join(l, "")
	}
	return strings.Join(l[:len(l)-1], ", ") + " and " + l[len(l)-1]
}

// Refusals with a status of their own, whatever handler gives them: what
// the request names is not there (404), exists already (409), or lies
// outside the caller's account (403). The text is the error's own.
type notFoundErr struct{ error }
type existsErr struct{ error }
type scopeErr struct{ error }

func (e notFoundErr) Unwrap() error { return e.error }
func (e existsErr) Unwrap() error   { return e.error }
func (e scopeErr) Unwrap() error    { return e.error }

// statusOf: the status for a refusal, def when it has none of its own.
func statusOf(err error, def int) int {
	var nf notFoundErr
	var ex existsErr
	var sc scopeErr
	switch {
	case errors.As(err, &sc):
		return http.StatusForbidden
	case errors.As(err, &nf), errors.Is(err, errNoSuchJob), errors.Is(err, errNoSuchDest):
		return http.StatusNotFound
	case errors.As(err, &ex):
		return http.StatusConflict
	}
	return def
}

// lockedJSON encodes v while m.mu is held: v may point into the live state,
// which must not be read after the lock is let go.
func lockedJSON(v interface{}) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func eq(a, b string) bool { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// isAdmin: a browser session (auth.go), or the admin token as a Bearer
// token (hcimig ctl, scripts).
func (m *Manager) isAdmin(r *http.Request) bool {
	if m.validSession(sessionOf(r)) {
		return true
	}
	a := r.Header.Get("Authorization")
	return strings.HasPrefix(a, "Bearer ") && eq(strings.TrimPrefix(a, "Bearer "), m.adminToken())
}

// statusWriter remembers the status code for the access log.
type statusWriter struct {
	http.ResponseWriter
	code int
	n    int64
	// errBody: the start of a refused call's answer ({"error": "..."}),
	// for the audit record.
	errBody []byte
	pack    bool // the caller takes the answer packed (pack.go)
}

func (s *statusWriter) WriteHeader(c int) { s.code = c; s.ResponseWriter.WriteHeader(c) }
func (s *statusWriter) Write(b []byte) (int, error) {
	if s.code == 0 {
		s.code = 200
	}
	if room := 2048 - len(s.errBody); s.code >= 400 && room > 0 {
		k := len(b)
		if k > room {
			k = room
		}
		s.errBody = append(s.errBody, b[:k]...)
	}
	n, err := s.ResponseWriter.Write(b)
	s.n += int64(n)
	return n, err
}

// why: what a refused call was answered with, "" for another.
func (s *statusWriter) why() string {
	var e struct {
		Error string `json:"error"`
	}
	if s.code < 400 || json.Unmarshal(s.errBody, &e) != nil {
		return ""
	}
	return truncRunes(e.Error, 400)
}

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// quietReadUnder: a successful read faster than this leaves no log line.
const quietReadUnder = time.Second

// accessLog records an admin API request: method, path (no query values),
// status, duration, remote address. Never tokens or bodies. Requests that
// change something are info (who/what/when); reads are debug, and only
// the slow or refused ones are kept.
func (m *Manager) accessLog(r *http.Request, code int, n int64, d time.Duration, why string) {
	if code == 0 {
		code = 200
	}
	lvl := trace.Debug
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		lvl = trace.Info
	}
	// A read that went well and fast is not written down: an open console
	// asks every few seconds, and at a site (2026-12-09) those lines were
	// 5,000 of the 6,500 events in the manager's log. Slow reads, refused
	// ones and everything that changes something stay.
	if lvl == trace.Debug && code < 400 && d < quietReadUnder {
		return
	}
	if code >= 400 {
		lvl = trace.Warn
	}
	q := []string{}
	for k := range r.URL.Query() {
		q = append(q, k)
	}
	f := trace.F{"method": r.Method, "path": r.URL.Path, "status": code, "dur_ms": d.Milliseconds(), "remote": r.RemoteAddr, "bytes": n}
	if len(q) > 0 {
		f["query_keys"] = q
	}
	if a := r.URL.Query().Get("arg"); a != "" && strings.HasPrefix(r.URL.Path, "/api/jobs/") {
		f["arg"] = a
	}
	lt := m.tr
	// State-changing requests on a job also go to the job's trail.
	order := ""
	if r.Method != http.MethodGet && r.Method != http.MethodHead && strings.HasPrefix(r.URL.Path, "/api/jobs/") {
		if p := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/"); len(p) == 2 {
			lt, order = m.tr.With(p[0], m.passOf(p[0])), p[1]
		}
	}
	// Who: the account that signed in (round 10: it said "admin" for all);
	// "unknown" before sign-in.
	who := "unknown"
	if ri := reqOf(r); ri != nil && ri.actor != "" {
		who = ri.actor
	}
	f["actor"] = who
	msg := fmt.Sprintf("%s %s %s -> %d (%dms) from %s", who, r.Method, r.URL.Path, code, d.Milliseconds(), r.RemoteAddr)
	if order != "" && why != "" { // in a machine's record: which order, and why not
		msg = fmt.Sprintf("an order of %s was refused (%s): %s", who, order, why)
	}
	lt.Log(trace.Event{Level: lvl, Step: "api", Msg: msg, F: f})
}

func (m *Manager) admin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ri := m.whoami(r)
		if ri == nil {
			m.accessLog(r, http.StatusUnauthorized, 0, time.Since(start), "")
			fail(w, http.StatusUnauthorized, errors.New("sign in with the admin token"))
			return
		}
		r = withReq(r, ri)
		if ri.setup && !whileSetup(r) {
			m.accessLog(r, http.StatusForbidden, 0, time.Since(start), "")
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "second_factor_setup", "error": "this manager asks for a second factor: set it up first (POST /api/me/second-factor)"})
			return
		}
		if err := m.allowed(ri, r); err != nil {
			code := http.StatusForbidden
			if err == errNotFound {
				code = http.StatusNotFound
			}
			if r.Method != http.MethodGet {
				m.auditResult(r, "refused", r.URL.Path, err.Error(), trace.F{"method": r.Method})
			}
			m.accessLog(r, code, 0, time.Since(start), "")
			fail(w, code, err)
			return
		}
		// Changes must come from our own page or an API client, not from a
		// form on another site.
		if r.Method != http.MethodGet && r.Header.Get("X-Hcimig") == "" {
			m.accessLog(r, http.StatusForbidden, 0, time.Since(start), "")
			fail(w, http.StatusForbidden, errors.New("missing X-Hcimig header"))
			return
		}
		sw := &statusWriter{ResponseWriter: w, pack: packs(r)}
		h(sw, r)
		if r.Method != http.MethodGet && !ri.audited {
			// Every change is in the audit record, also those whose
			// handler writes none: named for what it is, with its answer
			// (never the body). auditnames.go.
			m.auditFallback(r, ri, sw)
		}
		if r.URL.Path != "/api/state" && r.URL.Path != "/api/events" || sw.code >= 400 {
			m.accessLog(r, sw.code, sw.n, time.Since(start), sw.why())
		}
		if r.Method != http.MethodGet {
			atomic.StoreInt32(&m.mc.stale, 1) // lists show it at once
			m.nudge()                         // open consoles see the result of a change at once
		}
	}
}

func (m *Manager) hState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	q := r.URL.Query()
	if a := acctOf(r); a != nil && a.Role != RoleAdmin {
		// Only the shell, held to its scope (allowed, scopedshell.go).
		writeEncoded(w, 200, append(m.scopedShell(a), '\n'))
		return
	}
	b := m.view(stateOpts{slim: q.Get("slim") == "1", noJobs: q.Get("jobs") == "0", ids: splitIDs(q.Get("ids"))})
	writeEncoded(w, 200, append(b, '\n'))
}

// askedJob is what a request may say of a new migration (POST /api/jobs in the API
// reference); nothing else of it is taken. A test holds it against that list: from
// 24 to 26 December 2026 the choice of network cards was read there and not here, so
// the console and ctl asked for it and every new VM got all the cards.
func askedJob(j *Job) *Job {
	return &Job{
		Name: j.Name, AppGroup: j.AppGroup, AppTier: j.AppTier, SourceNode: j.SourceNode, Disks: j.Disks, Cards: j.Cards, EmptyDisks: j.EmptyDisks, RaidAsIs: j.RaidAsIs,
		Destination: j.Destination, Params: j.Params, Path: j.Path, IntervalMin: j.IntervalMin, KeepMAC: j.KeepMAC, KeepUUID: j.KeepUUID, Freeze: j.Freeze,
		ShutdownSrc: j.ShutdownSrc, SourceAfter: j.SourceAfter, StartDest: j.StartDest, OffStaysOff: j.OffStaysOff, LimitMbps: j.LimitMbps, Times: j.Times, FirstCopyAt: j.FirstCopyAt, NoCompress: j.NoCompress,
		KeepAgent: j.KeepAgent, AutoStart: j.AutoStart, Target: j.Target, Wave: j.Wave,
	}
}

func (m *Manager) hJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var j Job
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&j); err != nil {
		fail(w, 400, err)
		return
	}
	if err := m.groupArgAllowed(acctOf(r), j.AppGroup); err != nil {
		fail(w, 403, err)
		return
	}
	// A source read through its platform: its reader looks at the VM now,
	// so that the job has every disk added since its last look.
	seen := m.freshLook(j.SourceNode)
	ask := askedJob(&j)
	ask.acct, ask.Account, ask.zone = acctOf(r), actorAccount(r), reqZone(r)
	nj, err := m.CreateJob(ask)
	if err != nil {
		m.auditResult(r, "job.create", j.SourceNode, err.Error(), trace.F{"destination": j.Destination})
		fail(w, statusOf(err, 400), err) // 403 outside the account's scope, 409 a source that has a job
		return
	}
	if seen != "" {
		m.mu.Lock()
		if m.Jobs[nj.ID] == nj {
			nj.logStep(trace.Info, "inventory", "", seen, trace.F{"node_id": nj.SourceNode})
			m.save()
		}
		m.mu.Unlock()
	}
	m.audit(r, "job.create", nj.ID, trace.F{"source_node": nj.SourceNode, "destination": nj.Destination, "name": nj.Name, "target": nj.Target, "wave": nj.Wave})
	m.Flush() // a person's order is on disk before it is confirmed
	// What was said at creation (the pre-check's notes, "this source was
	// migrated before") goes back with the id: the command line prints it
	// (on release 72 it printed the id only: the lines were not in the answer).
	m.mu.Lock()
	said := append([]string(nil), nj.Log...)
	m.mu.Unlock()
	writeJSON(w, 200, map[string]interface{}{"id": nj.ID, "log": said})
}

// jobNodes: the source and the receiver of a job. m.mu held.
func (m *Manager) jobNodes(j *Job) []jobNodeRow {
	out := []jobNodeRow{}
	for _, id := range []string{j.SourceNode, j.Receiver} {
		if n := m.Nodes[id]; id != "" && n != nil {
			row := m.nodeRowOf(n)
			row.IPs = n.IPs
			if len(n.MACs) > 0 {
				row.MACs = n.MACs
			}
			out = append(out, jobNodeRow{nodeRow: row, Machine: n.Machine, Status: n.Status, WAN: n.WAN, Service: n.Service, Knows: n.Knows, AgentFiles: n.AgentFiles, Updating: n.Updating, Removal: n.Removal,
				UninstallCommand: ManualCommand(n.AgentFiles), SetBack: n.SetBack, SignedIn: n.SignedIn, OpenFiles: n.OpenFiles, Power: n.Power, Rest: n.Rest,
				ClockOffMS: n.ClockOffMS, ClockAt: n.ClockAt})
		}
	}
	return out
}

// jobNodeRow: a job's own node in GET /api/jobs/{id}: the /api/nodes row
// plus all that the machine page reads of it. The console has the node from
// nowhere else: with less, the page said of every agent that it was too old to
// be removed, and its Cut over dialog offered no services of a Linux machine to
// stop.
type jobNodeRow struct {
	nodeRow
	Machine          *inventory.Machine    `json:"machine,omitempty"`
	Status           json.RawMessage       `json:"status,omitempty"`
	WAN              bool                  `json:"wan,omitempty"`
	Service          bool                  `json:"service,omitempty"`
	Knows            []string              `json:"knows,omitempty"`
	AgentFiles       *inventory.AgentFiles `json:"agent_files,omitempty"`
	Updating         *AgentUpdate          `json:"updating,omitempty"`
	Removal          *Removal              `json:"removal,omitempty"`
	UninstallCommand string                `json:"uninstall_command,omitempty"`
	SetBack          *SetBack              `json:"set_back,omitempty"`
	SignedIn         *NodePeople           `json:"signed_in,omitempty"`
	OpenFiles        *OpenFiles            `json:"open_files,omitempty"`
	Power            string                `json:"power,omitempty"`
	Rest             *time.Time            `json:"reader_ended,omitempty"`
	ClockOffMS       int64                 `json:"clock_off_ms,omitempty"`
	ClockAt          *time.Time            `json:"clock_at,omitempty"`
}

// jobActions: the names POST /api/jobs/{id}/{action} takes, each one a
// case of Action (a test holds the two together).
var jobActions = []string{"sync", "cutover", "provision", "resume", "start", "stop", "stop-retry", "handover", "start-anyway", "set-wave", "set-app-group",
	"pause", "takeover", "remove-half-made", "tidy-source", "reimage", "test-start", "accept-role", "accept-live", "accept-stay-behind", "accept-address", "accept-clock", "test-end", "source-take", "claim-take", "claim-keep", "claim-recreate", "bind",
	"verify", "reset-tracking", "update-agent", "cutover-at", "interval", "source-after", "settings", "rename", "virtio", "accept-unreadable", "change-record", "boot", "source-off", "cut-power", "old-off",
	"start-vm", "connect-cards", "start-from-copy", "see-why", "see-why-end", "mark-checked", "go-back", "delete"}

func (m *Manager) hJobAction(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/")
	if len(parts) == 2 && parts[1] == "target" {
		m.hJobTarget(w, r, parts[0])
		return
	}
	if len(parts) == 2 && parts[1] == "addresses" {
		m.hJobAddresses(w, r, parts[0])
		return
	}
	if len(parts) == 2 && parts[1] == "cutover-check" && r.Method == http.MethodGet {
		m.hCutoverCheck(w, r, parts[0])
		return
	}
	if len(parts) == 2 && parts[1] == "cutover-time" && r.Method == http.MethodGet {
		m.hCutoverTime(w, r, false, func() ([]*Job, *Wave, error) {
			if j := m.Jobs[parts[0]]; j != nil {
				return []*Job{j}, nil, nil
			}
			return nil, nil, errNoSuchJob
		})
		return
	}
	if len(parts) == 1 && r.Method == http.MethodGet {
		// One job, whole (with its log and passes), without the state.
		m.mu.Lock()
		m.applyJobNotes()
		j := m.Jobs[parts[0]]
		var b json.RawMessage
		if j != nil {
			// Not its token: only its nodes use it, and they get it in
			// their commands.
			// The fields /api/state adds to a job, so the machine page
			// needs only this call.
			fs := ""
			if j.State == "failed" {
				fs = j.FailedStep
			}
			var ho *Handoff
			if r.URL.Query().Get("handoff") == "1" {
				ho = m.handoffOf(j)
			}
			ordered := m.orderViewOf(j)
			b = lockedJSON(struct {
				*Job
				Token      string           `json:"token,omitempty"`
				ToolsKey   *struct{}        `json:"tools_key,omitempty"` // the hashed tools report code: never shown, as in /api/state
				NoStartKey *struct{}        `json:"no_start_key,omitempty"`
				Hourly     *struct{}        `json:"hourly,omitempty"` // the same
				FailedStep string           `json:"failed_step,omitempty"`
				Adapting   bool             `json:"adapting,omitempty"`
				Forecast   *CutoverForecast `json:"cutover_forecast,omitempty"`
				LeftS      int64            `json:"left_s,omitempty"` // as in /api/state
				Log        []string         `json:"log,omitempty"`    // the whole log (the job keeps its end)
				passSummary
				// Nodes: the job's source and new VM as GET /api/nodes
				// lists them, so the machine page needs no other call.
				Nodes []jobNodeRow `json:"nodes"`
				// Handoff: the hand-off record (handoff.go), when the call
				// asks for it (?handoff=1). Only here: no list and no state
				// answer carries it, and the console's own calls for a job
				// (Today reads a few at sign-in) stay as small as they were.
				Handoff *Handoff `json:"handoff,omitempty"`
				// PauseHold: as in /api/state (pausehold.go); hcimig ctl
				// cutover reads it from here.
				PauseHold  *PauseHoldView `json:"pause_hold"`
				NetShut    bool           `json:"net_shut"`              // as in /api/state (netshut.go)
				NextSync   *time.Time     `json:"next_sync,omitempty"`   // left out when there is none
				QueueUntil *time.Time     `json:"queue_until,omitempty"` // as in /api/state
				Times      *Times         `json:"times,omitempty"`       // the same
				SpeedNow   *SpeedNow      `json:"speed_now,omitempty"`
				VMOlder    string         `json:"vm_older,omitempty"` // the build of the new VM's boot image, when older than this manager
				// CutoverWaits, WaitsFor, CutoverOrdered: as orderView says them.
				CutoverWaits   string        `json:"cutover_waits,omitempty"`
				WaitsFor       *PairWait     `json:"cutover_waits_for,omitempty"`
				CutoverOrdered *time.Time    `json:"cutover_ordered,omitempty"`
				GroupPlan      *time.Time    `json:"group_plan,omitempty"` // as in /api/state
				LastCopy       *LastCopy     `json:"last_copy,omitempty"`  // as in /api/state
				OldNow         *OldNow       `json:"old_now,omitempty"`    // as in /api/state
				Addresses      []addressView `json:"addresses,omitempty"`  // newaddr.go
				aheadView                    // as in /api/state (attached.go)
				SourceOff      *bool         `json:"source_off,omitempty"`
			}{aheadView: m.aheadViewOf(j), Addresses: m.addressViews(j), GroupPlan: m.groupPlanOf(j), LastCopy: m.lastCopyOf(j), OldNow: m.oldNow(j), SourceOff: m.srcOffSaid(j), CutoverWaits: ordered.CutoverWaits, WaitsFor: ordered.WaitsFor, CutoverOrdered: ordered.CutoverOrdered, VMOlder: m.receiverOlder(j), NextSync: m.nextSyncOf(j), QueueUntil: m.queueUntil(j), Times: j.times(), SpeedNow: m.speedNow(j), PauseHold: pauseHoldViewOf(j, m.Nodes[j.SourceNode]), NetShut: netShutWanted(j), Job: j, FailedStep: fs, Adapting: m.adapting(j), Forecast: m.forecastFor(j), LeftS: m.leftFor(j, m.now()), Log: m.fullLog(j), passSummary: summarizePasses(j), Nodes: m.jobNodes(j), Handoff: ho})
		}
		m.mu.Unlock()
		if j == nil {
			fail(w, 404, errors.New("no such job"))
			return
		}
		writeJSON(w, 200, b)
		return
	}
	if len(parts) == 2 && r.Method == http.MethodGet {
		switch parts[1] {
		case "trail":
			m.hTrail(w, r, parts[0])
			return
		case "bundle":
			m.hBundle(w, r, parts[0])
			return
		case "vm-state":
			m.hVMState(w, parts[0])
			return
		case "used-by":
			m.hJobUsers(w, parts[0])
			return
		case "calls":
			m.hJobCalls(w, parts[0])
			return
		}
	}
	// What is left: an action (POST), else a wrong method or a path that
	// names nothing.
	switch {
	case len(parts) == 1:
		wrongMethod(w, "GET")
		return
	case len(parts) == 2 && listHas([]string{"trail", "bundle", "vm-state", "used-by", "calls", "cutover-check", "cutover-time"}, parts[1]):
		wrongMethod(w, "GET")
		return
	case len(parts) != 2 || !listHas(jobActions, parts[1]):
		noSuchCall(w, r, "a job has GET /api/jobs/{id}, its trail, bundle, vm-state, used-by, calls, cutover-check and cutover-time, PUT .../target, POST .../addresses and POST .../{action}")
		return
	case r.Method != http.MethodPost:
		wrongMethod(w, "POST")
		return
	}
	if parts[1] == "change-record" {
		if err := trustedAdminOnly(acctOf(r), r.URL.Query().Get("arg")); err != nil {
			fail(w, 403, err)
			return
		}
	}
	if a := acctOf(r); a != nil && a.Role != RoleAdmin && parts[1] == "set-wave" && r.URL.Query().Get("arg") != "" && !listHas(a.Scope.Waves, r.URL.Query().Get("arg")) {
		fail(w, 403, fmt.Errorf("your account %s may not use wave %s", a.Name, r.URL.Query().Get("arg"))) // as /api/machines/act
		return
	}
	if parts[1] == "set-app-group" {
		if err := m.groupArgAllowed(acctOf(r), r.URL.Query().Get("arg")); err != nil {
			fail(w, 403, err)
			return
		}
	}
	if a := acctOf(r); a != nil && a.Role != RoleAdmin && parts[1] == "bind" {
		// A new VM of a machine outside the account's scope is not named
		// to it (Action's refusal would say whose it is).
		m.mu.Lock()
		var o *Job
		if n := m.Nodes[r.URL.Query().Get("arg")]; n != nil {
			o = m.receiverOwner(n)
		}
		hidden := o != nil && !m.seesJob(a, o)
		m.mu.Unlock()
		if hidden {
			fail(w, 403, fmt.Errorf("your account %s may not use that new VM: it belongs to a machine outside your scope", a.Name))
			return
		}
	}
	arg := r.URL.Query().Get("arg")
	if parts[1] == "settings" {
		arg = settingsBy(arg, whoOf(r), reqZone(r)) // recorded with the choices that say who made them
	}
	if parts[1] == "cutover" {
		m.platFirst(parts[0])
	}
	about := trace.F{"arg": r.URL.Query().Get("arg")}
	m.mu.Lock()
	if j := m.Jobs[parts[0]]; j != nil {
		about["name"] = j.Name // of a machine that is removed now, only the record knows it afterwards
	}
	m.mu.Unlock()
	err := m.Action(parts[0], parts[1], arg)
	if err == nil {
		m.noteCutoverBy(parts[0], parts[1], r.URL.Query().Get("arg"), whoOf(r)) // for the hand-off record
	}
	m.Flush() // a person's order (and what it changed) is on disk before the answer
	res := ""
	if err != nil {
		res = err.Error()
	}
	m.auditResult(r, "job."+parts[1], parts[0], res, about)
	if err != nil {
		code := 400
		if errors.Is(err, errNoSuchJob) {
			code = 404 // removed already (another page, a batch, another person)
		}
		fail(w, code, err)
		return
	}
	out := map[string]interface{}{"ok": true}
	switch parts[1] {
	case "sync", "verify", "start", "reset-tracking", "accept-clock":
		m.sayInLine(parts[0], out)
	case "cutover":
		m.sayCutover(parts[0], out)
	case "stop", "pause":
		m.sayTookBack(parts[0], out)
	case "provision":
		m.mu.Lock()
		if j := m.Jobs[parts[0]]; j != nil && j.ordered() {
			out["creating"], out["detail"] = true, j.Detail // it is not there yet, and comes by itself
		}
		m.mu.Unlock()
	}
	writeJSON(w, 200, out)
}

func humanBytes(n int64) string {
	const u = "KMGTP"
	f := float64(n)
	if f < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	i := -1
	for f >= 1024 && i < len(u)-1 {
		f /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %ciB", f, u[i])
}

func (m *Manager) hDestinations(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		// Every destination with its whole last check (the shell has the
		// verdict only).
		type destView struct {
			*Destination
			Checking bool `json:"checking,omitempty"`
		}
		m.mu.Lock()
		out := []destView{}
		for _, d := range sortedDests(m.Dests) {
			out = append(out, destView{Destination: d, Checking: d.checking})
		}
		b := lockedJSON(map[string]interface{}{"destinations": out})
		m.mu.Unlock()
		writeJSON(w, 200, b)
		return
	}
	if r.Method != http.MethodPost {
		wrongMethod(w, "GET or POST")
		return
	}
	var d Destination
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&d); err != nil || d.Name == "" || d.Driver == "" {
		fail(w, 400, errors.New("name and driver are required"))
		return
	}
	{
		// For the audit record, also when the change is refused below.
		m.mu.Lock()
		action := "destination.add"
		if m.Dests[d.Name] != nil {
			action = "destination.change"
		}
		m.mu.Unlock()
		m.auditAs(r, action, d.Name, trace.F{"driver": d.Driver})
	}
	for k := range d.Params {
		// Secrets are referenced by environment variable name, never stored.
		if lk := strings.ToLower(k); (strings.Contains(lk, "pass") || strings.Contains(lk, "secret") || lk == "sk") && !strings.HasSuffix(lk, "_env") {
			fail(w, 400, fmt.Errorf("do not store secrets here: give the NAME of an environment variable in %q_env instead", k))
			return
		}
	}
	if err := m.checkCopyNet(&d); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error(), "code": "copy_network"})
		return
	}
	d.Check, d.Image, d.Times = nil, nil, nil // the client does not set these here: the check below does, and /api/times
	m.mu.Lock()
	// The audit record: added or changed, and which settings differ (their
	// names: the values are in the destination itself).
	if was := m.Dests[d.Name]; was == nil {
		m.auditAs(r, "destination.add", d.Name, trace.F{"driver": d.Driver})
	} else {
		d.Times = was.Times
		var changed []string
		for k, v := range d.Params {
			if was.Params[k] != v {
				changed = append(changed, k)
			}
		}
		for k := range was.Params {
			if _, ok := d.Params[k]; !ok {
				changed = append(changed, k)
			}
		}
		sort.Strings(changed)
		f := trace.F{"driver": d.Driver, "changed": changed}
		if was.Driver != d.Driver {
			f["driver_was"] = was.Driver
		}
		m.auditAs(r, "destination.change", d.Name, f)
	}
	m.Dests[d.Name] = &d
	m.save()
	m.mu.Unlock()
	m.Flush()
	checking := false
	if d.Driver == "hci" {
		// The HCI is checked with exactly these settings, and the boot
		// image is put on the datastore, in the background.
		m.checkDestinationLater(d.Name)
		checking = true
	}
	writeJSON(w, 200, map[string]bool{"ok": true, "checking": checking})
}

func (m *Manager) hNodeDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/nodes/")
	if i := strings.Index(id, "/"); i >= 0 {
		// POST /api/nodes/<id>/uninstall[?forget=1]
		if id[i+1:] != "uninstall" {
			noSuchCall(w, r, "a node has GET and DELETE /api/nodes/{id} and POST .../uninstall")
			return
		}
		if r.Method != http.MethodPost {
			wrongMethod(w, "POST")
			return
		}
		cmd, err := m.UninstallNode(id[:i], r.URL.Query().Get("forget") == "1")
		if err != nil {
			writeJSON(w, statusOf(err, 400), map[string]string{"error": err.Error(), "command": cmd})
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if a := acctOf(r); a != nil && a.Role != RoleAdmin && (n == nil || !m.seesNode(a, n)) {
		fail(w, 404, errors.New("no such node"))
		return
	}
	if n != nil && r.Method == http.MethodGet {
		// GET /api/nodes/<id>: one node whole, as /api/state has it (its
		// machine: system, size, disks, cards), for a page that shows one
		// machine when the list it came from was the short one.
		c := *n
		c.Secret, c.NextSecret = "", ""
		writeJSON(w, 200, struct {
			*Node
			Online           bool   `json:"online"`
			UninstallCommand string `json:"uninstall_command,omitempty"`
			SeeTo            string `json:"see_to,omitempty"`
			BoundToID        string `json:"bound_to_id,omitempty"`
			Off              bool   `json:"off,omitempty"` // nodeRow.Off
			// Far: of a source at another site (farsource.go).
			Far *FarSource `json:"far,omitempty"`
		}{&c, n.online(), ManualCommand(n.AgentFiles), m.seeToOf(n), boundToID(n), m.offNow(n), m.farOf(n)})
		return
	}
	if n == nil {
		fail(w, 404, errors.New("no such node"))
		return
	}
	if r.Method != http.MethodDelete {
		wrongMethod(w, "GET or DELETE")
		return
	}
	m.auditAs(r, "node.remove", id, trace.F{"name": n.Name, "kind": n.Kind})
	if n.JobID != "" && m.Jobs[n.JobID] != nil {
		fail(w, 400, errors.New("this node belongs to a job; delete the job first"))
		return
	}
	out := map[string]bool{"ok": true}
	// A VM read through its platform (no agent in it): its reader is
	// stopped first, or it would report in again and stay listed for after
	// a restart. Nothing changes on the VM. Not for an HCI source: there
	// "stop reading" is "Put back", which changes the VM and is asked for
	// on its own.
	if c := m.Conns[n.Conn]; c != nil && c.Kind != "hci" && n.VMRef != "" && n.Kind != "receiver" {
		ref := n.VMRef
		m.mu.Unlock()
		err := m.detachVM(c, ref)
		m.mu.Lock()
		out["reader_stopped"] = err == nil
		if n = m.Nodes[id]; n == nil {
			writeJSON(w, 200, out) // gone meanwhile
			return
		}
		if n.JobID != "" && m.Jobs[n.JobID] != nil {
			fail(w, 400, errors.New("this node belongs to a job; delete the job first"))
			return
		}
	}
	delete(m.Nodes, id)
	m.save()
	writeJSON(w, 200, out)
}

// maxHypervHosts: hosts one Hyper-V command can be good for; a failover
// cluster has at most 64 nodes.
const maxHypervHosts = 64

// hEnrollInfo: GET /api/enroll[?valid=24h|7d|30d][&hyperv_hosts=N] — the
// commands under Add a machine. They carry an install code made for the caller (credentials.go):
// the account's current one when it is still good for at least half its
// life, else a new one. Never the new VMs' key or any permanent secret.
func (m *Manager) hEnrollInfo(w http.ResponseWriter, r *http.Request) {
	base := fmt.Sprintf("https://%s:%d", m.advertise(), m.cfg.HTTPPort)
	valid := r.URL.Query().Get("valid")
	if valid == "" {
		valid = "24h"
	}
	life, ok := installLives[valid]
	if !ok {
		fail(w, 400, errors.New("valid: 24h, 7d or 30d"))
		return
	}
	// One Hyper-V host, one code, unless the caller says how many hosts.
	hosts := 1
	if s := r.URL.Query().Get("hyperv_hosts"); s != "" {
		var err error
		if hosts, err = strconv.Atoi(s); err != nil || hosts < 1 || hosts > maxHypervHosts {
			fail(w, 400, fmt.Errorf("hyperv_hosts: how many Hyper-V hosts one command is for, 1 to %d", maxHypervHosts))
			return
		}
	}
	acct := ""
	if a := acctOf(r); a != nil && a.Role != RoleAdmin {
		acct = a.Name
	}
	m.mu.Lock()
	code, jc, err := m.installCode(r, acct, valid, life)
	if err != nil {
		m.mu.Unlock()
		fail(w, 500, err)
		return
	}
	out := map[string]interface{}{"manager_url": m.ManagerURL(), "iso": base + "/dl/site.iso",
		"install_code": map[string]interface{}{"id": jc.ID, "expires": jc.Expires, "valid": valid, "valid_choices": []string{"24h", "7d", "30d"},
			"uses": jc.Uses, "account": jc.Account}}
	m.commandsOut(out, false, code)
	// A Hyper-V host enrolls only with a code made for one (nodeidentity.go).
	// Like the install code it is the caller's: an account's code enrols a
	// host whose connection is in that account's scope, or a new one that
	// is then the account's own (hypervScopeAdmits, hypervEnrolled).
	if m.hvCodes == nil {
		m.hvCodes = map[string]installCode{}
	}
	key := fmt.Sprintf("%s|%d", acct, hosts)
	hv := m.hvCodes[key]
	if c := m.Codes[hv.id]; c == nil || c.state(m.now()) != "active" {
		note := "Hyper-V host (Add a machine)"
		if hosts > 1 {
			note = fmt.Sprintf("%d Hyper-V hosts (Add a machine)", hosts)
		}
		if acct != "" {
			note += " for " + acct
		}
		if code, jc, err := m.makeCodeLocked("hyperv", note, 24, hosts, true); err == nil {
			jc.Account = acct
			m.save()
			hv = installCode{code: code, id: jc.ID}
			m.hvCodes[key] = hv
			m.auditMany(r, "code.created", jc.ID, "", trace.F{"for": "hyperv", "hosts": hosts, "account": acct, "expires": jc.Expires})
		}
	}
	if c := m.Codes[hv.id]; c != nil {
		cmds := m.enrollCommands(false, hv.code)
		out["hyperv"], out["hyperv_old"] = cmds["hyperv"], cmds["hyperv_old"]
		out["hyperv_code"] = map[string]interface{}{"id": c.ID, "expires": c.Expires, "account": c.Account, "uses": c.Uses, "max_uses": c.MaxUses}
		if hosts > 1 {
			// The same line on every node of a cluster, from one of them.
			out["hyperv_cluster"] = "Invoke-Command -ComputerName (Get-ClusterNode).Name -ScriptBlock { " + cmds["hyperv"] + " }"
		}
	} else {
		delete(out, "hyperv")
		delete(out, "hyperv_old")
	}
	m.mu.Unlock()
	writeJSON(w, 200, out)
}

// installCode: the caller's install code for this life (memory: the code
// itself is shown, only its hash is kept on disk). r: who asks, for the record
// (nil: the manager's own command). m.mu held.
func (m *Manager) installCode(r *http.Request, acct, valid string, life time.Duration) (string, *JoinCode, error) {
	key := acct + "|" + valid
	if ic, ok := m.installCodes[key]; ok {
		// Not the same code again once a cutover ended after it was made:
		// the new VM of that cutover is taken as a source of its own only
		// with a command made after it (onwardSource), and the refusal
		// sends people here for one. On the lab (2026-12-06) this page
		// went on showing the code from before the cutover, for up to half
		// its life, so the advice could not be followed. The older code
		// stays valid for the commands already handed out.
		if c := m.Codes[ic.id]; c != nil && c.state(m.now()) == "active" && c.Expires.Sub(m.now()) >= life/2 && c.Created.After(m.lastCutoverEnd()) {
			return ic.code, c, nil
		}
	}
	note := "install command (Add a machine)"
	if acct != "" {
		note += " for " + acct
	}
	code, c, err := m.makeCodeLocked("agent", note, int(life/time.Hour), 100000, false)
	if err != nil {
		return "", nil, err
	}
	c.Account = acct
	if m.installCodes == nil {
		m.installCodes = map[string]installCode{}
	}
	m.installCodes[key] = installCode{code: code, id: c.ID}
	m.auditMany(r, "code.created", c.ID, "", trace.F{"for": "agent", "valid": valid, "account": acct, "expires": c.Expires})
	return code, c, nil
}

type installCode struct{ code, id string }

// lastCutoverEnd: when the last copy of the most recent finished migration
// ended (zero: none finished). m.mu held.
func (m *Manager) lastCutoverEnd() time.Time {
	var t time.Time
	for _, j := range m.Jobs {
		if j.State == "done" && j.VM != nil {
			if d := doneAt(j); d.After(t) {
				t = d
			}
		}
	}
	return t
}

// hDownload serves agent binaries and the unconfigured boot image. These are
// not secret; only plain file names inside the dist directory are served.
func (m *Manager) hDownload(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/dl/")
	if name == "" || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") {
		http.NotFound(w, r)
		return
	}
	if rePublicDL.MatchString(name) {
		m.fetches.asked(hostOf(r.RemoteAddr), false, m.now()) // by hand, for another machine perhaps
	}
	http.ServeFile(w, r, filepath.Join(m.cfg.DistDir, name))
}

// errNoBaseImage: the boot image to write a download from is not in the
// manager's files. An answer over the network says so without the path.
var errNoBaseImage = errors.New("the manager has no base boot image (hcimig-boot.iso) to prepare the download from")

const slotMarker = "#HCIMIG-CONFIG-SLOT-v1#\n"
const slotSize = 16360

// SiteISO returns the boot image with this manager's address and enrollment
// secret written into its config slot, so a VM booted from it reports in by
// itself. extra adds settings such as a static address ("ip", "gw", "dns").
func (m *Manager) SiteISO(extra map[string]string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(m.cfg.DistDir, "hcimig-boot.iso"))
	if err != nil {
		return nil, fmt.Errorf("%w: base image not found in %s: %v", errNoBaseImage, m.cfg.DistDir, err)
	}
	i := bytes.Index(b, []byte(slotMarker))
	if i < 0 {
		return nil, errors.New("the base image has no config slot")
	}
	js, err := m.slotJSON(extra)
	if err != nil {
		return nil, err
	}
	copy(b[i+len(slotMarker):i+len(slotMarker)+slotSize], js)
	return b, nil
}

func (m *Manager) hSiteISO(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	extra := map[string]string{"ip": q.Get("ip"), "gw": q.Get("gw"), "dns": q.Get("dns"),
		"nic": q.Get("nic"), "vlan": q.Get("vlan"), "bond": q.Get("bond"), "bond_mode": q.Get("bond_mode")}
	for k, v := range extra {
		extra[k] = strings.TrimSpace(v)
	}
	// Before a code is made: an image with a setting it cannot use would
	// start with DHCP on every card, on a machine nobody sits at.
	if err := checkImageNet(extra); err != nil {
		fail(w, 400, err)
		return
	}
	// Round 11: what a person downloads never carries the new VMs' key.
	//   - default (and mode=source): the image for powered-off SOURCE
	//     machines. It starts as a source by itself and a source only reads
	//     disks. It carries an agent code valid sourceISOLife, scoped like
	//     the account that downloads it; an expired one says so on the
	//     machine's screen.
	//   - job=<id>: the image for the hand-made new VM of a "manual"
	//     destination: a one-use code for that job's new VM only.
	name := "hcimig-source.iso"
	a := acctOf(r)
	acct := ""
	if a != nil && a.Role != RoleAdmin {
		acct = a.Name
	}
	m.mu.Lock()
	var code string
	var jc *JoinCode
	var err error
	if id := q.Get("job"); id != "" {
		j := m.Jobs[id]
		if j == nil || (a != nil && !m.seesJob(a, j)) {
			m.mu.Unlock()
			fail(w, 404, errors.New("no such job"))
			return
		}
		code, jc, err = m.makeCodeLocked("receiver", "new VM of "+j.Name, int(jobCodeLife/time.Hour), 1, true)
		if err == nil {
			jc.Job = j.ID
		}
		extra["mode"], name = "receiver", "hcimig-newvm-"+safeFileName(j.Name)+".iso"
	} else {
		code, jc, err = m.makeCodeLocked("source-iso", "source image (download)", int(sourceISOLife/time.Hour), 100000, true)
		if err == nil {
			jc.Account = acct
		}
		extra["mode"] = "source"
	}
	m.mu.Unlock()
	if err != nil {
		fail(w, 500, err)
		return
	}
	extra["enroll"] = code
	w.Header().Set("X-Hcimig-Code-Expires", jc.Expires.UTC().Format(time.RFC3339))
	w.Header().Set("X-Hcimig-Code-Id", jc.ID)
	b, err := m.SiteISO(extra)
	if err != nil {
		if errors.Is(err, errNoBaseImage) {
			// Where it looked is for the manager's log, not the caller.
			m.logf("site image: %v", err)
			err = fmt.Errorf("%v; the manager's log says where it looked", errNoBaseImage)
		}
		fail(w, 500, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Write(b)
}

// ---------------------------------------------------------------------------
// Node API

func nodeAuth(r *http.Request) (id, secret string) {
	p := strings.SplitN(r.Header.Get("X-Hcimig-Node"), ":", 2)
	if len(p) != 2 {
		return "", ""
	}
	return p[0], p[1]
}

// PollWait is how long a long-poll waits for a command: below the idle
// timeout of NAT devices and proxies (often 30 s or more).
var PollWait = 20 * time.Second

func (m *Manager) hPoll(w http.ResponseWriter, r *http.Request) {
	id, secret := nodeAuth(r)
	var in struct {
		nodeWord
		// ClockOffMS: how far the node measured its clock behind the
		// manager's (clock.go).
		ClockOffMS *int64 `json:"clock_off_ms"`
		// HWClockOffMS: the same of its hardware clock, from the boot image.
		HWClockOffMS *int64 `json:"hw_clock_off_ms"`
		// Machine: an agent's inventory, sent again when it changed
		// since the agent enrolled (freshinv.go).
		Machine *inventory.Machine `json:"machine"`
		// SignInRefused: the platform's words, when a reader's look was
		// refused the sign-in it was started with (signin.go).
		SignInRefused string `json:"sign_in_refused"`
		// ServicesHeld: what an agent stopped for a final copy that is over
		// and is still stopped (svcback.go).
		ServicesHeld *ServicesHeld `json:"services_held"`
		// SignedIn: who works on this Windows now (signedin.go).
		SignedIn *SignedIn `json:"signed_in"`
		// OpenFiles: what others have open in its shared folders.
		OpenFiles *OpenFiles `json:"open_files"`
		// Talks: with whom an agent's machine was connected, one hour (talks.go).
		Talks *sockets.Talks `json:"talks"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in)
	if in.ClockOffMS != nil {
		m.noteClock(id, secret, time.Duration(*in.ClockOffMS)*time.Millisecond)
	}
	if in.HWClockOffMS != nil {
		m.noteHWClock(id, secret, time.Duration(*in.HWClockOffMS)*time.Millisecond)
	}
	if in.Machine != nil {
		m.noteMachine(id, secret, in.Machine)
	}
	if in.SignInRefused != "" {
		m.noteReaderRefused(id, secret, in.SignInRefused)
	}
	if in.ServicesHeld != nil {
		m.noteServicesHeld(id, secret, in.ServicesHeld)
	}
	m.noteSignedIn(id, secret, in.SignedIn)
	m.noteOpenFiles(id, secret, in.OpenFiles)
	m.noteTalks(id, secret, in.Talks)
	wait := PollWait
	if m.roundSeen(id, secret, r) {
		w.Header().Set("Connection", "close")
		if wait > roundWait {
			wait = roundWait
		}
	}
	m.calledAt(id, secret, r)
	if m.addrNews(in.Managers) != nil {
		wait = 0
	}
	cmds, err := m.pollCtx(r.Context(), id, secret, in.nodeWord, wait)
	if err != nil && r.Context().Err() != nil {
		return // the node is gone; what is queued waits for its next poll
	}
	if err != nil {
		fail(w, http.StatusUnauthorized, err)
		return
	}
	out := map[string]interface{}{"commands": cmds}
	if o := m.copiesOver(id); o != nil {
		out["over"] = o
	}
	if a := m.addrNews(in.Managers); a != nil {
		out["managers"] = a
	}
	if m.asksTalks(id) {
		out["talks"] = true
	}
	if m.keepsAwake(id) {
		out["awake"] = true
	}
	if s := m.lookEvery(id); s > 0 {
		out["look_every"] = s
	}
	writeJSON(w, 200, out)
}

func (m *Manager) hReport(w http.ResponseWriter, r *http.Request) {
	id, secret := nodeAuth(r)
	var rep Report
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&rep); err != nil {
		fail(w, 400, err)
		return
	}
	if err := m.report(id, secret, &rep); err != nil {
		fail(w, http.StatusUnauthorized, err)
		return
	}
	writeJSON(w, 200, m.reportAnswer(&rep))
}

// AdminToken is printed once at start-up by the command.
func (m *Manager) AdminToken() string { return m.adminToken() }

// InstallCode: an admin's install code for this life (24h, 7d, 30d), as
// the Add a machine dialog shows it, and when it expires.
func (m *Manager) InstallCode(valid string) (string, time.Time, error) {
	life, ok := installLives[valid]
	if !ok {
		return "", time.Time{}, errors.New("valid: 24h, 7d or 30d")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	code, jc, err := m.installCode(nil, "", valid, life)
	if err != nil {
		return "", time.Time{}, err
	}
	return code, jc.Expires, nil
}

// WriteSlot returns a copy of a boot image with cfg written to its config
// slot. It is how an ISO is prepared for a role (for example the manager)
// without rebuilding the image.
func WriteSlot(iso []byte, cfg map[string]string) ([]byte, error) {
	i := bytes.Index(iso, []byte(slotMarker))
	if i < 0 {
		return nil, errors.New("this file has no hcimig config slot")
	}
	js, _ := json.Marshal(cfg)
	if len(js) > slotSize {
		return nil, errors.New("configuration too large for the slot")
	}
	slot := iso[i+len(slotMarker) : i+len(slotMarker)+slotSize]
	for k := range slot {
		slot[k] = ' '
	}
	copy(slot, js)
	return iso, nil
}
