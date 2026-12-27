package nutanix

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Fake Prism Element: answers exactly the calls this package makes, with
// bodies shaped from the v2.0 / v3 OpenAPI specifications (field names of
// VmConfigDTO, SnapshotInfoDTO, ImageInfoDTO, TaskDTO, ...).

const (
	testUser = "admin"
	testPass = "S3cret-Pa55w0rd!"
)

type fDisk struct {
	bus    string // as the server spells it (SCSI or scsi)
	index  int
	vmdisk string
	data   []byte
	cdrom  bool
	vg     string
}

type fNIC struct {
	mac, net string
	off      bool   // not connected
	mode     string // vlan_mode ("": Access)
	stuck    string // a change of it fails with this
	ip       string // the address the cluster saw on it
}

type fVM struct {
	uuid, name, power, guest string
	vcpus, cores             int
	mem                      int64
	uefi, secure             bool
	bootBus                  string // "" = no boot disk configured
	bootIdx                  int
	disks                    []*fDisk
	nics                     []fNIC
	gpu                      bool
	desc                     string                 // "" = "fake <name>"
	created                  map[string]interface{} // POST /vms body (collector VMs)
}

type fSnap struct {
	uuid, name, group, vm string
	spec                  map[string]interface{}
	disks                 map[string][]byte // snapshot vmdisk uuid -> frozen data
	live                  map[string]string // live vmdisk uuid -> snapshot vmdisk uuid
}

type fVG struct {
	uuid, name, desc, target string
	disks                    [][]byte // by index: the frozen snapshot data
	attached                 []string // initiator names
}

type fImage struct {
	uuid, name, annotation string
	data                   []byte
	// An ISO image made empty and filled by an upload (collectorvm.go).
	iso       bool
	uploaded  bool
	container string // X-Nutanix-Destination-Container of the upload
}

type fTask struct {
	op       string
	polls    int // GETs answered RUNNING before the end
	never    bool
	fail     string
	entities []map[string]interface{}
}

type inject struct {
	status int
	body   string
	left   int
}

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu  sync.Mutex
	vms map[string]*fVM
	// set_power_state: the transitions asked for; ignoreACPI: the guest
	// does not answer a shutdown request.
	powerCalls []string
	ignoreACPI bool
	stats      map[string]string // the figures of every VM (v1); nil: this Prism has none
	order      []string
	snaps      map[string]*fSnap
	images     map[string]*fImage
	tasks      map[string]*fTask
	networks   map[string]string
	vgs        []map[string]interface{}
	// v3VMs: the answer of GET v3 /vms/{uuid} for a VM, as it is sent
	// (absent: the call is not there, 404).
	v3VMs   map[string]string
	pds     []map[string]interface{}
	pdsx    *pdState // protection domains made through the API (pd_fake_test.go)
	noID    bool     // GET /cluster without "id"
	calls   []string
	injects map[string]*inject // "METHOD path" -> failures

	multicluster   bool
	hypervisors    []string
	ignoreRange    bool
	ignoreRangeAt  int // after this many 206 answers, ignore Range (0 = never)
	ranged         int
	noLength       bool // stream without Content-Length
	ignoreVMFilter bool
	taskPolls      int
	snapTaskFail   string
	snapTaskNever  bool
	imageTaskFail  string
	imageTaskNever bool
	// snapShape: how a snapshot's vm_create_spec lists disks: "" as
	// vm_disk_info, "vm_disks" (the create-spec shape a real cluster
	// sent), "clone" (vm_disks with the address under vm_disk_clone),
	// "none" (no disks at all).
	snapShape string
	// Volume groups (vg.go): dsip is the Data Services IP the cluster
	// reports ("" = none); vgroups the volume groups made by hcimig; vgFail answers POST
	// /volume_groups with this error; onVGOpen is called (lock held) when
	// a volume group is opened for an initiator, to start a fake target.
	dsip       string
	segIP      interface{} // the same in a network of its own for iSCSI (nil: none)
	vgroups    map[string]*fVG
	vgFail     string
	onVGOpen   func(vg *fVG)
	noGroup    bool // snapshots answered without group_uuid
	fileFail   func(off int64) int
	deleteFail map[string]int // uuid -> status
	hook       func(method, path string)
	streamGETs int
	rangeGETs  int

	// Changed regions (POST v3/data/changed_regions): crtBlock is the
	// granularity of the comparison (default 64 KiB), crtPage the most
	// bytes one answer covers (0 = all), crtEdit changes an answer before
	// it is sent, crtCalls counts the calls. crtFault: a question about
	// more regions than this is answered with every other one missing (0:
	// never). crtHook sees each question before it is answered: 0 answers
	// it, crtSilent never does, anything else is the HTTP status it gets.
	// crtByStart: a region is named whole by the question it begins in, and
	// by no other.
	crtBlock int
	crtPage  int64
	crtEdit  func(ans map[string]interface{})
	crtCalls int
	crtFault int
	crtHook  func(start, end int64) int

	crtByStart bool
	crtNoEnd   bool // the end of a question is not heeded

	upgrading bool // an AOS upgrade runs
	// refuses: the calls answered with 401 although the password is right
	// (called with the lock held). session: the session cookie Prism gives
	// and takes ("": none); a call with another one is refused. signIns
	// counts the calls without one.
	refuses func(path string) bool
	session string
	signIns int

	// Collector VMs (collectorvm.go): containers listed by GET
	// /storage_containers; noV08: the v0.8 API answers 404 (the v3 upload
	// is used); v2ISOFail: POST v2.0 /images refuses an image without a
	// source (v0.8 makes it); bootRefused: POST /vms refuses "boot";
	// uploadHdr: the headers of the last upload.
	containers  []map[string]interface{}
	noV08       bool
	v2ISOFail   bool
	bootRefused bool
	uploadHdr   http.Header
	uploadVia   string
	vmCreates   []map[string]interface{}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, vms: map[string]*fVM{}, snaps: map[string]*fSnap{}, images: map[string]*fImage{}, tasks: map[string]*fTask{},
		networks: map[string]string{}, vgroups: map[string]*fVG{}, injects: map[string]*inject{}, deleteFail: map[string]int{}, taskPolls: 1,
		hypervisors: []string{"kKvm"},
		containers: []map[string]interface{}{
			{"storage_container_uuid": "ctr-1", "name": "default-container", "usage_stats": map[string]interface{}{"storage.user_free_bytes": "1000000000"}},
			{"storage_container_uuid": "ctr-2", "name": "images", "usage_stats": map[string]interface{}{"storage.user_free_bytes": "5000000000"}},
			{"storage_container_uuid": "ctr-3", "name": "NutanixManagementShare", "usage_stats": map[string]interface{}{"storage.user_free_bytes": "9000000000"}},
		}}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) addVM(vm *fVM) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vms[vm.uuid] = vm
	f.order = append(f.order, vm.uuid)
}

