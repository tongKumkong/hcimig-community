package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// scpTestDriver is the HCI destination of the pool: what it starts runs in
// the fake SCP too.
type scpTestDriver struct{}

var (
	scpTestMu      sync.Mutex
	scpTestFake    *scptest.Fake
	scpTestStarted []string
)

func (scpTestDriver) Check(*dest.VMSpec) error               { return nil }
func (scpTestDriver) Create(*dest.VMSpec) (*dest.VM, error)  { return &dest.VM{ID: "1"}, nil }
func (scpTestDriver) BootImage(*dest.VM, *dest.VMSpec) error { return nil }
func (scpTestDriver) Manual() bool                           { return false }
func (scpTestDriver) BootDisk(*dest.VM, dest.BootOptions) error {
	return nil
}
func (scpTestDriver) Start(vm *dest.VM) error {
	scpTestMu.Lock()
	defer scpTestMu.Unlock()
	scpTestStarted = append(scpTestStarted, vm.Name)
	scpTestFake.Start(vm.Name)
	return nil
}

func init() {
	dest.Register("scp-test", func(map[string]string) (dest.Driver, error) { return scpTestDriver{}, nil })
}

func started(name string) bool {
	scpTestMu.Lock()
	defer scpTestMu.Unlock()
	for _, n := range scpTestStarted {
		if n == name {
			return true
		}
	}
	return false
}

// scpSetup: a manager with an SCP connection to a fake, an HCI connection
// at the address of the fake's Pool-A cluster, and a destination on it.
func scpSetup(t *testing.T, dir string) (*Manager, *scptest.Fake) {
	t.Helper()
	f := scptest.New(t)
	scpTestMu.Lock()
	scpTestFake, scpTestStarted = f, nil
	scpTestMu.Unlock()
	oldFirst, oldMax, oldVerify := scpPollFirst, scpPollMax, scpVerifyWait
	scpPollFirst, scpPollMax, scpVerifyWait = 5*time.Millisecond, 10*time.Millisecond, time.Second
	t.Cleanup(func() { scpPollFirst, scpPollMax, scpVerifyWait = oldFirst, oldMax, oldVerify })
	m := scpManager(t, dir, f)
	m.mu.Lock()
	m.Conns["scp"] = &Connection{Name: "scp", Kind: "scp", URL: f.URL(), User: scptest.AccessKey, password: scptest.SecretKey, Thumbprint: f.Fingerprint(), Auth: "keys"}
	m.Conns["hci-a"] = &Connection{Name: "hci-a", Kind: "hci", URL: "https://" + scptest.ClusterAIP, User: "admin", password: "x", Thumbprint: f.Fingerprint()}
	m.Dests["hci-itg"] = &Destination{Name: "hci-itg", Driver: "scp-test", Params: map[string]string{"connection": "hci-a", "storage": "DS1", "network": "Edge"}}
	m.mu.Unlock()
	return m, f
}

func scpManager(t *testing.T, dir string, f *scptest.Fake) *Manager {
	m, err := New(Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	m.scpTune = func(c *scp.Config) {
		c.PollEvery, c.ReadsPerMinute, c.WritesPerMinute, c.BlockWait = 2*time.Millisecond, 6000000, 6000000, 50*time.Millisecond
	}
	return m
}

func scpNode(m *Manager, id string, mac string) {
	m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: id, LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: id, Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
			Disks: []inventory.Disk{{Name: "sda", Size: 10 << 30, Boot: true}}, NICs: []inventory.NIC{{Name: "eth0", MAC: mac, Network: "VM Network"}}}}
}

// cutOver runs the end of a cutover for j as passDone does after the
// final pass; the VM made on HCI appears in SCP (after hide lists).
func cutOver(t *testing.T, m *Manager, f *scptest.Fake, j *Job, hide int) {
	t.Helper()
	mac := "fe:fc:fe:aa:00:" + j.ID[:2]
	vmName := "vm-" + j.ID
	f.AddServer(vmName, scptest.PoolA, mac, j.Spec.CPUs, j.Spec.MemoryMB, 10240)
	if hide > 0 {
		f.HideFor(vmName, hide)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j.State, j.StartDest = "cutover", true
	j.VM = &dest.VM{ID: "1", Name: vmName, MACs: []string{mac}}
	j.Passes = []Pass{{Final: true, Start: time.Now()}}
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
}

func jobLog(m *Manager, j *Job) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(j.Log, "\n")
}

