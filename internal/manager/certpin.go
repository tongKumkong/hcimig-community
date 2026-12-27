package manager

// Certificates of the platforms the manager signs in to (round 10).
//
// A connection added without a thumbprint used to verify nothing. Now the
// certificate the server shows when the connection is added is pinned
// ("pin on first use"): its SHA-256 goes into Thumbprint, which every client
// (vSphere, HCI, Nutanix, SCP, and the collector's readers through attach)
// already enforces on every call. It is kept when the password is entered
// again under the same name and address (after a manager restart).
//
// A connection without a pin (an older release added it and its server did
// not answer while the manager started) signs in nowhere: its sign-in is
// refused with a sentence that says how to accept the certificate, and its
// check shows the certificate the server shows now, for an admin to accept
// on the card (or the connection is signed in to again, which pins).
//
// A different certificate later is refused with a plain sentence and kept
// as certificate_changed; an admin accepts it (POST
// /api/connections/{name}/certificate, audited). Only when the pinned
// certificate and the new one are both valid for the address under the
// system's certificate authorities is the new one taken by itself (a CA
// certificate renewed), audited as connection.certificate-renewed.
//
// Hyper-V hosts are not signed in to: the host agent calls the manager
// (its own pinned TLS), so there is no WinRM certificate to pin.

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hcimig/internal/tlscompat"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/trace"
)

// CertPin is the certificate a connection trusts.
type CertPin struct {
	SHA256   string    `json:"sha256"`
	By       string    `json:"by"` // first-use | given | accepted | renewed
	At       time.Time `json:"at"`
	CA       bool      `json:"ca"` // valid for the address under the system's authorities when pinned
	Subject  string    `json:"subject,omitempty"`
	Issuer   string    `json:"issuer,omitempty"`
	NotAfter time.Time `json:"not_after,omitempty"`
}

// CertSeen is a certificate a server showed.
type CertSeen struct {
	SHA256   string    `json:"sha256"`
	SHA1     string    `json:"-"`
	At       time.Time `json:"at"`
	CA       bool      `json:"ca"`
	Subject  string    `json:"subject,omitempty"`
	Issuer   string    `json:"issuer,omitempty"`
	NotAfter time.Time `json:"not_after,omitempty"`
}

// certRoots: nil = the system's (tests set their own).
var certRoots *x509.CertPool

// peekCert reads the certificate a server shows (no sign-in).
func peekCert(addr, serverName string) (*CertSeen, error) {
	u, err := url.Parse(addr)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	name := serverName
	if name == "" {
		name = u.Hostname()
	}
	d := &net.Dialer{Timeout: peekTimeout}
	conn, err := tlscompat.Dial(context.Background(), d, "tcp", host, &tls.Config{InsecureSkipVerify: true, ServerName: name}) // read, then pinned
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %v", host, err)
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return nil, errors.New("the server showed no certificate")
	}
	s256, s1 := sha256.Sum256(certs[0].Raw), sha1.Sum(certs[0].Raw)
	seen := &CertSeen{SHA256: hex.EncodeToString(s256[:]), SHA1: hex.EncodeToString(s1[:]), At: time.Now().UTC(),
		Subject: certs[0].Subject.String(), Issuer: certs[0].Issuer.String(), NotAfter: certs[0].NotAfter}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	_, verr := certs[0].Verify(x509.VerifyOptions{DNSName: name, Intermediates: inter, Roots: certRoots})
	seen.CA = verr == nil
	return seen, nil
}

func normFP(s string) string {
	return strings.NewReplacer(":", "", " ", "", "-", "").Replace(strings.ToLower(strings.TrimSpace(s)))
}

// matches: the pin names this certificate (SHA-256, or the SHA-1 a user
// may have typed for vSphere or Nutanix).
func (s *CertSeen) matches(pin string) bool {
	p := normFP(pin)
	return p == s.SHA256 || p == s.SHA1
}

// pinOnAdd fills the connection's pin before its first sign-in: the
// thumbprint typed, else the pin of the same connection (same address)
// before, else the certificate the server shows now. Not under m.mu.
func (m *Manager) pinOnAdd(c *Connection, old *Connection) error {
	switch {
	case c.Thumbprint != "":
		c.Thumbprint = normFP(c.Thumbprint)
		c.Cert = &CertPin{SHA256: c.Thumbprint, By: "given", At: time.Now().UTC()}
		if old != nil && old.Cert != nil && old.Thumbprint == c.Thumbprint {
			c.Cert = old.Cert
		}
		return nil
	case old != nil && old.Thumbprint != "" && strings.EqualFold(old.URL, c.URL):
		c.Thumbprint, c.Cert = old.Thumbprint, old.Cert
		return nil
	}
	seen, err := peekCert(c.URL, c.ServerName)
	if err != nil {
		return err
	}
	c.Thumbprint = seen.SHA256
	c.Cert = &CertPin{SHA256: seen.SHA256, By: "first-use", At: seen.At, CA: seen.CA, Subject: seen.Subject, Issuer: seen.Issuer, NotAfter: seen.NotAfter}
	m.tr.Event(trace.Info, "connection", fmt.Sprintf("the certificate of %s (%s) is pinned: SHA-256 %s", c.Name, c.URL, seen.SHA256),
		trace.F{"connection": c.Name, "sha256": seen.SHA256, "ca": seen.CA, "subject": seen.Subject})
	return nil
}