func (f *fake) failNext(method, path string, status, n int, body string) {
	f.mu.Lock()
	f.injects[method+" "+path] = &inject{status: status, body: body, left: n}
	f.mu.Unlock()
}

func (f *fake) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fake) snapCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.snaps)
}

func (f *fake) imageCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.images)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func v2err(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]interface{}{"message": msg, "error_code": map[string]interface{}{"code": status, "help_url": "http://my.nutanix.com"}})
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(r.Method, r.URL.Path)
	}
	u, p, ok := r.BasicAuth()
	if !ok || u != testUser || p != testPass {
		v2err(w, 401, "Authentication required.")
		return
	}
	f.mu.Lock()
	if f.refuses != nil && f.refuses(r.URL.Path) {
		f.mu.Unlock()
		v2err(w, 401, "Authentication required.")
		return
	}
	if f.session != "" {
		ck, err := r.Cookie("JSESSIONID")
		if err == nil && ck.Value != f.session {
			f.mu.Unlock()
			v2err(w, 401, "Authentication tokens in API request are invalid")
			return
		}
		if err != nil {
			f.signIns++
		}
		http.SetCookie(w, &http.Cookie{Name: "JSESSIONID", Value: f.session, Path: "/", Secure: true, HttpOnly: true})
	}
	if in := f.injects[r.Method+" "+r.URL.Path]; in != nil && in.left > 0 {
		in.left--
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(in.status)
		io.WriteString(w, in.body)
		return
	}
	f.mu.Unlock()
	switch {
	case strings.HasPrefix(r.URL.Path, v2Base+"/"):
		f.v2(w, r, strings.TrimPrefix(r.URL.Path, v2Base))
	case strings.HasPrefix(r.URL.Path, v3Base+"/"):
		f.v3(w, r, strings.TrimPrefix(r.URL.Path, v3Base))
	case strings.HasPrefix(r.URL.Path, v1Base+"/vms/") && f.stats != nil:
		writeJSON(w, 200, map[string]interface{}{"uuid": strings.TrimPrefix(r.URL.Path, v1Base+"/vms/"), "stats": f.stats})
	case strings.HasPrefix(r.URL.Path, v08Base+"/"):
		f.v08(w, r, strings.TrimPrefix(r.URL.Path, v08Base))
	default:
		http.NotFound(w, r)
	}
}

