package vmware

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// ---------------------------------------------------------------------------
// Fake vSphere server: answers exactly the SOAP calls this package makes and
// serves /folder with Range support.

type fakeDisk struct {
	key, ctrl, unit int
	label           string
	file            string // "[ds] dir/name.vmdk"
	ds              string // datastore moref
	capacity        int64
	kbOnly          bool   // only capacityInKB (old servers)
	backing         string // xsi:type
	extra           string // extra backing XML
	mode            string // diskMode (default persistent)
	filters         []string
}

type fakeSnap struct {
	id, name string
	changeID string
	desc     string
	created  string // createTime; "": 2026-01-01
	tracked  string // "true", "false": whether tracking was on when it was taken; "": not said
}

type fakeVM struct {
	id, name, power, guest, firmware, tools string
	hwv                                     string            // config.version; "" = vmx-13
	alloc                                   map[string]string // config.cpuAllocation, config.memoryAllocation, as set by a person
	diskMore                                string            // of each disk device
	guestID                                 string
	cpus                                    int
	mem                                     int64
	template, cbt                           bool
	cbtAsked                                int // times ReconfigVM_Task asked for changed-block tracking
	// noOwnChangeID: as a real ESXi 6.5: only a snapshot's configuration
	// carries the disks' change ids, the VM's own does not.
	noOwnChangeID    bool
	ctrls            string // controller <device> XML (already rendered, element name placeholder %s)
	disks            []fakeDisk
	nics             string
	guestNet         string   // what VMware Tools say of its cards (<GuestNicInfo> ...); "": nothing
	nicEdits, nicRaw []string // what ReconfigVM_Task was asked to do to devices
	networks         string
	bootKey          int
	snaps            []fakeSnap
	toolsMissing     bool // quiesced snapshots fail
	noSnapPerm       bool
	noRead           bool
	changeGen        int
	// ctkBroken: tracking is on and gives change ids, and every question is
	// refused with FileFault until it is switched off and on (a site,
	// 2026-12-23). cbtOff: times it was switched off. changeUUID: the
	// tracking's id ("": "52 aa").
	ctkBroken  bool
	cbtOff     int
	changeUUID string
	// unmerged: the VM runs on delta files although it has no snapshot
	// (vSphere: consolidation needed). leavesDelta: a snapshot's removal ends
	// so; locked: how many times merging the disks fails with FileLocked.
	unmerged, leavesDelta bool
	// chain: it runs on the files of a snapshot that stays, or is a linked
	// clone: the same files, and nothing to be merged.
	chain          bool
	locked, merges int
	// doing: the operations vSphere has under way with the VM; disabled: the
	// calls that are switched off for it; snapFault: the fault the call that
	// takes a snapshot answers with (busy_test.go).
	doing, disabled []string
	snapFault       string
	// noCtk: tracking is switched on but has no files yet (it was enabled
	// while the VM was off): questions fail until a snapshot is taken.
	noCtk      bool
	annotation string
	managedBy  string // the key of the product that looks after it
	// failsAtMerge: a snapshot's removal ends as a failed task at the merge,
	// and the snapshot is gone all the same.
	failsAtMerge bool
	// snapBlind: how many times the question what a snapshot holds fails.
	snapBlind int
	// stores: every datastore the VM has a file on (default: datastore-11);
	// snapDir: its snapshot directory, "[datastore] dir" (space_test.go).
	stores  []string
	snapDir string
	// uuid, instUUID: config.uuid and config.instanceUuid; custom: custom
	// attribute key -> value (metadata_test.go).
	uuid, instUUID string
	custom         map[string]string
	more           map[string]string // property path -> <val> XML (hostclock_test.go)
	// stops: what its log says, in microseconds, each time a snapshot was made
	// (0) and removed (1) (stood_test.go).
	stops [2][]int
}

type fakeTask struct {
	polls  int
	name   string // not "": another program's, which goes on
	result string // inner of info on success (result element) or error XML
	failed bool
}

type fakeObj struct{ typ, name, parent, dsType string }

type fakeVC struct {
	t          *testing.T
	softExpiry bool   // an ended session is answered inside RetrievePropertiesEx, not as a SOAP fault
	version    string // about.version; "": 6.5.0
	folderSays int    // the status /folder answers everything with, 0: it serves
	logSays    int    // the same for the log of a VM; 200: all of it, whatever is asked for
	// perf: how long the VM's writes and reads take, in ms (QueryPerf; nil:
	// this server has no performance counters), by the samples asked for.
	perf func(samples int) (write, read int)
	// day: what its disks moved and its processors did in an hour of the last day,
	// by the hour in UTC (stood_test.go).
	day      func(hour int) (disk, cpu int)
	srv      *httptest.Server
	mu       sync.Mutex
	apiType  string
	sessions map[string]bool
	nextID   int
	logins   int
	logouts  int
	vms      map[string]*fakeVM
	order    []string
	objs     map[string]fakeObj
	files    map[string][]byte // dcPath|ds|rel
	pageSize int
	tokens   map[string][]string
	tasks    map[string]*fakeTask
	calls    map[string]int

	// latency: added to every request; perReqRate: bytes/s one ranged GET
	// delivers (0: no limit). Measured on the lab: about 9 MB/s each.
	latency    time.Duration
	perReqRate float64

	fail503     int  // next N ranged GETs answer 503
	ignoreRange bool // answer ranged GETs with 200 + whole file
	failReads   bool // every ranged GET answers 500
	cbtAreas    map[int][]transfer.Extent
	// cbtSince: change id -> device key -> areas written since that id.
	// When set, a question with a change id it does not hold is refused.
	cbtSince   map[string]map[int][]transfer.Extent
	cbtChunk   int64
	removed    []string
	created    []string
	rawURIs    []string
	rangedGets int
	actions    []string // SOAPAction headers seen

	// Collector calls (Places, Upload, CreateVM_Task, RemoveCollector).
	extra     map[string]map[string]string // object id -> property path -> <val> XML
	dirs      []string                     // MakeDirectory names
	dirDC     []string                     // MakeDirectory datacenter argument
	createReq []*node                      // CreateVM_Task requests
	putFail   int                          // HTTP status the next PUT answers with (0 = success)
	puts      []string                     // RequestURI of PUTs
	deleted   []string                     // DeleteDatastoreFile_Task names that deleted something
	searches  []string                     // SearchDatastore_Task paths

	// Compatibility check (probe_test.go).
	deny      map[string]bool // privilege ids the account lacks
	noPrivAPI bool            // HasPrivilegeOnEntity is unknown (old server)
	licence   [2]string       // editionKey, name ("" = an evaluation licence)
	licProps  string          // <properties> of it
	assigned  string          // <returnval> of QueryAssignedLicenses ("": this server has no such manager)
	privAsked []string        // entities HasPrivilegeOnEntity was asked about
	restrict  bool            // write calls fail with RestrictedVersion (free licence)

	// Free space of datastores (space_test.go): RefreshDatastore calls
	// seen, whether they are refused, and what a refresh does (the numbers
	// a datastore really has reach its summary only then).
	refreshed   []string
	refreshDeny bool
	onRefresh   func(ds string)
	// Notes, custom attributes and tags (metadata_test.go). fields: custom
	// attribute key -> name; rest: the REST interface (nil: 404, a server
	// without it).
	fields map[string]string
	rest   http.HandlerFunc
	// began, clock: the server's clock, right to the second when it was made, and
	// a minute more for each step (recorddoubt_test.go);
	// reverts: the moments, per VM, of its set-backs to a snapshot.
	began   time.Time
	clock   int
	ahead   time.Duration // of the right time
	reverts map[string][]string
	// hostAhead: the clock of the ESXi host against the right time
	// (hostclock_test.go).
	hostAhead time.Duration

	// starts, startsOn: the start list of host-9 (autostart_test.go).
	starts   []fakeStart
	startsOn bool

	// onCall (power_test.go): what becomes of the nth call of a method: "" as
	// usual, "503" vCenter is not there, "lost" it is carried out and the line
	// breaks before the answer, or the fault it answers with.
	onCall func(method string, nth int) string
	// downAfter: how long a guest takes to shut down.
	downAfter time.Duration
}

func newFake(t *testing.T) *fakeVC {
	f := &fakeVC{t: t, began: time.Now().UTC().Truncate(time.Second), apiType: "VirtualCenter", sessions: map[string]bool{}, vms: map[string]*fakeVM{},
		files: map[string][]byte{}, pageSize: 2, tokens: map[string][]string{}, tasks: map[string]*fakeTask{},
		calls: map[string]int{}, cbtAreas: map[int][]transfer.Extent{}, cbtChunk: 1 << 40, extra: map[string]map[string]string{}}
	f.extra["host-9"] = map[string]string{"configManager.dateTimeSystem": `<val xsi:type="ManagedObjectReference" type="HostDateTimeSystem">dateTimeSystem-9</val>`}
	f.objs = map[string]fakeObj{
		"group-d1":      {"Folder", "Datacenters", "", ""},
		"group-f9":      {"Folder", "Lab", "group-d1", ""},
		"datacenter-2":  {"Datacenter", "DC One", "group-f9", ""},
		"group-s5":      {"Folder", "datastore", "datacenter-2", ""},
		"datastore-11":  {"Datastore", "datastore 1", "group-s5", "VMFS"},
		"datastore-12":  {"Datastore", "vsanDatastore", "group-s5", "vsan"},
		"host-9":        {"HostSystem", "esx01.example", "domain-c8", ""},
		"domain-c8":     {"ClusterComputeResource", "Prod Cluster", "group-h4", ""},
		"group-v3":      {"Folder", "vm", "datacenter-2", ""},
		"group-v30":     {"Folder", "Finance", "group-v3", ""},
		"group-v31":     {"Folder", "Web", "group-v30", ""},
		"network-5":     {"Network", "VM Network", "", ""},
		"dvportgroup-7": {"DistributedVirtualPortgroup", "DPG-Prod", "", ""},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/sdk", f.soap)
	mux.HandleFunc("/sdk/vimServiceVersions.xml", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8" ?><namespaces version="1.0"><namespace><name>urn:vim25</name><version>6.5</version><priorVersions><version>6.0</version></priorVersions></namespace></namespaces>`)
	})
	mux.HandleFunc("/folder/", f.folder)
	for _, p := range []string{"/api/", "/rest/"} {
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			h := f.rest
			f.mu.Unlock()
			if h == nil {
				http.NotFound(w, r)
				return
			}
			h(w, r)
		})
	}
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeVC) addVM(vm *fakeVM) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vms[vm.id] = vm
	f.order = append(f.order, vm.id)
}

func (f *fakeVC) addFile(ds, rel string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dc := "Lab/DC One"
	if f.apiType == "HostAgent" {
		dc = "ha-datacenter"
	}
	f.files[dc+"|"+ds+"|"+rel] = data
}

// addDiskFiles stores a descriptor and its flat extent.
func (f *fakeVC) addDiskFiles(ds, rel string, data []byte) {
	base := strings.TrimSuffix(rel, ".vmdk")
	flat := base[strings.LastIndex(base, "/")+1:] + "-flat.vmdk"
	desc := fmt.Sprintf("# Disk DescriptorFile\nversion=1\nencoding=\"UTF-8\"\nCID=fffffffe\nparentCID=ffffffff\ncreateType=\"vmfs\"\n\n# Extent description\nRW %d VMFS \"%s\"\n\n# The Disk Data Base\nddb.adapterType = \"lsilogic\"\n", len(data)/512, flat)
	f.addFile(ds, rel, []byte(desc))
	f.addFile(ds, base+"-flat.vmdk", data)
}

func (f *fakeVC) expireSessions() {
	f.mu.Lock()
	f.sessions = map[string]bool{}
	f.mu.Unlock()
}

func (f *fakeVC) count(m string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[m]
}

func (f *fakeVC) authed(r *http.Request) bool {
	c, err := r.Cookie("vmware_soap_session")
	if err != nil {
		return false
	}
	return f.sessions[strings.Trim(c.Value, `"`)]
}

const fakeHead = `<?xml version="1.0" encoding="UTF-8"?>
<soapenv:Envelope xmlns:soapenc="http://schemas.xmlsoap.org/soap/encoding/" xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
<soapenv:Body>
`

func writeFault(w http.ResponseWriter, typ, msg, detail string) {
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.WriteHeader(500)
	fmt.Fprintf(w, `%s<soapenv:Fault><faultcode>ServerFaultCode</faultcode><faultstring>%s</faultstring><detail><%sFault xmlns="urn:vim25" xsi:type="%s">%s</%sFault></detail></soapenv:Fault></soapenv:Body></soapenv:Envelope>`,
		fakeHead, esc(msg), typ, typ, detail, typ)
}