// No tenant: the VM stays under the admin project; only the group is set.
// Then a tenant, a new group and a VPC subnet with a fixed address.
func TestSCPHandOver(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	scpNode(m, "s2", "00:50:56:00:00:02")
	m.mu.Unlock()

	// No tenant: nothing is handed over; the group "migrated" of the admin
	// project in Pool-A. The destination comes from the pool's HCI.
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: "Pool-A", Group: "migrated"}})
	if err != nil {
		t.Fatal(err)
	}
	if j.Destination != "hci-itg" || j.Target.Pool != scptest.PoolA || j.Target.Group != "grp-admin-mig" || j.SCP == nil || j.SCP.State != "waiting" {
		t.Fatalf("no tenant target: %s %+v %+v", j.Destination, j.Target, j.SCP)
	}
	cutOver(t, m, f, j, 0)
	s := f.Server("vm-" + j.ID)
	if j.State != "done" || j.SCP.State != "done" || j.SCP.Allocated || !j.SCP.Placed || s.Project != scptest.AdminID || s.Group != "grp-admin-mig" ||
		s.CardNetwork != "classic:dvs-admin" || !started("vm-"+j.ID) || !j.SCP.Started {
		t.Fatalf("no tenant: %q %q %+v %+v\n%s", j.State, j.Detail, j.SCP, s, jobLog(m, j))
	}
	if !strings.Contains(jobLog(m, j), "of which SCP") || len(f.Calls("POST /janus/20190725/servers/")) != 0 {
		t.Fatalf("cutover.time / no allocation:\n%s", jobLog(m, j))
	}

	// A tenant, a group that does not exist yet, a VPC subnet with a
	// fixed address; the VM is not listed by SCP before the third look.
	j, err = m.CreateJob(&Job{SourceNode: "s2", Target: &Target{Pool: scptest.PoolA, Tenant: "tenant-one", Group: "finance", CreateGroup: true,
		Cards: []CardTarget{{Network: "one-vpc / one-subnet (192.168.77.0/24)", IP: "192.168.77.50"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if j.Target.Tenant != scptest.Tenant1 || j.Target.Cards[0].Network != "vpc:sub-1" || j.Target.StorageClass != scptest.TagFast || j.Target.GroupName != "finance" {
		t.Fatalf("tenant target: %+v", j.Target)
	}
	cutOver(t, m, f, j, 2)
	s = f.Server("vm-" + j.ID)
	log := jobLog(m, j)
	if j.State != "done" || j.SCP.State != "done" || !j.SCP.Allocated || s.Project != scptest.Tenant1 || s.CardNetwork != "vpc:sub-1" || s.IP != "192.168.77.50" ||
		!strings.HasPrefix(s.Group, "grp-") || s.Group == "grp-one-default" || !started("vm-"+j.ID) {
		t.Fatalf("tenant: %q %q %+v %+v\n%s", j.State, j.Detail, j.SCP, s, log)
	}
	if strings.Count(log, "SCP does not list the new VM") != 2 || !strings.Contains(log, "SCP placed the new VM: Modified: Group") {
		t.Fatalf("polls and task text:\n%s", log)
	}
	if !strings.EqualFold(s.MAC, "fe:fc:fe:aa:00:"+j.ID[:2]) {
		t.Fatalf("MAC changed: %s", s.MAC)
	}
}

// An SCP that leaves its tasks on "waiting" while it carries them out: the
// hand-over ends, and the machine's record says why it did not wait.
func TestSCPHandOverWithTasksThatStay(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: "tenant-one",
		Cards: []CardTarget{{Network: "one-vpc / one-subnet (192.168.77.0/24)", IP: "192.168.77.50"}}}})
	if err != nil {
		t.Fatal(err)
	}
	f.TasksStay = true
	start := time.Now()
	cutOver(t, m, f, j, 0)
	s, log := f.Server("vm-"+j.ID), jobLog(m, j)
	if j.State != "done" || s.Project != scptest.Tenant1 || s.CardNetwork != "vpc:sub-1" || s.IP != "192.168.77.50" || !started("vm-"+j.ID) || time.Since(start) > 20*time.Second {
		t.Fatalf("%s: %q %q %+v %+v\n%s", time.Since(start), j.State, j.Detail, j.SCP, s, log)
	}
	if strings.Count(log, "SCP carried out the order (SCP shows the VM as ") != 2 {
		t.Fatalf("the hand-over and the network, said:\n%s", log)
	}
}

// The quota is checked for the machines of a tenant and pool together: the
// fifth 2-core machine does not fit tenant-one's 8 cores.
func TestSCPQuotaForTheBatch(t *testing.T) {
	m, srv := testManagerSCP(t)
	_ = srv
	m.mu.Lock()
	for i := 1; i <= 6; i++ {
		scpNode(m, fmt.Sprintf("q%d", i), fmt.Sprintf("00:50:56:00:01:%02d", i))
	}
	m.mu.Unlock()
	target := func() *Target {
		return &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "classic:dvs-one"}}}
	}
	// The dry run sees the total first.
	code, b := apiPost(t, m, srv.URL+"/api/mappings/resolve", `{"nodes": ["q1","q2","q3","q4","q5"], "target": {"pool": "`+scptest.PoolA+`", "tenant": "tenant-one", "cards": [{"network": "one-switch"}]}}`)
	var res struct {
		Totals []struct {
			Machines int
			Quota    *resolveQuota
		}
	}
	json.Unmarshal(b, &res)
	if code != 200 || len(res.Totals) != 1 || res.Totals[0].Machines != 5 || res.Totals[0].Quota == nil || res.Totals[0].Quota.Fits ||
		!strings.Contains(res.Totals[0].Quota.Text, "has 8 cores left in pool Pool-A: needs 10") {
		t.Fatalf("resolve: %d %s", code, b)
	}
	for i := 1; i <= 4; i++ {
		if _, err := m.CreateJob(&Job{SourceNode: fmt.Sprintf("q%d", i), Target: target()}); err != nil {
			t.Fatalf("machine %d: %v", i, err)
		}
	}
	_, err := m.CreateJob(&Job{SourceNode: "q5", Target: target()})
	if err == nil || !strings.Contains(err.Error(), "needs 10 (this machine and 4 others waiting for this tenant and pool)") {
		t.Fatalf("fifth: %v", err)
	}
	// Other refusals in SCP's words.
	if _, err := m.CreateJob(&Job{SourceNode: "q6", Target: &Target{Pool: scptest.PoolA, Tenant: "tenant-two"}}); err == nil || !strings.Contains(err.Error(), "not linked to resource pool Pool-A") {
		t.Fatalf("unlinked tenant: %v", err)
	}
	if _, err := m.CreateJob(&Job{SourceNode: "q6", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "nope"}}}}); err == nil || !strings.Contains(err.Error(), "not one of tenant tenant-one's networks") {
		t.Fatalf("unknown network: %v", err)
	}
	if _, err := m.CreateJob(&Job{SourceNode: "q6", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1}}); err == nil || !strings.Contains(err.Error(), "SCP detaches the cards") {
		t.Fatalf("tenant without networks for the cards: %v", err)
	}
	if _, err := m.CreateJob(&Job{SourceNode: "q6", Target: &Target{Pool: scptest.PoolA, Group: "nope"}}); err == nil || !strings.Contains(err.Error(), "has no group") {
		t.Fatalf("unknown group: %v", err)
	}
	if _, err := m.CreateJob(&Job{SourceNode: "q6", Target: &Target{Pool: scptest.PoolB}}); err == nil || !strings.Contains(err.Error(), "sign in to HCI "+scptest.ClusterBIP) {
		t.Fatalf("pool without HCI sign-in: %v", err)
	}
	if _, err := m.CreateJob(&Job{SourceNode: "q6", Target: &Target{Pool: scptest.PoolV}}); err == nil || !strings.Contains(err.Error(), "not a target") {
		t.Fatalf("VMware pool: %v", err)
	}
}

