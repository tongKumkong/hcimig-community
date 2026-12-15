package manager

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// nodeSilent: node id has not reported for two minutes (its machine
// restarted, or it was stopped).
func nodeSilent(m *Manager, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.Nodes[id]; n != nil {
		n.LastSeen = time.Now().Add(-2 * time.Minute)
	}
}

// nodeSilentNamed: nodeSilent for the node of that kind and name.
func nodeSilentNamed(m *Manager, kind, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.Nodes {
		if n.Kind == kind && n.Name == name {
			n.LastSeen = time.Now().Add(-2 * time.Minute)
		}
	}
}

var reEnrollCode = regexp.MustCompile(`HCIMIG_ENROLL='([^']+)'`)

// hypervCodeOf: the join code in the Hyper-V host command of Add a machine,
// as the account with session tok gets it.
func hypervCodeOf(t *testing.T, w *auditWorld, tok string) string {
	t.Helper()
	code, body := w.call("GET", "/api/enroll", tok, "")
	if code != 200 {
		t.Fatalf("GET /api/enroll: %d %s", code, body)
	}
	var out map[string]interface{}
	json.Unmarshal([]byte(body), &out)
	cmd, _ := out["hyperv"].(string)
	mm := reEnrollCode.FindStringSubmatch(cmd)
	if mm == nil {
		t.Fatalf("no join code in the Hyper-V command %q", cmd)
	}
	return mm[1]
}

// The Hyper-V host code an operator gets from Add a machine binds only a
// Hyper-V connection in that operator's scope: with it, the host of a
// connection outside the scope is not taken over, also when that host is
// silent. A new host it enrols is the operator's own connection; an
// admin's code still re-binds a silent host by its name (a new install).
func TestSecfix2HypervCodeOnlyInItsAccountScope(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	m.mu.Lock()
	m.Nodes["hvB"] = &Node{ID: "hvB", Kind: "hyperv-host", Name: "hv-bravo", Secret: "sB", Remote: "192.0.2.50:1",
		LastSeen: time.Now().Add(-2 * time.Minute), wake: make(chan struct{}, 1)}
	m.Conns["hv-bravo"] = &Connection{Name: "hv-bravo", Kind: "hyperv",
		Collector: &Collector{Name: "hv-bravo", NodeID: "hvB", State: "ready", VMs: []CollectorVM{{VM: "guid-1", Name: "dc1"}}}}
	m.mu.Unlock()

	hv := hypervCodeOf(t, w, w.opA)
	req := `{"kind":"hyperv-host","name":"hv-bravo","version":"x"}`
	if c, b := nodeCall(t, w.url, "/api/node/register", "", "", hv, req); c == 200 {
		t.Fatalf("the operator's Hyper-V code enrolled the host of a connection outside its scope: %s", b)
	}
	m.mu.Lock()
	bound := m.Conns["hv-bravo"].Collector.NodeID
	m.mu.Unlock()
	if bound != "hvB" {
		t.Fatalf("hv-bravo now served by %s", bound)
	}

	// The legitimate use: a new host of the operator's own.
	m.guard = newGuard(func() time.Time { return m.now() }) // the refusal above counted against this address
	c, b := nodeCall(t, w.url, "/api/node/register", "", "", hv, `{"kind":"hyperv-host","name":"hv-alpha2","version":"x"}`)
	if c != 200 {
		t.Fatalf("the operator's own new Hyper-V host: %d %s", c, b)
	}
	m.mu.Lock()
	nc := m.Conns["hv-alpha2"]
	in := nc != nil && m.connIn(m.Accounts["opa"], nc.Name)
	m.mu.Unlock()
	if !in {
		t.Fatalf("the new host's connection is not in the operator's scope: %+v", nc)
	}

	// An admin's code re-binds the silent host (installed again).
	hvAdmin := hypervCodeOf(t, w, m.Admin)
	if c, b := nodeCall(t, w.url, "/api/node/register", "", "", hvAdmin, req); c != 200 {
		t.Fatalf("an admin's Hyper-V code for a silent host: %d %s", c, b)
	}
	m.mu.Lock()
	bound = m.Conns["hv-bravo"].Collector.NodeID
	m.mu.Unlock()
	if bound == "hvB" {
		t.Fatal("the admin's new install was not bound to its connection")
	}
}

