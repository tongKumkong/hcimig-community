package manager

// Abuse resistance for the public listener (and sign-in on the admin
// listener): per-address failure counting with exponential lockout, an
// allow-list checked before TLS, caps on connections that have not proven
// who they are, and one trace event per refusal (rate-limited per address
// and reason so a flood cannot fill the disk; the count is kept).

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/trace"
)

// Failure categories.
const (
	failEnroll = "enroll"
	failNode   = "node-auth"
	failLogin  = "login"
)

// guardPolicy: FreeFails failures per address are let through; each further
// one doubles the lockout from LockBase, up to LockMax. A success of the same
// category clears the address; records idle for Forget are dropped.
type guardPolicy struct {
	FreeFails int
	LockBase  time.Duration
	LockMax   time.Duration
	Forget    time.Duration
}

var defaultGuardPolicy = guardPolicy{FreeFails: 5, LockBase: 2 * time.Second, LockMax: 15 * time.Minute, Forget: time.Hour}

type failRec struct {
	n     int
	until time.Time
	last  time.Time
	// who: how many of n were tried under which account name, so that a
	// good sign-in of one account ends its own failures only (okAs).
	who map[string]int
	// why: what the last refusal said, to a caller with the credential whose
	// digest is whyTo.
	why   string
	whyTo [sha256.Size]byte
}

// failWhoMax: names counted apart per address; tries under further names
// stay with the address until it is forgotten.
const failWhoMax = 64

// guard counts failures by category and address.
type guard struct {
	mu    sync.Mutex
	now   func() time.Time
	pol   guardPolicy
	fails map[string]*failRec // category|ip
	// refusal events: (reason|ip) -> last event time and suppressed count
	evLast map[string]time.Time
	evSupp map[string]int
}

func newGuard(now func() time.Time) *guard {
	if now == nil {
		now = time.Now
	}
	return &guard{now: now, pol: defaultGuardPolicy, fails: map[string]*failRec{}, evLast: map[string]time.Time{}, evSupp: map[string]int{}}
}

// blocked returns how long the address must still wait (0: not locked).
func (g *guard) blocked(cat, ip string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := g.fails[cat+"|"+ip]
	if r == nil {
		return 0
	}
	if d := r.until.Sub(g.now()); d > 0 {
		return d
	}
	return 0
}

// fail records a failure and returns the lockout it caused (0: none yet).
func (g *guard) fail(cat, ip string) time.Duration { return g.failAs(cat, ip, "") }

// failAs is fail for a try under an account's name.
func (g *guard) failAs(cat, ip, who string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.prune(now)
	k := cat + "|" + ip
	r := g.fails[k]
	if r == nil {
		r = &failRec{}
		g.fails[k] = r
	}
	r.n++
	r.last = now
	if who != "" {
		if r.who == nil {
			r.who = map[string]int{}
		}
		if _, known := r.who[who]; known || len(r.who) < failWhoMax {
			r.who[who]++
		}
	}
	if r.n <= g.pol.FreeFails {
		return 0
	}
	exp := r.n - g.pol.FreeFails - 1
	d := g.pol.LockMax
	if exp < 30 {
		d = time.Duration(float64(g.pol.LockBase) * math.Pow(2, float64(exp)))
		if d > g.pol.LockMax {
			d = g.pol.LockMax
		}
	}
	r.until = now.Add(d)
	return d
}

// failWhy is fail for a refusal, with the credential that was refused and
// what the answer said: the lockout after it says it too (whyFor).
func (g *guard) failWhy(cat, ip, cred, why string) time.Duration {
	d := g.fail(cat, ip)
	g.mu.Lock()
	defer g.mu.Unlock()
	if r := g.fails[cat+"|"+ip]; r != nil {
		r.why, r.whyTo = why, sha256.Sum256([]byte(cred))
	}
	return d
}

// whyFor is what the last refusal of the address said, for a caller with the
// same credential: another machine behind that address learns nothing of it.
func (g *guard) whyFor(cat, ip, cred string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r := g.fails[cat+"|"+ip]; r != nil && r.whyTo == sha256.Sum256([]byte(cred)) {
		return r.why
	}
	return ""
}

// ok clears the failures of an address after a success.
func (g *guard) ok(cat, ip string) {
	g.mu.Lock()
	delete(g.fails, cat+"|"+ip)
	g.mu.Unlock()
}

