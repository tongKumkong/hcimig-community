package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// ---------------------------------------------------------------------------
// A small standalone-ESXi fake: only what a collector deployment calls. The
// vmware package has the full fake (both vCenter and ESXi shapes); this one
// lets the manager's state machine run against real SOAP over HTTPS.

type esxFake struct {
	srv     *httptest.Server
	mu      sync.Mutex
	vms     map[string]*esxVM
	putFail int
	puts    map[string][]byte
	deleted []string
	calls   []string
	next    int
	cookie  string
	// fail: SOAP method (or "PUT") -> how many more calls of it fail.
	fail map[string]int
	// putHold: an upload waits until it is closed (set before the upload).
	putHold chan struct{}
}

type esxVM struct{ name, power, note, iso, cpus, mem, card string }

const esxPW = "esx-Root-pw-99"

var (
	reMethod = regexp.MustCompile(`<soapenv:Body><(\w+)`)
	reThis   = regexp.MustCompile(`<_this type="[^"]*">([^<]*)</_this>`)
	reObj    = regexp.MustCompile(`<obj type="([^"]*)">([^<]*)</obj>`)
	rePath   = regexp.MustCompile(`<pathSet>([^<]*)</pathSet>`)
	reType   = regexp.MustCompile(`<type>([^<]*)</type>`)
	reName   = regexp.MustCompile(`<config><name>([^<]*)</name>`)
	reNote   = regexp.MustCompile(`<annotation>([^<]*)</annotation>`)
	reISO    = regexp.MustCompile(`<fileName>([^<]*)</fileName>`)
	reCPUs   = regexp.MustCompile(`<numCPUs>([^<]*)</numCPUs>`)
	reMem    = regexp.MustCompile(`<memoryMB>([^<]*)</memoryMB>`)
	reCard   = regexp.MustCompile(`xsi:type="(Virtual(?:E1000|Vmxnet3))"`)
)

