package manager

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/compat"
)

// ---------------------------------------------------------------------------
// A small HCI fake: sign-in and what a destination check and the boot
// image upload call (the hci package has the full one).

const hciPW = "Hci-Adm1n-pw-42"

type hciFake struct {
	srv     *httptest.Server
	key     *rsa.PrivateKey
	mu      sync.Mutex
	uploads map[string][]byte
	inits   int
	refuse  bool
}

func newHCIFake(t *testing.T) *hciFake {
	k, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	f := &hciFake{key: k, uploads: map[string][]byte{}}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *hciFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ok := func(v interface{}) {
		b, _ := json.Marshal(v)
		io.WriteString(w, `{"success":1,"data":`+string(b)+`}`)
	}
	no := func(msg string) {
		b, _ := json.Marshal(msg)
		io.WriteString(w, `{"success":0,"message":`+string(b)+`}`)
	}
	if !strings.HasPrefix(r.URL.Path, "/vapi/htmljs/") {
		r.ParseForm()
	}
	switch r.URL.Path {
	case "/vapi/json/public_key":
		ok(hex.EncodeToString(f.key.N.Bytes()))
	case "/vapi/json/access/srand", "/vapi/json/cluster/restore/upload_finish":
		ok(nil)
	case "/vapi/json/access/secret":
		ok(map[string]string{"secret": "s1"})
	case "/vapi/extjs/access/ticket":
		b, _ := hex.DecodeString(r.Form.Get("password"))
		pw, err := rsa.DecryptPKCS1v15(nil, f.key, b)
		if err != nil || string(pw) != hciPW+"s1" {
			no("Incorrect user name or password")
			return
		}
		ok(map[string]string{"CSRFPreventionToken": "csrf-x", "ticket": "tk-x"})
	case "/vapi/json/version":
		ok(map[string]string{"version": "6.12.0"})
	case "/vapi/extjs/vtpstorage/storagetree":
		ok([]map[string]interface{}{{"id": "store-1", "name": "DS1", "shared": 1, "free": float64(500 << 30), "status": 1, "nfstype": "vsnfs"}})
	case "/vapi/json/vapimain/storage_policy/policy_list":
		ok([]map[string]string{{"id": "p2", "name": "2_replica"}})
	case "/vapi/extjs/network/v1.0/evswitches":
		ok(map[string]interface{}{"evswitches": []map[string]string{{"id": "edge-1", "name": "DefaultEdge"}}})
	case "/vapi/extjs/network/v1.1/vlan-groups":
		ok(map[string]interface{}{"vlan_groups": []map[string]interface{}{{"id": "pg-1", "name": "DefaultGroup", "evs_id": "edge-1", "default": 1}}})
	case "/vapi/extjs/network/v1.0/assembly-line/vm-iface":
		ok(map[string]interface{}{"vm_links": []map[string]string{}})
	case "/vapi/json/vtpstorage/isolist":
		ok([]map[string]interface{}{{"access": 1, "store_name": "DS1", "isos": []map[string]string{}}})
	case "/vapi/extjs/cluster/gen_mac_addr":
		ok("FE:FC:FE:00:00:01")
	case "/vapi/extjs/cluster/restore/upload_init":
		f.mu.Lock()
		defer f.mu.Unlock()
		f.inits++
		if f.refuse {
			io.WriteString(w, "{\"success\":0,\"message\":\"\\u00011151msg1120no node can access the target location, check the storage networkdomain04perlproduct03HCI\"}")
			return
		}
		if _, there := f.uploads[r.Form.Get("fpath")]; there {
			no("The file already exists at the destination location. Please rename it.")
			return
		}
		ok(nil)
	case "/vapi/htmljs/cluster/restore/upload":
		mr, err := r.MultipartReader()
		if err != nil {
			no("not multipart")
			return
		}
		p, _ := mr.NextPart()
		b, _ := io.ReadAll(p)
		f.mu.Lock()
		f.uploads[r.URL.Query().Get("path")+p.FileName()] = b
		f.mu.Unlock()
		io.WriteString(w, `<pre>{"success":1,"data":"UPID:n:0:0:0:move:1:admin:"}</pre>`)
	case "/vapi/json/log/process":
		ok(map[string]interface{}{"process": 100})
	default:
		w.WriteHeader(404)
		no("no such call in the fake")
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func connCheck(m *Manager, name string) (*compat.Report, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.Conns[name]
	if c == nil {
		return nil, false
	}
	return c.Check, c.checking
}

func checkOf(r *compat.Report, id string) compat.Check {
	if c := r.Get(id); c != nil {
		return *c
	}
	return compat.Check{}
}

// ---------------------------------------------------------------------------

func TestVSphereCheckRunsWhenAdded(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	f := newESX(t)
	code, out := api(t, m, srv, "POST", "/api/connections", map[string]string{"kind": "vsphere", "name": "esx", "url": f.srv.URL, "user": "root", "password": esxPW})
	if code != 200 || out["checking"] != true {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "the check", func() bool { r, busy := connCheck(m, "esx"); return r != nil && !busy })
	r, _ := connCheck(m, "esx")
	if r.Kind != "vsphere" || r.Verdict != compat.Ready || r.Tested || r.Product != "VMware ESXi" || r.Version != "7.0.3" {
		t.Fatalf("%s tested=%v %s %s %+v", r.Verdict, r.Tested, r.Product, r.Version, r.Checks)
	}
	if checkOf(r, "signin").Status != compat.OK || checkOf(r, "version").Status != compat.Warn {
		t.Errorf("%+v", r.Checks)
	}
	// This old fake knows no HasPrivilegeOnEntity: skipped, never a crash.
	if c := checkOf(r, "priv-snapshot"); c.Status != compat.Skip {
		t.Errorf("%+v", c)
	}
	// The report is in the state, the check API and the trail; never the password.
	_, st := api(t, m, srv, "GET", "/api/state", nil)
	b, _ := json.Marshal(st)
	if !bytes.Contains(b, []byte(`"verdict":"ok"`)) || bytes.Contains(b, []byte(esxPW)) {
		t.Fatalf("state: %s", b)
	}
	code, got := api(t, m, srv, "GET", "/api/connections/esx/check", nil)
	if code != 200 || got["report"] == nil || got["checking"] != false {
		t.Fatalf("%d %v", code, got)
	}
	steps := map[string]bool{}
	for _, e := range m.tr.Recent(2000) {
		steps[e.Step] = true
		if strings.Contains(e.Msg+e.Err, esxPW) {
			t.Fatalf("password in the trail: %+v", e)
		}
	}
	for _, s := range []string{"check.vsphere.reach", "check.vsphere.signin", "check.vsphere.list-vms", "check"} {
		if !steps[s] {
			t.Errorf("no trail step %s", s)
		}
	}
	// Check again on demand (synchronous).
	code, got = api(t, m, srv, "POST", "/api/connections/esx/check", map[string]interface{}{})
	if code != 200 || got["report"].(map[string]interface{})["verdict"] != "ok" {
		t.Fatalf("%d %v", code, got)
	}
	// The diagnostics bundle has the checklist.
	tmp := t.TempDir()
	if _, err := m.prepareManagerBundle(tmp); err != nil {
		t.Fatal(err)
	}
	txt, _ := os.ReadFile(filepath.Join(tmp, "checks.txt"))
	if !strings.Contains(string(txt), "connection esx") || !strings.Contains(string(txt), "Sign in") || bytes.Contains(txt, []byte(esxPW)) {
		t.Fatalf("checks.txt: %s", txt)
	}
}

func TestFailedCheckRefusesWhatItBlocks(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	f := newESX(t)
	c := signIn(m, f)
	r := &compat.Report{Kind: "vsphere", Target: "esx", When: time.Now().UTC(), Checks: []compat.Check{
		{ID: "priv-read", Title: "Privilege: read disks", Status: compat.Fail, Needs: []string{compat.NeedRead},
			Detail: "missing on the VM vm-7: Datastore.Browse", Blocks: "no VM disk can be read", Fix: "give this account a role with Datastore.Browse"},
		{ID: "version", Title: "Product and version", Status: compat.Warn, Detail: "not tested with this version"}}}
	r.Finish()
	m.mu.Lock()
	c.Check = r
	m.mu.Unlock()
	code, out := api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-7", nil)
	e, _ := out["error"].(string)
	if code != 400 || !strings.Contains(e, "Privilege: read disks") || !strings.Contains(e, "Datastore.Browse") || !strings.Contains(e, "Check again") {
		t.Fatalf("%d %v", code, out)
	}
	// A warning alone never blocks; neither does a failure of something else.
	m.mu.Lock() // the writer may be saving the connection's check meanwhile
	r.Checks = r.Checks[1:]
	r.Set(compat.Check{ID: "priv-collector", Title: "Privilege: deploy a collector VM", Status: compat.Fail, Needs: []string{compat.NeedCollector}})
	m.mu.Unlock()
	if err := m.gateSource(c, "vm-7"); err != nil {
		t.Fatalf("not blocked by the collector privilege: %v", err)
	}
	// ... but deploying a collector is.
	code, out = api(t, m, srv, "POST", "/api/connections/esx/collector", map[string]string{})
	if code != 400 || !strings.Contains(out["error"].(string), "collector") {
		t.Fatalf("%d %v", code, out)
	}
}

func TestHypervHostSelfCheckAndLiveGate(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	m.hostListWait = 2 * time.Second
	n, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	withCheck := func(when time.Time, cpStatus string) json.RawMessage {
		var st collector.Status
		json.Unmarshal(hostStatus(time.Now()), &st)
		rep := &compat.Report{Kind: "hyperv", Target: "HV01", When: when, Product: "Windows Hyper-V", Checks: []compat.Check{
			{ID: "powershell", Title: "PowerShell answers", Status: compat.OK},
			{ID: "checkpoint", Title: "Checkpoints can be taken", Status: cpStatus, Needs: []string{compat.NeedLive},
				Blocks: "running VMs cannot be copied (a copy takes a checkpoint); VMs that are off still work", Fix: "run the host agent as administrator"}}}
		rep.Finish()
		st.Host.Check = rep
		b, _ := json.Marshal(st)
		return b
	}
	// The report the host agent made when it enrolled is stored.
	pollCmds(t, m, n, withCheck(time.Now().UTC(), compat.Fail))
	r, _ := connCheck(m, "HV01")
	if r == nil || r.Verdict != compat.Limited {
		t.Fatalf("%+v", r)
	}
	// A running VM is refused with the check's sentence; a VM that is off is not.
	code, out := api(t, m, srv, "POST", "/api/connections/HV01/attach?vm=6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a&name=erp-hv", nil)
	if code != 400 || !strings.Contains(out["error"].(string), "Checkpoints can be taken") {
		t.Fatalf("%d %v", code, out)
	}
	if code, out := api(t, m, srv, "POST", "/api/connections/HV01/attach?vm=11111111-2222-3333-4444-555555555555&name=old-app", nil); code != 200 {
		t.Fatalf("a VM that is off must be allowed: %d %v", code, out)
	}
	// Check again: the host is asked and its fresh answer returned.
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			for _, c := range pollCmds(t, m, n, nil) {
				if c.Cmd == "check" {
					pollCmds(t, m, n, withCheck(time.Now().UTC().Add(time.Second), compat.OK))
					return
				}
			}
		}
	}()
	code, out = api(t, m, srv, "POST", "/api/connections/HV01/check", nil)
	rep, _ := out["report"].(map[string]interface{})
	if code != 200 || rep["verdict"] != "ok" {
		t.Fatalf("%d %v", code, out)
	}
}

