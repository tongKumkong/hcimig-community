package manager

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/transfer"
)

func scpRouteCall(t *testing.T, m *Manager, method, pool, body string) (int, map[string]interface{}) {
	t.Helper()
	r := httptest.NewRequest(method, "/api/connections/scp/scp/pools/"+pool+"/route", strings.NewReader(body))
	w := httptest.NewRecorder()
	m.hSCP(w, r, m.Conns["scp"], "scp/pools/"+pool+"/route")
	var out map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func poolView(t *testing.T, m *Manager, id string) scpPoolView {
	t.Helper()
	if _, err := m.scpReadInventory("scp", 0); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	inv := m.scpc.inventory("scp")
	for _, p := range inv.Pools {
		if p.ID == id {
			return m.scpPoolState(m.Conns["scp"], inv, p)
		}
	}
	t.Fatalf("no pool %s", id)
	return scpPoolView{}
}

// The SCP route: no HCI sign-in at all. An SCP destination of Pool-A is
// added from SCP's own lists; the pool is then ready through SCP; a job
// for a tenant gets that destination; the VM is made by the SCP driver,
// and the cutover switches it, hands it to the tenant onto its VPC subnet
// and starts it.
func TestSCPRouteWithoutHCI(t *testing.T) {
	f := scptest.New(t)
	m := scpManager(t, t.TempDir(), f)
	m.mu.Lock()
	m.Conns["scp"] = &Connection{Name: "scp", Kind: "scp", URL: f.URL(), User: scptest.AccessKey, password: scptest.SecretKey, Thumbprint: f.Fingerprint(), Auth: "keys"}
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()

	if v := poolView(t, m, scptest.PoolA); v.State != "needs-sign-in" || !strings.Contains(v.Text, "or add an SCP destination") {
		t.Fatalf("before: %+v", v)
	}
	code, ch := scpRouteCall(t, m, "GET", scptest.PoolA, "")
	if code != 200 || !strings.Contains(mustJSON(ch), `"copy-net"`) || !strings.Contains(mustJSON(ch), scptest.DatastoreA) || strings.Contains(mustJSON(ch), "one-switch") {
		t.Fatalf("choices %d %v", code, ch)
	}
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"nope"}`); code != 400 || !strings.Contains(mustJSON(out), "no classic network") {
		t.Fatalf("a wrong network: %d %v", code, out)
	}
	// A name another destination has is 409, as a rename to it.
	m.mu.Lock()
	m.Dests["taken"] = &Destination{Name: "taken", Driver: "hci"}
	m.mu.Unlock()
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net","name":"taken"}`); code != 409 || !strings.Contains(mustJSON(out), "there is a destination called taken already") {
		t.Fatalf("a name in use: %d %v", code, out)
	}
	m.mu.Lock()
	delete(m.Dests, "taken")
	m.mu.Unlock()
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net"}`); code != 200 || out["name"] != "scp-pool-a" {
		t.Fatalf("add: %d %v", code, out)
	}
	if code, _ := scpRouteCall(t, m, "GET", scptest.PoolV, ""); code != 400 {
		t.Fatal("a VMware pool offered as a route")
	}
	v := poolView(t, m, scptest.PoolA)
	if v.State != "ready" || v.Route != "scp" || !v.Target || len(v.SCPDests) != 1 || !strings.Contains(v.Text, "made through SCP") {
		t.Fatalf("after: %+v", v)
	}

	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: "Pool-A", Tenant: "tenant-one",
		Cards: []CardTarget{{Network: "one-vpc / one-subnet (192.168.77.0/24)"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if j.Destination != "scp-pool-a" {
		t.Fatalf("destination %q", j.Destination)
	}
	m.mu.Lock()
	drv, err := m.driverFor(j)
	spec := j.Spec
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("boot image")
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-test.iso", Size: int64(len(content)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil }}, nil
	})
	vm, err := drv.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.StartDest = "cutover", true
	j.VM = vm
	j.Passes = []Pass{{Final: true, Start: time.Now()}}
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
	m.mu.Unlock()
	s := f.Server(spec.Name)
	rec := f.Record(vm.ID)
	if j.State != "done" || j.SCP.State != "done" || !j.SCP.Allocated || s.Project != scptest.Tenant1 || s.CardNetwork != "vpc:sub-1" || s.Status != "running" {
		t.Fatalf("cutover: %q %q %+v %+v\n%s", j.State, j.Detail, j.SCP, s, jobLog(m, j))
	}
	for _, c := range rec["cdroms"].([]interface{}) {
		if loc := c.(map[string]interface{})["location"]; loc != "" {
			t.Fatalf("a CD drive still holds %v", loc)
		}
	}
	if rec["advance_param"].(map[string]interface{})["use_vblk"] != 1.0 || rec["_kernel"] != "linux" {
		t.Fatalf("after the switch: %v %v", rec["advance_param"], rec["_kernel"])
	}
	if len(f.Calls("GET /janus/20180725/servers?")) != 0 {
		t.Fatalf("the hand-over looked the VM up by name instead of its id: %v", f.Calls("GET /janus/20180725/servers?"))
	}
}

