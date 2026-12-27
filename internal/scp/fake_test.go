package scp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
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
	"testing"
	"time"
)

// fakeSCP answers like SCP 6.12 did in observed.md, with invented data in
// the shapes of samples.json. It checks each AK/SK signature by computing
// it again (its own code, not the client's), serves lists in pages from 0,
// runs tasks that go doing -> finish/failure, refuses an allocation the
// tenant's quota cannot hold, detaches the card on allocation, applies an
// edit (and, as the real one did, ejects the CD/DVD image), and blocks an
// address that is over its rate limit.
type fakeSCP struct {
	t   *testing.T
	srv *httptest.Server

	// tpmLost: the edit drops a VM's TPM (what SCP 6.12 was not seen to do).
	tpmLost bool

	// edges: classic-bvswitches rows (none unless a test sets them).
	edges []map[string]interface{}
	// loseEdits: the tasks of the next N VM edits can never be read (SCP
	// 6.12.0, 2026-12-05: "task log not found"). dropEdits: the next N VM
	// edits are not made at all, and their tasks cannot be read either.
	loseEdits, dropEdits int

	mu       sync.Mutex
	ak, sk   string
	key      *rsa.PrivateKey
	user     string
	pass     string
	tokens   map[string]bool
	signIns  int
	calls    []string // "METHOD path?query"
	bodies   map[string][]byte
	seenTok  map[string]bool
	taskPoll int // polls a task answers "doing" before its end

	listNoCards map[string]bool // server ids the list returns without cards

	// Rate limit: after getLimit GETs the address is blocked for blockFor.
	getLimit     int
	gets         int
	blockedUntil time.Time
	blockFor     time.Duration
	blocked      int

	pools, clusters, hosts, projects, vpcs, subnets, switches, groups []map[string]interface{}
	servers                                                           []map[string]interface{}
	quota                                                             map[string]map[string]map[string]*fq // project -> resource -> az
	tasks                                                             map[string]*fakeTask
	nextID                                                            int
	images                                                            []map[string]interface{}
	uploads                                                           map[string][]byte // image id -> file
	noFiles                                                           bool              // an SCP without the path for large files
	// imageLag: the image list leaves an image out for this many lists
	// after its upload (a real SCP's list was behind its tasks).
	imageLag    int
	imageHidden map[string]int
	taskList    func() []string // the ids in SCP's list of its newest tasks; nil: it fails
	taskTakes   time.Duration   // so long SCP takes to show one task by itself
	noNames     bool            // its list of VMs cannot be asked for a name
}

type fq struct {
	limit, inUse int64
	name         string
}

type fakeTask struct {
	left   int
	status string
	desc   string
	action string
	image  string    // stays "doing" until this image's file has arrived
	unread int       // answers 500 that many times first (a task SCP has only just written down)
	until  time.Time // it is "doing" before that
}

const (
	poolA, poolB, poolV = "az-0000-a", "az-0000-b", "az-0000-v"
	adminID             = "proj00000000000000000000000admin"
	tenant1             = "proj000000000000000000000tenant1"
	tenant2             = "proj000000000000000000000tenant2"
	tagFast             = "11111111-1111-1111-1111-111111111111"
	tagBulk             = "22222222-2222-2222-2222-222222222222"
	migMAC              = "FE:FC:FE:12:34:56"
)

