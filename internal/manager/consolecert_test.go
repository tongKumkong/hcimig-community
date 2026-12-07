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
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"hcimig/internal/proto"
)

// makeCert returns a PEM certificate and key valid from nb to na.
func makeCert(t *testing.T, cn string, nb, na time.Time) (certPEM, keyPEM string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn}, NotBefore: nb, NotAfter: na,
		DNSNames: []string{cn}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
}

// peerFP connects like a browser (ALPN offered) or like an hcimig program
// (pinned, no ALPN) and returns the fingerprint of the certificate served.
func peerFP(t *testing.T, addr string, browser bool) string {
	t.Helper()
	cfg := &tls.Config{InsecureSkipVerify: true}
	if browser {
		cfg.NextProtos = []string{"h2", "http/1.1"}
	}
	c, err := tls.Dial("tcp", addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	sum := sha256.Sum256(c.ConnectionState().PeerCertificates[0].Raw)
	return hex.EncodeToString(sum[:])
}

func TestConsoleCertificateUploadAndServing(t *testing.T) {
	m, srv := testManager(t)
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	c := setUp(t, m, srv, "console password!")
	now := time.Now()
	good, goodKey := makeCert(t, "hcimig.example.test", now.Add(-time.Hour), now.Add(90*24*time.Hour))
	_, otherKey := makeCert(t, "other.example.test", now.Add(-time.Hour), now.Add(90*24*time.Hour))
	old, oldKey := makeCert(t, "old.example.test", now.Add(-48*time.Hour), now.Add(-24*time.Hour))

	if st, out := c.do("POST", "/api/tls", map[string]string{"cert": good, "key": otherKey}); st != 400 || !strings.Contains(out["error"].(string), "does not belong") {
		t.Fatalf("mismatched key: %d %v", st, out)
	}
	if st, out := c.do("POST", "/api/tls", map[string]string{"cert": old, "key": oldKey}); st != 400 || !strings.Contains(out["error"].(string), "expired") {
		t.Fatalf("expired certificate: %d %v", st, out)
	}
	if st, out := c.do("POST", "/api/tls", map[string]string{"cert": "hello", "key": goodKey}); st != 400 || !strings.Contains(out["error"].(string), "PEM") {
		t.Fatalf("not PEM: %d %v", st, out)
	}
	if _, out := c.do("GET", "/api/tls", nil); out["custom"] != false {
		t.Fatalf("refused certificates must not be kept: %v", out)
	}

	// Serve the admin listener with the manager's own TLS configuration.
	ln := localListen(t)
	hs := &http.Server{Handler: m.Handler(), TLSConfig: m.AdminTLS()}
	go hs.Serve(tls.NewListener(ln, hs.TLSConfig))
	t.Cleanup(func() { hs.Close() })
	addr := ln.Addr().String()
	builtin := m.fp
	if fp := peerFP(t, addr, true); fp != builtin {
		t.Fatalf("browser before upload: %s, want the built-in %s", fp, builtin)
	}

	st, out := c.do("POST", "/api/tls", map[string]string{"cert": good, "key": goodKey})
	if st != 200 || out["custom"] != true {
		t.Fatalf("good certificate: %d %v", st, out)
	}
	names, _ := out["names"].([]interface{})
	if len(names) != 2 || names[0] != "hcimig.example.test" || names[1] != "127.0.0.1" {
		t.Errorf("names: %v", names)
	}
	if strings.Contains(c.seenAll(t, "GET", "/api/tls"), "PRIVATE KEY") {
		t.Fatal("the key is returned by the API")
	}
	cf, kf := m.consoleFiles()
	for _, f := range []string{cf, kf} {
		fi, err := os.Stat(f)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, err, fi)
		}
	}
	custom := out["fingerprint"].(string)
	// Applied without a restart: a browser gets the new certificate...
	if fp := peerFP(t, addr, true); fp != custom {
		t.Fatalf("browser after upload: %s, want %s", fp, custom)
	}
	// ...hcimig's programs keep the built-in one on the same port.
	if fp := peerFP(t, addr, false); fp != builtin {
		t.Fatalf("hcimig program after upload: %s, want the built-in %s", fp, builtin)
	}
	pinned := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(builtin)}}
	resp, err := pinned.Post("https://"+addr+"/api/node/poll", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("a node pinning the built-in certificate cannot reach the node API: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("node poll without credentials: %d", resp.StatusCode)
	}
	// hcimig ctl (pinned to the built-in certificate) with the admin token.
	req, _ := http.NewRequest("GET", "https://"+addr+"/api/state", nil)
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	resp, err = pinned.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("ctl through the pinned client: %v %v", err, resp)
	}
	resp.Body.Close()

	// The key stays out of the state and of the diagnostics bundle.
	b := stateBytes(t, m.cfg.DataDir)
	if strings.Contains(string(b), "PRIVATE KEY") || strings.Contains(string(b), strings.Split(goodKey, "\n")[1]) {
		t.Fatal("the key is in state.json")
	}
	bundle := bundleText(t, srv.URL, m.Admin)
	if strings.Contains(bundle, strings.Split(goodKey, "\n")[1]) || strings.Contains(bundle, "PRIVATE KEY") {
		t.Fatal("the key is in the bundle")
	}

	// It survives a restart.
	m2, err := New(Config{DataDir: m.cfg.DataDir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m2.Close)
	m2.ccMu.Lock()
	ok := m2.console != nil && m2.console.fp == custom
	m2.ccMu.Unlock()
	if !ok {
		t.Error("the console certificate was not restored at start")
	}

	// Back to the built-in certificate.
	if st, out := c.do("DELETE", "/api/tls", nil); st != 200 || out["custom"] != false {
		t.Fatalf("delete: %d %v", st, out)
	}
	if fp := peerFP(t, addr, true); fp != builtin {
		t.Fatalf("browser after going back: %s", fp)
	}
	if _, err := os.Stat(kf); !os.IsNotExist(err) {
		t.Error("the key file stays after going back to the built-in certificate")
	}
}

// seenAll fetches a path and returns the raw body.
func (c *authClient) seenAll(t *testing.T, method, path string) string {
	t.Helper()
	req, _ := http.NewRequest(method, c.base+path, nil)
	req.Header.Set("X-Hcimig", "1")
	req.Header.Set("Cookie", cookieName+"="+c.cookie)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}