func testManagerSCP(t *testing.T) (*Manager, *httptest.Server) {
	m, _ := scpSetup(t, t.TempDir())
	srv := httptest.NewServer(m.Handler())
	t.Cleanup(srv.Close)
	return m, srv
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// The allocation fails: the cutover stays done, the VM is not started and
// the source untouched; "hand over again" then does it and the rest.
func TestSCPAllocationFailsThenHandOverAgain(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	f.FailAllocations(1, "Resource pool Pool-A: insufficient quota for CPU")
	cutOver(t, m, f, j, 0)
	if j.State != "done" || j.SCP.State != "failed" || !j.SCP.Pending || started("vm-"+j.ID) ||
		!strings.Contains(j.Detail, "not yet in tenant tenant-one: Resource pool Pool-A: insufficient quota for CPU") || !strings.Contains(j.Detail, "not started") {
		t.Fatalf("failed: %q %q %+v", j.State, j.Detail, j.SCP)
	}
	m.mu.Lock()
	row := jobCause(j, nil, nil, "done", nil)
	m.mu.Unlock()
	if !strings.HasPrefix(row, "handover:tenant-one") {
		t.Fatalf("cause: %q", row)
	}
	if err := m.Action(j.ID, "handover", ""); err != nil {
		t.Fatal(err)
	}
	s := f.Server("vm-" + j.ID)
	if j.SCP.State != "done" || j.SCP.Pending || s.Project != scptest.Tenant1 || s.CardNetwork != "vpc:sub-1" || !started("vm-"+j.ID) || !j.SCP.Started {
		t.Fatalf("again: %q %+v %+v", j.Detail, j.SCP, s)
	}
	// Once more: everything is there already, nothing is sent.
	edits := len(f.Calls("PUT /janus/20210725/servers/"))
	if err := m.Action(j.ID, "handover", ""); err != nil || len(f.Calls("PUT /janus/20210725/servers/")) != edits || len(f.Calls("POST /janus/20190725/servers/")) != 2 {
		t.Fatalf("repeat: %v edits %d->%d allocations %v", err, edits, len(f.Calls("PUT /janus/20210725/servers/")), f.Calls("POST /janus/20190725/servers/"))
	}
}

// The manager restarts between the allocation and the placing: the job is
// cut over and says so; hand over again skips the allocation.
func TestSCPRestartBetweenAllocateAndPlace(t *testing.T) {
	dir := t.TempDir()
	m, f := scpSetup(t, dir)
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	vmName := "vm-" + j.ID
	id := f.AddServer(vmName, scptest.PoolA, "fe:fc:fe:aa:00:01", 2, 2048, 10240)
	// What the interrupted manager did: allocated, recorded, not placed.
	m.mu.Lock()
	cfg := m.scpConfig(m.Conns["scp"])
	m.mu.Unlock()
	cl, err := scp.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Allocate(ctxT(t), id, scptest.Tenant1); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.StartDest = "cutover", true
	j.VM = &dest.VM{ID: "1", Name: vmName, MACs: []string{"fe:fc:fe:aa:00:01"}}
	j.SCP.State, j.SCP.Allocated, j.SCP.ServerID = "running", true, id
	j.Passes = []Pass{{OK: true, Final: true, Finalized: true, Start: time.Now().Add(-10 * time.Minute), Seconds: 60}}
	m.save()
	m.mu.Unlock()
	m.Flush()

	m2 := scpManager(t, dir, f)
	m2.mu.Lock()
	j2 := m2.Jobs[j.ID]
	m2.Conns["scp"].password, m2.Conns["hci-a"].password = scptest.SecretKey, "x"
	m2.mu.Unlock()
	if j2 == nil || j2.State != "done" || j2.SCP.State != "failed" || !j2.SCP.Pending || !strings.Contains(j2.Detail, "restarted during the hand-over") {
		t.Fatalf("after restart: %+v", j2)
	}
	if err := m2.Action(j.ID, "handover", ""); err != nil {
		t.Fatal(err)
	}
	s := f.Server(vmName)
	if len(f.Calls("POST /janus/20190725/servers/")) != 1 || s.CardNetwork != "vpc:sub-1" || !started(vmName) || j2.SCP.State != "done" {
		t.Fatalf("again: allocations %v %+v %+v", f.Calls("POST /janus/20190725/servers/"), s, j2.SCP)
	}
	if !strings.Contains(strings.Join(j2.Log, "\n"), "already in tenant tenant-one") {
		t.Fatalf("log:\n%s", strings.Join(j2.Log, "\n"))
	}
}

// An SCP connection is added like the others: the keys are kept out of
// every log and the state, the certificate is pinned at the first sign-in,
// and the pool list says which pools are ready.
func TestSCPConnectionAndPools(t *testing.T) {
	m, srv := testManagerSCP(t)
	m.mu.Lock()
	delete(m.Conns, "scp")
	m.mu.Unlock()
	f := scpTestFake
	code, b := apiPost(t, m, srv.URL+"/api/connections", `{"kind":"scp","name":"scp2","url":"`+f.URL()+`","access_key":"`+scptest.AccessKey+`","secret_key":"`+scptest.SecretKey+`"}`)
	if code != 200 || !strings.Contains(string(b), "Sangfor SCP 6.12.0") {
		t.Fatalf("add: %d %s", code, b)
	}
	waitChecked(t, m, "scp2") // the check that follows by itself asks SCP too, and throws away what was read
	m.mu.Lock()
	c := m.Conns["scp2"]
	state := string(m.encodeState())
	m.mu.Unlock()
	if red := trace.Redact("k=" + scptest.AccessKey + " s=" + scptest.SecretKey); strings.Contains(red, scptest.AccessKey) || strings.Contains(red, scptest.SecretKey) {
		t.Fatalf("the keys are not masked in logs: %s", trace.Redact("k="+scptest.AccessKey+" s="+scptest.SecretKey))
	}
	if c == nil || c.Thumbprint != f.Fingerprint() || c.Auth != "keys" || strings.Contains(state, scptest.SecretKey) {
		t.Fatalf("connection: %+v", c)
	}
	code, b = apiDo(t, m, "GET", srv.URL+"/api/connections/scp2/scp", "")
	var inv struct {
		Tenants int
		Pools   []scpPoolView
	}
	json.Unmarshal(b, &inv)
	if code != 200 || inv.Tenants != 3 || len(inv.Pools) != 3 || inv.Pools[0].State != "ready" || inv.Pools[0].HCI.Connection != "hci-a" ||
		inv.Pools[1].State != "needs-sign-in" || inv.Pools[2].State != "not-a-target" {
		t.Fatalf("pools: %d %s", code, b)
	}
	// Read once, then from the cache.
	before := len(f.Calls("GET /janus/20190725/projects"))
	apiDo(t, m, "GET", srv.URL+"/api/connections/scp2/scp", "")
	if len(f.Calls("GET /janus/20190725/projects")) != before {
		t.Fatal("the tenants were read again within 10 minutes")
	}
	// Link Pool-B by hand.
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/connections/scp2/scp/pools/"+scptest.PoolB, `{"hci_connection":"hci-a"}`); code != 200 {
		t.Fatalf("link: %d %s", code, b)
	}
	_, b = apiDo(t, m, "GET", srv.URL+"/api/connections/scp2/scp", "")
	json.Unmarshal(b, &inv)
	if inv.Pools[1].State != "ready" || inv.Pools[1].HCI.LinkedBy != "override" {
		t.Fatalf("override: %s", b)
	}
	_, b = apiDo(t, m, "GET", srv.URL+"/api/connections/scp2/scp/tenants?q=ONE", "")
	if !strings.Contains(string(b), `"total":1`) || !strings.Contains(string(b), "tenant-one") || strings.Contains(string(b), `"quota"`) {
		t.Fatalf("tenants: %s", b)
	}
	_, b = apiDo(t, m, "GET", srv.URL+"/api/connections/scp2/scp/place?pool="+scptest.PoolA+"&tenant=tenant-one", "")
	if !strings.Contains(string(b), `"ref":"vpc:sub-1"`) || !strings.Contains(string(b), `"ref":"classic:dvs-one"`) || !strings.Contains(string(b), `"left":8`) ||
		strings.Contains(string(b), "WAN Subnet") {
		t.Fatalf("place: %s", b)
	}
	_, b = apiDo(t, m, "GET", srv.URL+"/api/connections/scp2/scp/place?pool="+scptest.PoolA+"&tenant=tenant-two", "")
	if !strings.Contains(string(b), `"linked":false`) {
		t.Fatalf("unlinked: %s", b)
	}
	// The place read the quota: the tenant list now says what is left,
	// without another call to SCP.
	before = len(f.Calls(""))
	_, b = apiDo(t, m, "GET", srv.URL+"/api/connections/scp2/scp/tenants?q=ONE&pool="+scptest.PoolA, "")
	if !strings.Contains(string(b), `"cores_left":8`) || !strings.Contains(string(b), `"quota_at"`) || len(f.Calls("")) != before {
		t.Fatalf("tenants with quota: %s, calls since: %q", b, f.Calls("")[before:])
	}
}

