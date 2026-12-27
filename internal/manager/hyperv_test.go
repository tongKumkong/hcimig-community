package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

func hostStatus(listed time.Time, running ...string) json.RawMessage {
	st := collector.Status{Collector: true, Host: &collector.HostInfo{Name: "HV01", OS: "Windows Server 2019 Datacenter", ListedAt: listed, VMs: []collector.HostVM{
		{ID: "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a", Name: "erp-hv", State: "Running", Generation: 2, System: "Windows Server 2022 Standard", CPUs: 4, MemoryMB: 8192, Disks: 2, DiskBytes: 100 << 30,
			Networks: []string{"LAN (VLAN 20)"}, Carries: []*inventory.Carries{{VLAN: 20}}},
		{ID: "11111111-2222-3333-4444-555555555555", Name: "old-app", State: "Off", Generation: 1, Checkpoints: 1, Notes: []string{"has 1 checkpoint(s)"}},
	}}}
	for _, r := range running {
		st.VMs = append(st.VMs, collector.VMStatus{VM: r, Connection: "HV01", Running: true})
	}
	b, _ := json.Marshal(st)
	return b
}

func TestHypervHostListAttachRestart(t *testing.T) {
	dir := t.TempDir()
	m, srv := collectorManager(t, dir)
	m.hostListWait = 300 * time.Millisecond
	n, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, n, hostStatus(time.Now()))

	// The host is a connection to pick VMs from, with no password.
	_, st := api(t, m, srv, "GET", "/api/state", nil)
	var hv map[string]interface{}
	for _, c := range st["connections"].([]interface{}) {
		if c.(map[string]interface{})["kind"] == "hyperv" {
			hv = c.(map[string]interface{})
		}
	}
	if hv == nil || hv["name"] != "HV01" || hv["unlocked"] != true || hv["online"] != true || hv["collector"] != nil ||
		!strings.Contains(hv["about"].(string), "Windows Server 2019") || hv["host"].(map[string]interface{})["vms"].(float64) != 2 {
		t.Fatalf("hyperv connection %v", hv)
	}
	untested := map[string]bool{}
	for _, p := range st["platforms"].([]interface{}) {
		pm := p.(map[string]interface{})
		untested[pm["id"].(string)] = pm["support"] == "untested"
	}
	if untested["hyperv"] || untested["nutanix"] || untested["vmware"] || untested["linux"] {
		t.Fatalf("platforms %v", st["platforms"])
	}
	code, vms := api(t, m, srv, "GET", "/api/connections/HV01/vms", nil)
	rows, _ := vms["vms"].([]interface{})
	if code != 200 || len(rows) != 2 || rows[0].(map[string]interface{})["name"] != "erp-hv" || rows[0].(map[string]interface{})["power"] != "poweredOn" ||
		rows[1].(map[string]interface{})["snapshots"] != true {
		t.Fatalf("%d %v", code, vms)
	}
	// Its networks are in the list, to be chosen for before it is added (mapping.go).
	_, nets := api(t, m, srv, "POST", "/api/mappings/networks", map[string]interface{}{"match": map[string]string{"connection": "HV01"}})
	if b, _ := json.Marshal(nets["networks"]); string(b) != `[{"carries":{"vlan":20},"name":"LAN (VLAN 20)","vms":1}]` {
		t.Fatalf("the networks: %v", nets)
	}
	// Named by its guest; one whose guest says nothing by its generation, which
	// the list for a plan does not take for a system's name.
	if a, b := rows[0].(map[string]interface{})["guest"], rows[1].(map[string]interface{})["guest"]; a != "Windows Server 2022 Standard" || b != "Generation 1" {
		t.Fatalf("the systems: %v, %v", a, b)
	}
	if _, csv := apiGet(t, m, srv.URL+"/api/connections/HV01/vms?format=csv"); !strings.Contains(string(csv), ",Windows Server 2022,") || strings.Contains(string(csv), "Generation") ||
		!strings.Contains(string(csv), "the list does not say which system runs in it") {
		t.Fatalf("the CSV:\n%s", csv)
	}

	// An old list is refreshed: the host is asked, the answer waited for.
	m.mu.Lock()
	n.Status = hostStatus(time.Now().Add(-time.Minute))
	m.mu.Unlock()
	go func() {
		time.Sleep(50 * time.Millisecond)
		cmds := pollCmds(t, m, n, nil)
		if len(cmds) == 0 || cmds[0].Cmd != "list-vms" {
			t.Errorf("host not asked for its list: %+v", cmds)
		}
		pollCmds(t, m, n, hostStatus(time.Now()))
	}()
	code, vms = api(t, m, srv, "GET", "/api/connections/HV01/vms", nil)
	if code != 200 || vms["listed_at"] == nil {
		t.Fatalf("%d %v", code, vms)
	}
	time.Sleep(100 * time.Millisecond)

	// Attach goes to the host agent, with no login.
	if code, r := api(t, m, srv, "POST", "/api/connections/HV01/attach?vm=6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a&name=erp-hv", nil); code != 200 {
		t.Fatalf("attach %d %v", code, r)
	}
	cmds := pollCmds(t, m, n, nil)
	if len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.Kind != "hyperv" || cmds[0].Attach.Password != "" || cmds[0].Attach.Name != "erp-hv" {
		t.Fatalf("commands %+v", cmds)
	}

	// The machine it reads shows up as a source; a job records the support level.
	src, _ := m.register(&RegisterReq{Kind: "agent", Name: "erp-hv", Via: "HV01", Machine: &inventory.Machine{Platform: "hyperv", Firmware: "uefi",
		Disks: []inventory.Disk{{Name: "Hard disk SCSI 0:0", Size: 1 << 30, Boot: true}}, NICs: []inventory.NIC{{MAC: "00:15:5d:00:00:01"}}}}, "10.1.1.5")
	j, err := m.CreateJob(&Job{SourceNode: src.ID})
	if err != nil {
		t.Fatal(err)
	}
	pf := strings.Join(Preflight(m.Nodes[src.ID].Machine), "\n")
	if strings.Contains(pf, "nothing on it looks bootable") {
		t.Fatalf("agentless source warned about its boot signature: %s", pf)
	}
	// The route is tested (the lab runs up to 2026-12-10): its jobs carry
	// no "Untested" line.
	for _, e := range m.tr.Recent(500) {
		if e.Job == j.ID && e.Step == "platform" && strings.Contains(e.Msg, "Untested") {
			t.Fatalf("a tested route's job says Untested: %s", e.Msg)
		}
	}
	snap, _ := m.snapshot(j.ID)
	if strings.Contains(snap.versions, "untested") || !strings.Contains(snap.versions, `platform  hyperv "HV01"`) {
		t.Fatalf("versions.txt: %s", snap.versions)
	}

	// A finished cutover: the host agent is told to give this job's
	// reference points on the source VM back (there is no next copy).
	m.mu.Lock()
	m.Nodes[src.ID].Conn, m.Nodes[src.ID].VMRef = "HV01", "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"
	j.VM = &dest.VM{ID: "1", Name: "mig_erp-hv"}
	drv, derr := m.driverFor(j)
	if derr != nil {
		m.mu.Unlock()
		t.Fatal(derr)
	}
	m.cutoverDone(j, drv, true)
	m.mu.Unlock()
	rel := pollCmds(t, m, n, nil)
	if len(rel) != 1 || rel[0].Cmd != "release" || rel[0].Job != j.ID || rel[0].VM != "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a" || rel[0].Connection != "HV01" {
		t.Fatalf("after a cutover the host agent got %+v", rel)
	}
	// The host agent's answer reaches this job's record (it has no job of
	// its own; the job's source is on its connection). A line it files
	// under a job that is not on its connection does not.
	m.mu.Lock()
	other := &Job{ID: "ffffffffff", Name: "not-on-this-host", Created: time.Now()}
	m.Jobs[other.ID] = other
	m.mu.Unlock()
	now := time.Now()
	if code, acked := ship(t, srv, n, "hostS",
		trace.Event{Seq: 1, T: now, Level: trace.Info, Job: j.ID, Step: "source.refpoint-remove", Msg: "reference point Microsoft:AA removed"},
		trace.Event{Seq: 2, T: now, Level: trace.Info, Job: other.ID, Msg: "filed under a job of another connection"}); code != 200 || acked != 2 {
		t.Fatalf("ship: %d acked %d", code, acked)
	}
	var mine, others bool
	for _, e := range readEvents(t, m.store.jobPath(j.ID)) {
		if e.NodeID == n.ID && e.Msg == "reference point Microsoft:AA removed" && e.F["claimed_job"] == nil {
			mine = true
		}
	}
	for _, e := range readEvents(t, m.store.jobPath(other.ID)) {
		if e.NodeID == n.ID {
			others = true
		}
	}
	if !mine || others {
		t.Fatalf("the host agent's line in its job's record: %v; a line in a job of another connection: %v", mine, others)
	}

	// Manager restart: the host and its VM are remembered and sent again
	// when the host reports in without it (host agent restarted).
	srv.Close()
	m2, _ := collectorManager(t, dir)
	m2.mu.Lock()
	c2 := m2.Conns["HV01"]
	m2.mu.Unlock()
	if c2 == nil || c2.Kind != "hyperv" || c2.Collector == nil || len(c2.Collector.VMs) != 1 {
		t.Fatalf("after restart: %+v", c2)
	}
	// The host agent's service proves itself with its node file.
	m2.mu.Lock()
	secret := m2.Nodes[n.ID].Secret
	m2.mu.Unlock()
	n2, err := m2.register(&RegisterReq{ID: n.ID, Secret: secret, Kind: "hyperv-host", Name: "HV01"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	if n2.ID != n.ID {
		t.Fatalf("host got a new identity %s != %s", n2.ID, n.ID)
	}
	cmds = pollCmds(t, m2, n2, hostStatus(time.Now()))
	if len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.VM != "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a" {
		t.Fatalf("re-attach %+v", cmds)
	}
	// Reported running: not sent again.
	if cmds = pollCmds(t, m2, n2, hostStatus(time.Now(), "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a")); len(cmds) != 0 {
		t.Fatalf("sent again %+v", cmds)
	}

	// Detach stops it on the host and forgets it.
	if err := m2.detachVM(c2, "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"); err != nil {
		t.Fatal(err)
	}
	cmds = pollCmds(t, m2, n2, nil)
	if len(cmds) != 1 || cmds[0].Cmd != "detach" || len(c2.Collector.VMs) != 0 {
		t.Fatalf("detach %+v, vms %v", cmds, c2.Collector.VMs)
	}

	// Host silent: adding says so.
	m2.mu.Lock()
	n2.LastSeen = time.Now().Add(-time.Hour)
	m2.mu.Unlock()
	if err := m2.attachVM(c2, "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a", "erp-hv"); err == nil || !strings.Contains(err.Error(), "not reporting") {
		t.Fatalf("attach to a silent host: %v", err)
	}
}

func TestNutanixSignInAndReaderCommand(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	// Nothing listens there: the sign-in must fail with a plain message that
	// names the address and never the password.
	code, r := api(t, m, srv, "POST", "/api/connections", map[string]string{"kind": "nutanix", "url": "https://127.0.0.1:1", "user": "admin", "password": "Nx-secret-1"})
	msg, _ := r["error"].(string)
	if code != 400 || !strings.Contains(msg, "could not sign in") || !strings.Contains(msg, "127.0.0.1:1") || strings.Contains(msg, "Nx-secret-1") {
		t.Fatalf("%d %v", code, r)
	}
	if code, _ := api(t, m, srv, "POST", "/api/connections", map[string]string{"kind": "hyperv", "url": "x", "user": "u", "password": "p"}); code != 400 {
		t.Fatalf("hyperv sign-in: %d", code)
	}
	_, e := api(t, m, srv, "GET", "/api/enroll", nil)
	if !strings.Contains(e["hyperv"].(string), "hyperv-host --manager") || !strings.Contains(e["nutanix"].(string), "--nutanix") {
		t.Fatalf("enroll %v", e)
	}
	// The plug-in point already builds the reader's command line.
	args, stdin, _ := nutanixKind{}.agentArgs(m, &Connection{URL: "https://prism:9440", User: "admin", password: "pw"}, "uuid-1", "app")
	if strings.Join(args[:6], " ") != "agent --nutanix https://prism:9440 --vm uuid-1 --nutanix-cred-stdin" || stdin != "admin\npw\n" {
		t.Fatalf("%v %q", args, stdin)
	}
}

// hcimig is removed from a Hyper-V host (by hand, or from the console) while
// a migration that is not finished reads its VM through that host, and the
// service is installed there again later: the migration is told at the
// removal, and gets its reader back at the new install. The manager forgot
// the host with its list of VMs, and the migration stayed without a reader
// for ever (the lab, 2026-12-07). A finished migration gets none.
func TestHypervHostInstalledAgainGivesMigrationsTheirReaderBack(t *testing.T) {
	dir := t.TempDir()
	m, _ := collectorManager(t, dir)
	const vm, vmDone = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a", "11111111-2222-3333-4444-555555555555"
	n, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, n, hostStatus(time.Now()))
	mk := func(name, ref string) *Job {
		src, err := m.register(&RegisterReq{Kind: "agent", Name: name, Via: "HV01", Machine: &inventory.Machine{Platform: "hyperv", Firmware: "uefi",
			Disks: []inventory.Disk{{Name: "Hard disk SCSI 0:0", Size: 1 << 30, Boot: true}}, NICs: []inventory.NIC{{MAC: "00:15:5d:00:00:01"}}}}, "10.1.1.5")
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: src.ID})
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		m.Nodes[src.ID].Conn, m.Nodes[src.ID].VMRef = "HV01", ref
		m.Conns["HV01"].Collector.VMs = append(m.Conns["HV01"].Collector.VMs, CollectorVM{VM: ref, Name: name})
		m.mu.Unlock()
		return j
	}
	open, done := mk("erp-hv", vm), mk("old-app", vmDone)
	m.mu.Lock()
	done.State = "done"
	// The host reports that hcimig was removed from it.
	m.forgetHost(n)
	gone := m.Conns["HV01"] == nil && m.Nodes[n.ID] == nil
	told := strings.Contains(strings.Join(open.Log, "\n"), "hcimig was removed from the Hyper-V host HV01")
	toldDone := strings.Contains(strings.Join(done.Log, "\n"), "was removed from the Hyper-V host")
	m.mu.Unlock()
	if !gone || !told || toldDone {
		t.Fatalf("after the removal: host and connection forgotten=%v, the open migration told=%v, the finished one told=%v", gone, told, toldDone)
	}
	// Installed again: a new node, the same name (and, as a new install
	// brings one, a new join code: the test's helper keeps one per name).
	if v, ok := imageCodes.Load(m.cfg.DataDir); ok {
		v.(*sync.Map).Delete("hyperv-host/HV01")
	}
	n2, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	c := m.Conns["HV01"]
	var vms []CollectorVM
	if c != nil && c.Collector != nil {
		vms = append(vms, c.Collector.VMs...)
	}
	back := strings.Contains(strings.Join(open.Log, "\n"), "reported in again: the reader of this migration's VM is started on it again")
	m.mu.Unlock()
	if len(vms) != 1 || vms[0].VM != vm || vms[0].Name != "erp-hv" || !back {
		t.Fatalf("after the new install the host reads %+v (want the open migration's VM only), said so in its record: %v", vms, back)
	}
	cmds := pollCmds(t, m, n2, hostStatus(time.Now()))
	if len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.VM != vm {
		t.Fatalf("the new host service was sent %+v, want the attach of the open migration's VM", cmds)
	}
	// A restart of the service (the host is known; it proves itself with
	// its node file): nothing is added.
	m.mu.Lock()
	c.Collector.VMs = nil
	id3, secret3 := n2.ID, n2.Secret
	m.mu.Unlock()
	if _, err := m.register(&RegisterReq{ID: id3, Secret: secret3, Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	n3 := len(m.Conns["HV01"].Collector.VMs)
	m.mu.Unlock()
	if n3 != 0 {
		t.Fatalf("a host the manager knows got %d VM(s) added at a restart of its service", n3)
	}
}

// Asked for so many hosts, one command is good for that many: every node of a
// cluster runs the same line. Without that word it stays one host, one code.
func TestOneCommandForTheNodesOfACluster(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	codeOf := func(out map[string]interface{}, field string) string {
		cmd, _ := out[field].(string)
		got := reEnrollCode.FindStringSubmatch(cmd)
		if got == nil {
			t.Fatalf("no code in %s: %q", field, cmd)
		}
		return got[1]
	}
	st, out := api(t, m, srv, "GET", "/api/enroll?hyperv_hosts=3", nil)
	if st != 200 {
		t.Fatalf("%d %v", st, out)
	}
	code := codeOf(out, "hyperv")
	all, _ := out["hyperv_cluster"].(string)
	if codeOf(out, "hyperv_cluster") != code || !strings.HasPrefix(all, "Invoke-Command -ComputerName (Get-ClusterNode).Name -ScriptBlock { ") || strings.Count(all, "{") != strings.Count(all, "}") {
		t.Fatalf("the line for all nodes: %s", all)
	}
	if hc := out["hyperv_code"].(map[string]interface{}); hc["max_uses"].(float64) != 3 || hc["uses"].(float64) != 0 {
		t.Fatalf("%v", hc)
	}
	for i, name := range []string{"HV01", "HV02", "HV03", "HV04"} {
		_, err := m.registerWith(&RegisterReq{Kind: "hyperv-host", Name: name, Version: "test"}, fmt.Sprintf("192.0.2.%d", 11+i), code, false)
		if (err == nil) != (i < 3) {
			t.Fatalf("%s, the %d. host: %v", name, i+1, err)
		}
	}
	if len(m.Conns) != 3 {
		t.Fatalf("%d connections", len(m.Conns))
	}
	// Used up: another one. One host: a code of its own, for one.
	if _, out := api(t, m, srv, "GET", "/api/enroll?hyperv_hosts=3", nil); codeOf(out, "hyperv") == code {
		t.Fatal("the used code is shown again")
	}
	_, one := api(t, m, srv, "GET", "/api/enroll", nil)
	if hc := one["hyperv_code"].(map[string]interface{}); hc["max_uses"].(float64) != 1 || one["hyperv_cluster"] != nil {
		t.Fatalf("without a number: %v %v", hc, one["hyperv_cluster"])
	}
	for _, bad := range []string{"0", "65", "all"} {
		if st, _ := api(t, m, srv, "GET", "/api/enroll?hyperv_hosts="+bad, nil); st != 400 {
			t.Errorf("hyperv_hosts=%s: %d", bad, st)
		}
	}
}

// The lab, 2026-12-26: after cutovers onto new VMs that a person had made,
// hcimig's reference points were still on the source VMs. There is no next
// copy, whoever operates the destination: what was kept on the source's
// platform for one is given back.
func TestWhatWasKeptForTheNextCopyIsGivenBackOnEveryDestination(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	host, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "192.0.2.5")
	if err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, host, hostStatus(time.Now()))
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Conns["pe"] = &Connection{Name: "pe", Kind: "nutanix", URL: "https://192.0.2.6:9440"}
	for _, to := range []string{"d", "hand"} {
		for conn, platform := range map[string]string{"HV01": "hyperv", "pe": "nutanix"} {
			id := to + "-" + platform
			src := r.source("src-"+id, "", true, "")
			src.Conn, src.Machine.Platform = conn, platform
			host.queue, m.Conns["pe"].Kept = nil, nil
			j := r.cut(t, id, "", func(j *Job) { j.Destination = to })
			told, kept := ordersOf(host, "release"), m.Conns["pe"].Kept
			switch {
			case platform == "hyperv" && (len(told) != 1 || told[0].Job != j.ID || told[0].VM != src.VMRef || told[0].Connection != "HV01" || len(kept) != 0):
				t.Errorf("%s: the host was told %+v (Nutanix: %d)", id, told, len(kept))
			case platform == "nutanix" && (len(kept) != 1 || kept[0].VM != src.VMRef || len(told) != 0):
				t.Errorf("%s: to be taken from the cluster: %d (Hyper-V: %+v)", id, len(kept), told)
			case platform == "hyperv" && !loggedIn(j, "is told to remove the change tracking reference points"):
				t.Errorf("%s: the record does not say it: %v", id, j.Log)
			}
		}
	}
}
