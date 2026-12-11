package manager

// Named accounts with roles and scopes (docs/api-reference.md, Accounts). The admin
// token and the console password stay the break-glass account.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// Roles.
const (
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	RoleReadOnly = "read-only"
)

// Scope: what an account sees and uses ("*" in a list: all of that kind).
type Scope struct {
	Connections  []string `json:"connections"`
	Destinations []string `json:"destinations"`
	Tenants      []string `json:"tenants"` // "<scp connection>/<tenant id or name>", "<scp>/admin", "<scp>/*"
	Waves        []string `json:"waves"`
	AddSources   bool     `json:"add_sources,omitempty"`
}

// Account is a named sign-in.
type Account struct {
	Name      string        `json:"name"`
	Role      string        `json:"role"`
	Scope     Scope         `json:"scope"`
	Disabled  bool          `json:"disabled,omitempty"`
	Created   time.Time     `json:"created"`
	CreatedBy string        `json:"created_by,omitempty"`
	Hash      *PasswordHash `json:"password_hash,omitempty"` // never in an answer
}

type acctSession struct {
	name    string
	expires time.Time // sessionTTL after the sign-in, whatever happens
	last    time.Time // the last request: unused for accountIdle ends it
}

// accountIdle: a named account's session unused this long is over.
var accountIdle = 2 * time.Hour

// maxAcctFails: names with wrong-password counts kept; past it the
// stale ones are dropped (a flood of made-up names cannot grow memory).
const maxAcctFails = 10000

type acctFail struct {
	n     int
	first time.Time // the first wrong password of the count
	until time.Time // locked until then
}

// over: the count is of no use any more (not locked, and its minute passed).
func (f *acctFail) over(now time.Time) bool {
	return !now.Before(f.until) && now.Sub(f.first) > time.Minute
}

// MinAccountPasswordLen: an account's password, in characters.
const MinAccountPasswordLen = 12

func listHas(list []string, v string) bool {
	for _, x := range list {
		if x == "*" || (v != "" && strings.EqualFold(x, v)) {
			return true
		}
	}
	return false
}

// tenantIn: an SCP target's tenant is in the scope. m.mu held.
func (m *Manager) tenantIn(a *Account, t *Target) bool {
	if t == nil || t.Pool == "" {
		return false
	}
	for _, s := range a.Scope.Tenants {
		conn, ten, ok := strings.Cut(s, "/")
		if !ok || (conn != "*" && !strings.EqualFold(conn, t.SCP)) {
			continue
		}
		switch {
		case ten == "*":
			return true
		case t.Tenant == "" && strings.EqualFold(ten, "admin"):
			return true
		case t.Tenant != "" && (ten == t.Tenant || strings.EqualFold(ten, t.TenantName)):
			return true
		}
	}
	return false
}

// connIn: a source connection in the scope, or one the account added. m.mu held.
func (m *Manager) connIn(a *Account, name string) bool {
	if name == "" {
		return false
	}
	if listHas(a.Scope.Connections, name) {
		return true
	}
	c := m.Conns[name]
	return c != nil && c.Account == a.Name
}

// scopeKeys: what decides whether a machine is inside an account's scope.
type scopeKeys struct {
	owner     string // the account that created the job
	conn      string // the source's connection ("" for an agent source)
	dest      string // the destination ("" while none is chosen)
	scpTenant string // "<scp>/<tenant id>/<tenant name>" of an SCP target
	wave      string
}

// inScope is THE scope rule (round 10), for seeing as for acting:
//
//   - the source side must be inside: its connection is granted to the
//     account or was added by it (owned); an agent source (no connection)
//     when the account created its job, or (no job yet) when the account's
//     install code enrolled it (Node.Account, round 11);
//   - AND the destination side: the destination (or, for an SCP target,
//     the tenant) is granted. A machine without a destination yet is
//     decided by its source side alone;
//   - a wave scope only narrows: a machine in a wave must be in one of the
//     account's waves when it has any. It never grants.
//
// Admins (and the admin token) see everything. owned(conn): the account
// added that connection. Neither lock needed.
func inScope(a *Account, k scopeKeys, owned func(string) bool) bool {
	if a == nil || a.Role == RoleAdmin {
		return true
	}
	src := false
	if k.conn != "" {
		src = listHas(a.Scope.Connections, k.conn) || owned(k.conn)
	} else {
		src = k.owner != "" && k.owner == a.Name
	}
	if !src {
		return false
	}
	switch {
	case k.scpTenant != "":
		if !tenantKeyIn(a, k.scpTenant) {
			return false
		}
	case k.dest != "":
		if !listHas(a.Scope.Destinations, k.dest) {
			return false
		}
	}
	if len(a.Scope.Waves) > 0 && k.wave != "" && !listHas(a.Scope.Waves, k.wave) {
		return false
	}
	return true
}

