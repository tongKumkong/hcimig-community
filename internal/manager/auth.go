package manager

// Signing in to the console. People use a password; programs (hcimig ctl,
// scripts) keep using the admin token as a Bearer token.
//
//   - First use: a manager without a password has a short setup code (8
//     digits), shown only where the person who installed the manager can see
//     it: the boot console of the manager (it reads <data>/setup-code) and
//     the terminal that started `hcimig manager`. Never in the API, the
//     trail, the state file or a diagnostics bundle. With the code the
//     person chooses the password.
//   - Afterwards: the password alone. It is kept as a salted PBKDF2-HMAC-SHA256
//     hash with its parameters; sign-in failures are locked out per address
//     (guard.go).
//   - Forgotten password: reset only from the manager's own machine (a file
//     request in the data directory, written by `hcimig manager
//     --reset-password` or the boot console). The password is cleared and a
//     new setup code is shown there.
//   - A second factor, for who sets one up (secondfactor.go). The same reset
//     clears that of the console's password.
//   - Sessions are random ids kept in memory (HttpOnly, Secure,
//     SameSite=Strict cookie); sign-out and password changes end them.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// PasswordHash is the stored form of the console password.
type PasswordHash struct {
	Alg  string    `json:"alg"`  // pbkdf2-sha256
	Iter int       `json:"iter"` // iterations
	Salt string    `json:"salt"` // base64, 16 random bytes
	Hash string    `json:"hash"` // base64, 32 bytes
	Set  time.Time `json:"set"`
}

const (
	pbkdf2Alg = "pbkdf2-sha256"
	// MinPasswordLen is the only rule for a console password (in characters).
	MinPasswordLen = 10
	maxPasswordLen = 1024 // bytes; a longer body is not a password
	// setupMaxFails wrong setup codes (from any address) replace the code.
	setupMaxFails = 20
	sessionTTL    = 12 * time.Hour
	cookieName    = "hcimig_admin"
	acctCookie    = "hcimig_account" // a named account's session (accounts.go)
	failSetup     = "setup"
)

// pbkdf2Iter is the work factor of new hashes (OWASP 2023: 600 000 for
// SHA-256; 210 000 is the floor asked for here and keeps a sign-in on a small
// manager VM well under a second). Stored with each hash, so it can rise.
var pbkdf2Iter = 210000

