package manager

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

func a2Fast(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	t.Cleanup(func() { pbkdf2Iter = old })
}

// a2Operator creates an operator account through the API.
func a2Operator(t *testing.T, m *Manager, url, name, scope string) {
	t.Helper()
	if c, b := apiPost(t, m, url+"/api/accounts", `{"name":"`+name+`","role":"operator","password":"a long enough secret","scope":`+scope+`}`); c != 200 {
		t.Fatalf("create %s: %d %s", name, c, b)
	}
}

// a2InstallCode: the install code the account's GET /api/enroll shows.
func a2InstallCode(t *testing.T, m *Manager, url, name string) string {
	t.Helper()
	tok := login(t, url, name, "a long enough secret")
	if c, b := asTok(t, "GET", url+"/api/enroll", tok, ""); c != 200 {
		t.Fatalf("enroll %s: %d %s", name, c, b)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.installCodes[name+"|24h"].code
}

// The record names who made an install code, and has the code of a Hyper-V host's command
// too: "node" stood there as the one who made it, and nothing about the other.
func TestInstallCodesAreRecordedWithTheirMaker(t *testing.T) {
	a2Fast(t)
	m, srv := testManager(t)
	a2Operator(t, m, srv.URL, "op1", "{}")
	a2InstallCode(t, m, srv.URL, "op1")
	if code, _ := api(t, m, srv, "GET", "/api/enroll?valid=7d&hyperv_hosts=3", nil); code != 200 {
		t.Fatalf("enroll: %d", code)
	}
	_, b := apiDo(t, m, "GET", srv.URL+"/api/audit?action=code.created", "")
	var a struct{ Entries []AuditEntry }
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, e := range a.Entries {
		got[fmt.Sprint(e.Actor, " ", e.F["for"], " ", e.F["hosts"])]++
	}
	if want := map[string]int{"op1 agent <nil>": 1, "op1 hyperv 1": 1, "admin agent <nil>": 1, "admin hyperv 3": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("the record: %v, want %v", got, want)
	}
}

// A new account that takes the name of a removed one starts with exactly
// the scope the admin gives it: the old account's connections, agents,
// jobs, groups, lists, operations, batches and install code stay with the
// removed account, and an admin still sees all of them.
func TestReusedAccountNameInheritsNothing(t *testing.T) {
	a2Fast(t)
	m, srv := testManager(t)
	url := srv.URL
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Conns["vc-x"] = &Connection{Name: "vc-x", Kind: "vsphere", URL: "https://192.0.2.70/vc-x", User: "u", password: "p", Account: "op1"}
	m.mu.Unlock()
	scope := `{"destinations":["hci-a"]}`
	a2Operator(t, m, url, "op1", scope)
	code1 := a2InstallCode(t, m, url, "op1")
	n, err := regAgent(m, code1, "src-op1", "192.0.2.50", false)
	if err != nil || n.Account != "op1" {
		t.Fatalf("enrol with op1's code: %v", err)
	}
	tmp := mapNode(&Manager{Nodes: map[string]*Node{}}, "x", n.Name, &Origin{Site: "local"})
	m.mu.Lock()
	n.Machine = tmp.Machine
	p1 := m.Accounts["op1"]
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: "hci-a", acct: p1, Account: "op1"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if m.AppGroups == nil {
		m.AppGroups = map[string]*AppGroup{}
	}
	m.AppGroups["shop"] = &AppGroup{Name: "shop", Account: "op1", Created: time.Now().UTC()}
	m.mu.Unlock()
	m.plans.mu.Lock()
	m.planLoad()
	m.plans.lists["plan0001"] = &PlanList{ID: "plan0001", Name: "list.csv", Account: "op1", Created: time.Now().UTC(), Version: 1}
	m.plans.mu.Unlock()
	m.ops.mu.Lock()
	if m.ops.byID == nil {
		m.ops.byID = map[string]*ActOp{}
	}
	m.ops.byID["op0001"] = &ActOp{ID: "op0001", Action: "handover", Account: "op1", State: "done"}
	m.ops.mu.Unlock()
	m.bt.mu.Lock()
	if m.bt.byID == nil {
		m.bt.byID = map[string]*Batch{}
	}
	m.bt.byID["bt0001"] = &Batch{ID: "bt0001", Connection: "vc-x", Account: "op1", State: "done", cancel: make(chan struct{})}
	m.bt.mu.Unlock()

	if c, b := asTok(t, "DELETE", url+"/api/accounts/op1", m.Admin, ""); c != 200 {
		t.Fatalf("delete: %d %s", c, b)
	}
	a2Operator(t, m, url, "op1", scope)
	tok := login(t, url, "op1", "a long enough secret")
	if c, _ := asTok(t, "GET", url+"/api/enroll", tok, ""); c != 200 {
		t.Fatalf("enroll again: %d", c)
	}
	m.mu.Lock()
	a := m.Accounts["op1"]
	sameCode := m.installCodes["op1|24h"].code == code1
	useErr := m.mayUse(a, &Job{Destination: "hci-a"}, n)
	conn := m.connIn(a, "vc-x")
	nodeOwner, jobOwner, connOwner, groupSees := n.Account, m.Jobs[j.ID].Account, m.Conns["vc-x"].Account, m.groupSees(a, m.AppGroups["shop"], nil)
	m.mu.Unlock()
	if sameCode || useErr == nil || conn || groupSees {
		t.Errorf("the new op1 inherited: same install code %v, may use the old agent %v, connection %v, group %v", sameCode, useErr == nil, conn, groupSees)
	}
	if c, _ := asTok(t, "GET", url+"/api/jobs/"+j.ID, tok, ""); c != 404 {
		t.Errorf("the new op1 sees the old job: %d", c)
	}
	if _, b := asTok(t, "GET", url+"/api/connections", tok, ""); strings.Contains(b, "vc-x") {
		t.Errorf("the new op1 lists the old connection: %s", b)
	}
	if _, b := asTok(t, "GET", url+"/api/jobs/batch", tok, ""); strings.Contains(b, "bt0001") {
		t.Errorf("the new op1 sees the old batch: %s", b)
	}
	m.plans.mu.Lock()
	planSeen := planSees(a, m.plans.lists["plan0001"])
	m.plans.mu.Unlock()
	m.ops.mu.Lock()
	opOwner := m.ops.byID["op0001"].Account
	m.ops.mu.Unlock()
	if planSeen || opOwner == "op1" {
		t.Errorf("the new op1 sees the old list (%v) or owns the old operation (%q)", planSeen, opOwner)
	}
	if _, err := regAgent(m, code1, "src-late", "192.0.2.51", false); err == nil {
		t.Error("the removed account's install code still enrols")
	}
	// The records keep who made them, marked as removed; an admin sees them.
	for what, v := range map[string]string{"node": nodeOwner, "job": jobOwner, "connection": connOwner} {
		if v != "op1 (removed)" {
			t.Errorf("%s owner: %q", what, v)
		}
	}
	if c, _ := asTok(t, "GET", url+"/api/jobs/"+j.ID, m.Admin, ""); c != 200 {
		t.Errorf("an admin no longer sees the job of the removed account: %d", c)
	}

	// A state written by an older release: records still name an account
	// removed then. A new account of that name does not take them.
	m.mu.Lock()
	m.Conns["vc-old"] = &Connection{Name: "vc-old", Kind: "vsphere", URL: "https://192.0.2.71/vc", User: "u", password: "p", Account: "ghost"}
	m.mu.Unlock()
	a2Operator(t, m, url, "ghost", scope)
	m.mu.Lock()
	ghostConn := m.connIn(m.Accounts["ghost"], "vc-old")
	m.mu.Unlock()
	if ghostConn {
		t.Error("a new account took the connection left by an account removed under an older release")
	}
}

// Disabling or removing an operator stops the batch it started: no job is
// made in its name afterwards, and an account pointer kept by background
// work is refused once the account is disabled or gone.
func TestRevokedAccountBatchStops(t *testing.T) {
	a2Fast(t)
	m, srv := testManager(t)
	var calls int32
	rows := []vmRow{
		{Ref: "vm-1", Name: "web01", Power: "poweredOn", Origin: &Origin{Cluster: "A"}},
		{Ref: "vm-2", Name: "web02", Power: "poweredOn", Origin: &Origin{Cluster: "A"}},
		{Ref: "vm-3", Name: "web03", Power: "poweredOn", Origin: &Origin{Cluster: "A"}},
	}
	connKinds["a2-test"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "a2-test") })
	m.mu.Lock()
	m.Conns["lab"] = &Connection{Name: "lab", Kind: "a2-test", URL: "https://vc.lab/sdk", password: "x"}
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.mu.Unlock()
	gate := map[string]chan struct{}{"vm-1": make(chan struct{}), "vm-2": make(chan struct{}), "vm-3": make(chan struct{})}
	close(gate["vm-1"])
	m.attachFn = func(c *Connection, ref, name string) error {
		g := gate[ref]
		go func() {
			<-g
			m.register(&RegisterReq{Kind: "agent", Name: name, SourceURL: c.URL, VMRef: ref, Machine: &inventory.Machine{Platform: "vmware", OS: "Debian",
				Firmware: "bios", CPUs: 1, MemoryMB: 512, Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}, "127.0.0.1")
		}()
		return nil
	}
	a2Operator(t, m, srv.URL, "noi", `{"connections":["lab"],"destinations":["hci-a"]}`)
	tok := login(t, srv.URL, "noi", "a long enough secret")
	c, body := asTok(t, "POST", srv.URL+"/api/jobs/batch", tok, `{"connection":"lab","select":{"cluster":"A"},"setup":{"destination":"hci-a"}}`)
	var b Batch
	json.Unmarshal([]byte(body), &b)
	if c != 202 || b.ID == "" {
		t.Fatalf("batch %d %s", c, body)
	}
	item := func(ref string) BatchItem {
		m.bt.mu.Lock()
		defer m.bt.mu.Unlock()
		for _, it := range m.bt.byID[b.ID].Items {
			if it.Ref == ref {
				return it
			}
		}
		return BatchItem{}
	}
	wait := func(ref string) BatchItem {
		dl := time.Now().Add(15 * time.Second)
		for time.Now().Before(dl) {
			if it := item(ref); it.State == "added" || it.State == "refused" {
				return it
			}
			time.Sleep(50 * time.Millisecond)
		}
		return item(ref)
	}
	// The operator's own batch works while the account is active.
	if it := wait("vm-1"); it.State != "added" {
		t.Fatalf("vm-1 of an active operator: %+v", it)
	}
	m.mu.Lock()
	stale := m.Accounts["noi"]
	m.mu.Unlock()
	if c, _ := asTok(t, "PUT", srv.URL+"/api/accounts/noi", m.Admin, `{"disabled":true}`); c != 200 {
		t.Fatalf("disable %d", c)
	}
	close(gate["vm-2"])
	if it := wait("vm-2"); it.State == "added" {
		t.Errorf("vm-2 became a job after the operator was disabled: %+v", it)
	}
	m.mu.Lock()
	errDisabled := m.mayUse(stale, &Job{Destination: "hci-a"}, nil)
	m.mu.Unlock()
	if errDisabled == nil || !strings.Contains(errDisabled.Error(), "no longer active") {
		t.Errorf("a disabled account may still add machines: %v", errDisabled)
	}
	if c, _ := asTok(t, "DELETE", srv.URL+"/api/accounts/noi", m.Admin, ""); c != 200 {
		t.Fatalf("delete %d", c)
	}
	close(gate["vm-3"])
	if it := wait("vm-3"); it.State == "added" {
		t.Errorf("vm-3 became a job after the operator was removed: %+v", it)
	}
	// A new account of the same name does not revive the old pointer.
	a2Operator(t, m, srv.URL, "noi", `{"connections":["lab"],"destinations":["hci-a"]}`)
	m.mu.Lock()
	errGone := m.mayUse(stale, &Job{Destination: "hci-a"}, nil)
	jobs := len(m.Jobs)
	m.mu.Unlock()
	if errGone == nil {
		t.Error("the pointer of a removed account may still add machines")
	}
	if jobs != 1 {
		t.Errorf("jobs: %d, want only vm-1's", jobs)
	}
	m.bt.mu.Lock()
	st := m.bt.byID[b.ID].State
	m.bt.mu.Unlock()
	if st != "cancelled" {
		t.Errorf("the batch of the disabled operator: %s", st)
	}
}

