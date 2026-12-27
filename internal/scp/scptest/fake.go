// Package scptest is a fake SCP 6.12 for tests outside package scp (the
// manager's hand-over at the cutover). It answers like the real one did
// in build/scp/observed.md, in the shapes of internal/scp's own fake
// (fake_test.go, which stays for the package's own tests): AK/SK
// signatures checked by recomputing them, lists in pages from 0, tasks that
// go doing -> finish/failure, an allocation refused when the tenant's quota
// cannot hold the VM (and the card detached when it can), an edit that
// sets group and cards (and ejects the CD, as the real one did).
//
// It adds what the manager's tests need: VMs made on HCI appear by
// AddServer, can stay invisible for a number of lists (SCP needs a moment
// to see a VM made on HCI), and allocations can be made to fail.
package scptest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The fake's fixed data.
const (
	PoolA, PoolB, PoolV = "az-0000-a", "az-0000-b", "az-0000-v"
	ClusterAIP          = "192.0.2.11" // the HCI behind PoolA
	ClusterBIP          = "192.0.2.12"
	AdminID             = "proj00000000000000000000000admin"
	Tenant1             = "proj000000000000000000000tenant1" // "tenant-one": PoolA and PoolB
	Tenant2             = "proj000000000000000000000tenant2" // "tenant-two": no pool
	TagFast             = "11111111-1111-1111-1111-111111111111"
	AccessKey           = "0123456789abcdef0123456789abcdef"
	SecretKey           = "fedcba9876543210fedcba9876543210"
)

// Busy500 and LogLost are SCP 6.12's words for an order it was too busy to
// answer (HTTP 500; it may be under way), and for the end of a task whose record
// it no longer finds (failed; it may have been carried out): 2026-12-25.
const (
	Busy500 = "Service is unavailable, possibly because system is busy. Please reload the page and try again."
	LogLost = "任务日志未找到，请确认查询的任务ID是否正确！"
)

// TB is the part of testing.TB the fake uses.
type TB interface {
	Errorf(format string, args ...interface{})
	Cleanup(func())
}

// Fake is a running fake SCP.
type Fake struct {
	// Lose, when set, says what happens to one call: "" (answered), "cut"
	// (the line drops before SCP has it), "502" (a server in front of SCP
	// answers for it), "500" (SCP's own error, as 6.12 was seen giving it),
	// "done-cut", "done-502" and "done-500" (SCP does it, the answer is
	// lost), "late" and "done-late" (HTTP 403 "Request timed out", as 6.12 was
	// seen giving it), "403" (SCP's own no), "later" (its no while something else
	// is under way on the VM), "500:" or "400:" and a text (its no, with that code), "not-begun" (a
	// task's id, and nothing after it: LogLost for the task, and no change).
	Lose func(method, path string) string
	// Under, when set, is called with every call before it is answered, without the
	// stand-in's lock: a test sees there what is under way at the same time.
	Under func(method, path string)
	// OtherImageFiles: the files of distributed images are not where
	// scp.ImagePath says (a CD drive then takes an image only by id).
	OtherImageFiles bool
	// NoPolicyList: an SCP without the storage policy list (before 6.9.0).
	NoPolicyList bool
	// NoToolsISO: HCI's tools ISO is not at scp.ToolsISO either.
	NoToolsISO bool
	// ISOWording612: a file that is not there is refused in the words of
	// SCP 6.12.0 (seen on a real one, 2026-12-05), which do not say
	// "image": "The ISO file does not exist. Please check the CD/DVD
	// configuration of the VM and try again."
	ISOWording612 bool
	// FailCreate: the task of every VM made from a configuration ends
	// with this text. FailDelete: every delete of a VM is refused with it.
	FailCreate, FailDelete string
	// RefuseModel: an edit that sets a network card to this model is
	// refused (the SCP route sets the model at the switch to disk).
	RefuseModel string
	// PlaceAlone: SCP takes no other group and no other network in the edit that switches a
	// VM to its own disk (not seen of any version).
	PlaceAlone bool
	// ToolsFirst: SCP takes no VirtIO disks for a Windows VM without tools in an edit either,
	// also when it has them (not seen of any version).
	ToolsFirst bool
	// RefuseGroups: an edit that puts a VM into a group is refused.
	RefuseGroups bool
	// RefuseIP: an edit that gives a network card this address is refused.
	RefuseIP string
	// OldDisks: an SCP that refuses the disks' allocation (format_type).
	// KeepRefused: it keeps an empty VM of every creation it refused.
	OldDisks, KeepRefused bool
	// RefuseUUID: it makes no VM with a hardware id that somebody chose. DropUUID: a
	// change of the VM takes that from it.
	RefuseUUID, DropUUID bool
	// Hosts: the nodes, as SCP lists them; none unless a test sets them.
	Hosts []map[string]interface{}
	// FailCores: an edit of a VM's cores is refused with this text. A number that is
	// neither 1 nor even is always refused (OddCores).
	FailCores string
	// FailStops: the next N power-offs are refused the way SCP 6.12.0 did
	// on the lab (HTTP 500, a Python exception as text, no task).
	// StopsAnyway: such a refused power-off still powers the VM off.
	FailStops   int
	StopsAnyway bool
	// Moves: SCP moves the VM to another node, and is through with it when its record has
	// been read so many times. Until then the record says "migrate", and a power-off ends
	// with a refusal (the lab, 2026-12-27).
	Moves int
	// GoneISO: an image that is gone from the storage. The start of a VM with it in a
	// CD drive is refused, each time and without a word why (the lab, 2026-12-26).
	GoneISO string
	// SlowStart: the status a VM shows from the order to start it until Start
	// ("": it runs at once). Another order is refused meanwhile. What a real
	// SCP shows and says then has not been seen.
	SlowStart string
	// Chokes: an order with this word in its body is not carried out, and is
	// answered with an error of SCP's own as FailStops is.
	Chokes string
	// OpenTasks is SCP's list of tasks: status, begin_time.
	OpenTasks []map[string]string
	// TasksStay: SCP carries out its orders and leaves their tasks on "waiting"
	// for good, as SCP 6.12 was seen doing (2026-12-25). A failed one fails.
	TasksStay bool
	// TaskSays: what SCP says of a task that it has carried out, instead of
	// "finish": a status and a text. "500": it cannot show the task (HTTP 500,
	// seen on SCP 6.12, 2026-12-25). nil: the truth.
	TaskSays func() (status, desc string)
	// KeepSnaps: the next N removals of a snapshot are taken and not carried out;
	// HideSnaps: the next N lists of a VM's snapshots are empty (both seen
	// together on SCP 6.12, 2026-12-25; what TaskSays gives is said of the task).
	KeepSnaps, HideSnaps int
	// KeepCDs: the next N changes that empty a VM's CD drives leave the image in them
	// and are carried out otherwise.
	KeepCDs int
	// NotTracked: a disk whose writes are not recorded, although the VM's are.
	NotTracked string
	// VM tags (the client's tags.go; the fake follows the document, no
	// real SCP was seen doing this). TagsBare: the tag list is answered
	// as a bare list, as the document's sample, not paged. NoTagAPI: the
	// tag calls answer 404. RefuseTags: an edit that sets tags is refused
	// with this text.
	TagsBare, NoTagAPI bool
	RefuseTags         string

	t   TB
	srv *httptest.Server

	mu       sync.Mutex
	calls    []string
	seenTok  map[string]bool
	taskPoll int

	pools, clusters, projects, vpcs, subnets, switches, groups, servers []map[string]interface{}
	quota                                                               map[string]map[string]map[string]*fq
	tasks                                                               map[string]*task
	nextID                                                              int
	hidden                                                              map[string]int // name, or "id:"+id -> lists still without it
	failAlloc                                                           int
	failText                                                            string
	failPlace                                                           int
	tags                                                                []map[string]interface{}

	// the SCP route (route.go)
	images  []map[string]interface{}
	uploads int
	// imageData: the file uploaded for each image (by id).
	imageData map[string][]byte
	deleted   []string

	// the backup interface (backup.go)
	backups    map[string]*bkVM
	noBackup   bool
	ca         []byte
	transports []string
	areaWindow int64
	areaStop   *int64
	portLimit  int
	stores     []map[string]interface{} // SetDatastore
}

