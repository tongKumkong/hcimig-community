package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// hciVMs extends the HCI fake of check_test.go with VMs that keep their
// state, behaving as the driver's comments say HCI 6.12 does:
//   - config answers every setting, disks with the details HCI adds
//     (dropped again by edit), and a digest that changes with every save;
//   - edit refuses a save without the current digest or the VM's name, and
//     takes every setting it is sent (so values edit defaults do change the
//     VM: that is what hcimig must avoid);
//   - edit and power answer with a task (UPID) that is finished at once;
//   - vm_status says running or stopped.
//
// The VM list (/vapi/extjs/cluster/vms) answers the shape hcimig assumes;
// it was not recorded from a real HCI.
type hciVMs struct {
	*hciFake
	mu    sync.Mutex
	vms   map[string]map[string]interface{}
	power map[string]string
	calls []string // "edit 101", "start 101", ...
	// Failure injection.
	failStart   bool
	failEdit    func(n int) bool // the n-th edit (from 1) fails
	edits       int
	listMissing bool
	cfgReads    int // GET .../config: one per VM whose configuration was read
}

func (f *hciVMs) configReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cfgReads
}

func newHCIVMs(t *testing.T, base *hciFake) *hciVMs {
	f := &hciVMs{hciFake: base, vms: map[string]map[string]interface{}{}, power: map[string]string{}}
	base.srv.Config.Handler = f
	return f
}

func (f *hciVMs) addVM(id, name, mac, power string, cd bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg := map[string]interface{}{"name": name, "ostype": "ws2264", "cfgstorage": "store-1", "boot": "cd", "bootdisk": "ide0",
		"sockets": float64(1), "cores": float64(2), "memory": float64(4096), "uefi_bios": float64(0), "keyboard": "en-us", "splash_time": "5",
		"digest": "d1", "version": float64(3), "onboot": float64(0),
		"ide0":           "store-1:" + id + "/vm-disk-1.qcow2,cache=directsync,format=qcow2,size=40G,hci_detail=read-only",
		"net0":           "e1000=" + mac + ",bridgename=edge-1,connect=on",
		"disks_filename": map[string]interface{}{"ide0": "vm-disk-1.qcow2"}}
	if cd {
		cfg["ide2"] = "none,media=cdrom"
	}
	f.vms[id] = cfg
	f.power[id] = power
}

func (f *hciVMs) vm(id string) (map[string]string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for k, v := range f.vms[id] {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out, f.power[id]
}

func (f *hciVMs) callsFor(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasSuffix(c, " "+id) {
			out = append(out, c)
		}
	}
	return out
}