// Disabling, removing or narrowing an account to read-only ends its install
// codes: no machine is enrolled in its name afterwards. An agent enrolled
// before still reports in with its own id and secret, and an account
// enabled again gets a new code that works.
func TestInstallCodeEndsWithAccount(t *testing.T) {
	a2Fast(t)
	m, srv := testManager(t)
	url := srv.URL
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.mu.Unlock()
	codes := map[string]string{}
	before := map[string]*Node{}
	macs := map[string]string{"op-dis": "00:11:22:00:01:01", "op-del": "00:11:22:00:01:02", "op-ro": "00:11:22:00:01:03"}
	for _, n := range []string{"op-dis", "op-del", "op-ro"} {
		a2Operator(t, m, url, n, `{"destinations":["hci-a"]}`)
		codes[n] = a2InstallCode(t, m, url, n)
		nd, err := m.registerWith(&RegisterReq{Kind: "agent", Name: n + "-before", MACs: []string{macs[n]}}, "192.0.2.20", codes[n], false)
		if err != nil {
			t.Fatalf("enrol with %s's code: %v", n, err)
		}
		before[n] = nd
	}
	if c, _ := asTok(t, "PUT", url+"/api/accounts/op-dis", m.Admin, `{"disabled":true}`); c != 200 {
		t.Fatalf("disable %d", c)
	}
	if c, _ := asTok(t, "DELETE", url+"/api/accounts/op-del", m.Admin, ""); c != 200 {
		t.Fatalf("delete %d", c)
	}
	if c, _ := asTok(t, "PUT", url+"/api/accounts/op-ro", m.Admin, `{"role":"read-only"}`); c != 200 {
		t.Fatalf("read-only %d", c)
	}
	for _, n := range []string{"op-dis", "op-del", "op-ro"} {
		if nd, err := m.registerWith(&RegisterReq{Kind: "agent", Name: n + "-after", MACs: []string{"00:11:22:00:02:01"}}, "192.0.2.21", codes[n], false); err == nil {
			t.Errorf("%s's install code enrolled %s after the account changed", n, nd.Name)
		}
		// The agent enrolled before reports in again with its own secret.
		old := before[n]
		m.mu.Lock()
		id, sec := old.ID, old.Secret
		m.mu.Unlock()
		if _, err := m.registerWith(&RegisterReq{ID: id, Secret: sec, Kind: "agent", Name: n + "-before", MACs: []string{macs[n]}}, "192.0.2.20", "", false); err != nil {
			t.Errorf("the agent enrolled by %s before could not report in again: %v", n, err)
		}
	}
	// Over the real endpoint as well.
	req, _ := http.NewRequest("POST", url+"/api/node/register", strings.NewReader(`{"kind":"agent","name":"op-del-http","macs":["00:11:22:00:03:01"]}`))
	req.Header.Set("X-Hcimig-Enroll", codes["op-del"])
	if resp, err := http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Error("POST /api/node/register admitted the removed account's install code")
		}
	}
	// Enabled again: the old code stays dead, a new one is made and works.
	if c, _ := asTok(t, "PUT", url+"/api/accounts/op-dis", m.Admin, `{"disabled":false}`); c != 200 {
		t.Fatalf("enable %d", c)
	}
	fresh := a2InstallCode(t, m, url, "op-dis")
	if fresh == codes["op-dis"] {
		t.Error("the account enabled again was shown its old install code")
	}
	if _, err := regAgent(m, codes["op-dis"], "op-dis-old", "192.0.2.22", false); err == nil {
		t.Error("the code from before the account was disabled enrols again")
	}
	if nd, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "op-dis-new", MACs: []string{"00:11:22:00:04:01"}}, "192.0.2.23", fresh, false); err != nil || nd.Account != "op-dis" {
		t.Errorf("the new code of the account enabled again: %v", err)
	}
	// A code left by an account removed under an older release.
	m.mu.Lock()
	plain, ghost, err := m.makeCodeLocked("agent", "install command (Add a machine) for ghost", 24, 100000, false)
	if err == nil {
		ghost.Account = "ghost"
	}
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := regAgent(m, plain, "ghost-src", "192.0.2.24", false); err == nil {
		t.Error("a code of an account that no longer exists enrols")
	}
}