func mustJSON(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// The guest type set at the cutover is the system the adaptation found,
// not the source platform's label (VMware called a Windows Server 2022
// "Windows Server 2016" on the lab).
func TestSCPRouteGuestTypeFromAdaptation(t *testing.T) {
	f := scptest.New(t)
	m := scpManager(t, t.TempDir(), f)
	m.mu.Lock()
	m.Conns["scp"] = &Connection{Name: "scp", Kind: "scp", URL: f.URL(), User: scptest.AccessKey, password: scptest.SecretKey, Thumbprint: f.Fingerprint(), Auth: "keys"}
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net"}`); code != 200 {
		t.Fatalf("add: %d %v", code, out)
	}
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: "Pool-A"}})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.Spec.OS = "Microsoft Windows Server 2016 (64-bit)"
	drv, err := m.driverFor(j)
	spec := j.Spec
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("boot image")
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-test.iso", Size: int64(len(content)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil }}, nil
	})
	vm, err := drv.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.StartDest = "cutover", true
	j.VM = vm
	j.Passes = []Pass{{Final: true, Start: time.Now()}}
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT os=windows|Windows Server 2022 Standard|20348|ServerStandard\n[finalize] RESULT virtio=yes"}, "")
	m.mu.Unlock()
	rec := f.Record(vm.ID)
	if j.State != "done" || rec["_kernel"] != "windows" || rec["os_name"] != "server-2022" {
		t.Fatalf("%q: guest type %v %v\n%s", j.State, rec["_kernel"], rec["os_name"], jobLog(m, j))
	}
}

