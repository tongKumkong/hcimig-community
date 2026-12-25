package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
)

// signInSCP: an SCP connection to the fake, named "esx" so that the
// collector helpers (waitState, colState) find it.
func signInSCP(t *testing.T, m *Manager, f *scptest.Fake) *Connection {
	t.Helper()
	m.scpTune = func(c *scp.Config) {
		c.PollEvery, c.ReadsPerMinute, c.WritesPerMinute, c.BlockWait = 2*time.Millisecond, 6000000, 6000000, 50*time.Millisecond
	}
	old := scpCollectorWait
	scpCollectorWait = time.Second
	t.Cleanup(func() { scpCollectorWait = old })
	c := &Connection{Name: "esx", Kind: "scp", URL: f.URL(), User: scptest.AccessKey, password: scptest.SecretKey, Thumbprint: f.Fingerprint(), Auth: "keys"}
	m.addConnection(c)
	return c
}

// The deploy button on an SCP connection: the ISO becomes a private image
// of the admin project in the pool, the VM (4 cores, 4 GB, CD first) boots
// from it on the admin project's classic network, it reports in, VMs are
// read through it with the SCP keys, and removing it powers the VM off,
// deletes it to SCP's recycle bin and deletes the image.
func TestSCPCollectorDeployAttachRemove(t *testing.T) {
	f := scptest.New(t)
	m, srv := collectorManager(t, t.TempDir())
	c := signInSCP(t, m, f)
	other := f.AddServer("web01", scptest.PoolA, "fe:fc:fe:00:00:01", 2, 2048, 10240)
	f.Start("web01")

	code, pl := api(t, m, srv, "GET", "/api/connections/esx/places", nil)
	places, _ := pl["places"].([]interface{})
	if code != 200 || len(places) != 2 || pl["default_place"] != "Pool-A" {
		t.Fatalf("places %d %v (the VMware pool is not offered)", code, pl)
	}
	p0 := places[0].(map[string]interface{})
	if p0["name"] != "Pool-A" || p0["default_datastore"] != "VirtualDatastore1" || p0["default_network"] != "copy-net" {
		t.Fatalf("defaults %v", p0)
	}

	code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil)
	if code != 200 {
		t.Fatalf("deploy %d %v", code, out)
	}
	name := out["name"].(string)
	col := waitState(t, m, "waiting")
	data := f.ImageData(name)
	if data == nil || col.ISO != name || f.Images()[name] == "" {
		t.Fatalf("image %v, col %+v", f.Images(), col)
	}
	slot := isoSlot(t, data)
	if slot["mode"] != "collector" || slot["name"] != name {
		t.Fatalf("slot %v", slot)
	}
	vm := f.Server(name)
	rec := f.Record(vm.ID)
	if vm.ID == "" || col.VMRef != vm.ID || vm.Status != "running" || vm.CardNetwork != "classic:dvs-admin" {
		t.Fatalf("VM %+v col %+v", vm, col)
	}
	if rec["cores"] != 4.0 || rec["memory_mb"] != 4096.0 || !strings.Contains(fmt.Sprint(rec["description"]), "hcimig collector") ||
		!strings.Contains(fmt.Sprint(rec["cdroms"]), f.Images()[name]) || fmt.Sprint(rec["advance_param"].(map[string]interface{})["boot_order"]) != "cd" {
		t.Fatalf("VM record %v", rec)
	}

	n, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: "test", IPs: []string{"192.0.2.78"}}, "192.0.2.78", slot["enroll"], false)
	if err != nil {
		t.Fatal(err)
	}
	if col = waitState(t, m, "ready"); col.NodeID != n.ID {
		t.Fatalf("bound %+v", col)
	}

	// Attach goes to the collector with the SCP keys, pin and server name.
	m.mu.Lock()
	c.ServerName = "scp.example.com"
	m.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/attach?vm="+other+"&name=web01", nil); code != 200 {
		t.Fatalf("attach %d %v", code, out)
	}
	cmds := pollCmds(t, m, n, statusJSON())
	if len(cmds) != 1 || cmds[0].Cmd != "attach" {
		t.Fatalf("commands %+v", cmds)
	}
	a := cmds[0].Attach
	if a.Kind != "scp" || a.URL != f.URL() || a.Auth != "keys" || a.User != scptest.AccessKey || a.Password != scptest.SecretKey ||
		a.Thumbprint != f.Fingerprint() || a.ServerName != "scp.example.com" || a.VM != other || a.Name != "web01" || !a.EnableCBT {
		t.Fatalf("attach %+v", a)
	}
	m.mu.Lock()
	c.ServerName = ""
	m.mu.Unlock()
	conns.mu.Lock()
	local := len(conns.children)
	conns.mu.Unlock()
	if local != 0 {
		t.Fatal("a local child was started")
	}
	_, st := api(t, m, srv, "GET", "/api/state", nil)
	if strings.Contains(fmt.Sprint(st), scptest.SecretKey) {
		t.Fatal("secret key in /api/state")
	}

	// The collector goes silent: its VMs say where to look.
	m.mu.Lock()
	n.LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if handled, err := m.attachViaCollector(c, other, "web01"); !handled || err == nil || !strings.Contains(err.Error(), "in SCP") || strings.Contains(err.Error(), "vSphere") {
		t.Fatalf("offline: %v %v", handled, err)
	}
	m.mu.Lock()
	n.LastSeen = time.Now()
	m.mu.Unlock()

	// Remove: the VM to the recycle bin, the image deleted, the
	// customer's VM untouched.
	if code, out := api(t, m, srv, "DELETE", "/api/connections/esx/collector", nil); code != 200 {
		t.Fatalf("remove %d %v", code, out)
	}
	for deadline := time.Now().Add(20 * time.Second); colState(m, "esx").Name != ""; {
		if time.Now().After(deadline) {
			t.Fatalf("not removed: %+v", colState(m, "esx"))
		}
		m.mu.Lock()
		secret := n.Secret
		m.mu.Unlock()
		m.poll(n.ID, secret, statusJSON(), 20*time.Millisecond)
		time.Sleep(20 * time.Millisecond)
	}
	if f.Server(name).ID != "" {
		t.Fatal("collector VM still exists")
	}
	if del := f.Deleted(); len(del) != 1 || !strings.HasPrefix(del[0], vm.ID+" ") || !strings.HasSuffix(del[0], "0") {
		t.Fatalf("deleted %v (want the collector, to the recycle bin)", del)
	}
	if _, ok := f.Images()[name]; ok {
		t.Fatalf("image left: %v", f.Images())
	}
	if w := f.Server("web01"); w.ID != other || w.Status != "running" {
		t.Fatalf("the customer's VM was touched: %+v", w)
	}
	steps := map[string]bool{}
	for _, e := range m.tr.Recent(3000) {
		steps[e.Step] = true
		if b, _ := json.Marshal(e); strings.Contains(string(b), scptest.SecretKey) {
			t.Fatalf("secret key in event %s", b)
		}
	}
	for _, s := range []string{"collector.upload", "collector.create", "collector.power-on", "collector.enroll", "collector.attach", "collector.remove", "cleanup.collector-iso"} {
		if !steps[s] {
			t.Errorf("no %s event", s)
		}
	}
}

