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
	"hcimig/internal/transfer"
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
	failEdit    func(n int) bool                 // the n-th edit (from 1) fails
	saved       func(cfg map[string]interface{}) // what HCI writes by itself when it has saved a VM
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
		if f.saved != nil {
			f.saved(cfg)
		}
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
	return askRoleKnowing(t, srv, cred, nil, macs...)
}

func askRoleKnowing(t *testing.T, srv *httptest.Server, cred string, knows []string, macs ...string) (int, RoleAnswer) {
	t.Helper()
	b, _ := json.Marshal(RoleReq{MACs: macs, Knows: knows})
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
	return bootSourceWith(t, m, &inventory.Machine{Hostname: name, BootImage: true, Disks: []inventory.Disk{{Name: "sda", Size: 40 << 30}}}, macs...)
}

func bootSourceWith(t *testing.T, m *Manager, mc *inventory.Machine, macs ...string) *Node {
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
	req := &RegisterReq{Kind: "agent", Name: mc.Hostname, Version: "test", MACs: macs, Machine: mc}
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
	// Not put back while a copy of its migration runs.
	m.mu.Lock()
	j := &Job{ID: "j-web", Name: "web01", SourceNode: n.ID, State: "syncing"}
	m.Jobs[j.ID] = j
	m.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code == 200 || !strings.Contains(fmt.Sprint(out["error"]), "a copy of web01 runs and needs this VM as it is") {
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

// The lines of a disk and a card as a real HCI 6.12 has them (2026-12-25; ids
// and names are invented): SCP wrote the async I/O mode there, and HCI writes
// a state, a creation time and two flags of its own when it saves the VM.
// None of that is told as "changed by accident". What is really different is,
// in words, for as long as it is so.
func TestHCISourceTellsOnlyWhatIsReallyDifferent(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	const file = "store-1:/disks/c2/d2/01a2/external_0001_01a2.qcow2"
	const own = "id=01a2,type=KvmImage,permanent=yes,storage_id=store-1,storage_policy_id=pol-2,"
	disk := file + ",format=qcow2,cache=real_directsync,aio=native,preallocate=metadata," + own + "application_type=normal,size=42949672960,storagename=DS1"
	loses := false // this HCI takes the async I/O mode and does not keep it
	f.mu.Lock()
	f.vms["101"]["ide0"] = disk
	f.vms["101"]["net0"] = "e1000=" + strings.ToUpper(macWeb) + ",peer_device_type=dvs,iface_id=7f3e,bridgename=edge-1,connect=on,qos_enable=0"
	f.saved = func(cfg map[string]interface{}) {
		ide, net := cfg["ide0"].(string), cfg["net0"].(string)
		if loses {
			ide = strings.Replace(ide, ",aio=native", "", 1)
		}
		cfg["ide0"] = strings.Replace(ide, "permanent=yes,", own+"state=normal,create_time=1797297369,", 1)
		if !strings.Contains(net, "dhcp_reply_flag") {
			cfg["net0"] = strings.Replace(net, ",connect=", ",dhcp_reply_flag=0,dhcp6_reply_flag=0,connect=", 1)
		}
	}
	f.mu.Unlock()
	add := func() {
		t.Helper()
		if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		waitFor(t, "started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
	}
	back := func() {
		t.Helper()
		if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		waitFor(t, "put back", func() bool { return hsRecord(m, "101").State == hsRestored })
	}
	told := func(when string, want ...string) {
		t.Helper()
		if got := hsRecord(m, "101").Notes; strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("%s: told %q, want %q", when, got, want)
		}
	}
	add()
	told("started")
	back()
	told("put back")
	if cfg, _ := f.vm("101"); !strings.Contains(cfg["ide0"], ",aio=native,") || !strings.Contains(cfg["ide0"], "create_time=") || !strings.Contains(cfg["net0"], "dhcp_reply_flag=0") {
		t.Fatalf("the VM was to keep its async I/O mode, and HCI to write its own: %v", cfg)
	}

	f.mu.Lock()
	loses = true
	f.mu.Unlock()
	add()
	told("started, and the setting is lost", "disk ide0: async I/O mode native -> not set")
	f.mu.Lock()
	loses = false
	f.vms["101"]["ide0"] = disk // set again by a person
	f.mu.Unlock()
	back()
	told("put back, and the setting is there again")
}

// A Windows without HCI's tools: HCI shows "Support VirtIO: no" whatever its
// disk is on, and an edit that sends this back moves a VirtIO disk to IDE,
// for good until the tools are in (HCI 6.12). So nobody's VM is changed
// before a person has said so. Their name is kept, and what became of the
// disk is told from what the boot image sees.
func TestHCISourceAsksBeforeADiskMayMove(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	set := func(vm string, kv ...interface{}) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for i := 0; i < len(kv); i += 2 {
			f.vms[vm][kv[i].(string)] = kv[i+1]
		}
	}
	const add = "/api/connections/hci1/attach?vm=101"
	started := func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") }
	back := func() {
		t.Helper()
		if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		waitFor(t, "put back", func() bool { return hsRecord(m, "101").State == hsRestored })
	}

	// Not asked where HCI tells, or where it cannot happen.
	for _, c := range [][]interface{}{
		{"ostype", "l2664", "use_vblk", "no", "vtool_installed", float64(0)},
		{"ostype", "ws1964", "use_vblk", "no", "vtool_installed", float64(1)},
		{"ostype", "ws1964", "use_vblk", "yes", "vtool_installed", float64(0)},
		{"ostype", "ws1964", "use_vblk", "no", "vtool_installed", float64(0), "high_performance_disks", ""},
		{"ostype", "ws1964", "use_vblk", "no", "vtool_installed", float64(0), "high_performance_disks", "ide0"},
	} {
		set("101", c...)
		if code, out := api(t, m, srv, "POST", add, nil); code != 200 {
			t.Fatalf("%v: %d %v", c, code, out)
		}
		waitFor(t, "started", started)
		back()
		if r := hsRecord(m, "101"); r.DiskWord != nil || r.disks() != "" {
			t.Fatalf("%v: %+v %q", c, r.DiskWord, r.disks())
		}
	}

	// Asked with the other reason where some are on VirtIO and some on IDE.
	set("101", "ostype", "ws1964", "use_vblk", "no", "vtool_installed", float64(0), "ide1", "store-1:101/vm-disk-9.qcow2,format=qcow2,size=1G", "high_performance_disks", "ide0")
	if code, out := api(t, m, srv, "POST", add, nil); code != 409 || out["both"] != true || !strings.Contains(fmt.Sprint(out["error"]), "some of its disks are on VirtIO and some on IDE") {
		t.Fatalf("%d %v", code, out)
	}
	f.mu.Lock()
	delete(f.vms["101"], "ide1")
	delete(f.vms["101"], "high_performance_disks")
	f.mu.Unlock()

	// Asked, and nothing is touched before the answer.
	set("101", "ostype", "ws1964", "use_vblk", "no", "vtool_installed", float64(0))
	before, records := len(f.callsFor("101")), len(m.HCISources)
	for _, q := range []string{"", "&disk_may_move=", "&disk_may_move=no"} {
		code, out := api(t, m, srv, "POST", add+q, nil)
		said := fmt.Sprint(out["error"])
		if code != 409 || out["code"] != "disk_may_move" || out["vm"] != "web01" || out["both"] != false || !strings.Contains(said, "Nothing was changed") || !strings.Contains(said, "--disk-may-move") || !strings.Contains(said, "SCP") {
			t.Fatalf("%q: %d %v", q, code, out)
		}
	}
	if now := len(f.callsFor("101")); now != before || len(m.HCISources) != records {
		t.Fatalf("the VM was touched: %v", f.callsFor("101"))
	}

	for _, c := range []struct{ ran, bus, disks, said string }{
		{"virtio", "scsi", "moved", "HCI moved the disks of VM web01 from VirtIO to IDE"},
		{"virtio", "virtio", "virtio", "HCI has not moved them"},
		{"ide", "scsi", "ide", "its Windows last ran on IDE"},
		{"", "scsi", "maybe", "cannot be told"},
	} {
		if code, out := api(t, m, srv, "POST", add+"&disk_may_move=yes", nil); code != 200 {
			t.Fatalf("on a person's word: %d %v", code, out)
		}
		waitFor(t, "started", started)
		if r := hsRecord(m, "101"); r.DiskWord == nil || r.DiskWord.By != "admin" || r.DiskWord.At.IsZero() || r.disks() != "" {
			t.Fatalf("whose word: %+v, disks %q", r.DiskWord, r.disks())
		}
		n := bootSourceWith(t, m, &inventory.Machine{Hostname: "web01", BootImage: true, LastDisk: c.ran, Disks: []inventory.Disk{{Name: "sda", Bus: c.bus, Size: 40 << 30}}}, macWeb)
		m.mu.Lock()
		delete(m.Nodes, n.ID)
		m.mu.Unlock()
		back()
		view := m.hciSourcesView()[0]
		if view["disks"] != c.disks || view["disk_word"].(*DiskWord).By != "admin" {
			t.Errorf("ran on %q, now on %q: %v, want %q", c.ran, c.bus, view["disks"], c.disks)
		}
		said := ""
		for _, e := range m.tr.Recent(3000) {
			if e.Step == "hci-source.disks" {
				said = e.Msg
			}
		}
		if !strings.Contains(said, c.said) || strings.Contains(said, "Support VirtIO") != (c.disks == "moved" || c.disks == "maybe") {
			t.Errorf("ran on %q, now on %q: the record says %q", c.ran, c.bus, said)
		}
	}
}

// Where HCI does tell what the disks are on: that they are on IDE after an
// edit is said by itself, and not as one of several settings.
func TestHCISourceSaysThatItsDisksWereMoved(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	f.mu.Lock()
	f.vms["101"]["ostype"], f.vms["101"]["use_vblk"] = "l2664", "yes"
	f.saved = func(cfg map[string]interface{}) { cfg["use_vblk"] = "no" }
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
	if r := hsRecord(m, "101"); r.disks() != "moved" || len(r.Notes) != 0 {
		t.Fatalf("disks %q, notes %q", r.disks(), r.Notes)
	}
	f.mu.Lock()
	f.saved = func(cfg map[string]interface{}) { cfg["use_vblk"] = "yes" }
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "put back", func() bool { return hsRecord(m, "101").State == hsRestored })
	if r := hsRecord(m, "101"); r.disks() != "" {
		t.Fatalf("back on VirtIO, and still told: %q", r.disks())
	}
}

