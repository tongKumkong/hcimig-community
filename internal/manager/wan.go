package manager

// Machines at other sites ("WAN"): an optional second HTTPS listener, the
// public listener, that serves only what a remote node needs (enrolment with
// a join code, the node API, agent downloads and the relay through an HTTP
// upgrade), so a firewall needs exactly one forwarded TCP port. Settings live
// in state.json and are applied at run time.

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// WANSettings are the operator's settings for machines at other sites.
type WANSettings struct {
	Enabled bool `json:"enabled"`
	// Listen is the local address of the public listener (":8444").
	Listen string `json:"listen,omitempty"`
	// PublicAddress is host:port as seen from the internet (the port
	// forwarded to Listen), handed to remote nodes.
	PublicAddress string   `json:"public_address,omitempty"`
	Allow         []string `json:"allow,omitempty"`
	// NewVMs lets a new VM the manager made report in through the public
	// listener with the new VMs' key (credentials.go): for destinations
	// whose networks cannot reach this manager's own address, like a
	// tenant's network at a service provider. Off, the key is accepted on
	// the local listener only. The key admits there what it admits
	// locally: only the machine with the network cards of a VM this
	// manager made and is waiting for.
	NewVMs bool `json:"new_vms,omitempty"`
	// LastRemote is the last time a node talked to the public listener.
	LastRemote time.Time `json:"last_remote,omitempty"`
	// Moved: PublicAddress was another one before (movedView).
	Moved *AddrChange `json:"moved,omitempty"`
}

// DefaultPublicListen is the public listener's port when none is set.
const DefaultPublicListen = ":8444"

// JoinCode is a one-time enrolment credential. Only its hash is kept.
type JoinCode struct {
	ID      string    `json:"id"`
	Hash    string    `json:"hash"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	MaxUses int       `json:"max_uses"`
	Uses    int       `json:"uses"`
	For     string    `json:"for"` // linux | windows | hyperv | vmware | nutanix | collector | child | other
	Note    string    `json:"note,omitempty"`
	Revoked bool      `json:"revoked,omitempty"`
	// Rejoin: a node enrolled with this code may enrol again with it after
	// a restart (a collector runs from RAM and forgets its node secret),
	// also after expiry, until the code is revoked. It never admits a
	// different node once the uses are spent.
	Rejoin bool `json:"rejoin,omitempty"`
	// Collector: the code was made for the deployment of this collector and
	// enrolls only a collector of this name (nodeidentity.go).
	Collector string `json:"collector,omitempty"`
	// Child codes are issued to an enrolled collector or Hyper-V host for
	// one reader it starts; they admit only an agent that names it as Via.
	Parent     string `json:"parent,omitempty"`
	ParentName string `json:"parent_name,omitempty"`
	// Account: the account that made an install code ("" an admin); the
	// agents it enrols are in that account's source scope. Job: the job
	// whose hand-made new VM a "receiver" code admits.
	Account string    `json:"account,omitempty"`
	Job     string    `json:"job,omitempty"`
	Nodes   []string  `json:"nodes,omitempty"` // node ids enrolled with it
	UsedBy  []CodeUse `json:"used_by,omitempty"`
}

// CodeUse is one enrolment made with a join code.
type CodeUse struct {
	Node   string    `json:"node"`
	Name   string    `json:"name"`
	Kind   string    `json:"kind"`
	Remote string    `json:"remote"`
	At     time.Time `json:"at"`
}

func (c *JoinCode) state(now time.Time) string {
	switch {
	case c.Revoked:
		return "revoked"
	case c.Uses >= c.MaxUses:
		return "used"
	case !now.Before(c.Expires):
		return "expired"
	}
	return "active"
}

func (c *JoinCode) has(node string) bool {
	for _, n := range c.Nodes {
		if n == node {
			return true
		}
	}
	return false
}

// Limits of child codes (a collector or Hyper-V host asking for its readers). They
// count per VM: a host that starts again after its own update needs a code for every
// VM at once, and the reader of a VM that is no longer there asks for another at every
// try (after 5 s, doubling up to 5 min: some 18 in an hour). Until 2026-12-25 they
// counted per host, 10 unused and 60 an hour: with four deleted VMs on its list a
// Hyper-V host brought back one reader of six after its update (the lab), and one with
// more VMs than 60 could have no more than that many back within the hour.
const (
	childTTL     = 10 * time.Minute
	childPerVM   = 40   // codes for one VM in an hour
	childPerHour = 5000 // codes for all VMs of one collector or host in an hour
)

// publicServer is the running public listener.
type publicServer struct {
	srv  *http.Server
	ln   *pubListener
	addr string
}

// ---------------------------------------------------------------------------
// Addresses

// normPublicAddress turns "https://mgr.example.com/", "mgr.example.com" or
// "203.0.113.10:443" into host:port (port 443 when none is given).
func normPublicAddress(s, port string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	l := strings.ToLower(s)
	if strings.HasPrefix(l, "https://") {
		s = s[8:]
	} else if strings.Contains(l, "://") {
		return "", fmt.Errorf("%q: give a host name or address with an optional port, like mgr.example.com:443", s)
	}
	s = strings.TrimRight(s, "/")
	host := s
	if h, p, err := net.SplitHostPort(s); err == nil {
		host, port = h, p
	} else if strings.Count(s, ":") > 1 && net.ParseIP(s) == nil {
		return "", fmt.Errorf("%q is not a host name or address", s)
	}
	host = strings.Trim(host, "[]")
	pn, err := strconv.Atoi(port)
	if err != nil || pn < 1 || pn > 65535 {
		return "", fmt.Errorf("%q: the port must be a number from 1 to 65535", s)
	}
	if host == "" || strings.ContainsAny(host, " /?#@") || (net.ParseIP(host) == nil && !validHostname(host)) {
		return "", fmt.Errorf("%q is not a host name or address", s)
	}
	return net.JoinHostPort(host, strconv.Itoa(pn)), nil
}

var reHostname = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,62})?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,62})?)*\.?$`)

func validHostname(h string) bool { return len(h) <= 253 && reHostname.MatchString(h) }

func normListen(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return DefaultPublicListen, nil
	}
	if !strings.Contains(s, ":") {
		s = ":" + s
	}
	_, p, err := net.SplitHostPort(s)
	if pn, e := strconv.Atoi(p); err != nil || e != nil || pn < 1 || pn > 65535 {
		return "", fmt.Errorf("%q: the listen address must be like :8444", s)
	}
	return s, nil
}

// ownHost: host is an address of this machine itself. A name is not: over there it can lead
// to a firewall that forwards.
func (m *Manager) ownHost(host string) bool {
	return net.ParseIP(host) != nil && contains(m.lookAddrs(), net.ParseIP(host).String())
}

// publicRule: what the firewall between this manager and the machines there has to do.
// Mostly it forwards the port of the public address. Between two networks of one
// organisation often no address is changed on the way: the public address is then this
// manager's own, nobody forwards, and the port there is the one that it listens on.
func publicRule(host string, port int, to string, listens int, own bool) map[string]interface{} {
	r := map[string]interface{}{"external_host": host, "external_port": port, "internal_host": to, "internal_port": listens}
	switch {
	case !own:
		r["text"] = fmt.Sprintf("Forward TCP port %d of %s to %s port %d", port, host, to, listens)
	case port == listens:
		r["own"], r["internal_host"] = true, host
		r["text"] = fmt.Sprintf("Let TCP port %d through, from those machines to %s", listens, host)
	default:
		r["own"], r["internal_host"] = true, host
		r["text"] = fmt.Sprintf("%s is this manager itself, and it listens there on port %d, not on %d: give %s as the public address", host, listens, port, net.JoinHostPort(host, strconv.Itoa(listens)))
	}
	return r
}

// publicReady: remote nodes can be given the public address. m.mu held.
func (m *Manager) publicReady() bool { return m.WAN.Enabled && m.WAN.PublicAddress != "" }

func (m *Manager) publicBase() string { return "https://" + m.WAN.PublicAddress }