func newESX(t *testing.T) *esxFake {
	f := &esxFake{vms: map[string]*esxVM{"vm-7": {name: "someone else", power: "poweredOn"}}, puts: map[string][]byte{}, fail: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/sdk", f.soap)
	mux.HandleFunc("/folder/", f.put)
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func mref(t, v string) string {
	return `<val xsi:type="ManagedObjectReference" type="` + t + `">` + v + `</val>`
}
func marr(t string, vs ...string) string {
	s := `<val xsi:type="ArrayOfManagedObjectReference">`
	for _, v := range vs {
		s += `<ManagedObjectReference type="` + t + `">` + v + `</ManagedObjectReference>`
	}
	return s + `</val>`
}
func sval(typ, v string) string { return `<val xsi:type="` + typ + `">` + v + `</val>` }

// props of the static inventory: object -> path -> <val>
var esxObjs = map[string]map[string]string{
	"ComputeResource:ha-compute-res": {"name": sval("xsd:string", "esxi01.lab"), "resourcePool": mref("ResourcePool", "ha-root-pool"),
		"datastore": marr("Datastore", "ds-1", "ds-2"), "network": marr("Network", "net-a", "net-b"), "parent": mref("Folder", "ha-folder-host"),
		"host": marr("HostSystem", "ha-host")},
	"Folder:ha-folder-host":    {"parent": mref("Datacenter", "ha-datacenter")},
	"Datacenter:ha-datacenter": {"name": sval("xsd:string", "ha-datacenter"), "vmFolder": mref("Folder", "ha-folder-vm")},
	"Datastore:ds-1": {"summary.name": sval("xsd:string", "datastore1"), "summary.type": sval("xsd:string", "VMFS"),
		"summary.freeSpace": sval("xsd:long", fmt.Sprint(int64(100)<<30)), "summary.accessible": sval("xsd:boolean", "true"), "parent": mref("Folder", "ha-folder-datastore"),
		"browser": mref("HostDatastoreBrowser", "browser-1")},
	"Datastore:ds-2": {"summary.name": sval("xsd:string", "big"), "summary.type": sval("xsd:string", "VMFS"),
		"summary.freeSpace": sval("xsd:long", fmt.Sprint(int64(900)<<30)), "summary.accessible": sval("xsd:boolean", "true"), "parent": mref("Folder", "ha-folder-datastore"),
		"browser": mref("HostDatastoreBrowser", "browser-2")},
	"Network:net-a": {"name": sval("xsd:string", "VM Network"), "vm": marr("VirtualMachine", "1", "2", "3")},
	"Network:net-b": {"name": sval("xsd:string", "Mgmt"), "vm": marr("VirtualMachine", "4")},
}

func (f *esxFake) objXML(typ, id string, paths []string) (string, bool) {
	var props map[string]string
	switch typ {
	case "VirtualMachine":
		vm := f.vms[id]
		if vm == nil {
			return "", false
		}
		props = map[string]string{"name": sval("xsd:string", vm.name), "runtime.powerState": sval("VirtualMachinePowerState", vm.power),
			"config.annotation": sval("xsd:string", vm.note), "config.hardware.numCPU": sval("xsd:int", vm.cpus), "config.hardware.memoryMB": sval("xsd:int", vm.mem)}
	case "Task":
		res := ""
		if strings.HasPrefix(id, "task-vm-") {
			res = `<result type="VirtualMachine" xsi:type="ManagedObjectReference">` + strings.TrimPrefix(id, "task-") + `</result>`
		}
		if strings.HasPrefix(id, "task-search-") {
			// The folder listing: what is still in hcimig/ on that datastore.
			ds := strings.TrimPrefix(id, "task-search-")
			res = `<result xsi:type="HostDatastoreBrowserSearchResults">`
			for k := range f.puts {
				if strings.HasPrefix(k, "/folder/hcimig/") && strings.HasSuffix(k, "&dsName="+ds) {
					res += `<file xsi:type="FileInfo"><path>` + strings.TrimPrefix(k[:strings.Index(k, "?")], "/folder/hcimig/") + `</path></file>`
				}
			}
			res += `</result>`
		}
		props = map[string]string{"info": sval("TaskInfo", `<key>`+id+`</key><state>success</state>`+res)}
	default:
		props = esxObjs[typ+":"+id]
	}
	s := `<objects><obj type="` + typ + `">` + id + `</obj>`
	for _, p := range paths {
		if v, ok := props[p]; ok {
			s += `<propSet><name>` + p + `</name>` + v + `</propSet>`
		}
	}
	return s + `</objects>`, true
}

func (f *esxFake) soap(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	body := string(b)
	m := reMethod.FindStringSubmatch(body)
	if m == nil {
		http.Error(w, "bad", 400)
		return
	}
	method := m[1]
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, method)
	fault := func(typ, msg string) {
		w.WriteHeader(500)
		fmt.Fprintf(w, `<?xml version="1.0"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><soapenv:Body><soapenv:Fault><faultcode>ServerFaultCode</faultcode><faultstring>%s</faultstring><detail><%sFault xmlns="urn:vim25" xsi:type="%s"></%sFault></detail></soapenv:Fault></soapenv:Body></soapenv:Envelope>`, msg, typ, typ, typ)
	}
	if method != "RetrieveServiceContent" && method != "Login" {
		if c, err := r.Cookie("vmware_soap_session"); err != nil || f.cookie == "" || strings.Trim(c.Value, `"`) != f.cookie {
			fault("NotAuthenticated", "not authenticated")
			return
		}
	}
	this := ""
	if t := reThis.FindStringSubmatch(body); t != nil {
		this = t[1]
	}
	if f.fail[method] > 0 {
		f.fail[method]--
		fault("SystemError", "injected failure of "+method)
		return
	}
	task := func(id string) string { return `<returnval type="Task">` + id + `</returnval>` }
	out := ""
	switch method {
	case "RetrieveServiceContent":
		out = `<returnval><rootFolder type="Folder">ha-folder-root</rootFolder><propertyCollector type="PropertyCollector">ha-property-collector</propertyCollector><viewManager type="ViewManager">ViewManager</viewManager><about><name>VMware ESXi</name><fullName>VMware ESXi 7.0.3 build-1</fullName><version>7.0.3</version><build>1</build><apiType>HostAgent</apiType><apiVersion>7.0</apiVersion></about><sessionManager type="SessionManager">ha-sessionmgr</sessionManager><fileManager type="FileManager">ha-nfc-file-manager</fileManager></returnval>`
	case "Login":
		if !strings.Contains(body, "<password>"+esxPW+"</password>") {
			fault("InvalidLogin", "Cannot complete login due to an incorrect user name or password.")
			return
		}
		f.next++
		f.cookie = fmt.Sprintf("s%d", f.next)
		w.Header().Add("Set-Cookie", `vmware_soap_session="`+f.cookie+`"; Path=/; HttpOnly; Secure;`)
		out = `<returnval><key>k</key></returnval>`
	case "Logout", "DestroyView", "MakeDirectory":
	case "CreateContainerView":
		out = `<returnval type="ContainerView">view-` + reType.FindStringSubmatch(body)[1] + `</returnval>`
	case "RetrievePropertiesEx":
		var paths []string
		for _, p := range rePath.FindAllStringSubmatch(body, -1) {
			paths = append(paths, p[1])
		}
		o := reObj.FindStringSubmatch(body)
		out = "<returnval>"
		if o[1] == "ContainerView" {
			typ := strings.TrimPrefix(o[2], "view-")
			for k := range esxObjs {
				if strings.HasPrefix(k, typ+":") {
					x, _ := f.objXML(typ, strings.TrimPrefix(k, typ+":"), paths)
					out += x
				}
			}
		} else {
			x, ok := f.objXML(o[1], o[2], paths)
			if !ok {
				fault("ManagedObjectNotFound", "The object has already been deleted")
				return
			}
			out += x
		}
		out += "</returnval>"
	case "CreateVM_Task":
		name := reName.FindStringSubmatch(body)[1]
		for _, v := range f.vms {
			if v.name == name {
				fault("DuplicateName", "The name '"+name+"' already exists.")
				return
			}
		}
		f.next++
		id := fmt.Sprintf("vm-%d", 100+f.next)
		f.vms[id] = &esxVM{name: name, power: "poweredOff", note: reNote.FindStringSubmatch(body)[1], iso: reISO.FindStringSubmatch(body)[1],
			cpus: reCPUs.FindStringSubmatch(body)[1], mem: reMem.FindStringSubmatch(body)[1], card: reCard.FindStringSubmatch(body)[1]}
		out = task("task-" + id)
	case "PowerOnVM_Task", "PowerOffVM_Task":
		if f.vms[this] == nil {
			fault("ManagedObjectNotFound", "The object has already been deleted")
			return
		}
		f.vms[this].power = map[string]string{"PowerOnVM_Task": "poweredOn", "PowerOffVM_Task": "poweredOff"}[method]
		out = task("task-1")
	case "Destroy_Task":
		delete(f.vms, this)
		out = task("task-2")
	case "DeleteDatastoreFile_Task", "SearchDatastore_Task":
		// "[big] hcimig/x.iso" -> the uploaded file's key
		re := regexp.MustCompile(`<(?:name|datastorePath)>\[([^\]]*)\] ([^<]*)</`)
		p := re.FindStringSubmatch(body)
		if p == nil {
			fault("InvalidArgument", "no path")
			return
		}
		if method == "SearchDatastore_Task" {
			out = task("task-search-" + p[1])
			break
		}
		f.deleted = append(f.deleted, "["+p[1]+"] "+p[2])
		delete(f.puts, "/folder/"+p[2]+"?dcPath=ha-datacenter&dsName="+p[1])
		out = task("task-3")
	default:
		fault("NotImplemented", method)
		return
	}
	w.Header().Set("Content-Type", "text/xml")
	fmt.Fprintf(w, `<?xml version="1.0"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema"><soapenv:Body><%sResponse xmlns="urn:vim25">%s</%sResponse></soapenv:Body></soapenv:Envelope>`, method, out, method)
}

func (f *esxFake) put(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	hold := f.putHold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != "PUT" {
		http.Error(w, "only PUT here", 405)
		return
	}
	f.calls = append(f.calls, "PUT")
	if f.fail["PUT"] > 0 {
		f.fail["PUT"]--
		http.Error(w, "upload refused by the datastore", 500)
		return
	}
	if f.putFail != 0 {
		http.Error(w, "upload refused by the datastore", f.putFail)
		return
	}
	f.puts[r.URL.Path+"?"+r.URL.RawQuery] = b
	w.WriteHeader(201)
}

func (f *esxFake) vm(name string) (string, *esxVM) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, v := range f.vms {
		if v.name == name {
			return id, v
		}
	}
	return "", nil
}