func newFakeSCP(t *testing.T) *fakeSCP {
	f := &fakeSCP{t: t, ak: "0123456789abcdef0123456789abcdef", sk: "fedcba9876543210fedcba9876543210",
		user: "migrator", pass: "Invented-Pass-123", tokens: map[string]bool{}, bodies: map[string][]byte{},
		seenTok: map[string]bool{}, taskPoll: 2, tasks: map[string]*fakeTask{}, quota: map[string]map[string]map[string]*fq{}}
	f.pools = []map[string]interface{}{
		{"id": poolA, "name": "Pool-A", "type": "hci", "status": "normal", "version": "6.12.0", "tag": "public", "description": ""},
		{"id": poolB, "name": "Pool-B", "type": "hci", "status": "normal", "version": "6.12.0", "tag": "public", "description": ""},
		{"id": poolV, "name": "Pool-V", "type": "vmware", "status": "normal", "version": "6.7.0", "tag": "public", "description": ""},
	}
	f.clusters = []map[string]interface{}{
		{"id": "cl-a", "az_id": poolA, "name": "cluster-a", "ip": "192.0.2.11", "type": "hci", "version": "6.12.0", "status": "normal",
			"project_ids": []string{adminID, tenant1},
			"cpu":         map[string]interface{}{"total_mhz": 100000.0, "used_mhz": 25000.5, "ratio": 0.25},
			"memory":      map[string]interface{}{"total_mb": 262144.0, "used_mb": 131072.0, "ratio": 0.5},
			"storage":     map[string]interface{}{"total_mb": 4000000.0, "used_mb": "1000000.5", "ratio": 0.25}},
	}
	f.hosts = []map[string]interface{}{
		{"id": "host-1", "name": "192.0.2.21", "ip": "192.0.2.21", "az_id": poolA, "cluster_id": "cl-a", "status": "running",
			"cpu":    map[string]interface{}{"core_count": 16, "total_mhz": 76832.0, "used_mhz": 13829.76, "allocation_ratio": 2.5},
			"memory": map[string]interface{}{"total_mb": 131072.0, "used_mb": 38010.88, "allocation_max": 98304.0}},
	}
	az := func(id, name, typ string) map[string]interface{} {
		return map[string]interface{}{"az_id": id, "az_name": name, "type": typ, "arch_type": "hci_x86", "az_tag": "public", "dh_ids": []string{}}
	}
	f.projects = []map[string]interface{}{
		{"id": adminID, "name": "admin", "user_name": "admin", "enabled": 1, "role_type": "admin", "azs": []interface{}{az(poolA, "Pool-A", "hci"), az(poolB, "Pool-B", "hci"), az(poolV, "Pool-V", "vmware")}},
		{"id": tenant1, "name": "tenant-one", "user_name": "one-admin", "enabled": 1, "role_type": "tenant", "azs": []interface{}{az(poolA, "Pool-A", "hci"), az(poolB, "Pool-B", "hci")}},
		{"id": tenant2, "name": "tenant-two", "user_name": "two-admin", "enabled": "1", "role_type": "tenant", "azs": []interface{}{}},
	}
	f.vpcs = []map[string]interface{}{
		{"id": "vpc-1", "name": "one-vpc", "project_id": tenant1, "az_id": poolA, "status": "active", "shared": 0, "type": "vpc", "description": nil},
		{"id": "vpc-9", "name": "other-vpc", "project_id": tenant2, "az_id": poolA, "status": "active", "shared": 0, "type": "vpc", "description": nil},
	}
	f.subnets = []map[string]interface{}{
		{"id": "sub-wan", "name": "WAN Subnet", "vpc_id": "vpc-1", "project_id": tenant1, "az_id": poolA, "cidr": "172.31.0.0/24", "gateway_ip": "172.31.0.1", "enable_dhcp": 1, "is_visible": 0, "shared": 0, "status": "active"},
		{"id": "sub-1", "name": "one-subnet", "vpc_id": "vpc-1", "project_id": tenant1, "az_id": poolA, "cidr": "192.168.77.0/24", "gateway_ip": "192.168.77.1", "enable_dhcp": 1, "is_visible": 1, "shared": 0, "status": "active",
			"allocation_pools": []interface{}{map[string]interface{}{"start": "192.168.77.2", "end": "192.168.77.254"}}},
	}
	f.switches = []map[string]interface{}{
		{"id": "dvs-admin", "name": "copy-net", "project_id": adminID, "az_id": poolA, "description": ""},
		{"id": "dvs-one", "name": "one-switch", "project_id": tenant1, "az_id": poolA, "description": ""},
	}
	f.groups = []map[string]interface{}{
		{"id": "grp-admin-default", "name": "Default group", "project_id": adminID, "az_id": poolA, "parent_id": "", "cloud_type": "hci", "platform_type": "scp", "group_type": ""},
		{"id": "grp-one-default", "name": "Default group", "project_id": tenant1, "az_id": poolA, "parent_id": "", "cloud_type": "hci", "platform_type": "scp", "group_type": ""},
	}
	// The VM hcimig made on the HCI of Pool-A: under admin, classic card,
	// still with the hcimig ISO in its drive.
	f.servers = append(f.servers, vm("srv-mig", "mig-web", poolA, adminID, "", migMAC, "dvs-admin", "copy-net", 2, 4096, map[string]float64{tagFast: 40960, tagBulk: 20480}))
	f.servers[0]["_cdrom"] = "hcimig-site.iso"
	f.servers[0]["_aio"] = "threads"
	// A VM made through SCP, stopped, its disk as GET 20220725 shows one
	// (with a field this package does not know), the ISO in ide2.
	acmp := vm("0000beef-0000-4000-8000-00000000ab12", "acmp-vm", poolA, tenant1, "grp-one-default", "fe:fc:fe:aa:00:01", "", "", 2, 2048, nil)
	acmp["disks"] = []interface{}{map[string]interface{}{"id": "ide0", "size_mb": 20480.0, "storage_tag_id": tagFast, "preallocate": "off",
		"storage_name": "Fast-DS", "storage_file": "store-1/images/cluster/acmp-vm/vm-disk-1.qcow2", "storage_policy": "policy-3x",
		"storage_id": "store-1", "is_old_disk": 1, "eagerly_scrub": 0, "future_field": map[string]interface{}{"kept": true}}}
	acmp["cdroms"] = []interface{}{map[string]interface{}{"id": "ide2", "image_id": "img-public", "image_name": "tools.iso"}}
	acmp["_cdrom"] = "tools.iso"
	f.servers = append(f.servers, acmp)
	// Two VMs with the same name and MAC (a clone), one in another pool.
	f.servers = append(f.servers,
		vm("srv-dup1", "dup", poolA, adminID, "", "fe:fc:fe:00:00:aa", "dvs-admin", "copy-net", 1, 1024, nil),
		vm("srv-dup2", "dup", poolA, tenant1, "grp-one-default", "FE-FC-FE-00-00-AA", "dvs-one", "one-switch", 1, 1024, nil),
		vm("srv-dup3", "dup", poolB, adminID, "", "fe:fc:fe:00:00:aa", "", "", 1, 1024, nil),
		vm("srv-same", "same-name", poolA, adminID, "", "fe:fc:fe:00:00:bb", "dvs-admin", "copy-net", 1, 1024, nil))
	// Enough others to need a second page.
	for i := 0; i < 140; i++ {
		f.servers = append(f.servers, vm(fmt.Sprintf("srv-fill-%03d", i), fmt.Sprintf("filler-%03d", i), poolA, adminID, "",
			fmt.Sprintf("fe:fc:fe:01:%02x:%02x", i/256, i%256), "dvs-admin", "copy-net", 1, 512, nil))
	}
	// tenant1: room for one small VM, none for mig-web until raised.
	f.setQuota(tenant1, "cores", poolA, 4, 3, "")
	f.setQuota(tenant1, "ram", poolA, 8192, 2048, "")
	f.setQuota(tenant1, "storage_tag::"+tagFast, poolA, 102400, 0, "Fast storage")
	f.setQuota(tenant1, "cores", poolB, -1, 7, "")
	f.setQuota(tenant1, "pool_cpu", poolA, 4, 3, "")

	f.uploads = map[string][]byte{}
	f.images = []map[string]interface{}{
		{"id": "img-public", "name": "tools.iso", "status": "active", "image_type": "public", "visibility": "public", "disk_format": "ISO",
			"size_mb": 4488.0, "os_type": "l2664", "owner_id": adminID, "azs": []interface{}{map[string]interface{}{"id": poolA, "is_available": 1, "arch_type": "hci_x86"}}},
		{"id": "img-stale", "name": "hcimig-boot-stale", "status": "queued", "image_type": "private", "visibility": "private", "disk_format": "ISO",
			"size_mb": 0, "os_type": "l2664", "owner_id": tenant1, "azs": []interface{}{map[string]interface{}{"id": poolA, "is_available": 0, "arch_type": "hci_x86"}}},
	}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func vm(id, name, pool, project, group, mac, dvs, dvsName string, cores int, memMB float64, disks map[string]float64) map[string]interface{} {
	var ds []interface{}
	tags := make([]string, 0, len(disks))
	for t := range disks {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	for i, t := range tags {
		ds = append(ds, map[string]interface{}{"id": fmt.Sprintf("ide%d", i), "size_mb": disks[t], "storage_tag_id": t, "preallocate": "off"})
	}
	nt := ""
	return map[string]interface{}{
		"id": id, "name": name, "az_id": pool, "project_id": project, "project_name": "", "group_id": group, "group_name": "",
		"status": "stopped", "power_state": "off", "host_name": "<自动选择>", "cores": cores, "memory_mb": memMB, "location": 0,
		"disks": ds,
		"networks": []interface{}{map[string]interface{}{"vif_id": "net0", "connect": 1, "model": "e1000", "mac_address": mac,
			"vpc_id": "", "subnet_id": "", "ip_address": "", "device_id": dvs, "name": dvsName, "network_type": nt, "port_id": ""}},
	}
}

func (f *fakeSCP) setQuota(project, resource, az string, limit, inUse int64, name string) {
	if f.quota[project] == nil {
		f.quota[project] = map[string]map[string]*fq{}
	}
	if f.quota[project][resource] == nil {
		f.quota[project][resource] = map[string]*fq{}
	}
	f.quota[project][resource][az] = &fq{limit: limit, inUse: inUse, name: name}
}

func (f *fakeSCP) q(project, resource, az string) *fq {
	if m := f.quota[project][resource]; m != nil && m[az] != nil {
		return m[az]
	}
	return &fq{} // no row: limit 0 (a new tenant has no quota)
}

// fingerprint is the SHA-256 pin of the fake's certificate.
func (f *fakeSCP) fingerprint() string {
	sum := sha256.Sum256(f.srv.Certificate().Raw)
	return hex.EncodeToString(sum[:])
}

// config is a client configuration for the fake: AK/SK, pinned, fast.
func (f *fakeSCP) config() Config {
	return Config{URL: f.srv.URL, AccessKey: f.ak, SecretKey: f.sk, Fingerprint: f.fingerprint(),
		PollEvery: 2 * time.Millisecond, ReadsPerMinute: 6000000, WritesPerMinute: 6000000, BlockWait: 50 * time.Millisecond, Timeout: 10 * time.Second}
}

func (f *fakeSCP) client(t *testing.T) *Client {
	c, err := New(f.config())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fakeSCP) callsMatching(prefix string) []string {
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

func (f *fakeSCP) server(id string) map[string]interface{} {
	for _, s := range f.servers {
		if s["id"] == id {
			return s
		}
	}
	return nil
}

func (f *fakeSCP) reply(w http.ResponseWriter, status, code int, msg string, data interface{}) {
	b, _ := json.Marshal(map[string]interface{}{"code": code, "message": msg, "data": data})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
}

func (f *fakeSCP) newTask(action, status, desc string) map[string]string {
	f.nextID++
	id := fmt.Sprintf("task-%04d", f.nextID)
	f.tasks[id] = &fakeTask{left: f.taskPoll, status: status, desc: desc, action: action}
	return map[string]string{"task_id": id}
}

// checkSignature recomputes the AK/SK signature the way the document's
// Postman script does, independently of the client's code.
func (f *fakeSCP) checkSignature(r *http.Request, body []byte) string {
	auth := r.Header.Get("Authorization")
	m := regexp.MustCompile(`^AWS4-HMAC-SHA256 Credential=([^/]+)/(\d{8})/cn-south-1/open-api/aws4_request, SignedHeaders=path;x-amz-date, Signature=([0-9a-f]{64})$`).FindStringSubmatch(auth)
	if m == nil {
		return "malformed Authorization header"
	}
	if m[1] != f.ak {
		return "unknown access key"
	}
	date := r.Header.Get("X-Amz-Date")
	ts, err := time.Parse("20060102T150405Z", date)
	if err != nil || !strings.HasPrefix(date, m[2]) {
		return "bad X-Amz-Date"
	}
	if d := time.Since(ts); d > 15*time.Minute || d < -15*time.Minute {
		return "request expired"
	}
	h := func(k []byte, s string) []byte { x := hmac.New(sha256.New, k); x.Write([]byte(s)); return x.Sum(nil) }
	bs := sha256.Sum256(body)
	canon := r.Method + "\n" + r.URL.EscapedPath() + "\n\n" + "x-amz-date:" + date + "\n\n" + "path;x-amz-date\n" + hex.EncodeToString(bs[:])
	cs := sha256.Sum256([]byte(canon))
	sts := "AWS4-HMAC-SHA256\n" + date + "\n" + m[2] + "/cn-south-1/open-api/aws4_request\n" + hex.EncodeToString(cs[:])
	k := h(h(h(h([]byte("AWS4"+f.sk), m[2]), "cn-south-1"), "open-api"), "aws4_request")
	if !hmac.Equal([]byte(hex.EncodeToString(h(k, sts))), []byte(m[3])) {
		return "signature mismatch"
	}
	return ""
}

func (f *fakeSCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p := r.URL.Path; f.noFiles && strings.HasPrefix(p, "/janus/files/") { // refused before the file is sent
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+p+"?"+r.URL.RawQuery)
		f.reply(w, 404, 404, "The resource could not be found.", nil)
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	f.calls = append(f.calls, r.Method+" "+p+"?"+r.URL.RawQuery)
	f.bodies[r.Method+" "+p] = body

	// Rate limit: over it the address is blocked for a while.
	now := time.Now()
	if now.Before(f.blockedUntil) {
		f.blocked++
		f.reply(w, 429, 429, "Too Many Requests", nil)
		return
	}
	if r.Method == "GET" && f.getLimit > 0 {
		f.gets++
		if f.gets > f.getLimit {
			f.gets = 0
			f.blockedUntil = now.Add(f.blockFor)
			f.blocked++
			f.reply(w, 429, 429, "Too Many Requests", nil)
			return
		}
	}

	// Authentication.
	switch {
	case p == "/janus/public-key":
		f.reply(w, 200, 0, "", map[string]string{"public_key": strings.ToUpper(f.key.N.Text(16)) + "\n"})
		return
	case p == "/janus/authenticate":
		f.authenticate(w, body)
		return
	case strings.HasPrefix(r.Header.Get("Authorization"), "Token "):
		if !f.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Token ")] {
			f.reply(w, 401, 401, "The request you have made requires authentication.", nil)
			return
		}
	case strings.HasPrefix(p, "/janus/files/"): // the gateway does not read the file: the signature is over an empty body
		if why := f.checkSignature(r, nil); why != "" {
			f.reply(w, 401, 401, "EC2 signature check failed: "+why, nil)
			return
		}
	default:
		if why := f.checkSignature(r, body); why != "" {
			f.reply(w, 401, 401, "EC2 signature check failed: "+why, nil)
			return
		}
	}

	// Idempotency: a repeated X-Client-Token is refused.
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
	q := r.URL.Query()
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case r.Method == "GET" && p == "/janus/20180725/system/version":
		f.reply(w, 200, 0, "", map[string]interface{}{"build_version": "SCP6.12.0-2026-01-01_00:00:00", "custom_version": []string{}})
	case r.Method == "GET" && p == "/janus/20180725/azs":
		f.page(w, q, f.pools)
	case r.Method == "GET" && p == "/janus/20210725/clusters":
		f.page(w, q, f.clusters)
	case r.Method == "GET" && p == "/janus/20190725/hosts":
		f.page(w, q, f.hosts)
	case r.Method == "GET" && p == "/janus/20190725/projects":
		f.page(w, q, f.projects)
	case r.Method == "GET" && p == "/janus/20180725/vpcs":
		f.page(w, q, filterRows(f.vpcs, q, "project_id", "az_id"))
	case r.Method == "GET" && p == "/janus/20180725/subnets":
		f.page(w, q, filterRows(f.subnets, q, "project_id", "vpc_id"))
	case r.Method == "GET" && p == "/janus/20180725/classic-bvswitches":
		f.page(w, q, filterRows(f.edges, q, "project_id", "az_id"))
	case r.Method == "GET" && p == "/janus/20180725/classic-dvswitches":
		f.page(w, q, filterRows(f.switches, q, "project_id", "az_id"))
	case r.Method == "GET" && p == "/janus/20180725/server-groups":
		f.page(w, q, filterRows(f.groups, q, "project_id", "az_id"))
	case r.Method == "GET" && p == "/janus/20180725/servers" && f.noNames && q["name"] != nil:
		f.reply(w, 400, -1, "Extra argument (name) is not accepted", nil)
	case r.Method == "GET" && p == "/janus/20180725/servers":
		rows := filterRows(f.servers, q, "az_id", "project_id")
		if len(f.listNoCards) > 0 { // the list leaves a VM's cards out; its own record has them
			out := make([]map[string]interface{}, 0, len(rows))
			for _, s := range rows {
				if id, _ := s["id"].(string); f.listNoCards[id] {
					bare := map[string]interface{}{}
					for k, v := range s {
						bare[k] = v
					}
					bare["networks"] = []interface{}{}
					s = bare
				}
				out = append(out, s)
			}
			rows = out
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
		one["location"] = map[string]interface{}{"location": 0, "policy_type": "", "id": "cluster"}
		f.reply(w, 200, 0, "", one)
	case r.Method == "GET" && len(parts) == 3 && parts[2] == "tasks":
		if f.taskList == nil {
			f.reply(w, 500, 500, "internal error", nil)
			return
		}
		rows := []interface{}{}
		for _, id := range f.taskList() {
			st, prog := "doing", 50
			if tk := f.tasks[id]; !time.Now().Before(tk.until) {
				if st, prog = tk.status, 100; st == "failure" {
					prog = -1
				}
			}
			rows = append(rows, map[string]interface{}{"id": id, "status": st, "progress": prog, "description": "from the list"})
		}
		f.reply(w, 200, 0, "", map[string]interface{}{"total_size": 355531, "page_num": 0, "data": rows})
	case r.Method == "GET" && len(parts) == 4 && parts[2] == "tasks":
		time.Sleep(f.taskTakes)
		tk := f.tasks[parts[3]]
		if tk == nil {
			f.reply(w, 404, 404, "task not found", nil)
			return
		}
		if tk.unread > 0 {
			tk.unread--
			f.reply(w, 500, 500, "internal error", nil)
			return
		}
		st, prog := tk.status, 100
		if _, up := f.uploads[tk.image]; tk.image != "" && !up {
			st, prog = "doing", 10
		} else if tk.left > 0 || time.Now().Before(tk.until) {
			tk.left--
			st, prog = "doing", 50
		} else if st == "failure" {
			prog = -1
		}
		f.reply(w, 200, 0, "", map[string]interface{}{"task_id": parts[3], "status": st, "progress": strconv.Itoa(prog), "description": tk.desc, "action": tk.action})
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
		if parts[4] == "start" {
			s["status"], s["power_state"], s["host_name"] = "running", "on", "192.0.2.21"
		} else {
			s["status"], s["power_state"], s["host_name"] = "stopped", "off", "<自动选择>"
		}
		f.reply(w, 201, 0, "", f.newTask(parts[4], "finish", ""))
	case r.Method == "GET" && p == "/janus/20180725/images":
		rows := []map[string]interface{}{}
		for _, im := range f.images {
			if id, _ := im["id"].(string); f.imageHidden[id] > 0 {
				f.imageHidden[id]--
				continue
			}
			rows = append(rows, im)
		}
		f.page(w, q, filterRows(rows, q, "owner_id"))
	case r.Method == "POST" && p == "/janus/20180725/images":
		f.createImage(w, in)
	case r.Method == "PUT" && len(parts) == 5 && parts[2] == "images" && parts[4] == "upload":
		f.upload(w, r, parts[3], body)
	case r.Method == "PUT" && len(parts) == 6 && parts[1] == "files" && parts[3] == "images" && parts[5] == "upload":
		f.upload(w, r, parts[4], body)
	case r.Method == "DELETE" && len(parts) == 4 && parts[2] == "images":
		for i, im := range f.images {
			if im["id"] == parts[3] {
				f.images = append(f.images[:i], f.images[i+1:]...)
				w.WriteHeader(204)
				return
			}
		}
		f.reply(w, 404, 404, "镜像不存在", nil)
	case r.Method == "POST" && p == "/janus/20210725/servers":
		f.createServer(w, in)
	case r.Method == "DELETE" && len(parts) == 4 && parts[1] == "20180725" && parts[2] == "servers":
		for i, s := range f.servers {
			if s["id"] == parts[3] {
				f.servers = append(f.servers[:i], f.servers[i+1:]...)
				f.reply(w, 200, 0, "", f.newTask("删除云主机", "finish", ""))
				return
			}
		}
		f.reply(w, 404, 404, "云主机不存在", nil)
	default:
		f.reply(w, 404, 404, "no such API in the fake: "+r.Method+" "+p, nil)
	}
}

func (f *fakeSCP) authenticate(w http.ResponseWriter, body []byte) {
	var a struct {
		Auth struct {
			P struct {
				User string `json:"username"`
				Pass string `json:"password"`
			} `json:"passwordCredentials"`
		} `json:"auth"`
	}
	json.Unmarshal(body, &a)
	enc, err := hex.DecodeString(a.Auth.P.Pass)
	if err != nil {
		f.reply(w, 400, 400, "password is not hex", nil)
		return
	}
	plain, err := rsa.DecryptPKCS1v15(rand.Reader, f.key, enc)
	if err != nil || a.Auth.P.User != f.user || string(plain) != f.pass {
		f.reply(w, 401, 401, "Invalid user name or password", nil)
		return
	}
	f.signIns++
	f.nextID++
	tok := fmt.Sprintf("tok%029d", f.nextID)
	f.tokens[tok] = true
	f.reply(w, 200, 0, "", map[string]interface{}{"access": map[string]interface{}{"token": map[string]interface{}{"id": tok, "expires": "2026-01-02T00:00:00.000000Z"}}})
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

func (f *fakeSCP) page(w http.ResponseWriter, q map[string][]string, rows []map[string]interface{}) {
	get := func(k string, def int) int {
		if v := q[k]; len(v) > 0 {
			n, err := strconv.Atoi(v[0])
			if err == nil {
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

func (f *fakeSCP) quotaRows(project string) []map[string]interface{} {
	var out []map[string]interface{}
	projects := []string{}
	for p := range f.quota {
		if project == "" || p == project {
			projects = append(projects, p)
		}
	}
	sort.Strings(projects)
	for _, p := range projects {
		res := []string{}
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

// allocate hands a VM to a tenant: the quota of its pool is checked first
// (a short one fails the task with a message naming what is short), then
// the VM moves to the tenant's default group and its card is detached.
func (f *fakeSCP) allocate(w http.ResponseWriter, id string, in map[string]interface{}) {
	s := f.server(id)
	if s == nil {
		f.reply(w, 404, 404, "云主机不存在", nil)
		return
	}
	project, _ := in["project_id"].(string)
	az := s["az_id"].(string)
	needs := map[string]int64{"cores": int64(toF(s["cores"])), "ram": int64(toF(s["memory_mb"]))}
	tags := []string{}
	for _, d := range s["disks"].([]interface{}) {
		dm := d.(map[string]interface{})
		k := "storage_tag::" + dm["storage_tag_id"].(string)
		if _, ok := needs[k]; !ok {
			tags = append(tags, k)
		}
		needs[k] += int64(toF(dm["size_mb"]))
	}
	sort.Strings(tags)
	var short []string
	for _, k := range tags {
		if v := f.q(project, k, az); v.limit >= 0 && v.limit-v.inUse < needs[k] {
			short = append(short, "storage tag "+orText(v.name, strings.TrimPrefix(k, "storage_tag::")))
		}
	}
	if v := f.q(project, "cores", az); v.limit >= 0 && v.limit-v.inUse < needs["cores"] {
		short = append(short, "CPU")
	}
	if v := f.q(project, "ram", az); v.limit >= 0 && v.limit-v.inUse < needs["ram"] {
		short = append(short, "memory")
	}
	if len(short) > 0 {
		// Invented wording in the shape observed: what is short, per pool.
		f.reply(w, 201, 0, "", f.newTask("分配云主机", "failure", "Resource pool Pool-A: insufficient quota for "+strings.Join(short, ", ")))
		return
	}
	for k, n := range needs {
		if f.quota[project] == nil || f.quota[project][k] == nil || f.quota[project][k][az] == nil {
			f.setQuota(project, k, az, 0, 0, "")
		}
		f.quota[project][k][az].inUse += n
	}
	s["project_id"], s["group_id"], s["group_name"] = project, "grp-one-default", "Default group"
	for _, n := range s["networks"].([]interface{}) {
		nm := n.(map[string]interface{})
		nm["name"], nm["device_id"] = "", nil // detached; connect stays 1
	}
	f.reply(w, 201, 0, "", f.newTask("分配云主机", "finish", ""))
}

// edit applies PUT /janus/20210725/servers/{id}: group and cards. As the
// real SCP 6.12 did, it also ejects the CD/DVD image and sets the disks'
// async IO mode to native, and its task lists every change.
func (f *fakeSCP) edit(w http.ResponseWriter, id string, in map[string]interface{}) {
	s := f.server(id)
	if s == nil {
		f.reply(w, 404, 404, "云主机不存在", nil)
		return
	}
	if f.dropEdits > 0 {
		f.dropEdits--
		tk := f.newTask("编辑云主机", "finish", "")
		f.tasks[tk["task_id"]].unread = 1 << 30
		f.reply(w, 200, 0, "", tk)
		return
	}
	var changes []string
	if gid, ok := in["group_id"].(string); ok {
		var g map[string]interface{}
		for _, x := range f.groups {
			if x["id"] == gid {
				g = x
			}
		}
		if g == nil || g["project_id"] != s["project_id"] || g["az_id"] != s["az_id"] {
			f.reply(w, 400, 400, "分组不存在或不属于该租户", nil)
			return
		}
		old := orText(fmt.Sprint(s["group_name"]), "Default group")
		changes = append(changes, fmt.Sprintf("Group: %q -> %q", old, g["name"]))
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
			if m, _ := nm["mac_address"].(string); m != "" {
				card["mac_address"] = m
			}
			if m, _ := nm["model"].(string); m != "" {
				changes = append(changes, fmt.Sprintf("Adapter model: %q -> %q", card["model"], m))
				card["model"] = m
			}
			card["connect"] = nm["connect"]
			if v, _ := nm["vpc_id"].(string); v != "" {
				card["vpc_id"], card["subnet_id"], card["network_type"], card["device_id"], card["name"] = v, nm["subnet_id"], "vpc", nil, ""
				card["ip_address"] = nil // reads back null while the VM is stopped
			} else if d, _ := nm["device_id"].(string); d != "" {
				card["device_id"], card["name"], card["network_type"], card["vpc_id"], card["subnet_id"] = d, nm["name"], "", "", ""
			}
			changes = append(changes, fmt.Sprintf("Network adapter %v changed", nm["vif_id"]))
		}
	}
	if disks, ok := in["disks"].([]interface{}); ok {
		for _, d := range disks {
			dm := d.(map[string]interface{})
			if _, has := dm["storage_name"]; has {
				f.reply(w, 400, 400, "Extra argument: storage_name", nil)
				return
			}
			if dm["is_old_disk"] == 1.0 && dm["storage_file"] == nil {
				f.reply(w, 400, 400, "storage_file is required for an existing disk", nil)
				return
			}
			if dm["storage_policy"] == nil {
				f.reply(w, 400, 400, "Insufficient quota for storage tag Bulk storage", nil)
				return
			}
		}
		s["disks"] = disks
		changes = append(changes, "Disks changed")
	}
	if cds, ok := in["cdroms"].([]interface{}); ok {
		for _, cd := range cds {
			if cd.(map[string]interface{})["image_id"] == nil {
				s["_cdrom"] = ""
			}
		}
		s["cdroms"] = cds
	}
	if adv, ok := in["advance_param"].(map[string]interface{}); ok {
		// SCP 6.12 keeps a VM's TPM through this edit when it is not sent.
		if cur, _ := s["advance_param"].(map[string]interface{}); cur != nil && cur["tpm"] != nil && adv["tpm"] == nil {
			adv["tpm"] = cur["tpm"]
			if f.tpmLost {
				adv["tpm"] = 0
			}
		}
		s["advance_param"] = adv
		changes = append(changes, fmt.Sprintf("Boot order: %q", adv["boot_order"]))
	}
	if iso, _ := s["_cdrom"].(string); iso != "" {
		changes = append(changes, fmt.Sprintf("Image file = %q -> \"\"", iso))
		s["_cdrom"] = ""
	}
	if s["_aio"] != "native" {
		changes = append(changes, `Async IO Mode = "native"`)
		s["_aio"] = "native"
	}
	tk := f.newTask("编辑云主机", "finish", "Modified: "+strings.Join(changes, "; "))
	if f.loseEdits > 0 {
		f.loseEdits--
		f.tasks[tk["task_id"]].unread = 1 << 30
	}
	f.reply(w, 200, 0, "", tk)
}
