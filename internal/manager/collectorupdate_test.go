package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
)

const (
	oldBuild = "2026.11.30"
	newBuild = "2026.12.02"
)

// deployedCollector deploys a collector on the fake ESXi and lets it report
// in as a build older than the manager (as if an older manager deployed it).
func deployedCollector(t *testing.T, m *Manager, srv *httptest.Server, f *esxFake, body interface{}) (string, *Node) {
	t.Helper()
	m.cfg.Version = newBuild
	code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", body)
	if code != 200 {
		t.Fatalf("deploy %d %v", code, out)
	}
	name := out["name"].(string)
	waitState(t, m, "waiting")
	m.mu.Lock()
	m.Conns["esx"].Collector.Built = "" // deployed by an older manager
	m.mu.Unlock()
	var n *Node
	var err error
	if out["remote"] == true {
		slot := isoSlot(t, f.puts["/folder/hcimig/"+name+".iso?dcPath=ha-datacenter&dsName=big"])
		n, err = m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: oldBuild}, "203.0.113.9", slot["enroll"], true)
	} else {
		// The join code baked into its own ISO (nodeidentity.go).
		slot := isoSlot(t, f.puts["/folder/hcimig/"+name+".iso?dcPath=ha-datacenter&dsName=big"])
		n, err = m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: oldBuild, IPs: []string{"192.0.2.99"}}, "192.0.2.99", slot["enroll"], false)
	}
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, m, "ready")
	return name, n
}

func isoSlot(t *testing.T, iso []byte) map[string]string {
	t.Helper()
	i := bytes.Index(iso, []byte(slotMarker))
	if i < 0 {
		t.Fatalf("no slot in an ISO of %d bytes", len(iso))
	}
	var slot map[string]string
	if err := json.Unmarshal(bytes.TrimSpace(iso[i+len(slotMarker):i+len(slotMarker)+slotSize]), &slot); err != nil {
		t.Fatal(err)
	}
	return slot
}

func colUpdate(m *Manager) *CollectorUpdate {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.Conns["esx"]; c != nil && c.Collector != nil && c.Collector.Update != nil {
		u := *c.Collector.Update
		return &u
	}
	return nil
}

