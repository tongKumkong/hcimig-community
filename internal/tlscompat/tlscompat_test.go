package tlscompat

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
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
	OnLegacy(func(a string, l Level) { said = append(said, a) })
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

// A server that offers only RSA key exchange and closes the connection
// without an alert when the client offers none of its suites, as VMware
// ESXi 6.0 and its vCenter do (field, 2026-12-21: "EOF" in 3 ms): the
// fallback reaches it too.
func TestRSAOnlyServerThatHangsUp(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	base := &tls.Config{MaxVersion: tls.VersionTLS12, CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_128_GCM_SHA256}}
	srv.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		for _, s := range h.CipherSuites {
			if s == tls.TLS_RSA_WITH_AES_128_GCM_SHA256 {
				return nil, nil
			}
		}
		h.Conn.Close() // no alert: the client reads EOF
		return nil, errors.New("no common suite")
	}, MaxVersion: base.MaxVersion, CipherSuites: base.CipherSuites}
	srv.StartTLS()
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")

	if _, err := dialOnce(context.Background(), nil, "tcp", addr, &tls.Config{InsecureSkipVerify: true}); err == nil || !HungUp(err) {
		t.Fatalf("the first attempt should end with the server hanging up: %v", err)
	}
	c, err := Dial(context.Background(), nil, "tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	st := c.ConnectionState()
	c.Close()
	if st.CipherSuite != tls.TLS_RSA_WITH_AES_128_GCM_SHA256 || st.Version != tls.VersionTLS12 || !Legacy(addr) {
		t.Fatalf("suite %#x version %#x legacy %v", st.CipherSuite, st.Version, Legacy(addr))
	}
}

// A host that is down is not tried a second time.
func TestNotRefused(t *testing.T) {
	for _, s := range []string{"dial tcp 192.0.2.1:443: connect: connection refused", "dial tcp 192.0.2.1:443: i/o timeout", "x509: certificate signed by unknown authority"} {
		if refused(errors.New(s)) {
			t.Errorf("%s counted as a refusal", s)
		}
	}
	for _, s := range []string{"EOF", "read tcp 10.0.0.1:5->10.0.0.2:443: read: connection reset by peer", "remote error: tls: handshake failure"} {
		if !refused(errors.New(s)) {
			t.Errorf("%s not counted as a refusal", s)
		}
	}
}

// A server that speaks only TLS 1.0, as ESXi 5.x-era stacks do: the third
// step reaches it, with AES and the pin still checked; a pin that refuses
// its certificate stops the ladder at once.
func TestTLS10OnlyServer(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS10}
	srv.StartTLS()
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")
	var said []Level
	OnLegacy(func(a string, l Level) { said = append(said, l) })
	defer OnLegacy(nil)
	bad := &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: func([][]byte, [][]*x509.Certificate) error {
		return errors.New("the certificate does not match the pin")
	}}
	if _, err := Dial(context.Background(), nil, "tcp", addr, bad); err == nil || !strings.Contains(err.Error(), "pin") || Legacy(addr) {
		t.Fatalf("a refused pin on the old protocol: %v", err)
	}
	c, err := Dial(context.Background(), nil, "tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	st := c.ConnectionState()
	c.Close()
	if st.Version != tls.VersionTLS10 || LevelOf(addr) != OldProtocol || len(said) != 1 || said[0] != OldProtocol {
		t.Fatalf("version %#x level %v said %v", st.Version, LevelOf(addr), said)
	}
	// Remembered: the next connection goes straight to it.
	c, err = Dial(context.Background(), nil, "tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if len(said) != 1 {
		t.Fatalf("said again: %v", said)
	}
}

// Every step refused: the error reads as the first refusal and says what
// else was tried.
func TestLadderError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, err = Dial(context.Background(), nil, "tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	var le *LadderError
	if !errors.As(err, &le) || !(strings.HasPrefix(err.Error(), "EOF") || strings.Contains(strings.SplitN(err.Error(), "(", 2)[0], "connection reset")) || !strings.Contains(err.Error(), "TLS 1.0/1.1") || !HungUp(err) {
		t.Fatalf("%v", err)
	}
}