// jobKeys: a job's scope keys. m.mu held.
func jobKeys(j *Job) scopeKeys {
	k := scopeKeys{owner: j.Account, dest: j.Destination, wave: j.Wave}
	if j.Origin != nil {
		k.conn = j.Origin.Connection
	}
	if t := j.Target; t != nil && t.Pool != "" {
		k.scpTenant = t.SCP + "/" + t.Tenant + "/" + t.TenantName
	}
	return k
}

// seesJob: the scope rule for a job. m.mu held.
func (m *Manager) seesJob(a *Account, j *Job) bool {
	return inScope(a, jobKeys(j), func(c string) bool { cc := m.Conns[c]; return cc != nil && a != nil && cc.Account == a.Name })
}

// seesRow: the scope rule for a row of /api/machines (built with the job's
// scope keys). m.mu not needed.
func seesRow(a *Account, r *machineRow, owned map[string]bool) bool {
	return inScope(a, scopeKeys{owner: r.owner, conn: r.Connection, dest: r.Destination, scpTenant: r.scpTenant, wave: r.Wave},
		func(c string) bool { return owned[c] })
}

// tenantKeyIn: "<scp>/<tenant id>/<tenant name>" against the scope.
func tenantKeyIn(a *Account, key string) bool {
	p := strings.SplitN(key, "/", 3)
	if len(p) != 3 {
		return false
	}
	for _, s := range a.Scope.Tenants {
		conn, ten, ok := strings.Cut(s, "/")
		if !ok || (conn != "*" && !strings.EqualFold(conn, p[0])) {
			continue
		}
		if ten == "*" || (p[1] == "" && strings.EqualFold(ten, "admin")) || (p[1] != "" && (ten == p[1] || strings.EqualFold(ten, p[2]))) {
			return true
		}
	}
	return false
}

// scopedSet: the machines an account sees.
func (m *Manager) scopedSet(set *machineSet, a *Account) *machineSet {
	if a == nil || a.Role == RoleAdmin {
		return set
	}
	m.mu.Lock()
	owned := map[string]bool{}
	for n, c := range m.Conns {
		if c.Account == a.Name {
			owned[n] = true
		}
	}
	m.mu.Unlock()
	out := &machineSet{gen: set.gen, at: set.at, build: set.build}
	for _, r := range set.rows {
		if seesRow(a, r, owned) {
			out.rows = append(out.rows, r)
		}
	}
	return out
}

// mayUse: an account may create this job (its source, where it goes, its
// wave). A refusal is a scopeErr: the API answers it 403. m.mu held.
func (m *Manager) mayUse(a *Account, j *Job, src *Node) error {
	if err := m.mayUseWhy(a, j, src); err != nil {
		return scopeErr{err}
	}
	return nil
}

