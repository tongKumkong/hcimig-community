package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// Connection is a login to a platform, entered in the console. The password
// lives only in the memory of the running manager: it is never written to
// disk and never returned by the API. After a manager restart the console
// asks for it again.
type Connection struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"` // vsphere | hci | hyperv | nutanix
	URL        string `json:"url"`
	User       string `json:"user"`
	Thumbprint string `json:"thumbprint,omitempty"`
	// Cert: the certificate pinned (certpin.go); CertChanged: another one
	// the server showed since, refused until an admin accepts it.
	Cert        *CertPin  `json:"certificate,omitempty"`
	CertChanged *CertSeen `json:"certificate_changed,omitempty"`
	// Refused: the platform refused the sign-in held here (signin.go).
	Refused *SignInRefused `json:"sign_in_refused,omitempty"`
	About   string         `json:"about,omitempty"`
	// Auth (scp): "keys" (User is the access key, the password the secret
	// key) or "password".
	Auth string `json:"auth,omitempty"`
	// PoolLinks (scp): resource pool id -> the HCI connection it is linked
	// to by hand (scpconn.go; without one, by the cluster's address).
	PoolLinks map[string]string `json:"pool_links,omitempty"`
	// AutoRoute (scp): "new" for a connection added since pools are made
	// ready through SCP by themselves (scpauto.go), until its first read
	// of the pools; "on" after it. Empty for one added before, or by an
	// account that is not an admin: nothing is made by itself there.
	AutoRoute string `json:"auto_route,omitempty"`
	// RouteRemoved (scp): the pools whose SCP destination a person
	// removed: none is made by itself there again.
	RouteRemoved []string `json:"route_removed,omitempty"`
	// ServerName (scp): the name the server answers under when URL gives
	// its address (TLS server name and Host header; sites without DNS).
	ServerName string `json:"server_name,omitempty"`
	// Account: the named account that added it ("" = admin).
	Account string `json:"account,omitempty"`
	// Collector at the VMware site, if one was deployed (vsphere); for a
	// Hyper-V host, the host agent itself (its node and the VMs it reads).
	Collector *Collector `json:"collector,omitempty"`
	// Check is the last compatibility check (check.go); never a secret.
	Check *compat.Report `json:"check,omitempty"`
	// Licences (vsphere): those of its hosts that end (licences.go). licenceAsk: when
	// hcimig last asked for them by itself.
	Licences   *Licences `json:"licences,omitempty"`
	licenceAsk time.Time
	// Local: the VMs of this connection that the manager reads itself (no
	// collector): kept so that reading starts again after a restart of the
	// manager, without anybody adding them a second time.
	Local []CollectorVM `json:"local_vms,omitempty"`
	// Kept (nutanix): VMs that are no longer read, for which the cluster still
	// holds something of hcimig's (keptthere.go).
	Kept []*KeptThere `json:"kept_there,omitempty"`
	// EncryptedOnly (nutanix, scp): the disks of its VMs are read over encrypted
	// connections or not at all (readway.go).
	EncryptedOnly bool `json:"encrypted_only,omitempty"`
	// MemMost (Hyper-V): the most memory, in MB, that each VM of the host
	// with dynamic memory was ever seen with, by its id (hypervmem.go).
	MemMost map[string]int64 `json:"mem_most,omitempty"`
	// Times: how fast the copies of its machines go, and when (timesfor.go).
	Times    *Times `json:"times,omitempty"`
	checking bool
	// hostCheckWhen: the time (the host's clock) of the last check report
	// taken from this connection's Hyper-V host (nodeChecks).
	hostCheckWhen time.Time
	password      string
	// signedAt: when a person signed in to it again (signin.go).
	signedAt time.Time
	// worked: when the platform last took the manager's own sign-in.
	worked time.Time
	// fresh: a sign-in a person is entering now (not yet kept): always
	// tried, whatever was noted for the one held before (signin.go).
	fresh bool
	// recheckAt, rechecks: a check that ended "blocked" only because the
	// server did not answer is repeated by itself (check.go).
	recheckAt *time.Time
	rechecks  int
}

// shownUser: an SCP access key is half of a credential: only its first 4
// characters are ever shown.
func (c *Connection) shownUser() string {
	if c.Kind == "scp" && c.Auth != "password" {
		if len(c.User) > 4 {
			return c.User[:4] + "…"
		}
		return "…"
	}
	return c.User
}