// needsPin: the connection signs in over TLS to a platform whose client
// would accept any certificate without a pin, and none is pinned for it.
// Its sign-in is sent nowhere until a certificate is pinned.
func (c *Connection) needsPin() bool {
	switch c.Kind {
	case "vsphere", "nutanix", "hci", "scp":
	default:
		return false
	}
	return c.Thumbprint == "" && strings.HasPrefix(strings.ToLower(c.URL), "https://")
}

// pinText: why a connection without a pin is not signed in to, and what
// to do.
func (c *Connection) pinText() string {
	return fmt.Sprintf("no certificate is trusted for %s yet, so its sign-in is not sent to it: an admin accepts the certificate the server shows on the connection's card, or signs in to the connection again", c.Name)
}

// pinWanted: the check of a connection without a pin. It reads the
// certificate the server shows (no sign-in) and keeps it as the one to
// accept on the card; the report says that nothing is sent until then.
// Not under m.mu.
func (m *Manager) pinWanted(c *Connection) *compat.Report {
	m.mu.Lock()
	url, sn, name, kind, text := c.URL, c.ServerName, c.Name, c.Kind, c.pinText()
	m.mu.Unlock()
	ck := compat.Check{ID: "certificate", Title: "A certificate is trusted for this server", Core: true, Status: compat.Fail,
		Detail: text, Blocks: "nothing is sent to this server",
		Fix: "an admin compares the certificate the card shows with the server's own and accepts it, or signs in to the connection again"}
	seen, err := peekCert(url, sn)
	if err != nil {
		ck.Detail += ". Its certificate could not be read now: " + err.Error()
		ck.Fix = "make sure the server is reachable, then check the connection again to see its certificate; or sign in to the connection again"
	} else {
		m.mu.Lock()
		if cur := m.Conns[name]; cur != nil && cur.needsPin() && (cur.CertChanged == nil || cur.CertChanged.SHA256 != seen.SHA256) {
			cur.CertChanged = seen
			m.save()
		}
		m.mu.Unlock()
		ck.Detail += fmt.Sprintf(". It shows SHA-256 %s (%s, issued by %s)", seen.SHA256, seen.Subject, seen.Issuer)
	}
	m.tr.Event(trace.Warn, "connection", text, trace.F{"connection": name})
	r := &compat.Report{Kind: kind, Target: name, When: time.Now().UTC(), Checks: []compat.Check{ck}}
	r.Finish()
	return r
}

// peekTimeout: how long reading a server's certificate may wait to
// connect; pinStartWait: how long the start waits for the pins of
// connections an older release added.
var (
	peekTimeout  = 15 * time.Second
	pinStartWait = 5 * time.Second
)

// pinMissing pins the certificate of connections an older release added
// without one (their first use under this release). It runs inside New,
// before anything else uses the connections (they are read without the
// lock when a platform client is made, so a pin must not change under
// them): the servers are asked in parallel and the start waits at most
// pinStartWait; one that has not answered by then is pinned at the next
// start; until then it is not signed in to (needsPin) and its card asks
// for its certificate to be accepted. It reports whether a pin was added.
// No other goroutine runs yet.
func (m *Manager) pinMissing() bool {
	var todo []*Connection
	for _, c := range m.Conns {
		if c.Thumbprint == "" && c.Kind != "hyperv" && strings.HasPrefix(c.URL, "https://") {
			todo = append(todo, c)
		}
	}
	if len(todo) == 0 {
		return false
	}
	type found struct {
		c    *Connection
		seen *CertSeen
	}
	ch := make(chan found, len(todo))
	sem := make(chan struct{}, 32)
	for _, c := range todo {
		go func(c *Connection, url, sn string) {
			sem <- struct{}{}
			defer func() { <-sem }()
			seen, err := peekCert(url, sn)
			if err != nil {
				seen = nil // tried again at the next start; until then it signs in nowhere (needsPin)
			}
			ch <- found{c, seen}
		}(c, c.URL, c.ServerName)
	}
	deadline := time.After(pinStartWait)
	added := false
	for range todo {
		select {
		case f := <-ch:
			if s := f.seen; s != nil {
				f.c.Thumbprint = s.SHA256
				f.c.Cert = &CertPin{SHA256: s.SHA256, By: "first-use", At: s.At, CA: s.CA, Subject: s.Subject, Issuer: s.Issuer, NotAfter: s.NotAfter}
				added = true
			}
		case <-deadline:
			return added // the late answers are dropped (ch is buffered)
		}
	}
	return added
}

// errCertChanged: the server shows another certificate than the pinned one.
type errCertChanged struct {
	name string
	pin  string
	seen *CertSeen
}