// collectorISOWorld: a deployed collector, the join code in its ISO, and
// the real collector enrolled from 10.9.9.9 and reporting.
func collectorISOWorld(t *testing.T) (*Manager, string, string, *Node) {
	t.Helper()
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	signIn(m, f)
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil); code != 200 {
		t.Fatalf("deploy %d %v", code, out)
	}
	col := waitState(t, m, "waiting")
	f.mu.Lock()
	iso := f.puts["/folder/hcimig/"+col.Name+".iso?dcPath=ha-datacenter&dsName=big"]
	f.mu.Unlock()
	slot := isoSlot(t, iso)
	real, err := m.registerWith(&RegisterReq{Kind: "collector", Name: col.Name, Version: "test", IPs: []string{"10.9.9.9"}}, "10.9.9.9", slot["enroll"], false)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, m, "ready")
	pollCmds(t, m, real, statusJSON())
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-1&name=web01", nil); code != 200 {
		t.Fatalf("attach %d %v", code, out)
	}
	pollCmds(t, m, real, statusJSON()) // takes the attach
	return m, col.Name, slot["enroll"], real
}

// The join code in a collector's ISO does not displace the collector once
// it has enrolled: not while it reports (from any network, also after the
// code's 24 hours), and not from another network while it is silent. The
// real collector keeps its secret and gets its attach; nothing goes to
// the claimant.
func TestSecfix2CollectorISOCodeDoesNotTakeOver(t *testing.T) {
	m, name, code, real := collectorISOWorld(t)
	m.mu.Lock()
	id, secret := real.ID, real.Secret
	later := time.Now().Add(25 * time.Hour)
	m.now = func() time.Time { return later }
	m.mu.Unlock()
	for _, remote := range []string{"203.0.113.7", "10.9.9.200"} {
		if n, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: "test"}, remote, code, false); err == nil {
			t.Fatalf("the ISO's code took the place of the reporting collector from %s (node %s)", remote, n.ID)
		}
	}
	nodeSilent(m, id)
	if n, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: "test"}, "203.0.113.7", code, false); err == nil {
		t.Fatalf("the ISO's code took the place of the silent collector from another network (node %s)", n.ID)
	}
	m.mu.Lock()
	bound, still := m.Conns["esx"].Collector.NodeID, m.Nodes[id].Secret == secret
	m.mu.Unlock()
	if bound != id || !still {
		t.Fatalf("bound %s (want %s), real secret kept %v", bound, id, still)
	}
	if _, err := m.poll(id, secret, statusJSON(), 10*time.Millisecond); err != nil {
		t.Fatalf("the real collector is refused: %v", err)
	}
}

// The legitimate twins: the collector program started again on its
// machine proves itself with the secret it kept (--node-file) while it
// still counts as reporting; the collector VM restarted from its ISO (it
// was silent) comes back with the ISO's code from its own network, as the
// same node, the reclaim is audited, and its VM is sent again with the
// connection's sign-in.
func TestSecfix2CollectorRestartsStillRejoin(t *testing.T) {
	m, name, code, real := collectorISOWorld(t)
	m.mu.Lock()
	id, secret := real.ID, real.Secret
	m.mu.Unlock()
	again, err := m.registerWith(&RegisterReq{ID: id, Secret: secret, Kind: "collector", Name: name, Version: "test"}, "10.9.9.9", code, false)
	if err != nil || again.ID != id {
		t.Fatalf("the program started again with its kept secret: %v", err)
	}
	nodeSilent(m, id)
	back, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: "test"}, "10.9.9.10", code, false)
	if err != nil || back.ID != id {
		t.Fatalf("the collector VM restarted from its ISO: %v", err)
	}
	cmds := pollCmds(t, m, back, statusJSON())
	if len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.Password != esxPW {
		t.Fatalf("after its restart the collector got %+v", cmds)
	}
	if a := auditText(t, m); !strings.Contains(a, "node.reclaimed") || !strings.Contains(a, "join code") {
		t.Fatal("the reclaim by join code is not audited")
	}
}