type child struct {
	cmd     *exec.Cmd
	conn    string
	vm      string
	name    string
	started time.Time
	done    bool
	err     string
	renew   bool // told to end for the connection's new sign-in: started again (renewReaders)
	// A reader that ended by itself is started again (localreaders.go).
	password string      // the sign-in it was started with
	tries    int         // starts again in a row
	lastErr  string      // why the one before it ended
	quit     bool        // the manager ends: not started again
	full     bool        // not started: no memory for it (readerWaits)
	gone     bool        // its platform says that it does not have the VM
	later    *time.Timer // its next start
}

type connState struct {
	mu       sync.Mutex
	children map[string]*child // key: connection + "/" + vm ref
	fullSaid time.Time         // when it was last said that there is no memory for more
}

var conns connState

// noPasswordText: the manager has no password for a connection (it was
// restarted while sign-ins are not kept, or the kept one did not open).
const noPasswordText = "sign in to this connection again: this manager does not have its password any more"

func (m *Manager) connView() []map[string]interface{} {
	out := []map[string]interface{}{}
	for _, c := range m.Conns {
		out = append(out, m.connViewOf(c))
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) < out[j]["name"].(string) })
	return out
}

// connViewOf: one connection as GET /api/connections lists it (with its
// check lines and the VMs it reads, with their errors). m.mu held.
func (m *Manager) connViewOf(c *Connection) map[string]interface{} {
	{
		vms := []map[string]interface{}{} // [] when none, not null
		conns.mu.Lock()
		for _, ch := range conns.children {
			if ch.conn == c.Name {
				vms = append(vms, map[string]interface{}{"vm": ch.vm, "name": ch.name, "running": !ch.done, "error": ch.err})
			}
		}
		conns.mu.Unlock()
		col, remote := m.collectorView(c)
		vms = append(vms, remote...)
		if c.Kind == "hci" {
			vms = append(vms, m.hciSourceRows(c)...) // VMs started from the boot image to be read
		}
		cv := map[string]interface{}{"name": c.Name, "kind": c.Kind, "url": c.URL, "user": c.shownUser(), "about": c.About,
			"unlocked": c.password != "" || c.Kind == "hyperv", "sources": vms, "check": c.Check, "checking": c.checking}
		if c.Times != nil {
			cv["times"] = c.Times
		}
		if col != nil {
			cv["collector"] = col
		}
		if c.Kind == "hyperv" {
			m.hypervView(c, cv)
		}
		certView(c, cv)
		if mayBeClear(c.Kind) {
			cv["encrypted_only"] = c.EncryptedOnly
		}
		return cv
	}
}

func (m *Manager) vsphere(c *Connection) (*vmware.Client, error) {
	if c.password == "" {
		return nil, errors.New(noPasswordText)
	}
	if err := m.signInHeld(c); err != nil {
		return nil, err
	}
	pw := c.password
	cl, err := vmware.Connect(vmware.Config{URL: c.URL, User: c.User, Password: pw, Thumbprint: c.Thumbprint, Logf: m.logf, Trace: m.tr})
	m.signInResult(c.Name, pw, err)
	return cl, err
}

