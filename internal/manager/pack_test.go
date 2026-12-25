package manager

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// raw reads url as a browser that takes these encodings would, without the
// client unpacking anything by itself.
func raw(t *testing.T, m *Manager, url, accept string, hdr ...string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	if accept != "" {
		req.Header.Set("Accept-Encoding", accept)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	r, err := (&http.Client{Transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r, b
}

func unpack(t *testing.T, r *http.Response, b []byte) []byte {
	t.Helper()
	if r.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("%s is not packed", r.Request.URL)
	}
	z, err := gzip.NewReader(strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The console's files are the same bytes packed and unpacked, each with its
// own content tag and the same security headers.
func TestConsoleFilesPacked(t *testing.T) {
	m, srv := testManager(t)
	for _, p := range []string{"/", "/?demo=1", "/ui/app.js", "/ui/app.css"} {
		plain, body := raw(t, m, srv.URL+p, "")
		packed, z := raw(t, m, srv.URL+p, "br, gzip;q=0.8")
		if plain.Header.Get("Content-Encoding") != "" || string(unpack(t, packed, z)) != string(body) {
			t.Errorf("%s: not the same file packed", p)
		}
		if len(body) > 10000 && len(z) > len(body)/2 {
			t.Errorf("%s: %d of %d bytes", p, len(z), len(body))
		}
		if a, b := plain.Header.Get("ETag"), packed.Header.Get("ETag"); a == "" || a == b {
			t.Errorf("%s: content tags %q and %q", p, a, b)
		}
		for _, h := range []string{"Content-Type", "Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options", "Cache-Control", "Vary"} {
			if a, b := plain.Header.Get(h), packed.Header.Get(h); a == "" || a != b {
				t.Errorf("%s: %s is %q and %q", p, h, a, b)
			}
		}
		if again, b := raw(t, m, srv.URL+p, "gzip", "If-None-Match", packed.Header.Get("ETag")); again.StatusCode != http.StatusNotModified || len(b) != 0 {
			t.Errorf("%s: asked again: %d", p, again.StatusCode)
		}
	}
	if r, _ := raw(t, m, srv.URL+"/ui/app.js", "gzip;q=0, identity"); r.Header.Get("Content-Encoding") != "" {
		t.Error("packed for a browser that refuses it")
	}
}

// An ordinary visit does not load the demo; ?demo=1 does.
func TestDemoScriptsOnlyForTheDemo(t *testing.T) {
	_, srv := testManager(t)
	_, page := get(t, srv.URL+"/", nil)
	_, demo := get(t, srv.URL+"/?demo=1&n=200", nil)
	if strings.Contains(page, "/ui/demo") || strings.Count(demo, "/ui/demo") < 5 || strings.Count(demo, "<script")-strings.Count(page, "<script") != strings.Count(demo, "/ui/demo") {
		t.Fatalf("page:\n%s\ndemo:\n%s", page, demo)
	}
	if !strings.Contains(page, "/ui/app.js") || !strings.Contains(page, "/ui/core.js") {
		t.Fatalf("the page lost a script:\n%s", page)
	}
	for _, s := range regexp.MustCompile(`/ui/demo[^"]+`).FindAllString(demo, -1) {
		if r, body := get(t, srv.URL+s, nil); r.StatusCode != 200 || body == "" {
			t.Errorf("%s: %d", s, r.StatusCode)
		}
	}
}

// Lists are packed for a caller that takes it and say the same; short
// answers, and those that hold a code, are not packed.
func TestListsPacked(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("n%02d", i)
		mapNode(m, id, "web-"+id, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	list := func(b []byte) interface{} {
		t.Helper()
		var v map[string]interface{}
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		return v["machines"]
	}
	plain, body := raw(t, m, srv.URL+"/api/machines", "")
	packed, z := raw(t, m, srv.URL+"/api/machines", "gzip")
	if plain.Header.Get("Content-Encoding") != "" || !reflect.DeepEqual(list(body), list(unpack(t, packed, z))) {
		t.Fatal("not the same list packed")
	}
	if len(z) > len(body)/5 || packed.Header.Get("Content-Type") != "application/json" || packed.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("%d of %d bytes, %v", len(z), len(body), packed.Header)
	}
	if r, z := raw(t, m, srv.URL+"/api/state", "gzip"); !json.Valid(unpack(t, r, z)) || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("the state: %v", r.Header)
	}
	for _, p := range []string{"/api/enroll", "/api/machines?q=nothing-has-this-name&facets=0"} {
		if r, b := raw(t, m, srv.URL+p, "gzip"); r.StatusCode != 200 || r.Header.Get("Content-Encoding") != "" || !json.Valid(b) {
			t.Errorf("%s: %d %q", p, r.StatusCode, r.Header.Get("Content-Encoding"))
		}
	}
}