// A failed hand-over can be left for later: "start anyway" runs the rest of
// the cutover where the VM is. Several storage classes must be chosen
// from; the access key is shown masked; POST /api/jobs takes a target.
func TestSCPFollowUps(t *testing.T) {
	m, srv := testManagerSCP(t)
	f := scpTestFake
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	scpNode(m, "s2", "00:50:56:00:00:02")
	m.mu.Unlock()
	code, b := apiPost(t, m, srv.URL+"/api/jobs", `{"source_node":"s1","target":{"pool":"`+scptest.PoolA+`","tenant":"tenant-one","cards":[{"network":"vpc:sub-1"}]}}`)
	if code != 200 {
		t.Fatalf("create with a target: %d %s", code, b)
	}
	var out struct{ ID string }
	json.Unmarshal(b, &out)
	m.mu.Lock()
	j := m.Jobs[out.ID]
	m.mu.Unlock()
	if j == nil || j.Target == nil || j.Target.Tenant != scptest.Tenant1 {
		t.Fatalf("target not kept: %+v", j)
	}
	f.FailAllocations(1, "Resource pool Pool-A: insufficient quota for CPU")
	cutOver(t, m, f, j, 0)
	if !strings.Contains(j.Detail, "ready but not started, and nothing was done to the source") || started("vm-"+j.ID) {
		t.Fatalf("detail: %q", j.Detail)
	}
	if err := m.Action(j.ID, "start-anyway", ""); err != nil {
		t.Fatal(err)
	}
	if !started("vm-"+j.ID) || j.SCP.Pending || !strings.Contains(j.Detail, "started under the admin project") {
		t.Fatalf("start anyway: %q %+v", j.Detail, j.SCP)
	}
	if err := m.Action(j.ID, "start-anyway", ""); err == nil {
		t.Fatal("start anyway twice")
	}
	// Hand over later, the VM running.
	if err := m.Action(j.ID, "handover", ""); err != nil || f.Server("vm-"+j.ID).Project != scptest.Tenant1 {
		t.Fatalf("later hand-over: %v", err)
	}

	// Two storage classes: one must be named; the refusal lists them.
	f.SetQuota(scptest.Tenant1, "storage_tag::22222222-2222-2222-2222-222222222222", scptest.PoolA, -1, 0, "Bulk storage")
	m.scpc.forget("scp")
	tg := func(class string) *Target {
		return &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, StorageClass: class, Cards: []CardTarget{{Network: "vpc:sub-1"}}}
	}
	if _, err := m.CreateJob(&Job{SourceNode: "s2", Target: tg("")}); err == nil || !strings.Contains(err.Error(), "Bulk storage") || !strings.Contains(err.Error(), "Fast storage (") || !strings.Contains(err.Error(), "unlimited") {
		t.Fatalf("two classes: %v", err)
	}
	if j, err := m.CreateJob(&Job{SourceNode: "s2", Target: tg("bulk storage")}); err != nil || j.Target.StorageClass != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("named class: %v", err)
	}

	// The access key is shown masked.
	_, b = apiDo(t, m, "GET", srv.URL+"/api/state", "")
	if strings.Contains(string(b), scptest.AccessKey) || !strings.Contains(string(b), `"user":"0123…"`) {
		t.Fatal("the access key is shown in /api/state")
	}
}