func fakeUUID(r *rand.Rand) string {
	b := make([]byte, 16)
	r.Read(b)
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

var fakeRand = rand.New(rand.NewSource(7))
var fakeRandMu sync.Mutex

func fid() string {
	fakeRandMu.Lock()
	defer fakeRandMu.Unlock()
	return fakeUUID(fakeRand)
}

func (f *fake) newTask(op string, fail string, never bool, ents ...map[string]interface{}) string {
	id := fid()
	f.tasks[id] = &fTask{op: op, polls: f.taskPolls, fail: fail, never: never, entities: ents}
	return id
}

func diskAddr(d *fDisk, vmdisk string) map[string]interface{} {
	a := map[string]interface{}{"device_bus": d.bus, "device_index": d.index, "vmdisk_uuid": vmdisk,
		"device_uuid": "dev-" + vmdisk, "ndfs_filepath": "/default-container/.acropolis/vmdisk/" + vmdisk, "is_cdrom": d.cdrom}
	if d.vg != "" {
		a["volume_group_uuid"] = d.vg
	}
	return a
}

// vmJSON renders get.dto.uhura.VmConfigDTO. vmdisks maps a disk to the
// vmdisk uuid to show (the snapshot's own copies in vm_create_spec).
func (f *fake) vmJSON(vm *fVM, disks, nics bool, vmdisks map[*fDisk]string) map[string]interface{} {
	m := map[string]interface{}{
		"uuid": vm.uuid, "name": vm.name, "power_state": vm.power, "num_vcpus": vm.vcpus, "num_cores_per_vcpu": vm.cores,
		"memory_mb": vm.mem, "description": orDesc(vm), "vm_logical_timestamp": 3, "allow_live_migrate": true,
		"host_uuid": "host-1", "machine_type": "PC", "timezone": "UTC", "gpus_assigned": vm.gpu,
	}
	if vm.guest != "" {
		m["guest_os"] = vm.guest
	}
	boot := map[string]interface{}{"uefi_boot": vm.uefi, "secure_boot": vm.secure}
	if vm.bootBus != "" {
		boot["boot_device_type"] = "DISK"
		boot["disk_address"] = map[string]interface{}{"device_bus": vm.bootBus, "device_index": vm.bootIdx}
	} else if vm.uefi {
		boot["boot_device_order"] = []string{"CDROM", "DISK", "NIC"}
	}
	m["boot"] = boot
	if vm.gpu {
		m["vm_gpus"] = []map[string]interface{}{{"gpu_type": "PASS_THROUGH_GRAPHICS", "gpu_vendor": "NVIDIA", "device_name": "Tesla T4", "gpu_mode": "USED_FOR_PASSTHROUGH"}}
	}
	if disks {
		var l []map[string]interface{}
		for _, d := range vm.disks {
			id := d.vmdisk
			if vmdisks != nil && vmdisks[d] != "" {
				id = vmdisks[d]
			}
			e := map[string]interface{}{"disk_address": diskAddr(d, id), "is_cdrom": d.cdrom, "is_scsi_passthrough": true,
				"is_thin_provisioned": true, "shared": false, "flash_mode_enabled": false, "storage_container_uuid": "ctr-1"}
			if d.cdrom {
				e["is_empty"] = true
			} else {
				e["size"] = len(d.data)
				e["is_empty"] = false
			}
			l = append(l, e)
		}
		m["vm_disk_info"] = l
	}
	if nics {
		var l []map[string]interface{}
		for i, n := range vm.nics {
			l = append(l, n.json(i))
		}
		m["vm_nics"] = l
	}
	return m
}

func (n fNIC) json(i int) map[string]interface{} {
	mode := n.mode
	if mode == "" {
		mode = "Access"
	}
	return map[string]interface{}{"mac_address": n.mac, "network_uuid": n.net, "nic_uuid": fmt.Sprintf("nic-%d", i),
		"model": "", "is_connected": !n.off, "vlan_mode": mode, "ip_address": n.ip}
}

func meta(n int) map[string]interface{} {
	return map[string]interface{}{"grand_total_entities": n, "total_entities": n, "count": n, "start_index": 0, "end_index": n}
}

func (f *fake) v2(w http.ResponseWriter, r *http.Request, p string) {
	q := r.URL.Query()
	f.mu.Lock()
	defer f.mu.Unlock()
	seg := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case r.Method == "GET" && p == "/cluster":
		fn := []string{"NDFS"}
		if f.multicluster {
			fn = []string{"MULTICLUSTER"}
		}
		writeJSON(w, 200, map[string]interface{}{"name": "fake-cluster", "uuid": "cl-uuid", "cluster_uuid": "cl-uuid", "version": "6.5.2",
			"full_version": "el7.3-release-fraser-6.5.2-stable", "hypervisor_types": f.hypervisors, "cluster_functions": fn,
			"is_registered_to_pc": true, "cluster_external_ipaddress": "192.0.2.10", "num_nodes": 3,
			"cluster_external_data_services_ipaddress": f.dsip, "is_upgrade_in_progress": f.upgrading, "segmented_iscsi_data_services_ipaddress": f.segIP,
			"id": f.clusterID(), "cluster_incarnation_id": fakeIncarnation})
	case r.Method == "GET" && p == "/vms":
		off, _ := strconv.Atoi(q.Get("offset"))
		length, _ := strconv.Atoi(q.Get("length"))
		if length <= 0 {
			length = len(f.order)
		}
		var ents []map[string]interface{}
		for i := off; i < len(f.order) && i < off+length; i++ {
			ents = append(ents, f.vmJSON(f.vms[f.order[i]], q.Get("include_vm_disk_config") == "true", q.Get("include_vm_nic_config") == "true", nil))
		}
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(f.order)), "entities": ents})
	case r.Method == "GET" && len(seg) == 2 && seg[0] == "vms":
		vm := f.vms[seg[1]]
		if vm == nil {
			v2err(w, 404, "VM "+seg[1]+" does not exist")
			return
		}
		writeJSON(w, 200, f.vmJSON(vm, q.Get("include_vm_disk_config") == "true", q.Get("include_vm_nic_config") == "true", nil))
	case r.Method == "GET" && p == "/storage_containers":
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(f.containers)), "entities": f.containers})
	case r.Method == "POST" && p == "/vms":
		var body map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			v2err(w, 400, "bad VM spec")
			return
		}
		f.vmCreates = append(f.vmCreates, body)
		if _, ok := body["boot"]; ok && f.bootRefused {
			v2err(w, 400, "Invalid boot device configuration")
			return
		}
		name, _ := body["name"].(string)
		desc, _ := body["description"].(string)
		vm := &fVM{uuid: fid(), name: name, power: "off", desc: desc, vcpus: 2, cores: 1, mem: 4096, created: body}
		f.vms[vm.uuid] = vm
		f.order = append(f.order, vm.uuid)
		writeJSON(w, 201, map[string]interface{}{"task_uuid": f.newTask("kVmCreate", "", false, map[string]interface{}{"entity_id": vm.uuid, "entity_type": "kVM"})})
	case r.Method == "DELETE" && len(seg) == 2 && seg[0] == "vms":
		if f.vms[seg[1]] == nil {
			v2err(w, 404, "VM "+seg[1]+" does not exist")
			return
		}
		delete(f.vms, seg[1])
		for i, id := range f.order {
			if id == seg[1] {
				f.order = append(f.order[:i:i], f.order[i+1:]...)
				break
			}
		}
		writeJSON(w, 200, map[string]interface{}{"task_uuid": f.newTask("kVmDelete", "", false)})
	case r.Method == "GET" && p == "/networks":
		var ents []map[string]interface{}
		for id, n := range f.networks {
			ents = append(ents, map[string]interface{}{"uuid": id, "name": n, "vlan_id": 10, "logical_timestamp": 1})
		}
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(ents)), "entities": ents})
	case r.Method == "GET" && p == "/volume_groups":
		ents := append([]map[string]interface{}{}, f.vgs...)
		for _, vg := range f.vgroups {
			ents = append(ents, vgJSON(vg))
		}
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(ents)), "entities": ents})
	case r.Method == "GET" && p == "/hosts":
		var ents []map[string]interface{}
		for i, ip := range []string{"192.0.2.21", "192.0.2.23", "192.0.2.24"} {
			ents = append(ents, map[string]interface{}{"name": fmt.Sprintf("node-%d", i+1), "service_vmexternal_ip": ip})
		}
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(ents)), "entities": ents})
	case seg[0] == "protection_domains":
		f.pdCall(w, r, seg)
	case seg[0] == "vms" && len(seg) >= 3 && seg[2] == "nics" && f.vms[seg[1]] != nil:
		vm := f.vms[seg[1]]
		if r.Method == "GET" && len(seg) == 3 {
			ents := []map[string]interface{}{}
			for i, n := range vm.nics {
				ents = append(ents, n.json(i))
			}
			writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(ents)), "entities": ents})
			return
		}
		var body struct {
			ID   string                 `json:"nic_id"`
			Spec map[string]interface{} `json:"nic_spec"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		for i := range vm.nics {
			n := &vm.nics[i]
			if r.Method != "PUT" || len(seg) != 4 || n.mac != seg[3] || body.ID != n.mac {
				continue
			}
			if n.stuck != "" {
				writeJSON(w, 200, map[string]string{"task_uuid": f.newTask("VmNicUpdate", n.stuck, false)})
				return
			}
			on, ok := body.Spec["is_connected"].(bool)
			want := n.json(i)
			want["is_connected"] = on
			if !ok || fmt.Sprint(want) != fmt.Sprint(body.Spec) {
				v2err(w, 400, fmt.Sprintf("injected: the card is changed in more than its connection: %v", body.Spec))
				return
			}
			n.off = !on
			writeJSON(w, 200, map[string]string{"task_uuid": f.newTask("VmNicUpdate", "", false)})
			return
		}
		v2err(w, 404, "no such card")
	case r.Method == "POST" && len(seg) == 3 && seg[0] == "vms" && seg[2] == "set_power_state":
		vm := f.vms[seg[1]]
		if vm == nil {
			v2err(w, 404, "VM "+seg[1]+" does not exist")
			return
		}
		var body struct {
			Transition string `json:"transition"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.powerCalls = append(f.powerCalls, body.Transition)
		switch body.Transition {
		case "ACPI_SHUTDOWN":
			if !f.ignoreACPI {
				vm.power = "off"
			}
		case "OFF":
			vm.power = "off"
		case "ON":
			vm.power = "on"
		default:
			v2err(w, 400, "bad transition "+body.Transition)
			return
		}
		writeJSON(w, 200, map[string]string{"task_uuid": f.newTask("power", "", false)})
	case r.Method == "POST" && p == "/snapshots":
		var body struct {
			Specs []struct {
				VM   string `json:"vm_uuid"`
				Name string `json:"snapshot_name"`
				UUID string `json:"uuid"`
			} `json:"snapshot_specs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Specs) != 1 {
			v2err(w, 400, "bad snapshot spec")
			return
		}
		sp := body.Specs[0]
		vm := f.vms[sp.VM]
		if vm == nil {
			v2err(w, 404, "VM does not exist")
			return
		}
		id := sp.UUID
		if id == "" {
			id = fid()
		}
		if f.snapTaskFail == "" {
			sn := &fSnap{uuid: id, name: sp.Name, group: fid(), vm: vm.uuid, disks: map[string][]byte{}, live: map[string]string{}}
			ids := map[*fDisk]string{}
			for _, d := range vm.disks {
				if d.cdrom {
					continue
				}
				cid := fid()
				ids[d] = cid
				sn.disks[cid] = append([]byte(nil), d.data...)
				sn.live[d.vmdisk] = cid
			}
			sn.spec = f.vmJSON(vm, true, true, ids)
			switch f.snapShape {
			case "vm_disks", "clone":
				l, _ := sn.spec["vm_disk_info"].([]map[string]interface{})
				delete(sn.spec, "vm_disk_info")
				if f.snapShape == "clone" {
					for _, e := range l {
						e["vm_disk_clone"] = map[string]interface{}{"disk_address": e["disk_address"], "minimum_size": e["size"]}
						delete(e, "disk_address")
						delete(e, "size")
					}
				}
				sn.spec["vm_disks"] = l
			case "real":
				// As a real cluster sent it (2026-12-09): vm_disks, address
				// with bus/index only, the live vmdisk and the container
				// under vm_disk_clone, no size, no ndfs_filepath.
				l, _ := sn.spec["vm_disk_info"].([]map[string]interface{})
				delete(sn.spec, "vm_disk_info")
				for i, e := range l {
					d := vm.disks[i]
					for k := range e {
						if k != "is_cdrom" {
							delete(e, k)
						}
					}
					if !d.cdrom {
						delete(e, "is_cdrom")
					}
					e["disk_address"] = map[string]interface{}{"device_bus": d.bus, "device_index": d.index}
					e["vm_disk_clone"] = map[string]interface{}{"disk_address": map[string]interface{}{"vmdisk_uuid": d.vmdisk}, "storage_container_uuid": "ctr-1"}
				}
				sn.spec["vm_disks"] = l
			case "none":
				delete(sn.spec, "vm_disk_info")
			case "nobus", "byvmdisk":
				// The snapshot's own copy named by vmdisk only; where it
				// came from in source_disk_address (bus/index, or only the
				// live vmdisk).
				l, _ := sn.spec["vm_disk_info"].([]map[string]interface{})
				for i, e := range l {
					a, _ := e["disk_address"].(map[string]interface{})
					d := vm.disks[i]
					src := map[string]interface{}{"vmdisk_uuid": d.vmdisk, "is_cdrom": d.cdrom}
					if f.snapShape == "nobus" {
						src["device_bus"], src["device_index"] = d.bus, d.index
					}
					e["source_disk_address"] = src
					delete(a, "device_bus")
					delete(a, "device_index")
				}
			}
			f.snaps[id] = sn
		}
		writeJSON(w, 200, map[string]interface{}{"task_uuid": f.newTask("kSnapshotCreate", f.snapTaskFail, f.snapTaskNever,
			map[string]interface{}{"entity_id": id, "entity_type": "SNAPSHOT"})})
	case r.Method == "GET" && p == "/snapshots":
		var ents []map[string]interface{}
		for _, sn := range f.snaps {
			if v := q.Get("vm_uuid"); v != "" && v != sn.vm && !f.ignoreVMFilter {
				continue
			}
			ents = append(ents, f.snapJSON(sn))
		}
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(ents)), "entities": ents})
	case r.Method == "GET" && len(seg) == 2 && seg[0] == "snapshots":
		sn := f.snaps[seg[1]]
		if sn == nil {
			v2err(w, 404, "Snapshot "+seg[1]+" does not exist")
			return
		}
		writeJSON(w, 200, f.snapJSON(sn))
	case r.Method == "DELETE" && len(seg) == 2 && (seg[0] == "snapshots" || seg[0] == "images"):
		if st := f.deleteFail[seg[1]]; st != 0 {
			v2err(w, st, "permission denied deleting "+seg[1])
			return
		}
		if seg[0] == "snapshots" {
			if f.snaps[seg[1]] == nil {
				v2err(w, 404, "Snapshot does not exist")
				return
			}
			delete(f.snaps, seg[1])
		} else {
			if f.images[seg[1]] == nil {
				v2err(w, 404, "Image does not exist")
				return
			}
			delete(f.images, seg[1])
		}
		writeJSON(w, 200, map[string]interface{}{"task_uuid": f.newTask("kDelete", "", false)})
	case r.Method == "POST" && p == "/volume_groups":
		var body struct {
			UUID, Name, Description string
			Disks                   []struct {
				Index int `json:"index"`
				Clone struct {
					Addr struct {
						VMDisk string `json:"vmdisk_uuid"`
						Path   string `json:"ndfs_filepath"`
					} `json:"disk_address"`
					Group     string `json:"snapshot_group_uuid"`
					Container string `json:"storage_container_uuid"`
				} `json:"clone_config"`
			} `json:"disk_list"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" || len(body.Disks) == 0 {
			v2err(w, 400, "bad volume group spec")
			return
		}
		if f.vgFail != "" {
			v2err(w, 400, f.vgFail)
			return
		}
		vg := &fVG{uuid: body.UUID, name: body.Name, desc: body.Description}
		if vg.uuid == "" {
			vg.uuid = fid()
		}
		vg.target = "volumegroup-" + vg.uuid
		vg.disks = make([][]byte, len(body.Disks))
		for _, d := range body.Disks {
			if d.Clone.Container == "" {
				v2err(w, 400, "storage_container_uuid is required to clone a snapshot vmdisk")
				return
			}
			var data []byte
			if pth := d.Clone.Addr.Path; pth != "" {
				// A protection-domain snapshot's file (seen on AOS 7.3).
				if strings.HasPrefix(pth, "/") {
					v2err(w, 400, "Invalid path for clone spec "+pth+", expected relative path from container")
					return
				}
				data = f.pdFile("/" + f.ctrName(d.Clone.Container) + "/" + pth)
				if data == nil {
					v2err(w, 400, "File "+pth+" not found in container "+d.Clone.Container)
					return
				}
				vg.disks[d.Index] = append([]byte(nil), data...)
				continue
			}
			for _, sn := range f.snaps {
				if sn.group != d.Clone.Group {
					continue
				}
				if cid, ok := sn.live[d.Clone.Addr.VMDisk]; ok {
					data = sn.disks[cid]
				} else if x, ok := sn.disks[d.Clone.Addr.VMDisk]; ok {
					data = x
				}
			}
			if data == nil || d.Index < 0 || d.Index >= len(body.Disks) {
				v2err(w, 400, "vmdisk "+d.Clone.Addr.VMDisk+" not found in snapshot group "+d.Clone.Group)
				return
			}
			vg.disks[d.Index] = data
		}
		f.vgroups[vg.uuid] = vg
		writeJSON(w, 200, map[string]interface{}{"task_uuid": f.newTask("kVolumeGroupCreate", "", false,
			map[string]interface{}{"entity_id": vg.uuid, "entity_type": "VOLUME_GROUP"})})
	case r.Method == "GET" && len(seg) == 2 && seg[0] == "volume_groups":
		vg := f.vgroups[seg[1]]
		if vg == nil {
			// As a real AOS 7.3.0.6 answered for a deleted one.
			v2err(w, 422, "Some VGs were not found: ["+seg[1]+"]; error code 2900")
			return
		}
		writeJSON(w, 200, vgJSON(vg))
	case r.Method == "POST" && len(seg) == 3 && seg[0] == "volume_groups" && (seg[2] == "open" || seg[2] == "close"):
		vg := f.vgroups[seg[1]]
		if vg == nil {
			v2err(w, 404, "Volume group does not exist")
			return
		}
		var body struct {
			Client struct {
				Addr string `json:"client_address"`
			} `json:"iscsi_client"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if seg[2] == "open" {
			vg.attached = append(vg.attached, body.Client.Addr)
			if f.onVGOpen != nil {
				f.onVGOpen(vg)
			}
		} else {
			var keep []string
			for _, a := range vg.attached {
				if a != body.Client.Addr {
					keep = append(keep, a)
				}
			}
			vg.attached = keep
		}
		writeJSON(w, 200, map[string]interface{}{"value": true})
	case r.Method == "DELETE" && len(seg) == 2 && seg[0] == "volume_groups":
		vg := f.vgroups[seg[1]]
		if vg == nil {
			v2err(w, 404, "Volume group does not exist")
			return
		}
		if len(vg.attached) > 0 {
			v2err(w, 400, "Volume group is attached to iSCSI clients "+strings.Join(vg.attached, ", "))
			return
		}
		delete(f.vgroups, seg[1])
		writeJSON(w, 200, map[string]interface{}{"task_uuid": f.newTask("kVolumeGroupDelete", "", false)})
	case r.Method == "POST" && p == "/images":
		var body struct {
			UUID, Name, Annotation string
			Type                   string `json:"image_type"`
			Clone                  *struct {
				Addr struct {
					VMDisk string `json:"vmdisk_uuid"`
				} `json:"disk_address"`
				Group     string `json:"snapshot_group_uuid"`
				Container string `json:"storage_container_uuid"`
			} `json:"vm_disk_clone_spec"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body.Clone == nil && body.Type == "ISO_IMAGE" {
			if f.v2ISOFail {
				v2err(w, 400, "image_import_spec or vm_disk_clone_spec is required")
				return
			}
			id := body.UUID
			if id == "" {
				id = fid()
			}
			f.images[id] = &fImage{uuid: id, name: body.Name, annotation: body.Annotation, iso: true}
			writeJSON(w, 201, map[string]interface{}{"task_uuid": f.newTask("kImageCreate", "", false, map[string]interface{}{"entity_id": id, "entity_type": "kImage"})})
			return
		}
		if body.Clone == nil || body.Type != "DISK_IMAGE" {
			v2err(w, 400, "bad image spec")
			return
		}
		if body.Clone.Container == "" { // required by the v2.0 spec for a snapshot vmdisk
			v2err(w, 400, "storage_container_uuid is required to clone a snapshot vmdisk")
			return
		}
		var data []byte
		for _, sn := range f.snaps {
			if d, ok := sn.disks[body.Clone.Addr.VMDisk]; ok && (body.Clone.Group == "" || body.Clone.Group == sn.group) {
				data = d
			}
			// A live vmdisk named with the snapshot's group: its frozen copy.
			if cid, ok := sn.live[body.Clone.Addr.VMDisk]; ok && body.Clone.Group == sn.group {
				data = sn.disks[cid]
			}
		}
		if data == nil {
			v2err(w, 400, "vmdisk "+body.Clone.Addr.VMDisk+" not found in snapshot group "+body.Clone.Group)
			return
		}
		id := body.UUID
		if id == "" {
			id = fid()
		}
		if f.imageTaskFail == "" {
			f.images[id] = &fImage{uuid: id, name: body.Name, annotation: body.Annotation, data: data}
		}
		writeJSON(w, 200, map[string]interface{}{"task_uuid": f.newTask("kImageCreate", f.imageTaskFail, f.imageTaskNever,
			map[string]interface{}{"entity_id": id, "entity_type": "IMAGE"})})
	case r.Method == "GET" && p == "/images":
		var ents []map[string]interface{}
		for _, im := range f.images {
			ents = append(ents, f.imageJSON(im, q.Get("include_vm_disk_sizes") == "true"))
		}
		writeJSON(w, 200, map[string]interface{}{"metadata": meta(len(ents)), "entities": ents})
	case r.Method == "GET" && len(seg) == 2 && seg[0] == "images":
		im := f.images[seg[1]]
		if im == nil {
			v2err(w, 404, "Image does not exist")
			return
		}
		writeJSON(w, 200, f.imageJSON(im, q.Get("include_vm_disk_sizes") == "true"))
	case r.Method == "GET" && len(seg) == 2 && seg[0] == "tasks":
		t := f.tasks[seg[1]]
		if t == nil {
			v2err(w, 404, "Task does not exist")
			return
		}
		st, pct := "RUNNING", 50
		m := map[string]interface{}{"uuid": seg[1], "operation_type": t.op, "entity_list": t.entities, "create_time_usecs": 1}
		switch {
		case t.never:
		case t.polls > 0:
			t.polls--
		case t.fail != "":
			st, pct = "FAILED", 100
			m["message"] = t.fail
			m["meta_response"] = map[string]interface{}{"error_code": 7, "error_detail": "detail: " + t.fail}
		default:
			st, pct = "SUCCEEDED", 100
		}
		m["progress_status"], m["percentage_complete"] = st, pct
		writeJSON(w, 200, m)
	default:
		v2err(w, 404, "no such fake call "+r.Method+" "+p)
	}
}

