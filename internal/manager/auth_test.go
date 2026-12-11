package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPBKDF2SHA256Vectors(t *testing.T) {
	// RFC 7914 section 11 and the widely published PBKDF2-HMAC-SHA256 vectors.
	for _, c := range []struct {
		pw, salt string
		iter, n  int
		want     string
	}{
		{"password", "salt", 1, 32, "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b"},
		{"password", "salt", 2, 32, "ae4d0c95af6b46d32d0adff928f06dd02a303f8ef3c251dfd6e2d85a95474c43"},
		{"password", "salt", 4096, 32, "c5e478d59288c841aa530db6845c4c8d962893a001ce4e11a4963873aa98134a"},
		{"passwd", "salt", 1, 64, "55ac046e56e3089fec1691c22544b605f94185216dde0465e68b9d57c20dacbc49ca9cccf179b645991664b39d77ef317c71b845b1e30bd509112041d3a19783"},
	} {
		if got := hex.EncodeToString(pbkdf2SHA256([]byte(c.pw), []byte(c.salt), c.iter, c.n)); got != c.want {
			t.Errorf("%s/%s/%d: %s", c.pw, c.salt, c.iter, got)
		}
	}
	if pbkdf2Iter < 210000 {
		t.Fatalf("work factor %d below 210 000", pbkdf2Iter)
	}
}

// authClient talks to the test manager like a browser: it keeps the cookie
// and sends X-Hcimig on changes.
type authClient struct {
	t      *testing.T
	base   string
	cookie string
	seen   *bytes.Buffer // every response body, to search for secrets
}

func (c *authClient) do(method, path string, body interface{}) (int, map[string]interface{}) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	req.Header.Set("X-Hcimig", "1")
	if c.cookie != "" {
		req.Header.Set("Cookie", cookieName+"="+c.cookie)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	if c.seen != nil {
		c.seen.Write(b)
		for k, v := range r.Header {
			if k != "Set-Cookie" {
				c.seen.WriteString(k + ": " + strings.Join(v, ",") + "\n")
			}
		}
	}
	for _, k := range r.Cookies() {
		if k.Name == cookieName {
			if !k.HttpOnly || !k.Secure || k.SameSite != http.SameSiteStrictMode {
				c.t.Errorf("cookie flags: %+v", k)
			}
			c.cookie = k.Value
			if k.MaxAge < 0 {
				c.cookie = ""
			}
		}
	}
	var out map[string]interface{}
	json.Unmarshal(b, &out)
	return r.StatusCode, out
}

// direct calls a handler with a chosen client address (the per-address
// lockout needs many addresses).
func direct(h http.HandlerFunc, path, ip string, body interface{}) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	req.RemoteAddr = ip + ":40000"
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

// bundleText is every file of the manager's diagnostics bundle, unpacked.
func bundleText(t *testing.T, base, token string) string {
	t.Helper()
	req, _ := http.NewRequest("GET", base+"/api/bundle", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	zr, err := gzip.NewReader(r.Body)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	tr := tar.NewReader(zr)
	var out strings.Builder
	files := 0
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(tr)
		out.WriteString("\n--- " + h.Name + "\n")
		out.Write(b)
		files++
	}
	if files < 3 {
		t.Fatalf("bundle has %d files", files)
	}
	return out.String()
}

func readCode(t *testing.T, m *Manager) string {
	t.Helper()
	b, err := os.ReadFile(SetupFile(m.cfg.DataDir))
	if err != nil {
		t.Fatalf("setup code file: %v", err)
	}
	if fi, _ := os.Stat(SetupFile(m.cfg.DataDir)); fi.Mode().Perm() != 0o600 {
		t.Errorf("setup code file mode %v", fi.Mode().Perm())
	}
	c := strings.TrimSpace(string(b))
	if len(c) != 8 || normCode(c) != c {
		t.Fatalf("setup code %q is not 8 digits", c)
	}
	if c != m.SetupCode() {
		t.Fatal("file and memory disagree")
	}
	return c
}