// An install code made for an account binds its agent to a platform VM
// only on a connection in that account's scope: an agent that names
// another scope's VM stays an agent of its own and is not that VM's
// source. The install code does not answer /api/node/role, and a machine
// started from the boot image is bound to an HCI source record only when
// it enrolled with the code the manager gave that VM.
func TestSecfix2InstallCodeDoesNotBindForeignVM(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	if code, b := w.call("GET", "/api/enroll", w.opA, ""); code != 200 {
		t.Fatalf("GET /api/enroll as opa: %d %s", code, b)
	}
	m.mu.Lock()
	ic := m.installCodes["opa|24h"].code
	bravoURL, alphaURL := m.Conns["vc-bravo"].URL, m.Conns["vc-alpha"].URL
	m.mu.Unlock()
	reg := func(name, mac, ref, url string) *Node {
		t.Helper()
		body := `{"kind":"agent","name":"` + name + `","version":"x","macs":["` + mac + `"],"vm_ref":"` + ref + `","source_url":"` + url + `",` +
			`"machine":{"hostname":"` + name + `","platform":"vmware","os":"linux","firmware":"bios","cpus":1,"memory_mb":512,"nics":[{"name":"eth0","mac":"` + mac + `"}],"disks":[{"name":"sda","size":1073741824,"boot":true}]}}`
		code, resp := nodeCall(t, w.url, "/api/node/register", "", "", ic, body)
		if code != 200 {
			t.Fatalf("register %s: %d %s", name, code, resp)
		}
		var out struct{ ID string }
		json.Unmarshal([]byte(resp), &out)
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.Nodes[out.ID]
	}
	planted := reg("planted", "02:00:00:00:07:07", "vm-77", bravoURL)
	m.mu.Lock()
	conn, added := planted.Conn, m.addedOf("vc-bravo")["vm-77"]
	m.mu.Unlock()
	if conn != "" || added != "" {
		t.Fatalf("an install code of opa bound its agent to vc-bravo/vm-77 (conn %q, listed as added by %q)", conn, added)
	}
	// The legitimate twin: a reader the operator runs for a VM of its own
	// connection is that VM.
	own := reg("reader-alpha", "02:00:00:00:07:08", "vm-5", alphaURL)
	m.mu.Lock()
	conn = own.Conn
	m.mu.Unlock()
	if conn != "vc-alpha" {
		t.Fatalf("a reader of the operator's own connection was not bound to it: %q", conn)
	}

	// HCI source: the install code gets no role answer; a machine with
	// the record's MACs and an install code is not bound to it.
	mac := "fe:fc:fe:10:02:02"
	m.mu.Lock()
	m.Conns["hci-bravo"] = &Connection{Name: "hci-bravo", Kind: "hci", URL: "https://127.0.0.1:1/hci"}
	m.HCISources = map[string]*HCISource{"r1": {ID: "r1", Conn: "hci-bravo", VMID: "202", Name: "web02", MACs: []string{mac},
		State: hsStarting, Created: time.Now(), Changes: []HCIChange{{What: "power", State: "done"}}}}
	m.guard = newGuard(func() time.Time { return m.now() })
	m.mu.Unlock()
	if code, body := nodeCall(t, w.url, "/api/node/role", "", "", ic, `{"macs":["`+mac+`"]}`); code == 200 {
		t.Fatalf("an install code got a role answer: %s", body)
	}
	boot := `{"kind":"agent","name":"web02","version":"x","macs":["` + mac + `"],"machine":{"hostname":"web02","boot_image":true,"nics":[{"name":"eth0","mac":"` + mac + `"}]}}`
	m.guard = newGuard(func() time.Time { return m.now() })
	if code, resp := nodeCall(t, w.url, "/api/node/register", "", "", ic, boot); code != 200 {
		t.Fatalf("register: %d %s", code, resp)
	}
	m.mu.Lock()
	rec := m.HCISources["r1"].NodeID
	m.mu.Unlock()
	if rec != "" {
		t.Fatalf("a machine enrolled with an install code was bound to the HCI source record (node %s)", rec)
	}
	// The legitimate twin: the VM the manager started asks with the new
	// VMs' key, gets its code, and is bound with it.
	m.mu.Lock()
	delete(m.Nodes, m.HCISources["r1"].NodeID)
	for id, n := range m.Nodes {
		if n.Name == "web02" {
			delete(m.Nodes, id)
		}
	}
	m.mu.Unlock()
	code, body := nodeCall(t, w.url, "/api/node/role", "", "", rkey(m), `{"macs":["`+mac+`"]}`)
	var a RoleAnswer
	json.Unmarshal([]byte(body), &a)
	if code != 200 || a.Role != "source" || a.Enroll == "" {
		t.Fatalf("the VM's own ask: %d %s", code, body)
	}
	if code, resp := nodeCall(t, w.url, "/api/node/register", "", "", a.Enroll, boot); code != 200 {
		t.Fatalf("register with its code: %d %s", code, resp)
	}
	m.mu.Lock()
	rec = m.HCISources["r1"].NodeID
	ok := rec != "" && m.Nodes[rec] != nil && m.Nodes[rec].Conn == "hci-bravo"
	m.mu.Unlock()
	if !ok {
		t.Fatalf("the HCI source VM with its own code was not bound (record node %q)", rec)
	}
}