// The admin token never leaves the manager in a backup, whatever the
// sign-ins setting; a restore keeps the restoring manager's own token, also
// from an older backup that carries one. An admin can rotate the token: the
// old one stops at once, the new one is written only to <data>/admin-token.
func TestAdminTokenNotInBackupAndRotates(t *testing.T) {
	a2Fast(t)
	m, srv := testManager(t)
	if !m.keepSignins() {
		t.Fatal("the test expects the default: sign-ins kept")
	}
	c, raw := asTok(t, "GET", srv.URL+"/api/backup", m.Admin, "")
	if c != 200 {
		t.Fatalf("backup %d", c)
	}
	var bk Backup
	if err := json.Unmarshal([]byte(raw), &bk); err != nil {
		t.Fatal(err)
	}
	var st map[string]json.RawMessage
	json.Unmarshal(bk.State, &st)
	if _, ok := st["admin"]; ok || strings.Contains(raw, m.Admin) {
		t.Error("the backup carries the admin token")
	}

	// An older backup with the token in it, restored on another manager.
	st["admin"], _ = json.Marshal(m.Admin)
	bk.State, _ = json.Marshal(st)
	older, _ := json.Marshal(bk)
	dir := t.TempDir()
	cfg := Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard}
	m2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(m2.Handler())
	code, rb := apiPost(t, m2, srv2.URL+"/api/restore", string(older))
	srv2.Close()
	admin2 := m2.Admin
	m2.Close()
	if code != 200 {
		t.Fatalf("restore: %d %s", code, rb)
	}
	m3, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m3.mu.Lock()
	restoredID, restoredAdmin := m3.ID, m3.Admin
	m3.mu.Unlock()
	m3.Close()
	if restoredID != m.ID || restoredAdmin != admin2 {
		t.Errorf("restored: id %s (want %s), kept its own admin token %v", restoredID, m.ID, restoredAdmin == admin2)
	}

	// Rotation. A console session opened with the token ends with it.
	if c, b := asTok(t, "POST", srv.URL+"/api/login", "", `{"token":"`+m.Admin+`"}`); c != 200 {
		t.Fatalf("console sign-in with the token: %d %s", c, b)
	}
	a2Operator(t, m, srv.URL, "op", `{}`)
	optok := login(t, srv.URL, "op", "a long enough secret")
	if c, _ := asTok(t, "POST", srv.URL+"/api/manager", optok, `{"rotate_admin_token":true}`); c != 403 {
		t.Errorf("an operator rotated the admin token: %d", c)
	}
	old := m.Admin
	c, b := asTok(t, "POST", srv.URL+"/api/manager", old, `{"rotate_admin_token":true}`)
	if c != 200 {
		t.Fatalf("rotate: %d %s", c, b)
	}
	fb, err := os.ReadFile(filepath.Join(m.cfg.DataDir, "admin-token"))
	newTok := strings.TrimSpace(string(fb))
	if err != nil || newTok == "" || newTok == old || strings.Contains(b, newTok) {
		t.Fatalf("the new token: file %v, changed %v, in the answer %v", err, newTok != old, newTok != "" && strings.Contains(b, newTok))
	}
	if c, _ := asTok(t, "GET", srv.URL+"/api/accounts", old, ""); c != 401 {
		t.Errorf("the old admin token still works: %d", c)
	}
	if c, _ := asTok(t, "GET", srv.URL+"/api/accounts", newTok, ""); c != 200 {
		t.Errorf("the new admin token does not work: %d", c)
	}
	m.authMu.Lock()
	open := len(m.sessions)
	m.authMu.Unlock()
	if open != 0 {
		t.Errorf("console sessions left open after the rotation: %d", open)
	}
	// It survives a restart (kept in the state).
	m.mu.Lock()
	kept := m.Admin
	m.mu.Unlock()
	if kept != newTok {
		t.Error("the state does not hold the new token")
	}
	// A token preset by HCIMIG_ADMIN_TOKEN is changed there, not here.
	t.Setenv("HCIMIG_ADMIN_TOKEN", newTok)
	if c, b := asTok(t, "POST", srv.URL+"/api/manager", newTok, `{"rotate_admin_token":true}`); c != 409 || !strings.Contains(b, "HCIMIG_ADMIN_TOKEN") {
		t.Errorf("rotation of a preset token: %d %s", c, b)
	}
}

