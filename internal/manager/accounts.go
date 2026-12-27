package manager

// Named accounts with roles and scopes (docs/api-reference.md, Accounts). The admin
// token and the console password stay the break-glass account.

import (
	"crypto/sha256"
	"encoding/base64"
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
	Tenants      []string `json:"tenants"` // "<scp connection>/<tenant id or exact name>", "<scp>/admin", "<scp>/*"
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
	Second    *SecondFactor `json:"second_factor,omitempty"` // the same (secondfactor.go)
}

type acctSession struct {
	name    string
	expires time.Time // sessionTTL after the sign-in, whatever happens
	last    time.Time // the last request: unused for accountIdle ends it
	setup   bool      // signed in without the second factor that is asked for (secondfactor.go)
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
	return tenantKeyIn(a, t.SCP+"/"+t.Tenant+"/"+t.TenantName, m.tenantShared)
}

// scopeTenant: whether a scope entry's tenant part (ten) grants the tenant
// with this id and name of an SCP: "*" every tenant; "admin", in any
// letter case, the admin project only (no tenant, id ""), never a tenant
// whose name is admin; anything else the tenant with exactly that id, or
// with exactly that name, letter case included, when no other tenant of
// that SCP has the name too (shared). A project is never reached through
// a name that is like its own but not the same.
func scopeTenant(ten, id, name string, shared bool) bool {
	switch {
	case ten == "*":
		return true
	case strings.EqualFold(ten, "admin"):
		return id == ""
	case id == "":
		return false
	}
	return ten == id || (ten == name && !shared)
}

// tenantShared: more than one tenant of SCP conn, as last read, has this
// exact name. Neither lock needed (the SCP cache has its own).
func (m *Manager) tenantShared(conn, name string) bool {
	inv := m.scpc.inventory(conn)
	if inv == nil || name == "" {
		return false
	}
	n := 0
	for _, t := range inv.Tenants {
		if t.Name == name {
			n++
		}
	}
	return n > 1
}

// tenantScopeHint says why an account's scope entries that look like they
// name this tenant do not: an entry in another letter case, or a name
// that more than one tenant has. "" when there is none. Said only to an
// account about its own scope.
func (m *Manager) tenantScopeHint(a *Account, conn, name string) string {
	if a == nil || name == "" {
		return ""
	}
	for _, s := range a.Scope.Tenants {
		c, ten, ok := strings.Cut(s, "/")
		if !ok || (c != "*" && !strings.EqualFold(c, conn)) || strings.EqualFold(ten, "admin") {
			continue
		}
		switch {
		case ten == name && m.tenantShared(conn, name):
			return fmt.Sprintf(" (the entry %q of your account's scope names more than one SCP tenant: an admin writes the tenant's id into the scope instead)", s)
		case ten != name && strings.EqualFold(ten, name):
			return fmt.Sprintf(" (the entry %q of your account's scope is not this tenant's exact name, %q: tenant names in a scope are matched with their letter case. An admin writes the exact name or the tenant's id into the scope)", s, name)
		}
	}
	return ""
}

// scopeTenantsCheck refuses a scope entry for an SCP tenant, new against
// the account's earlier entries, that the last-read list of that SCP's
// tenants shows to be unclear: a name only another letter case matches, or
// a name more than one tenant has. A name SCP has no tenant of in any case
// is kept (the tenant may be made later), and so are entries the account
// had already: they are judged where they are used. m.mu held.
func (m *Manager) scopeTenantsCheck(had, entries []string) error {
	old := map[string]bool{}
	for _, s := range had {
		old[s] = true
	}
	for _, s := range entries {
		conn, ten, ok := strings.Cut(s, "/")
		if old[s] || !ok || ten == "*" || strings.EqualFold(ten, "admin") {
			continue
		}
		for _, cn := range sortedConnNames(m.Conns) {
			if c := m.Conns[cn]; c.Kind != "scp" || (conn != "*" && !strings.EqualFold(conn, cn)) {
				continue
			}
			inv := m.scpc.inventory(cn)
			if inv == nil {
				continue
			}
			if _, err := findTenant(inv, ten); err != nil {
				if le, ok := err.(*tenantLookupError); ok && le.none {
					continue
				}
				return fmt.Errorf("scope entry %q: SCP %s %v", s, cn, err)
			}
		}
	}
	return nil
}