// copiedWorld: a source agent inside its machine that keeps a new secret
// (knows "rekey"), and a job for it.
func copiedWorld(t *testing.T) (*Manager, *Node, *Job) {
	t.Helper()
	m, _ := testManager(t)
	src, err := m.register(&RegisterReq{Kind: "agent", Name: "app01", Knows: []string{"rekey"},
		AgentFiles: &inventory.AgentFiles{OS: "linux", Program: "/usr/local/sbin/hcimig", InGuest: true},
		Machine: &inventory.Machine{Hostname: "app01",
			NICs:  []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:41"}},
			Disks: []inventory.Disk{{Index: 0, Name: "sda", Size: 20 << 30}}}}, "192.0.2.41")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: src.ID, Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	return m, src, j
}

// rekeyOf: the new secret in a rekey command (read from its JSON).
func rekeyOf(cmds []Command) string {
	for _, c := range cmds {
		if c.Cmd != "rekey" {
			continue
		}
		b, _ := json.Marshal(c)
		var f map[string]interface{}
		json.Unmarshal(b, &f)
		s, _ := f["secret"].(string)
		return s
	}
	return ""
}

// The node file of a source agent is on the disks hcimig copies. After a
// copy ends, the source is handed a new secret; once it uses it, the old
// one (what the new VM's or a test VM's disks hold) can neither poll,
// report nor enrol, and an order queued for the source (the cutover's
// shutdown) stays for the source. An agent inside its machine is not
// taken at its word that its machine is off.
func TestSecfix2CopiedSourceSecretIsDead(t *testing.T) {
	m, src, j := copiedWorld(t)
	m.mu.Lock()
	id, old := src.ID, src.Secret
	j.State = "syncing"
	m.mu.Unlock()
	if err := m.report(id, old, &Report{Job: j.ID, Done: true}); err != nil {
		t.Fatal(err)
	}
	cmds, err := m.poll(id, old, nil, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	fresh := rekeyOf(cmds)
	if fresh == "" || fresh == old {
		t.Fatalf("no new secret after the copy ended: %+v", cmds)
	}
	if _, err := m.poll(id, fresh, nil, 10*time.Millisecond); err != nil {
		t.Fatalf("the source with its new secret: %v", err)
	}
	m.mu.Lock()
	j.State = "cutover"
	j.VM = &dest.VM{ID: "vm-new", MACs: []string{"fe:fc:fe:00:00:51"}}
	m.enqueue(src, Command{Cmd: "uninstall", Job: j.ID, Pass: j.PassNo, Shutdown: true})
	m.mu.Unlock()
	if got, err := m.poll(id, old, nil, 10*time.Millisecond); err == nil {
		t.Fatalf("the copied secret polled as the source and took %+v", got)
	}
	if err := m.report(id, old, &Report{Job: j.ID, SourceOff: true}); err == nil {
		t.Fatal("the copied secret reported as the source")
	}
	if _, err := m.registerWith(&RegisterReq{ID: id, Secret: old, Kind: "agent", Name: "app01",
		Machine: &inventory.Machine{Hostname: "app01", NICs: []inventory.NIC{{Name: "eth0", MAC: "fe:fc:fe:00:00:61"}}}}, "198.51.100.9", "", false); err == nil {
		t.Fatal("the copied secret enrolled as the source")
	}
	left, err := m.poll(id, fresh, nil, 10*time.Millisecond)
	if err != nil || len(left) != 1 || left[0].Cmd != "uninstall" {
		t.Fatalf("the source's own order: %+v %v", left, err)
	}
	// Its own word that its machine is off is not taken from an agent
	// inside the machine.
	if err := m.report(id, fresh, &Report{Job: j.ID, SourceOff: true}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	off := j.SrcOffFirst
	m.mu.Unlock()
	if off {
		t.Fatal("an agent inside its machine was taken at its word that the machine is off")
	}
}

// The legitimate twins: until the source uses its new secret its present
// one still works (a lost answer does not cut it off); an agent that
// updated itself enrols again with the secret in its node file; a reader
// through a platform (no secret on the copied disks) keeps its secret and
// its word that the VM is off is taken.
func TestSecfix2SourceKeepsWorkingOverRekey(t *testing.T) {
	m, src, j := copiedWorld(t)
	m.mu.Lock()
	id, old := src.ID, src.Secret
	m.mu.Unlock()
	m.report(id, old, &Report{Job: j.ID, Done: true})
	cmds, err := m.poll(id, old, nil, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	fresh := rekeyOf(cmds)
	if fresh == "" || strings.Contains(string(m.view(stateOpts{})), fresh) {
		t.Fatal("no new secret, or the new secret is in the console's state")
	}
	// The answer was lost: the source polls with its present secret.
	if _, err := m.poll(id, old, nil, 10*time.Millisecond); err != nil {
		t.Fatalf("the present secret before the new one was used: %v", err)
	}
	// It updated itself and enrols with the node file that holds the new one.
	n, err := m.registerWith(&RegisterReq{ID: id, Secret: fresh, Kind: "agent", Name: "app01", Knows: []string{"rekey"},
		Machine: &inventory.Machine{Hostname: "app01", NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:41"}}}}, "192.0.2.41", "", false)
	if err != nil || n.ID != id {
		t.Fatalf("the source enrolling with its new secret: %v", err)
	}
	if _, err := m.poll(id, old, nil, 10*time.Millisecond); err == nil {
		t.Fatal("the old secret still works once the new one was used")
	}

	// A reader through a platform: nothing of it is on the copied disks.
	m2, _ := testManager(t)
	m2.mu.Lock()
	m2.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	rd := mapNode(m2, "rd", "vm-read", &Origin{Site: "local", Connection: "vc"})
	rd.Secret, rd.Knows = "rd-secret", []string{"rekey"}
	m2.mu.Unlock()
	j2, err := m2.CreateJob(&Job{SourceNode: "rd", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m2.report("rd", "rd-secret", &Report{Job: j2.ID, Done: true})
	if cmds, err := m2.poll("rd", "rd-secret", nil, 10*time.Millisecond); err != nil || rekeyOf(cmds) != "" {
		t.Fatalf("a reader was given a new secret: %+v %v", cmds, err)
	}
	m2.mu.Lock()
	j2.State = "cutover"
	m2.mu.Unlock()
	if err := m2.report("rd", "rd-secret", &Report{Job: j2.ID, SourceOff: true}); err != nil {
		t.Fatal(err)
	}
	m2.mu.Lock()
	off := j2.SrcOffFirst
	m2.mu.Unlock()
	if !off {
		t.Fatal("a reader's word that it shut its VM down was not taken")
	}
}

// An unmodified agent on a test VM (its disks are a copy of the source)
// that enrols anew is not taken as a source.
func TestSecfix2TestVMAgentIsNotASource(t *testing.T) {
	m, _, j := copiedWorld(t)
	m.mu.Lock()
	j.State = "synced"
	j.VM = &dest.VM{ID: "vm-new", MACs: []string{"fe:fc:fe:00:00:51"}}
	j.Test = &TestRun{VM: &dest.VM{ID: "vm-test", MACs: []string{"fe:fc:fe:00:00:61"}}, State: "running"}
	m.mu.Unlock()
	_, err := m.register(&RegisterReq{Kind: "agent", Name: "app01-copy", Machine: &inventory.Machine{Hostname: "app01",
		NICs: []inventory.NIC{{Name: "eth0", MAC: "fe:fc:fe:00:00:61"}}, Disks: []inventory.Disk{{Index: 0, Name: "vda", Size: 1 << 30}}}}, "198.51.100.9")
	if err == nil || !strings.Contains(err.Error(), "test VM") {
		t.Fatalf("the agent of a test VM enrolled as a source: %v", err)
	}
}

// receiverWorld: a job whose new VM's receiver bound from 10.1.1.5 and then
// went silent (the job is synced).
func receiverWorld(t *testing.T) (*Manager, *Job, *Node, string, string) {
	t.Helper()
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m, "src", "payroll-db", &Origin{Site: "local", Connection: "vc"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	key := rkey(m)
	mac := "00:50:56:11:22:33"
	m.mu.Lock()
	j.State, j.VM, j.ImageGen = "provisioned", &dest.VM{ID: "vm-1", MACs: []string{mac}}, m.receiverKey().Gen
	m.mu.Unlock()
	real, err := m.registerWith(&RegisterReq{Kind: "receiver", Name: "newvm", MACs: []string{mac}, IPs: []string{"10.1.1.5"}}, "10.1.1.5:5000", key, false)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State = "synced"
	real.LastSeen = time.Now().Add(-100 * time.Second)
	m.mu.Unlock()
	return m, j, real, key, mac
}

// A holder of the new VMs' key and a job's new-VM MAC address does not
// take the place of the bound new VM because it is silent: a claim from
// any other address than the one the new VM reported from is a second
// machine, refused, and the job pauses for a person; the new VM keeps its
// node, secret and addresses.
func TestSecfix2SilentReceiverNotTakenOver(t *testing.T) {
	for _, from := range []string{"192.0.2.9", "10.1.1.9"} {
		m, j, real, key, mac := receiverWorld(t)
		m.mu.Lock()
		id, secret := real.ID, real.Secret
		m.mu.Unlock()
		if n, err := m.registerWith(&RegisterReq{Kind: "receiver", Name: "newvm", MACs: []string{mac}, IPs: []string{from}}, from+":6000", key, false); err == nil {
			t.Fatalf("a claim from %s took the silent new VM's place (node %s)", from, n.ID)
		}
		m.mu.Lock()
		recv, claimed, ips, same := j.Receiver, j.Claimed, m.Nodes[id].IPs, m.Nodes[id].Secret == secret
		m.mu.Unlock()
		if recv != id || claimed == nil || !same || len(ips) != 1 || ips[0] != "10.1.1.5" {
			t.Fatalf("from %s: receiver %s, claim %+v, secret kept %v, IPs %v", from, recv, claimed, same, ips)
		}
	}
}

// The legitimate twin: the new VM restarted in the middle of its job (it
// runs from memory and lost its secret) reports again from its address
// with the key and its MACs: the same node, bound to its job, served
// again with the job's token, and the job does not pause.
func TestSecfix2RestartedReceiverStillRejoins(t *testing.T) {
	m, j, real, key, mac := receiverWorld(t)
	m.mu.Lock()
	id := real.ID
	m.mu.Unlock()
	n, err := m.registerWith(&RegisterReq{Kind: "receiver", Name: "newvm", MACs: []string{mac}, IPs: []string{"10.1.1.5"}}, "10.1.1.5:5100", key, false)
	if err != nil || n.ID != id {
		t.Fatalf("the restarted new VM: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	served := false
	for _, c := range n.queue {
		served = served || c.Cmd == "serve" && c.Token == j.Token
	}
	if j.Receiver != id || j.Claimed != nil || !served {
		t.Fatalf("receiver %s, claim %+v, served %v", j.Receiver, j.Claimed, served)
	}
}

// The new VM is back from a restart before its last report is 90 seconds
// old (the lab, 2026-12-15: 43 seconds): it waits, the running copy is not
// stopped and no person has to choose; once the old report is old enough it
// is taken back as the same node. When the bound receiver asks for work
// after the claim, there are two machines, and the job pauses as before.
func TestQuickRestartOfTheNewVMStopsNothing(t *testing.T) {
	claim := func(m *Manager, key, mac string) (*Node, error) {
		return m.registerWith(&RegisterReq{Kind: "receiver", Name: "newvm", MACs: []string{mac}, IPs: []string{"10.1.1.5"}}, "10.1.1.5:5100", key, false)
	}
	m, j, real, key, mac := receiverWorld(t)
	m.mu.Lock()
	id := real.ID
	j.State = "syncing"
	real.LastSeen = time.Now().Add(-40 * time.Second)
	m.mu.Unlock()
	for i := 0; i < 3; i++ {
		if _, err := claim(m, key, mac); err == nil || !strings.Contains(err.Error(), "90 seconds") {
			t.Fatalf("claim %d: %v", i, err)
		}
	}
	m.mu.Lock()
	if j.Claimed != nil || j.Stopping != nil || j.State != "syncing" {
		t.Fatalf("the copy was stopped: claim %+v, stopping %+v, state %s", j.Claimed, j.Stopping, j.State)
	}
	real.LastSeen = time.Now().Add(-100 * time.Second)
	m.mu.Unlock()
	if n, err := claim(m, key, mac); err != nil || n.ID != id {
		t.Fatalf("after 90 seconds: %v", err)
	}

	m, j, real, key, mac = receiverWorld(t)
	m.mu.Lock()
	real.LastSeen = time.Now()
	id, secret := real.ID, real.Secret
	m.mu.Unlock()
	if _, err := claim(m, key, mac); err == nil || j.Claimed != nil {
		t.Fatalf("first claim: %v, %+v", err, j.Claimed)
	}
	if _, err := m.poll(id, secret, nil, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(m, key, mac); err == nil || j.Claimed == nil {
		t.Fatalf("a second machine beside the living new VM was not seen: %v, %+v", err, j.Claimed)
	}
}
