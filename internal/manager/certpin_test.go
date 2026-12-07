package manager

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/compat"
)

// swapServer: an HTTPS server on 127.0.0.1 whose certificate a test swaps.
type swapServer struct {
	url  string
	cert atomic.Value // *tls.Certificate
}

func newCert(t *testing.T, cn string) (*tls.Certificate, string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	leaf, _ := x509.ParseCertificate(der)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k, Leaf: leaf}, hex.EncodeToString(sum[:])
}

func newSwapServer(t *testing.T, c *tls.Certificate) *swapServer {
	s := &swapServer{}
	s.cert.Store(c)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		return s.cert.Load().(*tls.Certificate), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close() })
	s.url = "https://" + ln.Addr().String()
	return s
}

// pinKind signs in by calling the server with the connection's pin, as the
// real clients do (vmware, hci, nutanix, scp).
type pinKind struct{ listKind }

func (pinKind) signIn(m *Manager, c *Connection) (string, error) {
	want := c.Thumbprint
	cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			sum := sha256.Sum256(raw[0])
			if want != "" && hex.EncodeToString(sum[:]) != want {
				return errors.New("certificate does not match the pin")
			}
			return nil
		}}}}
	resp, err := cl.Get(c.URL)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	return "pinned test platform", nil
}

func (pinKind) check(m *Manager, c *Connection, _ bool, _ checkOpts) *compat.Report {
	r := &compat.Report{Kind: "pin-k", Target: c.Name}
	ck := compat.Check{ID: "signin", Title: "Sign in", Core: true, Status: compat.OK}
	if _, err := (pinKind{}).signIn(m, c); err != nil {
		ck.Status, ck.Detail = compat.Fail, err.Error()
	}
	r.Checks = append(r.Checks, ck)
	r.Finish()
	return r
}

// Pin on first use: the certificate seen when the connection is added is
// pinned and shown; a different one later is refused with a plain sentence
// and shown on the card; the password entered again does not re-pin; an
// admin accepts the new one (audited), only the one the server shows.
func TestCertificatePinnedOnFirstUse(t *testing.T) {
	connKinds["pin-k"] = pinKind{}
	t.Cleanup(func() { delete(connKinds, "pin-k") })
	m, srv := testManager(t)
	certA, fpA := newCert(t, "platform-a")
	s := newSwapServer(t, certA)
	add := map[string]string{"name": "plat", "kind": "pin-k", "url": s.url, "user": "u", "password": "p-long-enough"}
	code, out := api(t, m, srv, "POST", "/api/connections", add)
	if code != 200 {
		t.Fatalf("add: %d %v", code, out)
	}
	cert, _ := out["certificate"].(map[string]interface{})
	if cert["sha256"] != fpA || cert["by"] != "first-use" || cert["ca"] != false {
		t.Fatalf("pin %v, want %s", cert, fpA)
	}
	waitChecked(t, m, "plat")

	// The server shows another certificate.
	certB, fpB := newCert(t, "someone-else")
	s.cert.Store(certB)
	code, out = api(t, m, srv, "POST", "/api/connections", add)
	msg, _ := out["error"].(string)
	if code == 200 || !strings.Contains(msg, "the certificate of plat changed since it was added") {
		t.Fatalf("changed certificate: %d %v", code, out)
	}
	_, card := api(t, m, srv, "GET", "/api/connections/plat", nil)
	ch, _ := card["certificate_changed"].(map[string]interface{})
	if ch["sha256"] != fpB || card["certificate"].(map[string]interface{})["sha256"] != fpA {
		t.Fatalf("card %v", card)
	}
	if rep, err := m.checkConnection("plat", false, checkOpts{}); err != nil || rep.Verdict != compat.Blocked || !strings.Contains(rep.Checks[0].Detail, "changed since it was added") {
		t.Fatalf("check %v %+v", err, rep)
	}

	// Accept: only the certificate the server shows.
	if code, _ := api(t, m, srv, "POST", "/api/connections/plat/certificate", map[string]string{"accept": fpA}); code != 409 {
		t.Fatalf("accepted a certificate the server does not show: %d", code)
	}
	if code, out := api(t, m, srv, "POST", "/api/connections/plat/certificate", map[string]string{"accept": fpB}); code != 200 {
		t.Fatalf("accept: %d %v", code, out)
	}
	if code, out := api(t, m, srv, "POST", "/api/connections", add); code != 200 {
		t.Fatalf("after accepting: %d %v", code, out)
	}
	if !strings.Contains(auditText(t, m), "connection.certificate-accepted") {
		t.Fatal("accept not audited")
	}
}

// A certificate valid under a certificate authority, renewed under one, is
// taken by itself (audited); a self-signed one never.
func TestCACertificateRenewedIsTaken(t *testing.T) {
	m, _ := testManager(t)
	certA, fpA := newCert(t, "platform-a")
	certB, fpB := newCert(t, "platform-a")
	pool := x509.NewCertPool()
	pool.AddCert(certA.Leaf)
	pool.AddCert(certB.Leaf)
	certRoots = pool
	t.Cleanup(func() { certRoots = nil })
	s := newSwapServer(t, certA)
	c := &Connection{Name: "plat", Kind: "pin-k", URL: s.url}
	if err := m.pinOnAdd(c, nil); err != nil || c.Thumbprint != fpA || !c.Cert.CA {
		t.Fatalf("pin %v %+v", err, c.Cert)
	}
	m.mu.Lock()
	m.Conns["plat"] = c
	m.mu.Unlock()
	s.cert.Store(certB)
	if retry, err := m.certCheck(c); !retry || err != nil || c.Thumbprint != fpB || c.Cert.By != "renewed" {
		t.Fatalf("renewal: %v %v %+v", retry, err, c.Cert)
	}
	if !strings.Contains(auditText(t, m), "connection.certificate-renewed") {
		t.Fatal("not audited")
	}
	// Not under the authorities any more: refused.
	certRoots = x509.NewCertPool()
	certC, _ := newCert(t, "platform-a")
	s.cert.Store(certC)
	if _, err := m.certCheck(c); err == nil || c.Thumbprint != fpB {
		t.Fatalf("a certificate outside the authorities was taken: %v", err)
	}
}

func waitChecked(t *testing.T, m *Manager, name string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		c := m.Conns[name]
		done := c != nil && !c.checking && c.Check != nil
		m.mu.Unlock()
		if done {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
