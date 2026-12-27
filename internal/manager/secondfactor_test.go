package manager

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// RFC 6238, appendix B (SHA-1; of its eight digits the last six).
func TestCodesOfTheStandard(t *testing.T) {
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := otp([]byte("12345678901234567890"), at/otpStep); got != want {
			t.Errorf("at %d: %s, want %s", at, got, want)
		}
	}
}

// factorRig is a manager with a clock of its own and people who sign in to it.
type factorRig struct {
	*testing.T
	m   *Manager
	url string
	at  time.Time
}

const factorPW = "a long password 1"

func newFactorRig(t *testing.T) *factorRig {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	t.Cleanup(func() { pbkdf2Iter = old })
	m, srv := testManager(t)
	r := &factorRig{T: t, m: m, url: srv.URL, at: time.Date(2026, 12, 26, 12, 0, 10, 0, time.UTC)}
	m.now = func() time.Time { return r.at }
	m.guard.now = m.now
	for _, role := range []string{RoleAdmin, RoleOperator, RoleReadOnly} {
		if code, b := asTok(t, "POST", r.url+"/api/accounts", m.adminToken(), `{"name":"`+role+`-1","role":"`+role+`","password":"`+factorPW+`"}`); code != 200 {
			t.Fatal(b)
		}
	}
	h, _ := hashPassword(factorPW)
	m.mu.Lock()
	m.Password = h
	m.mu.Unlock()
	return r
}

type factorAnswer struct {
	Token, Code, Error, Key, URI, Clock string
	QR, Recovery                        []string
	On                                  bool
	SetupFirst                          bool `json:"second_factor_setup"`
}

func (r *factorRig) do(status int, method, path, tok, body string) (a factorAnswer) {
	r.Helper()
	code, b := asTok(r.T, method, r.url+path, tok, body)
	if code != status {
		r.Fatalf("%s %s %s: %d %s", method, path, body, code, b)
	}
	json.Unmarshal([]byte(b), &a)
	return a
}

func (r *factorRig) signIn(status int, name, code string) factorAnswer {
	r.Helper()
	return r.do(status, "POST", "/api/login", "", fmt.Sprintf(`{"name":%q,"password":%q,"otp":%q}`, name, factorPW, code))
}

// code: what the app shows, so many seconds from now.
func (r *factorRig) code(key string, in time.Duration) string {
	b, err := factorText.DecodeString(key)
	if err != nil {
		r.Fatal(err)
	}
	return otp(b, r.at.Add(in).Unix()/otpStep)
}

// setUp gives the sign-in with this token a second factor.
func (r *factorRig) setUp(tok, begin string) (key string, recovery []string) {
	r.Helper()
	a := r.do(200, "POST", "/api/me/second-factor", tok, begin)
	on := r.do(200, "POST", "/api/me/second-factor", tok, `{"otp":"`+r.code(a.Key, 0)+`"}`)
	if !on.On || len(on.Recovery) != 10 {
		r.Fatalf("turned on: %+v", on)
	}
	r.at = r.at.Add(time.Minute)
	return a.Key, on.Recovery
}