// The pools of an SCP are asked for while a check of the connection throws away what was
// read: they are read again, instead of "SCP could not be read".
func TestSCPViewThrownAwayWhileItIsReadIsReadAgain(t *testing.T) {
	m, _ := testManagerSCP(t)
	for _, c := range []struct {
		key  string
		read func() (bool, error)
	}{
		{"inv|scp", func() (bool, error) {
			v, err := m.scpReadInventory("scp", 0)
			return v != nil && len(v.Pools) == 3, err
		}},
		{"place|scp|" + placeKey(scptest.Tenant1, scptest.PoolA), func() (bool, error) {
			v, err := m.scpReadPlace("scp", scptest.Tenant1, scptest.PoolA, 0)
			return v != nil && len(v.Networks) > 0, err
		}},
	} {
		began, over := make(chan bool), make(chan bool)
		go m.scpc.once(c.key, func() { close(began); <-over; m.scpc.forget("scp") })
		<-began
		type answer struct {
			ok  bool
			err error
		}
		got := make(chan answer, 1)
		go func() { ok, err := c.read(); got <- answer{ok, err} }()
		time.Sleep(20 * time.Millisecond)
		close(over)
		if a := <-got; !a.ok || a.err != nil {
			t.Errorf("%s: %v, %v", c.key, a.ok, a.err)
		}
	}
}