func (f *fake) snapJSON(sn *fSnap) map[string]interface{} {
	m := map[string]interface{}{"uuid": sn.uuid, "snapshot_name": sn.name, "group_uuid": sn.group, "deleted": false,
		"created_time": time.Now().UnixNano() / 1000, "logical_timestamp": 1, "vm_create_spec": sn.spec}
	if f.noGroup {
		delete(m, "group_uuid")
	}
	return m
}

func orDesc(vm *fVM) string {
	if vm.desc != "" {
		return vm.desc
	}
	return "fake " + vm.name
}

func (f *fake) imageJSON(im *fImage, sizes bool) map[string]interface{} {
	m := map[string]interface{}{"uuid": im.uuid, "name": im.name, "annotation": im.annotation, "image_type": "DISK_IMAGE",
		"image_state": "ACTIVE", "deleted": false, "vm_disk_id": "vd-" + im.uuid, "storage_container_uuid": "ctr-1", "logical_timestamp": 1}
	if im.iso {
		m["image_type"] = "ISO_IMAGE"
		if !im.uploaded {
			m["image_state"] = "INACTIVE"
			delete(m, "vm_disk_id")
		}
	}
	if sizes {
		m["vm_disk_size"] = len(im.data)
	}
	return m
}

func v3err(w http.ResponseWriter, status int, reason, msg string) {
	writeJSON(w, status, map[string]interface{}{"api_version": "3.1", "code": status, "kind": "image", "state": "ERROR",
		"message_list": []map[string]interface{}{{"message": msg, "reason": reason}}})
}