func (f *hciVMs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ok := func(v interface{}) {
		b, _ := json.Marshal(v)
		io.WriteString(w, `{"success":1,"data":`+string(b)+`}`)
	}
	no := func(msg string) {
		b, _ := json.Marshal(msg)
		io.WriteString(w, `{"success":0,"message":`+string(b)+`}`)
	}
	p := r.URL.Path
	if p == "/vapi/extjs/cluster/vms" {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.listMissing {
			w.WriteHeader(404)
			no("no such call")
			return
		}
		var out []map[string]interface{}
		for id, c := range f.vms {
			out = append(out, map[string]interface{}{"vmid": id, "name": c["name"], "status": f.power[id], "vmtype": "vm",
				"each_disk": map[string]interface{}{"ide0": map[string]interface{}{}, "total": map[string]interface{}{}}})
		}
		ok(out)
		return
	}
	const pre = "/vapi/extjs/cluster/vm/"
	const preJ = "/vapi/json/cluster/vm/"
	var id, rest string
	switch {
	case strings.HasPrefix(p, pre):
		id, rest = splitVM(p[len(pre):])
	case strings.HasPrefix(p, preJ):
		id, rest = splitVM(p[len(preJ):])
	default:
		f.hciFake.ServeHTTP(w, r)
		return
	}
	r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg := f.vms[id]
	if cfg == nil {
		no("VM does not exist")
		return
	}
	switch {
	case rest == "config" && r.Method == "GET":
		f.cfgReads++
		ok(cfg)
	case rest == "vm_status" && r.Method == "GET":
		ok(map[string]string{"status": f.power[id]})
	case rest == "status/start" && r.Method == "POST":
		f.calls = append(f.calls, "start "+id)
		if f.failStart {
			no("not enough memory on the host")
			return
		}
		f.power[id] = "running"
		ok("UPID:n:0:0:0:qmstart:" + id + ":admin:")
	case rest == "status/stop" && r.Method == "POST":
		f.calls = append(f.calls, "stop "+id)
		f.power[id] = "stopped"
		ok("UPID:n:0:0:0:qmstop:" + id + ":admin:")
	case rest == "edit" && r.Method == "PUT":
		f.calls = append(f.calls, "edit "+id)
		f.edits++
		if f.failEdit != nil && f.failEdit(f.edits) {
			no("the VM is locked by another task")
			return
		}
		if r.Form.Get("digest") != cfg["digest"] || r.Form.Get("name") == "" {
			no("configuration file has been modified by another user, please refresh")
			return
		}
		for k, v := range r.Form {
			switch {
			case k == "digest" || k == "version" || strings.HasPrefix(k, "ip_") || strings.HasPrefix(k, "ip6_") || k == "disks_filename" || k == "disk_policies":
			case k == "set_net" || k == "osname" || k == "set_hostname":
				// Write-only: HCI does not report these back.
			default:
				if old, isNum := cfg[k].(float64); isNum {
					var n float64
					fmt.Sscan(v[0], &n)
					if n != old {
						cfg[k] = n
					}
					continue
				}
				if old, isStr := cfg[k].(string); isStr && strings.Contains(old, "hci_detail=") && strings.HasPrefix(old, v[0]) {
					continue // the same disk; HCI keeps its details
				}
				cfg[k] = v[0]
			}
		}
		cfg["digest"] = fmt.Sprintf("d%d", f.edits+1)
		ok("UPID:n:0:0:0:qmset:" + id + ":admin:")
	default:
		w.WriteHeader(404)
		no("no such VM call in the fake")
	}
}

func splitVM(s string) (string, string) {
	i := strings.Index(s, "/")
	if i < 0 {
		return s, ""
	}
	return s[:i], s[i+1:]
}

const (
	macWeb  = "fe:fc:fe:10:01:01"
	macDB   = "fe:fc:fe:10:01:02"
	macMgr  = "fe:fc:fe:10:01:99"
	macNoCD = "fe:fc:fe:10:01:04"
)

// hciSourceSetup: a manager signed in to the fake HCI with four VMs:
// 101 web01 (powered off, CD drive), 102 db01 (running), 103 the manager's
// own VM, 104 nocd (powered off, no CD drive).
func hciSourceSetup(t *testing.T) (*Manager, *httptest.Server, *hciVMs) {
	t.Helper()
	old := localMACs
	localMACs = func() []string { return []string{macMgr} }
	oldPW := hciPowerWait
	hciPowerWait = 10 * time.Second
	t.Cleanup(func() { localMACs, hciPowerWait = old, oldPW })
	m, srv, base := hciManager(t)
	f := newHCIVMs(t, base)
	f.addVM("101", "web01", strings.ToUpper(macWeb), "stopped", true)
	f.addVM("102", "db01", strings.ToUpper(macDB), "running", true)
	f.addVM("103", "hcimig-manager", strings.ToUpper(macMgr), "running", true)
	f.addVM("104", "nocd", strings.ToUpper(macNoCD), "stopped", false)
	return m, srv, f
}

func hsRecord(m *Manager, vmid string) HCISource { return hsRecordNewest(m, vmid) }

func hsBusy(m *Manager, vmid string) bool { return hsRecordNewest(m, vmid).busy }

// rkey: the new VMs' key the manager puts in its destination image.
func rkey(m *Manager) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.receiverKey().Key
}

func askRole(t *testing.T, srv *httptest.Server, cred string, macs ...string) (int, RoleAnswer) {
	t.Helper()
	b, _ := json.Marshal(RoleReq{MACs: macs})
	req, _ := http.NewRequest("POST", srv.URL+"/api/node/role", bytes.NewReader(b))
	req.Header.Set("X-Hcimig-Enroll", cred)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var a RoleAnswer
	json.NewDecoder(r.Body).Decode(&a)
	return r.StatusCode, a
}

