package manager

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
)

func testManager(t *testing.T) (*Manager, *httptest.Server) {
	t.Helper()
	m, err := New(Config{DataDir: t.TempDir(), Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	srv := httptest.NewServer(m.Handler())
	t.Cleanup(srv.Close)
	letGo(t, m)
	return m, srv
}

func get(t *testing.T, url string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r, string(b)
}

func TestConsoleAssets(t *testing.T) {
	_, srv := testManager(t)
	r, body := get(t, srv.URL+"/", nil)
	if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("index: %d %q", r.StatusCode, r.Header.Get("Content-Type"))
	}
	csp := r.Header.Get("Content-Security-Policy")
	for _, want := range []string{"script-src 'self'", "style-src 'self'", "connect-src 'self'", "default-src 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe") || strings.Contains(csp, "http") {
		t.Errorf("CSP must not allow inline code or other origins: %q", csp)
	}
	if r.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("nosniff missing")
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, " style=") || strings.Contains(body, "<style") {
		t.Error("index.html must not contain inline scripts or styles")
	}
	// Every file the page refers to is served with the right type.
	refs := regexp.MustCompile(`(?:src|href)="(/ui/[^"]+)"`).FindAllStringSubmatch(body, -1)
	if len(refs) < 3 {
		t.Fatalf("index refers to %d assets", len(refs))
	}
	types := map[string]string{".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml"}
	seen := map[string]bool{}
	for _, ref := range refs {
		r, body := get(t, srv.URL+ref[1], nil)
		ext := ref[1][strings.LastIndex(ref[1], "."):]
		if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), types[ext]) || len(body) == 0 {
			t.Errorf("%s: %d %q", ref[1], r.StatusCode, r.Header.Get("Content-Type"))
		}
		if r.Header.Get("Content-Security-Policy") == "" {
			t.Errorf("%s: no CSP", ref[1])
		}
		seen[ext] = true
	}
	for ext := range types {
		if !seen[ext] {
			t.Errorf("no %s asset referenced", ext)
		}
	}
	// Conditional requests are answered without the body.
	r1, _ := get(t, srv.URL+"/ui/app.css", nil)
	r2, _ := get(t, srv.URL+"/ui/app.css", map[string]string{"If-None-Match": r1.Header.Get("ETag")})
	if r1.Header.Get("ETag") == "" || r2.StatusCode != http.StatusNotModified {
		t.Errorf("etag: %q -> %d", r1.Header.Get("ETag"), r2.StatusCode)
	}
	for _, p := range []string{"/ui/", "/ui/../ui.go", "/ui/nope.js", "/nope", "/ui/index.html"} {
		if r, _ := get(t, srv.URL+p, nil); r.StatusCode != 404 {
			t.Errorf("%s: %d, want 404", p, r.StatusCode)
		}
	}
}

func TestAdminRefusedWithoutToken(t *testing.T) {
	m, srv := testManager(t)
	for _, p := range []string{"/api/state", "/api/events", "/api/enroll", "/dl/site.iso", "/api/connections/x/vms"} {
		if r, body := get(t, srv.URL+p, nil); r.StatusCode != 401 || strings.Contains(body, m.Enroll) {
			t.Errorf("GET %s without token: %d", p, r.StatusCode)
		}
		if r, _ := get(t, srv.URL+p, map[string]string{"Authorization": "Bearer wrong-token-wrong-token"}); r.StatusCode != 401 {
			t.Errorf("GET %s with a wrong token: %d", p, r.StatusCode)
		}
	}
	post := func(path string, hdr map[string]string) int {
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(`{"name":"x","driver":"manual"}`))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if c := post("/api/destinations", map[string]string{"X-Hcimig": "1"}); c != 401 {
		t.Errorf("POST without token: %d", c)
	}
	// A cross-site form cannot set the header: refused even with the cookie.
	sess := m.newSession()
	if c := post("/api/destinations", map[string]string{"Cookie": "hcimig_admin=" + sess}); c != 403 {
		t.Errorf("POST without X-Hcimig: %d", c)
	}
	if c := post("/api/destinations", map[string]string{"Cookie": "hcimig_admin=" + sess, "X-Hcimig": "1"}); c != 200 {
		t.Errorf("POST with cookie and header: %d", c)
	}
	// The cookie is a session id, never the admin token itself.
	if c := post("/api/destinations", map[string]string{"Cookie": "hcimig_admin=" + m.Admin, "X-Hcimig": "1"}); c != 401 {
		t.Errorf("POST with the admin token as cookie: %d, want 401", c)
	}
}