// publicURL is the manager URL handed to remote nodes. m.mu held.
func (m *Manager) publicURL() string {
	if !m.publicReady() {
		return ""
	}
	return m.publicBase() + "#sha256=" + m.fp
}

// publicRelay is the relay address of remote nodes: the upgrade path on the
// public listener, pinned. m.mu held.
func (m *Manager) publicRelay() string {
	return m.publicBase() + "/api/node/relay#sha256=" + m.fp
}

// syncImagePublic keeps the second manager address that boot images carry
// (bootimage.go) in step with the settings. m.mu held.
func (m *Manager) syncImagePublic() { m.imgPublic.Store(m.publicURL()) }

// imagePublicURL is the public address a boot image is given next to the
// manager's own, "" while other sites are off. It takes no lock: images are
// named and built both with and without m.mu held.
func (m *Manager) imagePublicURL() string {
	s, _ := m.imgPublic.Load().(string)
	return s
}

// errNewVMsOff is what a new VM is told when it comes with its key through
// the public listener while that is not allowed.
const errNewVMsOff = "this manager does not take new VMs through its public address: switch on Settings > Other sites and closed networks > New VMs report in through the public address"

// relayFor is the relay address a node is given: at another site the public one, else
// where it reached this manager. A new VM whose network does not know the manager's name
// came by an IP, and finds the relay there too. m.mu held.
func (m *Manager) relayFor(n *Node) string {
	if n != nil && n.WAN && m.publicReady() {
		return m.publicRelay()
	}
	if n != nil && !n.WAN && n.cameTo != "" {
		return net.JoinHostPort(n.cameTo, strconv.Itoa(m.cfg.RelayPort))
	}
	return m.relayAddr()
}

// ---------------------------------------------------------------------------
// The public listener

// applyWAN starts, restarts or stops the public listener to match the
// settings. It never holds m.mu while starting or stopping.
func (m *Manager) applyWAN() {
	m.pubMu.Lock()
	defer m.pubMu.Unlock()
	m.mu.Lock()
	w := m.WAN
	w.Allow = append([]string(nil), m.WAN.Allow...)
	m.mu.Unlock()
	want := w.Enabled && w.PublicAddress != ""
	listen, _ := normListen(w.Listen)
	allow, aerr := parseAllow(w.Allow)
	if m.pub != nil && (!want || m.pub.addr != listen || aerr != nil) {
		m.pub.srv.Close()
		m.tr.Event(trace.Info, "wan.listener", "public listener on "+m.pub.addr+" stopped", trace.F{"listen": m.pub.addr})
		m.pub = nil
		atomic.StoreInt32(&m.pubOn, 0)
	}
	if !want {
		m.pubErr = ""
		if w.Enabled {
			m.pubErr = "set the public address first"
		}
		return
	}
	if aerr != nil {
		m.pubErr = aerr.Error()
		return
	}
	if m.pub != nil {
		m.pub.ln.mu.Lock()
		m.pub.ln.allow = allow
		m.pub.ln.mu.Unlock()
		m.pubErr = ""
		return
	}
	if m.cert == nil {
		m.pubErr = "the manager is not serving yet"
		return
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		m.pubErr = fmt.Sprintf("cannot listen on %s: %v", listen, err)
		m.tr.Event(trace.Error, "wan.listener", "public listener could not start: "+m.pubErr, trace.F{"listen": listen})
		return
	}
	pl := &pubListener{Listener: ln, m: m, allow: allow, lim: m.pubLimits, perIP: map[string]int{}}
	srv := &http.Server{Handler: m.PublicHandler(), TLSConfig: proto.ServerTLS(*m.cert),
		ReadHeaderTimeout: m.pubHeaderTimeout, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16 << 10,
		ConnContext: withConn, ErrorLog: log.New(&tlsErrLog{m: m}, "", 0)}
	m.pub = &publicServer{srv: srv, ln: pl, addr: listen}
	atomic.StoreInt32(&m.pubOn, 1)
	m.pubErr = ""
	tlsSide, plainSide := splitPort(pl, m.pubHeaderTimeout)
	go srv.Serve(tls.NewListener(tlsSide, srv.TLSConfig))
	go m.plainServer(m.pubHeaderTimeout, srv.ErrorLog).Serve(plainSide)
	m.tr.Event(trace.Info, "wan.listener", fmt.Sprintf("public listener on %s for machines at other sites (they use %s)", listen, w.PublicAddress),
		trace.F{"listen": listen, "public_address": w.PublicAddress, "allow": w.Allow})
}

// PublicAddr is the address the public listener is bound to ("" when off).
func (m *Manager) PublicAddr() string {
	m.pubMu.Lock()
	defer m.pubMu.Unlock()
	if m.pub == nil {
		return ""
	}
	return m.pub.ln.Addr().String()
}

// StopPublic stops the public listener (tests, shutdown).
func (m *Manager) StopPublic() {
	m.pubMu.Lock()
	defer m.pubMu.Unlock()
	if m.pub != nil {
		m.pub.srv.Close()
		m.pub = nil
		atomic.StoreInt32(&m.pubOn, 0)
	}
}

// tlsErrLog turns the HTTP server's own messages (TLS handshake errors from
// scanners) into rate-limited trace events.
type tlsErrLog struct{ m *Manager }

func (t *tlsErrLog) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	remote := ""
	if i := strings.Index(msg, " from "); i >= 0 {
		remote = strings.Fields(msg[i+6:] + " ")[0]
		remote = strings.TrimSuffix(remote, ":")
	}
	t.m.refuse(remote, "tls", "public listener: "+msg, nil)
	return len(p), nil
}

// PublicHandler serves only what a remote node needs. Everything else,
// including the console, the admin API, sign-in, events and site ISOs,
// answers 404.
func (m *Manager) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/node/register", m.hRegisterOn(true))
	mux.HandleFunc("/api/node/poll", m.pubNode(m.hPoll))
	mux.HandleFunc("/api/node/report", m.pubNode(m.hReport))
	mux.HandleFunc("/api/node/install", m.pubNode(m.hNodeInstall))
	mux.HandleFunc("/api/node/logs", m.pubNode(m.hNodeLogs))
	mux.HandleFunc(ToolsPath, m.pubNode(m.hNodeTools))
	mux.HandleFunc("/api/node/child-code", m.pubNode(m.hChildCode))
	mux.HandleFunc("/api/node/role", m.hRoleOn(true))
	mux.HandleFunc("/api/node/look", m.hNodeLook) // with a code of its own, as the first start's report
	mux.HandleFunc("/api/node/relay", m.hRelayUpgrade)
	mux.HandleFunc("/api/tools-report", m.hToolsReport)
	mux.HandleFunc("/dl/", m.hPublicDownload)
	notFound := http.NotFoundHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pubStrangerLimits(w, r)
		if _, pattern := mux.Handler(r); pattern == "" || pattern == "/" {
			notFound.ServeHTTP(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		withNow(mux).ServeHTTP(w, r)
	})
}

// nodeOK checks a node credential in constant time.
func (m *Manager) nodeOK(id, secret string) *Node {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || !m.secretOK(n, secret) {
		return nil
	}
	return n
}

// pubNode authenticates a node request on the public listener: refused
// credentials count toward the address's lockout.
func (m *Manager) pubNode(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := hostOf(r.RemoteAddr)
		if d := m.guard.blocked(failNode, ip); d > 0 {
			m.refuse(r.RemoteAddr, "locked-out", "public listener: "+r.URL.Path+" refused: address locked out after failed node authentication", trace.F{"path": r.URL.Path, "retry_after_s": int64(d.Seconds())})
			tooMany(w, d)
			return
		}
		id, secret := nodeAuth(r)
		n := m.nodeOK(id, secret)
		if n == nil {
			d := m.guard.fail(failNode, ip)
			m.refuse(r.RemoteAddr, "node-auth", "public listener: "+r.URL.Path+" refused: unknown node or wrong node secret", trace.F{"path": r.URL.Path, "node_id": claimedID(id), "lockout_s": int64(d.Seconds())})
			if d > 0 {
				tooMany(w, d)
				return
			}
			fail(w, http.StatusUnauthorized, errors.New("unknown node: enroll again"))
			return
		}
		markAuthed(r)
		m.noteRemote(n, hostOf(r.RemoteAddr))
		if rc := http.NewResponseController(w); rc != nil {
			rc.SetReadDeadline(time.Now().Add(2 * time.Minute)) // the body
		}
		h(w, r)
	}
}