// bootSource: a machine started from the boot image enrols as a source.
// The VM of an HCI source record enrols with the code the manager gave it
// (sourceCode; the test makes that code here, so it does not depend on
// whether it asked /api/node/role before); any other machine as before.
func bootSource(t *testing.T, m *Manager, name string, macs ...string) *Node {
	t.Helper()
	cred := ""
	m.mu.Lock()
	if s := m.hciSourceByMAC(lowerAll(macs)); s != nil {
		code, jc, err := m.makeCodeLocked("hci-source", "HCI source "+s.Name, 24, 1, true)
		if err != nil {
			m.mu.Unlock()
			t.Fatal(err)
		}
		now := time.Now().UTC()
		s.CodeAt, s.CodeID, cred = &now, jc.ID, code
	}
	m.mu.Unlock()
	req := &RegisterReq{Kind: "agent", Name: name, Version: "test", MACs: macs,
		Machine: &inventory.Machine{Hostname: name, BootImage: true, Disks: []inventory.Disk{{Name: "sda", Size: 40 << 30}}}}
	var n *Node
	var err error
	if cred != "" {
		n, err = m.registerWith(req, "10.0.0.5:1", cred, false)
	} else {
		n, err = m.register(req, "10.0.0.5:1")
	}
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// An HCI VM read from the boot image: whether it has a TPM is its own
// setting (tpm_enabled), also when the image saw none.
func TestHCISourceTPMFromItsSetting(t *testing.T) {
	m, _, _ := hciSourceSetup(t)
	for _, c := range []struct{ setting, want string }{{"1", "2.0"}, {"0", "none"}, {"", ""}} {
		m.mu.Lock()
		m.HCISources = map[string]*HCISource{"r1": {ID: "r1", Conn: "hci1", VMID: "101", Name: "web01", MACs: []string{macWeb},
			State: hsStarting, Settings: map[string]string{"tpm_enabled": c.setting}, Created: time.Now()}}
		m.mu.Unlock()
		n := bootSource(t, m, "web01-"+c.setting, macWeb)
		m.mu.Lock()
		got := n.Machine.TPM
		m.mu.Unlock()
		if got != c.want {
			t.Errorf("tpm_enabled %q: TPM %q, want %q", c.setting, got, c.want)
		}
		m.mu.Lock()
		delete(m.Nodes, n.ID)
		m.mu.Unlock()
	}
}

func TestHCISourceWholePath(t *testing.T) {
	m, srv, f := hciSourceSetup(t)

	// The list comes from ONE call to the HCI: no VM's configuration is
	// read for it. The running VM is there but cannot be added; what only
	// the configuration knows (no CD drive, the manager's own VM by its
	// MAC address) is refused when the VM is added, below.
	before := f.configReads()
	code, out := api(t, m, srv, "GET", "/api/connections/hci1/vms", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	rows := map[string]map[string]interface{}{}
	for _, x := range out["vms"].([]interface{}) {
		r := x.(map[string]interface{})
		rows[r["ref"].(string)] = r
	}
	if n := f.configReads() - before; n != 0 {
		t.Fatalf("the list read %d VM configurations; it must come from the list call alone", n)
	}
	if rows["101"] == nil || rows["101"]["blocked"] != nil || rows["101"]["power"] != "poweredOff" || rows["101"]["disks"] != float64(1) {
		t.Fatalf("list: %v", rows)
	}
	if rows["102"]["blocked"] != "hs.blk.running" || rows["104"] == nil || rows["104"]["blocked"] != nil {
		t.Fatalf("list: %v %v", rows["102"], rows["104"])
	}
	// Refused: running, no CD, the manager's own VM, not a number.
	for vm, want := range map[string]string{"102": "Shut it down", "104": "no CD/DVD drive", "103": "this manager runs in", "../101": "by its ID"} {
		code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm="+url.QueryEscape(vm), nil)
		if code == 200 || !strings.Contains(fmt.Sprint(out["error"]), want) {
			t.Errorf("attach %s: %d %v", vm, code, out)
		}
	}

	// Add web01: image uploaded, CD drive and boot order changed, started.
	code, out = api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101&name=web01", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "web01 started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
	s := hsRecord(m, "101")
	cfg, power := f.vm("101")
	img := dest.SiteImage()
	if img == nil {
		t.Fatal("no site image")
	}
	si, _ := img()
	if power != "running" || cfg["boot"] != "dc" || cfg["ide2"] != "store-1:iso/"+si.Name+",media=cdrom" {
		t.Fatalf("VM after add: %s %v", power, cfg)
	}
	if cfg["keyboard"] != "en-us" || cfg["splash_time"] != "5" || !strings.Contains(cfg["ide0"], "hci_detail") {
		t.Fatalf("other settings changed: %v", cfg)
	}
	if s.Orig != (HCIVMState{Power: "stopped", CDSlot: "ide2", CD: "none,media=cdrom", Boot: "cd", MemoryMB: 4096}) || len(s.Changes) != 3 || len(s.Notes) != 0 {
		t.Fatalf("record: %+v", s)
	}
	for _, c := range s.Changes {
		if c.State != "done" {
			t.Fatalf("change: %+v", c)
		}
	}
	// Nothing was done to the other VMs.
	for _, id := range []string{"102", "103", "104"} {
		if c := f.callsFor(id); len(c) != 0 {
			t.Fatalf("VM %s was touched: %v", id, c)
		}
	}
	// It appears on the connection's card as added.
	_, st := api(t, m, srv, "GET", "/api/state", nil)
	b, _ := json.Marshal(st)
	if !bytes.Contains(b, []byte(`"hci_source":"`+s.ID+`"`)) || !bytes.Contains(b, []byte(`"hci_sources":[{`)) || bytes.Contains(b, []byte(hciPW)) {
		t.Fatalf("state: %s", b)
	}
	// Adding it again is refused.
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "already added") {
		t.Fatalf("%d %v", code, out)
	}

	// The image asks what it is: source for web01, receiver for anything else.
	if code, a := askRole(t, srv, rkey(m), macWeb); code != 200 || a.Role != "source" || a.Name != "web01" {
		t.Fatalf("%d %+v", code, a)
	}
	if code, a := askRole(t, srv, rkey(m), "fe:fc:fe:77:77:77"); code != 200 || a.Role != "receiver" {
		t.Fatalf("%d %+v", code, a)
	}

	// It reports in as a source and is bound to the record.
	n := bootSource(t, m, "web01", macWeb)
	s = hsRecord(m, "101")
	if s.State != hsReported || s.NodeID != n.ID {
		t.Fatalf("%+v", s)
	}
	// The source cannot be removed... (a migration that is not finished)
	m.mu.Lock()
	j := &Job{ID: "j-web", Name: "web01", SourceNode: n.ID, State: "syncing"}
	m.Jobs[j.ID] = j
	m.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "not finished") {
		t.Fatalf("%d %v", code, out)
	}
	// A receiver with web01's MAC address is never bound or used.
	rn, err := m.register(&RegisterReq{Kind: "receiver", Name: "web01", MACs: []string{macWeb}, DiskMB: []int64{40960}}, "10.0.0.5:2")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	bound := rn.JobID
	m.mu.Unlock()
	if bound != "" {
		t.Fatalf("source VM bound as a receiver to %s", bound)
	}

	// The migration is done: the tick puts the VM back.
	m.mu.Lock()
	j.State = "done"
	m.hciSourceTick()
	m.mu.Unlock()
	waitFor(t, "web01 put back", func() bool { return hsRecord(m, "101").State == hsRestored })
	cfg, power = f.vm("101")
	if power != "stopped" || cfg["boot"] != "cd" || cfg["ide2"] != "none,media=cdrom" || cfg["keyboard"] != "en-us" || cfg["splash_time"] != "5" {
		t.Fatalf("VM after put back: %s %v", power, cfg)
	}
	s = hsRecord(m, "101")
	for _, c := range s.Changes {
		if c.State != "restored" {
			t.Fatalf("change not put back: %+v", c)
		}
	}
	if !strings.Contains(s.Detail, "powered off again") || !strings.Contains(s.Detail, "CD drive ide2 back to empty") || !strings.Contains(s.Detail, "disk first") ||
		!strings.Contains(s.Why, "finished") {
		t.Fatalf("%+v", s)
	}
	// Once put back, it is held: the image does nothing on it.
	if _, a := askRole(t, srv, rkey(m), macWeb); a.Role != "hold" {
		t.Fatalf("%+v", a)
	}
	// The trail says what was changed and what was put back.
	steps := map[string]bool{}
	for _, e := range m.tr.Recent(3000) {
		steps[e.Step] = true
		if strings.Contains(e.Msg+e.Err, hciPW) {
			t.Fatalf("password in the trail: %+v", e)
		}
	}
	for _, x := range []string{"hci-source.add", "hci-source.start", "hci-source.reported", "hci-source.refused", "hci-source.restore"} {
		if !steps[x] {
			t.Errorf("no trail step %s", x)
		}
	}
	// The sign-in can be forgotten again now.
	if code, out := api(t, m, srv, "DELETE", "/api/connections/hci1", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
}

func TestHCISourceDeletedJobAndBlockedDelete(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
	// The sign-in cannot be forgotten while the VM is changed.
	if code, out := api(t, m, srv, "DELETE", "/api/connections/hci1", nil); code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "put it back first") {
		t.Fatalf("%d %v", code, out)
	}
	n := bootSource(t, m, "web01", macWeb)
	// KeepMAC is refused for this source.
	m.mu.Lock()
	err := m.hciSourceJobCheck(&Job{KeepMAC: true}, n)
	m.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "MAC") {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Jobs["j1"] = &Job{ID: "j1", Name: "web01", SourceNode: n.ID, State: "synced"}
	m.hciSourceTick()
	delete(m.Jobs, "j1") // deleted
	m.hciSourceTick()
	m.mu.Unlock()
	waitFor(t, "put back", func() bool { return hsRecord(m, "101").State == hsRestored })
	if s := hsRecord(m, "101"); !strings.Contains(s.Why, "deleted") {
		t.Fatalf("%+v", s)
	}
	if _, power := f.vm("101"); power != "stopped" {
		t.Fatal(power)
	}
	// Added again later: a new record, the VM is changed again.
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "started again", func() bool { s := hsRecordNewest(m, "101"); return s.State == hsStarting && !s.busy })
}