// waitUpdate waits until the update is in step (state running) or in
// state ("failed"), or gone ("").
func waitUpdate(t *testing.T, m *Manager, want string) *CollectorUpdate {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		u := colUpdate(m)
		switch {
		case want == "" && u == nil:
			return nil
		case u != nil && (u.State == want || u.State == "running" && u.Step == want):
			return u
		}
		if time.Now().After(deadline) {
			t.Fatalf("update %+v, want %q", u, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// collectorCard is the collector part of /api/state.
func collectorCard(t *testing.T, m *Manager, srv *httptest.Server) map[string]interface{} {
	t.Helper()
	_, st := api(t, m, srv, "GET", "/api/state", nil)
	for _, x := range st["connections"].([]interface{}) {
		if cv := x.(map[string]interface{}); cv["name"] == "esx" {
			col, _ := cv["collector"].(map[string]interface{})
			return col
		}
	}
	return nil
}

func updateState(t *testing.T, m *Manager, srv *httptest.Server) string {
	t.Helper()
	u, _ := collectorCard(t, m, srv)["update"].(map[string]interface{})
	if u == nil {
		return ""
	}
	return fmt.Sprint(u["state"])
}

func vmsNamed(f *esxFake, name string) []*esxVM {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*esxVM
	for _, v := range f.vms {
		if v.name == name {
			out = append(out, v)
		}
	}
	return out
}

func callsSince(f *esxFake, from int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls[from:] {
		switch c {
		case "PUT", "PowerOffVM_Task", "Destroy_Task", "CreateVM_Task", "PowerOnVM_Task", "DeleteDatastoreFile_Task":
			out = append(out, c)
		}
	}
	return out
}

func nCalls(f *esxFake) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func TestVersionOlder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"2026.11.30", "2026.12.02", true}, {"2026.12.02", "2026.12.02", false}, {"2026.12.10", "2026.12.02", false},
		{"2026.12.2", "2026.12.02", false}, {"2026.12", "2026.12.01", true}, {"dev", "2026.12.02", false}, {"2026.12.02", "dev", false},
		{"", "2026.12.02", false}, {"test", "", false}, {"v1.2.3", "1.10.0", true}} {
		if got := versionOlder(c.a, c.b); got != c.want {
			t.Errorf("versionOlder(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// An idle collector that reports an older build is replaced by itself: same
// name, place and VMs; the old ISO goes once the new VM reported in.
func TestCollectorUpdateWhenIdle(t *testing.T) {
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	signIn(m, f)
	name, n := deployedCollector(t, m, srv, f, nil)
	oldISO := colState(m, "esx").ISO
	oldRef := colState(m, "esx").VMRef
	if oldISO != "hcimig/"+name+".iso" {
		t.Fatalf("deployed ISO %q", oldISO)
	}
	f.mu.Lock()
	if vm := f.vms[oldRef]; vm.cpus != "4" || vm.mem != "4096" || vm.card != "VirtualVmxnet3" {
		t.Errorf("deployed VM %+v", vm)
	}
	f.vms[oldRef].cpus, f.vms[oldRef].mem = "6", "8192" // somebody gave it more in vSphere
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-1&name=web01", nil); code != 200 {
		t.Fatalf("attach %d %v", code, out)
	}
	running := statusJSON(collector.VMStatus{VM: "vm-1", Connection: "esx", Name: "web01", Running: true})

	// Automatic updates off: it is only offered.
	if code, out := api(t, m, srv, "POST", "/api/options", map[string]bool{"collector_auto_update": false}); code != 200 || out["collector_auto_update"] != false {
		t.Fatalf("options %d %v", code, out)
	}
	pollCmds(t, m, n, running)
	if u := colUpdate(m); u != nil {
		t.Fatalf("updated although automatic updates are off: %+v", u)
	}
	card := collectorCard(t, m, srv)
	if us := card["update"].(map[string]interface{}); us["state"] != "available" || us["from"] != oldBuild || us["to"] != newBuild || card["manager_version"] != newBuild {
		t.Fatalf("card %v", card)
	}

	// On (the default): the next poll starts it.
	api(t, m, srv, "POST", "/api/options", map[string]bool{"collector_auto_update": true})
	from := nCalls(f)
	pollCmds(t, m, n, running)
	u := waitUpdate(t, m, "enroll")
	if !u.Auto || u.From != oldBuild || u.To != newBuild || u.OldISO != oldISO || !strings.HasPrefix(u.NewISO, "hcimig/"+name+"-") || u.NewISO == oldISO {
		t.Fatalf("update %+v", u)
	}
	if got := strings.Join(callsSince(f, from), ","); got != "PUT,PowerOffVM_Task,Destroy_Task,CreateVM_Task,PowerOnVM_Task" {
		t.Fatalf("vSphere calls %s", got)
	}
	vms := vmsNamed(f, name)
	col := colState(m, "esx")
	if len(vms) != 1 || vms[0].power != "poweredOn" || vms[0].iso != "[big] "+u.NewISO || col.VMRef == oldRef || col.ISO != u.NewISO {
		t.Fatalf("VMs %+v, collector %+v", vms, col)
	}
	if vms[0].cpus != "6" || vms[0].mem != "8192" {
		t.Fatalf("the update did not keep the size set in vSphere: %+v", vms[0])
	}
	if !bytes.Contains(f.puts["/folder/"+u.NewISO+"?dcPath=ha-datacenter&dsName=big"], []byte(slotMarker)) {
		t.Fatal("new ISO not uploaded")
	}
	if s := isoSlot(t, f.puts["/folder/"+u.NewISO+"?dcPath=ha-datacenter&dsName=big"]); s["name"] != name || s["mode"] != "collector" {
		t.Fatalf("new ISO slot %v", s)
	}
	if updateState(t, m, srv) != "running" {
		t.Fatal("card does not show the update")
	}
	// Meanwhile: no VM is added, the collector is not removed.
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-2&name=db01", nil); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "being updated") {
		t.Fatalf("attach during update %d %v", code, out)
	}
	if code, _ := api(t, m, srv, "DELETE", "/api/connections/esx/collector", nil); code != 400 {
		t.Fatal("removed during an update")
	}
	if code, _ := api(t, m, srv, "POST", "/api/connections/esx/collector/update", nil); code != 400 {
		t.Fatal("second update accepted")
	}

	// The new VM reports in (nothing on disk: no id) with the join code of
	// its new image: a new node in the old one's place, its VM again.
	n2, err := isoEnrol(t, m, f, u.NewISO, &RegisterReq{Kind: "collector", Name: name, Version: newBuild}, "192.0.2.99")
	if err != nil || n2.ID == n.ID || colState(m, "esx").NodeID != n2.ID {
		t.Fatalf("re-enrol %v %v", n2, err)
	}
	waitUpdate(t, m, "")
	col = colState(m, "esx")
	if col.Built != newBuild || col.State != "ready" || len(col.VMs) != 1 || col.VMs[0].VM != "vm-1" {
		t.Fatalf("after update %+v", col)
	}
	if cmds := pollCmds(t, m, n2, statusJSON()); len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.VM != "vm-1" || cmds[0].Attach.Password != esxPW {
		t.Fatalf("VM not sent again: %+v", cmds)
	}
	f.mu.Lock()
	deleted := strings.Join(f.deleted, ",")
	_, newKept := f.puts["/folder/"+u.NewISO+"?dcPath=ha-datacenter&dsName=big"]
	f.mu.Unlock()
	if deleted != "[big] "+oldISO || !newKept {
		t.Fatalf("deleted %s; new ISO kept %v", deleted, newKept)
	}
	// Up to date now: nothing more happens.
	from = nCalls(f)
	pollCmds(t, m, n2, running)
	time.Sleep(100 * time.Millisecond)
	if colUpdate(m) != nil || len(callsSince(f, from)) != 0 || updateState(t, m, srv) != "" {
		t.Fatal("updated again")
	}
	steps := map[string]bool{}
	for _, e := range m.tr.Recent(3000) {
		steps[e.Step] = true
		if b, _ := json.Marshal(e); bytes.Contains(b, []byte(esxPW)) || bytes.Contains(b, []byte(m.Enroll)) {
			t.Fatalf("secret in event %s", b)
		}
	}
	for _, s := range []string{"collector.update", "collector.update.upload", "collector.update.remove", "collector.update.create", "collector.update.power-on", "collector.update.enroll", "collector.update.cleanup"} {
		if !steps[s] {
			t.Errorf("no %s event", s)
		}
	}
}

// A copy running through the collector: the update waits, unless someone
// asks for it and confirms the copy is interrupted.
func TestCollectorUpdateWaitsForCopy(t *testing.T) {
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	signIn(m, f)
	name, n := deployedCollector(t, m, srv, f, nil)
	src, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", Version: newBuild, Via: name, Machine: agentMachine("web01", "00:50:56:00:00:21")}, "192.0.2.99")
	if err != nil {
		t.Fatal(err)
	}
	j, _ := readyJob(t, m, src, &Job{Name: "web01"})
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, n, statusJSON())
	if u := colUpdate(m); u != nil {
		t.Fatalf("updated during a copy: %+v", u)
	}
	card := collectorCard(t, m, srv)
	if us := card["update"].(map[string]interface{}); us["state"] != "waiting-copy" || us["job"] != "web01" {
		t.Fatalf("card %v", card)
	}
	code, out := api(t, m, srv, "POST", "/api/connections/esx/collector/update", nil)
	if code != 409 || out["code"] != "busy" || out["job"] != "web01" {
		t.Fatalf("update during copy %d %v", code, out)
	}
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector/update", map[string]bool{"interrupt": true}); code != 200 {
		t.Fatalf("update now %d %v", code, out)
	}
	if u := waitUpdate(t, m, "enroll"); u.Auto {
		t.Fatalf("asked update marked automatic %+v", u)
	}
}