type fq struct {
	limit, inUse int64
	name         string
}

type task struct {
	left         int
	status, desc string
}

// New starts a fake SCP with two HCI pools, one VMware pool, the admin
// project, tenant-one (PoolA and PoolB; one VPC with one subnet and one
// classic switch in PoolA; quota 8 cores, 16384 MB, 200 GB of TagFast in
// PoolA) and tenant-two (no pool).
func New(t TB) *Fake {
	f := &Fake{t: t, seenTok: map[string]bool{}, taskPoll: 1, tasks: map[string]*task{},
		quota: map[string]map[string]map[string]*fq{}, hidden: map[string]int{}}
	f.pools = []map[string]interface{}{
		{"id": PoolA, "name": "Pool-A", "type": "hci", "status": "normal", "version": "6.12.0"},
		{"id": PoolB, "name": "Pool-B", "type": "hci", "status": "normal", "version": "6.12.0"},
		{"id": PoolV, "name": "Pool-V", "type": "vmware", "status": "normal", "version": "6.7.0"},
	}
	cl := func(id, az, name, ip string) map[string]interface{} {
		return map[string]interface{}{"id": id, "az_id": az, "name": name, "ip": ip, "type": "hci", "version": "6.12.0", "status": "normal",
			"project_ids": []string{AdminID, Tenant1},
			"cpu":         map[string]interface{}{"total_mhz": 100000.0, "used_mhz": 25000.5, "ratio": 0.25},
			"memory":      map[string]interface{}{"total_mb": 262144.0, "used_mb": 131072.0, "ratio": 0.5},
			"storage":     map[string]interface{}{"total_mb": 4000000.0, "used_mb": "1000000.5", "ratio": 0.25}}
	}
	f.clusters = []map[string]interface{}{cl("cl-a", PoolA, "cluster-a", ClusterAIP), cl("cl-b", PoolB, "cluster-b", ClusterBIP)}
	az := func(id, name, typ string) map[string]interface{} {
		return map[string]interface{}{"az_id": id, "az_name": name, "type": typ, "arch_type": "hci_x86"}
	}
	f.projects = []map[string]interface{}{
		{"id": AdminID, "name": "admin", "user_name": "admin", "enabled": 1, "role_type": "admin", "azs": []interface{}{az(PoolA, "Pool-A", "hci"), az(PoolB, "Pool-B", "hci"), az(PoolV, "Pool-V", "vmware")}},
		{"id": Tenant1, "name": "tenant-one", "user_name": "one-admin", "enabled": 1, "role_type": "tenant", "azs": []interface{}{az(PoolA, "Pool-A", "hci"), az(PoolB, "Pool-B", "hci")}},
		{"id": Tenant2, "name": "tenant-two", "user_name": "two-admin", "enabled": 1, "role_type": "tenant", "azs": []interface{}{}},
	}
	f.vpcs = []map[string]interface{}{{"id": "vpc-1", "name": "one-vpc", "project_id": Tenant1, "az_id": PoolA, "status": "active"}}
	f.subnets = []map[string]interface{}{
		{"id": "sub-wan", "name": "WAN Subnet", "vpc_id": "vpc-1", "project_id": Tenant1, "az_id": PoolA, "cidr": "172.31.0.0/24", "gateway_ip": "172.31.0.1", "enable_dhcp": 1, "is_visible": 0},
		{"id": "sub-1", "name": "one-subnet", "vpc_id": "vpc-1", "project_id": Tenant1, "az_id": PoolA, "cidr": "192.168.77.0/24", "gateway_ip": "192.168.77.1", "enable_dhcp": 1, "is_visible": 1},
	}
	f.switches = []map[string]interface{}{
		{"id": "dvs-admin", "name": "copy-net", "project_id": AdminID, "az_id": PoolA},
		{"id": "dvs-one", "name": "one-switch", "project_id": Tenant1, "az_id": PoolA},
	}
	f.groups = []map[string]interface{}{
		{"id": "grp-admin-default", "name": "Default group", "project_id": AdminID, "az_id": PoolA, "parent_id": ""},
		{"id": "grp-admin-mig", "name": "migrated", "project_id": AdminID, "az_id": PoolA, "parent_id": ""},
		{"id": "grp-one-default", "name": "Default group", "project_id": Tenant1, "az_id": PoolA, "parent_id": ""},
	}
	f.SetQuota(Tenant1, "cores", PoolA, 8, 0, "")
	f.SetQuota(Tenant1, "ram", PoolA, 16384, 0, "")
	f.SetQuota(Tenant1, "storage_tag::"+TagFast, PoolA, 204800, 0, "Fast storage")
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

// URL is the fake's address.
func (f *Fake) URL() string { return f.srv.URL }

// SetClusterUse sets what the cluster of a pool reports as used: memory
// (MB, of 262144) and CPU (MHz, of 100000).
func (f *Fake) SetClusterUse(pool string, memUsedMB, cpuUsedMHz float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, cl := range f.clusters {
		if cl["az_id"] == pool {
			cl["memory"].(map[string]interface{})["used_mb"] = memUsedMB
			cl["cpu"].(map[string]interface{})["used_mhz"] = cpuUsedMHz
		}
	}
}

// Fingerprint is the SHA-256 pin of the fake's certificate.
func (f *Fake) Fingerprint() string {
	sum := sha256.Sum256(f.srv.Certificate().Raw)
	return hex.EncodeToString(sum[:])
}

// SetQuota sets one quota row (limit -1 = unlimited).
func (f *Fake) SetQuota(project, resource, az string, limit, inUse int64, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.quota[project] == nil {
		f.quota[project] = map[string]map[string]*fq{}
	}
	if f.quota[project][resource] == nil {
		f.quota[project][resource] = map[string]*fq{}
	}
	f.quota[project][resource][az] = &fq{limit: limit, inUse: inUse, name: name}
}

// AddSwitch adds a classic switch of a project in a pool.
func (f *Fake) AddSwitch(id, name, project, pool string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.switches = append(f.switches, map[string]interface{}{"id": id, "name": name, "project_id": project, "az_id": pool})
}

// AddServer makes a VM appear as one made on the HCI of a pool does: under
// the admin project, no group, its card on the admin's classic switch,
// stopped. Its disks are on TagFast. Returns SCP's id for it.
func (f *Fake) AddServer(name, pool, mac string, cores int, memMB int64, diskMB int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := fmt.Sprintf("srv-%04d", f.nextID)
	f.servers = append(f.servers, map[string]interface{}{
		"id": id, "name": name, "az_id": pool, "project_id": AdminID, "project_name": "admin", "group_id": "", "group_name": "",
		"status": "stopped", "power_state": "off", "host_name": "<自动选择>", "cores": cores, "memory_mb": float64(memMB),
		"disks": []interface{}{map[string]interface{}{"id": "ide0", "size_mb": float64(diskMB), "storage_tag_id": TagFast}},
		"networks": []interface{}{map[string]interface{}{"vif_id": "net0", "connect": 1, "model": "virtio", "mac_address": mac,
			"vpc_id": "", "subnet_id": "", "ip_address": "", "device_id": "dvs-admin", "name": "copy-net", "network_type": "",
			// A setting an edit must send back as it is: SCP turns it off
			// when an edit leaves it out (seen on SCP 6.12).
			"jumbo_frame": 1}},
		"_cdrom": "",
	})
	return id
}

// RemoveGroup deletes a group, as a person in SCP does.
func (f *Fake) RemoveGroup(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, g := range f.groups {
		if g["id"] == id {
			f.groups = append(f.groups[:i:i], f.groups[i+1:]...)
			return
		}
	}
}

// PutISO puts the file of an image into a VM's CD drive; "" empties it.
func (f *Fake) PutISO(id, file string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.server(id); s != nil {
		s["cdroms"] = []interface{}{map[string]interface{}{"id": "ide2", "image_id": "", "location": file, "image_name": ""}}
	}
}

// SetLoad has a VM's record say what the VM does: the share of its processors
// that is busy, and its disks' writes a second.
func (f *Fake) SetLoad(name string, ratio, writes float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.servers {
		if s["name"] == name {
			s["cpu_status"] = map[string]interface{}{"total_mhz": 9600.0, "used_mhz": 9600 * ratio, "ratio": ratio}
			s["io_status"] = map[string]interface{}{"write_iops": writes, "read_iops": 3.0}
		}
	}
}

// HideFor keeps a VM out of the next n server lists that would show it.
func (f *Fake) HideFor(name string, n int) {
	f.mu.Lock()
	f.hidden[name] = n
	f.mu.Unlock()
}

// FailAllocations makes the next n allocations fail with text (as SCP's
// task does when, say, the quota changed meanwhile).
func (f *Fake) FailAllocations(n int, text string) {
	f.mu.Lock()
	f.failAlloc, f.failText = n, text
	f.mu.Unlock()
}

// ServerState is what the fake holds for a VM now.
type ServerState struct {
	ID, Project, Group, Status string
	CardNetwork                string // "vpc:<subnet>", "classic:<switch>" or "" (detached)
	MAC, IP                    string
	Jumbo                      string // the card's jumbo_frame setting
	Model                      string // the first card's model ("virtio", "e1000")
}

// Server is the state of the VM called name ("" ID: none).
func (f *Fake) Server(name string) ServerState {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.servers {
		if s["name"] != name {
			continue
		}
		st := ServerState{ID: fmt.Sprint(s["id"]), Project: fmt.Sprint(s["project_id"]), Group: fmt.Sprint(s["group_id"]), Status: fmt.Sprint(s["status"])}
		c := s["networks"].([]interface{})[0].(map[string]interface{})
		st.MAC = fmt.Sprint(c["mac_address"])
		st.Jumbo = fmt.Sprint(c["jumbo_frame"])
		st.Model = fmt.Sprint(c["model"])
		if ip, _ := c["ip_address"].(string); ip != "" {
			st.IP = ip
		}
		switch {
		case c["network_type"] == "vpc":
			st.CardNetwork = "vpc:" + fmt.Sprint(c["subnet_id"])
		case c["device_id"] != nil && c["device_id"] != "":
			st.CardNetwork = "classic:" + fmt.Sprint(c["device_id"])
		}
		return st
	}
	return ServerState{}
}

// AddTag makes a VM tag that belongs to project and returns its id.
func (f *Fake) AddTag(name, project string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := fmt.Sprintf("tag-%04d", f.nextID)
	f.tags = append(f.tags, map[string]interface{}{"id": id, "name": name, "project_id": project})
	return id
}

// TagsOf are the names of the tags the VM called name has, in order.
func (f *Fake) TagsOf(name string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.servers {
		if s["name"] != name {
			continue
		}
		set, _ := s["tags"].([]interface{})
		for _, x := range set {
			for _, t := range f.tags {
				if t["id"] == x.(map[string]interface{})["id"] {
					out = append(out, fmt.Sprint(t["name"]))
				}
			}
		}
	}
	return out
}

// Calls are the requests seen ("METHOD path?query") that start with prefix.
func (f *Fake) Calls(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (f *Fake) reply(w http.ResponseWriter, status, code int, msg string, data interface{}) {
	b, _ := json.Marshal(map[string]interface{}{"code": code, "message": msg, "data": data})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
}

func (f *Fake) newTask(status, desc string) map[string]string {
	f.nextID++
	id := fmt.Sprintf("task-%04d", f.nextID)
	f.tasks[id] = &task{left: f.taskPoll, status: status, desc: desc}
	return map[string]string{"task_id": id}
}

// taskRow is what SCP says of a task that is looked at once more; nil: it cannot show it.
func (f *Fake) taskRow(tk *task) map[string]interface{} {
	st, prog, desc := tk.status, 100, tk.desc
	switch {
	case f.TaskSays != nil && st == "finish":
		if st, desc = f.TaskSays(); st == "500" {
			return nil
		}
		prog = 51
	case f.TasksStay && st == "finish":
		st, prog = "waiting", 0
	case tk.left > 0:
		tk.left--
		st, prog = "doing", 50
	case st == "failure":
		prog = -1
	}
	return map[string]interface{}{"status": st, "progress": strconv.Itoa(prog), "description": desc}
}

func (f *Fake) server(id string) map[string]interface{} {
	for _, s := range f.servers {
		if s["id"] == id {
			return s
		}
	}
	return nil
}

var authRE = regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=([^/]+)/(\d{8})/cn-south-1/open-api/aws4_request, SignedHeaders=path;x-amz-date, Signature=([0-9a-f]{64})$`)

// checkSignature recomputes the AK/SK signature independently of the client.
func (f *Fake) checkSignature(r *http.Request, body []byte) string {
	m := authRE.FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil {
		return "malformed Authorization header"
	}
	if m[1] != AccessKey {
		return "unknown access key"
	}
	date := r.Header.Get("X-Amz-Date")
	h := func(k []byte, s string) []byte { x := hmac.New(sha256.New, k); x.Write([]byte(s)); return x.Sum(nil) }
	bs := sha256.Sum256(body)
	canon := r.Method + "\n" + r.URL.EscapedPath() + "\n\n" + "x-amz-date:" + date + "\n\n" + "path;x-amz-date\n" + hex.EncodeToString(bs[:])
	cs := sha256.Sum256([]byte(canon))
	sts := "AWS4-HMAC-SHA256\n" + date + "\n" + m[2] + "/cn-south-1/open-api/aws4_request\n" + hex.EncodeToString(cs[:])
	k := h(h(h(h([]byte("AWS4"+SecretKey), m[2]), "cn-south-1"), "open-api"), "aws4_request")
	if !hmac.Equal([]byte(hex.EncodeToString(h(k, sts))), []byte(m[3])) {
		return "signature mismatch"
	}
	return ""
}

// notBegunTask: the id of every task that SCP does not begin (Lose "not-begun").
const notBegunTask = "055af420-013a-11f2-a4dc-000000000000"

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.Under != nil {
		f.Under(r.Method, r.URL.Path)
	}
	f.mu.Lock()
	how := ""
	if f.Lose != nil {
		how = f.Lose(r.Method, r.URL.Path)
	}
	f.mu.Unlock()
	if how == "" {
		f.answer(w, r)
		return
	}
	if how == "403" {
		f.reply(w, 403, 403, "The account is not allowed to do this.", nil)
		return
	}
	if how == "not-begun" { // SCP takes the order, and knows nothing of it from then on
		f.reply(w, 200, 0, "", map[string]string{"task_id": notBegunTask})
		return
	}
	if how == "later" {
		f.reply(w, 400, -1, "Updating this VM, please try again later.", nil)
		return
	}
	if strings.HasPrefix(how, "500:") || strings.HasPrefix(how, "400:") {
		code, _ := strconv.Atoi(how[:3])
		f.reply(w, code, -1, how[len("500:"):], nil)
		return
	}
	if strings.HasPrefix(how, "done-") {
		f.answer(httptest.NewRecorder(), r)
	}
	if strings.HasSuffix(how, "500") {
		f.reply(w, 500, -1, Busy500, nil)
		return
	}
	if strings.HasSuffix(how, "late") {
		f.reply(w, 403, 403, "Request timed out", nil)
		return
	}
	if strings.HasSuffix(how, "502") {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "<html><h1>502 Bad Gateway</h1></html>")
		return
	}
	panic(http.ErrAbortHandler) // the connection ends without an answer
}

func (f *Fake) answer(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	f.calls = append(f.calls, r.Method+" "+p+"?"+r.URL.RawQuery)
	if why := f.checkSignature(r, body); why != "" {
		f.reply(w, 401, 401, "EC2 signature check failed: "+why, nil)
		return
	}
	if r.Method == "POST" || r.Method == "PUT" {
		tok := r.Header.Get("X-Client-Token")
		if tok == "" {
			f.t.Errorf("%s %s without X-Client-Token", r.Method, p)
		} else if f.seenTok[tok] {
			f.reply(w, 429, 429, "Idempotency check failed", nil)
			return
		}
		f.seenTok[tok] = true
	}
	var in map[string]interface{}
	if len(body) > 0 && r.Header.Get("Content-Type") != "application/octet-stream" {
		if err := json.Unmarshal(body, &in); err != nil {
			f.reply(w, 400, 400, "bad JSON", nil)
			return
		}
	}
	if f.Chokes != "" && strings.Contains(string(body), f.Chokes) {
		f.reply(w, 500, -1, "<attribute 'message' of 'exceptions.BaseException' objects>", nil)
		return
	}
	q := r.URL.Query()
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if f.backup(w, r, p, parts, in) {
		return
	}
	if f.route(w, r, p, parts, in, q, body) {
		return
	}
	switch {
	case r.Method == "GET" && p == "/janus/20180725/system/version":
		f.reply(w, 200, 0, "", map[string]interface{}{"build_version": "SCP6.12.0-2026-01-01_00:00:00"})
	case r.Method == "GET" && p == "/janus/20180725/azs":
		f.page(w, q, f.pools)
	case r.Method == "GET" && p == "/janus/20210725/clusters":
		f.page(w, q, f.clusters)
	case r.Method == "GET" && p == "/janus/20190725/hosts":
		f.page(w, q, f.Hosts)
	case r.Method == "GET" && p == "/janus/20190725/projects":
		f.page(w, q, f.projects)
	case r.Method == "GET" && p == "/janus/20180725/vpcs":
		f.page(w, q, filterRows(f.vpcs, q, "project_id", "az_id"))
	case r.Method == "GET" && p == "/janus/20180725/subnets":
		f.page(w, q, filterRows(f.subnets, q, "project_id", "vpc_id"))
	case r.Method == "GET" && p == "/janus/20180725/classic-dvswitches":
		f.page(w, q, filterRows(f.switches, q, "project_id", "az_id"))
	case r.Method == "GET" && p == "/janus/20180725/server-groups":
		f.page(w, q, filterRows(f.groups, q, "project_id", "az_id"))
	case r.Method == "GET" && p == "/janus/20180725/servers":
		var rows []map[string]interface{}
		for _, s := range filterRows(f.servers, q, "az_id", "project_id") {
			name := fmt.Sprint(s["name"])
			if f.hidden[name] > 0 {
				f.hidden[name]--
				continue
			}
			if id := "id:" + fmt.Sprint(s["id"]); f.hidden[id] > 0 {
				f.hidden[id]--
				continue
			}
			rows = append(rows, s)
		}
		f.page(w, q, rows)
	case r.Method == "GET" && p == "/janus/20180725/quotas":
		f.page(w, q, f.quotaRows(q.Get("project_id")))
	case r.Method == "GET" && len(parts) == 4 && parts[1] == "20220725" && parts[2] == "servers":
		s := f.server(parts[3])
		if s == nil {
			f.reply(w, 404, 404, "云主机不存在", nil)
			return
		}
		one := map[string]interface{}{}
		for k, v := range s {
			one[k] = v
		}
		if f.Moves > 0 {
			f.Moves--
			one["status"] = "migrate"
		}
		// The record of one VM did not say "on" in power_state on the SCP
		// 6.12.0 it was read from: a reader must take it from the status.
		delete(one, "power_state")
		one["location"] = map[string]interface{}{"location": 0, "policy_type": "", "id": "cluster"}
		f.reply(w, 200, 0, "", one)
	case r.Method == "GET" && len(parts) == 3 && parts[2] == "tasks":
		// The newest first; the id is that which the order was answered with (seen 2026-12-27).
		rows := []interface{}{}
		for i := f.nextID; i > 0 && len(rows) < 100-len(f.OpenTasks); i-- {
			id := fmt.Sprintf("task-%04d", i)
			if tk := f.tasks[id]; tk != nil {
				if row := f.taskRow(tk); row != nil {
					row["id"] = id
					rows = append(rows, row)
				}
			}
		}
		for _, t := range f.OpenTasks {
			rows = append(rows, t)
		}
		f.reply(w, 200, 0, "", map[string]interface{}{"total_size": len(rows), "page_num": 0, "data": rows})
	case r.Method == "GET" && len(parts) == 4 && parts[2] == "tasks":
		tk := f.tasks[parts[3]]
		if parts[3] == notBegunTask {
			f.reply(w, 500, -1, "任务日志未找到，请确认查询的任务ID是否正确！", nil)
			return
		}
		if tk == nil {
			f.reply(w, 404, 404, "task not found", nil)
			return
		}
		row := f.taskRow(tk)
		if row == nil {
			f.reply(w, 500, -1, "Failed to obtain the task.", nil)
			return
		}
		row["task_id"] = parts[3]
		f.reply(w, 200, 0, "", row)
	case r.Method == "POST" && p == "/janus/20180725/servers/groups":
		f.nextID++
		g := map[string]interface{}{"id": fmt.Sprintf("grp-%04d", f.nextID), "name": in["name"], "az_id": in["az_id"], "project_id": in["project_id"], "parent_id": nil}
		f.groups = append(f.groups, g)
		f.reply(w, 201, 0, "", g)
	case r.Method == "POST" && len(parts) == 5 && parts[1] == "20190725" && parts[4] == "allocation":
		f.allocate(w, parts[3], in)
	case r.Method == "PUT" && len(parts) == 4 && parts[1] == "20210725" && parts[2] == "servers":
		f.edit(w, parts[3], in)
	case r.Method == "POST" && len(parts) == 5 && (parts[4] == "start" || parts[4] == "stop"):
		s := f.server(parts[3])
		if s == nil {
			f.reply(w, 404, 404, "云主机不存在", nil)
			return
		}
		if parts[4] == "stop" && f.Moves > 0 {
			f.reply(w, 400, 400, "VM ("+fmt.Sprint(s["name"])+") is not running.", nil)
			return
		}
		if parts[4] == "stop" && f.FailStops > 0 {
			f.FailStops--
			if f.StopsAnyway {
				s["status"], s["power_state"] = "stopped", "off"
			}
			f.reply(w, 500, -1, "<attribute 'message' of 'exceptions.BaseException' objects>", nil)
			return
		}
		if cds, _ := json.Marshal(s["cdroms"]); parts[4] == "start" && f.GoneISO != "" && strings.Contains(string(cds), f.GoneISO) {
			f.reply(w, 500, -1, "<attribute 'message' of 'exceptions.BaseException' objects>", nil)
			return
		}
		if parts[4] == "start" && s["_starting"] == true {
			f.reply(w, 400, 400, "The VM is being operated. Try again later.", nil)
			return
		}
		if parts[4] == "start" && s["status"] == "running" {
			f.reply(w, 400, 400, "The VM is running.", nil)
			return
		}
		if parts[4] == "start" && f.SlowStart != "" {
			s["_starting"], s["status"] = true, f.SlowStart
		} else if parts[4] == "start" {
			s["status"], s["power_state"] = "running", "on"
		} else {
			s["status"], s["power_state"] = "stopped", "off"
		}
		f.reply(w, 201, 0, "", f.newTask("finish", ""))
	default:
		f.reply(w, 404, 404, "no such API in the fake: "+r.Method+" "+p, nil)
	}
}

// Start marks a VM running, as HCI starting it does.
func (f *Fake) Start(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.StartNow(name)
}

// TurnOff switches a VM off, as a person would.
func (f *Fake) TurnOff(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.servers {
		if s["name"] == name {
			s["status"], s["power_state"], s["host_name"] = "stopped", "off", "<自动选择>"
		}
	}
}

// StartNow is Start from within Lose, which is called with the stand-in locked.
func (f *Fake) StartNow(name string) {
	for _, s := range f.servers {
		if s["name"] == name {
			s["status"], s["power_state"] = "running", "on"
			delete(s, "_starting")
		}
	}
}

func filterRows(rows []map[string]interface{}, q map[string][]string, keys ...string) []map[string]interface{} {
	var out []map[string]interface{}
	for _, r := range rows {
		ok := true
		if v := q["name"]; len(v) > 0 { // a part of it, in any case (seen of the VMs, 2026-12-27)
			ok = strings.Contains(strings.ToLower(fmt.Sprint(r["name"])), strings.ToLower(v[0]))
		}
		for _, k := range keys {
			if v := q[k]; len(v) > 0 && v[0] != "" && fmt.Sprint(r[k]) != v[0] {
				ok = false
			}
		}
		if ok {
			out = append(out, r)
		}
	}
	return out
}

func (f *Fake) page(w http.ResponseWriter, q map[string][]string, rows []map[string]interface{}) {
	get := func(k string, def int) int {
		if v := q[k]; len(v) > 0 {
			if n, err := strconv.Atoi(v[0]); err == nil {
				return n
			}
		}
		return def
	}
	num, size := get("page_num", 0), get("page_size", 100)
	if size > 100 || size < 1 || num < 0 {
		f.reply(w, 400, 400, "page_size must be 1..100", nil)
		return
	}
	from := num * size
	if from > len(rows) {
		from = len(rows)
	}
	to := from + size
	if to > len(rows) {
		to = len(rows)
	}
	next := ""
	if to < len(rows) {
		next = strconv.Itoa(num + 1)
	}
	data := rows[from:to]
	if data == nil {
		data = []map[string]interface{}{}
	}
	f.reply(w, 200, 0, "", map[string]interface{}{"total_size": len(rows), "page_num": num, "page_size": size, "next_page_num": next, "data": data})
}

func (f *Fake) q(project, resource, az string) *fq {
	if m := f.quota[project][resource]; m != nil && m[az] != nil {
		return m[az]
	}
	return &fq{}
}

func (f *Fake) quotaRows(project string) []map[string]interface{} {
	var out []map[string]interface{}
	var projects []string
	for p := range f.quota {
		if project == "" || p == project {
			projects = append(projects, p)
		}
	}
	sort.Strings(projects)
	for _, p := range projects {
		var res []string
		for r := range f.quota[p] {
			res = append(res, r)
		}
		sort.Strings(res)
		for _, r := range res {
			var azq, sep []interface{}
			name := r
			for az, v := range f.quota[p][r] {
				azq = append(azq, map[string]interface{}{"az_id": az, "hard_limit": v.limit})
				sep = append(sep, map[string]interface{}{"az_id": az, "in_use": v.inUse, "allocation": 0, "reserved": 0})
				if v.name != "" {
					name = v.name
				}
			}
			ns := "compute"
			if strings.HasPrefix(r, "storage") {
				ns = "storage"
			}
			out = append(out, map[string]interface{}{"project_id": p, "resource": r, "name": name, "unit": "MB", "category": "pool",
				"provider": "hci", "namespace": ns, "id": "q-" + r, "az_quotas": azq, "separated_quotas": sep})
		}
	}
	return out
}

func toF(v interface{}) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case string:
		n, _ := strconv.ParseFloat(x, 64)
		return n
	}
	return 0
}

func (f *Fake) allocate(w http.ResponseWriter, id string, in map[string]interface{}) {
	s := f.server(id)
	if s == nil {
		f.reply(w, 404, 404, "云主机不存在", nil)
		return
	}
	if f.failAlloc > 0 {
		f.failAlloc--
		f.reply(w, 201, 0, "", f.newTask("failure", f.failText))
		return
	}
	project, _ := in["project_id"].(string)
	az := s["az_id"].(string)
	needs := map[string]int64{"cores": int64(toF(s["cores"])), "ram": int64(toF(s["memory_mb"]))}
	for _, d := range s["disks"].([]interface{}) {
		dm := d.(map[string]interface{})
		needs["storage_tag::"+dm["storage_tag_id"].(string)] += int64(toF(dm["size_mb"]))
	}
	var short []string
	keys := make([]string, 0, len(needs))
	for k := range needs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := f.q(project, k, az); v.limit >= 0 && v.limit-v.inUse < needs[k] {
			short = append(short, k)
		}
	}
	if len(short) > 0 {
		f.reply(w, 201, 0, "", f.newTask("failure", "Resource pool Pool-A: insufficient quota for "+strings.Join(short, ", ")))
		return
	}
	for k, n := range needs {
		if f.quota[project] == nil {
			f.quota[project] = map[string]map[string]*fq{}
		}
		if f.quota[project][k] == nil {
			f.quota[project][k] = map[string]*fq{}
		}
		if f.quota[project][k][az] == nil {
			f.quota[project][k][az] = &fq{}
		}
		f.quota[project][k][az].inUse += n
	}
	s["project_id"], s["group_id"], s["group_name"] = project, "grp-one-default", "Default group"
	for _, n := range s["networks"].([]interface{}) {
		nm := n.(map[string]interface{})
		nm["name"], nm["device_id"] = "", nil
	}
	f.reply(w, 201, 0, "", f.newTask("finish", ""))
}

func (f *Fake) edit(w http.ResponseWriter, id string, in map[string]interface{}) {
	s := f.server(id)
	if s == nil {
		f.reply(w, 404, 404, "云主机不存在", nil)
		return
	}
	moved := in["group_id"] != nil
	if nets, ok := in["networks"].([]interface{}); ok {
		for i, n := range nets {
			moved = moved || n.(map[string]interface{})["device_id"] != s["networks"].([]interface{})[i].(map[string]interface{})["device_id"]
		}
	}
	if f.PlaceAlone && in["disks"] != nil && moved {
		f.reply(w, 400, 400, "Extra argument (group_id) is not accepted", nil)
		return
	}
	if ap, _ := in["advance_param"].(map[string]interface{}); f.ToolsFirst && noTools(s) && toF(ap["use_vblk"]) == 1 {
		f.reply(w, 201, 0, "", f.newTask("failure", "VirtIO disks can be used on Windows VMs only after vmTools is installed."))
		return
	}
	// As SCP 6.12 does, whatever bus the disks are on (seen 2026-12-27).
	if in["disks"] != nil && noTools(s) {
		ds, _ := s["disks"].([]interface{})
		cds, _ := s["cdroms"].([]interface{})
		if len(ds)+len(cds) > 4 {
			f.reply(w, 201, 0, "", f.newTask("failure", "A Windows VM supports only up to 4 non-VirtIO disks (including CDs/DVDs). You can delete unused non-VirtIO disks or install vmTools. Please check and try again."))
			return
		}
	}
	var changes []string
	if gid, ok := in["group_id"].(string); ok {
		var g map[string]interface{}
		for _, x := range f.groups {
			if x["id"] == gid {
				g = x
			}
		}
		if g == nil || f.RefuseGroups || g["project_id"] != s["project_id"] || g["az_id"] != s["az_id"] {
			f.reply(w, 400, 400, "分组不存在或不属于该租户", nil)
			return
		}
		changes = append(changes, fmt.Sprintf("Group: %q -> %q", s["group_name"], g["name"]))
		s["group_id"], s["group_name"] = gid, g["name"]
	}
	if nets, ok := in["networks"].([]interface{}); ok {
		for _, n := range nets {
			nm := n.(map[string]interface{})
			var card map[string]interface{}
			for _, c := range s["networks"].([]interface{}) {
				if c.(map[string]interface{})["vif_id"] == nm["vif_id"] {
					card = c.(map[string]interface{})
				}
			}
			if card == nil {
				f.reply(w, 400, 400, fmt.Sprintf("网卡 %v 不存在", nm["vif_id"]), nil)
				return
			}
			if m, _ := nm["mac_address"].(string); m != strings.ToLower(m) {
				f.reply(w, 400, -1, "Invalid mac_address: Value must be MAC address (lower-case letters and separated by colon)", nil)
				return
			} else if m != "" && !strings.EqualFold(m, fmt.Sprint(card["mac_address"])) {
				if s["_made"] != "config" {
					f.t.Errorf("the edit changed the MAC of %v: %v -> %v", nm["vif_id"], card["mac_address"], m)
				}
				// The SCP route gives a VM the source's addresses at the switch.
				card["mac_address"] = m
				changes = append(changes, fmt.Sprintf("NIC%v MAC -> %s", nm["vif_id"], m))
			}
			if m, _ := nm["model"].(string); m != "" && !strings.EqualFold(m, fmt.Sprint(card["model"])) {
				// The SCP route sets the card model of the migrated system at the switch.
				if f.RefuseModel != "" && strings.EqualFold(m, f.RefuseModel) {
					f.reply(w, 400, 400, "网卡型号不支持: "+m, nil)
					return
				}
				card["model"] = strings.ToLower(m)
				changes = append(changes, fmt.Sprintf("NIC%v model -> %s", nm["vif_id"], m))
			}
			if v, has := nm["connect"].(float64); has && fmt.Sprint(v) != fmt.Sprint(card["connect"]) {
				card["connect"] = v
				changes = append(changes, fmt.Sprintf("NIC%v connect -> %v", nm["vif_id"], v))
			}
			if v, _ := nm["vpc_id"].(string); v != "" {
				card["vpc_id"], card["subnet_id"], card["network_type"], card["device_id"], card["name"] = v, nm["subnet_id"], "vpc", nil, ""
				card["ip_address"] = ""
				if ii, ok := nm["ip_info"].(map[string]interface{}); ok {
					if f.RefuseIP != "" && ii["ip_address"] == f.RefuseIP {
						f.reply(w, 400, 400, "The IP address "+f.RefuseIP+" is already in use.", nil)
						return
					}
					card["ip_address"] = ii["ip_address"]
				}
			} else if d, _ := nm["device_id"].(string); d != "" {
				card["device_id"], card["name"], card["network_type"], card["vpc_id"], card["subnet_id"] = d, nm["name"], "", "", ""
			}
			if card["jumbo_frame"] != nil {
				if v, ok := nm["jumbo_frame"]; !ok || fmt.Sprint(v) != fmt.Sprint(card["jumbo_frame"]) {
					changes = append(changes, fmt.Sprintf(`NIC%v: (The status of jumbo frame = "Enabled") -> (The status of jumbo frame = "Disabled")`, nm["vif_id"]))
					card["jumbo_frame"] = 0
				}
			}
			changes = append(changes, fmt.Sprintf("Network adapter %v changed", nm["vif_id"]))
		}
	}
	if tl, ok := in["tags"].([]interface{}); ok {
		// The list replaces the VM's tags. A tag has to exist and to be
		// the VM's tenant's or the admin project's.
		if f.RefuseTags != "" {
			f.reply(w, 400, 400, f.RefuseTags, nil)
			return
		}
		var set []interface{}
		for _, x := range tl {
			id, _ := x.(map[string]interface{})["id"].(string)
			var tag map[string]interface{}
			for _, t := range f.tags {
				if t["id"] == id {
					tag = t
				}
			}
			if tag == nil || (tag["project_id"] != s["project_id"] && tag["project_id"] != AdminID) {
				f.reply(w, 400, 400, "标签不存在", nil)
				return
			}
			set = append(set, map[string]interface{}{"id": id})
		}
		s["tags"] = set
		changes = append(changes, fmt.Sprintf("Tags: %d", len(set)))
	}
	if s["_made"] == "config" {
		// What SwitchToDisk sends: each listed CD drive by id alone is
		// emptied, the disks and the boot settings as given.
		if cds, ok := in["cdroms"].([]interface{}); ok && f.KeepCDs > 0 {
			f.KeepCDs--
		} else if ok {
			var keep []interface{}
			for _, c := range cds {
				keep = append(keep, map[string]interface{}{"id": c.(map[string]interface{})["id"], "image_id": "", "location": "", "image_name": ""})
			}
			s["cdroms"] = keep
		}
		if ds, ok := in["disks"].([]interface{}); ok {
			s["disks"] = ds
		}
		if ap, ok := in["advance_param"].(map[string]interface{}); ok {
			cur, _ := s["advance_param"].(map[string]interface{})
			for k, v := range ap {
				if k == "uuid" || k == "use_uuid" || k == "use_vblk" && noTools(s) {
					continue // answered as changed, and stays as it was (seen 2026-12-26, use_vblk 2026-12-27)
				}
				cur[k] = v
			}
			if f.DropUUID {
				cur["use_uuid"] = 0
				delete(cur, "uuid")
			}
		}
	}
	changes = append(changes, `Async IO Mode = "native"`)
	f.reply(w, 200, 0, "", f.newTask("finish", "Modified: "+strings.Join(changes, "; ")))
}

// Wait is how long a test may wait for the fake's tasks (they finish after
// one poll).
const Wait = 5 * time.Second
