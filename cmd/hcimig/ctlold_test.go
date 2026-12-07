package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A CLI newer than its manager: a call the manager does not have is named,
// with both releases, never "<nil>".
func TestCtlOlderManager(t *testing.T) {
	stateCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/state":
			stateCalls++
			w.Write([]byte(`{"options":{"version":"31"},"jobs":[]}`))
		case "/api/broken":
			w.WriteHeader(502)
			w.Write([]byte("bad gateway from a proxy"))
		default:
			http.NotFound(w, r) // the router's plain "404 page not found"
		}
	}))
	defer srv.Close()
	old := Version
	Version = "32"
	defer func() { Version = old }()
	c := &ctl{base: srv.URL, hc: srv.Client()}
	for _, p := range []string{"/api/machines?page=1", "/api/jobs/x1"} {
		_, err := c.call("GET", p, nil)
		if err == nil || strings.Contains(err.Error(), "<nil>") || !strings.Contains(err.Error(), "this manager (release 31) is older than this CLI (release 32) and has no GET "+strings.SplitN(p, "?", 2)[0]) {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if _, err := c.get("/api/machines/export"); err == nil || !strings.Contains(err.Error(), "release 31") {
		t.Fatalf("get: %v", err)
	}
	if stateCalls != 1 {
		t.Fatalf("the version is asked once, not %d times", stateCalls)
	}
	if _, err := c.call("POST", "/api/broken", nil); err == nil || !strings.Contains(err.Error(), "HTTP 502: bad gateway") {
		t.Fatalf("plain error: %v", err)
	}
}