func (m *Manager) mayUseWhy(a *Account, j *Job, src *Node) error {
	if a == nil || a.Role == RoleAdmin {
		return nil
	}
	if a.Role != RoleOperator {
		return fmt.Errorf("your account %s (%s) may not add machines", a.Name, a.Role)
	}
	if err := trustedAdminOnly(a, j.Params["change_record"]); err != nil {
		return err
	}
	conn := ""
	if src != nil && src.Origin != nil {
		conn = src.Origin.Connection
	}
	// An agent source is in the scope of the account whose install code
	// enrolled it (credentials.go); a connection's VMs by the connection.
	agentOwn := conn == "" && src != nil && src.Account != "" && src.Account == a.Name
	if !agentOwn && !m.connIn(a, conn) {
		return fmt.Errorf("your account %s may not add machines of %s", a.Name, orText(conn, "this source"))
	}
	if j.Target != nil && j.Target.Pool != "" {
		if !m.tenantIn(a, j.Target) {
			return fmt.Errorf("your account %s may not migrate into SCP tenant %s", a.Name, orText(j.Target.TenantName, "admin"))
		}
	} else if !listHas(a.Scope.Destinations, j.Destination) {
		return fmt.Errorf("your account %s may not migrate to destination %s", a.Name, j.Destination)
	}
	if j.Wave != "" && !listHas(a.Scope.Waves, j.Wave) {
		return fmt.Errorf("your account %s may not use wave %s", a.Name, j.Wave)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Who asks, and may they

func tokenKey(tok string) string {
	s := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(s[:])
}

// bearer: the account session's token, from the Authorization header or
// the account cookie (so the event stream and plain download links work
// in the console).
func bearer(r *http.Request) string {
	a := r.Header.Get("Authorization")
	if strings.HasPrefix(a, "Bearer ") {
		return strings.TrimPrefix(a, "Bearer ")
	}
	if c, err := r.Cookie(acctCookie); err == nil {
		return c.Value
	}
	return ""
}

// whoami: the break-glass account, a named account, or nobody.
func (m *Manager) whoami(r *http.Request) *reqInfo {
	if m.isAdmin(r) {
		return &reqInfo{actor: "admin"}
	}
	tok := bearer(r)
	if tok == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := tokenKey(tok)
	s := m.acctSess[k]
	now := time.Now()
	if s == nil {
		return nil
	}
	if now.After(s.expires) || !s.last.IsZero() && now.Sub(s.last) > accountIdle {
		delete(m.acctSess, k)
		return nil
	}
	a := m.Accounts[s.name]
	if a == nil || a.Disabled {
		return nil
	}
	s.last = now
	return &reqInfo{actor: a.Name, account: a}
}

// allowed is the route policy for named accounts that are not admins:
// anything not listed here is refused. m.mu not held.
func (m *Manager) allowed(ri *reqInfo, r *http.Request) error {
	a := ri.account
	if a == nil || a.Role == RoleAdmin {
		return nil
	}
	p, get := r.URL.Path, r.Method == http.MethodGet
	no := fmt.Errorf("your account %s (%s) may not %s %s", a.Name, a.Role, r.Method, p)
	switch {
	case get && (p == "/api/machines" || p == "/api/summary" || p == "/api/me" || p == "/api/waves" || p == "/api/connections" || p == "/api/capabilities" || p == "/api/plans"):
		return nil // /api/plans: the lists the account imported (plan.go)
	case get && (p == "/api/app-groups" || strings.HasPrefix(p, "/api/app-groups/")):
		return nil // the handler shows the groups whose machines are all in the account's scope
	case p == "/api/logout", p == "/api/me/password", get && p == "/api/events":
		return nil // the stream says "changed" and carries no data
	case get && strings.HasPrefix(p, "/api/waves/"):
		if listHas(a.Scope.Waves, strings.SplitN(strings.TrimPrefix(p, "/api/waves/"), "/", 2)[0]) {
			return nil
		}
		return errNotFound
	case get && strings.HasPrefix(p, "/api/connections/"):
		parts := strings.SplitN(strings.TrimPrefix(p, "/api/connections/"), "/", 2)
		m.mu.Lock()
		ok := m.connIn(a, parts[0])
		m.mu.Unlock()
		if ok && (len(parts) == 1 || parts[1] == "vms" || parts[1] == "tree") {
			// The connection itself (its card), and its VMs.
			return nil
		}
		return errNotFound
	case get && strings.HasPrefix(p, "/api/jobs/") && !strings.HasPrefix(p, "/api/jobs/batch"):
		return m.jobVisible(a, strings.TrimPrefix(p, "/api/jobs/"))
	case get && strings.HasPrefix(p, "/api/jobs/batch"):
		return nil // filtered by the handler
	}
	if a.Role != RoleOperator {
		return no
	}
	switch {
	case get && p == "/api/enroll":
		return nil // an install code in the account's source scope (credentials.go)
	case p == "/api/jobs" || p == "/api/jobs/batch" || p == "/api/machines/act" || p == "/api/mappings/resolve":
		return nil // the handlers check the scope of what is named
	case p == "/api/plans" || strings.HasPrefix(p, "/api/plans/"):
		return nil // a list is its importer's; applying one checks the scope of every machine (plan.go)
	case p == "/api/app-groups" || strings.HasPrefix(p, "/api/app-groups/"):
		return nil // the handler checks the scope of the group's machines and of those named
	case strings.HasPrefix(p, "/api/jobs/batch/"), get && strings.HasPrefix(p, "/api/machines/act/"):
		return nil // filtered by the handler
	case strings.HasPrefix(p, "/api/jobs/") && strings.HasSuffix(p, "/takeover"):
		// Taking a machine over removes another manager's snapshots on
		// the source: an admin decides that.
		return no
	case strings.HasPrefix(p, "/api/jobs/"):
		return m.jobVisible(a, strings.SplitN(strings.TrimPrefix(p, "/api/jobs/"), "/", 2)[0])
	case strings.HasPrefix(p, "/api/waves/") && strings.Count(strings.TrimPrefix(p, "/api/waves/"), "/") == 1:
		wp := strings.SplitN(strings.TrimPrefix(p, "/api/waves/"), "/", 2)
		w := wp[0]
		if listHas(a.Scope.Waves, w) && wp[1] == "rename" {
			// A new name is a change of the wave itself, as its settings
			// are: an admin decides that.
			return no
		}
		if listHas(a.Scope.Waves, w) {
			return nil
		}
		return errNotFound
	case p == "/api/connections" && r.Method == http.MethodPost && a.Scope.AddSources:
		return nil
	}
	return no
}

var errNotFound = errors.New("not found")

func (m *Manager) jobVisible(a *Account, id string) error {
	id = strings.SplitN(id, "/", 2)[0]
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.Jobs[id]; j != nil && m.seesJob(a, j) {
		return nil
	}
	return errNotFound
}

// ---------------------------------------------------------------------------
// HTTP

type accountView struct {
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	Scope     Scope     `json:"scope"`
	Disabled  bool      `json:"disabled"`
	Created   time.Time `json:"created"`
	CreatedBy string    `json:"created_by,omitempty"`
	// Sessions: how many sign-ins of the account are open now (in the list
	// of accounts only): POST /api/accounts/{name}/signout ends them.
	Sessions int `json:"sessions,omitempty"`
}

func viewOf(a *Account) accountView {
	return accountView{Name: a.Name, Role: a.Role, Scope: a.Scope, Disabled: a.Disabled, Created: a.Created, CreatedBy: a.CreatedBy}
}

// accountLogin: POST /api/login with a name.
func (m *Manager) accountLogin(w http.ResponseWriter, r *http.Request, name, pw string) {
	now := time.Now()
	m.mu.Lock()
	if f := m.acctFails[name]; f != nil && now.Before(f.until) {
		m.mu.Unlock()
		m.auditSignInFailed(r, name, "locked out after wrong passwords", nil)
		tooMany(w, f.until.Sub(now))
		return
	}
	a := m.Accounts[name]
	var h *PasswordHash
	if a != nil && !a.Disabled {
		h = a.Hash
	}
	m.mu.Unlock()
	ok := h.verify(pw)
	if h == nil {
		dummyVerify(pw)
	}
	ip := hostOf(r.RemoteAddr)
	if !ok {
		// Per address too: many names tried from one place slow down
		// like many passwords for one name.
		if d := m.guard.fail(failLogin, ip); d > 0 {
			m.mu.Lock()
			m.noteAcctFail(name, now)
			m.mu.Unlock()
			m.auditSignInFailed(r, name, "wrong name or password; this address is slowed down", trace.F{"remote": r.RemoteAddr})
			tooMany(w, d)
			return
		}
	}
	m.mu.Lock()
	if !ok {
		m.noteAcctFail(name, now)
		m.mu.Unlock()
		m.auditSignInFailed(r, name, "wrong name or password", trace.F{"remote": r.RemoteAddr})
		fail(w, http.StatusUnauthorized, errors.New("wrong name or password"))
		return
	}
	delete(m.acctFails, name)
	m.guard.ok(failLogin, ip)
	for k, s := range m.acctSess {
		if now.After(s.expires) || !s.last.IsZero() && now.Sub(s.last) > accountIdle {
			delete(m.acctSess, k)
		}
	}
	tok := proto.NewToken() + proto.NewToken()
	trace.Secret(tok)
	exp := now.Add(sessionTTL)
	if m.acctSess == nil {
		m.acctSess = map[string]*acctSession{}
	}
	m.acctSess[tokenKey(tok)] = &acctSession{name: name, expires: exp, last: now}
	v := viewOf(a)
	m.mu.Unlock()
	m.audit(withReq(r, &reqInfo{actor: name, account: a}), "account.login", name, nil)
	http.SetCookie(w, &http.Cookie{Name: acctCookie, Value: tok, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL.Seconds())})
	writeJSON(w, 200, map[string]interface{}{"token": tok, "expires": exp.UTC(), "account": v})
}

// noteAcctFail counts a wrong password for name: 5 within a minute lock
// the name for a minute. m.mu held.
func (m *Manager) noteAcctFail(name string, now time.Time) {
	if m.acctFails == nil {
		m.acctFails = map[string]*acctFail{}
	}
	if len(m.acctFails) >= maxAcctFails {
		for k, f := range m.acctFails {
			if f.over(now) {
				delete(m.acctFails, k)
			}
		}
	}
	// The count starts at the first wrong password and lasts a minute. (It
	// was started over at every wrong password: a count that was never
	// locked had no time, and "a minute after no time" is always past. So
	// the count stayed at 1 and no name was ever locked; only the limit
	// per address held.)
	f := m.acctFails[name]
	if f == nil || f.over(now) {
		f = &acctFail{first: now}
	}
	f.n++
	if f.n >= 5 {
		f.until, f.n, f.first = now.Add(time.Minute), 0, now
	}
	m.acctFails[name] = f
}

var dummyHash, _ = hashPassword("hcimig-no-such-account")

// dummyVerify spends what a real check costs, so a missing name does not
// answer faster than a wrong password.
func dummyVerify(pw string) { dummyHash.verify(pw) }

// accountLogout ends the bearer's account session, if it is one.
func (m *Manager) accountLogout(r *http.Request) {
	if tok := bearer(r); tok != "" {
		m.mu.Lock()
		delete(m.acctSess, tokenKey(tok))
		m.mu.Unlock()
	}
}

// hMePassword: POST /api/me/password {current, new}: a named account
// changes its own password. Its other sessions end; this one stays.
func (m *Manager) hMePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	a := acctOf(r)
	if a == nil {
		fail(w, 400, errors.New("the break-glass sign-in changes its password with POST /api/password"))
		return
	}
	ip := hostOf(r.RemoteAddr)
	if d := m.guard.blocked(failLogin, ip); d > 0 {
		tooMany(w, d)
		return
	}
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		fail(w, 400, err)
		return
	}
	m.mu.Lock()
	h := a.Hash
	m.mu.Unlock()
	if !h.verify(in.Current) {
		d := m.guard.fail(failLogin, ip)
		m.auditResult(r, "account.password", a.Name, "the current password is not right", trace.F{"remote": r.RemoteAddr})
		if d > 0 {
			tooMany(w, d)
			return
		}
		writeJSON(w, 400, map[string]string{"error": "the current password is not right", "code": "wrong_current"})
		return
	}
	if len([]rune(in.New)) < MinAccountPasswordLen {
		writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("a password of at least %d characters", MinAccountPasswordLen), "code": "weak"})
		return
	}
	nh, err := hashPassword(in.New)
	if err != nil {
		fail(w, 500, err)
		return
	}
	keep := tokenKey(bearer(r))
	m.mu.Lock()
	a.Hash = nh
	n := 0
	for k, s := range m.acctSess {
		if s.name == a.Name && k != keep {
			delete(m.acctSess, k)
			n++
		}
	}
	m.save()
	m.mu.Unlock()
	m.guard.ok(failLogin, ip)
	m.audit(r, "account.password", a.Name, trace.F{"ended_sessions": n})
	writeJSON(w, 200, map[string]interface{}{"ok": true, "signed_out": n})
}