func TestFirstUseSetupCodeLockoutAndReplacement(t *testing.T) {
	m, srv := testManager(t)
	var mu sync.Mutex
	var told []string
	m.OnSetupCode = func(c string) { mu.Lock(); told = append(told, c); mu.Unlock() }
	seen := &bytes.Buffer{}
	c := &authClient{t: t, base: srv.URL, seen: seen}
	code := readCode(t, m)
	codes := []string{code}

	st, a := c.do("GET", "/api/auth", nil)
	if st != 200 || a["password_set"] != false || a["setup"] != true || a["persistent"] != true || a["signed_in"] != false {
		t.Fatalf("auth: %d %v", st, a)
	}
	if st, _ := c.do("POST", "/api/login", map[string]string{"password": "whatever-123"}); st != 409 {
		t.Errorf("password sign-in before set-up: %d, want 409", st)
	}
	// Wrong codes from one address: 5 free, then locked out (429).
	wrong := "0000 0000"
	if code == "00000000" {
		wrong = "1111 1111"
	}
	for i := 1; i <= 5; i++ {
		if st, _ := c.do("POST", "/api/setup", map[string]string{"code": wrong, "password": "a long enough one"}); st != 401 {
			t.Fatalf("wrong code %d: %d", i, st)
		}
	}
	if st, _ := c.do("POST", "/api/setup", map[string]string{"code": wrong, "password": "a long enough one"}); st != 429 {
		t.Fatalf("6th wrong code: %d, want 429", st)
	}
	if st, _ := c.do("POST", "/api/setup", map[string]string{"code": code, "password": "a long enough one"}); st != 429 {
		t.Fatalf("locked out address with the right code: %d, want 429", st)
	}
	// From many addresses: after 20 wrong codes in all, the code is replaced.
	for i := 0; i < 14; i++ { // 6 above + 14 = 20
		rec := direct(m.hSetup, "/api/setup", fmt.Sprintf("10.9.0.%d", i+1), map[string]string{"code": wrong, "password": "a long enough one"})
		seen.Write(rec.Body.Bytes())
		if rec.Code != 401 {
			t.Fatalf("wrong code from address %d: %d", i, rec.Code)
		}
	}
	newCode := readCode(t, m)
	if newCode == code {
		t.Fatal("the setup code was not replaced after 20 wrong tries")
	}
	codes = append(codes, newCode)
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if len(told) == 0 || told[len(told)-1] != newCode {
		t.Errorf("the new code was not handed to the command (terminal): %v", len(told))
	}
	mu.Unlock()
	rec := direct(m.hSetup, "/api/setup", "10.9.1.1", map[string]string{"code": code, "password": "a long enough one"})
	if rec.Code != 401 {
		t.Fatalf("the replaced code still works: %d", rec.Code)
	}
	// Too short: refused without counting as a wrong code.
	rec = direct(m.hSetup, "/api/setup", "10.9.1.2", map[string]string{"code": newCode, "password": "short"})
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "at least 10") {
		t.Fatalf("short password: %d %s", rec.Code, rec.Body.String())
	}
	// The right code from an address that is not locked out, typed with a space.
	rec = direct(m.hSetup, "/api/setup", "10.9.1.3", map[string]string{"code": FormatSetupCode(newCode), "password": "correct horse battery"})
	seen.Write(rec.Body.Bytes())
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Set-Cookie"), cookieName+"=") {
		t.Fatalf("setup with the right code: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(SetupFile(m.cfg.DataDir)); !os.IsNotExist(err) {
		t.Error("the setup code file must go once a password is set")
	}
	if m.SetupCode() != "" {
		t.Error("a setup code is still valid after set-up")
	}
	if rec := direct(m.hSetup, "/api/setup", "10.9.1.4", map[string]string{"code": newCode, "password": "another long password"}); rec.Code != 409 {
		t.Errorf("second set-up: %d, want 409", rec.Code)
	}
	// Stored as a salted slow hash with its parameters; never the password.
	m.Flush()
	b, _ := os.ReadFile(filepath.Join(m.cfg.DataDir, stateDir, "index.json"))
	var st2 struct {
		P *PasswordHash `json:"console_password"`
	}
	json.Unmarshal(b, &st2)
	if st2.P == nil || st2.P.Alg != "pbkdf2-sha256" || st2.P.Iter < 210000 || len(st2.P.Salt) < 20 || len(st2.P.Hash) < 40 {
		t.Fatalf("stored hash: %+v", st2.P)
	}
	if strings.Contains(string(stateBytes(t, m.cfg.DataDir)), "correct horse") {
		t.Fatal("the password is in state.json")
	}
	for _, cd := range codes {
		if strings.Contains(seen.String(), cd) || strings.Contains(seen.String(), FormatSetupCode(cd)) {
			t.Fatal("a setup code appeared in an API response")
		}
	}
}

// setUp gives m a password the quick way and returns a signed-in client.
func setUp(t *testing.T, m *Manager, srv *httptest.Server, pw string) *authClient {
	t.Helper()
	c := &authClient{t: t, base: srv.URL}
	if st, out := c.do("POST", "/api/setup", map[string]string{"code": m.SetupCode(), "password": pw}); st != 200 {
		t.Fatalf("setup: %d %v", st, out)
	}
	if c.cookie == "" {
		t.Fatal("no session after set-up")
	}
	return c
}