// hConnections: POST adds or unlocks a connection after proving the login works.
func (m *Manager) hConnections(w http.ResponseWriter, r *http.Request) {
	a := acctOf(r)
	if r.Method == http.MethodGet {
		m.mu.Lock()
		out := []map[string]interface{}{}
		for _, c := range m.connView() {
			if n, _ := c["name"].(string); a == nil || a.Role == RoleAdmin || m.connIn(a, n) {
				out = append(out, c)
			}
		}
		m.mu.Unlock()
		writeJSON(w, 200, map[string]interface{}{"connections": out})
		return
	}
	if r.Method != http.MethodPost {
		wrongMethod(w, "GET or POST")
		return
	}
	var in struct {
		Name, Kind, URL, User, Password, Thumbprint string
		AccessKey                                   string `json:"access_key"`
		SecretKey                                   string `json:"secret_key"`
		ServerName                                  string `json:"server_name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
		fail(w, 400, err)
		return
	}
	if a != nil && a.Role != RoleAdmin && in.Kind == "scp" {
		fail(w, 403, fmt.Errorf("your account %s may add sources, not destinations", a.Name))
		return
	}
	in.URL = strings.TrimSpace(in.URL)
	if in.URL != "" && !strings.Contains(in.URL, "://") {
		in.URL = "https://" + in.URL
	}
	if in.Name == "" {
		in.Name = strings.TrimPrefix(strings.TrimPrefix(in.URL, "https://"), "http://")
	}
	if in.Kind == "" {
		in.Kind = "vsphere"
	}
	{
		// For the audit record, also when the call is refused below: a new
		// connection, or a sign-in again under its name. Never the
		// password or a key.
		m.mu.Lock()
		action := "connection.add"
		if m.Conns[in.Name] != nil {
			action = "connection.signin"
		}
		m.mu.Unlock()
		m.auditAs(r, action, in.Name, trace.F{"kind": in.Kind, "address": in.URL})
	}
	auth := ""
	if in.Kind == "scp" {
		// SCP: access key and secret key (recommended), or user and password.
		auth = "password"
		if in.AccessKey != "" || in.SecretKey != "" {
			if in.AccessKey == "" || in.SecretKey == "" {
				fail(w, 400, errors.New("give both the access key and the secret key"))
				return
			}
			auth, in.User, in.Password = "keys", in.AccessKey, in.SecretKey
		}
		trace.Secret(in.User) // the access key too: never in a log
	}
	if in.URL == "" || in.User == "" || in.Password == "" {
		fail(w, 400, errors.New("address, user name and password are required"))
		return
	}
	trace.Secret(in.Password)
	c := &Connection{Name: in.Name, Kind: in.Kind, URL: in.URL, User: in.User, Thumbprint: in.Thumbprint, password: in.Password, Auth: auth, fresh: true}
	if sn := strings.TrimSpace(in.ServerName); sn != "" {
		if in.Kind != "scp" || strings.ContainsAny(sn, "/:@ ") {
			fail(w, 400, errors.New("server_name: a host name only (no scheme, port or path), for an SCP connection"))
			return
		}
		c.ServerName = sn
	}
	if a != nil && a.Role != RoleAdmin {
		c.Account = a.Name
	}
	m.mu.Lock()
	{
		// The audit record: a new connection, or a sign-in again under its
		// name. Never the password or a key; with access keys the "user"
		// is the access key, so it is left out too.
		f := trace.F{"kind": in.Kind, "address": in.URL}
		if auth != "keys" {
			f["user"] = in.User
		}
		action := "connection.add"
		if m.Conns[in.Name] != nil {
			action = "connection.signin"
		}
		m.auditAs(r, action, in.Name, f)
	}
	if old := m.Conns[in.Name]; old != nil && a != nil && a.Role != RoleAdmin && old.Account != a.Name {
		// Signing in again under a name keeps it: an account may not
		// replace a connection (and inherit its machines) it did not add.
		m.mu.Unlock()
		fail(w, 409, fmt.Errorf("there is already a connection called %q", in.Name))
		return
	}
	if m.Conns[in.Name] == nil && a != nil && a.Role != RoleAdmin && m.connNameUsed(in.Name) {
		// Nor a removed one: machines read through a removed connection
		// still name it, and would be in the scope of whoever adds that
		// name again.
		m.mu.Unlock()
		fail(w, 409, fmt.Errorf("the name %q is still used by machines of a removed connection: choose another name (an admin can add that connection again under it)", in.Name))
		return
	}
	var oldPin *Connection
	if old := m.Conns[in.Name]; old != nil && old.Kind == in.Kind {
		if old.Kind == "scp" {
			c.PoolLinks = old.PoolLinks // unlocking again keeps the links
			c.AutoRoute, c.RouteRemoved = old.AutoRoute, old.RouteRemoved
			if c.ServerName == "" {
				c.ServerName = old.ServerName // and the name its certificate is checked against
			}
		}
		oc := *old
		oldPin = &oc // its pinned certificate (certpin.go)
	}
	if m.Conns[in.Name] == nil && in.Kind == "scp" && (a == nil || a.Role == RoleAdmin) {
		c.AutoRoute = "new" // its pools may be made ready through SCP by themselves (scpauto.go)
	}
	m.mu.Unlock()
	switch k := connKinds[in.Kind]; {
	case in.Kind == "hyperv":
		fail(w, 400, errors.New("a Hyper-V host is added by running the command from Add a machine > Hyper-V VM on it; it needs no password"))
		return
	case k != nil:
		if err := m.pinOnAdd(c, oldPin); err != nil {
			// Said in the log too: a refused TLS handshake left no trace
			// in a field report (2026-12-04).
			m.tr.Event(trace.Warn, "connection", fmt.Sprintf("could not reach %s %s to read its certificate", c.Kind, c.URL), trace.F{"error": err.Error()})
			if txt, ok := reachText(err, c.URL); ok {
				err = errors.New(txt)
			}
			fail(w, 400, fmt.Errorf("could not sign in to %s: %v", in.URL, err))
			return
		}
		about, err := k.signIn(m, c)
		if err != nil {
			if retry, cerr := m.certCheck(c); cerr != nil {
				m.mu.Lock()
				if cur := m.Conns[c.Name]; cur != nil && cur.Thumbprint == c.Thumbprint {
					cur.CertChanged = c.CertChanged // shown on its card
					m.save()
				}
				m.mu.Unlock()
				fail(w, 400, cerr)
				return
			} else if retry {
				about, err = k.signIn(m, c)
			}
		}
		if err != nil {
			if errors.Is(err, errNotInBuild) {
				failKind(w, err)
				return
			}
			if txt, ok := reachText(err, c.URL); ok {
				m.tr.Event(trace.Warn, "connection", fmt.Sprintf("sign-in to %s %s failed: %s", c.Kind, c.URL, txt), nil)
				m.tr.Event(trace.Debug, "connection", "sign-in error as the system gave it", trace.F{"error": err.Error()})
				fail(w, 400, fmt.Errorf("could not sign in to %s: %s", in.URL, txt))
				return
			}
			m.tr.Event(trace.Warn, "connection", fmt.Sprintf("sign-in to %s %s as %s failed", c.Kind, c.URL, c.User), trace.F{"error": err.Error()})
			// An SCP's address typed into the HCI form (seen in the field):
			// its certificate says so; say it plainly and how to add it.
			if c.Kind == "hci" && c.Cert != nil && looksSCP(c.Cert.Subject) {
				m.tr.Event(trace.Info, "connection", fmt.Sprintf("%s shows an SCP certificate (%s): it is an SCP, not an HCI", c.URL, c.Cert.Subject), nil)
				writeJSON(w, 400, map[string]string{"code": "is_scp", "url": in.URL,
					"error": fmt.Sprintf("%s is a Sangfor SCP, not an HCI (its certificate says %s). Add it with \"Add an SCP\": SCP signs in with an access key and secret key made in SCP.", in.URL, c.Cert.Subject)})
				return
			}
			fail(w, 400, fmt.Errorf("could not sign in to %s: %v", in.URL, err))
			return
		}
		c.About = about
	default:
		fail(w, 400, fmt.Errorf("connection kind %q is not available", in.Kind))
		return
	}
	autoRoute := c.AutoRoute == "new"
	m.addConnection(c)
	m.logf("connection %q (%s) signed in as %s", c.Name, c.About, c.User)
	if autoRoute {
		go m.scpAutoRoutes(c.Name, true) // the console's first read of the pools waits for it
	}
	go m.ResumeLocal(c.Name) // VMs it read before a restart, if any
	// Everything hcimig will need from it is tried now, in the background;
	// the console shows the result when it arrives.
	m.mu.Lock()
	c.checking = true
	m.mu.Unlock()
	go func() {
		m.mu.Lock()
		c.checking = false
		m.mu.Unlock()
		if _, err := m.checkConnection(c.Name, false, checkOpts{}); err != nil {
			m.logf("check of %s: %v", c.Name, err)
		}
	}()
	writeJSON(w, 200, map[string]interface{}{"name": c.Name, "about": c.About, "checking": true, "certificate": c.Cert})
}

// hConnection: GET /api/connections/<name>/vms, POST .../attach?vm=<ref>, DELETE /api/connections/<name>,
// GET .../places, POST|DELETE|GET .../collector
func (m *Manager) hConnection(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/api/connections/"), "/", 2)
	m.mu.Lock()
	c := m.Conns[parts[0]]
	m.mu.Unlock()
	if c == nil {
		fail(w, 404, errors.New("no such connection"))
		return
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		// One connection, as the list has it: the connection card needs
		// no other call.
		a := acctOf(r)
		m.mu.Lock()
		if a != nil && a.Role != RoleAdmin && !m.connIn(a, c.Name) {
			m.mu.Unlock()
			fail(w, 404, errors.New("no such connection"))
			return
		}
		cv := m.connViewOf(c)
		b := lockedJSON(cv)
		m.mu.Unlock()
		writeJSON(w, 200, b)
		return
	case len(parts) == 1 && r.Method == http.MethodDelete:
		m.mu.Lock()
		if c.Collector != nil && c.Collector.VMRef != "" {
			m.mu.Unlock()
			fail(w, 400, fmt.Errorf("remove the collector %s of this connection first", c.Collector.Name))
			return
		}
		if err := m.hciSourceBlocksDelete(c); err != nil {
			m.mu.Unlock()
			fail(w, 400, err)
			return
		}
		if c.Kind == "scp" {
			// An SCP in use is not taken away under its machines: its
			// destinations first, and whatever still goes into its pools.
			var dests []string
			for _, d := range m.Dests {
				if d.Driver == "scp" && d.Params["connection"] == c.Name {
					dests = append(dests, d.Name)
				}
			}
			why := m.usesOf(func(_ string, t *Target) bool { return t != nil && t.Pool != "" && t.SCP == c.Name })
			if len(dests) > 0 {
				dd := "destination " + namesOf(dests) + " makes its VMs through this SCP: remove it first"
				if why != "" {
					why = dd + "; " + why
				} else {
					why = dd
				}
			}
			if why != "" {
				m.mu.Unlock()
				fail(w, 409, fmt.Errorf("SCP %s is still in use: %s. Then remove it", c.Name, why))
				return
			}
		}
		if c.Kind == "hyperv" {
			// The host agent stops its readers (each removes its
			// checkpoint), removes itself and is then forgotten; running
			// the command again adds the host back.
			manual, pending, err := m.removeHost(c)
			if err != nil {
				m.mu.Unlock()
				fail(w, 400, err)
				return
			}
			m.save()
			m.mu.Unlock()
			writeJSON(w, 200, map[string]interface{}{"ok": true, "removing": pending, "command": manual})
			return
		}
		m.keptGoodbye(c)
		delete(m.Conns, c.Name)
		m.forgetListing(c.Name)
		m.scpc.forget(c.Name)
		delete(m.hciNets, c.Name)
		m.save()
		m.vaultSave() // its kept sign-in goes with it
		m.mu.Unlock()
		writeJSON(w, 200, map[string]bool{"ok": true})
	case len(parts) == 2 && parts[1] == "options" && r.Method == http.MethodGet && c.Kind == "hci":
		if c.password == "" {
			fail(w, 400, errors.New(noPasswordText))
			return
		}
		cl, err := m.hsClient(c)
		if err != nil {
			fail(w, 400, err)
			return
		}
		o, err := cl.Options()
		if m.hsRefused(c, err); err != nil {
			fail(w, 400, err)
			return
		}
		m.hciNetsRead(c.Name, o.Carries)
		writeJSON(w, 200, o)
	case len(parts) == 2 && parts[1] == "certificate":
		m.hCertificate(w, r, c) // admin only (allowed)
	case len(parts) == 2 && parts[1] == "encrypted-only":
		m.hEncryptedOnly(w, r, c) // admin only (allowed)
	case len(parts) == 2 && (parts[1] == "scp" || strings.HasPrefix(parts[1], "scp/")):
		m.hSCP(w, r, c, parts[1])
	case len(parts) == 2 && parts[1] == "vms" && r.Method == http.MethodGet:
		if connKinds[c.Kind] == nil {
			fail(w, 400, fmt.Errorf("a %s connection has no VMs to pick", c.Kind))
			return
		}
		m.hConnVMs(w, r, c)
	case len(parts) == 2 && parts[1] == "tree" && r.Method == http.MethodGet:
		if connKinds[c.Kind] == nil {
			fail(w, 400, fmt.Errorf("a %s connection has no VMs to pick", c.Kind))
			return
		}
		m.hConnTree(w, r, c)
	case len(parts) == 2 && parts[1] == "places" && r.Method == http.MethodGet && collectorKind(c.Kind):
		cl, err := m.openSite(c)
		if err != nil {
			fail(w, 400, err)
			return
		}
		defer cl.close()
		ps, err := cl.places()
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, placesJSON(ps))
	case len(parts) == 2 && parts[1] == "check":
		m.hConnCheck(w, r, c)
	case len(parts) == 2 && (parts[1] == "collector" || parts[1] == "collector/update"):
		m.hCollector(w, r, c)
	case len(parts) == 2 && parts[1] == "attach" && r.Method == http.MethodPost:
		word := ""
		if r.URL.Query().Get("disk_may_move") == "yes" {
			word = whoOf(r)
		}
		err := m.cannotRead(c, r.URL.Query().Get("vm"))
		if err == nil {
			err = m.attachOnWord(c, r.URL.Query().Get("vm"), r.URL.Query().Get("name"), word)
		}
		var ask *diskMayMove
		if errors.As(err, &ask) {
			writeJSON(w, 409, map[string]interface{}{"error": err.Error(), "code": "disk_may_move", "vm": ask.vm, "both": ask.both})
			return
		}
		if err != nil {
			failKind(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	case len(parts) == 2 && parts[1] == "detach" && r.Method == http.MethodPost:
		if err := m.detachVM(c, r.URL.Query().Get("vm")); err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	case len(parts) == 1:
		wrongMethod(w, "GET or DELETE")
	case parts[1] == "options" && c.Kind != "hci", parts[1] == "places" && !collectorKind(c.Kind):
		fail(w, 400, fmt.Errorf("a %s connection has no %s", c.Kind, parts[1]))
	case parts[1] == "options" || parts[1] == "vms" || parts[1] == "tree" || parts[1] == "places":
		wrongMethod(w, "GET")
	case parts[1] == "attach" || parts[1] == "detach":
		wrongMethod(w, "POST")
	default:
		noSuchCall(w, r, "a connection has vms, tree, places, options, check, collector, certificate, scp, attach and detach")
	}
}

// cannotRead: the list says of this VM that it cannot be read, and why. An order for many
// looks at the same (batch.go); an order for one VM that did not was taken, and its reader
// failed again and again without a word (the lab, 2026-12-27: a VM of VMware that SCP only
// manages). What was changed since an older list is seen by a new one.
func (m *Manager) cannotRead(c *Connection, ref string) error {
	if c.Kind == "hci" || c.Kind == "hyperv" {
		return nil // hciSourceAdd and the host's agent say it themselves
	}
	var why error
	for _, age := range []time.Duration{listMaxAge, 10 * time.Second} {
		l, err := m.listConn(c, age)
		if err != nil {
			return nil // the reader says what is wrong
		}
		i, listed := l.byRef[ref]
		if !listed || l.Rows[i].Blocked == "" {
			return nil
		}
		why = errors.New(orText(l.Rows[i].Error, l.Rows[i].Blocked))
	}
	return why
}

// attachVM starts an agentless source for one VM: a child process of the
// manager that enrolls like any other source. The login is handed to it on
// its standard input, not on the command line or in the environment.
func (m *Manager) attachVM(c *Connection, ref, name string) error {
	return m.attachOnWord(c, ref, name, "")
}

// attachOnWord is attachVM with the name of the person who said that an HCI
// VM is started although its disks may be moved to IDE by it (hciSourceAdd).
func (m *Manager) attachOnWord(c *Connection, ref, name, word string) error {
	if ref == "" {
		return errors.New("which VM?")
	}
	k := connKinds[c.Kind]
	if k == nil {
		return fmt.Errorf("a %s connection has no VMs to add", c.Kind)
	}
	m.mu.Lock()
	unpinned, why := c.needsPin(), c.pinText()
	m.mu.Unlock()
	if unpinned {
		return errors.New(why)
	}
	// Refused when the connection's last check found that this cannot work.
	if err := m.gateSource(c, ref); err != nil {
		return err
	}
	if c.Kind == "hci" {
		return m.hciSourceAdd(c, ref, name, word) // started from the boot image (hcisource.go)
	}
	if c.Kind == "hyperv" {
		// Only the host agent on that host can read its VMs.
		id := strings.ToLower(ref)
		m.mu.Lock()
		l := m.followTo(c, map[string]bool{id: true})[id]
		m.mu.Unlock()
		if l.job != "" {
			return errors.New("this VM is added already: " + l.text)
		}
		handled, err := m.attachViaCollector(c, ref, name)
		if !handled && err == nil {
			err = errors.New(hostSilentText(c.Name))
		}
		return err
	}
	if c.password == "" {
		return errors.New(noPasswordText)
	}
	// A collector at the VMware site that reports in reads it there.
	if handled, err := m.attachViaCollector(c, ref, name); handled {
		if err == nil {
			m.forgetLocal(c, ref) // the collector's own list remembers it now
		}
		return err
	}
	args, stdin, err := k.agentArgs(m, c, ref, name)
	if err != nil {
		return err
	}
	key := c.Name + "/" + ref
	conns.mu.Lock()
	if conns.children == nil {
		conns.children = map[string]*child{}
	}
	if ch := conns.children[key]; ch != nil && !ch.done {
		conns.mu.Unlock()
		return errAlreadyAdded
	}
	conns.mu.Unlock()
	m.mu.Lock()
	ran := m.readerRan(c, ref)
	m.mu.Unlock()
	if err := readersFull(); err != nil && !ran {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, args...)
	cmd.Env = append(os.Environ(), "HCIMIG_ENROLL="+m.AgentKey, ReaderEnv+"=manager", // agents only (credentials.go)
		ManagerHereEnv+"="+fmt.Sprintf("https://127.0.0.1:%d#sha256=%s", m.cfg.HTTPPort, m.fp))
	cmd.Stdin = strings.NewReader(stdin)
	logw := &lineLog{prefix: "[" + name + "] ", logf: m.logf}
	m.tr.Event(trace.Info, "connection", fmt.Sprintf("starting an agentless source for VM %s on %s", ref, c.Name), trace.F{"vm": ref, "connection": c.Name})
	cmd.Stdout, cmd.Stderr = logw, logw
	if err := cmd.Start(); err != nil {
		return err
	}
	ch := &child{cmd: cmd, conn: c.Name, vm: ref, name: name, started: time.Now(), password: c.password}
	conns.mu.Lock()
	if old := conns.children[key]; old != nil {
		ch.tries, ch.lastErr = old.tries, old.err
	}
	conns.children[key] = ch
	conns.mu.Unlock()
	m.rememberLocal(c, ref, name)
	go func() { m.readerEnded(ch, cmd.Wait(), logw.last) }()
	return nil
}

// detachVM stops reading one VM of a connection: on its collector or
// Hyper-V host (which removes it from the list sent again after restarts),
// or the manager's own child process.
func (m *Manager) detachVM(c *Connection, ref string) error {
	if ref == "" {
		return errors.New("which VM?")
	}
	if c.Kind == "hci" {
		return m.hciSourceRemove(c, ref) // put back as it was (hcisource.go)
	}
	m.mu.Lock()
	found := m.endReader(c, ref)
	m.mu.Unlock()
	if !found {
		return errors.New("this VM is not being read")
	}
	m.tr.Done("collector.detach", fmt.Sprintf("stopped reading VM %s of %s", ref, c.Name), trace.F{"vm": ref, "connection": c.Name})
	return nil
}

// endReader ends the reader of one VM and takes it from the lists of those
// started again after a restart; false when it was on none. m.mu held.
func (m *Manager) endReader(c *Connection, ref string) (found bool) {
	c = m.curConn(c)
	if col, n := m.collectorOf(c); col != nil {
		var keep []CollectorVM
		for _, v := range col.VMs {
			if v.VM == ref {
				found = true
				continue
			}
			keep = append(keep, v)
		}
		col.VMs = keep
		if n != nil && n.online() {
			m.enqueue(n, Command{Cmd: "detach", Connection: c.Name, VM: ref})
		}
		m.save()
	}
	if m.forgetLocalLocked(c, ref) {
		found = true // listed for after a restart, even if its reader is not running now
	}
	if c.Kind == "nutanix" {
		m.nutanixRelease(c, ref)
	}
	conns.mu.Lock()
	if ch := conns.children[c.Name+"/"+ref]; ch != nil {
		found = true
		if !ch.done && ch.cmd.Process != nil {
			ch.cmd.Process.Signal(os.Interrupt)
		}
		delete(conns.children, c.Name+"/"+ref)
	}
	conns.mu.Unlock()
	return found
}

// rememberLocal notes that the manager itself reads this VM, for after a
// restart.
func (m *Manager) rememberLocal(c *Connection, ref, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c = m.curConn(c)
	for _, v := range c.Local {
		if v.VM == ref {
			return
		}
	}
	c.Local = append(c.Local, CollectorVM{VM: ref, Name: name})
	m.save()
}

// forgetLocal removes the note; true if there was one.
func (m *Manager) forgetLocal(c *Connection, ref string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.forgetLocalLocked(c, ref)
}

// forgetLocalLocked is forgetLocal with m.mu held.
func (m *Manager) forgetLocalLocked(c *Connection, ref string) bool {
	c = m.curConn(c)
	var keep []CollectorVM
	for _, v := range c.Local {
		if v.VM != ref {
			keep = append(keep, v)
		}
	}
	found := len(keep) != len(c.Local)
	if found {
		c.Local = keep
		m.save()
	}
	return found
}

// ResumeLocal starts reading again the VMs the manager read itself before
// it was restarted, for every connection whose sign-in it has (kept on the
// data disk, or just entered again). only: one connection ("" = all). Call
// it once the manager's listener is up: the readers report to it.
func (m *Manager) ResumeLocal(only string) {
	type todo struct {
		c      *Connection
		vm, nm string
	}
	var list []todo
	m.mu.Lock()
	for _, c := range m.Conns {
		if (only != "" && c.Name != only) || c.password == "" || c.Kind == "hyperv" || c.Refused != nil {
			continue // a refused sign-in is not given to new readers
		}
		for _, v := range c.Local {
			list = append(list, todo{c, v.VM, v.Name})
		}
	}
	m.mu.Unlock()
	for _, t := range list {
		conns.mu.Lock()
		ch := conns.children[t.c.Name+"/"+t.vm]
		running := ch != nil && !ch.done
		conns.mu.Unlock()
		if running {
			continue
		}
		err := m.attachVM(t.c, t.vm, t.nm)
		var full *noRoomError
		switch {
		case errors.As(err, &full):
			m.readerWaits(t.c, t.vm, t.nm, err)
		case err == nil:
			m.tr.Event(trace.Info, "connection", fmt.Sprintf("reading VM %s of %s again (it was being read before the manager restarted)", t.nm, t.c.Name),
				trace.F{"vm": t.vm, "connection": t.c.Name})
		case errors.Is(err, errAlreadyAdded):
		default:
			m.tr.Event(trace.Warn, "connection", fmt.Sprintf("VM %s of %s could not be read again after the restart: %v", t.nm, t.c.Name, err),
				trace.F{"vm": t.vm, "connection": t.c.Name, "error": err.Error()})
		}
	}
}

// lineLog forwards a child's output to the manager log, line by line.
type lineLog struct {
	prefix string
	logf   func(string, ...interface{})
	buf    []byte
	last   string
}

func (l *lineLog) Write(p []byte) (int, error) {
	l.buf = append(l.buf, p...)
	for {
		i := strings.IndexByte(string(l.buf), '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(l.buf[:i]), "\r")
		l.buf = l.buf[i+1:]
		if line != "" {
			l.last = line
			if l.logf != nil {
				l.logf("%s%s", l.prefix, line)
			}
		}
	}
	return len(p), nil
}

// addConnection stores a signed-in connection; its password is registered
// as a secret so it is masked in every log.
func (m *Manager) addConnection(c *Connection) {
	trace.Secret(c.password)
	m.mu.Lock()
	if old := m.Conns[c.Name]; old != nil && old.Kind == c.Kind {
		if c.Collector == nil {
			c.Collector = old.Collector // signing in again keeps the collector
		}
		if c.Check == nil {
			c.Check = old.Check // until the new check is done
		}
		if c.Local == nil {
			c.Local = old.Local // and the VMs the manager reads itself
		}
		c.Kept = old.Kept // and what is still to be taken off the cluster
		c.EncryptedOnly = old.EncryptedOnly
		c.Times = old.Times
	}
	c.fresh = false
	old := m.Conns[c.Name]
	m.Conns[c.Name] = c
	// Refused before and signed in to again: also with the same password
	// (an account that was locked and is unlocked now). The collector still
	// holds that sign-in back and would call it refused again.
	if old != nil && old.Kind == c.Kind && (old.password != c.password || old.User != c.User || old.Refused != nil) {
		// Signed in again with another password: a collector's readers
		// still hold the old one and would go on with it (after a
		// rotation, every one of them refused). They are sent the new one;
		// a reader that is up takes it for its next start, one that waits
		// because the old sign-in was refused starts with it at once.
		c.signedAt = time.Now()
		m.resendAttach(c, "the new sign-in", true)
		m.renewReaders(c, false)
	}
	m.save()
	m.vaultSave()
	m.mu.Unlock()
}

// connNameUsed: a source machine or a job still names a connection of
// this name. m.mu held.
func (m *Manager) connNameUsed(name string) bool {
	for _, n := range m.Nodes {
		if n.Conn == name || (n.Origin != nil && n.Origin.Connection == name) {
			return true
		}
	}
	for _, j := range m.Jobs {
		if j.Origin != nil && j.Origin.Connection == name {
			return true
		}
	}
	return false
}

// resendAttach sends the connection's readers at its collector their
// order again, with the sign-in and the pin the connection has now: a
// reader that is up takes it for its next start, one that waits starts
// with it at once. what names the change for the log. m.mu held.
// signedIn: a person signed in again just now: the collector ends the hold it
// has on this connection's sign-in and tries at once.
func (m *Manager) resendAttach(c *Connection, what string, signedIn bool) {
	col, n := m.collectorOf(c)
	if col == nil || n == nil || col.State != "ready" || c.Kind == "hyperv" || c.password == "" || c.needsPin() {
		return
	}
	if col.sent == nil {
		col.sent = map[string]time.Time{}
	}
	for i, v := range col.VMs {
		col.sent[v.VM] = time.Now()
		spec := m.attachSpec(c, v.VM, v.Name)
		if spec != nil {
			spec.SignedIn = signedIn && i == 0 // once: one reader tries it first
		}
		m.enqueue(n, Command{Cmd: "attach", Attach: spec})
	}
	if len(col.VMs) > 0 {
		m.tr.Event(trace.Info, "collector.attach", fmt.Sprintf("%s of %s is sent to collector %q for its %d reader(s)", what, c.Name, col.Name, len(col.VMs)),
			trace.F{"connection": c.Name, "collector": col.Name, "vms": len(col.VMs)})
	}
}

// looksSCP: a certificate subject as Sangfor SCP ships it
// ("CN=SCP,OU=SCP,O=SANGFOR,...", seen on 6.11.3).
func looksSCP(subject string) bool {
	for _, part := range strings.Split(subject, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && (kv[0] == "CN" || kv[0] == "OU") && strings.EqualFold(strings.TrimSpace(kv[1]), "SCP") {
			return true
		}
	}
	return false
}