func sortedConnNames(conns map[string]*Connection) []string {
	var out []string
	for n := range conns {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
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
	// shared: more than one tenant of that SCP has the name (tenantShared).
	shared func(conn, name string) bool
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
		if !tenantKeyIn(a, k.scpTenant, k.shared) {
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
	k := jobKeys(j)
	k.shared = m.tenantShared
	return inScope(a, k, func(c string) bool { cc := m.Conns[c]; return cc != nil && a != nil && cc.Account == a.Name })
}

// seesRow: the scope rule for a row of /api/machines (built with the job's
// scope keys). m.mu not needed.
func seesRow(a *Account, r *machineRow, owned map[string]bool, shared func(conn, name string) bool) bool {
	return inScope(a, scopeKeys{owner: r.owner, conn: r.Connection, dest: r.Destination, scpTenant: r.scpTenant, wave: r.Wave, shared: shared},
		func(c string) bool { return owned[c] })
}

// tenantKeyIn: "<scp>/<tenant id>/<tenant name>" against the scope
// (scopeTenant). shared may be nil: no name is then taken as shared.
func tenantKeyIn(a *Account, key string, shared func(conn, name string) bool) bool {
	p := strings.SplitN(key, "/", 3)
	if len(p) != 3 {
		return false
	}
	isShared := false
	if shared != nil && p[1] != "" {
		isShared = shared(p[0], p[2])
	}
	for _, s := range a.Scope.Tenants {
		conn, ten, ok := strings.Cut(s, "/")
		if !ok || (conn != "*" && !strings.EqualFold(conn, p[0])) {
			continue
		}
		if scopeTenant(ten, p[1], p[2], isShared) {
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
		if seesRow(a, r, owned, m.tenantShared) {
			out.rows = append(out.rows, r)
		}
	}
	return out
}

// mayUse: an account may create this job (its source, where it goes, its
// wave). A refusal is a scopeErr: the API answers it 403. m.mu held.
//
// The account must still be the active one of its name: work started in
// the background (a batch, an operation) keeps the account it was started
// with, and makes nothing more once that account is disabled or removed.
func (m *Manager) mayUse(a *Account, j *Job, src *Node) error {
	if a != nil && (m.Accounts[a.Name] != a || a.Disabled) {
		return scopeErr{fmt.Errorf("your account %s is no longer active", a.Name)}
	}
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
			return fmt.Errorf("your account %s may not migrate into SCP tenant %s%s", a.Name, orText(j.Target.TenantName, "admin"),
				m.tenantScopeHint(a, j.Target.SCP, j.Target.TenantName))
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
		m.authMu.Lock()
		setup := m.setupSess[sessionOf(r)]
		m.authMu.Unlock()
		if setup {
			m.mu.Lock()
			setup = m.factorMissing(nil)
			m.mu.Unlock()
		}
		return &reqInfo{actor: "admin", setup: setup}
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
	return &reqInfo{actor: a.Name, account: a, setup: s.setup && m.factorMissing(a)}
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
	if strings.HasSuffix(p, "/") || strings.Contains(p, "//") {
		// The handlers drop a slash at the end and read empty parts away,
		// so such a path can name something other than what this policy
		// decides on (a wave itself instead of one of its actions). One
		// spelling only for named accounts: the path without them.
		return fmt.Errorf("your account %s (%s) may not %s %s: write the path without a slash at its end and without empty parts", a.Name, a.Role, r.Method, p)
	}
	switch {
	case get && (p == "/api/machines" || p == "/api/summary" || p == "/api/me" || p == "/api/waves" || p == "/api/connections" || p == "/api/capabilities" || p == "/api/plans"):
		return nil // /api/plans: the lists the account imported (plan.go)
	case get && (p == "/api/migration-report" || p == "/api/migration-report/open"):
		return nil // of the machines in its scope (reportPick)
	case get && p == "/api/state" && r.URL.Query().Get("jobs") == "0":
		return nil // the shell its console starts from, held to its scope (scopedshell.go)
	case get && (p == "/api/app-groups" || strings.HasPrefix(p, "/api/app-groups/")):
		return nil // the handler shows the groups whose machines are all in the account's scope
	case p == "/api/logout", p == "/api/me/password", p == "/api/me/second-factor", get && p == "/api/events":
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
		if ok && (len(parts) == 1 || parts[1] == "vms" || parts[1] == "tree" || parts[1] == "check") {
			// The connection itself (its card), its last check, and its VMs.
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
	case get && (p == "/api/nodes" || strings.HasPrefix(p, "/api/nodes/") && strings.Count(p, "/") == 3):
		return nil // the machines of its scope to set up; the handlers check each (seesNode)
	case p == "/api/jobs" || p == "/api/jobs/batch" || p == "/api/machines/act" || p == "/api/mappings/resolve" || p == "/api/mappings/networks" || p == "/api/migration-report/marks" ||
		p == "/api/times/ask":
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
		if !listHas(a.Scope.Waves, wp[0]) {
			return errNotFound
		}
		if r.Method != http.MethodPost || !listHas(waveActions, wp[1]) {
			// Only the wave's actions. A new name, the settings and the
			// removal are changes of the wave itself: an admin decides those.
			return no
		}
		return nil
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
	// SecondFactor: it signs in with a code from an app as well.
	SecondFactor bool `json:"second_factor,omitempty"`
}

func viewOf(a *Account) accountView {
	return accountView{Name: a.Name, Role: a.Role, Scope: a.Scope, Disabled: a.Disabled, Created: a.Created, CreatedBy: a.CreatedBy, SecondFactor: a.Second != nil}
}

// accountLogin: POST /api/login with a name.
func (m *Manager) accountLogin(w http.ResponseWriter, r *http.Request, name, pw, code string) {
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
		if d := m.guard.failAs(failLogin, ip, name); d > 0 {
			m.mu.Lock()
			m.noteAcctFail(name, now)
			m.mu.Unlock()
			m.auditSignInFailed(r, name, "wrong name or password; this address is slowed down", trace.F{"remote": r.RemoteAddr})
			tooMany(w, d)
			return
		}
	}
	if !ok {
		m.mu.Lock()
		m.noteAcctFail(name, now)
		m.mu.Unlock()
		m.auditSignInFailed(r, name, "wrong name or password", trace.F{"remote": r.RemoteAddr})
		fail(w, http.StatusUnauthorized, errors.New("wrong name or password"))
		return
	}
	if !m.passSecond(w, a, code, http.StatusUnauthorized, func(why string) { m.auditSignInFailed(r, name, why, trace.F{"remote": r.RemoteAddr}) }) {
		return
	}
	m.mu.Lock()
	delete(m.acctFails, name)
	m.guard.okAs(failLogin, ip, name)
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
	setup := m.factorMissing(a)
	m.acctSess[tokenKey(tok)] = &acctSession{name: name, expires: exp, last: now, setup: setup}
	v := viewOf(a)
	m.mu.Unlock()
	m.audit(withReq(r, &reqInfo{actor: name, account: a}), "account.login", name, nil)
	http.SetCookie(w, &http.Cookie{Name: acctCookie, Value: tok, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL.Seconds())})
	out := map[string]interface{}{"token": tok, "expires": exp.UTC(), "account": v}
	if setup {
		out["second_factor_setup"] = true
	}
	writeJSON(w, 200, out)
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

// dummyHash is the hash of no password, for dummyVerify. It is not made with hashPassword: that
// takes a quarter of a second on purpose, and each start of this program would wait for it,
// a dozen of them while a machine is off for its cutover.
var dummyHash = &PasswordHash{Alg: pbkdf2Alg, Iter: pbkdf2Iter, Salt: base64.StdEncoding.EncodeToString(make([]byte, 16)),
	Hash: base64.StdEncoding.EncodeToString(make([]byte, 32))}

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
		d := m.guard.failAs(failLogin, ip, a.Name)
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
	m.mu.Lock()
	a.Hash = nh
	m.save()
	m.mu.Unlock()
	n := m.endOtherSessions(r, a)
	m.guard.okAs(failLogin, ip, a.Name)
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
	a := acctOf(r)
	m.mu.Lock()
	exist, on, second := len(m.Accounts) > 0, m.worksOn(r.RemoteAddr), m.factorViewOf(a, ri != nil && ri.setup)
	if on != nil && !m.seesJob(a, m.Jobs[on.Job]) {
		on = nil
	}
	m.mu.Unlock()
	out := map[string]interface{}{"actor": "admin", "role": RoleAdmin, "break_glass": true, "accounts": exist, "abilities": abilitiesOf(nil)}
	if ri != nil && ri.account != nil {
		out = map[string]interface{}{"actor": ri.actor, "role": ri.account.Role, "scope": ri.account.Scope, "break_glass": false,
			"accounts": exist, "abilities": abilitiesOf(ri.account)}
	}
	out["second_factor"] = second
	if on != nil {
		out["works_on"] = on
	}
	writeJSON(w, 200, out)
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
		// SecondFactor: only false, which turns it off: for a person who has lost
		// the phone and the recovery codes.
		SecondFactor *bool `json:"second_factor"`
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
		if err := m.scopeTenantsCheck(nil, a.Scope.Tenants); err != nil {
			m.mu.Unlock()
			fail(w, 400, err)
			return
		}
		if m.Accounts == nil {
			m.Accounts = map[string]*Account{}
		}
		// What still names this account was left by an earlier account of
		// the same name (removed, possibly under an older release): the new
		// one does not take it over.
		m.releaseAccount(a.Name)
		m.Accounts[a.Name] = a
		m.save()
		m.mu.Unlock()
		m.releaseAccountWork(a.Name, true)
		m.audit(r, "account.create", a.Name, trace.F{"role": a.Role, "scope": a.Scope})
		writeJSON(w, 200, viewOf(a))
	case name != "" && r.Method == http.MethodPut:
		if in.SecondFactor != nil && *in.SecondFactor {
			fail(w, 400, errors.New("second_factor: only false. Each person sets up their own, after signing in"))
			return
		}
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
		if in.Scope != nil {
			if err := m.scopeTenantsCheck(a.Scope.Tenants, in.Scope.Tenants); err != nil {
				m.mu.Unlock()
				fail(w, 400, err)
				return
			}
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
		off := in.SecondFactor != nil && a.Second != nil
		if off {
			a.Second = nil
		}
		if a.Disabled || h != nil || off {
			m.endAccountSessions(a.Name)
		}
		// A disabled or read-only account adds no machines: its install
		// codes and its running batches end (enabled again, it is shown a
		// new install code).
		stop := a.Disabled || a.Role == RoleReadOnly
		if stop {
			m.endAccountCodes(a.Name)
		}
		m.save()
		v := viewOf(a)
		m.mu.Unlock()
		if stop {
			m.releaseAccountWork(name, false)
		}
		f := trace.F{"role": v.Role, "scope": v.Scope, "disabled": v.Disabled, "password": h != nil}
		if off {
			f["second_factor_off"] = true
		}
		m.audit(r, "account.change", name, f)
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
		m.releaseAccount(name)
		m.save()
		m.mu.Unlock()
		m.releaseAccountWork(name, true)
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

// removedOwner is what records made by a removed account name as their
// owner: the name with " (removed)" after it. An account name has no
// spaces, so no account, not even a new one of the same name, owns them;
// an admin still sees them, and who made them.
func removedOwner(name string) string { return name + " (removed)" }

// endAccountCodes makes the install and source-image codes an account
// made unusable, and forgets the ones shown to it. m.mu held.
func (m *Manager) endAccountCodes(name string) {
	for _, c := range m.Codes {
		if c.Account == name && !c.Revoked {
			c.Revoked = true
			m.tr.Event(trace.Info, "wan.code", "join code "+c.ID+" revoked: the account "+name+" that made it may no longer add machines", trace.F{"code_id": c.ID, "for": c.For, "account": name})
		}
	}
	for k := range m.installCodes {
		if strings.HasPrefix(k, name+"|") {
			delete(m.installCodes, k)
		}
	}
}

// releaseAccount: the connections, machines, jobs and application groups
// an account name owns are marked as made by a removed account, and its
// codes end. Called when the account is removed, and before a new account
// takes the name (for what an older release left). m.mu held.
func (m *Manager) releaseAccount(name string) {
	gone := removedOwner(name)
	m.endAccountCodes(name)
	for _, c := range m.Conns {
		if c.Account == name {
			c.Account = gone
		}
	}
	for _, n := range m.Nodes {
		if n.Account == name {
			n.Account = gone
		}
	}
	for _, j := range m.Jobs {
		if j.Account == name {
			j.Account = gone
		}
	}
	for _, g := range m.AppGroups {
		if g.Account == name {
			g.Account = gone
		}
	}
}

// releaseAccountWork ends an account's running batches; gone (the account
// was removed, or a new one takes the name): its batches, imported lists
// and operations are marked as made by a removed account as well. m.mu not
// held (the batches, lists and operations have locks of their own).
func (m *Manager) releaseAccountWork(name string, gone bool) {
	owner := removedOwner(name)
	m.bt.mu.Lock()
	for _, b := range m.bt.byID {
		if b.Account != name {
			continue
		}
		if b.State == "running" && b.cancel != nil {
			select {
			case <-b.cancel:
			default:
				close(b.cancel)
			}
		}
		if gone {
			b.Account = owner
		}
	}
	m.bt.mu.Unlock()
	if !gone {
		return
	}
	m.ops.mu.Lock()
	for _, o := range m.ops.byID {
		if o.Account == name {
			o.Account = owner
		}
	}
	m.ops.mu.Unlock()
	m.plans.mu.Lock()
	m.planLoad()
	changed := false
	for _, p := range m.plans.lists {
		if p.Account == name {
			p.Account, changed = owner, true
		}
	}
	if changed {
		if err := m.planSaveIndex(); err != nil {
			m.tr.Event(trace.Warn, "api", "the lists of machines could not be saved after account "+name+" was removed: "+err.Error(), nil)
		}
	}
	m.plans.mu.Unlock()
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

// batchFilter: which batches an account sees: those it started, and those
// inside its scope by the scope rule (inScope) as a machine of the batch
// would be: its connection, its destination or SCP tenant, its wave. A
// batch whose machines' place is decided per VM (mapping rules, a list)
// says nothing for the whole batch: only its starter and admins see it.
// Built before bt.mu is taken (m.mu is not held with it).
func (m *Manager) batchFilter(a *Account) func(*Batch) bool {
	if a == nil || a.Role == RoleAdmin {
		return func(*Batch) bool { return true }
	}
	m.mu.Lock()
	owned := map[string]bool{}
	for n, c := range m.Conns {
		owned[n] = c.Account == a.Name
	}
	m.mu.Unlock()
	return func(b *Batch) bool {
		if b.Account == a.Name {
			return true
		}
		k := scopeKeys{owner: b.Account, conn: b.Connection, dest: b.setup.Destination, wave: b.Wave, shared: m.tenantShared}
		if t := b.setup.Target; t != nil && t.Pool != "" {
			k.scpTenant = t.SCP + "/" + t.Tenant + "/" + t.TenantName
		} else if t != nil && t.Destination != "" {
			k.dest = t.Destination
		}
		if k.conn == "" || k.dest == "" && k.scpTenant == "" {
			return false
		}
		return inScope(a, k, func(c string) bool { return owned[c] })
	}
}

func accountName(a *Account) string {
	if a == nil {
		return ""
	}
	return a.Name
}