func TestSCPCollectorFailures(t *testing.T) {
	f := scptest.New(t)
	m, srv := collectorManager(t, t.TempDir())
	signInSCP(t, m, f)

	// Bad choices are refused before anything is made, in SCP's words.
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", CollectorReq{Place: "Pool-V"}); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "resource pool") {
		t.Fatalf("VMware pool %d %v", code, out)
	}
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", CollectorReq{Network: "one-switch"}); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "admin project") {
		t.Fatalf("a tenant's network %d %v", code, out)
	}

	// The VM is refused: failed with SCP's words; no VM; the image goes.
	f.FailCreate = "Insufficient resources in the resource pool"
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil); code != 200 {
		t.Fatalf("deploy %d %v", code, out)
	}
	col := waitState(t, m, "failed")
	if !strings.Contains(col.Detail, "Insufficient resources") || col.VMRef != "" {
		t.Fatalf("failed: %+v", col)
	}
	if f.Server(col.Name).ID != "" || len(f.Images()) != 0 {
		t.Fatalf("left behind: images %v", f.Images())
	}

	// Without the secret key (a restart): sign in again, nothing is made.
	m.mu.Lock()
	m.Conns["esx"].password = ""
	m.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "sign in to SCP") {
		t.Fatalf("no key %d %v", code, out)
	}
}

