package manager

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/transfer"
)

// handOverJob: a job into tenant-one of Pool-A, cut over with its new VM
// named and carded as the HCI driver would; the VM itself is added by the
// test (or not). Returns the job, the VM's name and MAC.
func handOverJob(t *testing.T, m *Manager) (*Job, string, string) {
	t.Helper()
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return j, "vm-" + j.ID, "fe:fc:fe:aa:00:" + j.ID[:2]
}

func cutOverNow(m *Manager, j *Job, name, mac string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j.State, j.StartDest = "cutover", true
	j.VM = &dest.VM{ID: "1", Name: name, MACs: []string{mac}}
	j.Passes = []Pass{{Final: true, Start: time.Now()}}
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
}

// A VM of another tenant with the new VM's name and MAC is never taken as
// the new VM: the hand-over waits for the VM the manager made (in the
// admin project), hands that one over, and leaves the other where it is.
func TestHandOverSkipsAnotherProjectsVM(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	j, name, mac := handOverJob(t, m)
	other := f.AddServer(name, scptest.PoolA, mac, 2, 2048, 10240)
	f.SetServerProject(other, scptest.Tenant2)
	real := f.AddServer(name, scptest.PoolA, mac, 2, 2048, 10240)
	f.HideServerFor(real, 2) // SCP lists the VM made on HCI after a while
	cutOverNow(m, j, name, mac)

	m.mu.Lock()
	defer m.mu.Unlock()
	if j.SCP.State != "done" || j.SCP.ServerID != real || !j.SCP.Allocated {
		t.Fatalf("the hand-over did not take the manager's VM: %+v\n%s", j.SCP, strings.Join(j.Log, "\n"))
	}
	if r := f.Record(other); r["project_id"] != scptest.Tenant2 {
		t.Fatalf("the other tenant's VM was moved: %v", r["project_id"])
	}
	if r := f.Record(real); r["project_id"] != scptest.Tenant1 {
		t.Fatalf("the manager's VM is not in the tenant: %v", r["project_id"])
	}
	for _, c := range f.Calls("POST /janus/20190725/servers/") {
		if strings.Contains(c, other) {
			t.Fatalf("an SCP call for the other tenant's VM: %s", c)
		}
	}
}

// When only such a VM is listed, nothing is allocated: the hand-over
// fails in plain words, the job waits for "hand over again", and the
// other tenant's VM stays where it is.
func TestHandOverRefusesOnlyAnotherProjectsVM(t *testing.T) {
	old := scpFindDeadline
	scpFindDeadline = 300 * time.Millisecond
	t.Cleanup(func() { scpFindDeadline = old })
	m, f := scpSetup(t, t.TempDir())
	j, name, mac := handOverJob(t, m)
	other := f.AddServer(name, scptest.PoolA, mac, 2, 2048, 10240)
	f.SetServerProject(other, scptest.Tenant2)
	before := len(f.Calls("POST /janus/20190725/servers/"))
	cutOverNow(m, j, name, mac)

	m.mu.Lock()
	defer m.mu.Unlock()
	if j.SCP.State != "failed" || !j.SCP.Pending || j.SCP.ServerID != "" || j.SCP.Allocated {
		t.Fatalf("hand-over: %+v\n%s", j.SCP, strings.Join(j.Log, "\n"))
	}
	if !strings.Contains(j.SCP.Error, "another project") || !strings.Contains(j.SCP.Error, other) {
		t.Fatalf("not said in plain words: %q", j.SCP.Error)
	}
	if n := len(f.Calls("POST /janus/20190725/servers/")); n != before {
		t.Fatalf("SCP was asked to change a VM: %v", f.Calls("POST /janus/20190725/servers/")[before:])
	}
	if r := f.Record(other); r["project_id"] != scptest.Tenant2 {
		t.Fatalf("the other tenant's VM was moved: %v", r["project_id"])
	}
	if started(name) {
		t.Fatal("the new VM was started although it was not handed over")
	}
}

// A hand-over done again uses the VM it found the first time, by its SCP
// id, even when SCP now lists a second VM of that name and MAC.
func TestHandOverAgainUsesTheRecordedVM(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	j, name, mac := handOverJob(t, m)
	real := f.AddServer(name, scptest.PoolA, mac, 2, 2048, 10240)
	cutOverNow(m, j, name, mac)
	m.mu.Lock()
	if j.SCP.State != "done" || j.SCP.ServerID != real {
		m.mu.Unlock()
		t.Fatalf("first hand-over: %+v\n%s", j.SCP, jobLog(m, j))
	}
	m.mu.Unlock()
	f.AddServer(name, scptest.PoolA, mac, 2, 2048, 10240) // a second one, in the admin project
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.handOverAgain(j); err != nil {
		t.Fatalf("hand over again: %v\n%s", err, strings.Join(j.Log, "\n"))
	}
	if j.SCP.ServerID != real || j.SCP.State != "done" {
		t.Fatalf("hand over again: %+v", j.SCP)
	}
}