func (f *fakeVC) soap(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	lat := f.latency
	f.mu.Unlock()
	time.Sleep(lat)
	root, err := parseXML(r.Body)
	if err != nil {
		http.Error(w, "bad xml", 400)
		return
	}
	req := root.child("Body").Kids[0]
	m := req.Name
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[m]++
	f.actions = append(f.actions, r.Header.Get("SOAPAction"))
	if !strings.HasPrefix(r.Header.Get("SOAPAction"), "urn:vim25/") {
		writeFault(w, "InvalidRequest", "missing SOAPAction", "")
		return
	}
	if m == "RetrievePropertiesEx" && f.softExpiry && !f.authed(r) {
		// What vCenter 6.7 really does with an ended session: the call is
		// answered, every property is "missing" with NotAuthenticated.
		ref := moRef{Type: "VirtualMachine", Value: "vm-0"}
		if ss := req.child("specSet"); ss != nil && ss.child("objectSet") != nil && ss.child("objectSet").child("obj") != nil {
			ref = ss.child("objectSet").child("obj").ref()
		}
		w.Header().Set("Content-Type", "text/xml; charset=utf-8")
		fmt.Fprintf(w, `%s<RetrievePropertiesExResponse xmlns="urn:vim25"><returnval><objects><obj type="%s">%s</obj><missingSet><path>config.hardware</path><fault><fault xsi:type="NotAuthenticated"><object type="%s">%s</object><privilegeId>System.Read</privilegeId></fault><localizedMessage>The session is not authenticated.</localizedMessage></fault></missingSet></objects></returnval></RetrievePropertiesExResponse></soapenv:Body></soapenv:Envelope>`,
			fakeHead, ref.Type, ref.Value, ref.Type, ref.Value)
		return
	}
	if m != "RetrieveServiceContent" && m != "Login" && !f.authed(r) {
		writeFault(w, "NotAuthenticated", "The session is not authenticated.", `<object type="Folder">group-d1</object><privilegeId>System.View</privilegeId>`)
		return
	}
	how := ""
	if f.onCall != nil {
		how = f.onCall(m, f.calls[m])
	}
	switch how {
	case "", "lost":
	case "503":
		http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
		return
	default:
		writeFault(w, how, how, "")
		return
	}
	out, fault := f.dispatch(w, req)
	if how == "lost" {
		panic(http.ErrAbortHandler)
	}
	if fault {
		return
	}
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	fmt.Fprintf(w, `%s<%sResponse xmlns="urn:vim25">%s</%sResponse></soapenv:Body></soapenv:Envelope>`, fakeHead, m, out, m)
}

func (f *fakeVC) newTask(ok bool, inner string) string {
	f.nextID++
	id := fmt.Sprintf("task-%d", f.nextID)
	f.tasks[id] = &fakeTask{result: inner, failed: !ok}
	return `<returnval type="Task">` + id + `</returnval>`
}

func taskFault(typ, msg, detail string) string {
	return fmt.Sprintf(`<error><fault xsi:type="%s">%s</fault><localizedMessage>%s</localizedMessage></error>`, typ, detail, esc(msg))
}

func (f *fakeVC) dispatch(w http.ResponseWriter, req *node) (string, bool) {
	switch req.Name {
	case "RetrieveServiceContent":
		root, pc, vm, sm, fm := "group-d1", "propertyCollector", "ViewManager", "SessionManager", "FileManager"
		name := "VMware vCenter Server"
		if f.apiType == "HostAgent" {
			root, pc, sm, name, fm = "ha-folder-root", "ha-property-collector", "ha-sessionmgr", "VMware ESXi", "ha-nfc-file-manager"
		}
		am, lm := "AuthorizationManager", "LicenseManager"
		if f.apiType == "HostAgent" {
			am, lm = "ha-authmgr", "ha-license-manager"
		}
		perf := ""
		if f.perf != nil {
			perf = `<perfManager type="PerformanceManager">PerfMgr</perfManager>`
		}
		return fmt.Sprintf(`<returnval><rootFolder type="Folder">%s</rootFolder><propertyCollector type="PropertyCollector">%s</propertyCollector><viewManager type="ViewManager">%s</viewManager><about><name>%s</name><fullName>%s 6.5.0 build-1</fullName><vendor>VMware, Inc.</vendor><version>%s</version><build>1</build><apiType>%s</apiType><apiVersion>6.5</apiVersion><instanceUuid>0d5b7a2c-1111-4222-8333-444455556666</instanceUuid></about><sessionManager type="SessionManager">%s</sessionManager><customFieldsManager type="CustomFieldsManager">CustomFieldsManager</customFieldsManager><authorizationManager type="AuthorizationManager">%s</authorizationManager><licenseManager type="LicenseManager">%s</licenseManager><fileManager type="FileManager">%s</fileManager><eventManager type="EventManager">EventManager</eventManager>%s</returnval>`,
			root, pc, vm, name, name, orStr(f.version, "6.5.0"), f.apiType, sm, am, lm, fm, perf), false
	case "CurrentTime":
		if f.deny["clock"] {
			writeFault(w, "NoPermission", "Permission to perform this operation was denied.", "")
			return "", true
		}
		f.clock++
		return `<returnval>` + f.now() + `</returnval>`, false
	case "QueryAssignedLicenses":
		return f.assigned, false
	case "QueryDateTime":
		return f.hostTime(w, req)
	case "ReconfigureAutostart":
		return f.setStart(w, req)
	case "QueryEvents":
		return f.events(w, req)
	case "QueryPerf":
		// One disk with 100 operations a second, one that nobody uses.
		if req.str("querySpec", "intervalId") == "300" {
			return f.lastDay(req.child("querySpec")), false
		}
		n := int(req.child("querySpec").int64("maxSample"))
		wr, rd := f.perf(n)
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteString("<sampleInfo><timestamp>2026-01-01T00:00:00Z</timestamp><interval>20</interval></sampleInfo>")
		}
		for _, m := range req.child("querySpec").children("metricId") {
			if id := m.str("counterId"); id == "170" { // its processors, 22.5% busy: one series
				b.WriteString("<value><id>" + tag("counterId", id) + tag("instance", "") + "</id>" + strings.Repeat(tag("value", "2250"), n) + "</value>")
				continue
			}
			for disk, v := range map[string]map[string]int{"scsi0:0": {"171": rd, "172": wr, "173": 100, "174": 100}, "scsi0:1": {"171": -1, "172": 0, "173": -1, "174": 0}} {
				b.WriteString("<value><id>" + tag("counterId", m.str("counterId")) + tag("instance", disk) + "</id>" + strings.Repeat(tag("value", strconv.Itoa(v[m.str("counterId")])), n) + "</value>")
			}
		}
		return "<returnval>" + b.String() + "</returnval>", false
	case "HasPrivilegeOnEntity":
		if f.noPrivAPI {
			writeFault(w, "MethodNotFound", "Method HasPrivilegeOnEntity not found", "")
			return "", true
		}
		if !f.sessions[req.str("sessionId")] {
			writeFault(w, "InvalidArgument", "bad session id", "<invalidProperty>sessionId</invalidProperty>")
			return "", true
		}
		f.privAsked = append(f.privAsked, req.child("entity").ref().Value)
		var b strings.Builder
		for _, p := range req.children("privId") {
			fmt.Fprintf(&b, "<returnval>%v</returnval>", !f.deny[p.str()])
		}
		return b.String(), false
	case "Login":
		if req.str("userName") != "admin" || req.str("password") != "pw" {
			writeFault(w, "InvalidLogin", "Cannot complete login due to an incorrect user name or password.", "")
			return "", true
		}
		f.nextID++
		f.logins++
		id := fmt.Sprintf("sess%d", f.nextID)
		f.sessions[id] = true
		w.Header().Add("Set-Cookie", `vmware_soap_session="`+id+`"; Path=/; HttpOnly; Secure;`)
		return `<returnval><key>` + id + `</key><userName>admin</userName></returnval>`, false
	case "Logout":
		f.logouts++
		f.sessions = map[string]bool{}
		return "", false
	case "CreateContainerView":
		if req.str("recursive") != "true" || req.child("container").ref().Value == "" {
			f.t.Errorf("CreateContainerView without container or recursive")
		}
		var types []string
		for _, t := range req.children("type") {
			types = append(types, t.str())
		}
		return `<returnval type="ContainerView">session[1]view-` + strings.Join(types, ",") + `</returnval>`, false
	case "DestroyView":
		return "", false
	case "RetrievePropertiesEx":
		return f.retrieve(w, req)
	case "ContinueRetrievePropertiesEx":
		tok := req.str("token")
		ids, ok := f.tokens[tok]
		if !ok {
			writeFault(w, "InvalidArgument", "bad token", "")
			return "", true
		}
		delete(f.tokens, tok)
		return f.vmPage(ids, req), false
	case "CreateSnapshot_Task":
		vm := f.vms[req.str("_this")]
		if f.restrict {
			writeFault(w, "RestrictedVersion", "Current license or ESXi version prohibits execution of the requested operation.", "")
			return "", true
		}
		if vm.noSnapPerm {
			writeFault(w, "NoPermission", "Permission to perform this operation was denied.",
				`<object type="VirtualMachine">`+vm.id+`</object><privilegeId>VirtualMachine.State.CreateSnapshot</privilegeId>`)
			return "", true
		}
		if req.str("name") == "" {
			writeFault(w, "InvalidName", "'' is invalid or exceeds the maximum number of characters permitted.", "")
			return "", true
		}
		if vm.snapFault != "" {
			writeFault(w, vm.snapFault, "The operation is not allowed in the current state.", "")
			return "", true
		}
		if req.bool("quiesce") && vm.toolsMissing {
			return f.newTask(false, taskFault("ToolsUnavailable", "Cannot complete operation because VMware Tools is not running in this virtual machine.", "")), false
		}
		f.nextID++
		vm.changeGen++
		vm.noCtk = false
		sn := fakeSnap{id: fmt.Sprintf("snapshot-%d", f.nextID), name: req.str("name"), desc: req.str("description"), changeID: fmt.Sprintf("%s/%d", vm.ctkID(), vm.changeGen)}
		vm.snaps = append(vm.snaps, sn)
		f.created = append(f.created, sn.name)
		f.stoodStill(vm, 0)
		return f.newTask(true, `<result type="VirtualMachineSnapshot" xsi:type="ManagedObjectReference">`+sn.id+`</result>`), false
	case "RemoveSnapshot_Task":
		id := req.str("_this")
		for _, vm := range f.vms {
			for i, sn := range vm.snaps {
				if sn.id == id {
					if req.str("removeChildren") != "false" || req.str("consolidate") != "true" {
						f.t.Errorf("RemoveSnapshot_Task with removeChildren=%s consolidate=%s", req.str("removeChildren"), req.str("consolidate"))
					}
					vm.snaps = append(vm.snaps[:i], vm.snaps[i+1:]...)
					f.removed = append(f.removed, sn.name)
					f.stoodStill(vm, 1)
					vm.unmerged = vm.unmerged || vm.leavesDelta || vm.failsAtMerge
					if vm.failsAtMerge {
						return f.newTask(false, taskFault("FileLocked", "Unable to access file since it is locked", "")), false
					}
					return f.newTask(true, ""), false
				}
			}
		}
		writeFault(w, "ManagedObjectNotFound", "The object has already been deleted or has not been completely created", `<obj type="VirtualMachineSnapshot">`+id+`</obj>`)
		return "", true
	case "ReconfigVM_Task":
		vm := f.vms[req.str("_this")]
		if a := req.child("spec").child("annotation"); a != nil {
			vm.annotation = a.str()
		}
		if req.str("spec", "changeTrackingEnabled") == "true" {
			vm.cbtAsked++
			if !vm.cbt && vm.cbtOff > 0 {
				vm.changeUUID = "52 bb" // tracking started anew
				vm.ctkBroken = false
			}
			vm.cbt = true
		}
		if req.str("spec", "changeTrackingEnabled") == "false" {
			vm.cbtOff++
			vm.cbt = false
		}
		for _, dc := range req.child("spec").children("deviceChange") {
			d := dc.child("device")
			vm.nicEdits = append(vm.nicEdits, fmt.Sprintf("%s %s %s start=%s conn=%s net=%s%s mac=%s", dc.str("operation"), d.typ(), d.str("key"),
				d.str("connectable", "startConnected"), d.str("connectable", "connected"), d.str("backing", "deviceName"), d.str("backing", "port", "portgroupKey"), d.str("macAddress")))
			vm.nicRaw = append(vm.nicRaw, d.encode("device"))
		}
		return f.newTask(true, ""), false
	case "ConsolidateVMDisks_Task":
		vm := f.vms[req.str("_this")]
		vm.merges++
		if vm.locked > 0 {
			vm.locked--
			return f.newTask(false, taskFault("FileLocked", "Unable to access file since it is locked", "<file>[ds] vm-flat.vmdk</file>")), false
		}
		vm.unmerged = false
		return f.newTask(true, ""), false
	case "QueryChangedDiskAreas":
		vm := f.vms[req.str("_this")]
		key := int(req.int64("deviceKey"))
		start := req.int64("startOffset")
		if req.str("changeId") == "" {
			writeFault(w, "InvalidArgument", "changeId", "")
			return "", true
		}
		var capacity int64
		for _, d := range vm.disks {
			if d.key == key {
				capacity = d.capacity
			}
		}
		if !vm.cbt || capacity == 0 || vm.noCtk || vm.ctkBroken {
			writeFault(w, "FileFault", "Error caused by file /vmfs/volumes/x/vm-ctk.vmdk", `<file>/vmfs/volumes/x/vm-ctk.vmdk</file>`)
			return "", true
		}
		length := f.cbtChunk
		if start+length > capacity {
			length = capacity - start
		}
		var b strings.Builder
		areas := f.cbtAreas[key]
		if cid := req.str("changeId"); cid != "*" && f.cbtSince != nil {
			since, ok := f.cbtSince[cid]
			for _, sn := range vm.snaps {
				ok = ok || sn.changeID == cid // asked from its own state: nothing
			}
			if !ok {
				writeFault(w, "FileFault", "Error caused by file /vmfs/volumes/x/vm-ctk.vmdk", `<file>/vmfs/volumes/x/vm-ctk.vmdk</file>`)
				return "", true
			}
			areas = since[key]
		}
		fmt.Fprintf(&b, "<returnval><startOffset>%d</startOffset><length>%d</length>", start, length)
		for _, e := range areas {
			s, en := e.Offset, e.Offset+e.Length
			if s < start {
				s = start
			}
			if en > start+length {
				en = start + length
			}
			if en > s {
				fmt.Fprintf(&b, "<changedArea><start>%d</start><length>%d</length></changedArea>", s, en-s)
			}
		}
		b.WriteString("</returnval>")
		return b.String(), false
	case "PowerOffVM_Task":
		f.vms[req.str("_this")].power = "poweredOff"
		return f.newTask(true, ""), false
	case "ShutdownGuest":
		vm := f.vms[req.str("_this")]
		if f.downAfter > 0 {
			time.AfterFunc(f.downAfter, func() {
				f.mu.Lock()
				defer f.mu.Unlock()
				vm.power = "poweredOff"
			})
			return "", false
		}
		vm.power = "poweredOff"
		return "", false
	case "MakeDirectory", "CreateVM_Task", "PowerOnVM_Task", "Destroy_Task", "DeleteDatastoreFile_Task", "SearchDatastore_Task":
		return f.collectorCall(w, req)
	case "RefreshDatastore":
		ds := req.str("_this")
		if f.refreshDeny {
			writeFault(w, "NoPermission", "Permission to perform this operation was denied.", `<object type="Datastore">`+ds+`</object><privilegeId>System.Read</privilegeId>`)
			return "", true
		}
		f.refreshed = append(f.refreshed, ds)
		if f.onRefresh != nil {
			f.onRefresh(ds)
		}
		return "", false
	}
	writeFault(w, "NotImplemented", "fake does not implement "+req.Name, "")
	return "", true
}