func (f *fake) v3(w http.ResponseWriter, r *http.Request, p string) {
	seg := strings.Split(strings.Trim(p, "/"), "/")
	if r.Method == "POST" && p == "/data/changed_regions" {
		f.changedRegions(w, r)
		return
	}
	if seg[0] == "vm_snapshots" {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.vmSnapCall(w, r, seg)
		return
	}
	if r.Method == "PUT" && len(seg) == 3 && seg[0] == "images" && seg[2] == "file" {
		f.upload(w, r, seg[1], "v3")
		return
	}
	if r.Method == "GET" && len(seg) == 2 && seg[0] == "vms" {
		f.mu.Lock()
		body, ok := f.v3VMs[seg[1]]
		f.mu.Unlock()
		if ok {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(body))
			return
		}
	}
	if !(r.Method == "GET" && len(seg) == 3 && seg[0] == "images" && seg[2] == "file") {
		v3err(w, 404, "ENTITY_NOT_FOUND", "no such fake call")
		return
	}
	f.mu.Lock()
	im := f.images[seg[1]]
	var data []byte
	if im != nil {
		data = im.data
	}
	ignore := f.ignoreRange || (f.ignoreRangeAt > 0 && f.ranged >= f.ignoreRangeAt)
	fail := f.fileFail
	noLen := f.noLength
	f.mu.Unlock()
	if im == nil {
		v3err(w, 404, "ENTITY_NOT_FOUND", "image "+seg[1]+" not found")
		return
	}
	rng := r.Header.Get("Range")
	if rng == "" || ignore {
		f.mu.Lock()
		f.streamGETs++
		f.mu.Unlock()
		if fail != nil {
			if st := fail(0); st != 0 {
				v3err(w, st, "INTERNAL_ERROR", "injected read failure")
				return
			}
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if !noLen {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		}
		w.WriteHeader(200)
		// Write in pieces so a cancelled client really stops it.
		for off := 0; off < len(data); off += 256 << 10 {
			end := off + 256<<10
			if end > len(data) {
				end = len(data)
			}
			if _, err := w.Write(data[off:end]); err != nil {
				return
			}
			if fl, ok := w.(http.Flusher); ok && noLen {
				fl.Flush()
			}
		}
		return
	}
	var a, b int64
	if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &a, &b); err != nil || a < 0 || b < a || a >= int64(len(data)) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
		v3err(w, 416, "RANGE_NOT_SATISFIABLE", "bad range "+rng)
		return
	}
	if fail != nil {
		if st := fail(a); st != 0 {
			v3err(w, st, "INTERNAL_ERROR", "injected read failure")
			return
		}
	}
	if b >= int64(len(data)) {
		b = int64(len(data)) - 1
	}
	f.mu.Lock()
	f.ranged++
	f.rangeGETs++
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, len(data)))
	w.Header().Set("Content-Length", strconv.FormatInt(b-a+1, 10))
	w.WriteHeader(206)
	w.Write(data[a : b+1])
}

