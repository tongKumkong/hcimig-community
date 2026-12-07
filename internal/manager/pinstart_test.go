package manager

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A connection an older release added without a pin is pinned at the start,
// inside New (no other goroutine reads it yet), and the pin is saved.
func TestOlderConnectionPinnedAtStart(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	dir := t.TempDir()
	m, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Conns["old-vc"] = &Connection{Name: "old-vc", Kind: "vsphere", URL: srv.URL, User: "u"}
	m.save()
	m.mu.Unlock()
	m.Flush()
	m.Close()
	liveManagers.Delete(dir)
	m2, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	m2.mu.Lock()
	c := m2.Conns["old-vc"]
	m2.mu.Unlock()
	if c == nil || c.Thumbprint == "" || c.Cert == nil || c.Cert.By != "first-use" {
		t.Fatalf("not pinned at the start: %+v", c)
	}
	m2.Flush()
	m2.Close()
	liveManagers.Delete(dir)
	m3, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := m3.Conns["old-vc"].Thumbprint; got != c.Thumbprint {
		t.Fatalf("the pin was not saved: %q", got)
	}
}