// claimedID keeps a claimed node id for the trail only if it looks like one.
func claimedID(id string) string {
	if len(id) <= 16 && regexp.MustCompile(`^[0-9a-f]*$`).MatchString(id) {
		return id
	}
	return "(malformed)"
}

// noteRemote records that a node talked through the public listener, from
// address ip (its site's address when it is behind NAT). Which door is its own
// say its polls (calledAt).
func (m *Manager) noteRemote(n *Node, ip string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.WAN.LastRemote = m.now()
	if m.pub != nil {
		m.pub.ln.nodeSeen(ip, n.ID)
	}
}

// hPublicDownload serves only the agent programs a remote install command
// fetches (never ISOs).
var rePublicDL = regexp.MustCompile(`^hcimig-(linux|windows|darwin)-[a-z0-9]+(-legacy)?(\.exe)?$`)

func (m *Manager) hPublicDownload(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/dl/")
	if name == "auto" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		m.hAutoDownload(w, r)
		return
	}
	if !rePublicDL.MatchString(name) || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		http.NotFound(w, r)
		return
	}
	if log, supp := m.guard.shouldLog("dl-file", hostOf(r.RemoteAddr)); log {
		f := trace.F{"file": name, "remote": r.RemoteAddr}
		if supp > 0 {
			f["suppressed_before"] = supp
		}
		m.tr.Event(trace.Debug, "wan.download", "public listener: download of "+name+" by "+r.RemoteAddr, f)
	}
	pubDownloadDeadline(w, r, filepath.Join(m.cfg.DistDir, name))
	http.ServeFile(w, r, filepath.Join(m.cfg.DistDir, name))
}

// hRelayUpgrade turns an authenticated request into a relay connection:
//
//	GET /api/node/relay HTTP/1.1
//	Connection: Upgrade
//	Upgrade: hcimig-relay/1
//	X-Hcimig-Node: <id>:<secret>
//
// is answered "101 Switching Protocols", after which the connection carries
// exactly what the raw relay port carries (token handshake, then frames).
func (m *Manager) hRelayUpgrade(w http.ResponseWriter, r *http.Request) {
	ip := hostOf(r.RemoteAddr)
	if d := m.guard.blocked(failNode, ip); d > 0 {
		m.refuse(r.RemoteAddr, "locked-out", "public listener: relay refused: address locked out", nil)
		tooMany(w, d)
		return
	}
	id, secret := nodeAuth(r)
	n := m.nodeOK(id, secret)
	if n == nil {
		d := m.guard.fail(failNode, ip)
		m.refuse(r.RemoteAddr, "node-auth", "public listener: relay upgrade refused: unknown node or wrong node secret", trace.F{"node_id": claimedID(id), "lockout_s": int64(d.Seconds())})
		if d > 0 {
			tooMany(w, d)
			return
		}
		fail(w, http.StatusUnauthorized, errors.New("unknown node"))
		return
	}
	if r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), proto.RelayUpgrade) {
		fail(w, http.StatusBadRequest, errors.New("expected Upgrade: "+proto.RelayUpgrade))
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		fail(w, 500, errors.New("cannot upgrade"))
		return
	}
	markAuthed(r)
	m.noteRemote(n, hostOf(r.RemoteAddr))
	c, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	c.SetDeadline(time.Time{})
	brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + proto.RelayUpgrade + "\r\n\r\n")
	if err := brw.Flush(); err != nil {
		c.Close()
		return
	}
	m.tr.Event(trace.Debug, "relay", fmt.Sprintf("relay upgrade from %s %q (%s)", n.Kind, n.Name, r.RemoteAddr), trace.F{"node_id": n.ID, "remote": r.RemoteAddr, "via": "public"})
	m.relayConn(proto.WithBuffered(c, brw.Reader), "public", m.authTimeout)
}

// ---------------------------------------------------------------------------
// Enrolment

// errEnrol is a refused enrolment (counted toward the address's lockout).
type errEnrol struct{ reason, msg string }

func (e errEnrol) Error() string { return e.msg }

// findCode returns the join code matching cred (constant-time over hashes).
// m.mu held.
func (m *Manager) findCode(cred string) *JoinCode {
	h := proto.HashJoinCode(cred)
	if h == "" {
		return nil
	}
	hb, _ := hex.DecodeString(h)
	var found *JoinCode
	for _, c := range m.Codes {
		cb, _ := hex.DecodeString(c.Hash)
		if subtle.ConstantTimeCompare(hb, cb) == 1 {
			found = c
		}
	}
	return found
}

// enrolScope decides, for a credential, which existing nodes it may take
// over and whether it admits a new node. m.mu held.
type enrolScope struct {
	how     string // legacy | agent-key | receiver-key | code | child
	code    *JoinCode
	match   func(e *Node) bool // nil: any agent found by name and addresses
	job     *Job               // a receiver: the job whose new VM it is
	node    *Node              // a receiver that comes back with its job's image (ownimage.go)
	account string             // an agent: in this account's source scope
}

func (m *Manager) enrolCredential(cred string, r *RegisterReq, remote string, public bool) (*enrolScope, error) {
	cred = strings.TrimSpace(cred)
	if r.Kind == "receiver" && m.isReceiverKey(cred) {
		if public && !m.WAN.NewVMs {
			return nil, errEnrol{"new-vm-on-public", errNewVMsOff}
		}
		return m.receiverScope(cred, r, remote)
	}
	if eqSecret(cred, m.AgentKey) && !public {
		if r.Kind != "agent" {
			return nil, errEnrol{"agent-only", "this credential enrols the manager's own readers only"}
		}
		return &enrolScope{how: "agent-key"}, nil
	}
	if eqSecret(cred, m.Enroll) {
		switch {
		case public:
			return nil, errEnrol{"enroll-secret-on-public", "the old enrollment secret is not accepted from the internet"}
		case r.Kind != "agent":
			return nil, errEnrol{"legacy-not-for-" + r.Kind, "the old enrollment secret no longer enrols a " + r.Kind}
		case !m.legacyAgentOK():
			return nil, errEnrol{"legacy-expired", m.expiredText()}
		}
		return &enrolScope{how: "legacy"}, nil
	}
	c := m.findCode(cred)
	if c == nil {
		return nil, errEnrol{"wrong-credential", "wrong enrollment secret or join code"}
	}
	if c.Revoked {
		return nil, errEnrol{"code-revoked", m.expiredText()}
	}
	switch c.For {
	case "agent", "source-iso", "hci-source":
		if r.Kind != "agent" {
			return nil, errEnrol{"code-misuse", "this install command adds sources only"}
		}
		// A code made by a named account enrols only while that account may
		// add machines (a code an older release left behind included).
		if c.Account != "" {
			if a := m.Accounts[c.Account]; a == nil || a.Disabled || a.Role == RoleReadOnly {
				return nil, errEnrol{"code-revoked", "the account that made this install command may no longer add machines: sign in with an active account and open Add a machine for a new command"}
			}
		}
		return &enrolScope{how: "code", code: c, account: c.Account, match: func(e *Node) bool { return c.has(e.ID) }}, nil
	case "receiver":
		j := m.Jobs[c.Job]
		if r.Kind != "receiver" || j == nil || j.State == "done" {
			return nil, errEnrol{"code-misuse", "this image is for the new VM of one migration only"}
		}
		return m.ownImageScope(c, j, r, remote)
	}
	if c.For != "child" {
		if err := codeAdmits(c, r); err != nil {
			return nil, err
		}
	}
	if c.For == "hyperv" {
		if err := m.hypervScopeAdmits(c, r); err != nil {
			return nil, err
		}
	}
	if c.For == "child" {
		if r.Kind != "agent" || r.Via == "" || r.Via != c.ParentName {
			return nil, errEnrol{"child-code-misuse", "this join code is for a reader of " + c.ParentName + " only"}
		}
		parent := c.ParentName
		return &enrolScope{how: "child", code: c, match: func(e *Node) bool { return e.Kind == "agent" && e.Via == parent }}, nil
	}
	return &enrolScope{how: "code", code: c, account: c.Account, match: func(e *Node) bool { return c.has(e.ID) }}, nil
}