func TestASecondFactorAtSignIn(t *testing.T) {
	r := newFactorRig(t)
	tok, other := r.signIn(200, "operator-1", "").Token, r.signIn(200, "operator-1", "").Token
	const path = "/api/me/second-factor"
	if a := r.do(400, "POST", path, tok, `{"current":"wrong"}`); a.Code != "wrong_current" {
		t.Errorf("with a wrong password: %+v", a)
	}
	a := r.do(200, "POST", path, tok, `{"current":"`+factorPW+`"}`)
	if !strings.HasPrefix(a.URI, "otpauth://totp/hcimig:operator-1@127.0.0.1") || !strings.Contains(a.URI, "?secret="+a.Key+"&issuer=hcimig") || len(a.QR) < 37 || len(a.QR[0]) != len(a.QR) {
		t.Errorf("for the app: %q, %d rows", a.URI, len(a.QR))
	}
	r.signIn(200, "operator-1", "") // nothing holds before the first code
	if e := r.do(400, "POST", path, tok, `{"otp":"000000"}`); e.Code != "second_factor_wrong" {
		t.Errorf("a wrong first code: %+v", e)
	}
	r.at = r.at.Add(factorSetupFor + time.Second)
	if e := r.do(409, "POST", path, tok, `{"otp":"`+r.code(a.Key, 0)+`"}`); e.Code != "expired" {
		t.Errorf("a key that is too old: %+v", e)
	}
	key, recovery := r.setUp(tok, `{"current":"`+factorPW+`"}`)
	r.do(401, "GET", "/api/me", other, "") // it was signed in with the password alone
	r.do(200, "GET", "/api/me", tok, "")

	if e := r.signIn(401, "operator-1", ""); e.Code != "second_factor" || e.Token != "" {
		t.Errorf("the password alone: %+v", e)
	}
	if e := r.signIn(401, "operator-1", "123 456"); e.Code != "second_factor_wrong" {
		t.Errorf("a wrong code: %+v", e)
	}
	c := r.code(key, 0)
	if r.signIn(200, "operator-1", c[:3]+" "+c[3:]).Token == "" {
		t.Error("the right code opens no session")
	}
	if e := r.signIn(401, "operator-1", c); e.Code != "second_factor_wrong" {
		t.Errorf("the same code again: %+v", e)
	}
	r.signIn(200, "operator-1", r.code(key, otpStep*time.Second)) // the phone is a little ahead
	early := r.code(key, 9*time.Minute)
	if e := r.signIn(401, "operator-1", early); e.Code != "second_factor_clock" || e.Clock != "2026-12-26T12:16:11Z" {
		t.Errorf("a phone whose clock is wrong: %+v", e)
	}
	r.at = r.at.Add(9 * time.Minute)
	if e := r.signIn(401, "operator-1", early); e.Code != "second_factor_wrong" { // else a guess could be kept for its time
		t.Errorf("a code that was typed before its time, when that has come: %+v", e)
	}
	r.signIn(200, "operator-1", r.code(key, otpStep*time.Second))
	r.signIn(200, "operator-1", strings.ToUpper(strings.ReplaceAll(recovery[3], "-", " ")))
	r.signIn(401, "operator-1", recovery[3])
	var me struct {
		Second factorView `json:"second_factor"`
	}
	_, b := asTok(t, "GET", r.url+"/api/me", tok, "")
	json.Unmarshal([]byte(b), &me)
	if !me.Second.On || me.Second.Left != 9 || me.Second.Required || me.Second.Setup {
		t.Errorf("what the person is told: %s", b)
	}

	// Wrong codes lock the sign-in, also for the right one, and for a while only.
	for i := 0; i < 20 && r.m.guard.blocked(failFactor, "operator-1") == 0; i++ {
		asTok(t, "POST", r.url+"/api/login", "", `{"name":"operator-1","password":"`+factorPW+`","otp":"999999"}`)
	}
	r.at = r.at.Add(time.Second)
	r.signIn(429, "operator-1", r.code(key, 0))
	r.signIn(200, "admin-1", "") // nobody else
	r.at = r.at.Add(time.Minute)
	r.signIn(200, "operator-1", r.code(key, 0))

	// A new phone, and off: with a code of the old one.
	if e := r.do(400, "POST", path, tok, `{"current":"`+factorPW+`"}`); e.Code != "second_factor" {
		t.Errorf("another key without a code: %+v", e)
	}
	key2, _ := r.setUp(tok, `{"current":"`+factorPW+`","otp":"`+recovery[4]+`"}`)
	r.signIn(401, "operator-1", r.code(key, 0))
	r.signIn(401, "operator-1", recovery[5])
	r.do(200, "POST", path, tok, `{"off":true,"current":"`+factorPW+`","otp":"`+r.code(key2, 0)+`"}`)
	r.signIn(200, "operator-1", "")

	r.m.auditSync()
	audit, _ := os.ReadFile(filepath.Join(r.m.cfg.DataDir, "logs", "audit.jsonl"))
	if n := strings.Count(string(audit), `"account.second-factor"`); n < 5 || !strings.Contains(string(audit), "the password was right, the code of the second factor was not") {
		t.Errorf("the audit record has %d entries:\n%s", n, audit)
	}
}

