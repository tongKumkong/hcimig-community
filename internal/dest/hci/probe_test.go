package hci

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
	"net/url"
	"strconv"
	"strings"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

const probePass = "Hci-Pr0be-pw!"

// probeCall answers the sign-in and the calls Probe and the deep check make.
func (f *fakeHCI) probeCall(w http.ResponseWriter, r *http.Request) bool {
	r.ParseForm()
	fail := func(msg string) { io.WriteString(w, `{"success":0,"message":`+jsonStr(msg)+`}`) }
	upid := func(action, id string) string { return "UPID:node1:0:0:0:" + action + ":" + id + ":admin:" }
	p := r.URL.Path
	if f.expire && strings.HasPrefix(p, "/vapi/extjs/vtpstorage") {
		f.expire = false
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"success":0,"message":"session expired"}`)
		return true
	}
	switch {
	case p == "/vapi/json/public_key":
		f.ok(w, hex.EncodeToString(f.key.N.Bytes()))
	case p == "/vapi/json/access/srand":
		f.ok(w, nil)
	case p == "/vapi/json/access/secret":
		f.ok(w, map[string]string{"secret": "one-time-1"})
	case p == "/vapi/extjs/access/ticket":
		dec := func(s string) string {
			b, _ := hex.DecodeString(s)
			out, err := rsa.DecryptPKCS1v15(nil, f.key, b)
			if err != nil {
				return ""
			}
			return string(out)
		}
		name := dec(r.Form.Get("username"))
		if f.plainUser {
			if len(r.Form.Get("username")) > 90 {
				w.WriteHeader(http.StatusBadRequest)
				fail("username supports up to 90 characters.")
				return true
			}
			name = r.Form.Get("username")
		}
		if name != f.user || dec(r.Form.Get("password")) != f.pass+"one-time-1" || r.Form.Get("secret") != "one-time-1" {
			fail("Incorrect user name or password")
			return true
		}
		f.tickets++
		f.ok(w, map[string]string{"CSRFPreventionToken": fmt.Sprintf("csrf-%d", f.tickets), "ticket": "ticket-1"})
	case p == "/vapi/json/version":
		f.ok(w, map[string]string{"version": f.version})
	case p == "/vapi/extjs/index/host_list":
		if f.hosts == nil {
			http.NotFound(w, r)
			return true
		}
		b, _ := json.Marshal(f.hosts)
		io.WriteString(w, `{"success":1,"data":`+string(b)+`,"total":`+fmt.Sprint(len(f.hosts))+`}`)
	case p == "/vapi/extjs/cluster/get_system_config":
		if f.vcpuType == "" && f.vcpuSupported == nil {
			http.NotFound(w, r)
			return true
		}
		// Among many other settings.
		f.ok(w, map[string]interface{}{"if_cpusched_on": 1, "vcpu_type": f.vcpuType, "cpu_exclusive_type": 1})
	case p == "/vapi/json/cluster/vcpu_type_list":
		if f.vcpuType == "" && f.vcpuSupported == nil {
			http.NotFound(w, r)
			return true
		}
		var all []map[string]string
		for _, v := range f.vcpuAll {
			all = append(all, map[string]string{"vcpu": v, "description": "The basic feature set of " + v + " processors ..."})
		}
		f.ok(w, map[string]interface{}{"all_vcpu": all, "supported_vcpu": f.vcpuSupported, "vcpu_unsupported_nodes": map[string]interface{}{}})
	case p == "/vapi/extjs/vtpstorage/storagetree":
		f.ok(w, f.stores)
	case p == "/vapi/json/vapimain/storage_policy/policy_list":
		f.ok(w, f.policies)
	case p == "/vapi/extjs/cluster/gen_mac_addr":
		if f.denyMAC {
			fail("Permission denied")
			return true
		}
		var macs []string
		n, _ := strconv.Atoi(r.Form.Get("mac_count"))
		f.mu.Lock()
		for i := 0; i < n; i++ {
			macs = append(macs, fmt.Sprintf("FE:FC:FE:12:34:%02X", f.macSeq)) // never one twice
			f.macSeq++
		}
		f.mu.Unlock()
		f.ok(w, strings.Join(macs, ","))
	case p == "/vapi/extjs/cluster/vms":
		f.mu.Lock()
		rows := []map[string]interface{}{}
		for id, cfg := range f.vms {
			n, _ := strconv.Atoi(id)
			rows = append(rows, map[string]interface{}{"vmid": n, "name": cfg["name"], "status": "stopped", "vmtype": "vm"})
		}
		f.mu.Unlock()
		f.ok(w, rows)
	case p == "/vapi/extjs/cluster/qemu/create":
		if f.failCreate != "" {
			fail(f.failCreate)
			return true
		}
		for k := range r.Form {
			gb, rest := 0, r.Form.Get(k)
			if i := strings.Index(rest, ":"); isSlot(k, "ide") && i > 0 {
				fmt.Sscan(strings.SplitN(rest[i+1:], ",", 2)[0], &gb)
			}
			if f.dynamicEndsGB > 0 && gb > f.dynamicEndsGB && strings.Contains(rest, "preallocate=metadata") {
				fail("The disk size exceeds the maximum.")
				return true
			}
		}
		if f.refuseCores != "" && f.refuseCores == r.Form.Get("cores") {
			fail("The number of vCPUs exceeds the limit.")
			return true
		}
		if oddCores(r.Form) {
			fail("The number of CPU cores can be set only to 1 or an even number.")
			return true
		}
		f.mu.Lock()
		f.nextVM++
		id := fmt.Sprint(1000 + f.nextVM)
		cfg := map[string]interface{}{"digest": "d1", "version": "1"}
		form := map[string]string{}
		for k := range r.Form {
			cfg[k] = r.Form.Get(k)
			form[k] = r.Form.Get(k)
		}
		if f.onCreate != nil {
			f.onCreate(form)
		}
		firmwareAsHCI(cfg)
		f.vms[id] = cfg
		f.mu.Unlock()
		f.ok(w, upid("qmcreate", id))
	case p == "/vapi/json/cluster/vm/generate_vmid":
		f.mu.Lock()
		f.nextVM++
		id := 1000 + f.nextVM
		f.mu.Unlock()
		f.ok(w, map[string]int{"vmid": id})
	case p == "/vapi/json/vapimain/vm/derive_clone":
		var body struct {
			Clone map[string]interface{} `json:"clone_param"`
			Edit  map[string]interface{} `json:"edit_param"`
		}
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || json.NewDecoder(r.Body).Decode(&body) != nil {
			fail("Unable to select edit_param")
			return true
		}
		if f.failClone != "" {
			fail(f.failClone)
			return true
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.clones = append(f.clones, map[string]interface{}{"clone_param": body.Clone, "edit_param": body.Edit})
		src := f.vms[fmt.Sprint(body.Clone["vmid"])]
		ids, _ := body.Clone["idnews"].([]interface{})
		if src == nil || len(ids) != 1 || body.Edit["memory"] == nil || body.Edit["cfgstorage"] == nil {
			fail("Internal error")
			return true
		}
		id := fmt.Sprint(ids[0])
		cfg := map[string]interface{}{}
		for k, v := range src {
			cfg[k] = v
		}
		cfg["name"] = body.Clone["clonename"]
		cfg["uuid"] = "uuid-of-" + id
		if cards, ok := body.Clone["map_edit"].(map[string]interface{})[id].(map[string]interface{}); ok {
			for k, v := range cards {
				if strings.HasPrefix(k, "net") {
					cfg[k] = v
				}
			}
		}
		delete(cfg, "biosfile")
		cfg["uefi_bios"] = fmt.Sprint(body.Edit["uefi_bios"])
		if f.cloneAsBIOS {
			cfg["uefi_bios"] = "0"
		}
		firmwareAsHCI(cfg)
		f.vms[id] = cfg
		f.ok(w, upid("clone", id))
	case strings.HasPrefix(p, "/vapi/extjs/cluster/vm/") || strings.HasPrefix(p, "/vapi/json/cluster/vm/"):
		seg := strings.Split(strings.Trim(p, "/"), "/")
		id, what := seg[4], strings.Join(seg[5:], "/")
		f.mu.Lock()
		defer f.mu.Unlock()
		cfg := f.vms[id]
		if cfg == nil {
			fail("VM (" + id + ") does not exist.")
			return true
		}
		switch what {
		case "config":
			f.ok(w, cfg)
		case "edit":
			if oddCores(r.Form) {
				fail("The number of CPU cores can be set only to 1 or an even number.")
				return true
			}
			if f.failEdit != nil {
				if msg := f.failEdit(r.Form); msg != "" {
					fail(msg)
					return true
				}
			}
			if f.winAsHCI {
				if f.realBus == nil {
					f.realBus = map[string]string{}
				}
				if _, ok := f.realBus[id]; !ok {
					f.realBus[id], _ = cfg["use_vblk"].(string)
				}
				gt := r.Form.Get("ostype")
				tools, _ := cfg["vtool_installed"].(string)
				if strings.HasPrefix(gt, "w") && tools != "1" && r.Form.Get("use_vblk") == "yes" && f.realBus[id] != "yes" {
					fail("VirtIO disks can be used on Windows VMs only after vmTools is installed.")
					return true
				}
			}
			f.edits = append(f.edits, r.Form)
			sticky := f.stickyCD > 0
			if sticky {
				f.stickyCD--
			}
			for k := range r.Form {
				if (sticky && k == "ide2") || (f.keepFirmware && k == "uefi_bios") || (f.keepNet && isSlot(k, "net")) || (f.keepIDE && k == "use_vblk") {
					continue
				}
				cfg[k] = r.Form.Get(k)
			}
			for k := range cfg {
				if _, sent := r.Form[k]; isSlot(k, "net") && !sent && !f.cardsStay {
					delete(cfg, k)
				}
			}
			if f.winAsHCI {
				f.realBus[id] = r.Form.Get("use_vblk")
				tools, _ := cfg["vtool_installed"].(string)
				if gt, _ := cfg["ostype"].(string); strings.HasPrefix(gt, "w") && tools != "1" {
					cfg["use_vblk"] = "no" // what HCI shows
				}
			}
			if !f.keepFirmware {
				if r.Form.Get("uefi_bios") == "" {
					cfg["uefi_bios"] = "0" // an edit without it makes a BIOS VM
				}
				firmwareAsHCI(cfg)
			}
			f.ok(w, upid("qmedit", id))
		case "vm_status":
			st := "stopped"
			if f.running[id] {
				st = "running"
			}
			if f.busy[id] > 0 && st == "running" {
				f.busy[id]--
				f.ok(w, map[string]string{"status": st, "tmp_status": "migrate", "running_node": "host-2"})
				return true
			}
			f.ok(w, map[string]string{"status": st, "running_node": "host-2"})
		case "mnt_vtool":
			f.toolsLoads = append(f.toolsLoads, id)
			f.ok(w, nil)
		case "status/start":
			// As HCI refuses a start it cannot do: in its own words.
			if f.failStart != "" {
				fail(f.failStart)
				return true
			}
			if f.running == nil {
				f.running = map[string]bool{}
			}
			f.running[id] = true
			f.starts++
			f.ok(w, upid("qmstart", id))
		case "status/stop":
			if f.failStop != "" {
				fail(f.failStop)
				return true
			}
			if f.busy[id] > 0 {
				fail("the VM is not running")
				return true
			}
			if f.deaf > 0 { // taken, and nothing comes of it
				f.deaf--
				f.ok(w, upid("qmstop", id))
				return true
			}
			delete(f.running, id)
			f.ok(w, upid("qmstop", id))
		case "delete":
			if f.running[id] {
				fail("the VM is running")
				return true
			}
			if f.failDelete {
				fail("the VM is locked")
				return true
			}
			f.deletes = append(f.deletes, id+" diskremain="+r.FormValue("diskremain"))
			delete(f.vms, id)
			f.ok(w, upid("qmdestroy", id))
		default:
			return false
		}
	default:
		return false
	}
	return true
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }

func newProbeFake(t *testing.T) (*fakeHCI, string) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeHCI{uploaded: map[string][]byte{}, key: key, user: "admin", pass: probePass, version: "6.12.0",
		vms: map[string]map[string]interface{}{},
		stores: []map[string]interface{}{
			// As HCI 6.12 lists them: the virtual datastore (aSAN), a larger
			// shared iSCSI one that "automatic" must not take, a local one.
			{"id": "store-1", "name": "DS1", "shared": 1, "free": float64(500 << 30), "status": 1, "nfstype": "vsnfs", "lvtype": "nfs"},
			{"id": "iscsi-3", "name": "SAN-LUN", "shared": 1, "free": float64(900 << 30), "status": 1, "lvtype": "iscsi"},
			{"id": "local-2", "name": "local-node2", "shared": 0, "free": float64(80 << 30), "status": 1, "lvtype": "local"},
		},
		policies: []map[string]string{{"id": "pol-2", "name": "2_replica"}, {"id": "pol-3", "name": "3_replica"}}}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL
}

func byID(r *compat.Report) map[string]compat.Check {
	m := map[string]compat.Check{}
	for _, c := range r.Checks {
		m[c.ID] = c
	}
	return m
}

func TestProbeConnectionReady(t *testing.T) {
	_, u := newProbeFake(t)
	r := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "hci1"})
	if r.Verdict != compat.Ready || !r.Tested || r.Version != "6.12.0" {
		t.Fatalf("verdict %s tested %v version %q: %+v", r.Verdict, r.Tested, r.Version, r.Checks)
	}
	c := byID(r)
	for _, id := range []string{"signin", "version", "datastores", "storage-policy", "networks", "iso-list", "mac"} {
		if c[id].Status != compat.OK {
			t.Errorf("%s: %+v", id, c[id])
		}
	}
	if c["vm-config"].Status != compat.Skip {
		t.Errorf("the normal check must not create a VM: %+v", c["vm-config"])
	}
	if !strings.Contains(c["datastores"].Detail, "DS1") || !strings.Contains(c["storage-policy"].Detail, "2_replica") {
		t.Errorf("details: %q / %q", c["datastores"].Detail, c["storage-policy"].Detail)
	}
	b, _ := json.Marshal(r)
	if bytes.Contains(b, []byte(probePass)) || bytes.Contains(b, []byte("csrf-1")) || bytes.Contains(b, []byte("ticket-1")) {
		t.Fatalf("the report holds a secret: %s", b)
	}
}

func TestProbeWrongPasswordBlocksAndSkips(t *testing.T) {
	_, u := newProbeFake(t)
	r := Probe(ProbeOptions{URL: u, User: "admin", Password: "wrong-pw-123", Target: "hci1"})
	c := byID(r)
	if r.Verdict != compat.Blocked || c["signin"].Status != compat.Fail || !strings.Contains(c["signin"].Detail, "Incorrect") || c["signin"].Fix == "" {
		t.Fatalf("%s %+v", r.Verdict, c["signin"])
	}
	if r.Checks[0].ID != "signin" {
		t.Errorf("the failure must come first: %v", r.Checks[0].ID)
	}
	for _, id := range []string{"datastores", "networks", "mac"} {
		if c[id].Status != compat.Skip {
			t.Errorf("%s should be skipped: %+v", id, c[id])
		}
	}
	if b, _ := json.Marshal(r); bytes.Contains(b, []byte("wrong-pw-123")) {
		t.Fatal("password in the report")
	}
}

func TestProbeDestinationObjects(t *testing.T) {
	f, u := newProbeFake(t)
	f.version = "6.10.1"
	ok := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci",
		Params: map[string]string{"storage": "DS1", "network": "DefaultEdge", "storage_policy": "3_replica"}})
	c := byID(ok)
	if ok.Kind != "hci-destination" || ok.Verdict != compat.Ready || ok.Tested || c["version"].Status != compat.Warn ||
		!strings.Contains(c["version"].Detail, "not tested with this version") {
		t.Fatalf("%s tested=%v %+v", ok.Verdict, ok.Tested, c["version"])
	}
	if !strings.Contains(c["storage-policy"].Detail, `"3_replica"`) || !strings.Contains(c["networks"].Detail, "DefaultEdge") {
		t.Errorf("%+v %+v", c["storage-policy"], c["networks"])
	}
	// The exact objects a destination names must resolve.
	bad := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci",
		Params: map[string]string{"storage": "DS9", "network": "nope", "storage_policy": "gold"}})
	c = byID(bad)
	if bad.Verdict != compat.Blocked || c["datastores"].Status != compat.Fail || !strings.Contains(c["datastores"].Detail, "DS9") ||
		c["networks"].Status != compat.Fail || !strings.Contains(c["networks"].Detail, "nope") {
		t.Fatalf("%s %+v %+v", bad.Verdict, c["datastores"], c["networks"])
	}
	if b := bad.Blocking(compat.NeedCreate); b == nil {
		t.Fatal("a missing datastore must block creating VMs")
	}
	// A policy that was renamed since: no other one is taken for it.
	old := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci",
		Params: map[string]string{"storage": "DS1", "network": "DefaultEdge", "storage_policy": "gold"}})
	if b := old.Blocking(compat.NeedCreate); b == nil || b.ID != "storage-policy" || !strings.Contains(b.Detail, `has no storage policy "gold" (it has: 2_replica, 3_replica)`) {
		t.Errorf("a missing storage policy: %+v", b)
	}
	// A destination without a network cannot create VMs.
	nonet := byID(Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Params: map[string]string{"storage": "DS1"}}))
	if nonet["networks"].Status != compat.Fail {
		t.Errorf("no network: %+v", nonet["networks"])
	}
}

// The CPU model of a new VM is the cluster's own, not an assumed one: an
// AMD cluster's setting goes into the creation, the check names it, a
// model set in the destination wins, and one no node runs is refused
// before anything is created.
func TestCPUModelComesFromTheCluster(t *testing.T) {
	f, u := newProbeFake(t)
	f.vcpuType, f.vcpuAll, f.vcpuSupported = "EPYC", []string{"Opteron_G3", "EPYC", "EPYC-Rome"}, []string{"Opteron_G3", "EPYC"}
	created := map[string]string{}
	f.onCreate = func(form map[string]string) { created = form }
	run := func(extra map[string]string) *compat.Report {
		p := map[string]string{"storage": "DS1", "network": "DefaultEdge"}
		for k, v := range extra {
			p[k] = v
		}
		return Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Deep: true, Params: p})
	}
	r := run(nil)
	if cm := byID(r)["cpu-model"]; cm.Status != compat.OK || !strings.Contains(cm.Detail, "EPYC, the cluster's own setting") || !strings.Contains(cm.Detail, "Opteron_G3, EPYC") {
		t.Fatalf("%+v", cm)
	}
	if created["cpu"] != "EPYC" {
		t.Fatalf("created with cpu=%q, want the cluster's EPYC", created["cpu"])
	}
	// The destination's own setting wins when the nodes run it. This one is
	// older than current systems need, which is said.
	r = run(map[string]string{"cpu": "Opteron_G3"})
	if cm := byID(r)["cpu-model"]; cm.Status != compat.Warn || !strings.Contains(cm.Detail, "set in the destination") || !strings.Contains(cm.Detail, "do not start on it") || created["cpu"] != "Opteron_G3" {
		t.Fatalf("%+v created cpu=%q", cm, created["cpu"])
	}
	// A model no node runs: said by the read-only check, with what to do.
	r = Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci",
		Params: map[string]string{"storage": "DS1", "network": "DefaultEdge", "cpu": "Haswell-noTSX"}})
	cm := byID(r)["cpu-model"]
	if cm.Status != compat.Fail || !strings.Contains(cm.Detail, "Haswell-noTSX") || !strings.Contains(cm.Detail, "not a model every node") || !strings.Contains(cm.Fix, "EPYC") {
		t.Fatalf("%+v", cm)
	}
	// No setting told, only the models the nodes run: the newest of them.
	f.vcpuType = ""
	r = run(nil)
	if cm := byID(r)["cpu-model"]; cm.Status != compat.OK || !strings.Contains(cm.Detail, "EPYC, the newest model every node") || created["cpu"] != "EPYC" {
		t.Fatalf("%+v created cpu=%q", cm, created["cpu"])
	}
}

// An HCI that knows neither call (another version): the model used before,
// said as a warning that points at the deep check.
func TestCPUModelWhenHCIDoesNotSay(t *testing.T) {
	f, u := newProbeFake(t)
	created := map[string]string{}
	f.onCreate = func(form map[string]string) { created = form }
	r := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Deep: true,
		Params: map[string]string{"storage": "DS1", "network": "DefaultEdge"}})
	cm := byID(r)["cpu-model"]
	if cm.Status != compat.Warn || !strings.Contains(cm.Detail, "Haswell-noTSX") || !strings.Contains(cm.Detail, "deep check") {
		t.Fatalf("%+v", cm)
	}
	if created["cpu"] != "Haswell-noTSX" {
		t.Fatalf("created with cpu=%q", created["cpu"])
	}
}

// A CPU model the cluster's hosts do not have is taken at the creation and
// refused at the start: the deep check finds it, says HCI's sentence and
// what to set, and still removes its test VM.
func TestProbeDeepFindsAVMThatWouldNotStart(t *testing.T) {
	f, u := newProbeFake(t)
	f.failStart = "CPU model Haswell-noTSX is not supported by the host"
	r := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Deep: true,
		Params: map[string]string{"storage": "DS1", "network": "DefaultEdge"}})
	vc := byID(r)["vm-config"]
	if vc.Status != compat.Fail || !strings.Contains(vc.Detail, "CPU model Haswell-noTSX is not supported by the host") || !strings.Contains(vc.Detail, "would not start either") {
		t.Fatalf("%+v", vc)
	}
	if !strings.Contains(vc.Fix, "parameter cpu") {
		t.Fatalf("fix: %q", vc.Fix)
	}
	if len(f.vms) != 0 || r.Leftover != "" {
		t.Fatalf("test VM left behind: %v leftover=%q", f.vms, r.Leftover)
	}
}

func TestProbeDeepCreatesAndRemovesTestVM(t *testing.T) {
	f, u := newProbeFake(t)
	// The test VM is created the way a migration creates its VMs: with a
	// VirtIO disk for the copy (emulated IDE manages 15-20 MB/s on HCI).
	created := map[string]string{}
	f.onCreate = func(form map[string]string) { created = form }
	r := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Deep: true,
		Params: map[string]string{"storage": "DS1", "network": "DefaultEdge"}})
	if created["use_vblk"] != "yes" || created["ostype"] != copyOSType {
		t.Fatalf("the VM was created with use_vblk=%q ostype=%q, want yes and the Linux guest type", created["use_vblk"], created["ostype"])
	}
	c := byID(r)
	vc := c["vm-config"]
	if vc.Status != compat.OK || !strings.Contains(vc.Detail, "hcimig-check-") || !strings.Contains(vc.Detail, "deleted") || r.Leftover != "" {
		t.Fatalf("%+v leftover=%q", vc, r.Leftover)
	}
	// Started for a moment (only a start shows whether the hosts run a VM
	// made this way) and powered off again before the delete.
	if f.starts != 1 || len(f.running) != 0 || !strings.Contains(vc.Detail, "started (the hosts run a VM made this way), powered off, deleted") {
		t.Fatalf("starts=%d running=%v detail=%q", f.starts, f.running, vc.Detail)
	}
	if len(f.vms) != 0 {
		t.Fatalf("test VM left behind: %v", f.vms)
	}
	// The cutover outcomes are tried: Windows guest type on VirtIO (the
	// usual one), Windows guest type on IDE, the network card from the
	// copy's VirtIO to e1000 (a system without the VirtIO network
	// driver), then Linux guest type on VirtIO.
	if len(f.edits) != 4 || f.edits[0].Get("boot") != "cd" || f.edits[0].Get("ide2") != "none,media=cdrom" || f.edits[0].Get("use_vblk") != "yes" ||
		f.edits[0].Get("ostype") != "ws1964" || f.edits[1].Get("use_vblk") != "no" || f.edits[1].Get("ostype") != "ws1964" ||
		!strings.HasPrefix(f.edits[2].Get("net0"), "e1000=") || f.edits[2].Get("use_vblk") != "no" ||
		f.edits[3].Get("use_vblk") != "yes" || f.edits[3].Get("ostype") != copyOSType {
		t.Errorf("edit: %v", f.edits)
	}
	if !strings.HasPrefix(created["net0"], "virtio=") {
		t.Errorf("the test VM's card is made as a migration makes it (VirtIO): %q", created["net0"])
	}
	if !strings.Contains(vc.Detail, "edited as for a Windows system (VirtIO), edited as for a Windows system (IDE), network card changed from virtio to e1000 (as for a system without the VirtIO network driver), edited as for a Linux system (VirtIO)") {
		t.Errorf("detail: %q", vc.Detail)
	}
	// An HCI that gives a Windows guest type no VirtIO disk: the
	// destination still works (a cutover falls back to IDE), and the check
	// says what that means for Windows systems.
	f.edits = nil
	f.failEdit = func(form url.Values) string {
		if strings.HasPrefix(form.Get("ostype"), "w") && form.Get("use_vblk") == "yes" {
			return "VirtIO disks can be used on Windows VMs only after vmTools is installed."
		}
		return ""
	}
	vc = byID(Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Deep: true,
		Params: map[string]string{"storage": "DS1", "network": "DefaultEdge"}}))["vm-config"]
	f.failEdit = nil
	if vc.Status != compat.OK || !strings.Contains(vc.Detail, "did not take a VirtIO disk for a Windows guest type (") || !strings.Contains(vc.Detail, "only after vmTools is installed") ||
		!strings.Contains(vc.Detail, "edited as for a Windows system (IDE)") || len(f.vms) != 0 {
		t.Fatalf("an HCI that refuses VirtIO for Windows: %+v", vc)
	}
	// A delete that fails is reported with the VM's name.
	f.failDelete = true
	r = Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Deep: true,
		Params: map[string]string{"storage": "DS1", "network": "DefaultEdge"}})
	vc = byID(r)["vm-config"]
	if vc.Status != compat.Fail || !strings.Contains(r.Leftover, "hcimig-check-") || !strings.Contains(vc.Fix, r.Leftover[:21]) {
		t.Fatalf("%+v leftover=%q", vc, r.Leftover)
	}
	// Creation refused: nothing to delete, the reason is shown.
	f.failDelete, f.vms = false, map[string]map[string]interface{}{}
	f.failCreate = "no permission to create VMs"
	vc = byID(Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Target: "to-hci", Deep: true,
		Params: map[string]string{"storage": "DS1", "network": "DefaultEdge"}}))["vm-config"]
	if vc.Status != compat.Fail || !strings.Contains(vc.Detail, "no permission") {
		t.Fatalf("%+v", vc)
	}
}

func TestPrepareImageUploadsOnceAndNeverOpensWhenPresent(t *testing.T) {
	f, u := newProbeFake(t)
	iso := bytes.Repeat([]byte("hcimig-iso-"), 3000)
	opens := 0
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-aa.iso", Size: int64(len(iso)),
			Open: func() (io.ReadCloser, error) { opens++; return io.NopCloser(bytes.NewReader(iso)), nil }}, nil
	})
	t.Cleanup(func() { dest.SetSiteImage(nil); uploaded = uploadSet{} })
	d, _ := New(map[string]string{"url": u, "_user": "admin", "_pass": probePass, "storage": "DS1"})
	var last int64
	res, err := d.(*driver).PrepareImage(func(sent, total int64) { last = sent })
	if err != nil || res.State != "uploaded" || opens != 1 || last != int64(len(iso)) {
		t.Fatalf("%+v %v opens=%d progress=%d", res, err, opens, last)
	}
	if !bytes.Equal(f.uploaded["/store-1/iso/|hcimig-site-aa.iso"], iso) {
		t.Fatal("not uploaded")
	}
	// A new manager process (nothing remembered), HCI's list not caught up:
	// HCI says the file exists and the image is not opened.
	uploaded = uploadSet{}
	d2, _ := New(map[string]string{"url": u, "_user": "admin", "_pass": probePass, "storage": "DS1"})
	res, err = d2.(*driver).PrepareImage(nil)
	if err != nil || res.State != "present" || opens != 1 {
		t.Fatalf("%+v %v opens=%d", res, err, opens)
	}
	// Provision then reuses it without uploading.
	if _, err := d2.(*driver).isoRef(d2.(*driver).c, &storage{ID: "store-1", Name: "DS1"}, true); err != nil || opens != 1 {
		t.Fatalf("%v opens=%d", err, opens)
	}
}

// Addendum rule 6 (round 11): the boot image (it carries the new VMs' key)
// is confirmed out of the CD drive before the migrated system first
// starts; emptied again if it is not; and nothing starts while it stays.
func TestBootImageOutOfCDBeforeTheSystemStarts(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	var rec bytes.Buffer
	tl := trace.New(trace.Options{Stderr: &rec})
	c.tr = tl
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c, tl: tl}
	st, _ := c.pickStorage("DS1")
	nw, _ := c.pickNetwork("DefaultEdge")
	spec := &dest.VMSpec{Name: "web01", CPUs: 2, MemoryMB: 2048, Firmware: "bios", DiskBus: "virtio", OS: "Ubuntu 22.04", DiskMB: []int64{1024},
		NICs: []dest.NICSpec{{Model: "e1000", Connect: true}}}
	img := "store-1:iso/hcimig-site-0123456789.iso,media=cdrom"
	for _, tc := range []struct {
		sticky  int
		wantErr bool
		warn    bool
	}{{0, false, false}, {1, false, true}, {10, true, true}} {
		vm, err := d.createVM(c, &plan{st: st, net: nw, iso: img}, spec)
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.vms[vm.ID]["ide2"] = img
		f.vms[vm.ID]["ide3"] = "store-1:iso/vmtools.iso,media=cdrom" // not ours: left alone
		f.stickyCD = tc.sticky
		f.mu.Unlock()
		rec.Reset()
		err = d.BootDisk(vm, dest.BootOptions{OS: spec.OS})
		f.mu.Lock()
		ide2, ide3 := f.vms[vm.ID]["ide2"], f.vms[vm.ID]["ide3"]
		f.stickyCD = 0
		f.mu.Unlock()
		if tc.wantErr {
			if err == nil || !strings.Contains(err.Error(), "was not started") {
				t.Fatalf("sticky %d: %v", tc.sticky, err)
			}
			continue
		}
		if err != nil || ide2 != "none,media=cdrom" || ide3 != "store-1:iso/vmtools.iso,media=cdrom" {
			t.Fatalf("sticky %d: %v ide2=%v ide3=%v", tc.sticky, err, ide2, ide3)
		}
		if got := strings.Contains(rec.String(), "was still in the VM's CD drive"); got != tc.warn {
			t.Fatalf("sticky %d: warning %v: %s", tc.sticky, got, rec.String())
		}
	}
}

// A job that keeps the source's MAC addresses: the VM is created with
// addresses of its own, and gets the source's at the switch to its disk.
// Should HCI refuse them, the switch still stands
// and the record says what to set by hand.
func TestSourceMACsAreSetAtTheSwitchToDisk(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	var rec bytes.Buffer
	tl := trace.New(trace.Options{Stderr: &rec})
	c.tr = tl
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c, tl: tl}
	st, _ := c.pickStorage("DS1")
	nw, err := c.pickNetwork("DefaultEdge")
	if err != nil {
		t.Fatal(err)
	}
	spec := &dest.VMSpec{Name: "web01", CPUs: 2, MemoryMB: 2048, Firmware: "bios", DiskBus: "virtio", OS: "Ubuntu 22.04", DiskMB: []int64{1024},
		NICs: []dest.NICSpec{{MAC: "00:50:56:aa:bb:01", Model: "e1000", Connect: true}, {Model: "e1000", Connect: true}}}
	vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(vm.MACs) != 2 || vm.MACs[0] != "fe:fc:fe:12:34:00" || !strings.Contains(f.vms[vm.ID]["net0"].(string), "=FE:FC:FE:12:34:00,") {
		t.Fatalf("created with %v / %v: the source's address must not be used while the VM copies", vm.MACs, f.vms[vm.ID]["net0"])
	}
	before := f.vms[vm.ID]["net0"].(string)
	f.edits = nil
	if err := d.BootDisk(vm, dest.BootOptions{OS: spec.OS, MACs: []string{"00:50:56:aa:bb:01", ""}}); err != nil {
		t.Fatal(err)
	}
	if len(f.edits) != 1 {
		t.Fatalf("edits: %v", f.edits)
	}
	e := f.edits[0]
	want := strings.Replace(before, "FE:FC:FE:12:34:00", "00:50:56:AA:BB:01", 1)
	if e.Get("net0") != want || e.Get("ip_net0") != "net0=00:50:56:AA:BB:01,ip=,mask=,gateway=,dns1=,dns2=" || !strings.HasPrefix(e.Get("ip6_net0"), "net0=00:50:56:AA:BB:01,") ||
		!strings.Contains(e.Get("net1"), "=FE:FC:FE:12:34:01,") || e.Get("boot") != "cd" || e.Get("ide2") != "none,media=cdrom" {
		t.Fatalf("MAC edit: net0=%q ip=%q net1=%q boot=%q", e.Get("net0"), e.Get("ip_net0"), e.Get("net1"), e.Get("boot"))
	}
	if !strings.Contains(rec.String(), "given the source's MAC addresses (card 1: 00:50:56:AA:BB:01 instead of FE:FC:FE:12:34:00)") {
		t.Fatalf("record: %s", rec.String())
	}
	// Again (a retry of the cutover): nothing left to change.
	f.edits = nil
	if err := d.BootDisk(vm, dest.BootOptions{OS: spec.OS, MACs: []string{"00:50:56:aa:bb:01", ""}}); err != nil || len(f.edits) != 1 {
		t.Fatalf("retry: %v edits=%d", err, len(f.edits))
	}
	// HCI refuses the addresses: the switch stands, the record says what to do.
	rec.Reset()
	f.failEdit = func(form url.Values) string {
		if strings.Contains(form.Get("net1"), "00:50:56:AA:BB:02") {
			return "MAC address is not allowed"
		}
		return ""
	}
	if err := d.BootDisk(vm, dest.BootOptions{OS: spec.OS, MACs: []string{"00:50:56:aa:bb:01", "00:50:56:aa:bb:02"}}); err != nil {
		t.Fatalf("a refused MAC address stopped the switch: %v", err)
	}
	if !strings.Contains(rec.String(), "did not accept the source's MAC addresses") || !strings.Contains(rec.String(), "card 2: 00:50:56:AA:BB:02 instead of FE:FC:FE:12:34:01") ||
		!strings.Contains(f.vms[vm.ID]["net1"].(string), "=FE:FC:FE:12:34:01,") {
		t.Fatalf("refused: %s / %v", rec.String(), f.vms[vm.ID]["net1"])
	}
	// What is not an address, and a card the VM does not have, change nothing.
	if ch, _ := macChanges(Config(f.vms[vm.ID]), []string{"", "not-a-mac", "00:50:56:aa:bb:03"}); len(ch) != 0 {
		t.Fatalf("%v", ch)
	}
}

// firmwareAsHCI stores a VM's firmware the way HCI 6.12.0 reports it (lab,
// 2026-12-03): a UEFI VM has "biosfile" and no uefi_bios; a BIOS VM has
// uefi_bios 0 and no biosfile.
func firmwareAsHCI(cfg map[string]interface{}) {
	if s, _ := scalar(cfg["uefi_bios"]); s == "1" {
		delete(cfg, "uefi_bios")
		cfg["biosfile"] = "SANGFOR_LINUX_UEFI"
		return
	}
	if _, ok := cfg["uefi_bios"]; ok {
		delete(cfg, "biosfile")
		cfg["uefi_bios"] = "0"
	}
}

// What the port groups of an edge hand to a card, as HCI 6.12 lists them (read on the lab,
// 2026-12-26): for the choice of a network, and told by every check.
func TestWhatTheNetworksCarry(t *testing.T) {
	f, u := newProbeFake(t)
	group := func(id, name string, def int, kind string, vlans []string, pvid interface{}) map[string]interface{} {
		return map[string]interface{}{"id": id, "name": name, "description": "", "evs_id": "edge-1", "default": def, "type": kind, "vlan_range": vlans, "pvid": pvid, "revision_number": 1}
	}
	f.groups = []map[string]interface{}{group("pg-1", "Trunk_All", 1, "trunk", []string{"all"}, 1), group("pg-2", "vlan100", 0, "access", []string{"100"}, nil),
		group("pg-3", "acmp-vpc-trunk-1", 0, "trunk", []string{"all"}, 1), {"id": "pg-4", "name": "old", "evs_id": "edge-1", "default": 0}, group("pg-5", "gone", 0, "access", []string{"7"}, nil)}
	f.groups[4]["evs_id"] = "edge-2"
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	o, err := c.Options()
	if err != nil {
		t.Fatal(err)
	}
	said := func(k map[string]*inventory.Carries) string {
		b, _ := json.Marshal(k)
		return string(b)
	}
	const want = `{"DefaultEdge":{"vlan":1,"tagged":"all"},"DefaultEdge/vlan100":{"vlan":100}}`
	if n := strings.Join(o.Networks, ", "); n != "DefaultEdge, DefaultEdge/acmp-vpc-trunk-1, DefaultEdge/old, DefaultEdge/vlan100, copy-net, lab__aaaaaaaaaa, lab__bbbbbbbbbb" {
		t.Errorf("networks: %s", n)
	}
	if got := said(o.Carries); got != want {
		t.Errorf("carries:\n got %s\nwant %s", got, want)
	}
	told := ""
	if r := Probe(ProbeOptions{URL: u, User: "admin", Password: probePass, Nets: func(k map[string]*inventory.Carries) { told = said(k) }}); r.Verdict != compat.Ready || told != want {
		t.Errorf("a check: %s, told %s", r.Verdict, told)
	}
}

// "Automatic" is the virtual datastore (aSAN) with most room, never an
// iSCSI, FC, NFS or local one, however much room it has; those are used
// when named. Without a virtual one the reason names what there is.
func TestPickStorageVirtualOnly(t *testing.T) {
	f, u := newProbeFake(t)
	f.stores = append(f.stores, map[string]interface{}{"id": "b_vs_vol_rep3", "name": "DS2", "shared": 1, "free": float64(700 << 30), "status": 1, "nfstype": "vsnfs"})
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := c.pickStorage(""); err != nil || s.Name != "DS2" {
		t.Fatalf("automatic took %v (%v): the virtual datastore with most room, not the larger iSCSI one", s, err)
	}
	if s, err := c.pickStorage("SAN-LUN"); err != nil || s.Name != "SAN-LUN" {
		t.Fatalf("named: %v %v", s, err)
	}
	o, err := c.Options()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, s := range o.Storages {
		kinds[s.Name] = s.Kind
	}
	if kinds["DS1"] != "virtual" || kinds["SAN-LUN"] != "iscsi" || kinds["local-node2"] != "local" {
		t.Fatalf("kinds %v", kinds)
	}
	f.stores = f.stores[1:3]
	if _, err := c.pickStorage(""); err == nil || !strings.Contains(err.Error(), "no virtual datastore") || !strings.Contains(err.Error(), "SAN-LUN (iscsi)") {
		t.Fatalf("no virtual one: %v", err)
	}
}

// Field report 2026-12-04: an older HCI checks the user name as typed (at
// most 90 characters) and refused the encrypted one. Sign-in then uses the
// name as typed; the password stays encrypted.
func TestLoginOlderHCIPlainUserName(t *testing.T) {
	f, u := newProbeFake(t)
	f.plainUser = true
	var rec bytes.Buffer
	c, err := LoginTraced(u, "admin", probePass, "", trace.New(trace.Options{Stderr: &rec}))
	if err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	if c.csrf == "" || f.tickets != 1 {
		t.Fatalf("csrf=%q tickets=%d", c.csrf, f.tickets)
	}
	if !strings.Contains(rec.String(), "name as typed") {
		t.Fatalf("no record of the fallback:\n%s", rec.String())
	}
	if strings.Contains(rec.String(), probePass) {
		t.Fatal("password in the log")
	}
	// A wrong password is still refused, and not retried forever.
	if _, err := Login(u, "admin", "wrong", ""); err == nil || !strings.Contains(err.Error(), "Incorrect") {
		t.Fatalf("wrong password: %v", err)
	}
}