func TestPasswordSignInLogoutAndChange(t *testing.T) {
	m, srv := testManager(t)
	pw := "the first password"
	setUp(t, m, srv, pw)
	a := &authClient{t: t, base: srv.URL}
	if st, _ := a.do("GET", "/api/state", nil); st != 401 {
		t.Fatalf("state before sign-in: %d", st)
	}
	if st, _ := a.do("POST", "/api/login", map[string]string{"password": "not the password"}); st != 401 {
		t.Fatalf("wrong password: %d", st)
	}
	if st, _ := a.do("POST", "/api/login", map[string]string{"password": pw}); st != 200 || a.cookie == "" {
		t.Fatalf("sign-in: %d", st)
	}
	if st, _ := a.do("GET", "/api/state", nil); st != 200 {
		t.Fatalf("state after sign-in: %d", st)
	}
	if _, out := a.do("GET", "/api/auth", nil); out["signed_in"] != true || out["password_set"] != true || out["setup"] != false {
		t.Fatalf("auth after sign-in: %v", out)
	}
	// Sign out ends the session on the manager, not only in the browser.
	old := a.cookie
	if st, _ := a.do("POST", "/api/logout", nil); st != 200 || a.cookie != "" {
		t.Fatalf("logout: %d cookie %q", st, a.cookie)
	}
	a.cookie = old
	if st, _ := a.do("GET", "/api/state", nil); st != 401 {
		t.Fatalf("the old session still works after sign-out: %d", st)
	}
	// Two browsers; one changes the password: the other is signed out.
	b1, b2 := &authClient{t: t, base: srv.URL}, &authClient{t: t, base: srv.URL}
	b1.do("POST", "/api/login", map[string]string{"password": pw})
	b2.do("POST", "/api/login", map[string]string{"password": pw})
	if st, out := b1.do("POST", "/api/password", map[string]string{"current": "wrong current pw", "new": "a brand new password"}); st != 400 || out["code"] != "wrong_current" {
		t.Fatalf("change with a wrong current password: %d %v", st, out)
	}
	if st, out := b1.do("POST", "/api/password", map[string]string{"current": pw, "new": "short"}); st != 400 || out["code"] != "weak" {
		t.Fatalf("change to a short one: %d %v", st, out)
	}
	if st, out := b1.do("POST", "/api/password", map[string]string{"current": pw, "new": "a brand new password"}); st != 200 || out["signed_out"] != float64(2) { // b2 and the set-up browser
		t.Fatalf("change: %d %v", st, out)
	}
	if st, _ := b1.do("GET", "/api/state", nil); st != 200 {
		t.Errorf("the browser that changed it stays signed in: %d", st)
	}
	if st, _ := b2.do("GET", "/api/state", nil); st != 401 {
		t.Errorf("the other browser is still signed in: %d", st)
	}
	c := &authClient{t: t, base: srv.URL}
	if st, _ := c.do("POST", "/api/login", map[string]string{"password": pw}); st != 401 {
		t.Errorf("old password still works: %d", st)
	}
	if st, _ := c.do("POST", "/api/login", map[string]string{"password": "a brand new password"}); st != 200 {
		t.Errorf("new password: %d", st)
	}
	// Repeated wrong passwords: locked out per address with Retry-After.
	m.guard.ok(failLogin, "127.0.0.1")
	var last *httptest.ResponseRecorder
	for i := 0; i < 6; i++ {
		last = direct(m.hLogin, "/api/login", "10.8.0.1", map[string]string{"password": "guess guess guess"})
	}
	if last.Code != 429 || last.Header().Get("Retry-After") == "" {
		t.Fatalf("6th wrong password: %d %v", last.Code, last.Header())
	}
	if r := direct(m.hLogin, "/api/login", "10.8.0.1", map[string]string{"password": "a brand new password"}); r.Code != 429 {
		t.Errorf("right password while locked out: %d", r.Code)
	}
}