// The setting: who may order something sets one up at the next sign-in. The way in stays
// open for everybody, also without the phone.
func TestASecondFactorThatIsAMust(t *testing.T) {
	r := newFactorRig(t)
	admin, before := r.signIn(200, "admin-1", "").Token, r.signIn(200, "operator-1", "").Token
	const must = `{"second_factor_required":true}`
	if e := r.do(409, "POST", "/api/options", admin, must); !strings.Contains(e.Error, "your own sign-in first") {
		t.Errorf("asked for by one who has none: %+v", e)
	}
	key, _ := r.setUp(admin, `{"current":"`+factorPW+`"}`)
	r.do(200, "POST", "/api/options", admin, must)
	r.do(200, "GET", "/api/machines", before, "") // a session that is open goes on

	op := r.signIn(200, "operator-1", "")
	if !op.SetupFirst {
		t.Errorf("the operator's next sign-in: %+v", op)
	}
	if e := r.do(403, "GET", "/api/machines", op.Token, ""); e.Code != "second_factor_setup" {
		t.Errorf("anything else: %+v", e)
	}
	leaves := r.signIn(200, "operator-1", "").Token
	r.do(200, "POST", "/api/logout", leaves, "")
	r.do(401, "GET", "/api/me", leaves, "")
	_, recovery := r.setUp(op.Token, `{}`)
	r.do(200, "GET", "/api/machines", op.Token, "")
	if e := r.do(409, "POST", "/api/me/second-factor", op.Token, `{"off":true,"current":"`+factorPW+`","otp":"`+recovery[0]+`"}`); e.Code != "required" {
		t.Errorf("turned off by oneself: %+v", e)
	}
	if a := r.signIn(200, "read-only-1", ""); a.SetupFirst {
		t.Error("asked of one who may order nothing")
	}
	r.do(200, "GET", "/api/state", r.m.adminToken(), "") // programs

	// Phone and recovery codes are lost: an administrator turns it off.
	r.do(400, "PUT", "/api/accounts/operator-1", admin, `{"second_factor":true}`)
	r.do(200, "PUT", "/api/accounts/operator-1", admin, `{"second_factor":false}`)
	r.do(401, "GET", "/api/me", op.Token, "")
	if !r.signIn(200, "operator-1", "").SetupFirst {
		t.Error("it is not asked to set up another")
	}

	// The console's own password: the same, and the manager's own machine is the way back.
	var cookies []*http.Cookie // (a cookie jar keeps none of these over http)
	call := func(status int, method, path, body string) (a factorAnswer) {
		t.Helper()
		q, _ := http.NewRequest(method, r.url+path, strings.NewReader(body))
		q.Header.Set("X-Hcimig", "1")
		for _, c := range cookies {
			q.AddCookie(c)
		}
		p, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Body.Close()
		b, _ := io.ReadAll(p.Body)
		if p.StatusCode != status {
			t.Fatalf("%s %s: %d %s", method, path, p.StatusCode, b)
		}
		if l := p.Cookies(); len(l) > 0 {
			cookies = l
		}
		json.Unmarshal(b, &a)
		return a
	}
	if !call(200, "POST", "/api/login", `{"password":"`+factorPW+`"}`).SetupFirst {
		t.Error("the console's password: not asked to set one up")
	}
	call(403, "GET", "/api/state", "")
	k := call(200, "POST", "/api/me/second-factor", `{}`).Key
	call(200, "POST", "/api/me/second-factor", `{"otp":"`+r.code(k, 0)+`"}`)
	call(200, "GET", "/api/state", "")
	if e := call(401, "POST", "/api/login", `{"password":"`+factorPW+`"}`); e.Code != "second_factor" {
		t.Errorf("the console's password alone: %+v", e)
	}
	if call(200, "POST", "/api/login", `{"token":"`+r.m.adminToken()+`"}`).SetupFirst {
		t.Error("the admin token is asked for one")
	}
	r.m.ResetPassword("test")
	call(200, "POST", "/api/setup", `{"code":"`+r.m.SetupCode()+`","password":"`+factorPW+`"}`)
	call(200, "GET", "/api/state", "") // with nothing but the manager's own screen
	if !call(200, "POST", "/api/login", `{"password":"`+factorPW+`"}`).SetupFirst {
		t.Error("the old second factor outlived the reset")
	}

	r.do(200, "POST", "/api/options", admin, `{"second_factor_required":false}`)
	if r.signIn(200, "operator-1", "").SetupFirst {
		t.Error("asked for although the setting is off")
	}
	r.signIn(401, "admin-1", "") // who has one keeps it
	r.signIn(200, "admin-1", r.code(key, 0))
}