// An SCP destination is looked at through SCP when it is saved and on
// "Check again": sign-in, datastore, network, boot image. A network that
// is gone from SCP since blocks it, and no new VM is tried there until the
// check passes again.
func TestSCPDestinationIsChecked(t *testing.T) {
	f := scptest.New(t)
	m := scpManager(t, t.TempDir(), f)
	m.mu.Lock()
	m.Conns["scp"] = &Connection{Name: "scp", Kind: "scp", URL: f.URL(), User: scptest.AccessKey, password: scptest.SecretKey, Thumbprint: f.Fingerprint(), Auth: "keys"}
	m.mu.Unlock()
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net"}`); code != 200 || out["checking"] != true {
		t.Fatalf("add: %d %v", code, out)
	}
	// The save checks it in the background.
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.mu.Lock()
		d := m.Dests["scp-pool-a"]
		r, busy := d.Check, d.checking
		m.mu.Unlock()
		if r != nil && !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the saved destination was not checked")
		}
		time.Sleep(5 * time.Millisecond)
	}
	m.mu.Lock()
	r := m.Dests["scp-pool-a"].Check
	gate := m.gateDestination("scp-pool-a")
	m.mu.Unlock()
	if r.Kind != "scp-destination" || r.Verdict != "ok" || len(r.Checks) != 6 || gate != nil {
		t.Fatalf("report %+v, gate %v", r, gate)
	}
	// The room of the pool's cluster is a line of its own, as SCP reports it.
	if c := r.Get("scp-room"); c == nil || c.Status != "ok" || !strings.Contains(c.Detail, "cluster-a: 128 of 256 GB of memory free, CPU 25% busy") {
		t.Fatalf("room: %+v", c)
	}
	// Reading makes nothing: the test VM is the deep check's, and said so.
	if c := r.Get("scp-vm"); c == nil || c.Status != "skip" || !strings.Contains(c.Detail, "only the deep check makes a test VM") || r.Deep {
		t.Fatalf("the deep line of a read-only check: %+v", c)
	}
	if c := r.Get("scp-network"); c == nil || !strings.Contains(c.Detail, "copy-net") {
		t.Fatalf("networks: %+v", c)
	}
	// The deep check, when a person asks: a test VM is made through SCP
	// and deleted again; SCP has none of it afterwards.
	dr, err := m.checkDestination("scp-pool-a", true)
	if err != nil || !dr.Deep {
		t.Fatalf("deep: %v %+v", err, dr)
	}
	if c := dr.Get("scp-vm"); c == nil || c.Status == "skip" || !strings.Contains(c.Detail, "hcimig-check-") || dr.Leftover != "" {
		t.Fatalf("the deep line: %+v leftover %q", c, dr.Leftover)
	} else if c.Status == "ok" && (len(f.Calls("DELETE /janus/20180725/servers/")) != 1 || !strings.Contains(c.Detail, "deleted")) {
		t.Fatalf("made but not deleted: %+v, deletes %v", c, f.Calls("DELETE "))
	} else {
		t.Logf("deep line: %s: %s", c.Status, c.Detail)
	}
	// A read-only check afterwards is the report again (the test VM line
	// is "not tried" in it).
	if _, err := m.checkDestination("scp-pool-a", false); err != nil {
		t.Fatal(err)
	}
	// "Upload the boot image now" (the key renewal) works for an SCP
	// destination too: the image goes into SCP for the pool, and the
	// destination says so. It was refused ("cannot prepare a boot image").
	m.prepareImage("scp-pool-a")
	m.mu.Lock()
	img, line := m.Dests["scp-pool-a"].Image, m.Dests["scp-pool-a"].Check.Get("scp-image")
	m.mu.Unlock()
	if img == nil || strings.Contains(img.Detail, "cannot prepare a boot image") {
		t.Fatalf("the image was not prepared through SCP: %+v", img)
	}
	if img.State == "ready" {
		if !strings.Contains(img.Datastore, "resource pool") || line == nil || !strings.Contains(line.Detail, "is in SCP for resource pool") {
			t.Fatalf("ready, but not said: %+v line %+v", img, line)
		}
	} else if line == nil || line.Status != "warn" || line.Blocks != "" {
		// No boot image is built in this test set-up: said, never a block.
		t.Fatalf("a failed upload must be a warning on the SCP line: %+v line %+v", img, line)
	}
	m.mu.Lock()
	if gate := m.gateDestination("scp-pool-a"); gate != nil {
		t.Fatalf("the image line gates the destination: %v", gate)
	}
	m.mu.Unlock()
	// A cluster short of memory is a warning with what to do, never a block.
	f.SetClusterUse(scptest.PoolA, 250000, 20000)
	if wr, err := m.checkDestination("scp-pool-a", false); err != nil {
		t.Fatal(err)
	} else if c := wr.Get("scp-room"); c == nil || c.Status != "warn" || c.Blocks != "" || !strings.Contains(c.Detail, "12 GB of memory free") || !strings.Contains(c.Fix, "another pool") || wr.Verdict == "blocked" {
		t.Fatalf("a short cluster: verdict %s, %+v", wr.Verdict, c)
	}
	m.mu.Lock()
	if gate := m.gateDestination("scp-pool-a"); gate != nil {
		t.Fatalf("the room line gates the destination: %v", gate)
	}
	m.mu.Unlock()
	f.SetClusterUse(scptest.PoolA, 131072, 25000)
	// Its network is gone from SCP since (here: the destination names one
	// the pool does not have).
	m.mu.Lock()
	m.Dests["scp-pool-a"].Params["network"] = "gone-net"
	m.mu.Unlock()
	r, err = m.checkDestination("scp-pool-a", false)
	if err != nil {
		t.Fatal(err)
	}
	c := r.Get("scp-network")
	if r.Verdict != "blocked" || c == nil || c.Status != "fail" || !strings.Contains(c.Detail, `"gone-net"`) || c.Fix == "" || c.Blocks == "" {
		t.Fatalf("blocked report: verdict %s, %+v", r.Verdict, c)
	}
	m.mu.Lock()
	gate = m.gateDestination("scp-pool-a")
	m.mu.Unlock()
	if gate == nil || !strings.Contains(gate.Error(), "gone-net") || !strings.Contains(gate.Error(), "Check again") {
		t.Fatalf("gate: %v", gate)
	}
	// The key is lost: the sign-in line says so.
	m.mu.Lock()
	m.Conns["scp"].password = ""
	m.mu.Unlock()
	r, _ = m.checkDestination("scp-pool-a", false)
	if c := r.Get("signin"); r.Verdict != "blocked" || c == nil || c.Status != "fail" || !strings.Contains(c.Detail, "does not have its password any more") {
		t.Fatalf("locked: %+v", r)
	}
}