// snapDiskData finds the frozen data of a snapshot disk by its file path
// (ndfs_filepath in the snapshot's vm_create_spec).
func (f *fake) snapDiskData(path string) ([]byte, bool) {
	if d := f.pdFile(path); d != nil {
		return d, true
	}
	for _, sn := range f.snaps {
		for id, d := range sn.disks {
			if "/default-container/.acropolis/vmdisk/"+id == path {
				return d, true
			}
		}
	}
	return nil, false
}

// crtSilent: a changed-regions question that gets no answer.
const crtSilent = -1

// changedRegions answers POST v3/data/changed_regions in the shape of the
// Nutanix documentation (Changed Regions Tracking): request
// snapshot_file_path, reference_snapshot_file_path, start_offset,
// end_offset; answer region_list (offset, length, region_type REGULAR or
// ZEROED), next_offset while more follows, file_size. Not compared with a
// real cluster.
func (f *fake) changedRegions(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Snap  string `json:"snapshot_file_path"`
		Ref   string `json:"reference_snapshot_file_path"`
		Start int64  `json:"start_offset"`
		End   *int64 `json:"end_offset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Snap == "" {
		v3err(w, 400, "INVALID_REQUEST", "bad changed regions request")
		return
	}
	f.mu.Lock()
	hook := f.crtHook
	f.mu.Unlock()
	if hook != nil {
		end := int64(1) << 62
		if req.End != nil {
			end = *req.End
		}
		switch st := hook(req.Start, end); st {
		case 0:
		case crtSilent:
			<-r.Context().Done()
			return
		default:
			v3err(w, st, "INTERNAL_ERROR", "Prism is not ready")
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.crtCalls++
	if f.isLivePath(req.Snap) || f.isLivePath(req.Ref) {
		writeJSON(w, 400, map[string]interface{}{"api_version": "3.1", "code": 400, "state": "ERROR",
			"message_list": []map[string]interface{}{{"message": "Snapshot file pathname " + req.Snap + " is not valid", "reason": "kInvalidValue"}}})
		return
	}
	cur, ok := f.snapDiskData(req.Snap)
	if !ok {
		v3err(w, 404, "ENTITY_NOT_FOUND", "snapshot file "+req.Snap+" not found")
		return
	}
	var ref []byte
	if req.Ref != "" {
		if ref, ok = f.snapDiskData(req.Ref); !ok {
			v3err(w, 404, "ENTITY_NOT_FOUND", "reference snapshot file "+req.Ref+" not found")
			return
		}
	}
	size := int64(len(cur))
	end := size
	if req.End != nil && *req.End < end && !f.crtNoEnd {
		end = *req.End
	}
	if f.crtPage > 0 && req.Start+f.crtPage < end {
		end = req.Start + f.crtPage
	}
	bs := int64(f.crtBlock)
	if bs <= 0 {
		bs = 64 << 10
	}
	isZero := func(b []byte) bool {
		for _, x := range b {
			if x != 0 {
				return false
			}
		}
		return true
	}
	regions := []map[string]interface{}{}
	from, to := req.Start, end
	if f.crtByStart {
		from, to = 0, size
	}
	for off := from; off < to; off += bs {
		n := bs
		if off+n > to {
			n = to - off
		}
		c := cur[off : off+n]
		var o []byte
		if off < int64(len(ref)) {
			e := off + n
			if e > int64(len(ref)) {
				e = int64(len(ref))
			}
			o = ref[off:e]
		}
		if string(c) == string(o) || req.Ref == "" && isZero(c) {
			// With no reference: the regions that hold data (a block of
			// zeros stands for one never written here).
			continue
		}
		typ := "REGULAR"
		if isZero(c) {
			typ = "ZEROED"
		}
		if l := len(regions); l > 0 {
			last := regions[l-1]
			if last["region_type"] == typ && last["offset"].(int64)+last["length"].(int64) == off {
				last["length"] = last["length"].(int64) + n
				continue
			}
		}
		regions = append(regions, map[string]interface{}{"offset": off, "length": n, "region_type": typ})
	}
	if f.crtByStart {
		all := regions
		regions = []map[string]interface{}{}
		for _, r := range all {
			if off := r["offset"].(int64); off >= req.Start && off < end {
				regions = append(regions, r)
			}
		}
	}
	if f.crtFault > 0 && len(regions) > f.crtFault {
		var some []map[string]interface{}
		for i := 0; i < len(regions); i += 2 {
			some = append(some, regions[i])
		}
		regions = some
	}
	ans := map[string]interface{}{"region_list": regions, "file_size": size}
	if end < size && (req.End == nil || end < *req.End) {
		ans["next_offset"] = end
	}
	if f.crtEdit != nil {
		f.crtEdit(ans)
	}
	writeJSON(w, 200, ans)
}

// ---------------------------------------------------------------------------
// Test VMs

func randData(n int, seed int64) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

// mbrBoot makes the first sector look like a bootable MBR.
func mbrBoot(b []byte) {
	for i := 0; i < 512; i++ {
		b[i] = 0
	}
	b[446] = 0x80
	b[446+4] = 0x83
	b[510], b[511] = 0x55, 0xaa
}

const (
	legacyUUID = "6a1b2c3d-1111-4222-8333-444455556666"
	uefiUUID   = "7b2c3d4e-aaaa-4bbb-8ccc-ddddeeeeffff"
	netProd    = "11111111-2222-4333-8444-555555555555"
	netBackup  = "22222222-3333-4444-8555-666666666666"
)

// legacyVM: BIOS, boot disk configured as sata.0 (listed after scsi.0), a
// CD-ROM and two NICs.
func legacyVM() *fVM {
	d0 := randData(12<<20+4096, 1) // scsi.0: not a multiple of the read chunk
	d1 := randData(3<<20, 2)       // sata.0: the boot disk
	mbrBoot(d1)
	return &fVM{uuid: legacyUUID, name: "web01", power: "on", vcpus: 2, cores: 2, mem: 4096, guest: "Windows Server 2019",
		bootBus: "sata", bootIdx: 0,
		disks: []*fDisk{
			{bus: "ide", index: 0, vmdisk: "cd-0001", cdrom: true},
			{bus: "scsi", index: 0, vmdisk: "vd-scsi-0", data: d0},
			{bus: "sata", index: 0, vmdisk: "vd-sata-0", data: d1},
		},
		nics: []fNIC{{mac: "50:6B:8D:AA:BB:01", net: netProd, ip: "192.0.2.31"}, {mac: "50:6b:8d:aa:bb:02", net: netBackup}}}
}

// uefiVM: UEFI with Secure Boot, no boot disk in the config, disks given in
// odd order and upper-case bus names, a volume-group disk and a GPU.
func uefiVM() *fVM {
	return &fVM{uuid: uefiUUID, name: "db01", power: "OFF", vcpus: 4, cores: 1, mem: 8192, uefi: true, secure: true, gpu: true,
		disks: []*fDisk{
			{bus: "PCI", index: 0, vmdisk: "vd-pci-0", data: randData(1<<20, 3)},
			{bus: "SCSI", index: 1, vmdisk: "vd-scsi-1", data: randData(2<<20, 4)},
			{bus: "SCSI", index: 0, vmdisk: "vd-scsi-0b", data: randData(2<<20, 5)},
			{bus: "IDE", index: 0, vmdisk: "cd-2", cdrom: true},
			{bus: "SCSI", index: 2, vmdisk: "vd-vg-0", vg: "vg-uuid-1", data: randData(1<<20, 6)},
		},
		nics: []fNIC{{mac: "50:6b:8d:00:00:09", net: "33333333-0000-4000-8000-000000000000"}}}
}

func vgJSON(vg *fVG) map[string]interface{} {
	var dl []map[string]interface{}
	for i, d := range vg.disks {
		dl = append(dl, map[string]interface{}{"index": i, "vmdisk_uuid": fmt.Sprintf("vgd-%s-%d", vg.uuid, i), "vmdisk_size_bytes": len(d),
			"vmdisk_path": fmt.Sprintf("/default-container/.stargate/castor/vgdisk/vgd-%s-%d", vg.uuid, i)})
	}
	m := map[string]interface{}{"uuid": vg.uuid, "name": vg.name, "description": vg.desc, "iscsi_target": vg.target, "disk_list": dl, "is_shared": false}
	var al []map[string]interface{}
	for _, a := range vg.attached {
		al = append(al, map[string]interface{}{"client_uuid": "cl-" + a, "iscsi_initiator_name": a})
	}
	if al != nil {
		m["attachment_list"] = al
	}
	return m
}

// v08 answers the v0.8 image calls a collector image is made with.
func (f *fake) v08(w http.ResponseWriter, r *http.Request, p string) {
	seg := strings.Split(strings.Trim(p, "/"), "/")
	f.mu.Lock()
	no := f.noV08
	f.mu.Unlock()
	if no {
		http.NotFound(w, r)
		return
	}
	switch {
	case r.Method == "POST" && p == "/images":
		var body struct {
			Name, Annotation string
			Type             string `json:"imageType"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Type != "ISO_IMAGE" {
			v2err(w, 400, "bad v0.8 image spec")
			return
		}
		f.mu.Lock()
		id := fid()
		f.images[id] = &fImage{uuid: id, name: body.Name, annotation: body.Annotation, iso: true}
		task := f.newTask("kImageCreate", "", false, map[string]interface{}{"entity_id": id, "entity_type": "kImage"})
		f.mu.Unlock()
		writeJSON(w, 200, map[string]interface{}{"taskUuid": task})
	case r.Method == "PUT" && len(seg) == 3 && seg[0] == "images" && seg[2] == "upload":
		f.upload(w, r, seg[1], "v0.8")
	default:
		v2err(w, 404, "no such fake v0.8 call "+r.Method+" "+p)
	}
}

// upload fills an ISO image with the request body.
func (f *fake) upload(w http.ResponseWriter, r *http.Request, id, via string) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		v2err(w, 400, "reading the upload: "+err.Error())
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	im := f.images[id]
	if im == nil {
		v2err(w, 404, "Image "+id+" does not exist")
		return
	}
	if r.ContentLength != int64(len(b)) || r.Header.Get("Content-Type") != "application/octet-stream" {
		v2err(w, 400, "bad upload framing")
		return
	}
	ct := r.Header.Get("X-Nutanix-Destination-Container")
	if via == "v0.8" && ct == "" {
		v2err(w, 400, "X-Nutanix-Destination-Container is required")
		return
	}
	f.uploadHdr, f.uploadVia = r.Header.Clone(), via
	im.data, im.uploaded, im.container = b, true, ct
	if via == "v3" {
		w.WriteHeader(202)
		return
	}
	writeJSON(w, 200, map[string]interface{}{"taskUuid": f.newTask("kImageUpload", "", false)})
}