// allAbilities: what the console may offer, by name (docs/api.md,
// "GET /api/me"). abilitiesOf follows the route policy (allowed).
var allAbilities = []string{"view", "jobs.create", "jobs.act", "jobs.target", "batch", "resolve", "waves.act", "sources.add",
	"jobs.takeover", "mappings.edit", "destinations.edit", "connections.edit", "scp.edit", "settings", "network", "accounts",
	"audit", "archive", "backup", "restore", "password.own", "plans"}

func abilitiesOf(a *Account) []string {
	if a == nil || a.Role == RoleAdmin {
		return allAbilities
	}
	out := []string{"view", "password.own"}
	if a.Role == RoleOperator {
		out = append(out, "jobs.create", "jobs.act", "jobs.target", "batch", "resolve", "plans")
		if len(a.Scope.Waves) > 0 {
			out = append(out, "waves.act")
		}
		if a.Scope.AddSources {
			out = append(out, "sources.add")
		}
	}
	return out
}

// hMe: GET /api/me.
func (m *Manager) hMe(w http.ResponseWriter, r *http.Request) {
	ri := reqOf(r)
	m.mu.Lock()
	exist := len(m.Accounts) > 0
	m.mu.Unlock()
	if ri == nil || ri.account == nil {
		writeJSON(w, 200, map[string]interface{}{"actor": "admin", "role": RoleAdmin, "break_glass": true, "accounts": exist, "abilities": abilitiesOf(nil)})
		return
	}
	writeJSON(w, 200, map[string]interface{}{"actor": ri.actor, "role": ri.account.Role, "scope": ri.account.Scope, "break_glass": false,
		"accounts": exist, "abilities": abilitiesOf(ri.account)})
}