func TestLoginSetsCookie(t *testing.T) {
	m, srv := testManager(t)
	r, err := http.Post(srv.URL+"/api/login", "application/json", strings.NewReader(`{"token":"`+m.Admin+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	var c *http.Cookie
	for _, k := range r.Cookies() {
		if k.Name == "hcimig_admin" {
			c = k
		}
	}
	if r.StatusCode != 200 || c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("login: %d cookie %+v", r.StatusCode, c)
	}
	if r, _ := get(t, srv.URL+"/api/state", map[string]string{"Cookie": "hcimig_admin=" + c.Value}); r.StatusCode != 200 {
		t.Errorf("state with cookie: %d", r.StatusCode)
	}
}

func TestEventsStream(t *testing.T) {
	oldCheck, oldBeat := eventsCheckEvery, heartbeatEvery
	eventsCheckEvery, heartbeatEvery = 100*time.Millisecond, 300*time.Millisecond
	defer func() { eventsCheckEvery, heartbeatEvery = oldCheck, oldBeat }()
	m, srv := testManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events: %d %q", r.StatusCode, r.Header.Get("Content-Type"))
	}
	events := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(r.Body)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "event: ") {
				events <- strings.TrimPrefix(sc.Text(), "event: ")
			}
		}
		close(events)
	}()
	next := func(want string, within time.Duration) {
		t.Helper()
		deadline := time.After(within)
		for {
			select {
			case e, ok := <-events:
				if !ok {
					t.Fatalf("stream ended while waiting for %q", want)
				}
				if e == want {
					return
				}
			case <-deadline:
				t.Fatalf("no %q event within %v", want, within)
			}
		}
	}
	next("changed", 2*time.Second) // sent on connect
	next("heartbeat", 2*time.Second)
	// Drain, then change the state in a way that does not go through the
	// HTTP API (as a node report would): the watcher must still notice.
	for len(events) > 0 {
		<-events
	}
	m.mu.Lock()
	m.Dests["lab"] = &Destination{Name: "lab", Driver: "manual"}
	m.mu.Unlock()
	next("changed", 3*time.Second)
	// And a change through the admin API.
	pr, _ := http.NewRequest("POST", srv.URL+"/api/destinations", strings.NewReader(`{"name":"lab2","driver":"manual"}`))
	pr.Header.Set("Authorization", "Bearer "+m.Admin)
	pr.Header.Set("X-Hcimig", "1")
	resp, err := http.DefaultClient.Do(pr)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("POST destination: %v %v", err, resp)
	}
	resp.Body.Close()
	next("changed", 3*time.Second)
	// No change: only heartbeats follow.
	for len(events) > 0 {
		<-events
	}
	quiet := time.After(700 * time.Millisecond)
	for done := false; !done; {
		select {
		case e := <-events:
			if e == "changed" {
				t.Fatal("changed sent although nothing changed")
			}
		case <-quiet:
			done = true
		}
	}
	cancel()
	// The watcher stops once nobody listens.
	deadline := time.Now().Add(3 * time.Second)
	for {
		m.events.mu.Lock()
		running := m.events.running
		m.events.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("watcher still running with no subscribers")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The image for powered-off source machines starts as SOURCE by itself; no
// other role can be asked for through the download.
func TestSourceISODownload(t *testing.T) {
	m, _ := testManager(t)
	os.WriteFile(filepath.Join(m.cfg.DistDir, "hcimig-boot.iso"), append([]byte("xx"+slotMarker), bytes.Repeat([]byte(" "), slotSize+8)...), 0o644)
	h := m.Handler()
	get := func(q string) (*httptest.ResponseRecorder, map[string]string) {
		req := httptest.NewRequest("GET", "/dl/site.iso"+q, nil)
		req.Header.Set("Authorization", "Bearer "+m.Admin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", q, rec.Code, rec.Body.String())
		}
		b := rec.Body.Bytes()
		i := bytes.Index(b, []byte(slotMarker)) + len(slotMarker)
		cfg := map[string]string{}
		if err := json.Unmarshal(bytes.TrimSpace(b[i:i+slotSize]), &cfg); err != nil {
			t.Fatalf("%s: slot: %v", q, err)
		}
		return rec, cfg
	}
	rec, cfg := get("?mode=source&ip=10.0.0.5/24")
	if cfg["mode"] != "source" || cfg["ip"] != "10.0.0.5/24" || cfg["manager"] == "" || !strings.Contains(rec.Header().Get("Content-Disposition"), "hcimig-source.iso") {
		t.Fatalf("source image: %v %q", cfg, rec.Header().Get("Content-Disposition"))
	}
	// A tagged port or a port-channel: tag and bond go into the image; a
	// setting the image would not use is refused before a code is made.
	_, cfg = get("?vlan=20&bond=eno1,%20eno2&bond_mode=lacp&nic=&ip=192.0.2.50/24")
	if cfg["vlan"] != "20" || cfg["bond"] != "eno1,eno2" || cfg["bond_mode"] != "lacp" || cfg["nic"] != "" || cfg["ip"] != "192.0.2.50/24" {
		t.Fatalf("vlan and bond in the image: %v", cfg)
	}
	if _, cfg = get("?bond=en*&nic=02:00:00:00:00:01"); cfg["bond"] != "en*" || cfg["nic"] != "02:00:00:00:00:01" {
		t.Fatalf("a pattern as the bond's cards, a MAC as the card: %v", cfg)
	}
	m.mu.Lock()
	codes := len(m.Codes)
	m.mu.Unlock()
	for q, want := range map[string]string{"?vlan=4095": "1 to 4094", "?vlan=x": "1 to 4094", "?bond=eno1": "two cards", "?bond_mode=lacp": "name the cards",
		"?bond=eno1,eno2&bond_mode=fast": "lacp or backup", "?nic=eth0%20reboot": "the card is given", "?bond=eno1,$(x)": "cards of a bond"} {
		req := httptest.NewRequest("GET", "/dl/site.iso"+q, nil)
		req.Header.Set("Authorization", "Bearer "+m.Admin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: want 400 with %q, got %d %s", q, want, rec.Code, rec.Body.String())
		}
	}
	m.mu.Lock()
	if len(m.Codes) != codes {
		t.Fatalf("a refused download made a code: %d -> %d", codes, len(m.Codes))
	}
	m.mu.Unlock()
	// Round 11: whatever is asked, a download is the source image with an
	// agent code that expires; never the new VMs' key, never another role.
	for _, q := range []string{"", "?mode=manager", "?mode=receiver", "?mode=shell"} {
		rec, cfg := get(q)
		if cfg["mode"] != "source" || cfg["enroll"] == "" || cfg["enroll"] == rkey(m) || cfg["enroll"] == m.Enroll || rec.Header().Get("X-Hcimig-Code-Expires") == "" {
			t.Fatalf("%q must give the source image with a code, got %v", q, cfg)
		}
		m.mu.Lock()
		c := m.findCode(cfg["enroll"])
		m.mu.Unlock()
		if c == nil || c.For != "source-iso" || c.Expires.Sub(time.Now()) > sourceISOLife {
			t.Fatalf("%q: code %+v", q, c)
		}
	}
}

// Field report 2026-12-04: a machine removed from one page was removed
// again from another; the manager answered 400 and the console said the
// removal failed. A job that is gone answers 404, which the console takes
// as "removed already".
func TestRemoveTwiceIsNotFound(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Jobs["gone1"] = &Job{ID: "gone1", Name: "gone1", State: "failed", Destination: "manual"}
	m.mu.Unlock()
	if code, body := apiPost(t, m, srv.URL+"/api/jobs/gone1/delete", ""); code != 200 {
		t.Fatalf("first remove: %d %s", code, body)
	}
	if code, body := apiPost(t, m, srv.URL+"/api/jobs/gone1/delete", ""); code != 404 || !strings.Contains(string(body), "no such job") {
		t.Fatalf("second remove: %d %s", code, body)
	}
	if code, _ := apiPost(t, m, srv.URL+"/api/jobs/gone1/start", ""); code != 404 {
		t.Fatalf("an action on a removed job: %d", code)
	}
}

// Field report 2026-12-04: the platform refused the new VM's name and the
// machine had to be set up again. The name can change until the VM is made.
func TestRenameUntilTheVMIsMade(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	j := &Job{ID: "r1", Name: "nutanix_to_sangfor", State: "failed", Destination: "manual", Spec: &dest.VMSpec{Name: "nutanix_to_sangfor"}}
	m.Jobs["r1"] = j
	m.mu.Unlock()
	if code, body := apiPost(t, m, srv.URL+"/api/jobs/r1/rename?arg="+url.QueryEscape(" web-01 "), ""); code != 200 {
		t.Fatalf("rename: %d %s", code, body)
	}
	m.mu.Lock()
	name, spec := j.Name, j.Spec.Name
	m.mu.Unlock()
	if name != "web-01" || spec != "web-01" {
		t.Fatalf("name %q spec %q", name, spec)
	}
	for arg, want := range map[string]string{"": "give the new VM's name", "a/b": "cannot contain", strings.Repeat("x", 81): "longer than 80"} {
		if code, body := apiPost(t, m, srv.URL+"/api/jobs/r1/rename?arg="+url.QueryEscape(arg), ""); code != 400 || !strings.Contains(string(body), want) {
			t.Fatalf("%q: %d %s", arg, code, body)
		}
	}
	m.mu.Lock()
	j.VM = &dest.VM{ID: "vm-1", Name: "web-01"}
	m.mu.Unlock()
	if code, body := apiPost(t, m, srv.URL+"/api/jobs/r1/rename?arg=other", ""); code != 400 || !strings.Contains(string(body), "exists already as web-01") {
		t.Fatalf("after the VM is made: %d %s", code, body)
	}
}