func hsRecordNewest(m *Manager, vmid string) HCISource {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best *HCISource
	for _, s := range m.HCISources {
		if s.VMID == vmid && (best == nil || s.Created.After(best.Created)) {
			best = s
		}
	}
	if best == nil {
		return HCISource{}
	}
	x := *best
	x.Changes = append([]HCIChange{}, best.Changes...)
	return x
}

func TestHCISourceFailureHalfWay(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	// HCI refuses to start the VM: what was changed is put back by itself.
	f.mu.Lock()
	f.failStart = true
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "put back after the failure", func() bool { s := hsRecordNewest(m, "101"); return s.State == hsRestored || s.State == hsFailed })
	s := hsRecordNewest(m, "101")
	cfg, power := f.vm("101")
	if s.State != hsRestored || !strings.Contains(s.Error, "not enough memory") || power != "stopped" || cfg["ide2"] != "none,media=cdrom" || cfg["boot"] != "cd" {
		t.Fatalf("%+v / %s %v", s, power, cfg)
	}

	// Now putting back fails too: the record says what is still changed,
	// and putting back can be repeated.
	f.mu.Lock()
	f.failStart = false
	f.edits = 0
	f.failEdit = func(n int) bool { return n > 1 } // the change works, putting it back does not
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "started", func() bool { s := hsRecordNewest(m, "101"); return s.State == hsStarting && !s.busy })
	n := bootSource(t, m, "web01", macWeb)
	m.mu.Lock()
	m.removeNodeForTest(n.ID)
	m.hciSourceTick()
	m.mu.Unlock()
	waitFor(t, "putting back failed", func() bool { return hsRecordNewest(m, "101").State == hsFailed })
	s = hsRecordNewest(m, "101")
	still := map[string]string{}
	for _, c := range s.Changes {
		still[c.What] = c.State
	}
	if still["power"] != "restored" || still["cd"] != "failed" || still["boot"] != "failed" || !strings.Contains(s.Detail, "locked") || !strings.Contains(s.Why, "removed") {
		t.Fatalf("%+v", s)
	}
	// The tick does not retry by itself; the role answer holds.
	if _, a := askRole(t, srv, rkey(m), macWeb); a.Role != "hold" {
		t.Fatalf("%+v", a)
	}
	f.mu.Lock()
	f.failEdit = nil
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "put back on the second try", func() bool { return hsRecordNewest(m, "101").State == hsRestored })
	cfg, power = f.vm("101")
	if power != "stopped" || cfg["ide2"] != "none,media=cdrom" || cfg["boot"] != "cd" {
		t.Fatalf("%s %v", power, cfg)
	}
	// Once more: nothing left to do, said so.
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "already put back") {
		t.Fatalf("%d %v", code, out)
	}
}