func (f *fakeVC) retrieve(w http.ResponseWriter, req *node) (string, bool) {
	spec := req.child("specSet")
	if req.int64("options", "maxObjects") <= 0 {
		f.t.Errorf("RetrievePropertiesEx without maxObjects")
	}
	oset := spec.child("objectSet")
	obj := oset.child("obj").ref()
	if obj.Type == "ContainerView" {
		if oset.str("selectSet", "path") != "view" || oset.child("selectSet").XsiType != "TraversalSpec" {
			f.t.Errorf("container view traversal spec missing")
		}
		if typ := strings.TrimPrefix(obj.Value, "session[1]view-"); typ != "VirtualMachine" {
			return f.viewOf(typ, spec), false
		}
		return f.vmPage(append([]string(nil), f.order...), req), false
	}
	if obj.Type == "Datastore" && oset.str("selectSet", "path") == "vm" {
		var ids []string // of all datastores asked for; a VM on two comes twice
		for _, o := range spec.children("objectSet") {
			for _, id := range f.order {
				stores := f.vms[id].stores
				if len(stores) == 0 {
					stores = []string{"datastore-11"}
				}
				for _, s := range stores {
					if s == o.child("obj").ref().Value {
						ids = append(ids, id)
					}
				}
			}
		}
		return f.vmPage(ids, req), false
	}
	var b strings.Builder
	b.WriteString("<returnval>")
	for _, o := range spec.children("objectSet") {
		ref := o.child("obj").ref()
		var paths []string
		for _, ps := range spec.children("propSet") {
			if ps.str("type") == ref.Type {
				for _, p := range ps.children("pathSet") {
					paths = append(paths, p.str())
				}
			}
		}
		x, fault := f.object(w, ref, paths)
		if fault {
			return "", true
		}
		b.WriteString(x)
	}
	b.WriteString("</returnval>")
	return b.String(), false
}

func (f *fakeVC) vmPage(ids []string, req *node) string {
	paths := []string{"name", "runtime.powerState", "config.guestFullName", "config.guestId", "config.hardware.numCPU", "config.hardware.memoryMB",
		"config.hardware.device", "config.template", "config.changeTrackingEnabled", "snapshot", "runtime.host", "parent", "datastore",
		"config.uuid", "config.instanceUuid", "config.annotation", "customValue", "config.managedBy"}
	var b strings.Builder
	b.WriteString("<returnval>")
	n := len(ids)
	if n > f.pageSize {
		n = f.pageSize
	}
	for _, id := range ids[:n] {
		x, _ := f.object(nil, moRef{"VirtualMachine", id}, paths)
		b.WriteString(x)
	}
	if rest := ids[n:]; len(rest) > 0 {
		f.nextID++
		tok := fmt.Sprintf("tok%d", f.nextID)
		f.tokens[tok] = rest
		b.WriteString("<token>" + tok + "</token>")
	}
	b.WriteString("</returnval>")
	return b.String()
}

func val(typ, inner string) string { return `<val xsi:type="` + typ + `">` + inner + `</val>` }

func (vm *fakeVM) deviceXML(elem string, snap *fakeSnap) string {
	var b strings.Builder
	b.WriteString(strings.ReplaceAll(vm.ctrls, "%s", elem))
	b.WriteString(strings.ReplaceAll(vm.nics, "%s", elem))
	for _, d := range vm.disks {
		bt := d.backing
		if bt == "" {
			bt = "VirtualDiskFlatVer2BackingInfo"
		}
		ds := d.ds
		if ds == "" {
			ds = "datastore-11"
		}
		mode := d.mode
		if mode == "" {
			mode = "persistent"
		}
		chg := ""
		if vm.cbt && (snap != nil || !vm.noOwnChangeID) {
			cid := fmt.Sprintf("%s/%d", vm.ctkID(), vm.changeGen+100)
			if snap != nil {
				cid = snap.changeID
			}
			chg = "<changeId>" + cid + "</changeId>"
		}
		if vm.unmerged || vm.chain {
			d.extra += "<parent><fileName>" + esc(d.file) + "</fileName></parent>"
			d.file = strings.TrimSuffix(d.file, ".vmdk") + "-000001.vmdk"
		}
		capx := fmt.Sprintf("<capacityInKB>%d</capacityInKB><capacityInBytes>%d</capacityInBytes>", d.capacity/1024, d.capacity)
		if d.kbOnly {
			capx = fmt.Sprintf("<capacityInKB>%d</capacityInKB>", d.capacity/1024)
		}
		for _, id := range d.filters {
			capx += "<iofilter>" + id + "</iofilter>"
		}
		capx += vm.diskMore
		fmt.Fprintf(&b, `<%s xsi:type="VirtualDisk"><key>%d</key><deviceInfo><label>%s</label><summary>x</summary></deviceInfo><backing xsi:type="%s"><fileName>%s</fileName><datastore type="Datastore">%s</datastore><diskMode>%s</diskMode><thinProvisioned>true</thinProvisioned>%s%s</backing><controllerKey>%d</controllerKey><unitNumber>%d</unitNumber>%s</%s>`,
			elem, d.key, esc(d.label), bt, esc(d.file), ds, mode, d.extra, chg, d.ctrl, d.unit, capx, elem)
	}
	return b.String()
}

func (vm *fakeVM) ctkID() string {
	if vm.changeUUID == "" {
		return "52 aa"
	}
	return vm.changeUUID
}

func (vm *fakeVM) snapTree() string {
	// A linear chain, as vSphere nests children.
	var open, close strings.Builder
	for i, sn := range vm.snaps {
		el := "rootSnapshotList"
		if i > 0 {
			el = "childSnapshotList"
		}
		fmt.Fprintf(&open, `<%s><snapshot type="VirtualMachineSnapshot">%s</snapshot><vm type="VirtualMachine">%s</vm><name>%s</name><description>%s</description><id>%d</id><createTime>%s</createTime><state>poweredOn</state><quiesced>false</quiesced>`,
			el, sn.id, vm.id, esc(sn.name), esc(sn.desc), i+1, orStr(sn.created, "2026-01-01T00:00:00Z"))
		close.WriteString("</" + el + ">")
	}
	cur := ""
	if n := len(vm.snaps); n > 0 {
		cur = `<currentSnapshot type="VirtualMachineSnapshot">` + vm.snaps[n-1].id + `</currentSnapshot>`
	}
	// closing tags in reverse order are all the same names nested; emit them reversed
	cl := close.String()
	parts := strings.SplitAfter(cl, ">")
	var rev strings.Builder
	for i := len(parts) - 1; i >= 0; i-- {
		rev.WriteString(parts[i])
	}
	return cur + open.String() + rev.String()
}