// The SCP route offers each datastore's storage policies and the ISO
// images already in SCP; a policy is saved only with its datastore, by
// its id with its name beside it; an image that is not there is refused.
func TestSCPRouteStoragePolicyAndImage(t *testing.T) {
	f := scptest.New(t)
	m := scpManager(t, t.TempDir(), f)
	m.mu.Lock()
	m.Conns["scp"] = &Connection{Name: "scp", Kind: "scp", URL: f.URL(), User: scptest.AccessKey, password: scptest.SecretKey, Thumbprint: f.Fingerprint(), Auth: "keys"}
	m.mu.Unlock()
	byHand := f.AddImage("hcimig-by-hand", scptest.PoolA)
	f.AddImage("hcimig-site-0011223344", scptest.PoolA) // one of a manager: never a choice
	f.AddImage("other-pool", scptest.PoolB)

	code, ch := scpRouteCall(t, m, "GET", scptest.PoolA, "")
	js := mustJSON(ch)
	if code != 200 || !strings.Contains(js, `"2_replica_high_performance"`) || !strings.Contains(js, scptest.PolicyFast) || !strings.Contains(js, `"default":true`) {
		t.Fatalf("policies in the choices: %d %s", code, js)
	}
	if !strings.Contains(js, `"hcimig-by-hand"`) || strings.Contains(js, "hcimig-site-0011223344") || strings.Contains(js, "other-pool") {
		t.Fatalf("images in the choices: %s", js)
	}
	// The external datastore has no policies listed.
	for _, d := range ch["datastores"].([]interface{}) {
		dm := d.(map[string]interface{})
		if dm["id"] == "san-lun-a" && dm["policies"] != nil {
			t.Fatalf("policies on an external datastore: %v", dm)
		}
	}
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net","storage_policy":"2_replica"}`); code != 400 || !strings.Contains(mustJSON(out), "chosen together with its datastore") {
		t.Fatalf("a policy without its datastore: %d %v", code, out)
	}
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net","storage":"`+scptest.DatastoreA+`","storage_policy":"gold"}`); code != 400 || !strings.Contains(mustJSON(out), `no storage policy \"gold\"`) {
		t.Fatalf("a policy the datastore does not have: %d %v", code, out)
	}
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net","image":"nope"}`); code != 400 || !strings.Contains(mustJSON(out), `no ISO image \"nope\"`) {
		t.Fatalf("an image that is not in SCP: %d %v", code, out)
	}
	body := `{"network":"copy-net","storage":"` + scptest.DatastoreA + `","storage_policy":"2_replica_high_performance","image":"hcimig-by-hand"}`
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, body); code != 200 {
		t.Fatalf("save: %d %v", code, out)
	}
	m.mu.Lock()
	p := m.Dests["scp-pool-a"].Params
	got := []string{p["storage_policy"], p["storage_policy_name"], p["image"], p["image_name"]}
	m.mu.Unlock()
	want := []string{scptest.PolicyFast, "2_replica_high_performance", byHand, "hcimig-by-hand"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("saved %v, want %v", got, want)
	}
	// Saved again without them: both are gone (the form's "SCP's default"
	// and "the manager uploads it").
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net","name":"scp-pool-a"}`); code != 200 {
		t.Fatalf("save again: %d %v", code, out)
	}
	m.mu.Lock()
	p = m.Dests["scp-pool-a"].Params
	m.mu.Unlock()
	if p["storage_policy"] != "" || p["image"] != "" {
		t.Fatalf("cleared choices stay: %v", p)
	}
	// An SCP that lists no policies: the route still reads.
	f.SetNoPolicyList(true)
	if code, ch := scpRouteCall(t, m, "GET", scptest.PoolA, ""); code != 200 || strings.Contains(mustJSON(ch), "2_replica") {
		t.Fatalf("without the policy list: %d %v", code, ch)
	}
}