// A restore only writes inside the data directory: a backup that names a
// job or node by an id that is not a plain file name is refused as a whole,
// a restore staged before that check is not applied, and a state.json
// edited by hand starts without such records.
func TestRestoreRefusesUnusableIDs(t *testing.T) {
	a2Fast(t)
	m, srv := testManager(t)
	base := t.TempDir()
	os.MkdirAll(filepath.Join(base, "outside"), 0o700)
	data := filepath.Join(base, "data")
	state := `{"manager_id":"` + m.ID + `","jobs":{"../../../outside/a2job":{"id":"../../../outside/a2job","state":"done"},"j0000001":{"id":"j0000001","name":"good","state":"done"}},` +
		`"nodes":{"../../../outside/a2node":{"id":"../../../outside/a2node","name":"n1"}}}`
	bk := `{"format":"` + backupFormat + `","manager_id":"` + m.ID + `","state":` + state + `,"job_logs":{"../../../outside/a2job":["MARK"]}}`

	// At POST /api/restore.
	if c, b := apiPost(t, m, srv.URL+"/api/restore", bk); c != 400 || !strings.Contains(string(b), "id") {
		t.Errorf("restore of a backup with unusable ids: %d %s", c, b)
	}
	if _, err := os.Stat(m.restorePath()); err == nil {
		t.Error("the refused backup was staged")
	}

	// A restore staged by an older release.
	os.MkdirAll(data, 0o700)
	os.WriteFile(filepath.Join(data, "restore-pending.json"), []byte(bk), 0o600)
	cfg := Config{DataDir: data, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard}
	m2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m2.mu.Lock()
	_, good := m2.Jobs["j0000001"]
	m2.mu.Unlock()
	m2.Close()
	if good {
		t.Error("a staged restore with unusable ids was applied in part")
	}
	if _, err := os.Stat(filepath.Join(data, "restore-pending.json")); err == nil {
		t.Error("the refused restore stays pending (it would be tried at every start)")
	}

	// A single-file state.json edited by hand.
	data3 := filepath.Join(base, "data3")
	os.MkdirAll(data3, 0o700)
	os.WriteFile(filepath.Join(data3, "state.json"), []byte(state), 0o600)
	cfg.DataDir = data3
	m3, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m3.mu.Lock()
	_, good = m3.Jobs["j0000001"]
	bad := len(m3.Jobs) != 1 || len(m3.Nodes) != 0
	note := m3.unreadableNote()
	m3.mu.Unlock()
	m3.Close()
	if !good || bad || note == "" {
		t.Errorf("hand-edited state: good job kept %v, unusable records left %v, note %q", good, bad, note)
	}
	ents, _ := os.ReadDir(filepath.Join(base, "outside"))
	for _, e := range ents {
		t.Errorf("written outside the data directory: %s", e.Name())
	}
}