// A new VM that was started without its hand-over runs. A later try that fails, or that a
// restart of the manager cuts, does not call it "ready but not started" (it could be given
// up in use), and while SCP works the last failure's words are gone.
func TestALaterHandOverLeavesTheNewVMRunning(t *testing.T) {
	m, srv := testManagerSCP(t)
	f := scpTestFake
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	code, b := apiPost(t, m, srv.URL+"/api/jobs", `{"source_node":"s1","target":{"pool":"`+scptest.PoolA+`","tenant":"tenant-one","cards":[{"network":"vpc:sub-1"}]}}`)
	var out struct{ ID string }
	json.Unmarshal(b, &out)
	m.mu.Lock()
	j := m.Jobs[out.ID]
	m.mu.Unlock()
	if code != 200 || j == nil {
		t.Fatalf("create: %d %s", code, b)
	}
	var state, detail, second string
	during := func(method, path string) string {
		if strings.Contains(path, "/servers") && detail == "" {
			m.mu.Lock()
			state, detail = j.State, j.Detail
			m.mu.Unlock()
			if err := m.Action(j.ID, "handover", ""); err != nil {
				second = err.Error()
			}
		}
		return ""
	}
	try := func(refuse bool) error {
		if refuse {
			f.FailAllocations(1, "Resource pool Pool-A: insufficient quota for CPU")
		}
		state, detail, second = "", "", ""
		f.Lose = during
		defer func() { f.Lose = nil }()
		return m.Action(j.ID, "handover", "")
	}

	f.FailAllocations(1, "Resource pool Pool-A: insufficient quota for CPU")
	cutOver(t, m, f, j, 0)
	if err := try(true); err == nil || state != "cutover" || detail != "the last steps of the cutover: the new VM is handed over to tenant tenant-one" || second == "" {
		t.Fatalf("while it is tried again: %v, %s %q, a second order: %q", err, state, detail, second)
	}
	if j.State != "done" || !j.SCP.Pending || !strings.Contains(j.Detail, "ready but not started") {
		t.Fatalf("refused again: %s %q", j.State, j.Detail)
	}
	if err := m.Action(j.ID, "start-anyway", ""); err != nil {
		t.Fatal(err)
	}

	runs := func(what, why string) {
		t.Helper()
		if j.State != "done" || j.SCP.State != "failed" || j.SCP.Pending || !strings.HasPrefix(j.Detail, "cut over and started under the admin project; not yet placed in SCP: ") || !strings.Contains(j.Detail, why) {
			t.Fatalf("%s: %s %+v %q", what, j.State, j.SCP, j.Detail)
		}
		if err := m.Action(j.ID, "start-anyway", ""); err == nil {
			t.Fatalf("%s: started twice", what)
		}
	}
	if err := try(true); err == nil || state != "done" || !strings.HasPrefix(detail, "cut over and started; the new VM is handed over to tenant tenant-one") || second == "" {
		t.Fatalf("while a later one is tried: %v, %s %q, a second order: %q", err, state, detail, second)
	}
	runs("a later one refused", "insufficient quota for CPU")
	m.mu.Lock()
	j.SCP.State = "running"
	if !scpRestarted(j) {
		t.Error("a restart of the manager was not noticed")
	}
	m.mu.Unlock()
	runs("a later one cut by a restart", "the manager restarted during the hand-over")
	if err := try(false); err != nil || j.SCP.State != "done" || j.Detail != "cut over and started; handed over to tenant tenant-one" {
		t.Fatalf("a later one that SCP takes: %v %+v %q", err, j.SCP, j.Detail)
	}
}
