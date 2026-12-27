package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type got struct {
	n                int
	auth, body, time string
}

func manager(t *testing.T, code int, g *got, maxTLS uint16) (*httptest.Server, string) {
	t.Helper()
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		g.n++
		g.auth, g.body = r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"), string(b)
		g.time = r.Header.Get("X-Hcimig-Time")
		w.WriteHeader(code)
	}))
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: maxTLS}
	s.StartTLS()
	t.Cleanup(s.Close)
	sum := sha256.Sum256(s.Certificate().Raw)
	return s, strings.ToUpper(hex.EncodeToString(sum[:]))
}

func send(t *testing.T, conf string) (int, string) {
	t.Helper()
	d := t.TempDir()
	c, b := filepath.Join(d, "report.conf"), filepath.Join(d, "body")
	if err := os.WriteFile(c, []byte(conf), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte(`{"event":"ok"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	rc := run(c, b, &out)
	if strings.Contains(out.String(), "c0de") {
		t.Errorf("the report code is in the output: %s", out.String())
	}
	return rc, out.String()
}

func TestSent(t *testing.T) {
	var g got
	s, fp := manager(t, 200, &g, tls.VersionTLS12)
	rc, out := send(t, "job=j1\r\ntoken=c0de\r\nurl="+s.URL+"\r\nfp=00 "+fp+"\r\nlimit=5\r\n")
	if rc != sent || g.auth != "POST /api/tools-report HcimigTools c0de" || g.body != `{"event":"ok"}` {
		t.Fatalf("rc %d, got %+v, output %q", rc, g, out)
	}
	if at, err := time.Parse(time.RFC3339Nano, g.time); err != nil || time.Since(at) > time.Minute || time.Since(at) < 0 || !strings.HasSuffix(g.time, "Z") {
		t.Fatalf("what the clock of this system shows: %q", g.time)
	}
}

// Another certificate, or no fingerprint at all: the code is not given away.
func TestOtherCertificate(t *testing.T) {
	for _, fp := range []string{strings.Repeat("ab", 32), ""} {
		var g got
		s, _ := manager(t, 200, &g, 0)
		if rc, out := send(t, "token=c0de\nurl="+s.URL+"\nfp="+fp+"\nlimit=5\n"); rc != notSent || g.n != 0 || !strings.Contains(out, "not the certificate") {
			t.Fatalf("fp %q: rc %d, %d request(s), output %q", fp, rc, g.n, out)
		}
	}
}

func TestOldTLSIsNotUsed(t *testing.T) {
	var g got
	s, fp := manager(t, 200, &g, tls.VersionTLS11)
	if rc, _ := send(t, "token=c0de\nurl="+s.URL+"\nfp="+fp+"\nlimit=5\n"); rc != notSent || g.n != 0 {
		t.Fatalf("rc %d, %d request(s) over TLS 1.1", rc, g.n)
	}
}

// Refused: the second address is the same manager, so it is not asked.
func TestRefused(t *testing.T) {
	var g got
	s, fp := manager(t, 401, &g, 0)
	if rc, _ := send(t, "token=c0de\nurl="+s.URL+" "+s.URL+"\nfp="+fp+"\nlimit=5\n"); rc != refused || g.n != 1 {
		t.Fatalf("rc %d after %d request(s)", rc, g.n)
	}
}

// Too many wrong codes from this address just now: says nothing about this code.
func TestTooMany(t *testing.T) {
	var g got
	s, fp := manager(t, 429, &g, 0)
	if rc, out := send(t, "token=c0de\nurl="+s.URL+"\nfp="+fp+"\nlimit=5\n"); rc != notSent || strings.Contains(out, "not valid") {
		t.Fatalf("rc %d, output %q", rc, out)
	}
}

func TestSecondAddress(t *testing.T) {
	var g got
	s, fp := manager(t, 200, &g, 0)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "https://" + l.Addr().String()
	l.Close()
	if rc, out := send(t, "token=c0de\nurl="+dead+" "+s.URL+"\nfp="+fp+"\nlimit=5\n"); rc != sent || strings.Count(out, "\n") != 2 {
		t.Fatalf("rc %d, output %q", rc, out)
	}
	g.n = 0
	if rc, _ := send(t, "token=c0de\nurl=http://"+s.Listener.Addr().String()+"\nfp="+fp+"\nlimit=5\n"); rc != notSent || g.n != 0 {
		t.Fatalf("an address without TLS was used: rc %d", rc)
	}
}

// A manager that takes the connection and says nothing does not hold the first start up.
func TestHangingManager(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	t0 := time.Now()
	rc, _ := send(t, "token=c0de\nurl=https://"+l.Addr().String()+"\nfp=ab\nlimit=1\n")
	if d := time.Since(t0); rc != notSent || d > 4*time.Second {
		t.Fatalf("rc %d after %s", rc, d)
	}
}