// The lab, 2026-12-11: ctl check printed the report of two hours before as
// the answer. The manager says when it asked (ctl check prints only a
// report made after that), and an operator's clean-up of reference points
// left over on the host is passed to the host agent with the check.
func TestHypervCheckSaysWhenAskedAndPassesTheCleanUp(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	m.hostListWait = 300 * time.Millisecond
	n, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	var st collector.Status
	json.Unmarshal(hostStatus(time.Now()), &st)
	old := time.Now().UTC().Add(-2 * time.Hour)
	st.Host.Check = &compat.Report{Kind: "hyperv", Target: "HV01", When: old, Checks: []compat.Check{{ID: "powershell", Title: "PowerShell answers", Status: compat.OK}}}
	st.Host.Check.Finish()
	b, _ := json.Marshal(st)
	pollCmds(t, m, n, b)
	before := time.Now().UTC()
	code, out := api(t, m, srv, "POST", "/api/connections/HV01/check", map[string]interface{}{"remove_left_over": true})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	asked, err := time.Parse(time.RFC3339Nano, fmt.Sprint(out["asked"]))
	rep, _ := out["report"].(map[string]interface{})
	when, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(rep["when"]))
	if err != nil || asked.Before(before.Add(-time.Second)) || !when.Before(asked) {
		t.Fatalf("asked %v (%v), report of %v", out["asked"], err, rep["when"])
	}
	var got *Command
	for _, c := range pollCmds(t, m, n, nil) {
		if c.Cmd == "check" {
			c := c
			got = &c
		}
	}
	if got == nil || got.Options["remove_left_over"] != "1" {
		t.Fatalf("the host agent was not asked to remove what is left over: %+v", got)
	}
	if v, told := got.Options["copying"]; !told || v != "" {
		t.Fatalf("the host agent was not told that nothing copies now: %+v", got)
	}
	// The host's answer says what it removed: one line in the record for
	// the connection, each point named, once.
	st.Host.Check = &compat.Report{Kind: "hyperv", Target: "HV01", When: time.Now().UTC(), Checks: []compat.Check{{ID: "powershell", Title: "PowerShell answers", Status: compat.OK},
		{ID: "left-over-removed", Title: "Reference points left over from an earlier copy or job, removed on request", Status: compat.OK,
			Detail: "1 removed: hcimig-job-a-20261206T092537Z on VM erp-hv (job job-a)"},
		{ID: "left-checkpoints-removed", Title: "Checkpoints left by an earlier copy, removed on request", Status: compat.OK, Detail: "1 removed, Hyper-V merges the files now"}}}
	st.Host.Check.Finish()
	b, _ = json.Marshal(st)
	pollCmds(t, m, n, b)
	pollCmds(t, m, n, b)
	lines, cps := 0, 0
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "check" && strings.Contains(e.Msg, "connection HV01: reference points left over from an earlier copy or job, removed on request: 1 removed: hcimig-job-a-20261206T092537Z on VM erp-hv (job job-a)") {
			lines++
		}
		if e.Step == "check" && strings.Contains(e.Msg, "connection HV01: checkpoints left by an earlier copy, removed on request: 1 removed") {
			cps++
		}
	}
	if lines != 1 || cps != 1 {
		t.Fatalf("the clean-up's result is in the record %d times", lines)
	}
	// A plain check does not ask for the clean-up.
	code, out = api(t, m, srv, "POST", "/api/connections/HV01/check", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	for _, c := range pollCmds(t, m, n, nil) {
		if c.Cmd == "check" && c.Options["remove_left_over"] != "" {
			t.Fatalf("a plain check asked for the clean-up: %+v", c)
		}
	}
}

