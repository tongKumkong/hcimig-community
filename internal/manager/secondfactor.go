package manager

// A second factor at sign-in: besides the password a code from an authenticator app on
// the person's phone (TOTP, RFC 6238: six digits, new every 30 seconds). Each person sets
// it up for their own sign-in, a named account or the console's own password, and nothing
// changes for who does not. A setting makes it a must for every sign-in that may order
// something.
//
// Nobody is locked out by it. The app's codes come with ten recovery codes; an
// administrator turns it off for an account; for the console's own password the reset on
// the manager's own machine (auth.go) clears it, too. Not asked: the admin token, which
// programs use, and the agents.
//
// The app's key has to be readable for the manager, unlike a password. It is in the state
// only sealed, and what opens it is in a file of its own that no state, log or
// diagnostics bundle holds. It is not in the vault of the platform sign-ins: "Keep
// platform sign-ins" off erases that one.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/qr"
	"hcimig/internal/trace"
)

// SecondFactor is that of one sign-in.
type SecondFactor struct {
	Box   string    `json:"box"` // the app's key, sealed (factorKeyFile)
	Since time.Time `json:"since"`
	Used  int64     `json:"used,omitempty"` // the last code's 30 seconds: no code counts twice
	// Early: codes that were typed before their time. The answer says that they are right for
	// another time, and who only guesses could keep one for that, so they count no more.
	Early    []int64  `json:"early,omitempty"`
	Salt     string   `json:"salt"`
	Iter     int      `json:"iter"`
	Recovery []string `json:"recovery"` // the recovery codes not used yet, hashed
}

const (
	otpStep = 30 // seconds
	// otpOff: how far a code may be from the manager's time for the answer to say so: a
	// clock that is wrong is the usual reason why a right code is refused.
	otpOff = 3600 / otpStep
	// factorSetupFor: how long a key that was shown can be confirmed.
	factorSetupFor = 15 * time.Minute
	recoveryCodes  = 10
	failFactor     = "second-factor"
)

var factorText = base32.StdEncoding.WithPadding(base32.NoPadding)

// factorSetup is a key that was shown and not confirmed yet. In memory only.
type factorSetup struct {
	key   string
	until time.Time
}

// signInName: a named account, or nil for the console's own password.
func signInName(a *Account) string {
	if a == nil {
		return "admin" // no account can be called that
	}
	return a.Name
}

// factorOf: where its second factor is kept. m.mu held.
func (m *Manager) factorOf(a *Account) **SecondFactor {
	if a == nil {
		return &m.PasswordFactor
	}
	return &a.Second
}

// factorMust: the settings ask this sign-in for a second factor. m.mu held.
func (m *Manager) factorMust(a *Account) bool {
	return m.Options.SecondFactorMust && (a == nil || a.Role != RoleReadOnly)
}

// factorMissing: it has none although one is asked for. A sign-in that begins like this
// can do nothing but set one up (whileSetup); one that was open before goes on, so that
// the setting stops nobody in the middle of their work. m.mu held.
func (m *Manager) factorMissing(a *Account) bool { return m.factorMust(a) && *m.factorOf(a) == nil }

func factorKeyFile(dataDir string) string { return filepath.Join(dataDir, "second-factor.key") }
func (m *Manager) factorKeyFile() string  { return factorKeyFile(m.cfg.DataDir) }

func factorAAD(who string) string { return "second factor\x00" + who }

// otp is the app's code for one step of 30 seconds.
func otp(key []byte, step int64) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(step))
	h := hmac.New(sha1.New, key)
	h.Write(b[:])
	s := h.Sum(nil)
	n := binary.BigEndian.Uint32(s[s[len(s)-1]&15:]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1000000)
}

// otpAt finds the step of a code: the present one, the one before or after it (ok), else
// one within otpOff. after: codes up to that step count no more.
func otpAt(key []byte, code string, now time.Time, after int64) (step int64, ok bool) {
	at := now.Unix() / otpStep
	for d := int64(0); d <= otpOff; d++ {
		for _, s := range []int64{at - d, at + d} {
			if s > after && subtle.ConstantTimeCompare([]byte(otp(key, s)), []byte(code)) == 1 {
				return s, d <= 1
			}
		}
	}
	return 0, false
}

// hash of a recovery code. They have 60 random bits; with one salt for all of a sign-in
// each try is one hash to work out.
func (f *SecondFactor) hash(code string) string {
	b, _ := base64.StdEncoding.DecodeString(f.Salt)
	return base64.StdEncoding.EncodeToString(pbkdf2SHA256([]byte(code), b, f.Iter, 32))
}

