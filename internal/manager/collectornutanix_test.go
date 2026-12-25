package manager

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/collector"
)

// ---------------------------------------------------------------------------
// A small Prism Element fake: only what a collector deployment on Nutanix
// calls (internal/nutanix has the full one). Shapes as in collectorvm.go.

const (
	prismV2  = "/PrismGateway/services/rest/v2.0"
	prismV08 = "/api/nutanix/v0.8"
	prismPW  = "Prism-Admin-pw-42"
)

type prismImage struct {
	name, container string
	data            []byte
}

type prismVM struct {
	name, desc, power string
	spec              map[string]interface{}
}

type prismFake struct {
	srv     *httptest.Server
	mu      sync.Mutex
	images  map[string]*prismImage
	vms     map[string]*prismVM
	calls   []string
	next    int
	putFail int    // status answered to an upload
	vmFail  string // message of a refused POST /vms
	putHold chan struct{}
	refuse  int // so many calls are answered with 401 although the password is right
}

func newPrism(t *testing.T) *prismFake {
	f := &prismFake{images: map[string]*prismImage{}, vms: map[string]*prismVM{"vm-other": {name: "db01", desc: "the customer's database", power: "on"}}}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *prismFake) id(kind string) string {
	f.next++
	return fmt.Sprintf("%s-%04d", kind, f.next)
}

func prismJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (f *prismFake) task(w http.ResponseWriter, kind, id string) {
	ents := []map[string]string{}
	if id != "" {
		ents = append(ents, map[string]string{"entity_id": id, "entity_type": kind})
	}
	b, _ := json.Marshal(ents)
	t := f.id("task")
	f.images["task:"+t] = &prismImage{data: b} // kept with the images: just a store
	prismJSON(w, 200, map[string]string{"task_uuid": t})
}