// ---------------------------------------------------------------------------

const slotPad = 4096

func collectorManager(t *testing.T, dir string) (*Manager, *httptest.Server) {
	t.Helper()
	dist := filepath.Join(dir, "dist")
	os.MkdirAll(dist, 0o700)
	if _, err := os.Stat(filepath.Join(dist, "hcimig-boot.iso")); err != nil {
		iso := append(bytes.Repeat([]byte{0}, slotPad), []byte(slotMarker)...)
		iso = append(iso, bytes.Repeat([]byte(" "), slotSize)...)
		iso = append(iso, bytes.Repeat([]byte{1}, 200000)...)
		os.WriteFile(filepath.Join(dist, "hcimig-boot.iso"), iso, 0o600)
	}
	m, err := New(Config{DataDir: filepath.Join(dir, "data"), Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: dist, LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	m.Prepare()
	m.collectorWait, m.detachWait = 5*time.Second, 2*time.Second
	t.Cleanup(m.Close)
	srv := httptest.NewServer(m.Handler())
	t.Cleanup(srv.Close)
	letGo(t, m)
	return m, srv
}

func api(t *testing.T, m *Manager, srv *httptest.Server, method, path string, body interface{}) (int, map[string]interface{}) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, srv.URL+path, rd)
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	req.Header.Set("X-Hcimig", "1")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var out map[string]interface{}
	json.NewDecoder(r.Body).Decode(&out)
	return r.StatusCode, out
}

