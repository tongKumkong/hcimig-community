package vmware

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestCollectorConfig(t *testing.T) {
	s := CollectorSpec{Name: "hcimig-collector <1>", CPUs: 2, MemoryMB: 4096, Datastore: "datastore 1", ISO: "hcimig/hcimig-collector.iso"}
	x := collectorConfig(s, PlaceNetwork{Name: "VM Network & co"}, "", "")
	if _, err := parseXML(strings.NewReader("<config xmlns:xsi=\"" + xsiNS + "\">" + x + "</config>")); err != nil {
		t.Fatalf("not well-formed: %v\n%s", err, x)
	}
	// vim25 wants the schema's element order.
	order := []string{"<name>", "<guestId>", "<annotation>", "<files>", "<numCPUs>", "<memoryMB>", "<deviceChange>", "<cpuAllocation>"}
	last := -1
	for _, e := range order {
		i := strings.Index(x, e)
		if i < 0 || i < last {
			t.Fatalf("%s missing or out of order in %s", e, x)
		}
		last = i
	}
	for _, want := range []string{"hcimig-collector &lt;1&gt;", "[datastore 1] hcimig/hcimig-collector.iso", "VM Network &amp; co",
		"VirtualCdromIsoBackingInfo", "VirtualVmxnet3", "<shares>2000</shares><level>custom</level>", "<controllerKey>200</controllerKey>", "hcimig collector"} {
		if !strings.Contains(x, want) {
			t.Errorf("config lacks %q", want)
		}
	}
	if strings.Contains(x, "VirtualDisk") {
		t.Error("a collector has no disk")
	}
	d := collectorConfig(s, PlaceNetwork{Name: "dv-pg", Distributed: true}, "50 2a", "dvportgroup-7")
	if !strings.Contains(d, "VirtualEthernetCardDistributedVirtualPortBackingInfo") || !strings.Contains(d, "<portgroupKey>dvportgroup-7</portgroupKey>") {
		t.Errorf("distributed port group backing wrong: %s", d)
	}
}

// ---------------------------------------------------------------------------
// Fake server: the calls a collector deployment makes.

func moVal(typ, id string) string {
	return `<val xsi:type="ManagedObjectReference" type="` + typ + `">` + id + `</val>`
}

func moArr(typ string, ids ...string) string {
	var b strings.Builder
	b.WriteString(`<val xsi:type="ArrayOfManagedObjectReference">`)
	for _, id := range ids {
		b.WriteString(`<ManagedObjectReference type="` + typ + `">` + id + `</ManagedObjectReference>`)
	}
	b.WriteString(`</val>`)
	return b.String()
}

func (f *fakeVC) set(id, path, v string) {
	if f.extra[id] == nil {
		f.extra[id] = map[string]string{}
	}
	f.extra[id][path] = v
}