func (f *prismFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	hold := f.putHold
	f.mu.Unlock()
	if hold != nil && r.Method == "PUT" {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if u, p, ok := r.BasicAuth(); !ok || u != "admin" || p != prismPW || f.refuse > 0 {
		f.refuse--
		prismJSON(w, 401, map[string]string{"message": "Authentication required."})
		return
	}
	p := r.URL.Path
	seg := strings.Split(strings.Trim(strings.TrimPrefix(strings.TrimPrefix(p, prismV2), prismV08), "/"), "/")
	var in map[string]interface{}
	json.Unmarshal(body, &in)
	switch {
	case r.Method == "GET" && p == prismV2+"/cluster":
		prismJSON(w, 200, map[string]interface{}{"name": "ntnx-c1", "uuid": "cl-1", "version": "7.3.0.6", "hypervisor_types": []string{"kKvm"}, "cluster_functions": []string{"NDFS"}})
	case r.Method == "GET" && p == prismV2+"/storage_containers":
		prismJSON(w, 200, map[string]interface{}{"entities": []map[string]interface{}{
			{"storage_container_uuid": "ctr-a", "name": "default", "usage_stats": map[string]string{"storage.user_free_bytes": "1000"}},
			{"storage_container_uuid": "ctr-b", "name": "bulk", "usage_stats": map[string]string{"storage.user_free_bytes": "900000"}}}})
	case r.Method == "GET" && p == prismV2+"/networks":
		prismJSON(w, 200, map[string]interface{}{"entities": []map[string]interface{}{
			{"uuid": "net-1", "name": "Mgmt", "vlan_id": 0}, {"uuid": "net-2", "name": "Servers", "vlan_id": 20}}})
	case r.Method == "GET" && p == prismV2+"/vms":
		ents := []map[string]interface{}{{"uuid": "vm-other", "name": "db01", "power_state": "on", "vm_nics": []map[string]string{{"network_uuid": "net-2"}}}}
		prismJSON(w, 200, map[string]interface{}{"metadata": map[string]int{"total_entities": 1}, "entities": ents})
	case r.Method == "POST" && p == prismV2+"/images":
		id, _ := in["uuid"].(string)
		name, _ := in["name"].(string)
		if in["image_type"] != "ISO_IMAGE" || id == "" {
			prismJSON(w, 400, map[string]string{"message": "bad image"})
			return
		}
		f.images[id] = &prismImage{name: name}
		f.task(w, "kImage", id)
	case r.Method == "PUT" && len(seg) == 3 && seg[0] == "images" && seg[2] == "upload" && strings.HasPrefix(p, prismV08):
		im := f.images[seg[1]]
		if im == nil {
			prismJSON(w, 404, map[string]string{"message": "no image"})
			return
		}
		if f.putFail != 0 {
			prismJSON(w, f.putFail, map[string]string{"message": "storage container is full"})
			return
		}
		im.data, im.container = body, r.Header.Get("X-Nutanix-Destination-Container")
		t := f.id("task")
		f.images["task:"+t] = &prismImage{data: []byte("[]")}
		prismJSON(w, 200, map[string]string{"taskUuid": t})
	case r.Method == "GET" && p == prismV2+"/images":
		var ents []map[string]interface{}
		for id, im := range f.images {
			if !strings.HasPrefix(id, "task:") {
				ents = append(ents, f.imageJSON(id, im))
			}
		}
		prismJSON(w, 200, map[string]interface{}{"entities": ents})
	case r.Method == "GET" && len(seg) == 2 && seg[0] == "images":
		im := f.images[seg[1]]
		if im == nil {
			prismJSON(w, 404, map[string]string{"message": "no image"})
			return
		}
		prismJSON(w, 200, f.imageJSON(seg[1], im))
	case r.Method == "DELETE" && len(seg) == 2 && seg[0] == "images":
		if f.images[seg[1]] == nil {
			prismJSON(w, 404, map[string]string{"message": "no image"})
			return
		}
		delete(f.images, seg[1])
		f.task(w, "kImage", "")
	case r.Method == "GET" && len(seg) == 2 && seg[0] == "tasks":
		tk := f.images["task:"+seg[1]]
		if tk == nil {
			prismJSON(w, 404, map[string]string{"message": "no task"})
			return
		}
		var ents []map[string]string
		json.Unmarshal(tk.data, &ents)
		prismJSON(w, 200, map[string]interface{}{"uuid": seg[1], "progress_status": "SUCCEEDED", "entity_list": ents})
	case r.Method == "POST" && p == prismV2+"/vms":
		if f.vmFail != "" {
			prismJSON(w, 400, map[string]string{"message": f.vmFail})
			return
		}
		name, _ := in["name"].(string)
		desc, _ := in["description"].(string)
		id := f.id("vm")
		f.vms[id] = &prismVM{name: name, desc: desc, power: "off", spec: in}
		f.task(w, "kVM", id)
	case r.Method == "GET" && len(seg) == 2 && seg[0] == "vms":
		v := f.vms[seg[1]]
		if v == nil {
			prismJSON(w, 404, map[string]string{"message": "no VM"})
			return
		}
		prismJSON(w, 200, map[string]interface{}{"uuid": seg[1], "name": v.name, "description": v.desc, "power_state": v.power,
			"num_vcpus": v.spec["num_vcpus"], "num_cores_per_vcpu": v.spec["num_cores_per_vcpu"], "memory_mb": v.spec["memory_mb"]})
	case r.Method == "POST" && len(seg) == 3 && seg[0] == "vms" && seg[2] == "set_power_state":
		v := f.vms[seg[1]]
		if v == nil {
			prismJSON(w, 404, map[string]string{"message": "no VM"})
			return
		}
		v.power = strings.ToLower(fmt.Sprint(in["transition"]))
		f.task(w, "kVM", seg[1])
	case r.Method == "DELETE" && len(seg) == 2 && seg[0] == "vms":
		if f.vms[seg[1]] == nil {
			prismJSON(w, 404, map[string]string{"message": "no VM"})
			return
		}
		delete(f.vms, seg[1])
		f.task(w, "kVM", "")
	default:
		prismJSON(w, 404, map[string]string{"message": "no such fake call " + r.Method + " " + p})
	}
}

func (f *prismFake) imageJSON(id string, im *prismImage) map[string]interface{} {
	m := map[string]interface{}{"uuid": id, "name": im.name, "image_type": "ISO_IMAGE", "image_state": "INACTIVE"}
	if im.data != nil {
		m["image_state"], m["vm_disk_id"] = "ACTIVE", "vd-"+id
	}
	return m
}

func (f *prismFake) imageNamed(name string) *prismImage {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, im := range f.images {
		if im.name == name {
			return im
		}
	}
	return nil
}

func (f *prismFake) imageNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for id, im := range f.images {
		if !strings.HasPrefix(id, "task:") {
			out = append(out, im.name)
		}
	}
	return out
}