// okAs: a good sign-in of one account ends the failures that were tried
// under its own name. Those under other names, and wrong console passwords
// or admin tokens, stay: whoever holds any account could otherwise wipe
// them after every few guesses, and the lockout would never come.
func (g *guard) okAs(cat, ip, who string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	k := cat + "|" + ip
	r := g.fails[k]
	if r == nil {
		return
	}
	r.n -= r.who[who]
	delete(r.who, who)
	if r.n <= 0 {
		delete(g.fails, k)
	}
}

// prune forgets idle records and caps the table. g.mu held.
func (g *guard) prune(now time.Time) {
	if len(g.fails) < 4096 {
		return
	}
	for k, r := range g.fails {
		if now.Sub(r.last) > g.pol.Forget && now.After(r.until) {
			delete(g.fails, k)
		}
	}
	for k := range g.evLast {
		if now.Sub(g.evLast[k]) > time.Minute {
			delete(g.evLast, k)
			delete(g.evSupp, k)
		}
	}
}

// shouldLog says whether a refusal gets its own event (the first of each
// address and reason per minute), and how many were suppressed before it.
func (g *guard) shouldLog(reason, ip string) (bool, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	k := reason + "|" + ip
	now := g.now()
	if len(g.evLast) >= 4096 {
		// Many addresses (a scan, or one IPv6 network): the table of
		// addresses heard from in the last minute stays bounded.
		for o, at := range g.evLast {
			if now.Sub(at) >= time.Minute {
				delete(g.evLast, o)
				delete(g.evSupp, o)
			}
		}
	}
	if last, ok := g.evLast[k]; ok && now.Sub(last) < time.Minute {
		g.evSupp[k]++
		return false, 0
	}
	n := g.evSupp[k]
	g.evLast[k], g.evSupp[k] = now, 0
	return true, n
}

// refuse records why a connection or request from the internet was refused:
// the address and the reason, never what credential was tried.
func (m *Manager) refuse(remote, reason, msg string, f trace.F) {
	ip := hostOf(remote)
	log, supp := m.guard.shouldLog(reason, ip)
	atomic.AddInt64(&m.wanRefused, 1)
	if !log {
		return
	}
	if f == nil {
		f = trace.F{}
	}
	f["remote"], f["reason"], f["listener"] = remote, reason, "public"
	if supp > 0 {
		f["suppressed_before"] = supp
		msg += fmt.Sprintf(" (and %d similar refusals in the last minute)", supp)
	}
	m.tr.Event(trace.Warn, "wan.refuse", msg, f)
}

func hostOf(remote string) string {
	if h, _, err := net.SplitHostPort(remote); err == nil {
		return h
	}
	return remote
}

// tooMany answers 429 with Retry-After.
func tooMany(w http.ResponseWriter, d time.Duration) { tooManyWhy(w, d, "") }

// tooManyWhy: tooMany with the reason of the refusal that led to it, for a
// reason that says nothing about a credential.
func tooManyWhy(w http.ResponseWriter, d time.Duration, why string) {
	s := int(math.Ceil(d.Seconds()))
	if s < 1 {
		s = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(s))
	if why != "" {
		why = ". Refused because: " + why
	}
	fail(w, http.StatusTooManyRequests, fmt.Errorf("too many failed attempts from this address; try again in %d s%s", s, why))
}

// ---------------------------------------------------------------------------
// The public listener's TCP side.

// allowList is a set of networks; empty allows everything.
type allowList []*net.IPNet

func parseAllow(items []string) (allowList, error) {
	var out allowList
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			ip := net.ParseIP(s)
			if ip == nil {
				return nil, fmt.Errorf("%q is not an address or network (like 203.0.113.7 or 203.0.113.0/24)", s)
			}
			if ip.To4() != nil {
				s += "/32"
			} else {
				s += "/128"
			}
		}
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not an address or network (like 203.0.113.7 or 203.0.113.0/24)", s)
		}
		out = append(out, n)
	}
	return out, nil
}