// collectorInventory adds hosts, clusters, pools, networks and free space in
// the shape of the server's apiType.
func (f *fakeVC) collectorInventory() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.apiType == "HostAgent" {
		f.objs = map[string]fakeObj{
			"ha-folder-root":      {"Folder", "ha-folder-root", "", ""},
			"ha-datacenter":       {"Datacenter", "ha-datacenter", "ha-folder-root", ""},
			"ha-folder-host":      {"Folder", "host", "ha-datacenter", ""},
			"ha-folder-datastore": {"Folder", "datastore", "ha-datacenter", ""},
			"ha-folder-vm":        {"Folder", "vm", "ha-datacenter", ""},
			"ha-compute-res":      {"ComputeResource", "esxi01.lab", "ha-folder-host", ""},
			"ha-root-pool":        {"ResourcePool", "Resources", "ha-compute-res", ""},
			"datastore-11":        {"Datastore", "datastore 1", "ha-folder-datastore", "VMFS"},
			"HaNetwork-VM":        {"Network", "VM Network", "ha-datacenter", ""},
		}
		f.set("ha-datacenter", "vmFolder", moVal("Folder", "ha-folder-vm"))
		f.set("ha-compute-res", "resourcePool", moVal("ResourcePool", "ha-root-pool"))
		f.set("ha-compute-res", "datastore", moArr("Datastore", "datastore-11"))
		f.set("ha-compute-res", "network", moArr("Network", "HaNetwork-VM"))
		f.set("ha-compute-res", "host", moArr("HostSystem", "ha-host"))
		f.set("datastore-11", "summary.freeSpace", val("xsd:long", fmt.Sprint(int64(300)<<30)))
		f.set("datastore-11", "summary.accessible", val("xsd:boolean", "true"))
		f.set("datastore-11", "browser", moVal("HostDatastoreBrowser", "ha-host-datastorebrowser"))
		f.set("HaNetwork-VM", "vm", moArr("VirtualMachine", "1", "2"))
		return
	}
	add := func(id string, o fakeObj) { f.objs[id] = o }
	add("group-v3", fakeObj{"Folder", "vm", "datacenter-2", ""})
	add("group-h4", fakeObj{"Folder", "host", "datacenter-2", ""})
	add("group-n5", fakeObj{"Folder", "network", "datacenter-2", ""})
	add("domain-c7", fakeObj{"ClusterComputeResource", "Cluster A", "group-h4", ""})
	add("domain-s9", fakeObj{"ComputeResource", "esx-solo.lab", "group-h4", ""})
	add("domain-s99", fakeObj{"ComputeResource", "no-pool.lab", "group-h4", ""})
	add("resgroup-8", fakeObj{"ResourcePool", "Resources", "domain-c7", ""})
	add("resgroup-10", fakeObj{"ResourcePool", "Resources", "domain-s9", ""})
	add("datastore-13", fakeObj{"Datastore", "gone", "group-s5", "NFS"})
	add("network-20", fakeObj{"Network", "VM Network", "group-n5", ""})
	add("network-21", fakeObj{"Network", "Backup", "group-n5", ""})
	add("dvportgroup-30", fakeObj{"DistributedVirtualPortgroup", "DPG-dvportgroup-30", "group-n5", ""})
	add("dvs-5", fakeObj{"VmwareDistributedVirtualSwitch", "DSwitch", "group-n5", ""})
	add("host-40", fakeObj{"HostSystem", "esx-a1", "domain-c7", ""})
	add("host-41", fakeObj{"HostSystem", "esx-a2", "domain-c7", ""})
	add("host-42", fakeObj{"HostSystem", "esx-solo", "domain-s9", ""})
	f.set("datacenter-2", "vmFolder", moVal("Folder", "group-v3"))
	f.set("domain-c7", "resourcePool", moVal("ResourcePool", "resgroup-8"))
	f.set("domain-c7", "datastore", moArr("Datastore", "datastore-11", "datastore-12", "datastore-13"))
	f.set("domain-c7", "network", moArr("Network", "network-20", "dvportgroup-30"))
	f.set("domain-c7", "host", moArr("HostSystem", "host-40", "host-41"))
	f.set("domain-c7", "summary.numCpuThreads", val("xsd:short", "64"))
	f.set("domain-c7", "summary.numHosts", val("xsd:int", "2"))
	f.set("domain-s9", "resourcePool", moVal("ResourcePool", "resgroup-10"))
	f.set("domain-s9", "datastore", moArr("Datastore", "datastore-11"))
	f.set("domain-s9", "network", moArr("Network", "network-20", "network-21"))
	f.set("domain-s9", "host", moArr("HostSystem", "host-42"))
	f.set("domain-s9", "summary.numCpuThreads", val("xsd:short", "2"))
	f.set("domain-s9", "summary.numHosts", val("xsd:int", "1"))
	f.set("datastore-11", "summary.freeSpace", val("xsd:long", fmt.Sprint(int64(500)<<30)))
	f.set("datastore-11", "summary.accessible", val("xsd:boolean", "true"))
	f.set("datastore-11", "browser", moVal("HostDatastoreBrowser", "datastoreBrowser-datastore-11"))
	f.set("datastore-12", "browser", moVal("HostDatastoreBrowser", "datastoreBrowser-datastore-12"))
	f.set("datastore-12", "summary.freeSpace", val("xsd:long", fmt.Sprint(int64(2048)<<30)))
	f.set("datastore-12", "summary.accessible", val("xsd:boolean", "true"))
	f.set("datastore-13", "summary.accessible", val("xsd:boolean", "false"))
	f.set("network-20", "vm", moArr("VirtualMachine", "vm-1", "vm-2", "vm-3"))
	f.set("dvportgroup-30", "vm", moArr("VirtualMachine", "vm-4"))
	f.set("dvportgroup-30", "config.distributedVirtualSwitch", moVal("VmwareDistributedVirtualSwitch", "dvs-5"))
	f.set("dvs-5", "uuid", val("xsd:string", "50 2a 7b"))
	// host-40 is in maintenance mode; host-41 sees everything.
	for _, h := range []string{"host-40", "host-41"} {
		f.set(h, "datastore", moArr("Datastore", "datastore-11", "datastore-12"))
		f.set(h, "network", moArr("Network", "network-20", "dvportgroup-30"))
		f.set(h, "runtime.connectionState", val("HostSystemConnectionState", "connected"))
	}
	f.set("host-40", "runtime.inMaintenanceMode", val("xsd:boolean", "true"))
	f.set("host-41", "runtime.inMaintenanceMode", val("xsd:boolean", "false"))
}