func agentMachine(name, mac string) *inventory.Machine {
	return &inventory.Machine{Hostname: name, OS: "Debian 12", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
		Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}},
		NICs:  []inventory.NIC{{Name: "eth0", MAC: mac}}}
}

// After a manager restart the password is gone: the update waits for the
// sign-in, and says so; a cut-short update is reported, then tried again.
func TestCollectorUpdateNeedsSignInAndSurvivesRestart(t *testing.T) {
	f := newESX(t)
	dir := t.TempDir()
	m, srv := collectorManager(t, dir)
	signIn(m, f)
	name, n := deployedCollector(t, m, srv, f, nil)
	m.mu.Lock()
	m.Options.NoCollectorAutoUpdate = true
	m.mu.Unlock()
	api(t, m, srv, "POST", "/api/options", map[string]bool{"collector_auto_update": true})

	forgetSignins(m) // a manager that has no password after its restart
	m2, srv2 := collectorManager(t, dir)
	m2.cfg.Version = newBuild
	nn := m2.Nodes[n.ID]
	pollCmds(t, m2, nn, statusJSON())
	if u := colUpdate(m2); u != nil {
		t.Fatalf("update without the password: %+v", u)
	}
	if s := updateState(t, m2, srv2); s != "waiting-signin" {
		t.Fatalf("card says %q", s)
	}
	if code, out := api(t, m2, srv2, "POST", "/api/connections/esx/collector/update", nil); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "password") {
		t.Fatalf("update without password %d %v", code, out)
	}
	signIn(m2, f)
	pollCmds(t, m2, nn, statusJSON())
	waitUpdate(t, m2, "enroll")

	// The manager restarts in the middle: reported, the VMs kept.
	m3, srv3 := collectorManager(t, dir)
	m3.cfg.Version = newBuild
	u := colUpdate(m3)
	if u == nil || u.State != "failed" || !strings.Contains(u.Detail, "restarted") || !strings.Contains(u.Detail, "sign in to esx") {
		t.Fatalf("after restart %+v", u)
	}
	if col := m3.Conns["esx"].Collector; col.State != "ready" || col.VMRef == "" {
		t.Fatalf("collector %+v", col)
	}
	// Try again after signing in: it is replaced once more and reports in.
	signIn(m3, f)
	if code, out := api(t, m3, srv3, "POST", "/api/connections/esx/collector/update", nil); code != 200 {
		t.Fatalf("try again %d %v", code, out)
	}
	waitUpdate(t, m3, "enroll")
	if vms := vmsNamed(f, name); len(vms) != 1 {
		t.Fatalf("%d VMs named %s", len(vms), name)
	}
	m3.register(&RegisterReq{Kind: "collector", Name: name, Version: newBuild}, "192.0.2.99")
	waitUpdate(t, m3, "")
	// Every ISO but the one the VM uses is gone.
	f.mu.Lock()
	var isos []string
	for k := range f.puts {
		isos = append(isos, k)
	}
	f.mu.Unlock()
	if len(isos) != 1 || !strings.Contains(isos[0], m3.Conns["esx"].Collector.ISO) {
		t.Fatalf("ISOs left %v (collector uses %s)", isos, m3.Conns["esx"].Collector.ISO)
	}
}