func (a allowList) allows(ip net.IP) bool {
	if len(a) == 0 {
		return true
	}
	for _, n := range a {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// listenLimits are the caps of the public listener.
type listenLimits struct {
	PerAddr int // connections at once from one address
	Unauth  int // connections at once that have not yet authenticated a request
}

// A remote site often reaches the manager from one address (its NAT), with
// hundreds of machines behind it, each with a poll, its reports and its
// copy open. The cap of an address grows by perNodeConns for every node
// that proved its credential from that address within nodeAddrMemory; an
// address no node has proved itself from (a stranger) keeps PerAddr.
const (
	perNodeConns   = 4
	nodeAddrMemory = 10 * time.Minute
)

var defaultListenLimits = listenLimits{PerAddr: 32, Unauth: 256}

// Time limits of a public connection that has not proved a node credential
// (or a join code). Each request on it gets pubBodyTime to send its body
// (a tools report is at most 16 KiB; enrolment and role requests are read
// after their credential checks out) and pubReplyTime to take its answer;
// a download gets pubReplyTime more and as long as its file takes at
// pubMinRate bytes a second, so a slow site link still gets the agent
// program (20 MB at 32 KiB/s: about 11 minutes). After pubUnauthLife such a
// connection is closed once its current answer is sent, so a stranger
// cannot keep a place for ever with one cheap request after another. Once
// a credential checks out, the handler sets the limits of the node's own
// requests (pubNode, register, the relay upgrade). Variables for tests.
var (
	pubBodyTime   = time.Minute
	pubReplyTime  = 2 * time.Minute
	pubMinRate    = int64(32 << 10)
	pubUnauthLife = 5 * time.Minute
)

// pubListener refuses connections before TLS: addresses outside the
// allow-list, more than PerAddr from one address, and new connections from
// an address no node has proved itself from while Unauth are still
// unproven. Connections from an address where nodes proved themselves are
// held to that address's cap only, so strangers filling the Unauth places
// do not keep the enrolled nodes of a site out.
type pubListener struct {
	net.Listener
	m      *Manager
	allow  allowList
	lim    listenLimits
	mu     sync.Mutex
	perIP  map[string]int
	unauth int
	// nodesAt: the nodes that proved themselves from an address, and when
	// last.
	nodesAt map[string]map[string]time.Time
}

// nodeSeen notes that node id proved its credential from ip.
func (l *pubListener) nodeSeen(ip, id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.nodesAt == nil {
		l.nodesAt = map[string]map[string]time.Time{}
	}
	if l.nodesAt[ip] == nil {
		l.nodesAt[ip] = map[string]time.Time{}
	}
	l.nodesAt[ip][id] = time.Now()
}

// capFor: the connections at once allowed from ip. l.mu held.
func (l *pubListener) capFor(ip string) int {
	return l.lim.PerAddr + perNodeConns*l.knownNodes(ip)
}

// knownNodes: how many nodes proved their credential from ip within
// nodeAddrMemory. l.mu held.
func (l *pubListener) knownNodes(ip string) int {
	n := 0
	cut := time.Now().Add(-nodeAddrMemory)
	for id, at := range l.nodesAt[ip] {
		if at.Before(cut) {
			delete(l.nodesAt[ip], id)
			continue
		}
		n++
	}
	if n == 0 {
		delete(l.nodesAt, ip)
	}
	return n
}

func (l *pubListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if tc, ok := c.(*net.TCPConn); ok {
			tc.SetKeepAlive(true)
			tc.SetKeepAlivePeriod(15 * time.Second)
		}
		remote := c.RemoteAddr().String()
		ip := hostOf(remote)
		l.mu.Lock()
		allow := l.allow // replaced under l.mu by applyWAN
		l.mu.Unlock()
		if !allow.allows(net.ParseIP(ip)) {
			c.Close()
			l.m.refuse(remote, "not-allowed", "public listener: refused a connection from "+remote+": the address is not in the allow-list", nil)
			continue
		}
		l.mu.Lock()
		known := l.knownNodes(ip)
		switch {
		case l.perIP[ip] >= l.lim.PerAddr+perNodeConns*known:
			at := l.perIP[ip]
			l.mu.Unlock()
			c.Close()
			l.m.refuse(remote, "per-address-cap", fmt.Sprintf("public listener: refused a connection from %s: already %d connections from this address", remote, at), nil)
			continue
		case known == 0 && l.unauth >= l.lim.Unauth:
			l.mu.Unlock()
			c.Close()
			l.m.refuse(remote, "unauthenticated-cap", fmt.Sprintf("public listener: refused a connection from %s: %d connections are still unauthenticated", remote, l.lim.Unauth), nil)
			continue
		}
		l.perIP[ip]++
		counted := known == 0
		if counted {
			l.unauth++
		}
		l.mu.Unlock()
		return &pubConn{Conn: c, l: l, ip: ip, counted: counted, born: time.Now()}, nil
	}
}

// pubConn counts as unauthenticated until a request on it proves a node
// credential (or a valid join code). counted: it holds one of the Unauth
// places (it came from an address no node had proved itself from).
type pubConn struct {
	net.Conn
	l       *pubListener
	ip      string
	counted bool
	born    time.Time
	authed  int32
	closed  int32
}

func (c *pubConn) markAuthed() {
	if atomic.CompareAndSwapInt32(&c.authed, 0, 1) && c.counted {
		c.l.mu.Lock()
		c.l.unauth--
		c.l.mu.Unlock()
	}
}

func (c *pubConn) Close() error {
	if atomic.CompareAndSwapInt32(&c.closed, 0, 1) {
		c.l.mu.Lock()
		c.l.perIP[c.ip]--
		if c.l.perIP[c.ip] <= 0 {
			delete(c.l.perIP, c.ip)
		}
		if atomic.LoadInt32(&c.authed) == 0 && c.counted {
			c.l.unauth--
		}
		c.l.mu.Unlock()
	}
	return c.Conn.Close()
}

type connKey struct{}

// markAuthed tells the listener that the connection of r authenticated.
// The stranger's time limit for the answer no longer applies: the handler
// sets the node's own.
func markAuthed(r *http.Request) {
	c, _ := r.Context().Value(connKey{}).(net.Conn)
	if pc := pubConnOf(r); pc != nil {
		pc.markAuthed()
		c.SetWriteDeadline(time.Time{})
	}
}

// pubConnOf: the public listener's connection of r (nil on the admin
// listener).
func pubConnOf(r *http.Request) *pubConn {
	c, _ := r.Context().Value(connKey{}).(net.Conn)
	if c == nil {
		return nil
	}
	pc, _ := bareConn(c).(*pubConn)
	return pc
}

// pubStrangerLimits sets the time limits of a request on a public
// connection that has not proved a credential (see pubBodyTime). An
// authenticated connection keeps what its handlers set.
func pubStrangerLimits(w http.ResponseWriter, r *http.Request) {
	pc := pubConnOf(r)
	if pc == nil || atomic.LoadInt32(&pc.authed) != 0 {
		return
	}
	now := time.Now()
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(now.Add(pubBodyTime))
	rc.SetWriteDeadline(now.Add(pubReplyTime))
	if now.Sub(pc.born) >= pubUnauthLife {
		w.Header().Set("Connection", "close")
	}
}

// pubDownloadDeadline gives a stranger's download of file the time it
// needs at pubMinRate on top of pubReplyTime. No effect on the admin
// listener or on an authenticated connection.
func pubDownloadDeadline(w http.ResponseWriter, r *http.Request, file string) {
	pc := pubConnOf(r)
	if pc == nil || atomic.LoadInt32(&pc.authed) != 0 {
		return
	}
	st, err := os.Stat(file)
	if err != nil {
		return
	}
	d := pubReplyTime + time.Duration(st.Size()/pubMinRate+1)*time.Second
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d))
}