func (f *fakeVC) vmProp(vm *fakeVM, p string) (string, bool) {
	switch p {
	case "name":
		return val("xsd:string", esc(vm.name)), true
	case "runtime.powerState":
		return val("VirtualMachinePowerState", vm.power), true
	case "runtime.host":
		if v, ok := vm.more[p]; ok {
			return v, true
		}
		return `<val xsi:type="ManagedObjectReference" type="HostSystem">host-9</val>`, true
	case "parent":
		return `<val xsi:type="ManagedObjectReference" type="Folder">group-v31</val>`, true
	case "datastore":
		if len(vm.stores) > 0 {
			var b strings.Builder
			for _, s := range vm.stores {
				b.WriteString(`<ManagedObjectReference type="Datastore" xsi:type="ManagedObjectReference">` + s + `</ManagedObjectReference>`)
			}
			return val("ArrayOfManagedObjectReference", b.String()), true
		}
		return `<val xsi:type="ArrayOfManagedObjectReference"><ManagedObjectReference type="Datastore" xsi:type="ManagedObjectReference">datastore-11</ManagedObjectReference></val>`, true
	case "config.files.snapshotDirectory":
		if vm.snapDir == "" {
			return "", false
		}
		return val("xsd:string", esc(vm.snapDir)), true
	case "runtime.consolidationNeeded":
		return val("xsd:boolean", strconv.FormatBool(vm.unmerged)), true
	case "config.guestFullName":
		return val("xsd:string", esc(vm.guest)), true
	case "config.guestId":
		if vm.guestID == "" {
			return "", false
		}
		return val("xsd:string", esc(vm.guestID)), true
	case "config.cpuAllocation", "config.memoryAllocation":
		a := vm.alloc[p]
		if a == "" {
			a = "<reservation>0</reservation><expandableReservation>false</expandableReservation><limit>-1</limit><shares><shares>2000</shares><level>normal</level></shares>"
		}
		return val("ResourceAllocationInfo", a), true
	case "config.hardware.numCPU":
		return val("xsd:int", strconv.Itoa(vm.cpus)), true
	case "config.hardware.memoryMB":
		return val("xsd:int", strconv.FormatInt(vm.mem, 10)), true
	case "config.hardware.device":
		return val("ArrayOfVirtualDevice", vm.deviceXML("VirtualDevice", nil)), true
	case "config.hardware":
		return val("VirtualHardware", fmt.Sprintf("<numCPU>%d</numCPU><numCoresPerSocket>1</numCoresPerSocket><memoryMB>%d</memoryMB>%s", vm.cpus, vm.mem, vm.deviceXML("device", nil))), true
	case "config.firmware":
		return val("xsd:string", vm.firmware), true
	case "config.template":
		return val("xsd:boolean", strconv.FormatBool(vm.template)), true
	case "config.changeTrackingEnabled":
		return val("xsd:boolean", strconv.FormatBool(vm.cbt)), true
	case "config.version":
		if vm.hwv == "" {
			return val("xsd:string", "vmx-13"), true
		}
		return val("xsd:string", vm.hwv), true
	case "config.bootOptions":
		bo := "<bootDelay>0</bootDelay>"
		if vm.bootKey != 0 {
			bo += `<bootOrder xsi:type="VirtualMachineBootOptionsBootableCdromDevice"></bootOrder><bootOrder xsi:type="VirtualMachineBootOptionsBootableDiskDevice"><deviceKey>` + strconv.Itoa(vm.bootKey) + `</deviceKey></bootOrder>`
		}
		return val("VirtualMachineBootOptions", bo), true
	case "config.managedBy":
		if vm.managedBy == "" {
			return "", false
		}
		return val("ManagedByInfo", "<extensionKey>"+esc(vm.managedBy)+"</extensionKey><type>desktop</type>"), true
	case "config.annotation":
		if vm.annotation == "" {
			return "", false // an unset property is absent
		}
		return val("xsd:string", esc(vm.annotation)), true
	case "config.uuid":
		if vm.uuid == "" {
			return "", false
		}
		return val("xsd:string", vm.uuid), true
	case "config.instanceUuid":
		if vm.instUUID == "" {
			return "", false
		}
		return val("xsd:string", vm.instUUID), true
	case "customValue":
		if len(vm.custom) == 0 {
			return "", false
		}
		var keys []string
		for k := range vm.custom {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&b, `<CustomFieldValue xsi:type="CustomFieldStringValue"><key>%s</key><value>%s</value></CustomFieldValue>`, k, esc(vm.custom[k]))
		}
		return val("ArrayOfCustomFieldValue", b.String()), true
	case "snapshot":
		if len(vm.snaps) == 0 {
			return "", false
		}
		return val("VirtualMachineSnapshotInfo", vm.snapTree()), true
	case "guest.net":
		return val("ArrayOfGuestNicInfo", vm.guestNet), vm.guestNet != ""
	case "guest.toolsRunningStatus":
		st := vm.tools
		if st == "" {
			st = "guestToolsRunning"
			if vm.toolsMissing {
				st = "guestToolsNotRunning"
			}
		}
		return val("xsd:string", st), true
	case "recentTask":
		// The last task of anybody is among them, as vSphere keeps them.
		var b strings.Builder
		for id := range f.tasks {
			if f.tasks[id].name == "" {
				b.WriteString(`<ManagedObjectReference type="Task" xsi:type="ManagedObjectReference">` + id + `</ManagedObjectReference>`)
				break
			}
		}
		for _, name := range vm.doing {
			f.nextID++
			id := fmt.Sprintf("task-%d", f.nextID)
			f.tasks[id] = &fakeTask{name: name}
			b.WriteString(`<ManagedObjectReference type="Task" xsi:type="ManagedObjectReference">` + id + `</ManagedObjectReference>`)
		}
		return val("ArrayOfManagedObjectReference", b.String()), true
	case "disabledMethod":
		var b strings.Builder
		for _, m := range vm.disabled {
			b.WriteString("<string>" + m + "</string>")
		}
		return val("ArrayOfString", b.String()), true
	case "network":
		if vm.networks == "" {
			return "", false
		}
		return val("ArrayOfManagedObjectReference", vm.networks), true
	}
	v, ok := vm.more[p]
	return v, ok
}

func (f *fakeVC) object(w http.ResponseWriter, ref moRef, paths []string) (string, bool) {
	var b strings.Builder
	fmt.Fprintf(&b, `<objects><obj type="%s">%s</obj>`, ref.Type, ref.Value)
	add := func(p, v string) { fmt.Fprintf(&b, "<propSet><name>%s</name>%s</propSet>", p, v) }
	switch ref.Type {
	case "VirtualMachine":
		vm := f.vms[ref.Value]
		if vm == nil {
			if w != nil {
				writeFault(w, "ManagedObjectNotFound", "The object has already been deleted or has not been completely created", "")
			}
			return "", true
		}
		if vm.noRead {
			fmt.Fprintf(&b, `<missingSet><path>name</path><fault><fault xsi:type="NoPermission"><object type="VirtualMachine">%s</object><privilegeId>System.Read</privilegeId></fault><localizedMessage>Permission to perform this operation was denied.</localizedMessage></fault></missingSet>`, vm.id)
			break
		}
		for _, p := range paths {
			if v, ok := f.vmProp(vm, p); ok {
				add(p, v)
			}
		}
	case "VirtualMachineSnapshot":
		for _, vm := range f.vms {
			for i := range vm.snaps {
				if vm.snaps[i].id == ref.Value {
					if vm.snapBlind > 0 {
						vm.snapBlind--
						break
					}
					for _, p := range paths {
						switch {
						case p == "config.hardware.device":
							add(p, val("ArrayOfVirtualDevice", vm.deviceXML("VirtualDevice", &vm.snaps[i])))
						case p == "config.changeTrackingEnabled" && vm.snaps[i].tracked != "":
							add(p, val("xsd:boolean", vm.snaps[i].tracked))
						}
					}
				}
			}
		}
	case "CustomFieldsManager":
		var keys []string
		for k := range f.fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var fb strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&fb, `<CustomFieldDef><key>%s</key><name>%s</name><type>xsd:string</type><managedObjectType>VirtualMachine</managedObjectType></CustomFieldDef>`, k, esc(f.fields[k]))
		}
		add("field", val("ArrayOfCustomFieldDef", fb.String()))
	case "LicenseManager":
		ed, name := f.licence[0], f.licence[1]
		if ed == "" {
			ed, name = "eval", "Evaluation Mode"
		}
		add("licenses", val("ArrayOfLicenseManagerLicenseInfo", `<LicenseManagerLicenseInfo xsi:type="LicenseManagerLicenseInfo"><licenseKey>00000-00000-00000-00000-00000</licenseKey><editionKey>`+ed+`</editionKey><name>`+esc(name)+`</name><total>0</total>`+f.licProps+`</LicenseManagerLicenseInfo>`))
		if f.assigned != "" {
			add("licenseAssignmentManager", `<val xsi:type="ManagedObjectReference" type="LicenseAssignmentManager">LicenseAssignmentManager</val>`)
		}
	case "Task":
		t := f.tasks[ref.Value]
		if t.name != "" {
			add("info", val("TaskInfo", `<key>`+ref.Value+`</key><task type="Task">`+ref.Value+`</task><name>`+t.name+`</name><state>running</state><reason xsi:type="TaskReasonUser"><userName>EXAMPLE\backup</userName></reason>`))
			break
		}
		t.polls++
		state := "running"
		inner := "<progress>50</progress>"
		if t.polls > 1 {
			if t.failed {
				state, inner = "error", t.result
			} else {
				state, inner = "success", t.result
			}
		}
		add("info", val("TaskInfo", fmt.Sprintf(`<key>%s</key><task type="Task">%s</task><state>%s</state>%s`, ref.Value, ref.Value, state, inner)))
	case "DistributedVirtualPortgroup":
		add("name", val("xsd:string", "DPG-"+ref.Value))
		add("key", val("xsd:string", ref.Value))
		for _, p := range paths {
			if v, ok := f.extra[ref.Value][p]; ok && p != "name" && p != "key" {
				add(p, v)
			}
		}
	default:
		o, ok := f.objs[ref.Value]
		if !ok {
			if w != nil {
				writeFault(w, "ManagedObjectNotFound", "no such object "+ref.Value, "")
			}
			return "", true
		}
		for _, p := range paths {
			switch p {
			case "name", "summary.name":
				add(p, val("xsd:string", esc(o.name)))
			case "summary.type":
				add(p, val("xsd:string", o.dsType))
			case "parent":
				if o.parent != "" {
					add(p, fmt.Sprintf(`<val xsi:type="ManagedObjectReference" type="%s">%s</val>`, f.objs[o.parent].typ, o.parent))
				}
			default:
				if v, ok := f.extra[ref.Value][p]; ok {
					add(p, v)
				}
			}
		}
	}
	b.WriteString("</objects>")
	return b.String(), false
}

func (f *fakeVC) folder(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		f.put(w, r)
		return
	}
	f.mu.Lock()
	f.rawURIs = append(f.rawURIs, r.RequestURI)
	if f.folderSays != 0 {
		f.mu.Unlock()
		w.WriteHeader(f.folderSays)
		return
	}
	ok := f.authed(r)
	rel := strings.TrimPrefix(r.URL.Path, "/folder/")
	key := r.URL.Query().Get("dcPath") + "|" + r.URL.Query().Get("dsName") + "|" + rel
	data, found := f.files[key]
	rng := r.Header.Get("Range")
	if rng != "" {
		f.rangedGets++
	}
	fail503 := false
	if rng != "" && f.fail503 > 0 {
		f.fail503--
		fail503 = true
	}
	ignore, failReads := f.ignoreRange, f.failReads
	logSays := 0
	if strings.HasSuffix(rel, ".log") {
		logSays = f.logSays
	}
	lat, rate := f.latency, f.perReqRate
	f.mu.Unlock()
	time.Sleep(lat)
	if !ok {
		http.Error(w, "not authenticated", 401)
		return
	}
	if !found {
		http.Error(w, "no such file "+key, 404)
		return
	}
	if fail503 {
		http.Error(w, "busy", 503)
		return
	}
	if logSays > 200 {
		http.Error(w, "the file is in use", logSays)
		return
	}
	if rng == "" || ignore || logSays == 200 {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(200)
		w.Write(data)
		return
	}
	if failReads {
		http.Error(w, "internal error", 500)
		return
	}
	var a, b int64
	if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &a, &b); err != nil || a > b || a >= int64(len(data)) {
		http.Error(w, "bad range", 416)
		return
	}
	if b >= int64(len(data)) {
		b = int64(len(data)) - 1
	}
	if rate > 0 {
		time.Sleep(time.Duration(float64(b-a+1) / rate * float64(time.Second)))
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, len(data)))
	w.Header().Set("Content-Length", strconv.FormatInt(b-a+1, 10))
	w.WriteHeader(206)
	w.Write(data[a : b+1])
}

// ---------------------------------------------------------------------------
// Fixtures

func ctrlXML(typ string, key, bus int, label string) string {
	return fmt.Sprintf(`<%%s xsi:type="%s"><key>%d</key><deviceInfo><label>%s</label><summary>x</summary></deviceInfo><busNumber>%d</busNumber><sharedBus>noSharing</sharedBus></%%s>`, typ, key, label, bus)
}

func randDisk(size int64, seed int64) []byte {
	buf := make([]byte, size)
	rng := rand.New(rand.NewSource(seed))
	for off := int64(64 << 10); off < size; off += 64 << 10 {
		end := off + 64<<10
		if end > size {
			end = size
		}
		switch rng.Intn(3) {
		case 0: // hole
		case 1:
			rng.Read(buf[off:end])
		default:
			for i := off; i < end; i++ {
				buf[i] = byte(i / 512)
			}
		}
	}
	copy(buf[1000:], "first-block-data")
	copy(buf[size-16:], "tail-of-the-disk")
	return buf
}

// gptESP writes a protective GPT with an EFI system partition.
func gptESP(buf []byte) {
	buf[510], buf[511] = 0x55, 0xaa
	hdr := buf[512:]
	copy(hdr, "EFI PART")
	binary.LittleEndian.PutUint64(hdr[72:], 2) // entries at LBA 2
	binary.LittleEndian.PutUint32(hdr[80:], 4)
	binary.LittleEndian.PutUint32(hdr[84:], 128)
	// C12A7328-F81F-11D2-BA4B-00A0C93EC93B as stored on disk.
	copy(buf[1024:], []byte{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b})
}

// extentsOf lists the 64 KiB chunks that hold data: what CBT "*" reports.
func extentsOf(data []byte) []transfer.Extent {
	var out []transfer.Extent
	for off := 0; off < len(data); off += 64 << 10 {
		end := off + 64<<10
		if end > len(data) {
			end = len(data)
		}
		if !transfer.IsZero(data[off:end]) {
			out = append(out, transfer.Extent{Offset: int64(off), Length: int64(end - off)})
		}
	}
	return out
}