func (f *prismFake) vm(name string) (string, *prismVM) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, v := range f.vms {
		if v.name == name {
			return id, v
		}
	}
	return "", nil
}

func signInNutanix(m *Manager, f *prismFake) *Connection {
	c := &Connection{Name: "esx", Kind: "nutanix", URL: f.srv.URL, User: "admin", password: prismPW, Thumbprint: certOf(f.srv)}
	m.addConnection(c)
	return c
}

// ---------------------------------------------------------------------------

// The deploy button on a Nutanix connection: the ISO becomes an image in
// the container with the most room, the VM boots from it on the busiest
// network, it reports in, VMs are read through it with the Prism login,
// and removing it deletes the VM and the image.
func TestNutanixCollectorDeployAttachRemove(t *testing.T) {
	f := newPrism(t)
	m, srv := collectorManager(t, t.TempDir())
	c := signInNutanix(m, f)

	code, pl := api(t, m, srv, "GET", "/api/connections/esx/places", nil)
	places, _ := pl["places"].([]interface{})
	if code != 200 || len(places) != 1 || pl["default_place"] != "ntnx-c1" {
		t.Fatalf("places %d %v", code, pl)
	}
	p0 := places[0].(map[string]interface{})
	if p0["default_datastore"] != "bulk" || p0["default_network"] != "Servers" || p0["cluster"] != true {
		t.Fatalf("defaults %v", p0)
	}

	code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil)
	if code != 200 {
		t.Fatalf("deploy %d %v", code, out)
	}
	name := out["name"].(string)
	if out["datastore"] != "bulk" || out["network"] != "Servers" || out["place"] != "ntnx-c1" {
		t.Fatalf("deploy answer %v", out)
	}
	col := waitState(t, m, "waiting")
	im := f.imageNamed(name)
	if im == nil || im.container != "ctr-b" || col.ISO != name {
		t.Fatalf("image %+v, col %+v", im, col)
	}
	slot := isoSlot(t, im.data)
	if slot["mode"] != "collector" || slot["name"] != name {
		t.Fatalf("slot %v", slot)
	}
	ref, vm := f.vm(name)
	if vm == nil || vm.power != "on" || col.VMRef != ref || !strings.Contains(vm.desc, "hcimig collector") {
		t.Fatalf("VM %s %+v col %+v", ref, vm, col)
	}
	nics := fmt.Sprint(vm.spec["vm_nics"])
	disks := fmt.Sprint(vm.spec["vm_disks"])
	if !strings.Contains(nics, "net-2") || !strings.Contains(disks, "is_cdrom:true") || vm.spec["num_vcpus"] != 4.0 || vm.spec["memory_mb"] != 4096.0 {
		t.Fatalf("VM spec %v", vm.spec)
	}

	n, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: "test", IPs: []string{"192.0.2.77"}}, "192.0.2.77", slot["enroll"], false)
	if err != nil {
		t.Fatal(err)
	}
	if col = waitState(t, m, "ready"); col.NodeID != n.ID {
		t.Fatalf("bound %+v", col)
	}

	// Attach goes to the collector with the Prism login and pin.
	m.mu.Lock()
	c.Thumbprint = "ab:cd"
	m.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-other&name=db01", nil); code != 200 {
		t.Fatalf("attach %d %v", code, out)
	}
	cmds := pollCmds(t, m, n, statusJSON())
	if len(cmds) != 1 || cmds[0].Cmd != "attach" {
		t.Fatalf("commands %+v", cmds)
	}
	a := cmds[0].Attach
	if a.Kind != "nutanix" || a.URL != f.srv.URL || a.User != "admin" || a.Password != prismPW || a.Thumbprint != "ab:cd" || a.VM != "vm-other" || a.Name != "db01" {
		t.Fatalf("attach %+v", a)
	}
	m.mu.Lock()
	c.Thumbprint = certOf(f.srv) // the fake's own certificate is pinned again
	m.mu.Unlock()
	conns.mu.Lock()
	local := len(conns.children)
	conns.mu.Unlock()
	if local != 0 {
		t.Fatal("a local child was started")
	}
	_, st := api(t, m, srv, "GET", "/api/state", nil)
	if strings.Contains(fmt.Sprint(st), prismPW) {
		t.Fatal("password in /api/state")
	}

	// The collector goes silent: its VMs say where to look.
	m.mu.Lock()
	n.LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if handled, err := m.attachViaCollector(c, "vm-other", "db01"); !handled || err == nil || !strings.Contains(err.Error(), "Prism") || strings.Contains(err.Error(), "vSphere") {
		t.Fatalf("offline: %v %v", handled, err)
	}
	m.mu.Lock()
	n.LastSeen = time.Now()
	m.mu.Unlock()

	// Remove: readers stop, VM and image are deleted, the customer's VM is not touched.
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
		m.poll(n.ID, secret, statusJSON(), 20*time.Millisecond) // nothing runs; an error once it is forgotten
		time.Sleep(20 * time.Millisecond)
	}
	if _, vm := f.vm(name); vm != nil {
		t.Fatal("collector VM still exists")
	}
	if imgs := f.imageNames(); len(imgs) != 0 {
		t.Fatalf("images left: %v", imgs)
	}
	if _, other := f.vm("db01"); other == nil || other.power != "on" {
		t.Fatal("the customer's VM was touched")
	}
	steps := map[string]bool{}
	for _, e := range m.tr.Recent(3000) {
		steps[e.Step] = true
		if b, _ := json.Marshal(e); strings.Contains(string(b), prismPW) {
			t.Fatalf("password in event %s", b)
		}
	}
	for _, s := range []string{"collector.upload", "collector.create", "collector.power-on", "collector.enroll", "collector.attach", "collector.detach", "collector.remove", "cleanup.collector-iso"} {
		if !steps[s] {
			t.Errorf("no %s event", s)
		}
	}
}