// A failed step leaves the old collector running (or creates it again from
// its ISO), says what failed, keeps the VMs; trying again works.
func TestCollectorUpdateFailures(t *testing.T) {
	for _, c := range []struct{ fail, detail string }{
		{"PUT", "uploading the new ISO"},
		{"Destroy_Task", "deleting the old collector VM"},
		{"CreateVM_Task", "creating the new collector VM"},
		{"PowerOnVM_Task", "starting the new collector VM"},
	} {
		t.Run(c.fail, func(t *testing.T) {
			f := newESX(t)
			m, srv := collectorManager(t, t.TempDir())
			signIn(m, f)
			name, n := deployedCollector(t, m, srv, f, nil)
			oldISO := colState(m, "esx").ISO
			api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-1&name=web01", nil)
			f.mu.Lock()
			f.fail[c.fail] = 1
			f.mu.Unlock()
			pollCmds(t, m, n, statusJSON())
			u := waitUpdate(t, m, "failed")
			if !strings.Contains(u.Detail, c.detail) || !strings.Contains(u.Detail, "injected failure") && c.fail != "PUT" {
				t.Fatalf("detail %q", u.Detail)
			}
			col := colState(m, "esx")
			vms := vmsNamed(f, name)
			if len(vms) != 1 || vms[0].power != "poweredOn" || vms[0].iso != "[big] "+oldISO || col.State != "ready" || col.ISO != oldISO || col.VMRef == "" || len(col.VMs) != 1 {
				t.Fatalf("not back to the old collector: VMs %+v, collector %+v", vms, col)
			}
			if id, _ := f.vm(name); id != col.VMRef {
				t.Fatalf("collector VM %s, recorded %s", id, col.VMRef)
			}
			f.mu.Lock()
			for k := range f.puts {
				if !strings.Contains(k, oldISO) {
					t.Errorf("new ISO left: %s", k)
				}
			}
			f.mu.Unlock()
			card := collectorCard(t, m, srv)
			if us := card["update"].(map[string]interface{}); us["state"] != "failed" || !strings.Contains(fmt.Sprint(us["detail"]), c.detail) {
				t.Fatalf("card %v", card)
			}
			// No automatic retry of a failed update.
			pollCmds(t, m, n, statusJSON())
			if u := colUpdate(m); u.State != "failed" {
				t.Fatalf("retried by itself %+v", u)
			}
			// The old VM, started again, reports in: the card still says what
			// failed. Started again, it was silent first (codeReclaim).
			nodeSilent(m, n.ID)
			m.register(&RegisterReq{Kind: "collector", Name: name, Version: oldBuild}, "192.0.2.99")
			if u := colUpdate(m); u == nil || u.State != "failed" {
				t.Fatalf("failure forgotten %+v", u)
			}
			// Try again.
			if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector/update", nil); code != 200 {
				t.Fatalf("try again %d %v", code, out)
			}
			waitUpdate(t, m, "enroll")
			nodeSilent(m, colState(m, "esx").NodeID) // the old VM is gone
			m.register(&RegisterReq{Kind: "collector", Name: name, Version: newBuild}, "192.0.2.99")
			waitUpdate(t, m, "")
			if col := colState(m, "esx"); col.ISO == oldISO || len(col.VMs) != 1 || col.State != "ready" {
				t.Fatalf("after try again %+v", col)
			}
		})
	}
}