// pbkdf2SHA256 is PBKDF2 (RFC 8018) with HMAC-SHA256, from the standard
// library's hmac (golang.org/x/crypto is not used: standard library only).
func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hLen := prf.Size()
	blocks := (keyLen + hLen - 1) / hLen
	out := make([]byte, 0, blocks*hLen)
	var ctr [4]byte
	u := make([]byte, hLen)
	t := make([]byte, hLen)
	for b := 1; b <= blocks; b++ {
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(ctr[:], uint32(b))
		prf.Write(ctr[:])
		u = prf.Sum(u[:0])
		copy(t, u)
		for i := 1; i < iter; i++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for k := range t {
				t[k] ^= u[k]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func hashPassword(pw string) (*PasswordHash, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	dk := pbkdf2SHA256([]byte(pw), salt, pbkdf2Iter, 32)
	return &PasswordHash{Alg: pbkdf2Alg, Iter: pbkdf2Iter, Salt: base64.StdEncoding.EncodeToString(salt),
		Hash: base64.StdEncoding.EncodeToString(dk), Set: time.Now().UTC()}, nil
}

// verify compares in constant time. A hash it cannot read never matches.
func (h *PasswordHash) verify(pw string) bool {
	if h == nil || h.Alg != pbkdf2Alg || h.Iter < 1 || h.Iter > 10000000 {
		return false
	}
	salt, err1 := base64.StdEncoding.DecodeString(h.Salt)
	want, err2 := base64.StdEncoding.DecodeString(h.Hash)
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got := pbkdf2SHA256([]byte(pw), salt, h.Iter, len(want))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// checkNewPassword is the only rule: long enough. No composition rules.
func checkNewPassword(pw string) error {
	if len(pw) > maxPasswordLen {
		return errors.New("the password is too long")
	}
	if utf8.RuneCountInString(pw) < MinPasswordLen {
		return fmt.Errorf("the password needs at least %d characters", MinPasswordLen)
	}
	return nil
}

// newSetupCode is 8 random digits.
func newSetupCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(100000000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%08d", n.Int64())
}

// FormatSetupCode groups a code for reading aloud: "4827 1593".
func FormatSetupCode(c string) string {
	if len(c) == 8 {
		return c[:4] + " " + c[4:]
	}
	return c
}

// normCode keeps the digits of what a person typed ("4827 1593", "4827-1593").
func normCode(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (m *Manager) setupFile() string { return SetupFile(m.cfg.DataDir) }
func (m *Manager) resetFile() string { return ResetFile(m.cfg.DataDir) }
func (m *Manager) consoleFiles() (string, string) {
	return filepath.Join(m.cfg.DataDir, "console-cert.pem"), filepath.Join(m.cfg.DataDir, "console-key.pem")
}

// ResetFile is where `hcimig manager --reset-password` asks a running (or
// the next) manager with this data directory to clear the console password.
func ResetFile(dataDir string) string { return filepath.Join(dataDir, "reset-password") }

// SetupFile holds the current setup code for the manager's own console.
func SetupFile(dataDir string) string { return filepath.Join(dataDir, "setup-code") }

// newCodeLocked makes a fresh setup code, writes it for the boot console and
// tells the command (terminal). m.authMu held.
func (m *Manager) newCodeLocked() {
	m.setupCode = newSetupCode()
	m.setupFails = 0
	// Not registered with trace.Secret: it is never handed to the logger,
	// and masking every 8-digit number (byte counts) would garble the trail.
	os.WriteFile(m.setupFile(), []byte(m.setupCode+"\n"), 0o600)
	if f := m.OnSetupCode; f != nil {
		go f(m.setupCode)
	}
}

// clearCodeLocked: a password exists, no code is valid any more. m.authMu held.
func (m *Manager) clearCodeLocked() {
	m.setupCode, m.setupFails = "", 0
	os.Remove(m.setupFile())
}

// SetupCode is the current setup code ("" when a password is set). For the
// command that started the manager, to print on its terminal only.
func (m *Manager) SetupCode() string {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	return m.setupCode
}

// PasswordSet says whether the console has a password.
func (m *Manager) PasswordSet() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Password != nil
}

// initAuth runs at start: a pending reset request is applied, and a manager
// without a password gets a setup code.
func (m *Manager) initAuth() {
	m.sessions = map[string]time.Time{}
	if _, err := os.Stat(m.resetFile()); err == nil {
		os.Remove(m.resetFile())
		if m.Password != nil {
			m.Password, m.PasswordFactor = nil, nil
			m.tr.Event(trace.Warn, "api", "console password cleared at start-up: a reset was asked for on this machine", trace.F{"reason": "reset-request"})
		}
	}
	m.authMu.Lock()
	if m.Password == nil {
		m.newCodeLocked()
	} else {
		m.clearCodeLocked()
	}
	m.authMu.Unlock()
}

// ResetPassword clears the console password with its second factor, ends every
// session and makes a new setup code. Only the manager's own machine can ask for it.
func (m *Manager) ResetPassword(why string) {
	m.mu.Lock()
	had := m.Password != nil
	m.Password, m.PasswordFactor = nil, nil
	m.save()
	m.mu.Unlock()
	m.authMu.Lock()
	m.sessions = map[string]time.Time{}
	m.newCodeLocked()
	m.authMu.Unlock()
	m.tr.Event(trace.Warn, "api", "console password reset from the manager's own machine; a new setup code is shown there (and every browser was signed out)",
		trace.F{"reason": why, "had_password": had})
	m.nudge()
}

// watchReset applies reset requests written while the manager runs.
func (m *Manager) watchReset(stop <-chan struct{}) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		if _, err := os.Stat(m.resetFile()); err == nil {
			os.Remove(m.resetFile())
			m.ResetPassword("reset-request")
		}
		m.nextFromFile()
	}
}

// ---------------------------------------------------------------------------
// Sessions

func (m *Manager) newSession() string { return m.openSession(false, false) }

// openSession: a new browser session; withToken: opened with the admin
// token, so it ends when the token is renewed (rotateAdminToken); setup:
// it lacks the second factor that is asked for (secondfactor.go).
func (m *Manager) openSession(withToken, setup bool) string {
	id := proto.NewToken() + proto.NewToken()[:24]
	m.authMu.Lock()
	now := m.now()
	for k, exp := range m.sessions {
		if now.After(exp) {
			delete(m.sessions, k)
		}
	}
	for k := range m.tokenSess {
		if _, ok := m.sessions[k]; !ok {
			delete(m.tokenSess, k)
		}
	}
	for k := range m.setupSess {
		if _, ok := m.sessions[k]; !ok {
			delete(m.setupSess, k)
		}
	}
	m.sessions[id] = now.Add(sessionTTL)
	if withToken {
		if m.tokenSess == nil {
			m.tokenSess = map[string]bool{}
		}
		m.tokenSess[id] = true
	}
	if setup {
		if m.setupSess == nil {
			m.setupSess = map[string]bool{}
		}
		m.setupSess[id] = true
	}
	m.authMu.Unlock()
	return id
}

// tokenSession: id is a live browser session opened with the admin token.
func (m *Manager) tokenSession(id string) bool {
	if !m.validSession(id) {
		return false
	}
	m.authMu.Lock()
	defer m.authMu.Unlock()
	return m.tokenSess[id]
}

func (m *Manager) validSession(id string) bool {
	if id == "" {
		return false
	}
	m.authMu.Lock()
	defer m.authMu.Unlock()
	for k, exp := range m.sessions {
		if subtle.ConstantTimeCompare([]byte(k), []byte(id)) == 1 {
			if m.now().After(exp) {
				delete(m.sessions, k)
				return false
			}
			return true
		}
	}
	return false
}

// endSessions ends every session but keep.
func (m *Manager) endSessions(keep string) int {
	m.authMu.Lock()
	defer m.authMu.Unlock()
	n := 0
	for k := range m.sessions {
		if k != keep {
			delete(m.sessions, k)
			n++
		}
	}
	return n
}

func sessionOf(r *http.Request) string {
	if c, err := r.Cookie(cookieName); err == nil {
		return c.Value
	}
	return ""
}

func setSessionCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: id, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL.Seconds())})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