// viewOf answers a container view over every object of a type (subtypes
// included, as vSphere does).
func (f *fakeVC) viewOf(typs string, spec *node) string {
	var sub []string
	for _, typ := range strings.Split(typs, ",") {
		s := map[string][]string{"ComputeResource": {"ComputeResource", "ClusterComputeResource"}, "Network": {"Network", "DistributedVirtualPortgroup"}}[typ]
		if s == nil {
			s = []string{typ}
		}
		sub = append(sub, s...)
	}
	var paths []string
	for _, ps := range spec.children("propSet") {
		if t := ps.str("type"); strings.Contains(","+typs+",", ","+t+",") || t == "ManagedEntity" {
			for _, p := range ps.children("pathSet") {
				paths = append(paths, p.str())
			}
		}
	}
	var ids []string
	for id, o := range f.objs {
		for _, s := range sub {
			if o.typ == s {
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	var b strings.Builder
	b.WriteString("<returnval>")
	for _, id := range ids {
		x, _ := f.object(nil, moRef{f.objs[id].typ, id}, paths)
		b.WriteString(x)
	}
	b.WriteString("</returnval>")
	return b.String()
}

var configOrder = []string{"name", "guestId", "annotation", "files", "numCPUs", "memoryMB", "deviceChange", "cpuAllocation"}

func (f *fakeVC) collectorCall(w http.ResponseWriter, req *node) (string, bool) {
	switch req.Name {
	case "MakeDirectory":
		name := req.str("name")
		f.dirDC = append(f.dirDC, req.child("datacenter").ref().Value)
		for _, d := range f.dirs {
			if d == name {
				writeFault(w, "FileAlreadyExists", "Cannot complete the operation because the file or folder "+name+" already exists", "<file>"+esc(name)+"</file>")
				return "", true
			}
		}
		if req.str("createParentDirectories") != "true" {
			f.t.Errorf("MakeDirectory without createParentDirectories")
		}
		f.dirs = append(f.dirs, name)
		return "", false
	case "CreateVM_Task":
		f.createReq = append(f.createReq, req)
		// Arguments in schema order: _this, config, pool, host.
		var args []string
		for _, k := range req.Kids {
			args = append(args, k.Name)
		}
		if want := []string{"_this", "config", "pool"}; len(args) < 3 || strings.Join(args[:3], ",") != strings.Join(want, ",") {
			f.t.Errorf("CreateVM_Task arguments %v", args)
		}
		folder := req.child("_this").ref().Value
		ok := false
		for _, m := range f.extra {
			if v, has := m["vmFolder"]; has && strings.Contains(v, ">"+folder+"<") {
				ok = true
			}
		}
		if !ok {
			writeFault(w, "ManagedObjectNotFound", "no such folder "+folder, "")
			return "", true
		}
		cfg := req.child("config")
		last := -1
		for _, k := range cfg.Kids {
			i := -1
			for j, n := range configOrder {
				if n == k.Name {
					i = j
				}
			}
			if i < 0 || i < last {
				f.t.Errorf("config element %s unknown or out of order", k.Name)
			}
			last = i
		}
		f.nextID++
		id := fmt.Sprintf("vm-%d", 900+f.nextID)
		f.vms[id] = &fakeVM{id: id, name: cfg.str("name"), power: "poweredOff", annotation: cfg.str("annotation"), cpus: int(cfg.int64("numCPUs")), mem: cfg.int64("memoryMB")}
		f.order = append(f.order, id)
		return f.newTask(true, `<result type="VirtualMachine" xsi:type="ManagedObjectReference">`+id+`</result>`), false
	case "PowerOnVM_Task":
		vm := f.vms[req.str("_this")]
		if vm == nil {
			writeFault(w, "ManagedObjectNotFound", "gone", "")
			return "", true
		}
		vm.power = "poweredOn"
		return f.newTask(true, ""), false
	case "Destroy_Task":
		id := req.str("_this")
		if f.vms[id] == nil {
			writeFault(w, "ManagedObjectNotFound", "gone", "")
			return "", true
		}
		if f.vms[id].power != "poweredOff" {
			return f.newTask(false, taskFault("InvalidPowerState", "The attempted operation cannot be performed in the current state (Powered on).", "")), false
		}
		delete(f.vms, id)
		for i, x := range f.order {
			if x == id {
				f.order = append(f.order[:i], f.order[i+1:]...)
				break
			}
		}
		return f.newTask(true, ""), false
	case "DeleteDatastoreFile_Task", "SearchDatastore_Task":
		path := req.str("name")
		if req.Name == "SearchDatastore_Task" {
			path = req.str("datastorePath")
			f.searches = append(f.searches, path)
		} else if f.apiType != "HostAgent" && req.child("datacenter") == nil {
			writeFault(w, "InvalidArgument", "A specified parameter was not correct: datacenter", "")
			return "", true
		}
		ds, rel := "", ""
		if i := strings.Index(path, "] "); strings.HasPrefix(path, "[") && i > 0 {
			ds, rel = path[1:i], strings.TrimSuffix(path[i+2:], "/")
		}
		dc := "Lab/DC One"
		if f.apiType == "HostAgent" {
			dc = "ha-datacenter"
		}
		key := dc + "|" + ds + "|" + rel
		var inFolder []string
		for k := range f.files {
			if strings.HasPrefix(k, key+"/") {
				inFolder = append(inFolder, k)
			}
		}
		isDir := len(inFolder) > 0
		for _, d := range f.dirs {
			isDir = isDir || d == "["+ds+"] "+rel
		}
		notFound := func() (string, bool) {
			return f.newTask(false, taskFault("FileNotFound", "File ["+ds+"] "+rel+" was not found", "<file>"+esc(path)+"</file>")), false
		}
		if req.Name == "SearchDatastore_Task" {
			if !isDir {
				return notFound()
			}
			sort.Strings(inFolder)
			var b strings.Builder
			b.WriteString(`<result xsi:type="HostDatastoreBrowserSearchResults"><datastore type="Datastore">datastore-11</datastore><folderPath>` + esc(path) + `</folderPath>`)
			for _, k := range inFolder {
				if name := strings.TrimPrefix(k, key+"/"); !strings.Contains(name, "/") {
					b.WriteString(`<file xsi:type="FileInfo"><path>` + esc(name) + `</path></file>`)
				}
			}
			b.WriteString(`</result>`)
			return f.newTask(true, b.String()), false
		}
		if _, ok := f.files[key]; ok {
			delete(f.files, key)
			f.deleted = append(f.deleted, path)
			return f.newTask(true, ""), false
		}
		if !isDir {
			return notFound()
		}
		// A folder goes with everything in it, as on a real datastore.
		for _, k := range inFolder {
			delete(f.files, k)
		}
		var keep []string
		for _, d := range f.dirs {
			if d != "["+ds+"] "+rel {
				keep = append(keep, d)
			}
		}
		f.dirs = keep
		f.deleted = append(f.deleted, path)
		return f.newTask(true, ""), false
	}
	return "", true
}

func (f *fakeVC) put(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	ok := f.authed(r)
	f.puts = append(f.puts, r.RequestURI)
	fail := f.putFail
	f.putFail = 0
	f.mu.Unlock()
	if !ok {
		http.Error(w, "not authenticated", 401)
		return
	}
	if r.ContentLength < 0 {
		http.Error(w, "length required", 411)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	if fail != 0 {
		http.Error(w, "upload refused", fail)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/folder/")
	f.mu.Lock()
	f.files[r.URL.Query().Get("dcPath")+"|"+r.URL.Query().Get("dsName")+"|"+rel] = data
	f.mu.Unlock()
	w.WriteHeader(201)
}

func findPlace(t *testing.T, ps []Place, name string) Place {
	t.Helper()
	for _, p := range ps {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no place %q in %+v", name, ps)
	return Place{}
}

// ---------------------------------------------------------------------------

func TestCollectorVCenter(t *testing.T) {
	f := newFake(t)
	f.collectorInventory()
	c := connect(t, f)
	ps, err := c.Places()
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 { // no-pool.lab has no resource pool
		t.Fatalf("places: %+v", ps)
	}
	cl := findPlace(t, ps, "Cluster A")
	if !cl.Cluster || cl.Datacenter != "DC One" || len(cl.Datastores) != 2 || cl.Datastores[0].Name != "vsanDatastore" || cl.Datastores[0].FreeBytes != 2048<<30 {
		t.Fatalf("cluster place: %+v", cl)
	}
	if len(cl.Networks) != 2 || cl.Networks[0].Name != "DPG-dvportgroup-30" || !cl.Networks[0].Distributed || cl.Networks[1].VMs != 3 {
		t.Fatalf("cluster networks: %+v", cl.Networks)
	}
	solo := findPlace(t, ps, "esx-solo.lab")
	if solo.Cluster || len(solo.Datastores) != 1 || len(solo.Networks) != 2 {
		t.Fatalf("host place: %+v", solo)
	}
	if cl.HostCPUs != 32 || solo.HostCPUs != 2 {
		t.Fatalf("CPUs of a host: %d and %d", cl.HostCPUs, solo.HostCPUs)
	}

	// Upload: folder made with the datacenter named, file PUT under the dcPath.
	iso := bytes.Repeat([]byte("hcimig"), 1000)
	if err := c.Upload(cl, "datastore 1", "hcimig/hcimig-collector-ab12.iso", bytes.NewReader(iso), int64(len(iso))); err != nil {
		t.Fatal(err)
	}
	if got := f.files["Lab/DC One|datastore 1|hcimig/hcimig-collector-ab12.iso"]; !bytes.Equal(got, iso) {
		t.Fatalf("uploaded file missing; files: %v puts: %v", len(f.files), f.puts)
	}
	if len(f.dirs) != 1 || f.dirs[0] != "[datastore 1] hcimig" || f.dirDC[0] != "datacenter-2" {
		t.Fatalf("MakeDirectory %v %v", f.dirs, f.dirDC)
	}
	// A second upload finds the folder already there.
	if err := c.Upload(cl, "datastore 1", "hcimig/again.iso", bytes.NewReader(iso), int64(len(iso))); err != nil {
		t.Fatalf("second upload: %v", err)
	}
	f.putFail = 500
	if err := c.Upload(cl, "datastore 1", "hcimig/x.iso", bytes.NewReader(iso), int64(len(iso))); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("failed PUT: %v", err)
	}
	if err := c.Upload(cl, "datastore 1", "hcimig/huge.iso", bytes.NewReader(nil), 600<<30); err == nil || !strings.Contains(err.Error(), "free") {
		t.Fatalf("too large: %v", err)
	}
	if err := c.Upload(cl, "nope", "hcimig/x.iso", bytes.NewReader(nil), 1); err == nil {
		t.Fatal("unknown datastore accepted")
	}

	// Create on a cluster with a distributed port group: host named, DVS backing.
	ref, err := c.CreateCollector(cl, CollectorSpec{Name: "hcimig-collector-ab12", Datastore: "datastore 1", Network: "DPG-dvportgroup-30", ISO: "hcimig/hcimig-collector-ab12.iso"})
	if err != nil {
		t.Fatal(err)
	}
	req := f.createReq[0]
	if req.child("host").ref().Value != "host-41" || req.child("pool").ref().Value != "resgroup-8" || req.child("_this").ref().Value != "group-v3" {
		t.Fatalf("CreateVM_Task targets: host %v pool %v folder %v", req.child("host").ref(), req.child("pool").ref(), req.child("_this").ref())
	}
	var backing *node
	for _, dc := range req.child("config").children("deviceChange") {
		if dc.child("device").typ() == "VirtualVmxnet3" {
			backing = dc.path("device", "backing")
		}
	}
	if backing.typ() != "VirtualEthernetCardDistributedVirtualPortBackingInfo" || backing.str("port", "switchUuid") != "50 2a 7b" || backing.str("port", "portgroupKey") != "dvportgroup-30" {
		t.Fatalf("NIC backing: %+v", backing)
	}
	if vm := f.vms[ref]; vm == nil || vm.cpus != 4 || vm.mem != 4096 || vm.annotation != CollectorNote {
		t.Fatalf("created VM: %+v", vm)
	}
	if err := c.PowerOn(ref, time.Minute); err != nil || f.vms[ref].power != "poweredOn" {
		t.Fatalf("power on: %v", err)
	}

	// Standalone host in vCenter: no host argument, standard port group.
	ref2, err := c.CreateCollector(solo, CollectorSpec{Name: "c2", Datastore: "datastore 1", Network: "Backup", ISO: "hcimig/c2.iso"})
	if err != nil {
		t.Fatal(err)
	}
	if r := f.createReq[1]; r.child("host") != nil || r.path("config", "deviceChange") == nil {
		t.Fatal("host given for a standalone host")
	}
	if _, err := c.CreateCollector(solo, CollectorSpec{Name: "c3", Datastore: "datastore 1", Network: "nope", ISO: "x.iso"}); err == nil {
		t.Fatal("unknown network accepted")
	}

	// Remove: refuses a VM without the note, powers off and deletes ours,
	// and a VM that is already gone is fine.
	f.webVM("vm-1", "poweredOn")
	if _, _, err := c.RemoveCollector("vm-1"); err == nil || !strings.Contains(err.Error(), "not created by hcimig") || f.vms["vm-1"] == nil {
		t.Fatalf("foreign VM: %v", err)
	}
	if cpus, mem, err := c.RemoveCollector(ref); err != nil || f.vms[ref] != nil || cpus != 4 || mem != 4096 {
		t.Fatalf("remove: %v (%d CPU, %d MB)", err, cpus, mem)
	}
	if cpus, _, err := c.RemoveCollector(ref); err != nil || cpus != 0 {
		t.Fatalf("remove again: %v (%d CPU)", err, cpus)
	}
	if _, _, err := c.RemoveCollector(ref2); err != nil || f.count("PowerOffVM_Task") != 1 {
		t.Fatalf("remove powered-off VM: %v (power-offs %d)", err, f.count("PowerOffVM_Task"))
	}
}

func TestCollectorClusterNoUsableHost(t *testing.T) {
	f := newFake(t)
	f.collectorInventory()
	f.set("host-41", "runtime.connectionState", val("HostSystemConnectionState", "disconnected"))
	c := connect(t, f)
	ps, err := c.Places()
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.CreateCollector(findPlace(t, ps, "Cluster A"), CollectorSpec{Name: "x", Datastore: "datastore 1", Network: "VM Network", ISO: "x.iso"})
	if err == nil || !strings.Contains(err.Error(), "no connected host") {
		t.Fatalf("got %v", err)
	}
}

func TestCollectorStandaloneESXi(t *testing.T) {
	f := newFake(t)
	f.apiType = "HostAgent"
	f.collectorInventory()
	c := connect(t, f)
	ps, err := c.Places()
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].Name != "esxi01.lab" || ps[0].Cluster || ps[0].Datacenter != "ha-datacenter" ||
		len(ps[0].Datastores) != 1 || ps[0].Datastores[0].FreeBytes != 300<<30 || len(ps[0].Networks) != 1 || ps[0].Networks[0].VMs != 2 {
		t.Fatalf("places: %+v", ps)
	}
	iso := []byte("iso bytes")
	if err := c.Upload(ps[0], "datastore 1", "hcimig/c.iso", bytes.NewReader(iso), int64(len(iso))); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.files["ha-datacenter|datastore 1|hcimig/c.iso"], iso) || !strings.Contains(f.puts[0], "dcPath=ha-datacenter") {
		t.Fatalf("ESXi upload: %v", f.puts)
	}
	if len(f.dirDC) != 1 || f.dirDC[0] != "" {
		t.Fatalf("ESXi MakeDirectory must not name a datacenter: %v", f.dirDC)
	}
	ref, err := c.CreateCollector(ps[0], CollectorSpec{Name: "hcimig-collector-zz99", Datastore: "datastore 1", Network: "VM Network", ISO: "hcimig/c.iso"})
	if err != nil {
		t.Fatal(err)
	}
	r := f.createReq[0]
	if r.child("_this").ref().Value != "ha-folder-vm" || r.child("pool").ref().Value != "ha-root-pool" || r.child("host") != nil {
		t.Fatalf("ESXi CreateVM_Task: %+v", r)
	}
	if err := c.PowerOn(ref, time.Minute); err != nil {
		t.Fatal(err)
	}
	f.webVM("7", "poweredOff")
	if _, _, err := c.RemoveCollector("7"); err == nil {
		t.Fatal("ESXi: foreign VM deleted")
	}
	if _, _, err := c.RemoveCollector(ref); err != nil || f.vms[ref] != nil {
		t.Fatalf("ESXi remove: %v", err)
	}
}

func TestDeleteCollectorISO(t *testing.T) {
	for _, api := range []string{"VirtualCenter", "HostAgent"} {
		f := newFake(t)
		f.apiType = api
		f.collectorInventory()
		c := connect(t, f)
		ps, err := c.Places()
		if err != nil {
			t.Fatal(err)
		}
		p := ps[0]
		for _, x := range ps {
			if x.Name == "esx-solo.lab" {
				p = x
			}
		}
		iso := []byte("collector iso")
		up := func(rel string) {
			if err := c.Upload(p, "datastore 1", rel, bytes.NewReader(iso), int64(len(iso))); err != nil {
				t.Fatal(err)
			}
		}
		up("hcimig/hcimig-collector-ab12.iso")
		up("hcimig/hcimig-collector-cd34.iso") // another collector's ISO in the same folder
		dc := "Lab/DC One"
		if api == "HostAgent" {
			dc = "ha-datacenter"
		}
		f.addFile("datastore 1", "web01/web01.vmdk", []byte("a VM's disk elsewhere on the datastore"))

		// Not a collector ISO: refused before anything is called.
		for _, bad := range []string{"web01/web01.vmdk", "hcimig/../web01/web01.vmdk", "hcimig/sub/x.iso", "other/x.iso", "hcimig/", "hcimig/x.vmdk", "x.iso"} {
			if _, err := c.DeleteCollectorISO("datastore 1", bad); err == nil {
				t.Errorf("%s: %q accepted", api, bad)
			}
		}
		if len(f.deleted) != 0 {
			t.Fatalf("%s: deleted %v", api, f.deleted)
		}

		// Exactly that file; the folder stays while something else is in it.
		res, err := c.DeleteCollectorISO("datastore 1", "hcimig/hcimig-collector-ab12.iso")
		if err != nil || res.ISO != "deleted" || res.Folder != "kept" || res.FolderFiles != 1 {
			t.Fatalf("%s: %+v %v", api, res, err)
		}
		if len(f.deleted) != 1 || f.deleted[0] != "[datastore 1] hcimig/hcimig-collector-ab12.iso" {
			t.Fatalf("%s: deleted %v", api, f.deleted)
		}
		if f.files[dc+"|datastore 1|hcimig/hcimig-collector-cd34.iso"] == nil || f.files[dc+"|datastore 1|web01/web01.vmdk"] == nil {
			t.Fatalf("%s: other files touched", api)
		}
		// The last one: the empty folder goes too.
		res, err = c.DeleteCollectorISO("datastore 1", "hcimig/hcimig-collector-cd34.iso")
		if err != nil || res.ISO != "deleted" || res.Folder != "removed" {
			t.Fatalf("%s: %+v %v", api, res, err)
		}
		if len(f.deleted) != 3 || f.deleted[2] != "[datastore 1] hcimig" || f.files[dc+"|datastore 1|web01/web01.vmdk"] == nil {
			t.Fatalf("%s: deleted %v", api, f.deleted)
		}
		// Already gone (deleted by hand): fine, nothing else is touched.
		res, err = c.DeleteCollectorISO("datastore 1", "hcimig/hcimig-collector-ab12.iso")
		if err != nil || res.ISO != "not-found" || res.Folder != "not-found" || len(f.deleted) != 3 {
			t.Fatalf("%s: again %+v %v %v", api, res, err, f.deleted)
		}
		if _, err := c.DeleteCollectorISO("no such datastore", "hcimig/hcimig-collector-ab12.iso"); err == nil {
			t.Fatalf("%s: unknown datastore accepted", api)
		}
	}
}