// recoveryText: the letters of the recovery codes, without those that look like another.
const recoveryText = "0123456789abcdefghjkmnpqrstvwxyz"

// plainCode: what a person typed, without the blanks and dashes that codes are shown with.
func plainCode(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '-':
			return -1
		case 'o':
			return '0'
		case 'i', 'l':
			return '1'
		}
		return r
	}, strings.ToLower(s))
}

// codeRefused is why a code is not taken, with a word for programs.
type codeRefused struct{ word, text, clock string }

func (e *codeRefused) Error() string { return e.text }

func (e *codeRefused) answer(w http.ResponseWriter, code int) {
	out := map[string]string{"code": e.word, "error": e.text}
	if e.clock != "" {
		out["clock"] = e.clock
	}
	writeJSON(w, code, out)
}

var (
	codeWrong = &codeRefused{word: "second_factor_wrong", text: "this code is not right. The app shows a new one every 30 seconds, and a code that was used counts no more"}
	codeNoKey = &codeRefused{word: "second_factor_key", text: "the codes of the app cannot be checked: the manager's file second-factor.key is missing or another one. Use a recovery code, or have the second factor turned off"}
)

// codeClock: the code is right for another time than now.
func codeClock(now time.Time) *codeRefused {
	at := now.UTC().Format(time.RFC3339)
	return &codeRefused{word: "second_factor_clock", clock: at, text: "this code is right for another time. The manager's clock shows " + at + ": set its clock or that of the phone right, or use a recovery code"}
}