func TestCollectorReachIsPartOfTheCheck(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	f := newESX(t)
	c := signIn(m, f)
	n, err := m.register(&RegisterReq{Kind: "collector", Name: "col-1", Version: "test"}, "10.2.0.9")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	c.Collector = &Collector{Name: "col-1", State: "ready", NodeID: n.ID}
	m.mu.Unlock()
	r, err := m.checkConnection("esx", false, checkOpts{})
	if err != nil || checkOf(r, "collector-reach").Status != compat.Running {
		t.Fatalf("%v %+v", err, r)
	}
	st, _ := json.Marshal(collector.Status{Collector: true, VMs: []collector.VMStatus{}, Reach: []collector.Reach{{URL: f.srv.URL, At: time.Now().UTC().Add(time.Second),
		Check: compat.Check{ID: "collector-reach", Title: "The collector reaches the vSphere server", Status: compat.Fail, Detail: "dial tcp: i/o timeout",
			Needs: []string{compat.NeedCollector}}}, {URL: f.srv.URL, At: time.Now().UTC().Add(time.Second),
		Check: compat.Check{ID: "nfc-port", Title: "Reach the ESXi hosts on TCP port 902", Status: compat.OK, Detail: "from the collector"}}}})
	cmds := pollCmds(t, m, n, st)
	asked := false
	for _, cm := range cmds {
		if cm.Cmd == "check" && cm.CheckURL == f.srv.URL {
			asked = true
		}
	}
	if !asked {
		t.Fatalf("collector not asked: %+v", cmds)
	}
	r, _ = connCheck(m, "esx")
	if ck := checkOf(r, "collector-reach"); ck.Status != compat.Fail || r.Verdict != compat.Limited || r.Blocking(compat.NeedCollector) == nil {
		t.Fatalf("%s %+v", r.Verdict, ck)
	}
	// It reads the VMs, so its look at the hosts is the one that counts.
	if ck := checkOf(r, "nfc-port"); ck.Detail != "from the collector" {
		t.Fatalf("%+v", ck)
	}
}