// A recorded VM that is now in a project that is neither the admin
// project nor the target tenant is not used again.
func TestHandOverAgainRefusesARecordedVMElsewhere(t *testing.T) {
	old := scpFindDeadline
	scpFindDeadline = 300 * time.Millisecond
	t.Cleanup(func() { scpFindDeadline = old })
	m, f := scpSetup(t, t.TempDir())
	j, name, mac := handOverJob(t, m)
	real := f.AddServer(name, scptest.PoolA, mac, 2, 2048, 10240)
	cutOverNow(m, j, name, mac)
	f.SetServerProject(real, scptest.Tenant2)
	before := len(f.Calls("POST /janus/20190725/servers/"))
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.handOverAgain(j); err == nil || !strings.Contains(err.Error(), "another project") {
		t.Fatalf("hand over again: %v", err)
	}
	if n := len(f.Calls("POST /janus/20190725/servers/")); n != before {
		t.Fatalf("SCP was asked to change a VM: %v", f.Calls("POST /janus/20190725/servers/")[before:])
	}
}

// Tenant identity: a scope entry or a target names one SCP project, by
// id or by its exact name. A project whose name differs only in letter
// case, or a project named "Admin", is not reached through a scope that
// names another; a name two projects share decides nothing.
func TestTenantMatchedByIDOrExactName(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	t.Cleanup(func() { pbkdf2Iter = old })
	m, f := scpSetup(t, t.TempDir())
	const pX, pAdm = "proj0000000000000000000000tenX", "proj0000000000000000000000padm"
	f.AddProject(pX, "Tenant-One", true) // listed before tenant-one
	f.AddProject(pAdm, "Admin", false)
	for _, p := range []string{pX, pAdm} {
		f.SetQuota(p, "cores", scptest.PoolA, 8, 0, "")
		f.SetQuota(p, "ram", scptest.PoolA, 16384, 0, "")
		f.SetQuota(p, "storage_tag::"+scptest.TagFast, scptest.PoolA, 204800, 0, "Fast storage")
	}
	f.AddSwitch("dvs-x", "net", pX, scptest.PoolA)
	f.AddSwitch("dvs-adm", "net", pAdm, scptest.PoolA)
	f.AddSwitch("dvs-one-net", "net", scptest.Tenant1, scptest.PoolA)
	hs := httptest.NewServer(m.Handler())
	t.Cleanup(hs.Close)
	srv := hs.URL
	m.mu.Lock()
	for i, n := range []string{"opname", "opadm", "opcase"} {
		scpNode(m, "s-"+n, fmt.Sprintf("00:50:56:00:01:%02d", i))
	}
	scpNode(m, "s-other", "00:50:56:00:02:01")
	m.Nodes["s-other"].Origin = &Origin{Site: "local", Connection: "vc-x"}
	m.Nodes["s-other"].Conn, m.Nodes["s-other"].VMRef = "vc-x", "ref-other"
	m.mu.Unlock()
	for _, a := range []string{
		`{"name":"opname","role":"operator","password":"` + auditPW + `","scope":{"tenants":["scp/tenant-one"]}}`,
		`{"name":"opadm","role":"operator","password":"` + auditPW + `","scope":{"tenants":["scp/admin"]}}`,
		`{"name":"roname","role":"read-only","password":"` + auditPW + `","scope":{"connections":["vc-x"],"tenants":["scp/tenant-one"]}}`,
	} {
		if code, b := apiPost(t, m, srv+"/api/accounts", a); code != 200 {
			t.Fatalf("create account: %d %s", code, b)
		}
	}
	m.mu.Lock()
	for _, n := range []string{"opname", "opadm", "opcase"} {
		m.Nodes["s-"+n].Account = n // enrolled with that operator's install code
	}
	m.mu.Unlock()
	tok := map[string]string{}
	for _, n := range []string{"opname", "opadm", "roname"} {
		tok[n] = login(t, srv, n, auditPW)
	}
	post := func(who, tenant string) (int, string, *Target) {
		cards := `,"cards":[{"network":"net"}]`
		if tenant == "" {
			cards = ""
		}
		code, b := asTok(t, "POST", srv+"/api/jobs", tok[who], `{"source_node":"s-`+who+`","target":{"pool":"`+scptest.PoolA+`","tenant":"`+tenant+`"`+cards+`}}`)
		var j Job
		json.Unmarshal([]byte(b), &j)
		m.mu.Lock()
		defer m.mu.Unlock()
		if jj := m.Jobs[j.ID]; code == 200 && jj != nil {
			delete(m.Jobs, j.ID) // the source is free for the next try
			return code, b, jj.Target
		}
		return code, b, nil
	}
	// By name: the exact one, whatever SCP's order.
	if code, b, tg := post("opname", "tenant-one"); code != 200 || tg == nil || tg.Tenant != scptest.Tenant1 {
		t.Fatalf("by name: %d %s %+v", code, b, tg)
	}
	if code, b, _ := post("opname", pX); code != 403 {
		t.Fatalf("the case variant by id, scope by name: %d %s", code, b)
	}
	if code, b, _ := post("opname", scptest.Tenant1); code != 200 {
		t.Fatalf("the scoped tenant by id: %d %s", code, b)
	}
	// "<scp>/admin" is the admin project, never a project called Admin.
	if code, b, _ := post("opadm", pAdm); code != 403 {
		t.Fatalf("project Admin by id, scope admin: %d %s", code, b)
	}
	if code, b, _ := post("opadm", ""); code != 200 {
		t.Fatalf("no tenant, scope admin: %d %s", code, b)
	}
	// Seeing: a name-scoped viewer does not see a job into the case variant.
	jx, err := m.CreateJob(&Job{SourceNode: "s-other", Target: &Target{Pool: scptest.PoolA, Tenant: pX, Cards: []CardTarget{{Network: "net"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if code, b := asTok(t, "GET", srv+"/api/jobs/"+jx.ID, tok["roname"], ""); code != 404 {
		t.Fatalf("a job into Tenant-One seen through scope tenant-one: %d %s", code, b)
	}
	m.mu.Lock()
	delete(m.Jobs, jx.ID)
	m.mu.Unlock()

	// A scope entry stored by an older release in another letter case: no
	// access, and the refusal names the entry.
	m.mu.Lock()
	m.Accounts["opcase"] = &Account{Name: "opcase", Role: RoleOperator, Scope: Scope{Tenants: []string{"scp/TENANT-ONE"}}, Hash: m.Accounts["opname"].Hash}
	m.mu.Unlock()
	tok["opcase"] = login(t, srv, "opcase", auditPW)
	if code, b, _ := post("opcase", scptest.Tenant1); code != 403 || !strings.Contains(b, `scp/TENANT-ONE`) || !strings.Contains(b, "letter case") {
		t.Fatalf("scope in another letter case: %d %s", code, b)
	}
	// Such an entry is not saved now: it names the tenant SCP has.
	code, b := apiPost(t, m, srv+"/api/accounts", `{"name":"opnew","role":"operator","password":"`+auditPW+`","scope":{"tenants":["scp/TENANT-ONE"]}}`)
	if code != 400 || !strings.Contains(string(b), "scp/TENANT-ONE") || !strings.Contains(string(b), "tenant-one") {
		t.Fatalf("saving a scope in another letter case: %d %s", code, b)
	}

	// Two projects with the same exact name: by name nothing is chosen.
	const pDup = "proj0000000000000000000000tdup"
	f.AddProject(pDup, "tenant-one", false)
	m.scpc.forget("scp")
	if code, b, _ := post("opname", "tenant-one"); code == 200 || !strings.Contains(b, "2 tenants named") {
		t.Fatalf("an ambiguous name as target: %d %s", code, b)
	}
	if code, b, _ := post("opname", scptest.Tenant1); code != 403 || !strings.Contains(b, "more than one") {
		t.Fatalf("a scope name two projects share: %d %s", code, b)
	}
	// The order SCP lists them in decides nothing.
	a := &scpInv{Tenants: []scp.Tenant{{ID: pX, Name: "Tenant-One"}, {ID: scptest.Tenant1, Name: "tenant-one"}}}
	bb := &scpInv{Tenants: []scp.Tenant{{ID: scptest.Tenant1, Name: "tenant-one"}, {ID: pX, Name: "Tenant-One"}}}
	ta, ea := findTenant(a, "tenant-one")
	tb, eb := findTenant(bb, "tenant-one")
	if ea != nil || eb != nil || ta.ID != scptest.Tenant1 || tb.ID != scptest.Tenant1 {
		t.Fatalf("findTenant: %s %v / %s %v", ta.ID, ea, tb.ID, eb)
	}
	if _, err := findTenant(a, "TENANT-ONE"); err == nil || !strings.Contains(err.Error(), "letter case") {
		t.Fatalf("findTenant in another letter case: %v", err)
	}
}