// ---------------------------------------------------------------------------
// HTTP

// hAuth (GET /api/auth, no sign-in needed) tells the sign-in page what to
// show. It never carries the setup code.
func (m *Manager) hAuth(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	set := m.Password != nil
	accounts := len(m.Accounts) > 0
	m.mu.Unlock()
	writeJSON(w, 200, map[string]interface{}{"password_set": set, "setup": !set, "persistent": !m.cfg.DataInMemory,
		"signed_in": m.isAdmin(r) || m.whoami(r) != nil, "min_length": MinPasswordLen, "accounts": accounts})
}

type authReq struct {
	Name     string `json:"name"`
	Code     string `json:"code"`
	Password string `json:"password"`
	Token    string `json:"token"`
	Current  string `json:"current"`
	New      string `json:"new"`
	OTP      string `json:"otp"` // of the second factor: the app's code, or a recovery code
}

func readAuth(r *http.Request) authReq {
	var in authReq
	json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&in)
	return in
}

// hSetup (POST /api/setup {code, password}): first use.
func (m *Manager) hSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	ip := hostOf(r.RemoteAddr)
	if d := m.guard.blocked(failSetup, ip); d > 0 {
		m.tr.Event(trace.Warn, "api", "set-up refused from "+r.RemoteAddr+": locked out after wrong setup codes", trace.F{"remote": r.RemoteAddr, "reason": "locked-out", "retry_after_s": int64(d.Seconds())})
		tooMany(w, d)
		return
	}
	in := readAuth(r)
	m.mu.Lock()
	set := m.Password != nil
	m.mu.Unlock()
	if set {
		writeJSON(w, 409, map[string]string{"error": "this manager already has a password: sign in with it", "code": "already_set"})
		return
	}
	if err := checkNewPassword(in.Password); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error(), "code": "weak"})
		return
	}
	m.authMu.Lock()
	ok := m.setupCode != "" && subtle.ConstantTimeCompare([]byte(normCode(in.Code)), []byte(m.setupCode)) == 1
	replaced := false
	if !ok {
		m.setupFails++
		if m.setupFails >= setupMaxFails {
			m.newCodeLocked()
			replaced = true
		}
	}
	fails := m.setupFails
	m.authMu.Unlock()
	if !ok {
		d := m.guard.fail(failSetup, ip)
		m.tr.Event(trace.Warn, "api", "set-up with a wrong setup code from "+r.RemoteAddr, trace.F{"remote": r.RemoteAddr, "reason": "wrong-setup-code", "lockout_s": int64(d.Seconds()), "wrong_codes": fails})
		if replaced {
			m.tr.Event(trace.Warn, "api", fmt.Sprintf("%d wrong setup codes: the code was replaced; the new one is on the manager's own console", setupMaxFails), trace.F{"reason": "setup-code-replaced"})
		}
		if d > 0 {
			tooMany(w, d)
			return
		}
		m.auditActor(actorAnonymous, r.RemoteAddr, "console.setup", "admin", "wrong setup code", trace.F{"remote": r.RemoteAddr, "code_replaced": replaced})
		writeJSON(w, 401, map[string]string{"error": "wrong setup code", "code": "wrong_code"})
		return
	}
	h, err := hashPassword(in.Password)
	if err != nil {
		fail(w, 500, err)
		return
	}
	m.mu.Lock()
	m.Password = h
	m.save()
	m.mu.Unlock()
	m.guard.ok(failSetup, ip)
	m.authMu.Lock()
	m.clearCodeLocked()
	m.sessions = map[string]time.Time{}
	m.authMu.Unlock()
	setSessionCookie(w, m.newSession())
	m.tr.Event(trace.Info, "api", "console password set (first use) from "+r.RemoteAddr, trace.F{"remote": r.RemoteAddr})
	// The first set-up is in the audit record (never the password or the code).
	m.auditResult(r, "console.setup", "admin", "", trace.F{"remote": r.RemoteAddr})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// hLogin (POST /api/login {password} or {token}).