// Nothing to fall back on: the VM could not be created again either. The
// collector is reported failed, the VMs kept; trying again recreates it.
func TestCollectorUpdateCannotRecreate(t *testing.T) {
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	signIn(m, f)
	name, n := deployedCollector(t, m, srv, f, nil)
	api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-1&name=web01", nil)
	f.mu.Lock()
	f.fail["CreateVM_Task"] = 2
	f.mu.Unlock()
	pollCmds(t, m, n, statusJSON())
	u := waitUpdate(t, m, "failed")
	col := colState(m, "esx")
	if col.State != "failed" || col.VMRef != "" || len(col.VMs) != 1 || !strings.Contains(u.Detail, "not running") {
		t.Fatalf("collector %+v update %+v", col, u)
	}
	if len(vmsNamed(f, name)) != 0 {
		t.Fatal("a VM exists")
	}
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector/update", nil); code != 200 {
		t.Fatalf("try again %d %v", code, out)
	}
	waitUpdate(t, m, "enroll")
	m.register(&RegisterReq{Kind: "collector", Name: name, Version: newBuild}, "192.0.2.99")
	waitUpdate(t, m, "")
	if col := colState(m, "esx"); col.State != "ready" || col.VMRef == "" || len(col.VMs) != 1 {
		t.Fatalf("after try again %+v", col)
	}
}