// removeNodeForTest drops a node as "Remove" does. m.mu held.
func (m *Manager) removeNodeForTest(id string) { delete(m.Nodes, id) }

func TestHCISourceManagerRestart(t *testing.T) {
	dir := t.TempDir()
	old := localMACs
	localMACs = func() []string { return []string{macMgr} }
	t.Cleanup(func() { localMACs = old })
	m, srv := collectorManager(t, dir)
	base := newHCIFake(t)
	if code, out := api(t, m, srv, "POST", "/api/connections", map[string]string{"kind": "hci", "name": "hci1", "url": base.srv.URL, "user": "admin", "password": hciPW}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "the HCI check", func() bool { r, busy := connCheck(m, "hci1"); return r != nil && !busy })
	f := newHCIVMs(t, base)
	f.addVM("101", "web01", strings.ToUpper(macWeb), "stopped", true)
	f.addVM("105", "app02", "FE:FC:FE:10:01:05", "stopped", true)
	for _, vm := range []string{"101", "105"} {
		if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm="+vm, nil); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		waitFor(t, "started", func() bool { s := hsRecordNewest(m, vm); return s.State == hsStarting && !s.busy })
	}
	// The manager stops while app02 is half-way: written down as preparing
	// (the start was asked, it is not known whether it happened).
	m.mu.Lock()
	for _, s := range m.HCISources {
		if s.VMID == "105" {
			s.State = hsPreparing
			s.Changes[2].State = "asked"
		}
	}
	m.save()
	m.mu.Unlock()

	m2, srv2 := collectorManager(t, dir)
	m2.mu.Lock()
	n := len(m2.HCISources)
	m2.hciSourceTick()
	m2.mu.Unlock()
	if n != 2 {
		t.Fatalf("records after restart: %d", n)
	}
	// app02 is put back, web01 waits for its source.
	waitFor(t, "app02 put back after the restart", func() bool { return hsRecordNewest(m2, "105").State == hsRestored })
	cfg, power := f.vm("105")
	if power != "stopped" || cfg["ide2"] != "none,media=cdrom" || cfg["boot"] != "cd" {
		t.Fatalf("%s %v", power, cfg)
	}
	if s := hsRecordNewest(m2, "105"); !strings.Contains(s.Why, "restarted") {
		t.Fatalf("%+v", s)
	}
	if code, a := askRole(t, srv2, rkey(m2), macWeb); code != 200 || a.Role != "source" {
		t.Fatalf("%d %+v", code, a)
	}
	nd := bootSource(t, m2, "web01", macWeb)
	if s := hsRecordNewest(m2, "101"); s.State != hsReported || s.NodeID != nd.ID {
		t.Fatalf("%+v", s)
	}
}