func (m *Manager) hLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	ip := hostOf(r.RemoteAddr)
	if d := m.guard.blocked(failLogin, ip); d > 0 {
		m.tr.Event(trace.Warn, "api", "sign-in refused from "+r.RemoteAddr+": locked out after failed sign-ins", trace.F{"remote": r.RemoteAddr, "reason": "locked-out", "retry_after_s": int64(d.Seconds())})
		tooMany(w, d)
		return
	}
	in := readAuth(r)
	if strings.TrimSpace(in.Name) != "" {
		m.accountLogin(w, r, strings.TrimSpace(in.Name), in.Password, in.OTP)
		return
	}
	var ok bool
	how := "password"
	if strings.TrimSpace(in.Token) != "" {
		how = "admin token"
		ok = eq(strings.TrimSpace(in.Token), m.adminToken())
	} else {
		m.mu.Lock()
		h := m.Password
		m.mu.Unlock()
		if h == nil {
			writeJSON(w, 409, map[string]string{"error": "this manager has no password yet: set it up with the setup code", "code": "setup"})
			return
		}
		ok = h.verify(in.Password)
	}
	if !ok {
		d := m.guard.fail(failLogin, ip)
		reason := "wrong-password"
		if how != "password" {
			reason = "wrong-admin-token"
		}
		m.tr.Event(trace.Warn, "api", "sign-in with a wrong "+how+" from "+r.RemoteAddr, trace.F{"remote": r.RemoteAddr, "reason": reason, "lockout_s": int64(d.Seconds())})
		m.auditResult(r, "console.login", "admin", "wrong "+how, trace.F{"remote": r.RemoteAddr, "with": how})
		if d > 0 {
			tooMany(w, d)
			return
		}
		fail(w, http.StatusUnauthorized, errors.New("wrong "+how))
		return
	}
	setup := false
	if how == "password" { // the admin token is for programs, and the way in when nothing else is
		if !m.passSecond(w, nil, in.OTP, http.StatusUnauthorized, func(why string) {
			m.auditResult(r, "console.login", "admin", why, trace.F{"remote": r.RemoteAddr, "with": how})
		}) {
			return
		}
		m.mu.Lock()
		setup = m.factorMissing(nil)
		m.mu.Unlock()
	}
	m.guard.ok(failLogin, ip)
	setSessionCookie(w, m.openSession(how == "admin token", setup))
	m.tr.Event(trace.Info, "api", "signed in with the "+how+" from "+r.RemoteAddr, trace.F{"remote": r.RemoteAddr, "with": how})
	m.auditResult(r, "console.login", "admin", "", trace.F{"remote": r.RemoteAddr, "with": how})
	out := map[string]bool{"ok": true}
	if setup {
		out["second_factor_setup"] = true
	}
	writeJSON(w, 200, out)
}