// The app's key is shown once. After that it is nowhere to read, and a backup brings it
// to another manager.
func TestTheKeyOfASecondFactorIsKeptApart(t *testing.T) {
	r := newFactorRig(t)
	tok := r.signIn(200, "admin-1", "").Token
	key, recovery := r.setUp(tok, `{"current":"`+factorPW+`"}`)
	r.m.mu.Lock()
	f := *r.m.Accounts["admin-1"].Second
	r.m.mu.Unlock()
	r.m.Flush()
	secrets := append([]string{key, strings.ToLower(key)}, recovery...)
	look := func(what, text string, also ...string) {
		t.Helper()
		if text == "" {
			t.Errorf("%s: nothing to look at", what)
		}
		for _, s := range append(append([]string{}, secrets...), also...) {
			if strings.Contains(text, s) {
				t.Errorf("%s holds %q", what, s)
			}
		}
	}
	for _, p := range []string{"/api/state", "/api/me", "/api/accounts", "/api/options", "/api/audit", "/api/bundle"} {
		code, b := asTok(t, "GET", r.url+p, tok, "")
		if code != 200 {
			t.Fatalf("%s: %d", p, code)
		}
		if p == "/api/bundle" {
			b = untarText([]byte(b))
		}
		look(p, b, f.Box, f.Salt, f.Recovery[0])
	}
	filepath.Walk(r.m.cfg.DataDir, func(p string, st os.FileInfo, err error) error {
		if err == nil && !st.IsDir() {
			b, _ := os.ReadFile(p)
			look(filepath.Base(p), string(b)+" ")
			if filepath.Base(p) == "second-factor.key" && st.Mode().Perm() != 0o600 {
				t.Errorf("the key's file: %v", st.Mode())
			}
		}
		return nil
	})

	_, backup := asTok(t, "GET", r.url+"/api/backup", tok, "")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "restore-pending.json"), []byte(backup), 0o600)
	m2, err := New(Config{DataDir: dir, Advertise: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	m2.now = func() time.Time { return r.at }
	a := m2.Accounts["admin-1"]
	if a == nil || a.Second == nil {
		t.Fatal("the restored manager does not know it")
	}
	if _, no := m2.takeCode(a, r.code(key, 0)); no != nil {
		t.Errorf("on the restored manager: %v", no)
	}
	// Without the file the app's codes cannot be checked: said, and a recovery code opens.
	os.Remove(filepath.Join(dir, "second-factor.key"))
	if _, no := m2.takeCode(a, r.code(key, otpStep*time.Second)); no != codeNoKey {
		t.Errorf("without its key: %v", no)
	}
	if rec, no := m2.takeCode(a, recovery[0]); !rec || no != nil {
		t.Errorf("a recovery code then: %v", no)
	}
}