// admit checks a join code once the node it would enrol is known. m.mu held.
func (m *Manager) admit(s *enrolScope, existing *Node) error {
	c := s.code
	if c == nil {
		return nil
	}
	now := m.now()
	if existing != nil && c.has(existing.ID) {
		if now.Before(c.Expires) || c.Rejoin {
			return nil // the same node again (restarted)
		}
		return errEnrol{"code-expired", m.expiredText()}
	}
	if !now.Before(c.Expires) {
		return errEnrol{"code-expired", m.expiredText()}
	}
	if c.Uses >= c.MaxUses {
		return errEnrol{"code-used", "this join code was already used; create a new one in the console"}
	}
	return nil
}

// codeUsed records an enrolment made with a code. m.mu held.
func (m *Manager) codeUsed(c *JoinCode, n *Node, remote string) {
	if c == nil {
		return
	}
	n.JoinCode = c.ID
	if c.has(n.ID) {
		m.tr.Event(trace.Info, "wan.code", fmt.Sprintf("%s %q enrolled again with join code %s", n.Kind, n.Name, c.ID), trace.F{"code_id": c.ID, "node_id": n.ID, "remote": remote})
		return
	}
	c.Uses++
	c.Nodes = append(c.Nodes, n.ID)
	c.UsedBy = append(c.UsedBy, CodeUse{Node: n.ID, Name: n.Name, Kind: n.Kind, Remote: remote, At: m.now()})
	if len(c.UsedBy) > 20 {
		c.UsedBy = c.UsedBy[len(c.UsedBy)-20:]
	}
	m.tr.Event(trace.Info, "wan.code", fmt.Sprintf("join code %s used by %s %q from %s (%d of %d)", c.ID, n.Kind, n.Name, remote, c.Uses, c.MaxUses),
		trace.F{"code_id": c.ID, "for": c.For, "node_id": n.ID, "kind": n.Kind, "remote": remote, "uses": c.Uses, "max_uses": c.MaxUses})
}

// hRegisterOn is node registration on the admin listener (public=false: the
// enrollment secret, a join code or the node's own credential) or on the
// public listener (a join code or the node's own credential only).
func (m *Manager) hRegisterOn(public bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := hostOf(r.RemoteAddr)
		if public {
			if d := m.guard.blocked(failEnroll, ip); d > 0 {
				m.refuse(r.RemoteAddr, "locked-out", "public listener: enrolment refused: address locked out after failed enrolments", trace.F{"retry_after_s": int64(d.Seconds())})
				tooManyWhy(w, d, m.guard.whyFor(failEnroll, ip, r.Header.Get("X-Hcimig-Enroll")))
				return
			}
			// Nothing is read from a stranger before a credential checks out.
			cred := r.Header.Get("X-Hcimig-Enroll")
			id, secret := nodeAuth(r)
			m.mu.Lock()
			known := m.findCode(cred) != nil
			key, newVMs := m.isReceiverKey(strings.TrimSpace(cred)), m.WAN.NewVMs
			m.mu.Unlock()
			if key && !newVMs {
				// A true key at a door that is not open for it: said in
				// words, and not counted as a guess (it comes again every
				// few seconds, from an address other machines may share).
				m.refuse(r.RemoteAddr, "new-vm-on-public", "public listener: a new VM came with its key, which the public address is not switched on for (Settings > Other sites and closed networks)", nil)
				fail(w, http.StatusForbidden, errors.New(errNewVMsOff))
				return
			}
			if !known && !key && m.nodeOK(id, secret) == nil {
				reason, msg := "wrong-credential", "wrong enrollment secret or join code"
				m.mu.Lock()
				if eq(strings.TrimSpace(cred), m.Enroll) {
					reason, msg = "enroll-secret-on-public", "the enrollment secret is not accepted from the internet: use a join code"
				}
				var ee errEnrol
				errors.As(m.setBack(id, secret, ip, nil, errEnrol{reason, msg}), &ee)
				m.mu.Unlock()
				m.enrolRefused(w, r, ee)
				return
			}
			markAuthed(r)
			if rc := http.NewResponseController(w); rc != nil {
				rc.SetReadDeadline(time.Now().Add(time.Minute))
			}
		}
		var req RegisterReq
		lim := int64(4 << 20)
		if public {
			lim = 1 << 20
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, lim)).Decode(&req); err != nil || (req.Kind != "agent" && req.Kind != "receiver" && req.Kind != "collector" && req.Kind != "hyperv-host") {
			fail(w, 400, errors.New("bad registration"))
			return
		}
		if id, secret := nodeAuth(r); req.ID == "" && id != "" {
			req.ID, req.Secret = id, secret
		}
		n, err := m.registerWith(&req, ip, r.Header.Get("X-Hcimig-Enroll"), public)
		if err != nil {
			var own errOwnImage
			if errors.As(err, &own) {
				own.answer(w)
				return
			}
			var was errEarlier
			if errors.As(err, &was) {
				m.tr.Event(trace.Info, "enroll", fmt.Sprintf("%q (%s) waits: %s", req.Name, ip, was.msg), trace.F{"node_id": was.node, "node": req.Name, "remote": r.RemoteAddr})
				askAgain(w, time.Until(was.until), was.msg)
				return
			}
			var ee errEnrol
			if errors.As(err, &ee) && ee.reason == "source-elsewhere" {
				// It waits for a person (askElsewhere, which has said it).
				askAgain(w, elsewhereAsks, ee.msg)
				return
			}
			if errors.As(err, &ee) {
				m.enrolRefused(w, r, ee)
				return
			}
			fail(w, 400, err)
			return
		}
		m.guard.ok(failEnroll, ip)
		if public {
			m.mu.Lock()
			m.WAN.LastRemote = m.now()
			m.mu.Unlock()
		}
		writeJSON(w, 200, map[string]string{"id": n.ID, "secret": n.Secret})
	}
}

// askAgain answers a machine that is not taken now but may be after wait.
func askAgain(w http.ResponseWriter, wait time.Duration, why string) {
	s := int(math.Ceil(wait.Seconds()))
	if s < 1 {
		s = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(s))
	fail(w, http.StatusTooManyRequests, errors.New(why))
}

func (m *Manager) enrolRefused(w http.ResponseWriter, r *http.Request, e errEnrol) {
	if e.reason == "set-back" || e.reason == "copied-agent" || e.reason == "source-other" {
		// No guess either (oldsecret.go, registerScoped and fromElsewhere, which have
		// said it). It asks every two minutes, and a lockout would meet the install
		// command that is the cure, and the other machines behind that address.
		fail(w, http.StatusUnauthorized, e)
		return
	}
	ip := hostOf(r.RemoteAddr)
	var d time.Duration
	if e.reason != "vm-claimed" && e.reason != "vm-restarting" {
		// Those two hold the key and the network cards of a new VM and guess
		// nothing. Locked out, a new VM came back up to a quarter of an hour
		// after it was let in, and with it every machine behind its address.
		// The reason stays in the answers of a lockout: what the first five
		// tries were told is no secret at the sixth, and a machine's screen
		// showed only "too many failed attempts" from then on (the lab,
		// 2026-12-05 and 2026-12-25).
		d = m.guard.failWhy(failEnroll, ip, r.Header.Get("X-Hcimig-Enroll"), e.msg)
	}
	msg := "enrolment refused from " + r.RemoteAddr + ": " + e.msg
	f := trace.F{"remote": r.RemoteAddr, "reason": e.reason, "lockout_s": int64(d.Seconds())}
	if isPublicReq(r) {
		m.refuse(r.RemoteAddr, e.reason, "public listener: "+msg, f)
	} else {
		m.tr.Event(trace.Warn, "enroll", msg, f)
	}
	if d > 0 {
		tooManyWhy(w, d, e.msg)
		return
	}
	fail(w, http.StatusUnauthorized, errors.New(e.msg))
}