const (
	size1 = 3<<20 + 7*512 // unaligned tail
	size2 = 2 << 20
	size3 = 1 << 20
)

// webVM: three disks listed out of order; the bootable (GPT+ESP) disk is
// SCSI 0:1, not the first one.
func (f *fakeVC) webVM(id, power string) (*fakeVM, [][]byte) {
	d1, d2, d3 := randDisk(size1, 1), randDisk(size2, 2), randDisk(size3, 3)
	gptESP(d2)
	vm := &fakeVM{id: id, name: "web01", power: power, guest: "Microsoft Windows Server 2019 (64-bit)", firmware: "efi",
		cpus: 4, mem: 8192, tools: "guestToolsRunning",
		ctrls: ctrlXML("VirtualAHCIController", 15000, 0, "SATA controller 0") + ctrlXML("ParaVirtualSCSIController", 1000, 0, "SCSI controller 0"),
		disks: []fakeDisk{
			{key: 16000, ctrl: 15000, unit: 0, label: "Hard disk 3", file: "[datastore 1] web01/web01_2.vmdk", capacity: size3, kbOnly: true},
			{key: 2001, ctrl: 1000, unit: 1, label: "Hard disk 2", file: "[datastore 1] web01/web01_1.vmdk", capacity: size2},
			{key: 2000, ctrl: 1000, unit: 0, label: "Hard disk 1", file: "[datastore 1] web01/web01.vmdk", capacity: size1},
		},
		nics: `<%s xsi:type="VirtualVmxnet3"><key>4001</key><deviceInfo><label>Network adapter 2</label></deviceInfo><backing xsi:type="VirtualEthernetCardDistributedVirtualPortBackingInfo"><port><switchUuid>50 1</switchUuid><portgroupKey>dvportgroup-7</portgroupKey></port></backing><slotInfo xsi:type="VirtualDevicePciBusSlotInfo"><pciSlotNumber>1184</pciSlotNumber></slotInfo><addressType>assigned</addressType><macAddress>00:50:56:AA:00:02</macAddress></%s>` +
			`<%s xsi:type="VirtualE1000e"><key>4000</key><deviceInfo><label>Network adapter 1</label></deviceInfo><backing xsi:type="VirtualEthernetCardNetworkBackingInfo"><deviceName>VM Network</deviceName><network type="Network">network-5</network></backing><addressType>assigned</addressType><macAddress>00:50:56:aa:00:01</macAddress></%s>`,
		networks: `<ManagedObjectReference type="Network" xsi:type="ManagedObjectReference">network-5</ManagedObjectReference><ManagedObjectReference type="DistributedVirtualPortgroup" xsi:type="ManagedObjectReference">dvportgroup-7</ManagedObjectReference>`,
	}
	f.addVM(vm)
	f.addDiskFiles("datastore 1", "web01/web01.vmdk", d1)
	f.addDiskFiles("datastore 1", "web01/web01_1.vmdk", d2)
	f.addDiskFiles("datastore 1", "web01/web01_2.vmdk", d3)
	return vm, [][]byte{d1, d2, d3}
}

// oddVM: a powered-off VM whose folder name has spaces and non-ASCII.
func (f *fakeVC) oddVM(id string) (*fakeVM, []byte) {
	d := randDisk(size1, 9)
	d[510], d[511], d[446] = 0x55, 0xaa, 0x80
	d[446+4] = 0x07
	vm := &fakeVM{id: id, name: "My VM ü", power: "poweredOff", guest: "Ubuntu Linux (64-bit)", firmware: "bios", cpus: 1, mem: 1024,
		ctrls: ctrlXML("VirtualLsiLogicController", 1000, 0, "SCSI controller 0"),
		disks: []fakeDisk{{key: 2000, ctrl: 1000, unit: 0, label: "Hard disk 1", file: "[datastore 1] My VM ü/My VM ü+1.vmdk", capacity: size1}}}
	f.addVM(vm)
	f.addDiskFiles("datastore 1", "My VM ü/My VM ü+1.vmdk", d)
	return vm, d
}