func hciManager(t *testing.T) (*Manager, *httptest.Server, *hciFake) {
	m, srv := collectorManager(t, t.TempDir())
	f := newHCIFake(t)
	code, out := api(t, m, srv, "POST", "/api/connections", map[string]string{"kind": "hci", "name": "hci1", "url": f.srv.URL, "user": "admin", "password": hciPW})
	if code != 200 || !strings.Contains(out["about"].(string), "6.12.0") {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "the HCI check", func() bool { r, busy := connCheck(m, "hci1"); return r != nil && !busy })
	return m, srv, f
}

func destState(m *Manager, name string) (*compat.Report, *ImageState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.Dests[name]
	if d == nil {
		return nil, nil
	}
	var img *ImageState
	if d.Image != nil {
		x := *d.Image
		img = &x
	}
	return d.Check, img
}

func TestDestinationCheckPreparesBootImage(t *testing.T) {
	m, srv, f := hciManager(t)
	if r, _ := connCheck(m, "hci1"); r.Verdict != compat.Ready || !r.Tested {
		t.Fatalf("%+v", r)
	}
	code, out := api(t, m, srv, "POST", "/api/destinations", map[string]interface{}{"name": "to-hci", "driver": "hci",
		"params": map[string]string{"connection": "hci1", "storage": "DS1", "network": "DefaultEdge"}})
	if code != 200 || out["checking"] != true {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "the boot image", func() bool { _, img := destState(m, "to-hci"); return img != nil && img.State != "preparing" })
	r, img := destState(m, "to-hci")
	if img.State != "ready" || img.Result != "uploaded" || r.Verdict != compat.Ready || checkOf(r, "boot-image").Status != compat.OK {
		t.Fatalf("%+v %+v", img, r)
	}
	f.mu.Lock()
	var iso []byte
	for k, v := range f.uploads {
		if strings.HasPrefix(k, "/store-1/iso/hcimig-site-") {
			iso = v
		}
	}
	f.mu.Unlock()
	base, _ := os.ReadFile(filepath.Join(m.cfg.DistDir, "hcimig-boot.iso"))
	si, _ := m.siteImage()
	rc, _ := si.Open()
	want, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Contains(want, []byte(rkey(m))) {
		t.Fatal("the destination image does not carry the new VMs' key")
	}
	if len(iso) != len(base) || !bytes.Equal(iso, want) {
		t.Fatalf("uploaded %d bytes, base %d; equal to SiteISO: %v", len(iso), len(base), bytes.Equal(iso, want))
	}
	// Checking again does not upload again.
	code, out = api(t, m, srv, "POST", "/api/destinations/to-hci/check", map[string]interface{}{})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "the boot image", func() bool { _, img := destState(m, "to-hci"); return img != nil && img.State != "preparing" })
	if _, img := destState(m, "to-hci"); img.State != "ready" || img.Result != "present" || len(f.uploads) != 1 {
		t.Fatalf("%+v uploads=%d", img, len(f.uploads))
	}
	code, out = api(t, m, srv, "GET", "/api/destinations/to-hci/check", nil)
	if code != 200 || out["report"] == nil || out["image"] == nil {
		t.Fatalf("%d %v", code, out)
	}
	m.mu.Lock()
	err := m.gateDestination("to-hci")
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDestinationBlockedWhenImageRefused(t *testing.T) {
	m, srv, f := hciManager(t)
	f.refuse = true
	api(t, m, srv, "POST", "/api/destinations", map[string]interface{}{"name": "to-hci", "driver": "hci",
		"params": map[string]string{"connection": "hci1", "storage": "DS1", "network": "DefaultEdge"}})
	waitFor(t, "the boot image", func() bool { _, img := destState(m, "to-hci"); return img != nil && img.State != "preparing" })
	r, img := destState(m, "to-hci")
	bi := checkOf(r, "boot-image")
	if img.State != "failed" || r.Verdict != compat.Blocked || bi.Status != compat.Fail || !strings.Contains(bi.Detail, "no node can access") || bi.Fix == "" {
		t.Fatalf("%+v %s %+v", img, r.Verdict, bi)
	}
	m.mu.Lock()
	err := m.gateDestination("to-hci")
	m.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "Boot image on the datastore") {
		t.Fatalf("job not refused: %v", err)
	}
	// A destination naming a datastore that does not exist is blocked too,
	// without trying the image.
	api(t, m, srv, "POST", "/api/destinations", map[string]interface{}{"name": "bad", "driver": "hci",
		"params": map[string]string{"connection": "hci1", "storage": "DS9", "network": "DefaultEdge"}})
	waitFor(t, "the check", func() bool { r, _ := destState(m, "bad"); return r != nil })
	r, _ = destState(m, "bad")
	if r.Verdict != compat.Blocked || checkOf(r, "datastores").Status != compat.Fail || checkOf(r, "boot-image").Status != compat.Skip {
		t.Fatalf("%+v", r)
	}
	if b, _ := json.Marshal(r); bytes.Contains(b, []byte(hciPW)) {
		t.Fatal("password in the report")
	}
}