func TestNutanixCollectorFailures(t *testing.T) {
	f := newPrism(t)
	dir := t.TempDir()
	m, srv := collectorManager(t, dir)
	signInNutanix(m, f)

	// Bad choices are refused before anything is made, in Prism's words.
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", CollectorReq{Datastore: "nope"}); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "storage container \"nope\"") {
		t.Fatalf("bad container %d %v", code, out)
	}

	// The upload is refused: failed with Prism's words; no VM; the image goes.
	f.mu.Lock()
	f.putFail = 400
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil); code != 200 {
		t.Fatalf("deploy %d %v", code, out)
	}
	col := waitState(t, m, "failed")
	if !strings.Contains(col.Detail, "storage container is full") || col.VMRef != "" {
		t.Fatalf("failed: %+v", col)
	}
	if _, vm := f.vm(col.Name); vm != nil || len(f.imageNames()) != 0 {
		t.Fatalf("left behind: VM %v images %v", vm, f.imageNames())
	}

	// The VM is refused: failed with the request that was sent.
	f.mu.Lock()
	f.putFail, f.vmFail = 0, "Invalid vm_nics"
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil); code != 200 {
		t.Fatalf("retry %d %v", code, out)
	}
	col = waitState(t, m, "failed")
	if !strings.Contains(col.Detail, "Invalid vm_nics") || !strings.Contains(col.Detail, `"network_uuid":"net-2"`) || col.VMRef != "" {
		t.Fatalf("VM refused: %+v", col)
	}
	if imgs := f.imageNames(); len(imgs) != 0 {
		t.Fatalf("the image of the failed deployment was left: %v", imgs)
	}

	// It works; a slow start says to look in Prism.
	f.mu.Lock()
	f.vmFail = ""
	f.mu.Unlock()
	m.collectorWait = 300 * time.Millisecond
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil); code != 200 {
		t.Fatalf("again %d %v", code, out)
	}
	for deadline := time.Now().Add(10 * time.Second); !colState(m, "esx").Late; {
		if time.Now().After(deadline) {
			t.Fatalf("no timeout: %+v", colState(m, "esx"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if col := colState(m, "esx"); !strings.Contains(col.Detail, "console in Prism") {
		t.Fatalf("late: %s", col.Detail)
	}

	// A deployment cut short by a restart is marked failed.
	m.mu.Lock()
	m.Conns["esx"].Collector.State = "creating"
	m.save()
	m.mu.Unlock()
	m2, _ := collectorManager(t, dir)
	if c := m2.Conns["esx"].Collector; c.State != "failed" || !strings.Contains(c.Detail, "restarted") || m2.Conns["esx"].Kind != "nutanix" {
		t.Fatalf("after restart %+v", c)
	}
	_ = filepath.Join
}

// An update recreates the VM from a new image and deletes the old image.
func TestNutanixCollectorUpdate(t *testing.T) {
	f := newPrism(t)
	m, srv := collectorManager(t, t.TempDir())
	signInNutanix(m, f)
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
	slot := isoSlot(t, f.imageNamed(name).data)
	n, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: oldBuild, IPs: []string{"192.0.2.77"}}, "192.0.2.77", slot["enroll"], false)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, m, "ready")
	oldRef, old := f.vm(name)
	// A person gave the collector more CPUs and memory in Prism: the
	// update keeps them.
	f.mu.Lock()
	old.spec["num_vcpus"], old.spec["memory_mb"] = 6.0, 8192.0
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector/update", nil); code != 200 {
		t.Fatalf("update %d %v", code, out)
	}
	waitUpdate(t, m, "enroll")
	newRef, vm := f.vm(name)
	if vm == nil || newRef == oldRef || vm.power != "on" {
		t.Fatalf("new VM %s %+v (old %s)", newRef, vm, oldRef)
	}
	if vm.spec["num_vcpus"] != 6.0 || vm.spec["memory_mb"] != 8192.0 {
		t.Fatalf("the update did not keep the CPUs and memory set in Prism: %v", vm.spec)
	}
	col := colState(m, "esx")
	if col.ISO == name || !strings.HasPrefix(col.ISO, name+"-") || f.imageNamed(col.ISO) == nil {
		t.Fatalf("new image %q, images %v", col.ISO, f.imageNames())
	}
	if _, err := m.registerWith(&RegisterReq{Kind: "collector", Name: name, Version: newBuild, IPs: []string{"192.0.2.77"}}, "192.0.2.77", isoSlot(t, f.imageNamed(col.ISO).data)["enroll"], false); err != nil {
		t.Fatal(err)
	}
	waitUpdate(t, m, "")
	if imgs := f.imageNames(); len(imgs) != 1 || imgs[0] != col.ISO {
		t.Fatalf("images after the update: %v (want only %s)", imgs, col.ISO)
	}
	_ = n
	_ = collector.VMStatus{}
}