// hAccounts: /api/accounts and /api/accounts/<name>. Admins only (the
// route policy refuses the others).
func (m *Manager) hAccounts(w http.ResponseWriter, r *http.Request) {
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/accounts"), "/")
	var in struct {
		Name     string  `json:"name"`
		Role     string  `json:"role"`
		Scope    *Scope  `json:"scope"`
		Disabled *bool   `json:"disabled"`
		Password *string `json:"password"`
	}
	if (r.Method == http.MethodPost || r.Method == http.MethodPut) && !strings.HasSuffix(name, "/signout") {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
	}
	by := "admin"
	if ri := reqOf(r); ri != nil {
		by = ri.actor
	}
	switch {
	case name == "" && r.Method == http.MethodGet:
		m.mu.Lock()
		out := []accountView{}
		open, now := map[string]int{}, time.Now()
		for _, s := range m.acctSess {
			if now.Before(s.expires) && now.Sub(s.last) < accountIdle {
				open[s.name]++
			}
		}
		for _, a := range m.Accounts {
			v := viewOf(a)
			v.Sessions = open[a.Name]
			out = append(out, v)
		}
		m.mu.Unlock()
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		writeJSON(w, 200, map[string]interface{}{"accounts": out})
	case name == "" && r.Method == http.MethodPost:
		in.Name = strings.TrimSpace(in.Name)
		if in.Name == "" || in.Name == "admin" || in.Name == actorAnonymous || in.Name == "node" || in.Name == "manager" || strings.ContainsAny(in.Name, "/?# ") {
			// admin, anonymous, node and manager name others in the audit record.
			fail(w, 400, errors.New("an account needs a name that is not admin, anonymous, node or manager, with no spaces or / ? #"))
			return
		}
		if in.Role != RoleAdmin && in.Role != RoleOperator && in.Role != RoleReadOnly {
			fail(w, 400, errors.New("role: admin, operator or read-only"))
			return
		}
		if in.Password == nil || len([]rune(*in.Password)) < MinAccountPasswordLen {
			fail(w, 400, fmt.Errorf("a password of at least %d characters", MinAccountPasswordLen))
			return
		}
		h, err := hashPassword(*in.Password)
		if err != nil {
			fail(w, 500, err)
			return
		}
		a := &Account{Name: in.Name, Role: in.Role, Created: time.Now().UTC(), CreatedBy: by, Hash: h}
		if in.Scope != nil {
			a.Scope = *in.Scope
		}
		m.mu.Lock()
		if m.Accounts[a.Name] != nil {
			m.mu.Unlock()
			fail(w, 409, fmt.Errorf("there is already an account called %q", a.Name))
			return
		}
		if m.Accounts == nil {
			m.Accounts = map[string]*Account{}
		}
		m.Accounts[a.Name] = a
		m.save()
		m.mu.Unlock()
		m.audit(r, "account.create", a.Name, trace.F{"role": a.Role, "scope": a.Scope})
		writeJSON(w, 200, viewOf(a))
	case name != "" && r.Method == http.MethodPut:
		var h *PasswordHash
		if in.Password != nil {
			if len([]rune(*in.Password)) < MinAccountPasswordLen {
				fail(w, 400, fmt.Errorf("a password of at least %d characters", MinAccountPasswordLen))
				return
			}
			var err error
			if h, err = hashPassword(*in.Password); err != nil {
				fail(w, 500, err)
				return
			}
		}
		m.mu.Lock()
		a := m.Accounts[name]
		if a == nil {
			m.mu.Unlock()
			fail(w, 404, errors.New("no such account"))
			return
		}
		if in.Role != "" {
			if in.Role != RoleAdmin && in.Role != RoleOperator && in.Role != RoleReadOnly {
				m.mu.Unlock()
				fail(w, 400, errors.New("role: admin, operator or read-only"))
				return
			}
			a.Role = in.Role
		}
		if in.Scope != nil {
			a.Scope = *in.Scope
		}
		if in.Disabled != nil {
			a.Disabled = *in.Disabled
		}
		if h != nil {
			a.Hash = h
		}
		if a.Disabled || h != nil {
			m.endAccountSessions(a.Name)
		}
		m.save()
		v := viewOf(a)
		m.mu.Unlock()
		m.audit(r, "account.change", name, trace.F{"role": v.Role, "scope": v.Scope, "disabled": v.Disabled, "password": h != nil})
		writeJSON(w, 200, v)
	case strings.HasSuffix(name, "/signout") && r.Method == http.MethodPost:
		name = strings.TrimSuffix(name, "/signout")
		m.mu.Lock()
		a := m.Accounts[name]
		n := 0
		for k, s := range m.acctSess {
			if s.name == name {
				delete(m.acctSess, k)
				n++
			}
		}
		m.mu.Unlock()
		if a == nil {
			fail(w, 404, fmt.Errorf("no account %q", name))
			return
		}
		m.audit(r, "account.signout", name, trace.F{"ended_sessions": n})
		writeJSON(w, 200, map[string]interface{}{"ok": true, "signed_out": n})
	case name != "" && r.Method == http.MethodDelete:
		m.mu.Lock()
		if m.Accounts[name] == nil {
			m.mu.Unlock()
			fail(w, 404, errors.New("no such account"))
			return
		}
		delete(m.Accounts, name)
		m.endAccountSessions(name)
		m.save()
		m.mu.Unlock()
		m.audit(r, "account.remove", name, nil)
		writeJSON(w, 200, map[string]bool{"ok": true})
	case name == "":
		wrongMethod(w, "GET or POST")
	case strings.HasSuffix(name, "/signout") && !strings.Contains(strings.TrimSuffix(name, "/signout"), "/"):
		wrongMethod(w, "POST")
	case strings.Contains(name, "/"):
		noSuchCall(w, r, "an account has PUT and DELETE /api/accounts/{name} and POST .../signout")
	default:
		wrongMethod(w, "PUT or DELETE")
	}
}

// endAccountSessions: m.mu held.
func (m *Manager) endAccountSessions(name string) {
	for k, s := range m.acctSess {
		if s.name == name {
			delete(m.acctSess, k)
		}
	}
}

// acctOf: the named account of a request (nil: break-glass admin).
func acctOf(r *http.Request) *Account {
	if ri := reqOf(r); ri != nil {
		return ri.account
	}
	return nil
}

// actorAccount: the account name to record as a job's creator.
func actorAccount(r *http.Request) string {
	if a := acctOf(r); a != nil {
		return a.Name
	}
	return ""
}

// batchFilter: which batches an account sees (it started them, or may see
// their connection). Built before bt.mu is taken (m.mu is not held with it).
func (m *Manager) batchFilter(a *Account) func(*Batch) bool {
	if a == nil || a.Role == RoleAdmin {
		return func(*Batch) bool { return true }
	}
	m.mu.Lock()
	conns := map[string]bool{}
	for n := range m.Conns {
		conns[n] = m.connIn(a, n)
	}
	m.mu.Unlock()
	return func(b *Batch) bool { return b.Account == a.Name || conns[b.Connection] }
}

func accountName(a *Account) string {
	if a == nil {
		return ""
	}
	return a.Name
}
