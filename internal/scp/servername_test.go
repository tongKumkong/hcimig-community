package scp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ServerName: SCP reached by its address, answering under its name.
func TestServerName(t *testing.T) {
	var host, sni string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, sni = r.Host, r.TLS.ServerName
		w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	defer srv.Close()
	c, err := New(Config{URL: srv.URL, AccessKey: "ak-test", SecretKey: "sk-test", Insecure: true, ServerName: "scp.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	c.Version(context.Background())
	if host != "scp.example.test" || sni != "scp.example.test" {
		t.Fatalf("host %q, server name %q", host, sni)
	}
}