// Many VMs in one order (hcimig ctl batch, a list): the VM is refused with
// the switch that is the word for it, and with it the batch goes on.
func TestHCISourceInABatchNeedsTheWord(t *testing.T) {
	m, _, f := hciSourceSetup(t)
	f.mu.Lock()
	f.vms["101"]["use_vblk"], f.vms["101"]["vtool_installed"] = "no", float64(0)
	f.mu.Unlock()
	m.mu.Lock()
	m.Dests["there"] = &Destination{Name: "there", Driver: "auto-test"}
	m.mu.Unlock()
	order := func(setup map[string]interface{}) BatchItem {
		t.Helper()
		setup["destination"] = "there"
		b, _, err := m.startBatch(BatchReq{Connection: "hci1", Refs: []string{"101"}, Setup: func() *BatchSetup {
			raw, _ := json.Marshal(setup)
			s := &BatchSetup{}
			json.Unmarshal(raw, s)
			return s
		}()})
		if err != nil {
			t.Fatal(err)
		}
		item := func() BatchItem { m.bt.mu.Lock(); defer m.bt.mu.Unlock(); return b.Items[0] }
		waitFor(t, "the batch has asked for the VM", func() bool { s := item().State; return s != "waiting" && s != "attaching" })
		m.bt.mu.Lock()
		b.State = "cancelled"
		m.bt.mu.Unlock()
		return item()
	}
	if it := order(map[string]interface{}{}); it.State != "refused" || !strings.Contains(it.Reason, "--disk-may-move") || len(f.callsFor("101")) != 0 {
		t.Fatalf("without the word: %+v, calls %v", it, f.callsFor("101"))
	}
	if it := order(map[string]interface{}{"disk_may_move": true}); it.State != "enrolling" {
		t.Fatalf("with the word: %+v", it)
	}
	waitFor(t, "started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
	if r := hsRecord(m, "101"); r.DiskWord == nil || r.DiskWord.By != "admin" {
		t.Fatalf("whose word: %+v", r.DiskWord)
	}
}

// Put back after its cutover and added again, the VM is a new source to the
// manager. The migration that went back goes on with it; until 2026-12-25 it
// stayed with the source of before, which never reports in again, and only a
// new migration with a whole first copy was left. Where it is not certain
// that it is the same one, nothing is joined, and it is said.
func TestHCISourceAddedAgainGoesOnWithItsMigration(t *testing.T) {
	m, srv, _ := hciSourceSetup(t)
	add := func() {
		t.Helper()
		if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		waitFor(t, "started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
	}
	restored := func() {
		t.Helper()
		waitFor(t, "put back", func() bool { return hsRecord(m, "101").State == hsRestored })
	}
	add()
	n1 := bootSource(t, m, "web01", macWeb)
	j := &Job{ID: "j-web", Name: "web01", SourceNode: n1.ID, State: "done"}
	m.locked(func() {
		m.Jobs[j.ID], n1.JobID = j, j.ID
		if said := m.hciSourceOff(n1); !strings.Contains(said, "is not put back yet") {
			t.Errorf("still on the image: %q", said)
		}
		m.hciSourceTick()
	})
	restored()

	// A person goes back: the VM is off and has its own settings again.
	m.locked(func() {
		said, byHand := m.goBackSource(j, "keep", leadGoingBack)
		if !byHand || strings.Contains(said, "does not run its own system") || !strings.Contains(said, "put back as it was") || !strings.Contains(said, "power it on in HCI") || !strings.Contains(said, "add it again") {
			t.Errorf("after going back: %q, by hand %v", said, byHand)
		}
		j.State, j.FailedStep, j.Memo = "failed", stepGoBack, &transfer.PassMemo{}
	})
	add()
	n2 := bootSource(t, m, "web01", macWeb)
	m.locked(func() {
		if n2.ID == n1.ID || j.SourceNode != n2.ID || n2.JobID != j.ID || m.Nodes[n1.ID] != nil {
			t.Fatalf("the migration has source %s; the VM is read by %s (before: %s), which has job %q", j.SourceNode, n2.ID, n1.ID, n2.JobID)
		}
		if j.Memo != nil || logCount(j, "was added again: the source that reads it now is this migration's source") != 1 {
			t.Fatalf("record %+v, log:\n%s", j.Memo, strings.Join(j.Log, "\n"))
		}
		m.hciSourceTick()
	})
	if s := hsRecord(m, "101"); s.State != hsReported || s.JobID != j.ID {
		t.Fatalf("the VM is needed for the next copy: %+v", s)
	}

	// The source of before reports in after the VM was added again: not the
	// one that ran in this VM alone. Two migrations of the VM: not chosen.
	again := func(before func()) *Node {
		t.Helper()
		m.locked(func() { j.State = "done"; m.hciSourceTick() })
		restored()
		m.locked(func() { j.State = "failed" })
		add()
		m.locked(before)
		return bootSource(t, m, "web01", macWeb)
	}
	n3 := again(func() { n2.LastSeen = time.Now().Add(time.Second) })
	m.locked(func() {
		if j.SourceNode != n2.ID || n3.JobID != "" || logCount(j, "still reports in") != 1 {
			t.Fatalf("joined with a source that still reports: %s, log:\n%s", j.SourceNode, strings.Join(j.Log, "\n"))
		}
		n2.LastSeen = time.Now().Add(-time.Hour)
	})
	j2 := &Job{ID: "j-two", Name: "web01-two", SourceNode: n3.ID, State: "done"}
	m.locked(func() { m.Jobs[j2.ID], n3.JobID = j2, j2.ID; m.hciSourceTick() })
	restored()
	m.locked(func() { j2.State = "synced" })
	add()
	n4 := bootSource(t, m, "web01", macWeb)
	m.locked(func() {
		if j.SourceNode != n2.ID || j2.SourceNode != n3.ID || n4.JobID != "" || logCount(j, "2 migrations of it are not finished (web01 and web01-two)") != 1 || logCount(j2, "2 migrations of it are not finished") != 1 {
			t.Fatalf("two migrations: %s %s %q, log:\n%s", j.SourceNode, j2.SourceNode, n4.JobID, strings.Join(j.Log, "\n"))
		}
	})
}

// hsAdd starts VM 101 from the boot image and has it report in; hsPutBack asks
// for "Put back".
func hsAdd(t *testing.T, m *Manager, srv *httptest.Server) *Node {
	t.Helper()
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
	return bootSource(t, m, "web01", macWeb)
}

func hsPutBack(t *testing.T, m *Manager, srv *httptest.Server) (int, string) {
	t.Helper()
	code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil)
	return code, fmt.Sprint(out["error"])
}

// Between two copies the VM of a migration that is not finished can be put back
// (a person needs it for the day): the migration stands with one reason, tries
// nothing, and goes on by itself when the VM is added again. Refused only while
// something of the migration needs the VM as it is.
func TestHCISourceIsPutBackBetweenTwoCopies(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	n := hsAdd(t, m, srv)
	now := time.Now()
	soon := now.Add(time.Hour)
	for what, c := range map[string]struct {
		set  func(*Job)
		want string
	}{
		"a copy runs":                      {func(j *Job) { j.State = "syncing" }, "a copy of web01-job runs and"},
		"the cutover runs":                 {func(j *Job) { j.State = "cutover" }, "the cutover of web01-job is not over and"},
		"the new VM waits to be started":   {func(j *Job) { j.State, j.SourceHold = "failed", &SourceHold{Why: "source"} }, "the cutover of web01-job is not over and"},
		"the new VM may run":               {func(j *Job) { j.State, j.StartOrdered = "failed", &now }, "the cutover of web01-job is not over and"},
		"the copy before the final one":    {func(j *Job) { j.State, j.ThenCutover, j.QueuedAt = "synced", true, &now }, "the cutover of web01-job is not over and"},
		"the final copy is tried again":    {func(j *Job) { j.State, j.RetryAt, j.RetryFinal = "failed", &soon, true }, "the cutover of web01-job is not over and"},
		"a cutover was ordered and waits":  {func(j *Job) { j.State = "synced"; j.waitsToCutOver(now, "its new disks are read") }, "the cutover of web01-job is not over and"},
		"its planned time has come":        {func(j *Job) { j.State, j.CutoverPlan = "synced", &now }, "the cutover of web01-job is not over and"},
		"its application group cuts over":  {func(j *Job) { j.State, j.AppGroup = "synced", "erp" }, "the cutover of web01-job is not over and"},
		"the platform is asked for its VM": {func(j *Job) { j.State, j.busy = "synced", "restarting the new VM" }, "restarting the new VM"},
	} {
		m.locked(func() {
			j := &Job{ID: "j-web", Name: "web01-job", SourceNode: n.ID}
			c.set(j)
			m.Jobs[j.ID], n.JobID = j, j.ID
			m.AppGroups = map[string]*AppGroup{"erp": {Name: "erp", Cut: &GroupCut{Phase: "copies-before", Members: map[string]*GroupMember{j.ID: {Name: j.Name}}}}}
		})
		if code, e := hsPutBack(t, m, srv); code == 200 || !strings.Contains(e, c.want) {
			t.Fatalf("%s: %d %s", what, code, e)
		}
		if s := hsRecord(m, "101"); s.State != hsReported || s.busy || n.Rest != nil {
			t.Fatalf("%s: the VM was touched: %+v", what, s)
		}
	}

	// Copied, on a schedule, and the next copy stands in the line.
	at := now.Add(-time.Minute)
	j := &Job{ID: "j-web", Name: "web01-job", SourceNode: n.ID, State: "synced", Receiver: "rcv1", IntervalMin: 30, NextSync: at, QueuedAt: &at,
		Detail: "waits its turn: place 1 of 1", Passes: []Pass{{OK: true}}, Memo: &transfer.PassMemo{}}
	m.locked(func() {
		m.AppGroups = nil
		m.Jobs[j.ID] = j
		m.Nodes["rcv1"] = &Node{ID: "rcv1", Kind: "receiver", Name: "hcimig-web01", JobID: j.ID, LastSeen: time.Now()}
	})
	if code, e := hsPutBack(t, m, srv); code != 200 {
		t.Fatalf("between two copies: %d %s", code, e)
	}
	m.locked(func() {
		if n.online() {
			t.Error("a copy could start on the VM that is being switched off")
		}
	})
	waitFor(t, "put back", func() bool { return hsRecord(m, "101").State == hsRestored })
	if cfg, power := f.vm("101"); power != "stopped" || cfg["ide2"] != "none,media=cdrom" || cfg["boot"] != "cd" {
		t.Fatalf("%s %v", power, cfg)
	}
	lines := 0
	m.locked(func() {
		r := m.jobRow(j, m.rowContext())
		if r.Status != "src-put-back" || r.Group != "to-start" || r.Turn != "you" || r.Cause != "source-put-back" || !strings.Contains(causeText(r.Cause), "add it again") {
			t.Errorf("its line: %s, group %s, turn %s, cause %s (%s)", r.Status, r.Group, r.Turn, r.Cause, causeText(r.Cause))
		}
		if k, _ := notifyKind(r); k != "" {
			t.Errorf("somebody is told of it: %s", k)
		}
		if why, _, _ := m.cutoverNotNow(j); !strings.Contains(why, "put back") || !strings.Contains(why, "add it again") {
			t.Errorf("why no cutover: %q", why)
		}
		if logCount(j, "put back") != 1 || strings.HasPrefix(j.Detail, "waits its turn") {
			t.Errorf("detail %q, log:\n%s", j.Detail, strings.Join(j.Log, "\n"))
		}
		lines = len(j.Log)
	})
	for i := 0; i < 3; i++ {
		m.schedulerTick()
	}
	m.locked(func() {
		if j.State != "synced" || len(j.Log) != lines || !j.NextSync.Equal(at) || copyStands(j) {
			t.Errorf("something was tried: %s, next %s, log:\n%s", j.State, j.NextSync, strings.Join(j.Log, "\n"))
		}
	})
	if err := m.Action(j.ID, "sync", ""); err == nil || !strings.Contains(err.Error(), "put back") || !strings.Contains(err.Error(), "add it again") {
		t.Errorf("a copy asked for now: %v", err)
	}
	if err := m.Action(j.ID, "cutover", ""); err == nil || !strings.Contains(err.Error(), "put back") || !strings.Contains(err.Error(), "add it again") {
		t.Errorf("a cutover asked for now: %v", err)
	}
	// Its planned cutover would not start: said before its time, once.
	m.locked(func() { j.CutoverPlan = &soon })
	m.schedulerTick()
	m.schedulerTick()
	m.locked(func() {
		if r := m.jobRow(j, m.rowContext()); r.Cause != causePlanHeld || !strings.Contains(r.Why, "put back") || logCount(j, "will not start as this machine is now") != 1 {
			t.Errorf("its plan: cause %s, why %q, log:\n%s", r.Cause, r.Why, strings.Join(j.Log, "\n"))
		}
		j.CutoverPlan, j.PlanHeld = nil, ""
	})

	// Added again: the copy that stood goes on by itself, and compares.
	n2 := hsAdd(t, m, srv)
	m.schedulerTick()
	m.locked(func() {
		if j.SourceNode != n2.ID || j.State != "syncing" || j.Memo != nil {
			t.Errorf("source %s (it is %s), %s, log:\n%s", j.SourceNode, n2.ID, j.State, strings.Join(j.Log, "\n"))
		}
	})
}

// Stop takes back the copy that waits for its source VM, and says so.
func TestStopTakesBackTheCopyOfAPutBackVM(t *testing.T) {
	m, _, _ := hciSourceSetup(t)
	now := time.Now()
	j := &Job{ID: "j-web", Name: "web01-job", State: "synced", SourceNode: "n-web", PausedCopy: true, Passes: []Pass{{OK: true}}}
	m.locked(func() {
		m.Jobs[j.ID] = j
		m.Nodes["n-web"] = &Node{ID: "n-web", Name: "web01", JobID: j.ID, Rest: &now, Machine: &inventory.Machine{BootImage: true}}
	})
	if err := m.Action(j.ID, "stop", ""); err != nil {
		t.Fatal(err)
	}
	if took := m.tookBackOf(j.ID); took == nil || !strings.Contains(took.said, "when its source VM is added again") || strings.Contains(took.said, "pause") || j.PausedCopy {
		t.Errorf("%+v, still to come: %v", took, j.PausedCopy)
	}
}

// A VM that is put back before its first copy: without a migration it leaves the
// list of sources, and "Save and start" waits for it.
func TestHCISourceIsPutBackBeforeTheFirstCopy(t *testing.T) {
	m, srv, _ := hciSourceSetup(t)
	n := hsAdd(t, m, srv)
	back := func() {
		t.Helper()
		if code, e := hsPutBack(t, m, srv); code != 200 {
			t.Fatalf("%d %s", code, e)
		}
		waitFor(t, "put back", func() bool { return hsRecord(m, "101").State == hsRestored })
	}
	back()
	m.locked(func() {
		if m.Nodes[n.ID] != nil {
			t.Error("a VM that is no source any more is listed as one that does not report in")
		}
	})

	n = hsAdd(t, m, srv)
	j := &Job{ID: "j-web", Name: "web01-job", SourceNode: n.ID, State: "new", Destination: "dst", AutoStart: true}
	m.locked(func() {
		m.Dests["dst"] = &Destination{Name: "dst", Driver: "hci"}
		m.Jobs[j.ID], n.JobID = j, j.ID
		// Made while the VM was being put back already.
		if m.hsLeaves(&HCISource{NodeID: n.ID}); !n.putBack() {
			t.Error("its migration takes the VM for a source that is silent")
		}
		n.Rest = nil
	})
	back()
	m.locked(func() {
		m.autoStartTick()
		if j.autoRunning {
			t.Error("a new VM is made for a machine that nothing reads")
		}
		// It was made just before, and reports in now.
		j.State = "provisioned"
		rcv := &Node{ID: "rcv1", Kind: "receiver", Name: "hcimig-web01", LastSeen: time.Now()}
		m.Nodes[rcv.ID] = rcv
		m.bind(j, rcv)
		if j.State != "ready" || strings.Contains(j.Detail, "could not") || logCount(j, "could not be started") != 0 {
			t.Errorf("%s, %q, log:\n%s", j.State, j.Detail, strings.Join(j.Log, "\n"))
		}
	})
	m.schedulerTick()
	n = hsAdd(t, m, srv)
	m.schedulerTick()
	m.locked(func() {
		if j.SourceNode != n.ID || j.State != "syncing" {
			t.Errorf("the first copy did not start by itself: source %s (it is %s), %s, log:\n%s", j.SourceNode, n.ID, j.State, strings.Join(j.Log, "\n"))
		}
	})
}

// HCI refuses to put the VM back: it is a source still, and is called one. The
// second try works while its migration is not finished.
func TestHCISourceThatIsNotPutBackStaysASource(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	n := hsAdd(t, m, srv)
	j := &Job{ID: "j-web", Name: "web01-job", SourceNode: n.ID, State: "synced"}
	m.locked(func() { m.Jobs[j.ID], n.JobID = j, j.ID })
	f.mu.Lock()
	f.failEdit = func(int) bool { return true }
	f.mu.Unlock()
	if code, e := hsPutBack(t, m, srv); code != 200 {
		t.Fatalf("%d %s", code, e)
	}
	waitFor(t, "putting back failed", func() bool { return hsRecord(m, "101").State == hsFailed })
	m.locked(func() {
		if r := m.jobRow(j, m.rowContext()); n.Rest != nil || r.Status == "src-put-back" {
			t.Errorf("said to be put back: %s, %v", r.Status, n.Rest)
		}
	})
	f.mu.Lock()
	f.failEdit = nil
	f.mu.Unlock()
	if code, e := hsPutBack(t, m, srv); code != 200 {
		t.Fatalf("again: %d %s", code, e)
	}
	waitFor(t, "put back", func() bool { return hsRecord(m, "101").State == hsRestored })
	m.locked(func() {
		if r := m.jobRow(j, m.rowContext()); r.Status != "src-put-back" {
			t.Errorf("%s", r.Status)
		}
	})
	// The migration is deleted: its source goes with it.
	err := m.Action(j.ID, "delete", "")
	m.locked(func() {
		if err != nil || m.Nodes[n.ID] != nil {
			t.Errorf("a source that nothing reports under is listed: %v, %v", err, m.Nodes[n.ID])
		}
	})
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
	// The reader that ran in the VM is gone. The VM itself can be read another
	// way, with new MAC addresses for the new VM as before.
	m.mu.Lock()
	other := &Node{ID: "scp1", Name: "web01", Kind: "agentless", MACs: []string{macWeb}, Machine: &inventory.Machine{Platform: "scp", NICs: []inventory.NIC{{MAC: macWeb}}}}
	gone, scp, mac := m.hciSourceJobCheck(&Job{}, n), m.hciSourceJobCheck(&Job{}, other), m.hciSourceJobCheck(&Job{KeepMAC: true}, other)
	m.mu.Unlock()
	if gone == nil || !strings.Contains(gone.Error(), "add it again") || scp != nil || mac == nil || !strings.Contains(mac.Error(), "cannot keep the MAC addresses of") {
		t.Fatalf("a VM that was put back: its old reader: %v; through SCP: %v; with the same MAC addresses: %v", gone, scp, mac)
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
	defer func() {
		if t.Failed() {
			t.Logf("the record at the end: %+v", hsRecordNewest(m, "101"))
		}
	}()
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

// The new VM of a finished migration that comes up from the boot image again, because the
// image is still in its drive: it is in use, and is not offered as a place for a copy.
func TestAFinishedVMIsNoPlaceForACopy(t *testing.T) {
	m, srv, _ := hciSourceSetup(t)
	const mac = "fe:fc:fe:00:00:51"
	m.mu.Lock()
	m.Dests["d"], m.Dests["hand"] = &Destination{Name: "d", Driver: "hci"}, &Destination{Name: "hand", Driver: "manual"}
	m.mu.Unlock()
	job := func(id, state string, mod func(j *Job)) {
		j := &Job{ID: id, Name: id, State: state, Destination: "d", VM: &dest.VM{ID: "300", Name: id, MACs: []string{mac}}}
		if mod != nil {
			mod(j)
		}
		m.mu.Lock()
		m.Jobs[id] = j
		m.mu.Unlock()
	}
	role := func() RoleAnswer { _, a := askRole(t, srv, rkey(m), mac); return a }
	job("a", "done", nil)
	if a := role(); a.Role != "hold" || a.Name != "a" || !strings.Contains(a.Reason, "is finished") || !strings.Contains(a.Reason, "Take the image out") {
		t.Fatalf("%+v", a)
	}
	// Another migration works with that VM.
	for i := 0; i < 20; i++ {
		job("b", "provisioned", nil)
		if a := role(); a.Role != "receiver" {
			t.Fatalf("%+v", a)
		}
	}
	m.mu.Lock()
	delete(m.Jobs, "b")
	m.mu.Unlock()
	// Its address may be that of another machine: of the old one, which gave it to the new VM
	// and is used again, or of one that a person made or set up.
	job("a", "done", func(j *Job) { j.KeepMAC = true })
	if a := role(); a.Role != "receiver" {
		t.Fatalf("%+v", a)
	}
	job("a", "done", func(j *Job) { j.Destination = "hand" })
	if a := role(); a.Role != "receiver" {
		t.Fatalf("%+v", a)
	}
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

// A VM that was deleted in HCI has nothing to put back; its record does not
// stand in the way of anything any more.
func TestHCISourceDeletedInHCI(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
	f.mu.Lock()
	delete(f.vms, "101")
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "put back", func() bool { return !hsBusy(m, "101") && hsRecord(m, "101").State != hsStarting })
	if s := hsRecord(m, "101"); s.State != hsRestored || !strings.Contains(s.Detail, "deleted in HCI") {
		t.Fatalf("%s: %q", s.State, s.Detail)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.hciSourceBlocksDelete(m.Conns["hci1"]); err != nil {
		t.Fatalf("the sign-in cannot be forgotten: %v", err)
	}
}

// A migration is put off: a person takes the image out of the CD drive in
// HCI, sets the boot order back and starts the VM, and it works again from
// its own disk. Days later the migration is deleted to tidy up. Until
// 2026-12-24 that switched the VM off at once.
func TestTidyingUpLeavesAVMThatRunsItsOwnSystem(t *testing.T) {
	for _, c := range []struct {
		way        string
		cd, boot   string
		off        bool // what runs is still the boot image: powered off
		left, says string
	}{
		{way: "the migration is deleted", cd: "none,media=cdrom", boot: "cd", says: "its CD drive and boot order are as they were"},
		{way: "the source is removed", cd: "none,media=cdrom", boot: "cd", says: "its CD drive and boot order are as they were"},
		{way: "put back by a person", cd: "none,media=cdrom", boot: "cd", says: "its CD drive and boot order are as they were"},
		{way: "the migration is deleted", cd: "", boot: "cd", left: "cd", says: "CD drive ide2 holds "},
		{way: "the migration is deleted", cd: "none,media=cdrom", boot: "dc", left: "boot", says: "the boot order is CD first (it was disk first)"},
		{way: "the migration is deleted", cd: "", boot: "dc", off: true, says: "powered off again"},
	} {
		m, srv, f := hciSourceSetup(t)
		if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101", nil); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		waitFor(t, "started", func() bool { return hsRecord(m, "101").State == hsStarting && !hsBusy(m, "101") })
		n := bootSource(t, m, "web01", macWeb)
		m.mu.Lock()
		m.Jobs["j1"] = &Job{ID: "j1", Name: "web01", SourceNode: n.ID, State: "synced"}
		m.hciSourceTick()
		m.mu.Unlock()
		f.mu.Lock()
		if c.cd != "" {
			f.vms["101"]["ide2"] = c.cd
		}
		f.vms["101"]["boot"] = c.boot
		f.power["101"], f.calls = "running", nil
		f.mu.Unlock()
		m.mu.Lock()
		n.LastSeen = time.Now().Add(-72 * time.Hour)
		if c.way == "the source is removed" {
			m.removeNodeForTest(n.ID)
		} else {
			delete(m.Jobs, "j1")
		}
		if c.way == "put back by a person" {
			for _, s := range m.HCISources {
				s.JobID = "" // not by itself
			}
		}
		m.hciSourceTick()
		m.mu.Unlock()
		if c.way == "put back by a person" {
			if code, out := api(t, m, srv, "POST", "/api/connections/hci1/detach?vm=101", nil); code != 200 {
				t.Fatalf("%d %v", code, out)
			}
		}
		waitFor(t, "put back", func() bool {
			s := hsRecord(m, "101")
			return !hsBusy(m, "101") && (s.State == hsRestored || s.State == hsFailed)
		})
		_, power := f.vm("101")
		s := hsRecord(m, "101")
		if s.State != hsRestored || !strings.Contains(s.Detail, c.says) || (power == "stopped") != c.off {
			t.Errorf("%+v: the VM is %s, the record %s: %q", c, power, s.State, s.Detail)
		}
		if !c.off && len(f.callsFor("101")) != 0 {
			t.Errorf("%+v: something was done to the VM: %v", c, f.callsFor("101"))
		}
		for _, x := range s.Changes {
			want := "restored"
			if !c.off && (x.What == "power" || x.What == c.left) {
				want = "left"
			}
			if x.State != want {
				t.Errorf("%+v: %s is %q, want %q", c, x.What, x.State, want)
			}
		}
	}
}