func TestHCISourceRoleRefusesUnknown(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	// No credential, a wrong one: refused.
	if code, _ := askRole(t, srv, "", macWeb); code != 401 {
		t.Fatal(code)
	}
	if code, _ := askRole(t, srv, "wrong", macWeb); code != 401 {
		t.Fatal(code)
	}
	// A VM the manager did not start is never a source, whatever it is.
	for _, macs := range [][]string{{macWeb}, {macDB}, {"fe:fc:fe:aa:bb:cc"}, {}} {
		if _, a := askRole(t, srv, rkey(m), macs...); a.Role != "receiver" {
			t.Fatalf("%v: %+v", macs, a)
		}
	}
	// An agent with unknown MAC addresses is not taken for web01.
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "started", func() bool { s := hsRecordNewest(m, "101"); return s.State == hsStarting && !s.busy })
	// A machine that names no network card while web01 is waited for may be
	// web01 (an image that asked before its card's driver was loaded, seen on
	// a real HCI): it is held, never called a new VM. One that names a card
	// of its own is answered as before.
	if _, a := askRole(t, srv, rkey(m)); a.Role != "hold" || a.Enroll != "" || !strings.Contains(a.Reason, "named no network card") {
		t.Fatalf("no card named while web01 is waited for: %+v", a)
	}
	if _, a := askRole(t, srv, rkey(m), "fe:fc:fe:aa:bb:cc"); a.Role != "receiver" {
		t.Fatalf("another machine meanwhile: %+v", a)
	}
	bootSource(t, m, "other", "fe:fc:fe:aa:bb:cc")
	if s := hsRecordNewest(m, "101"); s.State != hsStarting || s.NodeID != "" {
		t.Fatalf("%+v", s)
	}
	// A VM that is both the source and a migration's new VM (same MAC) is held.
	m.mu.Lock()
	m.Jobs["jx"] = &Job{ID: "jx", Name: "clone", State: "provisioned", VM: &dest.VM{ID: "200", Name: "clone", MACs: []string{macWeb}}}
	m.mu.Unlock()
	if _, a := askRole(t, srv, rkey(m), macWeb); a.Role != "hold" || !strings.Contains(a.Reason, "cannot tell") {
		t.Fatalf("%+v", a)
	}
	_ = f
}