func (e *errCertChanged) Error() string {
	return fmt.Sprintf("the certificate of %s changed since it was added: it was SHA-256 %s, it is now %s (%s, issued by %s). Nothing was sent to it. If the change is expected (a new certificate on the server), an admin accepts the new one on the connection's card; otherwise someone may be in between",
		e.name, shortFP(e.pin), shortFP(e.seen.SHA256), e.seen.Subject, e.seen.Issuer)
}

func shortFP(s string) string {
	if len(s) > 16 {
		return s[:16] + "…"
	}
	return s
}

// certCheck: after a failed call, is the reason a changed certificate? It
// records it on the connection and answers with the plain sentence; a CA
// certificate renewed is taken (and audited), and retry says to try again.
// Not under m.mu.
func (m *Manager) certCheck(c *Connection) (retry bool, err error) {
	m.mu.Lock()
	pin, url, sn, name := c.Thumbprint, c.URL, c.ServerName, c.Name
	m.mu.Unlock()
	if pin == "" {
		return false, nil
	}
	seen, perr := peekCert(url, sn)
	if perr != nil || seen.matches(pin) {
		m.mu.Lock()
		if perr == nil {
			c.CertChanged = nil
		}
		m.mu.Unlock()
		return false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.Cert != nil && c.Cert.CA && seen.CA {
		c.Thumbprint = seen.SHA256
		c.Cert = &CertPin{SHA256: seen.SHA256, By: "renewed", At: seen.At, CA: true, Subject: seen.Subject, Issuer: seen.Issuer, NotAfter: seen.NotAfter}
		c.CertChanged = nil
		m.save()
		m.auditActor("manager", "", "connection.certificate-renewed", name, "", trace.F{"from": pin, "to": seen.SHA256, "subject": seen.Subject, "issuer": seen.Issuer})
		m.tr.Event(trace.Info, "connection", fmt.Sprintf("the certificate of %s was renewed under a certificate authority; the new one is pinned", name), trace.F{"connection": name, "sha256": seen.SHA256})
		return true, nil
	}
	if c.CertChanged == nil || c.CertChanged.SHA256 != seen.SHA256 {
		c.CertChanged = seen
		m.save()
		m.tr.Event(trace.Error, "connection", (&errCertChanged{name, pin, seen}).Error(), trace.F{"connection": name, "pinned": pin, "seen": seen.SHA256})
	}
	return false, &errCertChanged{name, pin, seen}
}

// certView: what the card shows. m.mu held.
func certView(c *Connection, cv map[string]interface{}) {
	if c.Cert != nil {
		cv["certificate"] = c.Cert
	} else if c.Thumbprint != "" {
		// Pinned by a release that kept the fingerprint only.
		cv["certificate"] = &CertPin{SHA256: normFP(c.Thumbprint), By: "given"}
	}
	if c.CertChanged != nil {
		cv["certificate_changed"] = c.CertChanged
	}
	if c.needsPin() {
		cv["certificate_unpinned"] = true
	}
	if c.Refused != nil && !c.Refused.soon {
		cv["sign_in_refused"] = c.Refused // signin.go
	}
	if l := c.Licences; l != nil && len(l.Ends) > 0 {
		cv["licence_ends"] = l.Ends
	}
}

// hCertificate: POST /api/connections/{name}/certificate {"accept": sha256}
// (admin only): the certificate the server shows now becomes the pinned
// one. It must be the one the card shows (no blind accept).
func (m *Manager) hCertificate(w http.ResponseWriter, r *http.Request, c *Connection) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var in struct {
		Accept string `json:"accept"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in); err != nil || normFP(in.Accept) == "" {
		fail(w, 400, errors.New(`give {"accept": "<the SHA-256 the card shows>"}`))
		return
	}
	m.mu.Lock()
	url, sn := c.URL, c.ServerName
	m.mu.Unlock()
	seen, err := peekCert(url, sn)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if !seen.matches(in.Accept) {
		fail(w, 409, fmt.Errorf("the server shows SHA-256 %s now, not %s: look again before accepting", seen.SHA256, normFP(in.Accept)))
		return
	}
	m.mu.Lock()
	from := c.Thumbprint
	c.Thumbprint = seen.SHA256
	c.Cert = &CertPin{SHA256: seen.SHA256, By: "accepted", At: seen.At, CA: seen.CA, Subject: seen.Subject, Issuer: seen.Issuer, NotAfter: seen.NotAfter}
	c.CertChanged = nil
	if from == "" {
		// Readers a collector started without a pin take this one at
		// their next start.
		m.resendAttach(c, "the accepted certificate", false)
	}
	m.save()
	m.mu.Unlock()
	m.auditResult(r, "connection.certificate-accepted", c.Name, "", trace.F{"from": from, "to": seen.SHA256, "subject": seen.Subject, "issuer": seen.Issuer})
	writeJSON(w, 200, map[string]interface{}{"name": c.Name, "certificate": c.Cert})
}