// isPublicReq: the request came in on the public listener.
func isPublicReq(r *http.Request) bool {
	c, _ := r.Context().Value(connKey{}).(net.Conn)
	if c == nil {
		return false
	}
	_, ok := bareConn(c).(*pubConn)
	return ok
}

// hChildCode gives an enrolled collector or Hyper-V host a one-time code for
// one reader it is about to start (the reader enrols itself with it).
func (m *Manager) hChildCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	id, secret := nodeAuth(r)
	n := m.nodeOK(id, secret)
	if n == nil {
		fail(w, http.StatusUnauthorized, errors.New("unknown node"))
		return
	}
	var in struct {
		VM string `json:"vm"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
	code, c, err := m.childCode(n, in.VM)
	if err != nil {
		fail(w, http.StatusTooManyRequests, err)
		return
	}
	writeJSON(w, 200, map[string]interface{}{"code": code, "expires": c.Expires})
}

func (m *Manager) childCode(n *Node, vm string) (string, *JoinCode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n.Kind != "collector" && n.Kind != "hyperv-host" {
		return "", nil, errors.New("only a collector or a Hyper-V host agent can ask for reader codes")
	}
	now := m.now()
	m.pruneCodes(now)
	mine, all := 0, 0 // in the last hour
	for _, c := range m.Codes {
		if c.For != "child" || c.Parent != n.ID || now.Sub(c.Created) >= time.Hour {
			continue
		}
		all++
		if c.Note == vm {
			mine++
		}
	}
	if mine >= childPerVM || all >= childPerHour {
		m.tr.Event(trace.Warn, "wan.code", fmt.Sprintf("%s %q asked for too many reader codes (%d for VM %s in the last hour, %d for all its VMs); refused", n.Kind, n.Name, mine, vm, all),
			trace.F{"node_id": n.ID, "vm": vm, "last_hour": mine, "last_hour_all": all})
		return "", nil, fmt.Errorf("too many reader codes (%d for this VM in the last hour, %d for all VMs of %s); try again later", mine, all, n.Name)
	}
	code := proto.NewJoinCode()
	trace.Secret(code, proto.NormJoinCode(code))
	c := &JoinCode{ID: proto.NewToken()[:8], Hash: proto.HashJoinCode(code), Created: now, Expires: now.Add(childTTL), MaxUses: 1,
		For: "child", Note: vm, Parent: n.ID, ParentName: n.Name}
	m.Codes[c.ID] = c
	m.save()
	m.tr.Event(trace.Info, "wan.code", fmt.Sprintf("reader code %s issued to %s %q for VM %s (valid %s)", c.ID, n.Kind, n.Name, vm, childTTL),
		trace.F{"code_id": c.ID, "for": "child", "node_id": n.ID, "vm": vm, "expires": c.Expires})
	return code, c, nil
}

// pruneCodes forgets child codes an hour after they ended and other codes a
// week after. m.mu held.
func (m *Manager) pruneCodes(now time.Time) {
	for id, c := range m.Codes {
		end := c.Expires
		keep := 7 * 24 * time.Hour
		if c.For == "child" {
			keep = time.Hour
		}
		if c.Rejoin && !c.Revoked {
			continue
		}
		if now.Sub(end) > keep {
			delete(m.Codes, id)
		}
	}
}

// NewJoinCode makes a join code for a remote machine. hours <= 0 means 24,
// uses <= 0 means 1. It returns the code (shown once) and its record.
func (m *Manager) NewJoinCode(forWhat, note string, hours, uses int, rejoin bool) (string, *JoinCode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.newJoinCodeLocked(forWhat, note, hours, uses, rejoin)
}

func (m *Manager) newJoinCodeLocked(forWhat, note string, hours, uses int, rejoin bool) (string, *JoinCode, error) {
	if !m.publicReady() {
		return "", nil, errWANOff
	}
	return m.makeCodeLocked(forWhat, note, hours, uses, rejoin)
}

// collectorCodeLocked: the join code of one collector (remote: through the
// public listener, which must be on). m.mu held.
func (m *Manager) collectorCodeLocked(name string, remote bool) (string, *JoinCode, error) {
	make := m.makeCodeLocked
	if remote {
		make = m.newJoinCodeLocked
	}
	code, c, err := make("collector", name, 24, 1, true)
	if err == nil {
		c.Collector = name
	}
	return code, c, err
}

// makeCodeLocked makes a join code (also for this site, without the public
// listener). m.mu held.
func (m *Manager) makeCodeLocked(forWhat, note string, hours, uses int, rejoin bool) (string, *JoinCode, error) {
	switch forWhat {
	case "linux", "windows", "hyperv", "vmware", "nutanix", "collector", "other",
		"agent", "source-iso", "receiver", "hci-source": // round 11 (credentials.go)
	case "":
		forWhat = "other"
	default:
		return "", nil, fmt.Errorf("unknown kind of machine %q", forWhat)
	}
	if hours <= 0 {
		hours = 24
	}
	if hours > 24*30 {
		hours = 24 * 30
	}
	if uses <= 0 {
		uses = 1
	}
	if uses > 100 && forWhat != "agent" && forWhat != "source-iso" {
		uses = 100 // an install code serves a whole rollout
	}
	if len(note) > 200 {
		note = note[:200]
	}
	now := m.now()
	m.pruneCodes(now)
	code := proto.NewJoinCode()
	trace.Secret(code, proto.NormJoinCode(code))
	c := &JoinCode{ID: proto.NewToken()[:8], Hash: proto.HashJoinCode(code), Created: now, Expires: now.Add(time.Duration(hours) * time.Hour),
		MaxUses: uses, For: forWhat, Note: note, Rejoin: rejoin}
	m.Codes[c.ID] = c
	m.save()
	m.tr.Event(trace.Info, "wan.code", fmt.Sprintf("join code %s created for %s (%d use(s), expires %s)", c.ID, forWhat, uses, c.Expires.UTC().Format(time.RFC3339)),
		trace.F{"code_id": c.ID, "for": forWhat, "max_uses": uses, "expires": c.Expires, "rejoin": rejoin})
	return code, c, nil
}

// RevokeCode makes a join code unusable.
func (m *Manager) RevokeCode(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.Codes[id]
	if c == nil {
		return errors.New("no such join code")
	}
	c.Revoked = true
	m.save()
	m.tr.Event(trace.Info, "wan.code", "join code "+id+" revoked", trace.F{"code_id": id, "for": c.For})
	return nil
}

var errWANOff = errors.New("machines at other sites are not switched on: open Settings > Other sites and closed networks, switch it on and give the public address")

// ---------------------------------------------------------------------------
// Admin API

// SetWAN validates and stores settings, then applies them.
func (m *Manager) SetWAN(in WANSettings) error {
	addr, err := normPublicAddress(in.PublicAddress, "443")
	if err != nil {
		return err
	}
	listen, err := normListen(in.Listen)
	if err != nil {
		return err
	}
	if h, _, _ := net.SplitHostPort(addr); m.ownHost(h) {
		_, p, _ := net.SplitHostPort(listen)
		addr, _ = normPublicAddress(in.PublicAddress, p) // nobody forwards 443 to it there
	}
	var allow []string
	for _, a := range in.Allow {
		for _, x := range strings.FieldsFunc(a, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == ';' }) {
			allow = append(allow, x)
		}
	}
	if _, err := parseAllow(allow); err != nil {
		return err
	}
	if in.Enabled && addr == "" {
		return errors.New("give the public address (host or IP, and the port the firewall forwards, like mgr.example.com:443)")
	}
	m.mu.Lock()
	was := m.WAN
	moves := was.PublicAddress != "" && addr != "" && !sameHostPort(was.PublicAddress, addr)
	if moves {
		m.WAN.Moved = &AddrChange{Was: was.PublicAddress, At: m.now().UTC()}
	}
	m.WAN.Enabled, m.WAN.PublicAddress, m.WAN.Listen, m.WAN.Allow, m.WAN.NewVMs = in.Enabled, addr, listen, allow, in.NewVMs
	m.syncImagePublic()
	m.save()
	m.mu.Unlock()
	if moves && in.Enabled {
		// While the old one still works: its listener may be another one after this.
		told, of := m.tell()
		m.tr.Event(trace.Info, "wan.moved", fmt.Sprintf("the public address was %s and is %s now: %d of %d machines that report and can be told know it", was.PublicAddress, addr, told, of),
			trace.F{"was": was.PublicAddress, "now": addr, "told": told, "of": of})
	}
	m.tr.Event(trace.Info, "wan.settings", fmt.Sprintf("machines at other sites: enabled=%v, public address %q, listening on %s, %d allow-list entries, new VMs through the public address=%v", in.Enabled, addr, listen, len(allow), in.NewVMs),
		trace.F{"enabled": in.Enabled, "public_address": addr, "listen": listen, "allow": allow, "new_vms": in.NewVMs, "was_enabled": was.Enabled, "was_new_vms": was.NewVMs})
	m.applyWAN()
	return nil
}

// WANView is what GET /api/wan answers.
func (m *Manager) WANView() map[string]interface{} {
	m.pubMu.Lock()
	running, perr := m.pub != nil, m.pubErr
	m.pubMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	listen, _ := normListen(m.WAN.Listen)
	v := map[string]interface{}{"enabled": m.WAN.Enabled, "listen": listen, "public_address": m.WAN.PublicAddress, "allow": nonNil(m.WAN.Allow),
		"new_vms": m.WAN.NewVMs, "running": running, "error": perr, "public_url": m.publicURL(), "rule": nil, "refused": m.wanRefused}
	ih, ip, _ := net.SplitHostPort(listen)
	if ih == "" || ih == "0.0.0.0" || ih == "::" {
		ih = m.advertise()
	}
	if own := firstOf(m.liveIP(), ih); own != "" {
		v["own_address"] = net.JoinHostPort(own, ip)
	}
	if m.WAN.PublicAddress != "" {
		eh, ep, _ := net.SplitHostPort(m.WAN.PublicAddress)
		epn, _ := strconv.Atoi(ep)
		ipn, _ := strconv.Atoi(ip)
		v["rule"] = publicRule(eh, epn, ih, ipn, m.ownHost(eh))
	}
	nodes := []map[string]interface{}{}
	for _, n := range m.Nodes {
		if n.WAN {
			nodes = append(nodes, map[string]interface{}{"id": n.ID, "name": n.Name, "kind": n.Kind, "online": n.online(), "last_seen": n.LastSeen, "remote": n.Remote})
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i]["name"].(string) < nodes[j]["name"].(string) })
	v["remote_nodes"] = nodes
	if mv := m.movedView(); mv != nil {
		v["moved"] = mv
	}
	v["connected"] = !m.WAN.LastRemote.IsZero()
	if m.WAN.LastRemote.IsZero() {
		v["last_remote"] = nil
	} else {
		v["last_remote"] = m.WAN.LastRemote
	}
	codes := []map[string]interface{}{}
	for _, c := range m.Codes {
		if c.For == "child" {
			continue
		}
		used := []CodeUse{}
		used = append(used, c.UsedBy...)
		codes = append(codes, map[string]interface{}{"id": c.ID, "created": c.Created, "expires": c.Expires, "max_uses": c.MaxUses, "uses": c.Uses,
			"for": c.For, "note": c.Note, "state": c.state(now), "rejoin": c.Rejoin, "used_by": used})
	}
	sort.Slice(codes, func(i, j int) bool { return codes[i]["created"].(time.Time).After(codes[j]["created"].(time.Time)) })
	v["codes"] = codes
	return v
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (m *Manager) hWAN(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var in struct {
			Enabled       bool   `json:"enabled"`
			PublicAddress string `json:"public_address"`
			// Listen absent keeps the port that is set (the console's form
			// does not send it): before 2026-12-07 saving the form put a
			// listener set to another port back on the default.
			Listen *string         `json:"listen"`
			Allow  json.RawMessage `json:"allow"`
			// NewVMs absent keeps what is set: a client from before the
			// setting does not switch it off by saving the others.
			NewVMs *bool `json:"new_vms"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		var allow []string
		if len(in.Allow) > 0 && !bytes.Equal(in.Allow, []byte("null")) {
			var s string
			if json.Unmarshal(in.Allow, &s) == nil {
				allow = []string{s}
			} else if err := json.Unmarshal(in.Allow, &allow); err != nil {
				fail(w, 400, errors.New("allow: a list of addresses or networks"))
				return
			}
		}
		m.mu.Lock()
		newVMs, listen := m.WAN.NewVMs, m.WAN.Listen
		m.mu.Unlock()
		if in.Listen != nil {
			listen = *in.Listen
		}
		if in.NewVMs != nil {
			newVMs = *in.NewVMs
		}
		if err := m.SetWAN(WANSettings{Enabled: in.Enabled, PublicAddress: in.PublicAddress, Listen: listen, Allow: allow, NewVMs: newVMs}); err != nil {
			fail(w, 400, err)
			return
		}
	default:
		wrongMethod(w, "GET or POST")
		return
	}
	writeJSON(w, 200, m.WANView())
}