// A Hyper-V host whose clock is behind the manager's: its answer to a check
// carries the host's time, which is before the manager's time of the
// request. The manager goes by when IT took the report in, hands the fresh
// report back at once (not after the whole wait), and says that time
// ("got") so that ctl check does not wait for a report "made after" the
// request by the host's clock, which never comes.
func TestHypervCheckWithAHostClockBehind(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	m.hostListWait = 5 * time.Second
	n, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	behind := func() time.Time { return time.Now().UTC().Add(-5 * time.Minute) }
	withCheck := func(when time.Time, detail string) json.RawMessage {
		var st collector.Status
		json.Unmarshal(hostStatus(time.Now()), &st)
		rep := &compat.Report{Kind: "hyperv", Target: "HV01", When: when, Product: "Windows Hyper-V", Checks: []compat.Check{
			{ID: "powershell", Title: "PowerShell answers", Status: compat.OK, Detail: detail}}}
		rep.Finish()
		st.Host.Check = rep
		b, _ := json.Marshal(st)
		return b
	}
	first := behind()
	pollCmds(t, m, n, withCheck(first, "first"))
	if r, _ := connCheck(m, "HV01"); r == nil || r.Got == nil {
		t.Fatalf("the report taken in carries no time of the manager's own: %+v", r)
	}
	// The same report sent again with the next status is not a new one.
	m.mu.Lock()
	got0 := *m.Conns["HV01"].Check.Got
	m.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	pollCmds(t, m, n, withCheck(first, "first"))
	m.mu.Lock()
	if g := m.Conns["HV01"].Check.Got; g == nil || !g.Equal(got0) {
		m.mu.Unlock()
		t.Fatalf("the same report was taken as a new one: %v then %v", got0, g)
	}
	m.mu.Unlock()
	go func() {
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			for _, c := range pollCmds(t, m, n, nil) {
				if c.Cmd == "check" {
					pollCmds(t, m, n, withCheck(behind(), "second"))
					return
				}
			}
		}
	}()
	t0 := time.Now()
	code, out := api(t, m, srv, "POST", "/api/connections/HV01/check", nil)
	took := time.Since(t0)
	rep, _ := out["report"].(map[string]interface{})
	if code != 200 || rep == nil {
		t.Fatalf("%d %v", code, out)
	}
	cs, _ := rep["checks"].([]interface{})
	if len(cs) == 0 || cs[0].(map[string]interface{})["detail"] != "second" {
		t.Fatalf("not the fresh report: %v", rep)
	}
	if took > 3*time.Second {
		t.Fatalf("the fresh answer was there, and the request still waited %s", took)
	}
	asked, err1 := time.Parse(time.RFC3339Nano, out["asked"].(string))
	got, err2 := time.Parse(time.RFC3339Nano, fmt.Sprint(rep["got"]))
	when, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(rep["when"]))
	if err1 != nil || err2 != nil || got.Before(asked) {
		t.Fatalf("got %v is not after asked %v (%v %v)", rep["got"], out["asked"], err1, err2)
	}
	if !when.Before(asked) {
		t.Fatalf("the test's host clock is not behind: when %v asked %v", when, asked)
	}
}