// A VM with less memory than the boot image needs (Windows XP, the lab,
// 2026-12-15) gets more while the image runs in it, and its own size back;
// one with enough keeps it. What cannot be put back is said and repeated.
func TestHCISourceLittleMemory(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	mem := func() float64 {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.vms["101"]["memory"].(float64)
	}
	set := func(mb float64) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.vms["101"]["memory"] = mb
	}
	add := func() {
		t.Helper()
		if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		waitFor(t, "started", func() bool { s := hsRecordNewest(m, "101"); return s.State == hsStarting && !s.busy })
	}
	back := func(want string) {
		t.Helper()
		if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		waitFor(t, want, func() bool { s := hsRecordNewest(m, "101"); return s.State == want && !s.busy })
	}
	add() // 4096 MB
	if s := hsRecordNewest(m, "101"); mem() != 4096 || s.gaveMemory() {
		t.Fatalf("a VM with enough memory was changed: %v %+v", mem(), s.Changes)
	}
	back(hsRestored)

	set(800)
	add()
	s := hsRecordNewest(m, "101")
	var c HCIChange
	for _, x := range s.Changes {
		if x.What == "memory" {
			c = x
		}
	}
	if mem() != 2048 || c.From != "800 MB" || c.To != "2048 MB" || c.State != "done" || len(s.Notes) != 0 {
		t.Fatalf("%v %+v notes %v", mem(), c, s.Notes)
	}
	f.mu.Lock()
	n := f.edits
	f.failEdit = func(k int) bool { return k == n+1 }
	f.mu.Unlock()
	back(hsFailed)
	if s = hsRecordNewest(m, "101"); !strings.Contains(s.Detail, "the memory") || mem() != 2048 {
		t.Fatalf("%q %v", s.Detail, mem())
	}
	back(hsRestored)
	s = hsRecordNewest(m, "101")
	if mem() != 800 || !strings.Contains(s.Detail, "memory back to 800 MB") || len(s.Notes) != 0 {
		t.Fatalf("%v %q %v", mem(), s.Detail, s.Notes)
	}
	for _, x := range s.Changes {
		if x.State != "restored" {
			t.Fatalf("%+v", x)
		}
	}
}