// The new VM does not report in: said like a late deployment. When it
// reports in still running the old build, the image is the problem: said
// so, and not tried again by itself.
func TestCollectorUpdateLateAndStaleImage(t *testing.T) {
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	signIn(m, f)
	name, n := deployedCollector(t, m, srv, f, nil)
	oldISO := colState(m, "esx").ISO
	m.mu.Lock()
	m.collectorWait = 500 * time.Millisecond
	m.mu.Unlock()
	pollCmds(t, m, n, statusJSON())
	deadline := time.Now().Add(10 * time.Second)
	for u := colUpdate(m); u == nil || !u.Late; u = colUpdate(m) {
		if time.Now().After(deadline) {
			t.Fatalf("not late: %+v", u)
		}
		time.Sleep(10 * time.Millisecond)
	}
	card := collectorCard(t, m, srv)
	us := card["update"].(map[string]interface{})
	if us["state"] != "running" || us["late"] != true || !strings.Contains(fmt.Sprint(us["detail"]), "console") {
		t.Fatalf("late card %v", card)
	}
	n, err := isoEnrol(t, m, f, colUpdate(m).NewISO, &RegisterReq{Kind: "collector", Name: name, Version: oldBuild}, "192.0.2.99")
	if err != nil {
		t.Fatal(err)
	}
	u := waitUpdate(t, m, "failed")
	if !strings.Contains(u.Detail, "hcimig-boot.iso") || !strings.Contains(u.Detail, oldBuild) {
		t.Fatalf("detail %q", u.Detail)
	}
	col := colState(m, "esx")
	if col.Built != newBuild || col.State != "ready" {
		t.Fatalf("collector %+v", col)
	}
	f.mu.Lock()
	deleted := strings.Join(f.deleted, ",")
	f.mu.Unlock()
	if deleted != "[big] "+oldISO {
		t.Fatalf("deleted %s", deleted)
	}
	// Not offered again (the image would be the same).
	m.mu.Lock()
	m.Conns["esx"].Collector.Update = nil
	m.mu.Unlock()
	pollCmds(t, m, n, statusJSON())
	if colUpdate(m) != nil || updateState(t, m, srv) != "" {
		t.Fatal("offered again with the same image")
	}
}

// A collector at another site joins with a new join code: a new identity,
// the old node and code are dropped, its VMs follow.
func TestCollectorUpdateRemote(t *testing.T) {
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.WAN.Enabled, m.WAN.PublicAddress = true, "mgr.example.com:443"
	m.mu.Unlock()
	signIn(m, f)
	name, n := deployedCollector(t, m, srv, f, CollectorReq{Remote: true})
	oldCode := colState(m, "esx").JoinCode
	api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-1&name=web01", nil)
	pollCmds(t, m, n, statusJSON())
	u := waitUpdate(t, m, "enroll")
	slot := isoSlot(t, f.puts["/folder/"+u.NewISO+"?dcPath=ha-datacenter&dsName=big"])
	if slot["manager"] == "" || !strings.HasPrefix(slot["manager"], "https://mgr.example.com:443") || slot["enroll"] == "" || slot["enroll"] == m.Enroll {
		t.Fatalf("new ISO slot %v", slot)
	}
	n2, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: newBuild}, "203.0.113.9", slot["enroll"], true)
	if err != nil {
		t.Fatal(err)
	}
	waitUpdate(t, m, "")
	col := colState(m, "esx")
	m.mu.Lock()
	oldNode, revoked, newCode := m.Nodes[n.ID], m.Codes[oldCode].Revoked, m.Codes[col.JoinCode]
	m.mu.Unlock()
	if n2.ID == n.ID || oldNode != nil || col.NodeID != n2.ID || !revoked || col.JoinCode == oldCode || newCode == nil || newCode.Revoked || len(col.VMs) != 1 {
		t.Fatalf("new id %s old %s node kept %v, old code revoked %v, collector %+v", n2.ID, n.ID, oldNode != nil, revoked, col)
	}
	if cmds := pollCmds(t, m, n2, statusJSON()); len(cmds) != 1 || cmds[0].Attach == nil || cmds[0].Attach.VM != "vm-1" {
		t.Fatalf("VM not sent again: %+v", cmds)
	}
}