func signIn(m *Manager, f *esxFake) *Connection {
	c := &Connection{Name: "esx", Kind: "vsphere", URL: f.srv.URL, User: "root", password: esxPW, Thumbprint: certOf(f.srv)}
	m.addConnection(c)
	return c
}

func colState(m *Manager, name string) Collector {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.Conns[name]; c != nil && c.Collector != nil {
		return *c.Collector
	}
	return Collector{}
}

func waitState(t *testing.T, m *Manager, want string) Collector {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		c := colState(m, "esx")
		if c.State == want {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("collector state %q (%s), want %q", c.State, c.Detail, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func statusJSON(vms ...collector.VMStatus) json.RawMessage {
	b, _ := json.Marshal(collector.Status{Collector: true, VMs: vms})
	return b
}

func pollCmds(t *testing.T, m *Manager, n *Node, st json.RawMessage) []Command {
	t.Helper()
	m.mu.Lock()
	secret := n.Secret
	m.mu.Unlock()
	cmds, err := m.poll(n.ID, secret, st, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	return cmds
}

// A collector gets 4 CPUs, no more than a host has (its VM would not start),
// or the number somebody asked for.
func TestCollectorCPUs(t *testing.T) {
	for host, want := range map[int]int{0: 4, 1: 1, 2: 2, 4: 4, 64: 4} {
		if n := collectorCPUs(vmware.Place{HostCPUs: host}); n != want {
			t.Errorf("a host with %d CPUs: %d, want %d", host, n, want)
		}
	}
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	signIn(m, f)
	for _, n := range []int{-1, 33} {
		if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", map[string]int{"cpus": n}); code != 400 || out["error"] != "cpus: 1 to 32 for a collector" {
			t.Fatalf("%d CPUs: %d %v", n, code, out)
		}
	}
	code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", map[string]int{"cpus": 8})
	if code != 200 || out["cpus"] != 8.0 {
		t.Fatalf("deploy: %d %v", code, out)
	}
	waitState(t, m, "waiting")
	if _, vm := f.vm(out["name"].(string)); vm == nil || vm.cpus != "8" {
		t.Fatalf("VM %+v", vm)
	}
}

func TestCollectorDeployRouteRestartRemove(t *testing.T) {
	f := newESX(t)
	dir := t.TempDir()
	m, srv := collectorManager(t, dir)
	c := signIn(m, f)

	// Without a collector the manager reads VMs itself.
	if handled, err := m.attachViaCollector(c, "vm-1", "web01"); handled || err != nil {
		t.Fatalf("no collector: handled=%v %v", handled, err)
	}

	code, pl := api(t, m, srv, "GET", "/api/connections/esx/places", nil)
	places, _ := pl["places"].([]interface{})
	if code != 200 || len(places) != 1 || pl["default_place"] != "esxi01.lab" {
		t.Fatalf("places %d %v", code, pl)
	}
	p0 := places[0].(map[string]interface{})
	if p0["default_datastore"] != "big" || p0["default_network"] != "VM Network" || p0["default_cpus"] != 4.0 {
		t.Fatalf("defaults %v", p0)
	}

	// One click: every choice defaulted.
	code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil)
	if code != 200 {
		t.Fatalf("deploy: %d %v", code, out)
	}
	name := out["name"].(string)
	if !regexp.MustCompile(`^hcimig-collector-[0-9a-f]{4}$`).MatchString(name) || out["datastore"] != "big" || out["network"] != "VM Network" {
		t.Fatalf("deploy answer %v", out)
	}
	if code, _ := api(t, m, srv, "POST", "/api/connections/esx/collector", nil); code != 400 {
		t.Fatal("second collector accepted")
	}
	col := waitState(t, m, "waiting")
	iso := f.puts["/folder/hcimig/"+name+".iso?dcPath=ha-datacenter&dsName=big"]
	if len(iso) == 0 {
		t.Fatalf("ISO not uploaded: %v", len(f.puts))
	}
	i := bytes.Index(iso, []byte(slotMarker))
	var slot map[string]string
	if err := json.Unmarshal(bytes.TrimSpace(iso[i+len(slotMarker):i+len(slotMarker)+slotSize]), &slot); err != nil {
		t.Fatal(err)
	}
	if slot["mode"] != "collector" || slot["name"] != name || !proto.IsJoinCode(slot["enroll"]) || !strings.Contains(slot["manager"], "#sha256="+m.fp) {
		t.Fatalf("slot %v", slot)
	}
	ref, vm := f.vm(name)
	if vm == nil || vm.power != "poweredOn" || col.VMRef != ref || !strings.Contains(vm.note, "hcimig collector") {
		t.Fatalf("VM %v %+v col %+v", ref, vm, col)
	}

	// It reports in: bound to the connection.
	n, err := m.register(&RegisterReq{Kind: "collector", Name: name, Version: "test", IPs: []string{"10.9.9.9"}}, "10.9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	col = waitState(t, m, "ready")
	if col.NodeID != n.ID || col.Late {
		t.Fatalf("bound %+v", col)
	}

	// Attach goes to the collector, with the login, not to a local child.
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-1&name=web01", nil); code != 200 {
		t.Fatalf("attach %d %v", code, out)
	}
	cmds := pollCmds(t, m, n, statusJSON())
	if len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.VM != "vm-1" || cmds[0].Attach.Password != esxPW || cmds[0].Attach.URL != f.srv.URL || cmds[0].Attach.Name != "web01" {
		t.Fatalf("commands %+v", cmds)
	}
	conns.mu.Lock()
	local := len(conns.children)
	conns.mu.Unlock()
	if local != 0 {
		t.Fatal("a local child was started")
	}
	running := statusJSON(collector.VMStatus{VM: "vm-1", Connection: "esx", Name: "web01", Running: true})
	if cmds := pollCmds(t, m, n, running); len(cmds) != 0 {
		t.Fatalf("attach sent again although running: %+v", cmds)
	}
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/attach?vm=vm-1&name=web01", nil); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "already added") {
		t.Fatalf("attach twice: %d %v", code, out)
	}
	// The console's sources list and the source node's origin.
	src := addAgent(t, m, "web01", "00:50:56:00:00:01")
	m.mu.Lock()
	src.Via = name
	m.mu.Unlock()
	_, st := api(t, m, srv, "GET", "/api/state", nil)
	cv := st["connections"].([]interface{})[0].(map[string]interface{})
	srcs := cv["sources"].([]interface{})
	if cv["collector"].(map[string]interface{})["state"] != "ready" || len(srcs) != 1 || srcs[0].(map[string]interface{})["running"] != true || srcs[0].(map[string]interface{})["via"] != name {
		t.Fatalf("state view %v", cv)
	}
	if strings.Contains(fmt.Sprint(st), esxPW) {
		t.Fatal("password in /api/state")
	}

	// The collector reboots: it enrolls again under its name and gets its
	// VM again. A reboot is silent first (its join code does not displace
	// a collector that reports: codeReclaim).
	nodeSilent(m, n.ID)
	n2, err := m.register(&RegisterReq{Kind: "collector", Name: name, Version: "test"}, "10.9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	if n2.ID != n.ID {
		t.Fatal("collector got a new identity")
	}
	if cmds := pollCmds(t, m, n2, statusJSON()); len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.VM != "vm-1" {
		t.Fatalf("after re-enroll: %+v", cmds)
	}

	// The manager restarts with kept sign-ins (the default): the collector
	// gets its VM again without anybody typing the password.
	mk, _ := collectorManager(t, dir)
	if ck := mk.Conns["esx"]; ck.password != esxPW || ck.Collector == nil || len(ck.Collector.VMs) != 1 {
		t.Fatalf("restart with kept sign-ins: collector %+v, signed in %v", ck.Collector, ck.password != "")
	}
	if cmds := pollCmds(t, mk, mk.Nodes[n.ID], statusJSON()); len(cmds) != 1 || cmds[0].Cmd != "attach" || cmds[0].Attach.VM != "vm-1" || cmds[0].Attach.Password != esxPW {
		t.Fatalf("restart with kept sign-ins: the collector was not sent its VM again: %+v", cmds)
	}

	// The manager restarts while sign-ins are not kept: binding and VM
	// survive, the password does not.
	forgetSignins(m)
	m2, srv2 := collectorManager(t, dir)
	c2 := m2.Conns["esx"]
	if c2.password != "" || c2.Collector == nil || c2.Collector.Name != name || c2.Collector.VMRef != ref || c2.Collector.State != "ready" || len(c2.Collector.VMs) != 1 {
		t.Fatalf("after restart %+v", c2.Collector)
	}
	nn := m2.Nodes[n.ID]
	if cmds := pollCmds(t, m2, nn, statusJSON()); len(cmds) != 0 {
		t.Fatalf("attach sent without a password: %+v", cmds)
	}
	_, st = api(t, m2, srv2, "GET", "/api/state", nil)
	if cv := st["connections"].([]interface{})[0].(map[string]interface{}); cv["unlocked"] != false || cv["collector"] == nil {
		t.Fatalf("locked view %v", cv)
	}
	signIn(m2, f) // the password is entered again: the collector is kept and gets its VM
	if cmds := pollCmds(t, m2, nn, statusJSON()); len(cmds) != 1 || cmds[0].Attach.Password != esxPW {
		t.Fatalf("after sign-in: %+v", cmds)
	}
	if code, _ := api(t, m2, srv2, "DELETE", "/api/connections/esx", nil); code != 400 {
		t.Fatal("connection with a collector removed")
	}

	// Remove: readers are told to stop, then the VM is deleted and the node
	// forgotten. Its last status (nothing running) is from before the
	// detach: the manager waits for one after it (and not for its time
	// limit, set long here so that a slow machine cannot reach it).
	m2.mu.Lock()
	m2.detachWait = time.Minute
	m2.mu.Unlock()
	if code, out := api(t, m2, srv2, "DELETE", "/api/connections/esx/collector", nil); code != 200 {
		t.Fatalf("remove %d %v", code, out)
	}
	// Round 10: the removal says where it is.
	if cs := colState(m2, "esx"); cs.State != "removing" || cs.Step != "stopping-readers" {
		t.Fatalf("while the readers stop: %s %s", cs.State, cs.Step)
	}
	m2.mu.Lock()
	colView, _ := m2.collectorView(m2.Conns["esx"])
	m2.mu.Unlock()
	if colView["step"] != "stopping-readers" {
		t.Fatalf("view: %v", colView)
	}
	cmds = nil
	for deadline := time.Now().Add(20 * time.Second); len(cmds) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("no detach")
		}
		cmds = pollCmds(t, m2, nn, running)
	}
	if len(cmds) != 1 || cmds[0].Cmd != "detach" || cmds[0].VM != "" {
		t.Fatalf("detach %+v", cmds)
	}
	pollCmds(t, m2, nn, statusJSON()) // nothing runs any more
	deadline := time.Now().Add(10 * time.Second)
	for colState(m2, "esx").Name != "" {
		if time.Now().After(deadline) {
			t.Fatalf("not removed: %+v", colState(m2, "esx"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, vm := f.vm(name); vm != nil {
		t.Fatal("collector VM still exists")
	}
	if m2.Nodes[n.ID] != nil {
		t.Fatal("collector node kept")
	}
	// Its ISO file went too, and then the folder (nothing else was in it);
	// nothing else was deleted on the datastore.
	f.mu.Lock()
	deleted := append([]string(nil), f.deleted...)
	f.mu.Unlock()
	if strings.Join(deleted, ",") != "[big] hcimig/"+name+".iso,[big] hcimig" {
		t.Fatalf("deleted on the datastore: %v", deleted)
	}
	if b := stateBytes(t, filepath.Join(dir, "data")); bytes.Contains(b, []byte(esxPW)) {
		t.Fatal("password in state.json")
	}
	for _, e := range m2.tr.Recent(2000) {
		if b, _ := json.Marshal(e); bytes.Contains(b, []byte(esxPW)) {
			t.Fatalf("password in event %s", b)
		}
	}
	steps := map[string]bool{}
	for _, e := range append(m.tr.Recent(2000), m2.tr.Recent(2000)...) {
		steps[e.Step] = true
	}
	for _, s := range []string{"collector.upload", "collector.create", "collector.power-on", "collector.enroll", "collector.attach", "collector.detach", "collector.remove", "cleanup.collector-iso"} {
		if !steps[s] {
			t.Errorf("no %s event", s)
		}
	}
}

func TestCollectorRouting(t *testing.T) {
	f := newESX(t)
	m, _ := collectorManager(t, t.TempDir())
	c := signIn(m, f)
	n, _ := m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-ab12"}, "10.0.0.9")
	m.mu.Lock()
	c.Collector = &Collector{Name: "hcimig-collector-ab12", State: "ready", NodeID: n.ID, VMs: []CollectorVM{{VM: "vm-1"}}}
	n.LastSeen = time.Now().Add(-10 * time.Minute) // offline
	m.mu.Unlock()
	if handled, err := m.attachViaCollector(c, "vm-1", ""); !handled || err == nil || !strings.Contains(err.Error(), "not reporting") {
		t.Fatalf("offline collector, its VM: %v %v", handled, err)
	}
	if handled, err := m.attachViaCollector(c, "vm-2", ""); handled || err != nil {
		t.Fatalf("offline collector, other VM must be read locally: %v %v", handled, err)
	}
	m.mu.Lock()
	n.LastSeen = time.Now()
	m.mu.Unlock()
	if handled, err := m.attachViaCollector(c, "vm-2", "db"); !handled || err != nil {
		t.Fatalf("online collector: %v %v", handled, err)
	}
	m.mu.Lock()
	c.Collector.State = "waiting"
	m.mu.Unlock()
	if handled, _ := m.attachViaCollector(c, "vm-3", ""); handled {
		t.Fatal("a collector that has not reported in took a VM")
	}
}

func TestCollectorUploadFails(t *testing.T) {
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	signIn(m, f)
	f.mu.Lock()
	f.putFail = 507
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", CollectorReq{Datastore: "datastore1", Network: "Mgmt"}); code != 200 {
		t.Fatalf("deploy %d %v", code, out)
	}
	col := waitState(t, m, "failed")
	if !strings.Contains(col.Detail, "507") || col.VMRef != "" {
		t.Fatalf("failed: %+v", col)
	}
	f.mu.Lock()
	calls := append([]string(nil), f.calls...)
	f.mu.Unlock()
	for _, x := range calls {
		if x == "CreateVM_Task" {
			t.Fatal("VM created after a failed upload")
		}
	}
	// Bad choices are refused before anything happens.
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", CollectorReq{Datastore: "nope"}); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "nope") {
		t.Fatalf("bad datastore %d %v", code, out)
	}
	// A failed deployment without a VM can simply be tried again.
	f.mu.Lock()
	f.putFail = 0
	f.mu.Unlock()
	if code, out := api(t, m, srv, "POST", "/api/connections/esx/collector", nil); code != 200 {
		t.Fatalf("retry %d %v", code, out)
	}
	waitState(t, m, "waiting")
}

func TestCollectorEnrollTimeoutAndRestart(t *testing.T) {
	f := newESX(t)
	dir := t.TempDir()
	m, srv := collectorManager(t, dir)
	m.collectorWait = 300 * time.Millisecond
	signIn(m, f)
	_, out := api(t, m, srv, "POST", "/api/connections/esx/collector", CollectorReq{IP: "192.168.7.20", GW: "192.168.7.1"})
	name, _ := out["name"].(string)
	deadline := time.Now().Add(10 * time.Second)
	for !colState(m, "esx").Late {
		if time.Now().After(deadline) {
			t.Fatalf("no timeout: %+v", colState(m, "esx"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	col := colState(m, "esx")
	if col.State != "waiting" || !strings.Contains(col.Detail, "console") || col.IP != "192.168.7.20/24" {
		t.Fatalf("late: %+v", col)
	}
	_, vm := f.vm(name)
	if vm == nil {
		t.Fatal("no VM")
	}
	// It may still report in later.
	m.register(&RegisterReq{Kind: "collector", Name: name}, "192.168.7.20")
	if c := waitState(t, m, "ready"); c.Late || c.Detail != "" {
		t.Fatalf("late enroll %+v", c)
	}
	// A deployment cut short by a restart is marked failed.
	m.mu.Lock()
	m.Conns["esx"].Collector.State = "uploading"
	m.save()
	m.mu.Unlock()
	forgetSignins(m) // the case below is a manager that has no password after its restart
	m2, _ := collectorManager(t, dir)
	if c := m2.Conns["esx"].Collector; c.State != "failed" || !strings.Contains(c.Detail, "restarted") {
		t.Fatalf("after restart %+v", c)
	}
	// Removing it without the password is refused (the VM exists).
	if err := m2.removeCollector(m2.Conns["esx"]); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("remove without password: %v", err)
	}
}

func TestCollectorRemoveRefusesDuringCopy(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	c := &Connection{Name: "esx", Kind: "vsphere", URL: "https://127.0.0.1:1", User: "root", password: esxPW}
	m.addConnection(c)
	src := addAgent(t, m, "web01", "00:50:56:00:00:09")
	j := addJob(t, m, src)
	m.mu.Lock()
	src.Via = "hcimig-collector-zz00"
	c.Collector = &Collector{Name: "hcimig-collector-zz00", State: "ready"}
	j.State = "syncing"
	m.mu.Unlock()
	if err := m.removeCollector(c); err == nil || !strings.Contains(err.Error(), "1 copy runs through this collector (") {
		t.Fatalf("got %v", err)
	}
	_ = trace.Info
}