// hLogout (POST /api/logout) ends this browser's session on the manager.
func (m *Manager) hLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	if id := sessionOf(r); id != "" {
		m.authMu.Lock()
		delete(m.sessions, id)
		m.authMu.Unlock()
	}
	m.accountLogout(r)
	clearSessionCookie(w)
	http.SetCookie(w, &http.Cookie{Name: acctCookie, Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	m.tr.Event(trace.Info, "api", "signed out from "+r.RemoteAddr, trace.F{"remote": r.RemoteAddr})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// hPassword (POST /api/password {current, new}) changes the password; every
// other browser is signed out.
func (m *Manager) hPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	ip := hostOf(r.RemoteAddr)
	if d := m.guard.blocked(failLogin, ip); d > 0 {
		tooMany(w, d)
		return
	}
	in := readAuth(r)
	m.mu.Lock()
	h := m.Password
	m.mu.Unlock()
	if h == nil {
		writeJSON(w, 409, map[string]string{"error": "this manager has no password yet: set it up with the setup code", "code": "setup"})
		return
	}
	if !h.verify(in.Current) {
		d := m.guard.fail(failLogin, ip)
		m.tr.Event(trace.Warn, "api", "password change with a wrong current password from "+r.RemoteAddr, trace.F{"remote": r.RemoteAddr, "reason": "wrong-password", "lockout_s": int64(d.Seconds())})
		if d > 0 {
			tooMany(w, d)
			return
		}
		writeJSON(w, 400, map[string]string{"error": "the current password is not right", "code": "wrong_current"})
		return
	}
	if err := checkNewPassword(in.New); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error(), "code": "weak"})
		return
	}
	nh, err := hashPassword(in.New)
	if err != nil {
		fail(w, 500, err)
		return
	}
	m.mu.Lock()
	m.Password = nh
	m.save()
	m.mu.Unlock()
	m.guard.ok(failLogin, ip)
	n := m.endSessions(sessionOf(r))
	m.tr.Event(trace.Info, "api", fmt.Sprintf("console password changed from %s; %d other session(s) signed out", r.RemoteAddr, n), trace.F{"remote": r.RemoteAddr, "ended_sessions": n})
	writeJSON(w, 200, map[string]interface{}{"ok": true, "signed_out": n})
}