func (m *Manager) hWANCodes(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/wan/codes"), "/")
	switch {
	case r.Method == http.MethodDelete && id != "":
		if err := m.RevokeCode(id); err != nil {
			fail(w, 404, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	case r.Method == http.MethodPost && id == "":
		var in struct {
			For     string `json:"for"`
			Note    string `json:"note"`
			Hours   int    `json:"hours"`
			MaxUses int    `json:"max_uses"`
		}
		if r.ContentLength != 0 {
			if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil && err != io.EOF {
				fail(w, 400, err)
				return
			}
		}
		code, c, err := m.NewJoinCode(in.For, in.Note, in.Hours, in.MaxUses, false)
		if err == errWANOff {
			writeJSON(w, 400, map[string]string{"error": err.Error(), "code": "wan_off"})
			return
		}
		if err != nil {
			fail(w, 400, err)
			return
		}
		m.mu.Lock()
		out := map[string]interface{}{"id": c.ID, "code": code, "expires": c.Expires, "max_uses": c.MaxUses, "public_url": m.publicURL()}
		m.commandsOut(out, true, code)
		m.mu.Unlock()
		writeJSON(w, 200, out)
	default:
		if id == "" {
			wrongMethod(w, "POST")
		} else {
			wrongMethod(w, "DELETE")
		}
	}
}

// enrollCommands are the commands shown under Add a machine, one line each
// that nobody edits: the manager picks the build (/dl/auto) from what the
// machine reports. Two of each (the owner, 2026-12-15: the one line for
// every system had become far too long): "linux", "windows" and "hyperv"
// are short, for Linux whose curl (7.39 or newer) or wget can check the
// manager's key, and for 64-bit Windows 10 / Server 2016 and newer; "linux_old", "windows_old" and "hyperv_old" are for older ones
// and carry the ways round what those cannot do. remote: for a machine at another site (public address, a
// join code, and downloads whose TLS certificate is pinned because they
// cross the internet). "run_linux"/"run_windows" are the second halves, for
// a file downloaded by hand. m.mu held.
func (m *Manager) enrollCommands(remote bool, cred string) map[string]string {
	base := fmt.Sprintf("https://%s:%d", m.advertise(), m.cfg.HTTPPort)
	u := m.ManagerURL()
	plain := strings.Replace(base, "https://", "http://", 1)
	var linuxGet, psCheck string
	// A system too old for the agent is told so before anything is
	// downloaded (its curl would only say "SSL connect error": seen on
	// CentOS 5.4). Plain sh, no "!" (an interactive bash reads it as
	// history): 2.6.32 and later 2.6 pass, the rest of 2.6 and all before.
	const linuxAge = "case \"$(uname -r)\" in 2.6.3[2-9]*|2.6.[4-9][0-9]*) ;; [01].*|2.[0-5].*|2.6.*) echo \"hcimig: Linux $(uname -r): " + tooOldText + ".\"; false;; esac && "
	// The program runs as root: it comes only from this manager, on the
	// LAN and over the public address alike. curl pins the manager's key
	// where it can. A curl too old for --pinnedpubkey (RHEL/CentOS 6 and
	// 7) downloads unpinned, and then the SHA-256 check of the file (the
	// builds this manager serves) is what refuses a substituted program.
	// A curl that cannot speak TLS 1.2 at all (RHEL/CentOS 6 before 6.7:
	// curl 7.19.7 with NSS ends with "(35) SSL connect error") leaves it
	// to wget, which on those systems can (proven on CentOS 6.6). wget
	// checks no certificate here; the SHA-256 check is again what refuses
	// anything that is not a build of this manager. Where neither has TLS
	// 1.2 (SUSE 11, Ubuntu 12.04 and their like) the file comes over plain HTTP from the same port
	// (plainport.go), under the same check. Before 2026-12-05 the
	// command for a remote source had neither: it named --pinnedpubkey
	// outright and so could not run on those systems at all.
	var spkis, fps []string
	if remote {
		base, u = m.publicBase(), m.publicURL()
		plain = strings.Replace(base, "https://", "http://", 1)
		if m.spki != "" {
			spkis = []string{m.spki}
		}
		fps = []string{strings.ToUpper(m.fp)}
		psCheck = "{param($s,$c,$h,$e) [BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash($c.GetRawCertData())).Replace('-','') -eq '" + strings.ToUpper(m.fp) + "'}"
	} else {
		// The admin port may show the console certificate (to curl, which
		// offers ALPN) or the manager's own, so both are pinned.
		spkis, fps = m.lanPins()
		psCheck = "{param($s,$c,$h,$e) @('" + strings.Join(fps, "','") + "') -contains [BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash($c.GetRawCertData())).Replace('-','')}"
	}
	pin := ""
	if len(spkis) > 0 {
		pin = fmt.Sprintf("{ curl --help all; curl --help; } 2>&1 | grep -q -- --pinnedpubkey && p='sha256//%s'; ", strings.Join(spkis, ";sha256//"))
	}
	sums := buildSumsFor(m.cfg.DistDir, "linux")
	if len(sums) == 0 {
		sums = []string{"none"} // no build to serve: the check fails closed
	}
	linuxGet = linuxAge + fmt.Sprintf("{ p=; %su=\"%s/dl/auto?os=linux&arch=$(uname -m)&kernel=$(uname -r)\"; "+
		"{ curl -fkL ${p:+--pinnedpubkey \"$p\"} -o hcimig \"$u\" || { echo 'hcimig: curl could not fetch it (too old for TLS 1.2?); trying wget'; wget -q --no-check-certificate -O hcimig \"$u\"; } || "+
		"{ echo 'hcimig: nor could wget; trying plain HTTP (the file is checked before it is run)'; h=\"http://${u#https://}\"; curl -fL -o hcimig \"$h\" || wget -q -O hcimig \"$h\"; }; } && "+
		"{ sha256sum hcimig | grep -Eq '^(%s) ' || { echo 'hcimig: the download is not a build of this manager; it was deleted and not run'; rm -f hcimig; false; }; }; } && ",
		pin, base, strings.Join(sums, "|"))
	// A Windows 7 / 2008 R2 with only its own .NET 3.5.1 and no updates
	// refuses the number (a Windows 7 and a 2008 R2 on the lab, 2026-12-14):
	// the file then comes over plain HTTP from the same port
	// (plainport.go). Either way it is run only when its SHA-256 is that of
	// a Windows build of this manager. Where the plain way is blocked too:
	// one sentence, with the way that is left.
	winSums := buildSumsFor(m.cfg.DistDir, "windows")
	if len(winSums) == 0 {
		winSums = []string{"none"} // no build to serve: the check fails closed
	}
	const psNoGet = "hcimig: this Windows could not fetch the agent, neither over HTTPS (it may have no TLS 1.2) nor over plain HTTP. Fetch the Windows program (the older-Windows one) on another computer from the downloads beside this command, copy it here as hcimig.exe, and run it with the short command shown there."
	// PowerShell 2.0 (Windows 7 / 2008 R2) and newer: TLS 1.2 by number
	// (3072; the name Tls12 does not exist in .NET 4.0), the real processor
	// architecture also from a 32-bit shell, the Windows version.
	psGet := func(file string) string {
		return "[Net.ServicePointManager]::ServerCertificateValidationCallback=" + psCheck + "; " +
			"$a=$env:PROCESSOR_ARCHITEW6432; if(!$a){$a=$env:PROCESSOR_ARCHITECTURE}; " +
			"$q=\"/dl/auto?os=windows&arch=$a&ver=$([Environment]::OSVersion.Version)\"; $f=\"$PWD\\" + file + "\"; $w=New-Object Net.WebClient; " +
			"try{[Net.ServicePointManager]::SecurityProtocol=3072; $w.DownloadFile(\"" + base + "$q\",$f)}" +
			"catch{Write-Host 'hcimig: HTTPS did not work here (a Windows without TLS 1.2?); trying plain HTTP (the file is checked before it is run)'; " +
			"try{$w.DownloadFile(\"" + plain + "$q\",$f)}catch{throw '" + psNoGet + "'}}; " +
			"$s=[BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash([IO.File]::ReadAllBytes($f))).Replace('-',''); " +
			"if(@('" + strings.ToUpper(strings.Join(winSums, "','")) + "') -notcontains $s){Remove-Item $f; throw 'hcimig: the download is not a build of this manager; it was deleted and not run'}; "
	}
	// Already root (a minimal system may have no sudo at all, and sudo
	// may refuse a session without a terminal): no sudo then.
	runLinux := fmt.Sprintf("chmod +x hcimig && { s=sudo; [ \"$(id -u)\" != 0 ] || s=; $s env HCIMIG_ENROLL=%s ./hcimig agent --manager '%s'; }", cred, u)
	runWin := fmt.Sprintf("$env:HCIMIG_ENROLL='%s'; .\\hcimig.exe agent --manager '%s'", cred, u)
	// The downloaded file is not left where the command was run once the
	// agent has installed itself (its own copy is the installed program):
	// 18 MB in a home folder, or in system32 for a shell opened as
	// Administrator (the lab, 2026-12-05). It stays when nothing was
	// installed (not root: the agent then runs from this very file) and
	// when the command was run in the install folder itself. The line's
	// result stays the install's.
	// 126: the server does not let this file run (a folder mounted noexec,
	// fapolicyd, KYSEC). The system only says "permission denied", and the
	// file is needed to allow it, so it stays.
	const refused = "echo 'hcimig: programs may not run in this folder. Use /usr/local/sbin; fapolicyd, KYSEC: operations guide 12.3'"
	tidyLinux := "; r=$?; [ $r != 126 ] || " + refused + "; [ \"$(pwd -P)\" = /usr/local/sbin ] || [ ! -x /usr/local/sbin/hcimig ] || rm -f hcimig; (exit $r)"
	tidyWin := "; $d=$env:ProgramW6432; if(!$d){$d=$env:ProgramFiles}; if((Test-Path \"$d\\hcimig\\hcimig.exe\") -and ((Get-Location).Path -ne \"$d\\hcimig\")){Remove-Item .\\hcimig.exe -ErrorAction SilentlyContinue}"
	// The short ones. Linux, and a Windows at another site: the connection
	// is pinned to the manager's key, so the file needs no check of its own.
	// Windows on the manager's own network: pinning a certificate takes half
	// the line in PowerShell, so the file comes over plain HTTP
	// (plainport.go) and Get-FileHash decides whether it is run. That line
	// has only commands of Windows' own in it: where a company controls which
	// programs run (App Control), PowerShell refuses New-Object and the calls
	// of .NET (Constrained Language Mode), also to an administrator. Without
	// its progress bar the download takes seconds, not minutes (PowerShell
	// 5.1). A failed download does not end a line in PowerShell: the next
	// statement looks whether a file came, so one that an interrupted attempt
	// left behind goes first. No script is fetched and run blind:
	// the line shows all it does, and security programs block that form.
	// The file has another name than the installed program, so that it can
	// be deleted afterwards wherever the line is run. "command -v sudo" is
	// empty on a minimal system without sudo (run as root there).
	// A short line that is run on a system it is not for says so, and what to
	// do instead: the page asks for the system before it shows a line, but a
	// line is also passed on by mail. Windows says its version in every
	// language with a blank before it ("cmd /c ver"), and only a 64-bit one has
	// ProgramW6432; both work in PowerShell 2.0 and under App Control.
	old := map[string]string{
		"linux":   linuxGet + runLinux + tidyLinux,
		"windows": psGet("hcimig.exe") + runWin + tidyWin,
		"hyperv":  psGet("hcimig.exe") + fmt.Sprintf("$env:HCIMIG_ENROLL='%s'; .\\hcimig.exe hyperv-host --manager '%s'", cred, u),
	}
	now := old
	winSum := strings.ToUpper(buildSumOf(filepath.Join(m.cfg.DistDir, "hcimig-windows-amd64.exe")))
	if len(spkis) > 0 && len(fps) > 0 {
		host, port, err := net.SplitHostPort(strings.TrimPrefix(base, "https://"))
		if err != nil {
			host, port = strings.TrimPrefix(base, "https://"), "443"
		}
		win := func(args string) string {
			const file, q = "hcimig-agent.exe", "/dl/auto?os=windows&arch=amd64&ver=10.0"
			nothing := "{'hcimig: no program came from " + host + ". Open TCP " + port + " from this machine to it, then run the line again'}"
			run := "$env:HCIMIG_ENROLL='" + cred + "'; & $f " + args + " --manager '" + u + "'"
			f := "$f=\"$PWD\\" + file + "\"; del $f -ea 0; "
			const here = "if(!$env:ProgramW6432 -or \"$(cmd /c ver)\" -match ' 6\\.'){'hcimig: this line is for 64-bit Windows 10, Server 2016 and newer. Choose this Windows on the page and copy its line'}else{"
			if !remote {
				return here + f + "&{$ProgressPreference='SilentlyContinue'; iwr -UseBasicParsing '" + plain + q + "' -OutFile $f}; " +
					"if(!(Test-Path $f))" + nothing + "elseif((Get-FileHash $f).Hash -eq '" + winSum + "'){" + run + "}else{'hcimig: not the program of this manager, so it was not run. Copy the command again'}; del $f -ea 0}"
			}
			return here + "$m=[Net.ServicePointManager]; $m::SecurityProtocol=3072; $m::ServerCertificateValidationCallback={'" + strings.Join(fps, "','") + "' -contains ([BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash($args[1].GetRawCertData())) -replace '-')}; " +
				f + "(New-Object Net.WebClient).DownloadFile('" + base + q + "',$f); if(Test-Path $f){" + run + "; del $f}else" + nothing + "}"
		}
		linuxNone := "{ r=$?; echo 'hcimig: the program did not come (see above). An older Linux? Choose it on the page and copy its line. No connection? Open TCP " + port + " from here to " + host + "'; (exit $r); }" // the exit code stays the download's
		now = map[string]string{
			// wget: a standard Debian and an Ubuntu desktop have no curl. It
			// checks the same key. The line's result is the agent's own.
			"linux": fmt.Sprintf("u=\"%s/dl/auto?os=linux&arch=$(uname -m)&kernel=$(uname -r)\"; k='sha256//%s'; "+
				"{ curl -fk --pinnedpubkey \"$k\" -o hcimig-agent \"$u\" || wget --no-check-certificate --pinnedpubkey \"$k\" -O hcimig-agent \"$u\" || "+linuxNone+"; } && chmod +x hcimig-agent && "+
				"$(command -v sudo) env HCIMIG_ENROLL=%s ./hcimig-agent agent --manager '%s'; r=$?; [ $r = 126 ] && "+refused+" || rm -f hcimig-agent; (exit $r)", base, strings.Join(spkis, ";sha256//"), cred, u),
			"windows": win("agent"),
			"hyperv":  win("hyperv-host"),
		}
		if !remote && winSum == "" { // no such build to serve
			now["windows"], now["hyperv"] = old["windows"], old["hyperv"]
		}
	}
	return map[string]string{
		"linux":       now["linux"],
		"windows":     now["windows"],
		"hyperv":      now["hyperv"],
		"linux_old":   old["linux"],
		"windows_old": old["windows"],
		"hyperv_old":  old["hyperv"],
		"run_linux":   runLinux,
		"run_windows": runWin,
		"vmware":      fmt.Sprintf("export VSPHERE_USER='administrator@vsphere.local' VSPHERE_PASS='...' HCIMIG_ENROLL=%s\n./hcimig agent --vsphere https://VCENTER-OR-ESXI --vm NAME --manager '%s'", cred, u),
		"nutanix":     fmt.Sprintf("export NUTANIX_USER='admin' NUTANIX_PASS='...' HCIMIG_ENROLL=%s\n./hcimig agent --nutanix https://PRISM:9440 --vm NAME --manager '%s'", cred, u),
	}
}

// lanPins: the keys (curl's base64 form) and certificate fingerprints
// (upper-case hex, PowerShell's form) the admin port may show: the
// manager's own and the console certificate. m.mu held.
func (m *Manager) lanPins() (spkis, fps []string) {
	if m.spki != "" {
		spkis = append(spkis, m.spki)
	}
	if m.fp != "" {
		fps = append(fps, strings.ToUpper(strings.ReplaceAll(m.fp, ":", "")))
	}
	m.ccMu.Lock()
	if c := m.console; c != nil && c.cert != nil && len(c.cert.Certificate) > 0 {
		if s := spkiOf(c.cert.Certificate[0]); s != "" {
			spkis = append(spkis, s)
		}
		sum := sha256.Sum256(c.cert.Certificate[0])
		fps = append(fps, strings.ToUpper(hex.EncodeToString(sum[:])))
	}
	m.ccMu.Unlock()
	return spkis, fps
}

// commandsOut adds the commands, the manual downloads and the second halves
// to an API answer. m.mu held.
func (m *Manager) commandsOut(out map[string]interface{}, remote bool, cred string) {
	cmds := m.enrollCommands(remote, cred)
	for k, v := range cmds {
		if !strings.HasPrefix(k, "run_") {
			out[k] = v
		}
	}
	out["run"] = map[string]string{"linux": cmds["run_linux"], "windows": cmds["run_windows"]}
	base := fmt.Sprintf("https://%s:%d", m.advertise(), m.cfg.HTTPPort)
	if remote {
		base = m.publicBase()
	}
	out["downloads"] = downloadsView(base)
}

// spkiOf is the base64 SHA-256 of a certificate's public key (curl's
// --pinnedpubkey form).
func spkiOf(der []byte) string {
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Tuning changes timings, for tests and rehearsals only. Zero fields keep
// the current value.
type Tuning struct {
	Tick          time.Duration   // scheduler loop
	RetryBackoff  []time.Duration // pauses before automatic tries 1..n
	AuthTimeout   time.Duration   // relay handshake on the public listener
	HeaderTimeout time.Duration   // TLS + request headers on the public listener
	Now           func() time.Time
}

// Tune applies t.
func (m *Manager) Tune(t Tuning) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.Tick > 0 {
		m.tick = t.Tick
	}
	if len(t.RetryBackoff) > 0 {
		m.retryBackoff = t.RetryBackoff
	}
	if t.AuthTimeout > 0 {
		m.authTimeout = t.AuthTimeout
	}
	if t.HeaderTimeout > 0 {
		m.pubHeaderTimeout = t.HeaderTimeout
	}
	if t.Now != nil {
		m.now = t.Now
	}
}