// Where only VMs that are off can be read, each VM that is added is looked up in the list of
// the platform: a hundred added in one order are looked up in one list, and one that was
// switched off after that list was made is not refused.
func TestTheLiveGateReadsOneListForMany(t *testing.T) {
	m, _ := testManager(t)
	var calls int32
	var rows []vmRow
	for i := 0; i < 200; i++ {
		rows = append(rows, vmRow{Ref: fmt.Sprintf("vm-%d", i), Name: fmt.Sprintf("srv-%d", i), Power: map[bool]string{true: "poweredOn", false: "poweredOff"}[i >= 100]})
	}
	connKinds["gate-test"] = listKind{rows: &rows, calls: &calls}
	defer delete(connKinds, "gate-test")
	r := &compat.Report{Kind: "vsphere", Checks: []compat.Check{{ID: "licence", Title: "Licence", Status: compat.Fail, Needs: []string{compat.NeedLive}, Detail: "a free licence"}}}
	r.Finish()
	c := &Connection{Name: "esx", Kind: "gate-test", Check: r}
	refused := 0
	for i := range rows {
		if m.gateSource(c, rows[i].Ref) != nil {
			refused++
		}
	}
	if refused != 100 || calls != 1 {
		t.Errorf("%d of the 100 that run were refused, by %d lists", refused, calls)
	}
	rows[150].Power = "poweredOff"
	m.lists.mu.Lock()
	m.lists.m["esx"].At = time.Now().Add(-30 * time.Second)
	m.lists.mu.Unlock()
	if err := m.gateSource(c, "vm-150"); err != nil || calls != 2 {
		t.Errorf("switched off since the list was made: %v, %d lists", err, calls)
	}
}