func withConn(ctx context.Context, c net.Conn) context.Context {
	return context.WithValue(ctx, connKey{}, c)
}

// adminErrLog turns the admin listener's own messages (TLS handshake
// errors and the like, which Go writes to the process's standard error)
// into trace events: rate-limited per address, a warning with a hint when a
// program refused this manager's certificate (it pinned another one),
// debug otherwise (browsers that do not trust the certificate, scanners).
type adminErrLog struct{ m *Manager }

func (a *adminErrLog) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	remote := ""
	if i := strings.Index(msg, " from "); i >= 0 {
		remote = strings.TrimSuffix(strings.Fields(msg[i+6:] + " ")[0], ":")
	}
	lvl, hint := trace.Debug, ""
	if strings.Contains(msg, "bad certificate") {
		lvl = trace.Warn
		hint = ": a program at that address refused this manager's certificate. An agent, new VM or collector set up before the manager's certificate changed (a new data disk, a restore) still expects the old one: start it again with the address and fingerprint the console shows now"
	}
	ok, supp := a.m.guard.shouldLog("admin-tls", hostOf(remote))
	if !ok {
		return len(p), nil
	}
	f := trace.F{"remote": remote, "listener": "admin"}
	if supp > 0 {
		f["suppressed_before"] = supp
	}
	a.m.tr.Event(lvl, "api.tls", "admin listener: "+msg+hint, f)
	return len(p), nil
}