// Only a collector hcimig made is deleted.
func TestSCPCollectorRemoveRefusesOtherVMs(t *testing.T) {
	f := scptest.New(t)
	m, _ := collectorManager(t, t.TempDir())
	c := signInSCP(t, m, f)
	id := f.AddServer("db01", scptest.PoolA, "fe:fc:fe:00:00:02", 2, 2048, 10240)
	cl, err := m.openSite(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.removeVM(id); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("removeVM of another VM: %v", err)
	}
	if _, err := cl.deleteISO(&Collector{}, "hcimig-site-1234"); err == nil {
		t.Fatal("deleteISO of the boot image accepted")
	}
	if f.Server("db01").ID != id || len(f.Deleted()) != 0 {
		t.Fatal("another VM was deleted")
	}
	// One SCP no longer has is gone already.
	if err := cl.removeVM("cfg00000-0000-4000-8000-000000009999"); err != nil {
		t.Fatalf("a VM SCP no longer has: %v", err)
	}
}

// An update recreates the VM from a new image, keeps the cores and memory
// a person set in SCP, and deletes the old image.
func TestSCPCollectorUpdate(t *testing.T) {
	f := scptest.New(t)
	m, srv := collectorManager(t, t.TempDir())
	signInSCP(t, m, f)
	m.mu.Lock()
	m.cfg.Version = newBuild
	m.Options.NoCollectorAutoUpdate = true
	m.mu.Unlock()
	code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil)
	if code != 200 {
		t.Fatalf("deploy %d %v", code, out)
	}
	name := out["name"].(string)
	waitState(t, m, "waiting")
	m.mu.Lock()
	m.Conns["esx"].Collector.Built = ""
	m.mu.Unlock()
	if _, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: oldBuild, IPs: []string{"192.0.2.78"}}, "192.0.2.78", isoSlot(t, f.ImageData(name))["enroll"], false); err != nil {
		t.Fatal(err)
	}
	waitState(t, m, "ready")
	old := f.Server(name)
	f.SetCores(old.ID, 6, 8192)
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector/update", nil); code != 200 {
		t.Fatalf("update %d %v", code, out)
	}
	waitUpdate(t, m, "enroll")
	vm := f.Server(name)
	if vm.ID == "" || vm.ID == old.ID || vm.Status != "running" {
		t.Fatalf("new VM %+v (old %s)", vm, old.ID)
	}
	if rec := f.Record(vm.ID); rec["cores"] != 6.0 || rec["memory_mb"] != 8192.0 {
		t.Fatalf("the update did not keep the cores and memory set in SCP: %v %v", rec["cores"], rec["memory_mb"])
	}
	col := colState(m, "esx")
	if col.ISO == name || !strings.HasPrefix(col.ISO, name+"-") || f.ImageData(col.ISO) == nil {
		t.Fatalf("new image %q, images %v", col.ISO, f.Images())
	}
	if _, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: newBuild, IPs: []string{"192.0.2.78"}}, "192.0.2.78", isoSlot(t, f.ImageData(col.ISO))["enroll"], false); err != nil {
		t.Fatal(err)
	}
	waitUpdate(t, m, "")
	if ims := f.Images(); len(ims) != 1 || ims[col.ISO] == "" {
		t.Fatalf("images after the update: %v (want only %s)", ims, col.ISO)
	}
}
