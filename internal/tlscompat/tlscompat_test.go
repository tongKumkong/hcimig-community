package tlscompat

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A server that offers only RSA key exchange, as the 6.11.3 platform did:
// Go's default refuses it with "handshake failure"; the fallback reaches
// it, once per address, and is said.
func TestRSAOnlyServer(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	srv.TLS = &tls.Config{MaxVersion: tls.VersionTLS12, CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_256_CBC_SHA}}
	srv.StartTLS()
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")

	plain := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	if _, err := plain.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "handshake failure") {
		t.Fatalf("Go's default should be refused as in the field: %v", err)
	}
	var said []string
	OnLegacy(func(a string) { said = append(said, a) })
	defer OnLegacy(nil)
	hc := &http.Client{Transport: Transport(&http.Transport{}, &tls.Config{InsecureSkipVerify: true})}
	for i := 0; i < 2; i++ {
		r, err := hc.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if string(b) != "ok" {
			t.Fatalf("%q", b)
		}
		hc.CloseIdleConnections()
	}
	if len(said) != 1 || said[0] != addr || !Legacy(addr) {
		t.Fatalf("said %v", said)
	}
}

// A modern server never gets the RSA suites, and a pin that refuses the
// certificate is not retried.
func TestModernServerAndPin(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")
	c, err := Dial(context.Background(), nil, "tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	st := c.ConnectionState()
	c.Close()
	for _, id := range rsaKex {
		if st.CipherSuite == id {
			t.Fatal("an RSA suite with a modern server")
		}
	}
	if Legacy(addr) {
		t.Fatal("remembered as legacy")
	}
	pin := errors.New("the certificate does not match the pin")
	bad := &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: func([][]byte, [][]*x509.Certificate) error { return pin }}
	if _, err := Dial(context.Background(), nil, "tcp", addr, bad); err == nil || !strings.Contains(err.Error(), "does not match the pin") || Legacy(addr) {
		t.Fatalf("a refused pin: %v", err)
	}
}