// takeCode checks a code of a's second factor and marks it as used. recovery: it was one
// of the recovery codes.
func (m *Manager) takeCode(a *Account, code string) (recovery bool, no *codeRefused) {
	code = plainCode(code)
	now := m.now()
	m.mu.Lock()
	f := *m.factorOf(a)
	m.mu.Unlock()
	if f == nil {
		return false, nil
	}
	if len(code) == 6 && strings.Trim(code, "0123456789") == "" {
		key, err := m.openFactor(signInName(a), f.Box)
		if err != nil {
			return false, codeNoKey
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		step, ok := otpAt(key, code, now, f.Used)
		early, was := []int64{}, false
		for _, s := range f.Early {
			if was = was || s == step; s >= now.Unix()/otpStep-1 {
				early = append(early, s)
			}
		}
		switch {
		case ok && was:
			return false, codeWrong
		case ok:
			f.Used, f.Early = step, early
			m.save()
			return false, nil
		case step != 0:
			if !was && step > now.Unix()/otpStep {
				f.Early = append(early, step)
				m.save()
			}
			return false, codeClock(now)
		}
		return false, codeWrong
	}
	h := f.hash(code)
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range f.Recovery {
		if subtle.ConstantTimeCompare([]byte(r), []byte(h)) == 1 {
			f.Recovery = append(append([]string{}, f.Recovery[:i]...), f.Recovery[i+1:]...)
			m.save()
			return true, nil
		}
	}
	return false, codeWrong
}

func (m *Manager) openFactor(who, box string) ([]byte, error) {
	k, err := keyFile(m.factorKeyFile(), false)
	if err != nil {
		return nil, err
	}
	s, err := vaultOpen(k, factorAAD(who), "", "", box)
	if err != nil {
		return nil, err
	}
	return factorText.DecodeString(s)
}

// passSecond is the second step where the password was right. It answers the call itself
// where that ends here, with status: 401 at a sign-in, 400 within one, which goes on.
// refused notes a refusal in the audit record.
func (m *Manager) passSecond(w http.ResponseWriter, a *Account, code string, status int, refused func(why string)) bool {
	who := signInName(a)
	m.mu.Lock()
	on := *m.factorOf(a) != nil
	m.mu.Unlock()
	if !on {
		return true
	}
	if d := m.guard.blocked(failFactor, who); d > 0 {
		refused("locked out after wrong codes of the second factor")
		tooManyCodes(w, d)
		return false
	}
	if strings.TrimSpace(code) == "" {
		// Not a failure: a page asks for the code once it knows that there is one.
		writeJSON(w, status, map[string]string{"code": "second_factor", "error": "this sign-in has a second factor: send the code of the authenticator app, or a recovery code, as otp as well"})
		return false
	}
	recovery, no := m.takeCode(a, code)
	if no != nil {
		d := m.guard.fail(failFactor, who)
		refused("the password was right, the code of the second factor was not")
		if d > 0 {
			tooManyCodes(w, d)
			return false
		}
		no.answer(w, status)
		return false
	}
	m.guard.ok(failFactor, who)
	if recovery {
		m.mu.Lock()
		left := len((*m.factorOf(a)).Recovery)
		m.mu.Unlock()
		m.tr.Event(trace.Warn, "api", fmt.Sprintf("%s signed in with a recovery code; %d are left", who, left), trace.F{"account": who, "recovery_left": left})
	}
	return true
}

// tooManyCodes: wrong codes count for the sign-in, wherever they come from: who tries
// them has its password.
func tooManyCodes(w http.ResponseWriter, d time.Duration) {
	s := int(math.Ceil(d.Seconds()))
	w.Header().Set("Retry-After", strconv.Itoa(s))
	fail(w, http.StatusTooManyRequests, fmt.Errorf("too many wrong codes for this sign-in: try again in %d s", s))
}

// factorView is what a person is told of their own second factor (GET /api/me).
type factorView struct {
	On    bool       `json:"on"`
	Since *time.Time `json:"since,omitempty"`
	Left  int        `json:"recovery_left"`
	// Required: the settings ask for one. Setup: this sign-in can do nothing else before
	// it has one.
	Required bool `json:"required"`
	Setup    bool `json:"setup"`
}

// factorViewOf: m.mu held.
func (m *Manager) factorViewOf(a *Account, setup bool) factorView {
	v := factorView{Required: m.factorMust(a), Setup: setup}
	if f := *m.factorOf(a); f != nil {
		v.On, v.Since, v.Left = true, &f.Since, len(f.Recovery)
	}
	return v
}

// whileSetup: what a sign-in can call that has to set up its second factor first.
func whileSetup(r *http.Request) bool {
	switch r.URL.Path {
	case "/api/me", "/api/capabilities":
		return r.Method == http.MethodGet
	case "/api/me/second-factor", "/api/logout":
		return true
	}
	return false
}

// hMeFactor: POST /api/me/second-factor. {current[, otp]} shows a new key for the app,
// {otp} with its first code turns it on and shows the recovery codes, {off, current, otp}
// turns it off. Where there is one already, a new one needs a code of it.
func (m *Manager) hMeFactor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var in struct {
		Current string `json:"current"`
		OTP     string `json:"otp"`
		Off     bool   `json:"off"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in); err != nil {
		fail(w, 400, err)
		return
	}
	a, ri := acctOf(r), reqOf(r)
	who := signInName(a)
	no := func(code int, word, text string) {
		m.auditResult(r, "account.second-factor", who, text, nil)
		writeJSON(w, code, map[string]string{"code": word, "error": text})
	}
	if in.Current == "" && in.OTP != "" && !in.Off {
		m.confirmFactor(w, r, a, in.OTP, no)
		return
	}
	ip := hostOf(r.RemoteAddr)
	if d := m.guard.blocked(failLogin, ip); d > 0 {
		tooMany(w, d)
		return
	}
	m.mu.Lock()
	h, on, must := m.Password, *m.factorOf(a) != nil, m.factorMust(a)
	if a != nil {
		h = a.Hash
	}
	m.mu.Unlock()
	switch {
	case h == nil:
		no(409, "no_password", "the console has no password yet, so there is nothing to add a second factor to: set the password first")
		return
	case ri.setup && in.Current == "": // it signed in with the password for this
	case !h.verify(in.Current):
		d := m.guard.failAs(failLogin, ip, who)
		m.auditResult(r, "account.second-factor", who, "the current password is not right", trace.F{"remote": r.RemoteAddr})
		if d > 0 {
			tooMany(w, d)
			return
		}
		writeJSON(w, 400, map[string]string{"code": "wrong_current", "error": "the current password is not right"})
		return
	}
	m.guard.okAs(failLogin, ip, who)
	if in.Off && !on {
		no(409, "off", "there is no second factor to turn off")
		return
	}
	if in.Off && must {
		no(409, "required", "this manager asks for a second factor, so it cannot be turned off. For another phone, set it up again")
		return
	}
	if on && !m.passSecond(w, a, in.OTP, http.StatusBadRequest, func(why string) { m.auditResult(r, "account.second-factor", who, why, nil) }) {
		return
	}
	if in.Off {
		m.mu.Lock()
		*m.factorOf(a) = nil
		m.save()
		m.mu.Unlock()
		m.audit(r, "account.second-factor", who, trace.F{"on": false})
		writeJSON(w, 200, map[string]bool{"on": false})
		return
	}
	raw := make([]byte, 20)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		fail(w, 500, err)
		return
	}
	key := factorText.EncodeToString(raw)
	trace.Secret(key)
	m.mu.Lock()
	if m.factorSetups == nil {
		m.factorSetups = map[string]factorSetup{}
	}
	m.factorSetups[who] = factorSetup{key: key, until: m.now().Add(factorSetupFor)}
	m.mu.Unlock()
	uri := factorURI(who, r.Host, key)
	code, err := qr.Encode(uri)
	if err != nil {
		code = nil // the key can be typed
	}
	rows := []string{}
	for _, l := range code {
		b := make([]byte, len(l))
		for i, dark := range l {
			if b[i] = '0'; dark {
				b[i] = '1'
			}
		}
		rows = append(rows, string(b))
	}
	m.audit(r, "account.second-factor", who, trace.F{"key_shown": true})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]interface{}{"key": key, "uri": uri, "qr": rows, "valid_s": int(factorSetupFor.Seconds())})
}

// factorURI is what the app takes from the picture. The address tells the entries of
// several managers apart in it.
func factorURI(who, host, key string) string {
	who, host = truncRunes(who, 40), truncRunes(host, 60)
	return "otpauth://totp/" + url.PathEscape("hcimig:"+who+"@"+host) + "?secret=" + key + "&issuer=hcimig"
}

// confirmFactor turns the second factor on: the app has the key, as its first code shows.
func (m *Manager) confirmFactor(w http.ResponseWriter, r *http.Request, a *Account, code string, no func(int, string, string)) {
	who, now := signInName(a), m.now()
	if d := m.guard.blocked(failFactor, who); d > 0 {
		tooManyCodes(w, d)
		return
	}
	m.mu.Lock()
	s, shown := m.factorSetups[who]
	m.mu.Unlock()
	if !shown || now.After(s.until) {
		no(409, "expired", "the key for the app is too old, or none was asked for: begin again")
		return
	}
	raw, _ := factorText.DecodeString(s.key)
	step, ok := otpAt(raw, plainCode(code), now, 0)
	if !ok {
		why := codeWrong
		if step != 0 {
			why = codeClock(now)
		}
		m.guard.fail(failFactor, who)
		m.auditResult(r, "account.second-factor", who, why.text, nil)
		why.answer(w, 400)
		return
	}
	k, err := keyFile(m.factorKeyFile(), true)
	if err != nil {
		fail(w, 500, fmt.Errorf("the second factor could not be kept: %v", err))
		return
	}
	box, err := vaultSeal(k, factorAAD(who), "", "", s.key)
	if err != nil {
		fail(w, 500, err)
		return
	}
	b := make([]byte, 16+recoveryCodes*12)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		fail(w, 500, err)
		return
	}
	f := &SecondFactor{Box: box, Since: now.UTC(), Used: step, Salt: base64.StdEncoding.EncodeToString(b[:16]), Iter: pbkdf2Iter}
	var codes []string
	for i := 0; i < recoveryCodes; i++ {
		c := ""
		for _, x := range b[16+12*i : 28+12*i] {
			c += string(recoveryText[x&31])
		}
		f.Recovery = append(f.Recovery, f.hash(c))
		c = c[:4] + "-" + c[4:8] + "-" + c[8:]
		trace.Secret(c)
		codes = append(codes, c)
	}
	m.mu.Lock()
	delete(m.factorSetups, who)
	*m.factorOf(a) = f
	m.save()
	m.mu.Unlock()
	m.guard.ok(failFactor, who)
	n := m.endOtherSessions(r, a)
	m.audit(r, "account.second-factor", who, trace.F{"on": true, "ended_sessions": n})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]interface{}{"on": true, "recovery": codes, "signed_out": n})
}

// endOtherSessions of a sign-in: they were opened with what counts no more, the old
// password, or the password without a second factor.
func (m *Manager) endOtherSessions(r *http.Request, a *Account) (ended int) {
	if a == nil {
		return m.endSessions(sessionOf(r))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	keep := tokenKey(bearer(r))
	for k, s := range m.acctSess {
		if s.name == a.Name && k != keep {
			delete(m.acctSess, k)
			ended++
		}
	}
	return ended
}