func connect(t *testing.T, f *fakeVC) *Client {
	t.Helper()
	c, err := Connect(Config{URL: f.srv.URL + "/sdk", User: "admin", Password: "pw", Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	c.backoff, c.pollMin, c.pollMax = time.Millisecond, time.Millisecond, 5*time.Millisecond
	c.now = f.right
	t.Cleanup(func() { c.Close() })
	return c
}

func readAll(t *testing.T, d transfer.SourceDisk) []byte {
	t.Helper()
	out := make([]byte, d.Info().Size)
	for off := int64(0); off < int64(len(out)); off += 1 << 20 {
		end := off + 1<<20
		if end > int64(len(out)) {
			end = int64(len(out))
		}
		if _, err := d.ReadAt(out[off:end], off); err != nil && err != io.EOF {
			t.Fatalf("read %s at %d: %v", d.Info().Name, off, err)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Tests

func TestLogin(t *testing.T) {
	f := newFake(t)
	_, err := Connect(Config{URL: f.srv.URL, User: "admin", Password: "wrong"})
	if err == nil || !IsFault(err, "InvalidLogin") || !strings.Contains(err.Error(), "incorrect user name or password") {
		t.Fatalf("bad password: %v", err)
	}
	sum := sha256.Sum256(f.srv.Certificate().Raw)
	bad := strings.Repeat("ab", 32)
	_, err = Connect(Config{URL: f.srv.URL, User: "admin", Password: "pw", Thumbprint: bad})
	var tp *ErrThumbprint
	if !errors.As(err, &tp) {
		t.Fatalf("wrong thumbprint accepted: %v", err)
	}
	hx := strings.ToUpper(hex.EncodeToString(sum[:]))
	var pairs []string
	for i := 0; i < len(hx); i += 2 {
		pairs = append(pairs, hx[i:i+2])
	}
	colon := strings.Join(pairs, ":")
	c, err := Connect(Config{URL: strings.TrimPrefix(f.srv.URL, "https://"), User: "admin", Password: "pw", Thumbprint: colon})
	if err != nil {
		t.Fatal(err)
	}
	if !c.About().IsVCenter() || c.version != "6.5" {
		t.Fatalf("about %+v version %s", c.About(), c.version)
	}
	if f.actions[len(f.actions)-1] != "urn:vim25/6.5" {
		t.Fatalf("SOAPAction %q", f.actions[len(f.actions)-1])
	}
	if err := c.Close(); err != nil || f.logouts != 1 {
		t.Fatalf("logout: %v (%d)", err, f.logouts)
	}
	c.Close()
	if f.logouts != 1 {
		t.Fatal("second Close logged out again")
	}
}

// A reader knows its VM's id. It read the whole inventory all the same: 49
// calls at 5,000 VMs, for every reader when a collector started again.
func TestAVMIsFoundWithoutListingTheInventory(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	f.addVM(&fakeVM{id: "vm-2", name: "tpl2", power: "poweredOff", template: true})
	c := connect(t, f)
	v, err := c.FindVM("vm-1", "WEB01")
	if err != nil || v.Ref != "vm-1" || v.Name != "web01" || v.PowerState != "poweredOn" || v.Template || f.count("CreateContainerView") != 0 {
		t.Fatalf("%+v, %v, %d listings", v, err, f.count("CreateContainerView"))
	}
	// Renamed, or known by its name only: looked for in the list as before.
	for _, x := range [][2]string{{"vm-1", "old name"}, {"vm-1", ""}, {"web01", ""}, {"web01", "web01"}} {
		if v, err := c.FindVM(x[0], x[1]); err != nil || v.Ref != "vm-1" || v.Name != "web01" {
			t.Fatalf("%v: %+v, %v", x, v, err)
		}
	}
	if _, err := c.FindVM("vm-2", "tpl2"); err == nil || !strings.Contains(err.Error(), "is a template") {
		t.Fatal(err)
	}
	// One that was deleted: said so by its id, and not looked for in the list,
	// each time its reader is started again.
	var gone platform.NoVM
	n := f.count("CreateContainerView")
	if _, err := c.FindVM("vm-9", "web09"); !errors.As(err, &gone) || f.count("CreateContainerView") != n {
		t.Fatalf("%v, %d listings", err, f.count("CreateContainerView")-n)
	}
	if _, err := c.FindVM("web09", "web09"); !errors.As(err, &gone) || !strings.Contains(err.Error(), "0 matches") {
		t.Fatal(err)
	}
}

func TestListVMsPaging(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	f.oddVM("vm-2")
	for i := 3; i <= 6; i++ {
		f.addVM(&fakeVM{id: fmt.Sprintf("vm-%d", i), name: fmt.Sprintf("tpl%d", i), power: "poweredOff", template: i == 4,
			snaps: []fakeSnap{{id: "snapshot-x", name: "s"}}})
	}
	c := connect(t, f)
	vms, err := c.ListVMs()
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 6 || f.count("ContinueRetrievePropertiesEx") != 2 || f.count("DestroyView") != 2 {
		t.Fatalf("got %d VMs, %d continue calls", len(vms), f.count("ContinueRetrievePropertiesEx"))
	}
	var web VMSummary
	for _, v := range vms {
		if v.Ref == "vm-1" {
			web = v
		}
		if v.Ref == "vm-4" && (!v.Template || !v.HasSnapshots) {
			t.Fatalf("vm-4: %+v", v)
		}
	}
	if web.Name != "web01" || web.PowerState != "poweredOn" || web.CPUs != 4 || web.MemoryMB != 8192 || web.Disks != 3 ||
		web.DiskBytes != size1+size2+size3 || web.HasSnapshots || web.GuestFullName == "" {
		t.Fatalf("web01 summary: %+v", web)
	}
	// Where it lives.
	if web.Datacenter != "DC One" || web.Cluster != "Prod Cluster" || web.Host != "esx01.example" || web.Folder != "Finance/Web" ||
		strings.Join(web.Datastores, ",") != "datastore 1" || strings.Join(web.Networks, ",") != "VM Network,DPG-dvportgroup-7" {
		t.Fatalf("web01 origin: dc %q cluster %q host %q folder %q ds %v nets %v", web.Datacenter, web.Cluster, web.Host, web.Folder, web.Datastores, web.Networks)
	}
}

// Every copy of a running VM takes a snapshot. A disk that runs through the
// filter of a replication product can take the VM down at that; vSphere names
// the filter with the disk, and nobody was told.
func TestAFilterInTheWritePathIsSaid(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	said := func() string {
		m, err := c.Inventory("vm-1")
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range m.Notes {
			if strings.Contains(n, "I/O filter") {
				return n
			}
		}
		return ""
	}
	set := func(power string, ids ...[]string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		vm.power = power
		for i := range vm.disks {
			vm.disks[i].filters = nil
			if i < len(ids) {
				vm.disks[i].filters = ids[i]
			}
		}
	}
	set("poweredOn", []string{"VMW_spm_1.0.0"}) // ESXi's own, for the limits of a storage policy
	if s := said(); s != "" {
		t.Fatal(s)
	}
	set("poweredOn", []string{"VMW_spm_1.0.0", "EXA_replica_4.0"}, []string{"EXA_replica_4.0"})
	if s := said(); !strings.Contains(s, "(EXA_replica_4.0)") || !strings.Contains(s, "copy it while it is off") {
		t.Fatalf("%q", s)
	}
	if vms, err := c.ListVMs(); err != nil || len(vms) != 1 || strings.Join(vms[0].Filters, ",") != "EXA_replica_4.0" {
		t.Fatalf("%+v %v", vms, err)
	}
	// Copied while it is off: no snapshot.
	set("poweredOff", []string{"EXA_replica_4.0"})
	if s := said(); s != "" {
		t.Fatal(s)
	}
}

func TestInventoryMapping(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	m, err := c.Inventory("vm-1")
	if err != nil {
		t.Fatal(err)
	}
	if m.Host != "esx01.example" {
		t.Fatalf("the ESXi host the VM runs on: %q", m.Host)
	}
	if m.Platform != "vmware" || m.Hostname != "web01" || m.Firmware != "uefi" || m.CPUs != 4 || m.MemoryMB != 8192 || !strings.Contains(m.OS, "2019") {
		t.Fatalf("machine: %+v", m)
	}
	want := []struct {
		name, path, bus string
		size            int64
	}{
		{"Hard disk 1", "[datastore 1] web01/web01.vmdk", "scsi", size1},
		{"Hard disk 2", "[datastore 1] web01/web01_1.vmdk", "scsi", size2},
		{"Hard disk 3", "[datastore 1] web01/web01_2.vmdk", "sata", size3},
	}
	if len(m.Disks) != 3 {
		t.Fatalf("disks: %+v", m.Disks)
	}
	for i, w := range want {
		d := m.Disks[i]
		if d.Index != i || d.Name != w.name || d.Path != w.path || d.Bus != w.bus || d.Size != w.size || d.Boot != (i == 0) {
			t.Fatalf("disk %d: %+v, want %+v", i, d, w)
		}
	}
	if len(m.NICs) != 2 || m.NICs[0].Name != "Network adapter 1" || m.NICs[0].MAC != "00:50:56:aa:00:01" || m.NICs[0].Network != "VM Network" ||
		m.NICs[1].MAC != "00:50:56:aa:00:02" || m.NICs[1].Network != "DPG-dvportgroup-7" {
		t.Fatalf("nics: %+v", m.NICs)
	}
	// What Linux calls them by their slot; a host that does not say it: nothing.
	if m.NICs[0].Slot != "" || m.NICs[1].Slot != "ens161" || slotName(192) != "ens192" || slotName(33) != "ens33" || slotName(-1) != "" || slotName(1<<13) != "" {
		t.Fatalf("names by the slot: %+v", m.NICs)
	}
	// Where Windows finds them, and what VMware Tools saw on them.
	if m.NICs[0].Seat != "" || m.NICs[1].Seat != "slot:161 15ad:07b0" || m.NICs[1].Seen != nil {
		t.Fatalf("seats: %+v", m.NICs)
	}
	f.vms["vm-1"].guestNet = `<GuestNicInfo><network>VM Network</network><ipAddress>192.0.2.12</ipAddress><ipAddress>fe80::250:56ff:feaa:2</ipAddress><ipAddress>2001:db8::12</ipAddress><connected>true</connected><deviceConfigId>4001</deviceConfigId></GuestNicInfo>` +
		`<GuestNicInfo><ipAddress>172.17.0.1</ipAddress><connected>true</connected><deviceConfigId>-1</deviceConfigId></GuestNicInfo>`
	if m, _ = c.Inventory("vm-1"); m.NICs[0].Seen != nil || strings.Join(m.NICs[1].Seen, " ") != "192.0.2.12 2001:db8::12" || m.NICs[1].DHCP != "" {
		t.Fatalf("addresses seen by the platform: %+v", m.NICs)
	}
	given := func(origin string) string {
		return `<GuestNicInfo><ipAddress>192.0.2.12</ipAddress><deviceConfigId>4001</deviceConfigId><ipConfig><ipAddress><ipAddress>192.0.2.12</ipAddress><prefixLength>24</prefixLength><origin>` + origin +
			`</origin><state>preferred</state></ipAddress><ipAddress><ipAddress>fe80::250:56ff:feaa:2</ipAddress><prefixLength>64</prefixLength><origin>linklayer</origin></ipAddress></ipConfig></GuestNicInfo>`
	}
	for origin, dhcp := range map[string]string{"dhcp": "192.0.2.12", "manual": ""} {
		f.vms["vm-1"].guestNet = given(origin)
		if m, _ = c.Inventory("vm-1"); m.NICs[1].DHCP != dhcp {
			t.Fatalf("an address whose origin is %q: %+v", origin, m.NICs[1])
		}
	}
	f.vms["vm-1"].guestNet = ""
	// Its system can be asked to shut down only while VMware Tools run in it.
	if m.ShutdownNeeds != "" {
		t.Fatalf("with VMware Tools: %q", m.ShutdownNeeds)
	}
	f.vms["vm-1"].tools = "guestToolsNotRunning"
	if m, _ = c.Inventory("vm-1"); m.ShutdownNeeds != "VMware Tools" {
		t.Fatalf("without VMware Tools: %q", m.ShutdownNeeds)
	}
	f.vms["vm-1"].tools = ""
	// A virtual TPM is a device of its own.
	if m.TPM != "none" {
		t.Fatalf("a VM without a VirtualTPM device: TPM %q", m.TPM)
	}
	nics := f.vms["vm-1"].nics
	f.vms["vm-1"].nics += `<%s xsi:type="VirtualTPM"><key>11000</key><deviceInfo><label>Virtual TPM</label><summary>Virtual TPM</summary></deviceInfo></%s>`
	if m, _ = c.Inventory("vm-1"); m.TPM != "2.0" || len(m.NICs) != 2 {
		t.Fatalf("a VM with a VirtualTPM device: TPM %q, nics %+v", m.TPM, m.NICs)
	}
	f.vms["vm-1"].nics = nics
	// An explicit boot order wins over controller order.
	f.vms["vm-1"].bootKey = 16000
	m, _ = c.Inventory("vm-1")
	if m.Disks[0].Name != "Hard disk 3" || !m.Disks[0].Boot {
		t.Fatalf("boot order ignored: %+v", m.Disks)
	}
	// BIOS firmware, and readable faults.
	f.vms["vm-1"].firmware = "bios"
	if m, _ = c.Inventory("vm-1"); m.Firmware != "bios" {
		t.Fatal("firmware bios")
	}
	f.addVM(&fakeVM{id: "vm-9", name: "secret", noRead: true})
	_, err = c.Inventory("vm-9")
	if err == nil || !strings.Contains(err.Error(), "NoPermission") || !strings.Contains(err.Error(), "System.Read") {
		t.Fatalf("missing privilege not reported: %v", err)
	}
}

func TestOpenRunningSnapshotLifecycle(t *testing.T) {
	f := newFake(t)
	vm, data := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{Quiesce: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.created) != 1 || !strings.HasPrefix(f.created[0], "hcimig-") || len(vm.snaps) != 1 || s.Snapshot() == "" {
		t.Fatalf("snapshot not taken: %v", f.created)
	}
	// The GPT/ESP disk (SCSI 0:1) is bootable and goes first; the others
	// keep controller order.
	names := []string{}
	for i, d := range s.Disks {
		if !reflect.DeepEqual(d.Info(), s.Machine.Disks[i]) || d.Info().Index != i {
			t.Fatalf("session disks and machine disks differ at %d", i)
		}
		names = append(names, d.Info().Name)
	}
	if strings.Join(names, ",") != "Hard disk 2,Hard disk 1,Hard disk 3" || !s.Disks[0].Info().Boot || !s.Disks[0].Info().HasESP || s.Disks[0].Info().Table != "gpt" {
		t.Fatalf("disk order %v: %+v", names, s.Machine.Disks)
	}
	src := map[string][]byte{"Hard disk 1": data[0], "Hard disk 2": data[1], "Hard disk 3": data[2]}
	for _, d := range s.Disks {
		if !bytes.Equal(readAll(t, d), src[d.Info().Name]) {
			t.Fatalf("%s: data differs", d.Info().Name)
		}
		if _, ok := d.(transfer.AllocHinter).Allocated(); ok {
			t.Fatal("CBT is off but Allocated returned ok")
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(vm.snaps) != 0 || len(f.removed) != 1 || f.removed[0] != f.created[0] {
		t.Fatalf("snapshot not removed: %v", f.removed)
	}
	if err := s.Close(); err != nil || len(f.removed) != 1 {
		t.Fatalf("second Close: %v, removed %v", err, f.removed)
	}
	if _, err := s.Disks[0].ReadAt(make([]byte, 512), 0); !errors.Is(err, ErrClosed) {
		t.Fatalf("read after close: %v", err)
	}
}

func TestSnapshotRemovedOnErrors(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)

	// Open fails after the snapshot was taken (server ignores Range).
	f.ignoreRange = true
	_, err := c.Open("vm-1", Options{})
	if !errors.Is(err, ErrRangeIgnored) {
		t.Fatalf("expected the Range check to fail, got %v", err)
	}
	if len(f.created) != 1 || len(vm.snaps) != 0 || len(f.removed) != 1 {
		t.Fatalf("snapshot leaked after a failed Open: created %v removed %v", f.created, f.removed)
	}
	f.ignoreRange = false

	// Reads fail mid-way through a pass; Close still removes the snapshot.
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64<<10)
	if _, err := s.Disks[0].ReadAt(buf, 0); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.failReads = true
	f.mu.Unlock()
	if _, err := s.Disks[0].ReadAt(buf, 1<<20); err == nil || !strings.Contains(err.Error(), "giving up") {
		t.Fatalf("failing read: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(vm.snaps) != 0 || len(f.removed) != 2 {
		t.Fatalf("snapshot leaked after read errors: %v", f.removed)
	}

	// The snapshot call itself is refused: readable fault, nothing leaked.
	f.failReads = false
	vm.noSnapPerm = true
	_, err = c.Open("vm-1", Options{})
	if err == nil || !strings.Contains(err.Error(), "VirtualMachine.State.CreateSnapshot") {
		t.Fatalf("permission fault: %v", err)
	}
	if len(vm.snaps) != 0 {
		t.Fatal("snapshot leaked")
	}
}

func TestLeftoverSnapshotRemoved(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.snaps = []fakeSnap{{id: "snapshot-old", name: "hcimig-20260101T000000Z"}}
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{SnapshotName: "pass2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.removed) != 1 || f.removed[0] != "hcimig-20260101T000000Z" || len(vm.snaps) != 1 || vm.snaps[0].name != "hcimig-pass2" || s.SnapshotName() != "hcimig-pass2" {
		t.Fatalf("leftover handling: removed %v, snaps %+v", f.removed, vm.snaps)
	}
	s.Close()
	if len(vm.snaps) != 0 {
		t.Fatal("snapshot not removed")
	}
}

func TestRefusals(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)

	vm.disks[0].backing = "VirtualDiskRawDiskMappingVer1BackingInfo"
	_, err := c.Open("vm-1", Options{})
	if err == nil || !strings.Contains(err.Error(), "raw device mapping") || !strings.Contains(err.Error(), "Hard disk 3") {
		t.Fatalf("RDM: %v", err)
	}
	vm.disks[0].backing = ""

	vm.disks[2].extra = "<sharing>sharingMultiWriter</sharing>"
	_, err = c.Open("vm-1", Options{})
	if err == nil || !strings.Contains(err.Error(), "multi-writer") {
		t.Fatalf("multi-writer: %v", err)
	}
	vm.disks[2].extra = ""

	vm.disks[2].mode = "independent_persistent"
	_, err = c.Open("vm-1", Options{})
	if err == nil || !strings.Contains(err.Error(), "independent") {
		t.Fatalf("independent: %v", err)
	}
	if len(f.created) != 0 {
		t.Fatalf("a snapshot was taken for a refused VM: %v", f.created)
	}
	// The same problems show as notes in the inventory.
	m, err := c.Inventory("vm-1")
	if err != nil || len(m.Notes) == 0 {
		t.Fatalf("inventory notes: %v %v", m, err)
	}
}

func TestRangedReads(t *testing.T) {
	f := newFake(t)
	_, data := f.oddVM("vm-2")
	c := connect(t, f)
	s, err := c.Open("vm-2", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(f.created) != 0 || s.Snapshot() != "" {
		t.Fatal("a powered-off VM got a snapshot")
	}
	d := s.Disks[0]
	if d.Info().Table != "mbr" || !d.Info().Bootable || !d.Info().Boot {
		t.Fatalf("probe: %+v", d.Info())
	}
	// Escaping of spaces, '+' and non-ASCII names.
	raw := f.rawURIs[len(f.rawURIs)-1]
	if !strings.Contains(raw, "/folder/My%20VM%20%C3%BC/My%20VM%20%C3%BC%2B1-flat.vmdk?dcPath=Lab%2FDC%20One&dsName=datastore%201") {
		t.Fatalf("raw request URI %s", raw)
	}

	// Unaligned tail: a read crossing the end returns the rest and io.EOF.
	buf := make([]byte, 64<<10)
	off := int64(size1 - 1000)
	n, err := d.ReadAt(buf, off)
	if n != 1000 || err != io.EOF || !bytes.Equal(buf[:n], data[off:]) {
		t.Fatalf("tail read: n=%d err=%v", n, err)
	}
	if n, err := d.ReadAt(buf, size1); n != 0 || err != io.EOF {
		t.Fatalf("read at end: %d %v", n, err)
	}

	// Concurrent readers.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(g)))
			b := make([]byte, 0, 200<<10)
			for i := 0; i < 20; i++ {
				o := rng.Int63n(size1)
				l := 1 + rng.Intn(cap(b))
				p := b[:l]
				n, err := d.ReadAt(p, o)
				want := data[o:]
				if len(want) > l {
					want = want[:l]
				}
				if (err != nil && err != io.EOF) || !bytes.Equal(p[:n], want) {
					errs <- fmt.Errorf("reader %d at %d+%d: n=%d err=%v", g, o, l, n, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}

	// Injected 503s are retried.
	f.mu.Lock()
	f.fail503 = 2
	f.mu.Unlock()
	if n, err := d.ReadAt(buf, 4096); err != nil || n != len(buf) || !bytes.Equal(buf, data[4096:4096+len(buf)]) {
		t.Fatalf("read after 503s: %d %v", n, err)
	}

	// The session expires during a long pass: the next read logs in again.
	logins := f.logins
	f.expireSessions()
	if n, err := d.ReadAt(buf, 8192); err != nil || n != len(buf) || !bytes.Equal(buf, data[8192:8192+len(buf)]) {
		t.Fatalf("read after expiry: %d %v", n, err)
	}
	if f.logins != logins+1 {
		t.Fatalf("expected one re-login, got %d", f.logins-logins)
	}
	// ...and SOAP calls do the same.
	f.expireSessions()
	if st, err := c.PowerState("vm-2"); err != nil || st != "poweredOff" {
		t.Fatalf("power state after expiry: %q %v", st, err)
	}
	if f.logins != logins+2 {
		t.Fatalf("SOAP re-login: %d", f.logins-logins)
	}
	// ...and so does a property read that vCenter answers with every
	// property missing because of NotAuthenticated (a copy that waited
	// more than 30 minutes for its turn met exactly this on vCenter 6.7).
	f.mu.Lock()
	f.softExpiry = true
	f.mu.Unlock()
	f.expireSessions()
	if st, err := c.PowerState("vm-2"); err != nil || st != "poweredOff" {
		t.Fatalf("power state after an expiry answered inside the properties: %q %v", st, err)
	}
	if f.logins != logins+3 {
		t.Fatalf("re-login after an expiry inside the properties: %d", f.logins-logins)
	}
}

func TestRangeIgnoredRejected(t *testing.T) {
	f := newFake(t)
	f.oddVM("vm-2")
	f.ignoreRange = true
	c := connect(t, f)
	_, err := c.Open("vm-2", Options{})
	if !errors.Is(err, ErrRangeIgnored) {
		t.Fatalf("got %v", err)
	}
}

func TestStandaloneESXi(t *testing.T) {
	f := newFake(t)
	f.apiType = "HostAgent"
	f.objs["datastore-11"] = fakeObj{"Datastore", "datastore 1", "ha-folder-datastore", "VMFS"}
	_, data := f.oddVM("2")
	c := connect(t, f)
	if c.About().IsVCenter() {
		t.Fatal("ESXi reported as vCenter")
	}
	s, err := c.Open("2", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !bytes.Equal(readAll(t, s.Disks[0]), data) || !strings.Contains(f.rawURIs[len(f.rawURIs)-1], "dcPath=ha-datacenter") {
		t.Fatal("ESXi read")
	}
}

func TestCBT(t *testing.T) {
	f := newFake(t)
	vm, data := f.webVM("vm-1", "poweredOn")
	f.cbtChunk = 512 << 10 // forces several QueryChangedDiskAreas calls per disk
	for _, d := range vm.disks {
		var src []byte
		switch d.key {
		case 2000:
			src = data[0]
		case 2001:
			src = data[1]
		default:
			src = data[2]
		}
		f.cbtAreas[d.key] = extentsOf(src)
	}
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{EnableCBT: true, SkipUnused: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !vm.cbt || f.count("ReconfigVM_Task") != 1 {
		t.Fatal("CBT was not enabled")
	}
	for _, sd := range s.Disks {
		d := sd.(*Disk)
		before := f.count("QueryChangedDiskAreas")
		ext, ok := d.Allocated()
		calls := f.count("QueryChangedDiskAreas") - before
		if !ok || calls != int((d.size+f.cbtChunk-1)/f.cbtChunk) {
			t.Fatalf("%s: ok=%v calls=%d", d.info.Name, ok, calls)
		}
		want := f.cbtAreas[int(d.DeviceKey())]
		if SumExtents(ext) != SumExtents(want) || len(ext) > len(want) {
			t.Fatalf("%s: extents %v want %v", d.info.Name, ext, want)
		}
		if d.ChangeID() == "" || !strings.HasPrefix(d.ChangeID(), "52 aa/") {
			t.Fatalf("change id %q", d.ChangeID())
		}
		if _, err := ChangedSince(d, d.ChangeID()); err != nil {
			t.Fatal(err)
		}
		// Cached: no second round of calls.
		d.Allocated()
		if f.count("QueryChangedDiskAreas") != before+calls+calls {
			t.Fatal("Allocated was not cached")
		}
	}
	// A failing CBT query means "read everything".
	vm.cbt = false
	s2 := &Disk{c: c, s: s, size: size1, dev: vdisk{Key: 2000}, useCBT: true}
	if _, ok := s2.Allocated(); ok {
		t.Fatal("CBT fault must give ok=false")
	}
}

func TestQuiesceFallback(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)

	// Tools not running: quiescing is skipped up front.
	vm.toolsMissing, vm.tools = true, ""
	s, err := c.Open("vm-1", Options{Quiesce: true})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(s.Machine.Notes, "\n"); !strings.Contains(notes, "without quiescing") || len(vm.snaps) != 1 {
		t.Fatalf("notes: %s", notes)
	}
	s.Close()

	// Tools reported running but the quiesced snapshot fails with
	// ToolsUnavailable: retried crash-consistent, with a note.
	vm.tools = "guestToolsRunning"
	s, err = c.Open("vm-1", Options{Quiesce: true})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(s.Machine.Notes, "\n"); !strings.Contains(notes, "quiesced snapshot failed") || !strings.Contains(notes, "ToolsUnavailable") || len(vm.snaps) != 1 {
		t.Fatalf("notes: %s", notes)
	}
	s.Close()
	if len(vm.snaps) != 0 || len(f.created) != 2 || len(f.removed) != 2 {
		t.Fatalf("created %v removed %v", f.created, f.removed)
	}
}

func TestQuiesceFaultRetried(t *testing.T) {
	err := fmt.Errorf("x: %w", &Fault{Type: "ToolsUnavailable", Message: "Cannot complete operation because VMware Tools is not running"})
	if !quiesceFailure(err) {
		t.Fatal("ToolsUnavailable not treated as a quiesce failure")
	}
	if quiesceFailure(&Fault{Type: "FileLocked", Message: "Unable to access file since it is locked"}) {
		t.Fatal("FileLocked treated as a quiesce failure")
	}
	f := &Fault{Type: "FileLocked", Message: "Unable to access file [ds] a.vmdk since it is locked", Detail: map[string]string{"file": "[ds] a.vmdk"}}
	if !strings.Contains(f.Error(), "FileLocked") || !strings.Contains(f.Error(), "locked") {
		t.Fatal(f.Error())
	}
}

func TestPowerHelpers(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	f.webVM("vm-3", "poweredOn")
	c := connect(t, f)
	if st, _ := c.PowerState("vm-1"); st != "poweredOn" {
		t.Fatal(st)
	}
	if err := c.ShutdownGuest("vm-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := c.PowerOff("vm-3", time.Minute); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.PowerState("vm-3"); st != "poweredOff" || f.count("PowerOffVM_Task") != 1 {
		t.Fatal(st)
	}
	if err := c.PowerOff("vm-3", time.Minute); err != nil || f.count("PowerOffVM_Task") != 1 {
		t.Fatal("PowerOff of an off VM")
	}
	if _, err := c.PowerState("vm-404"); !IsFault(err, "ManagedObjectNotFound") {
		t.Fatalf("missing VM: %v", err)
	}
}

func TestDescriptor(t *testing.T) {
	good := "# Disk DescriptorFile\nCID=1\nparentCID=ffffffff\ncreateType=\"vmfs\"\nRW 2048 VMFS \"my disk-flat.vmdk\"\n"
	if ext, err := parseDescriptor([]byte(good), 2048*512); err != nil || ext != "my disk-flat.vmdk" {
		t.Fatalf("%q %v", ext, err)
	}
	for _, bad := range []string{
		"parentCID=12345678\nRW 2048 VMFS \"a-flat.vmdk\"\n",
		"createType=\"vmfsRawDeviceMap\"\nRW 2048 VMFSRDM \"a-rdm.vmdk\"\n",
		"RW 1024 FLAT \"a-s001.vmdk\" 0\nRW 1024 FLAT \"a-s002.vmdk\" 0\n",
		"RW 4096 VMFS \"a-flat.vmdk\"\n",
		"KDMV\x01\x00",
	} {
		if _, err := parseDescriptor([]byte(bad), 2048*512); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if a, b, tot, err := parseContentRange("bytes 0-511/1024"); err != nil || a != 0 || b != 511 || tot != 1024 {
		t.Fatal("content range")
	}
}

// pair returns an authenticated sender/receiver connection over real TLS
// (same pattern as internal/transfer/transfer_test.go).
func pair(t *testing.T, serverToken, clientToken string) (snd, rcv *proto.Conn, err error) {
	t.Helper()
	cert, fp, e := proto.SelfSigned()
	if e != nil {
		t.Fatal(e)
	}
	ln, e := tls.Listen("tcp", "127.0.0.1:0", proto.ServerTLS(cert))
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	type res struct {
		c   *proto.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, e := ln.Accept()
		if e != nil {
			ch <- res{nil, e}
			return
		}
		pc := proto.NewConn(c)
		_, _, e = proto.ServerHandshake(pc, fp, func(role, job string) (string, bool) { return serverToken, job == "job1" })
		ch <- res{pc, e}
	}()
	c, seen, e := proto.DialTLS(ln.Addr().String(), 5*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	snd = proto.NewConn(c)
	cerr := proto.ClientHandshake(snd, proto.RoleSender, "job1", clientToken, seen)
	r := <-ch
	if cerr != nil {
		return nil, nil, cerr
	}
	return snd, r.c, r.err
}

func TestEndToEndSend(t *testing.T) {
	f := newFake(t)
	vm, data := f.webVM("vm-1", "poweredOn")
	vm.cbt = true
	f.cbtChunk = 1 << 20
	src := map[string][]byte{"Hard disk 1": data[0], "Hard disk 2": data[1], "Hard disk 3": data[2]}
	keys := map[int]string{2000: "Hard disk 1", 2001: "Hard disk 2", 16000: "Hard disk 3"}
	for k, n := range keys {
		f.cbtAreas[k] = extentsOf(src[n])
	}
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{Quiesce: true, SkipUnused: true})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var targets []transfer.TargetDisk
	var paths []string
	for i, d := range s.Disks {
		p := filepath.Join(dir, fmt.Sprintf("t%d.img", i))
		td, err := transfer.OpenImageTarget(p, d.Info().Size+1<<20)
		if err != nil {
			t.Fatal(err)
		}
		// Garbage on the target, as on a reused disk: unallocated ranges
		// must still end up zero.
		td.WriteAt(bytes.Repeat([]byte{0xee}, 1<<20), 0)
		defer td.Close()
		targets = append(targets, td)
		paths = append(paths, p)
	}
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	r := &transfer.Receiver{Disks: targets}
	var wg sync.WaitGroup
	var rerr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer rcv.Close()
		_, rerr = r.Serve(rcv)
	}()
	res, err := transfer.Send(snd, s.Machine, s.Disks, transfer.SendOptions{BlockSize: 64 << 10, Workers: 8, Compress: true})
	snd.Close()
	wg.Wait()
	if cerr := s.Close(); cerr != nil {
		t.Fatal(cerr)
	}
	if err != nil || rerr != nil {
		t.Fatalf("send: %v, receive: %v", err, rerr)
	}
	if len(vm.snaps) != 0 {
		t.Fatal("snapshot leaked")
	}
	var unalloc int64
	for i, d := range s.Disks {
		got, _ := os.ReadFile(paths[i])
		want := src[d.Info().Name]
		if !bytes.Equal(got[:len(want)], want) {
			t.Fatalf("disk %d (%s) differs after transfer", i, d.Info().Name)
		}
		if res.Disks[i].ReadErrors != 0 {
			t.Fatalf("read errors: %+v", res.Disks[i])
		}
		unalloc += res.Disks[i].Unallocated
	}
	if unalloc == 0 {
		t.Fatal("CBT hint was not used")
	}
}

// TestRealServerAbout sends only the unauthenticated RetrieveServiceContent
// to a real server named by HCIMIG_VSPHERE_PROBE_URL.
func TestRealServerAbout(t *testing.T) {
	u := os.Getenv("HCIMIG_VSPHERE_PROBE_URL")
	if u == "" {
		t.Skip("HCIMIG_VSPHERE_PROBE_URL not set")
	}
	a, err := RetrieveAbout(Config{URL: u})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("real server: %+v (vCenter=%v)", a, a.IsVCenter())
}

var _ = inventory.OrderBootFirst

// The tests above assert one HTTPS request per read (retry, re-login and
// snapshot clean-up at exact moments), so they run without read-ahead.
func init() { readAhead = false }

// With read-ahead, block-sized reads are served from large chunks: far fewer
// requests, identical bytes, also with concurrent readers and at the tail.
func TestReadAhead(t *testing.T) {
	readAhead = true
	defer func() { readAhead = false }()
	f := newFake(t)
	_, data := f.oddVM("vm-2")
	c := connect(t, f)
	s, err := c.Open("vm-2", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := s.Disks[0].(*Disk)
	before := atomic.LoadInt64(&d.reads)
	const bs = 64 << 10
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	next := int64(-1)
	blocks := (int64(size1) + bs - 1) / bs
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, bs)
			for {
				b := atomic.AddInt64(&next, 1)
				if b >= blocks {
					return
				}
				off := b * bs
				n, err := d.ReadAt(buf, off)
				want := data[off:]
				if int64(len(want)) > bs {
					want = want[:bs]
				}
				if n != len(want) || (err != nil && err != io.EOF) || !bytes.Equal(buf[:n], want) {
					errs <- fmt.Errorf("block %d: n=%d err=%v", b, n, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	reqs := atomic.LoadInt64(&d.reads) - before
	chunks := (int64(size1) + raSize - 1) / raSize
	if reqs > chunks+1 {
		t.Fatalf("%d block reads needed %d requests; expected about %d chunk requests", blocks, reqs, chunks)
	}
	if blocks <= chunks {
		t.Skip("test disk too small to show the saving")
	}
}

// What is fetched ahead is used, not thrown away and fetched again: a run
// over the whole disk asks the server for about the size of the disk. And a
// read that continues no run (the check blocks of an unchanged disk, the
// sample of unused areas) is fetched alone, as exactly the bytes asked for.
func TestReadAheadFetchesEachChunkOnce(t *testing.T) {
	readAhead = true
	old := raSize
	raSize = 64 << 10 // 49 chunks on the 3 MiB test disk
	defer func() { readAhead, raSize = false, old }()
	f := newFake(t)
	_, data := f.oddVM("vm-2")
	c := connect(t, f)
	s, err := c.Open("vm-2", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := s.Disks[0].(*Disk)
	const bs = 16 << 10
	blocks := (int64(size1) + bs - 1) / bs

	// Scattered reads first, as the check of an unchanged disk makes them.
	before, reqs := atomic.LoadInt64(&d.fetched), atomic.LoadInt64(&d.reads)
	buf := make([]byte, bs)
	lone := int64(0)
	for b := int64(40); b < blocks-1; b += 29 { // not at the start: opening the VM has read there
		if n, err := d.ReadAt(buf, b*bs); n != bs || err != nil || !bytes.Equal(buf, data[b*bs:b*bs+bs]) {
			t.Fatalf("lone read of block %d: n=%d err=%v", b, n, err)
		}
		lone++
	}
	if got, r := atomic.LoadInt64(&d.fetched)-before, atomic.LoadInt64(&d.reads)-reqs; got != lone*bs || r != lone {
		t.Fatalf("%d scattered reads of %d bytes fetched %d bytes in %d requests; want exactly what was asked for", lone, bs, got, r)
	}

	// Then the whole disk in order, four readers at once, with as many
	// requests in flight as the tuning ever uses (the lab ran at that
	// level when two thirds of what it fetched was thrown away).
	d.tune.get()
	d.tune.mu.Lock()
	d.tune.ahead = raAheadMax
	d.tune.mu.Unlock()
	before = atomic.LoadInt64(&d.fetched)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	next := int64(-1)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, bs)
			for {
				b := atomic.AddInt64(&next, 1)
				if b >= blocks {
					return
				}
				off := b * bs
				n, err := d.ReadAt(buf, off)
				want := data[off:]
				if int64(len(want)) > bs {
					want = want[:bs]
				}
				if n != len(want) || (err != nil && err != io.EOF) || !bytes.Equal(buf[:n], want) {
					errs <- fmt.Errorf("block %d: n=%d err=%v", b, n, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	got := atomic.LoadInt64(&d.fetched) - before
	t.Logf("fetched %d bytes for a disk of %d (%.2f times), read-ahead %d", got, size1, float64(got)/float64(size1), d.tune.get())
	if limit := int64(size1) + 4*raSize; got > limit {
		t.Fatalf("reading %d bytes in order fetched %d bytes from the server (%.1f times the disk); want at most %d", size1, got, float64(got)/float64(size1), limit)
	}
}

// Tracking that was switched on while the VM was off has no files yet, and
// VMware then refuses to say which areas of the disks are in use (lab: 60 GiB
// read for 15 GiB of data). A snapshot, removed at once, creates the files;
// after that the question is answered and empty areas are not read.
func TestPoweredOffVMGetsItsTrackingFiles(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOff")
	vm.cbt, vm.noCtk = true, true
	for _, d := range vm.disks {
		f.cbtAreas[d.key] = []transfer.Extent{{Offset: 0, Length: 64 << 10}}
	}
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{EnableCBT: true, SkipUnused: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(f.created) != 1 || !strings.HasPrefix(f.created[0], SnapshotPrefix+"tracking-") {
		t.Fatalf("snapshots created: %v, want one tracking snapshot", f.created)
	}
	if len(vm.snaps) != 0 {
		t.Fatalf("the snapshot was not removed: %+v", vm.snaps)
	}
	if !strings.Contains(strings.Join(s.Machine.Notes, "\n"), "a snapshot was taken and removed to create them") {
		t.Fatalf("the notes do not say what was done to the VM: %q", s.Machine.Notes)
	}
	for _, sd := range s.Disks {
		d := sd.(*Disk)
		if ext, ok := d.Allocated(); !ok || SumExtents(ext) != 64<<10 {
			t.Fatalf("%s: used areas not known after the files were created: %v %v", d.info.Name, ext, ok)
		}
		if d.snapshot.Value != "" {
			t.Fatalf("%s is read through a snapshot although the VM is off", d.info.Name)
		}
	}
	// The next pass finds the files in place: no second snapshot.
	s2, err := c.Open("vm-1", Options{EnableCBT: true, SkipUnused: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if len(f.created) != 1 {
		t.Fatalf("a second snapshot was taken: %v", f.created)
	}
	// And the two passes read the same state: the second is not read again.
	for i := range s.Disks {
		a, b := s.Disks[i].(*Disk).StateToken(), s2.Disks[i].(*Disk).StateToken()
		if a == "" || a != b {
			t.Fatalf("state tokens differ between the passes: %q / %q", a, b)
		}
	}
}

// VMware's list of unused areas is only used when asked for: with tracking
// on but the switch off, every block is read (Allocated says it has no
// list), while tracking stays in use for what changes between copies. A
// powered-off VM is then not given a snapshot only to create tracking files.
func TestUnusedAreasAreReadUnlessAskedFor(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.cbt = true
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{EnableCBT: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, d := range s.Disks {
		if _, ok := d.(transfer.AllocHinter).Allocated(); ok {
			t.Fatal("the list of unused areas was offered although it was not asked for")
		}
	}
	note := strings.Join(s.Machine.Notes, " | ")
	if !strings.Contains(note, "the whole disk is read at the first copy") || strings.Contains(note, "unallocated areas are skipped") {
		t.Fatalf("the notes must say what is done: %s", note)
	}
}

// A source taken off the network at cutover: every network card gets
// "Connected" and "Connect at power on" switched off, and nothing else is
// changed. The card is sent back as vSphere gave it, so it stays on its
// port group with its MAC address: going back is the same two settings.
func TestNetworkCardsAreDisconnectedInPlace(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	// One card as a real vSphere returns it (connect settings present),
	// one without them.
	vm.nics = strings.Replace(vm.nics, `</backing><addressType>assigned</addressType><macAddress>00:50:56:aa:00:01`,
		`</backing><connectable><startConnected>true</startConnected><allowGuestControl>false</allowGuestControl><connected>true</connected><status>ok</status></connectable><addressType>assigned</addressType><macAddress>00:50:56:aa:00:01`, 1)
	c := connect(t, f)
	got, err := c.SetNICsConnected("vm-1", false, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	if strings.Join(got, "; ") != "Network adapter 1 (VM Network); Network adapter 2 (dvportgroup-7)" {
		t.Fatalf("cards changed: %v", got)
	}
	if f.count("ReconfigVM_Task") != 1 || len(vm.nicEdits) != 2 {
		t.Fatalf("one reconfiguration with both cards, got %d calls, edits %v", f.count("ReconfigVM_Task"), vm.nicEdits)
	}
	sort.Strings(vm.nicEdits)
	want := []string{
		"edit VirtualE1000e 4000 start=false conn=false net=VM Network mac=00:50:56:aa:00:01",
		"edit VirtualVmxnet3 4001 start=false conn=false net=dvportgroup-7 mac=00:50:56:AA:00:02",
	}
	for i := range want {
		if vm.nicEdits[i] != want[i] {
			t.Fatalf("edit %d:\n got %s\nwant %s", i, vm.nicEdits[i], want[i])
		}
	}
	for _, raw := range vm.nicRaw {
		// The read-only status is not sent back; the guest-control setting is kept; the
		// connect settings come right after the backing, where the schema has them.
		if strings.Contains(raw, "<status>") || !strings.Contains(raw, "</backing><connectable>") || !strings.Contains(raw, `<network type="Network">network-5</network>`) && strings.Contains(raw, "VM Network") {
			t.Fatalf("device sent back: %s", raw)
		}
	}
	if !strings.Contains(strings.Join(vm.nicRaw, ""), "<allowGuestControl>false</allowGuestControl>") {
		t.Fatalf("a card's own guest-control setting was not kept: %v", vm.nicRaw)
	}
	// Connecting again: both settings on while the VM runs.
	vm.nicEdits, vm.nicRaw = nil, nil
	if _, err := c.SetNICsConnected("vm-1", true, time.Minute); err != nil || len(vm.nicEdits) != 1 || !strings.Contains(vm.nicEdits[0], "4001 start=true conn=true") {
		// The fake keeps returning the cards as they were: card 1 says connected, so only card 2 (no settings) is sent.
		t.Fatalf("connect again: %v %v", err, vm.nicEdits)
	}
	// Disconnecting for a cutover names each card's key and how it was;
	// the way back touches the named cards only and puts each as it was.
	vm.nicEdits, vm.nicRaw = nil, nil
	was, err := c.DisconnectNICs("vm-1", time.Minute)
	if err != nil || len(was) != 2 {
		t.Fatalf("disconnect with the state before: %+v %v", was, err)
	}
	sort.Slice(was, func(i, k int) bool { return was[i].Key < was[k].Key })
	if was[0].Key != "4000" || !was[0].Start || !was[0].Conn || was[0].Label != "Network adapter 1 (VM Network)" || was[1].Key != "4001" {
		t.Fatalf("state before: %+v", was)
	}
	// The fake keeps returning the cards as they were (card 1 connected,
	// card 2 without settings). Restoring card 2 alone as "connect at power
	// on, not connected" sends that card and no other.
	vm.nicEdits, vm.nicRaw = nil, nil
	done, err := c.RestoreNICs("vm-1", []NICState{{Key: "4001", Start: true, Conn: false}}, time.Minute)
	if err != nil || len(done) != 1 || len(vm.nicEdits) != 1 || !strings.Contains(vm.nicEdits[0], "4001 start=true conn=false") {
		t.Fatalf("restore one card: %v %v %v", done, err, vm.nicEdits)
	}
	// A card that is as it was already, and a key the VM does not have: nothing is sent.
	n := f.count("ReconfigVM_Task")
	if done, err := c.RestoreNICs("vm-1", []NICState{{Key: "4000", Start: true, Conn: true}, {Key: "9999", Start: true, Conn: true}}, time.Minute); err != nil || len(done) != 0 || f.count("ReconfigVM_Task") != n {
		t.Fatalf("nothing to restore: %v %v, %d call(s)", done, err, f.count("ReconfigVM_Task")-n)
	}
	// A VM that is powered off cannot have a card "connected": only "connect at power on" is set.
	off, _ := f.webVM("vm-2", "poweredOff")
	if _, err := c.SetNICsConnected("vm-2", true, time.Minute); err != nil || len(off.nicEdits) != 2 || !strings.Contains(off.nicEdits[0], "start=true conn=false") {
		t.Fatalf("powered off: %v %v", err, off.nicEdits)
	}
}