func TestResetPasswordFromTheManagersMachine(t *testing.T) {
	m, srv := testManager(t)
	c := setUp(t, m, srv, "forgotten password")
	stop := make(chan struct{})
	defer close(stop)
	go m.watchReset(stop)
	if err := os.WriteFile(ResetFile(m.cfg.DataDir), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for m.PasswordSet() {
		if time.Now().After(deadline) {
			t.Fatal("reset request not applied")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(ResetFile(m.cfg.DataDir)); !os.IsNotExist(err) {
		t.Error("the reset request stays")
	}
	// The new setup code is written right after the password is cleared:
	// wait for the file instead of reading it in the same instant.
	for {
		if _, err := os.Stat(SetupFile(m.cfg.DataDir)); err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	code := readCode(t, m)
	if st, _ := c.do("GET", "/api/state", nil); st != 401 {
		t.Errorf("a session survived the reset: %d", st)
	}
	if _, out := c.do("GET", "/api/auth", nil); out["setup"] != true {
		t.Errorf("auth after reset: %v", out)
	}
	n := &authClient{t: t, base: srv.URL}
	if st, _ := n.do("POST", "/api/setup", map[string]string{"code": code, "password": "the new password"}); st != 200 {
		t.Fatalf("set-up after reset: %d", st)
	}
	// A request left while the manager was stopped is applied at start.
	os.WriteFile(ResetFile(m.cfg.DataDir), []byte("x"), 0o600)
	m2, err := New(Config{DataDir: m.cfg.DataDir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m2.Close)
	if m2.PasswordSet() || m2.SetupCode() == "" {
		t.Fatal("a reset asked for while stopped was not applied at start")
	}
}

func TestAdminTokenStillWorksForScripts(t *testing.T) {
	m, srv := testManager(t)
	setUp(t, m, srv, "some password here")
	r, body := get(t, srv.URL+"/api/state", map[string]string{"Authorization": "Bearer " + m.Admin})
	if r.StatusCode != 200 || !strings.Contains(body, `"jobs"`) {
		t.Fatalf("state with the token: %d", r.StatusCode)
	}
	if r, _ := get(t, srv.URL+"/api/state", map[string]string{"Authorization": m.Admin}); r.StatusCode != 401 {
		t.Errorf("token without Bearer accepted: %d", r.StatusCode)
	}
	// "Sign in with the admin token instead" on the sign-in page.
	c := &authClient{t: t, base: srv.URL}
	if st, _ := c.do("POST", "/api/login", map[string]string{"token": m.Admin}); st != 200 || c.cookie == "" || c.cookie == m.Admin {
		t.Fatalf("token sign-in: %d (cookie must be a session id)", st)
	}
	if st, _ := c.do("GET", "/api/state", nil); st != 200 {
		t.Fatalf("session from the token: %d", st)
	}
}

func TestSetupCodeAndPasswordNeverLeak(t *testing.T) {
	m, srv := testManager(t)
	seen := &bytes.Buffer{}
	code := m.SetupCode()
	codes := []string{code}
	pw1, pw2 := "first secret pass", "second secret pass"
	c := &authClient{t: t, base: srv.URL, seen: seen}
	c.do("GET", "/api/auth", nil)
	c.do("POST", "/api/setup", map[string]string{"code": "12345678", "password": pw1})
	c.do("POST", "/api/setup", map[string]string{"code": code, "password": pw1})
	c.do("POST", "/api/login", map[string]string{"password": "wrong wrong wrong"})
	c.do("POST", "/api/login", map[string]string{"password": pw1})
	c.do("POST", "/api/password", map[string]string{"current": pw1, "new": pw2})
	m.ResetPassword("test")
	codes = append(codes, m.SetupCode())
	c.do("POST", "/api/setup", map[string]string{"code": m.SetupCode(), "password": pw1})
	for _, p := range []string{"/api/auth", "/api/state", "/api/enroll", "/api/wan", "/api/tls", "/api/connections"} {
		c.do("GET", p, nil)
	}
	// Manager diagnostics bundle (state export, events, versions).
	seen.WriteString(bundleText(t, srv.URL, m.Admin))
	// The trail: every event the manager logged, and every file it wrote
	// (logs, state) except the setup-code file the boot console reads.
	for _, e := range m.tr.Recent(5000) {
		b, _ := json.Marshal(e)
		seen.Write(b)
	}
	time.Sleep(100 * time.Millisecond)
	filepath.Walk(m.cfg.DataDir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || filepath.Base(p) == "setup-code" {
			return nil
		}
		b, _ := os.ReadFile(p)
		seen.WriteString("\n--- " + p + "\n")
		seen.Write(b)
		return nil
	})
	all := seen.String()
	for _, s := range []string{pw1, pw2} {
		if strings.Contains(all, s) {
			t.Errorf("a password appears in an API response, the trail, the state or the bundle")
		}
	}
	for _, cd := range codes {
		if cd != "" && (strings.Contains(all, cd) || strings.Contains(all, FormatSetupCode(cd))) {
			t.Errorf("a setup code appears in an API response, the trail, the state or the bundle")
		}
	}
	if !strings.Contains(all, "console password") {
		t.Error("the trail does not record the password events at all")
	}
}

// The sign-in endpoints exist only on the admin listener, never on the
// public one (machines at other sites).
func TestSignInNotOnThePublicListener(t *testing.T) {
	m, _ := testManager(t)
	h := m.PublicHandler()
	for _, p := range []string{"/api/auth", "/api/setup", "/api/login", "/api/logout", "/api/password", "/api/tls"} {
		for _, method := range []string{"GET", "POST"} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(method, p, strings.NewReader(`{"code":"12345678","password":"xxxxxxxxxxxx"}`)))
			if rec.Code != 404 {
				t.Errorf("%s %s on the public listener: %d", method, p, rec.Code)
			}
		}
	}
	if !m.PasswordSet() && m.SetupCode() == "" {
		t.Fatal("setup code lost")
	}
}
