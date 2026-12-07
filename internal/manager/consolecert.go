package manager

// The console's own certificate ("Secure address"). The manager's built-in
// certificate is self-signed, so a browser warns once. An administrator can
// give the admin listener a certificate of the organisation (PEM certificate
// and private key); it is checked before use and applied without a restart.
//
// Machines that report in pin the built-in certificate, so they must keep
// getting it on the same port. The two are told apart by the TLS hello:
// browsers always offer ALPN (h2, http/1.1); hcimig's own programs (agents,
// destination VMs, collectors, Hyper-V hosts, hcimig ctl) use Go's client
// with a pinned configuration that offers none. The public listener and the
// relay port always use the built-in certificate.

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"hcimig/internal/trace"
)

type consoleCert struct {
	cert      *tls.Certificate
	names     []string
	notBefore time.Time
	notAfter  time.Time
	subject   string
	issuer    string
	fp        string
	selfSign  bool
}

func (c *consoleCert) view(now time.Time) map[string]interface{} {
	if c == nil {
		return map[string]interface{}{"custom": false}
	}
	return map[string]interface{}{"custom": true, "names": c.names, "not_before": c.notBefore, "not_after": c.notAfter, "subject": c.subject,
		"issuer": c.issuer, "fingerprint": c.fp, "self_signed": c.selfSign, "expired": now.After(c.notAfter),
		"days_left": int(c.notAfter.Sub(now).Hours() / 24)}
}

// parseConsoleCert checks a certificate and its key before anything uses them.
func parseConsoleCert(certPEM, keyPEM []byte, now time.Time) (*consoleCert, error) {
	if !strings.Contains(string(certPEM), "-----BEGIN CERTIFICATE-----") {
		return nil, errors.New("the certificate is not in PEM form (it starts with -----BEGIN CERTIFICATE-----)")
	}
	if !strings.Contains(string(keyPEM), "PRIVATE KEY-----") {
		return nil, errors.New("the private key is not in PEM form (it starts with -----BEGIN ... PRIVATE KEY-----); an encrypted key must be decrypted first")
	}
	if strings.Contains(string(keyPEM), "ENCRYPTED") {
		return nil, errors.New("the private key is protected with a passphrase; export it without one")
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		if strings.Contains(err.Error(), "does not match") {
			return nil, errors.New("the private key does not belong to this certificate")
		}
		return nil, fmt.Errorf("the certificate or the key cannot be read: %v", strings.TrimPrefix(err.Error(), "tls: "))
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("the certificate cannot be read: %v", err)
	}
	pair.Leaf = leaf
	if now.Before(leaf.NotBefore) {
		return nil, fmt.Errorf("the certificate is not valid yet (from %s)", leaf.NotBefore.UTC().Format("2006-01-02 15:04 MST"))
	}
	if now.After(leaf.NotAfter) {
		return nil, fmt.Errorf("the certificate expired on %s", leaf.NotAfter.UTC().Format("2006-01-02"))
	}
	var names []string
	names = append(names, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		names = append(names, ip.String())
	}
	if len(names) == 0 {
		return nil, errors.New("the certificate names no address (no Subject Alternative Name): browsers would refuse it")
	}
	sum := sha256.Sum256(leaf.Raw)
	return &consoleCert{cert: &pair, names: names, notBefore: leaf.NotBefore, notAfter: leaf.NotAfter, subject: leaf.Subject.String(),
		issuer: leaf.Issuer.String(), fp: hex.EncodeToString(sum[:]), selfSign: leaf.Subject.String() == leaf.Issuer.String()}, nil
}

// loadConsoleCert restores a stored certificate at start (a broken or
// expired one is left out, with a warning).
func (m *Manager) loadConsoleCert() {
	cf, kf := m.consoleFiles()
	cb, err1 := os.ReadFile(cf)
	kb, err2 := os.ReadFile(kf)
	if err1 != nil || err2 != nil {
		return
	}
	c, err := parseConsoleCert(cb, kb, m.now())
	if err != nil {
		m.tr.Event(trace.Warn, "api", "the console certificate in the data folder is not used: "+err.Error()+"; the built-in certificate is served", nil)
		return
	}
	m.ccMu.Lock()
	m.console = c
	m.ccMu.Unlock()
}

// AdminTLS is the TLS configuration of the admin listener: the console
// certificate for browsers when one is set, the built-in one otherwise and
// always for hcimig's own programs.
func (m *Manager) AdminTLS() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		m.ccMu.Lock()
		c, b := m.console, m.builtin
		m.ccMu.Unlock()
		if c != nil && len(h.SupportedProtos) > 0 {
			return c.cert, nil
		}
		if b == nil {
			return nil, errors.New("no certificate")
		}
		return b, nil
	}}
}

// hTLS: GET the console certificate, POST {cert, key} to install one,
// DELETE to go back to the built-in certificate. The key never leaves.
func (m *Manager) hTLS(w http.ResponseWriter, r *http.Request) {
	builtin := func(out map[string]interface{}) map[string]interface{} {
		m.mu.Lock()
		out["builtin_fingerprint"] = m.fp
		m.mu.Unlock()
		return out
	}
	switch r.Method {
	case http.MethodGet:
		m.ccMu.Lock()
		v := m.console.view(m.now())
		m.ccMu.Unlock()
		writeJSON(w, 200, builtin(v))
	case http.MethodPost:
		var in struct {
			Cert string `json:"cert"`
			Key  string `json:"key"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&in); err != nil {
			fail(w, 400, errors.New("send the certificate and the private key as PEM text"))
			return
		}
		c, err := parseConsoleCert([]byte(in.Cert), []byte(in.Key), m.now())
		if err != nil {
			m.tr.Event(trace.Warn, "api", "console certificate refused: "+err.Error(), trace.F{"remote": r.RemoteAddr})
			fail(w, 400, err)
			return
		}
		cf, kf := m.consoleFiles()
		if err := writeFile0600(kf, []byte(in.Key)); err != nil {
			fail(w, 500, err)
			return
		}
		if err := writeFile0600(cf, []byte(in.Cert)); err != nil {
			fail(w, 500, err)
			return
		}
		m.ccMu.Lock()
		m.console = c
		v := c.view(m.now())
		m.ccMu.Unlock()
		m.tr.Event(trace.Info, "api", "console certificate installed for "+strings.Join(c.names, ", ")+" (valid until "+c.notAfter.UTC().Format("2006-01-02")+"); machines keep the built-in certificate",
			trace.F{"names": c.names, "not_after": c.notAfter.UTC(), "fingerprint": c.fp, "remote": r.RemoteAddr})
		writeJSON(w, 200, builtin(v))
	case http.MethodDelete:
		cf, kf := m.consoleFiles()
		os.Remove(kf)
		os.Remove(cf)
		m.ccMu.Lock()
		had := m.console != nil
		m.console = nil
		m.ccMu.Unlock()
		if had {
			m.tr.Event(trace.Info, "api", "console certificate removed: the built-in certificate is served again", trace.F{"remote": r.RemoteAddr})
		}
		writeJSON(w, 200, builtin(map[string]interface{}{"custom": false}))
	default:
		fail(w, 405, errors.New("GET, POST or DELETE"))
	}
}

// writeFile0600 replaces a file atomically, readable by the owner only.
func writeFile0600(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	os.Chmod(tmp, 0o600)
	return os.Rename(tmp, path)
}