// Not an update: the collector VM simply restarts (same ISO) in the middle
// of a copy. It reports in again (it keeps nothing on disk, so without its
// id), gets its VMs again, the reader enrols again as the same source, and
// the pass that broke is retried by itself and continues.
func TestCollectorRebootDuringCopy(t *testing.T) {
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	m.silentAfter = 300 * time.Millisecond
	m.retryBackoff = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	c := signIn(m, f)
	code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil)
	if code != 200 {
		t.Fatalf("deploy %d %v", code, out)
	}
	name := out["name"].(string)
	waitState(t, m, "waiting")
	n, _ := m.register(&RegisterReq{Kind: "collector", Name: name, Version: "test"}, "192.0.2.99")
	waitState(t, m, "ready")
	if handled, err := m.attachViaCollector(c, "vm-1", "web01"); !handled || err != nil {
		t.Fatal(handled, err)
	}
	if cmds := pollCmds(t, m, n, statusJSON()); len(cmds) != 1 || cmds[0].Cmd != "attach" {
		t.Fatalf("attach %+v", cmds)
	}
	running := statusJSON(collector.VMStatus{VM: "vm-1", Connection: "esx", Name: "web01", Running: true})
	pollCmds(t, m, n, running)
	// Its reader enrols and a pass runs.
	reader := func() *Node {
		r, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", Version: "test", Via: name, Machine: agentMachine("web01", "00:50:56:00:00:31")}, "192.0.2.99")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	src := reader()
	j, _ := readyJob(t, m, src, &Job{Name: "web01"})
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if cmds := pollCmds(t, m, src, nil); len(cmds) != 1 || cmds[0].Cmd != "sync" || cmds[0].Pass != 1 {
		t.Fatalf("pass 1 %+v", cmds)
	}
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: 1, Log: "disk 0: 40% copied"})

	// The collector VM restarts: it and its reader go silent.
	m.mu.Lock()
	n.LastSeen = time.Now().Add(-time.Hour)
	src.LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	st, detail, retry := j.State, j.Detail, j.RetryAt != nil
	m.mu.Unlock()
	if st != "failed" || !retry || !strings.Contains(detail, "connection lost") {
		t.Fatalf("after the collector went: %s %q retry %v", st, detail, retry)
	}
	// It cannot start again while the reader is gone: it waits for that in its line.
	time.Sleep(20 * time.Millisecond)
	m.schedulerTick()

	// Back: no id, same name.
	n2, err := m.register(&RegisterReq{Kind: "collector", Name: name, Version: "test"}, "192.0.2.99")
	if err != nil || n2.ID != n.ID {
		t.Fatalf("collector came back as %v (%v), was %s", n2, err, n.ID)
	}
	if colState(m, "esx").State != "ready" {
		t.Fatal("not bound")
	}
	if cmds := pollCmds(t, m, n2, statusJSON()); len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.VM != "vm-1" || cmds[0].Attach.Password != esxPW {
		t.Fatalf("attach not sent again: %+v", cmds)
	}
	src2 := reader()
	if src2.ID != src.ID {
		t.Fatalf("reader came back as a new source %s (was %s)", src2.ID, src.ID)
	}
	deadline := time.Now().Add(5 * time.Second)
	var cmds []Command
	for len(cmds) == 0 {
		time.Sleep(20 * time.Millisecond)
		m.schedulerTick()
		cmds = pollCmds(t, m, src2, nil)
		if time.Now().After(deadline) {
			m.mu.Lock()
			t.Fatalf("pass not retried: job %s %q retry %v", j.State, j.Detail, j.RetryAt)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(cmds) != 1 || cmds[0].Cmd != "sync" || cmds[0].Pass <= 1 || j.State != "syncing" || j.Passes[len(j.Passes)-1].Retry == 0 {
		t.Fatalf("retry %+v job %s passes %+v", cmds, j.State, j.Passes)
	}
}

// An address typed on a collector's own console (a network without DHCP) is
// taken over by the manager and built into the collector's image, although
// the build is the same: the collector runs from memory and would lose the
// address at its next restart.
func TestCollectorConsoleAddressIsBuiltIntoItsImage(t *testing.T) {
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	signIn(m, f)
	name, n := deployedCollector(t, m, srv, f, nil)
	// Same build on both sides: nothing to update.
	m.mu.Lock()
	m.cfg.Version = oldBuild
	m.mu.Unlock()
	pollCmds(t, m, n, statusJSON())
	if u := colUpdate(m); u != nil {
		t.Fatalf("an update started without a reason: %+v", u)
	}
	oldISO := colState(m, "esx").ISO

	// It reports in again (restarted: silent first) and says which address
	// was typed on its console.
	nodeSilent(m, n.ID)
	n2, err := isoEnrol(t, m, f, oldISO, &RegisterReq{Kind: "collector", Name: name, Version: oldBuild, IPs: []string{"192.0.2.77"},
		ConsoleNet: &ConsoleNet{IP: "192.0.2.77/24", GW: "192.0.2.1"}}, "192.0.2.77")
	if err != nil || n2.ID != n.ID {
		t.Fatalf("re-enrol: %v", err)
	}
	col := colState(m, "esx")
	if col.IP != "192.0.2.77/24" || col.GW != "192.0.2.1" || !col.Rebuild {
		t.Fatalf("address not taken over: %+v", col)
	}
	// Idle: the image is built again with the address.
	pollCmds(t, m, n2, statusJSON())
	u := waitUpdate(t, m, "enroll")
	if u.NewISO == "" || u.NewISO == oldISO {
		t.Fatalf("no new image: %+v", u)
	}
	slot := isoSlot(t, f.puts["/folder/"+u.NewISO+"?dcPath=ha-datacenter&dsName=big"])
	if slot["ip"] != "192.0.2.77/24" || slot["gw"] != "192.0.2.1" || slot["name"] != name || slot["mode"] != "collector" {
		t.Fatalf("the new image does not carry the address: %v", slot)
	}
	// The new VM reports in with the same address: nothing more to do, and
	// reporting the same address again does not start another rebuild.
	if _, err := m.register(&RegisterReq{Kind: "collector", Name: name, Version: oldBuild, IPs: []string{"192.0.2.77"},
		ConsoleNet: &ConsoleNet{IP: "192.0.2.77/24", GW: "192.0.2.1"}}, "192.0.2.77"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200 && colUpdate(m) != nil; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	col = colState(m, "esx")
	if colUpdate(m) != nil || col.Rebuild || col.ISO != u.NewISO {
		t.Fatalf("after the rebuild: update %+v, collector %+v", colUpdate(m), col)
	}
	pollCmds(t, m, m.Nodes[col.NodeID], statusJSON())
	if colUpdate(m) != nil {
		t.Fatal("a second rebuild started for the same address")
	}
}
