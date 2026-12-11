package scp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/trace"
)

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return c
}

// The vectors were computed with the signing steps of build/lab20/scp.py
// (call), which the real SCP 6.12 accepted, for invented keys and a fixed
// clock.
func TestSignMatchesPythonReference(t *testing.T) {
	at := time.Date(2026, 12, 3, 4, 15, 0, 0, time.UTC)
	ak, sk := "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	cases := []struct{ method, path, body, want string }{
		{"GET", "/janus/20180725/azs", "",
			"AWS4-HMAC-SHA256 Credential=0123456789abcdef0123456789abcdef/20261203/cn-south-1/open-api/aws4_request, SignedHeaders=path;x-amz-date, Signature=a1810b58a53a7b22ae4ae876a20f52b45fbd62e68c7e45c08799ccf9ecd1090b"},
		{"POST", "/janus/20190725/servers/00000000-0000-4000-8000-000000000001/allocation", `{"project_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1"}`,
			"AWS4-HMAC-SHA256 Credential=0123456789abcdef0123456789abcdef/20261203/cn-south-1/open-api/aws4_request, SignedHeaders=path;x-amz-date, Signature=1407dae5112bd8753ca7a0c23b2889f1328280761b49284a4d14286db0d8e133"},
	}
	for _, c := range cases {
		var body []byte
		if c.body != "" {
			body = []byte(c.body)
		}
		got, date := sign(ak, sk, c.method, c.path, body, at)
		if got != c.want {
			t.Errorf("%s %s:\n got %s\nwant %s", c.method, c.path, got, c.want)
		}
		if date != "20261203T041500Z" {
			t.Errorf("X-Amz-Date %s", date)
		}
	}
}

func TestQueryIsNotSignedAndFakeChecksSignature(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	if _, err := c.VPCs(ctx(t), tenant1, poolA); err != nil { // query string in the URL, not in the signature
		t.Fatal(err)
	}
	cfg := f.config()
	cfg.SecretKey = "wrong-secret-key-0000000000000000"
	bad, _ := New(cfg)
	_, err := bad.Pools(ctx(t))
	var e *Error
	if !errors.As(err, &e) || e.Status != 401 || !strings.Contains(err.Error(), "signature mismatch") || !strings.Contains(err.Error(), "clock") {
		t.Fatalf("want a 401 with SCP's message and the clock hint, got %v", err)
	}
	if strings.Contains(err.Error(), cfg.SecretKey) {
		t.Fatal("the secret key is in the error")
	}
}

func TestTokenSignInAndRenewal(t *testing.T) {
	f := newFakeSCP(t)
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	f.key = key
	cfg := f.config()
	cfg.AccessKey, cfg.SecretKey, cfg.User, cfg.Password = "", "", f.user, f.pass
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SignIn(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Pools(ctx(t)); err != nil {
		t.Fatal(err)
	}
	// The token expires (24 h): the next call gets 401, signs in again once.
	f.mu.Lock()
	f.tokens = map[string]bool{}
	f.mu.Unlock()
	if _, err := c.Pools(ctx(t)); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
	if f.signIns != 2 {
		t.Fatalf("signed in %d times, want 2", f.signIns)
	}
	if n := len(f.callsMatching("GET /janus/public-key")); n != 2 {
		t.Fatalf("public key read %d times", n)
	}

	// A wrong password: a clear refusal that does not contain it.
	cfg.Password = "Wrong-Pass-456"
	c2, _ := New(cfg)
	err = c2.SignIn(ctx(t))
	if err == nil || !strings.Contains(err.Error(), "Invalid user name or password") || !strings.Contains(err.Error(), `"migrator"`) {
		t.Fatalf("want SCP's refusal, got %v", err)
	}
	if strings.Contains(err.Error(), "Wrong-Pass-456") {
		t.Fatal("the password is in the error")
	}
}

func TestPagingFromZero(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	all, err := c.Servers(ctx(t), poolA, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := 5 + 140; len(all) != want {
		t.Fatalf("%d VMs, want %d", len(all), want)
	}
	calls := f.callsMatching("GET /janus/20180725/servers?")
	if len(calls) != 2 || !strings.Contains(calls[0], "page_num=0") || !strings.Contains(calls[1], "page_num=1") || !strings.Contains(calls[0], "page_size=100") {
		t.Fatalf("pages asked: %v", calls)
	}
}

func TestRateLimitBlockIsWaitedOut(t *testing.T) {
	f := newFakeSCP(t)
	f.getLimit, f.blockFor = 2, 30*time.Millisecond
	c := f.client(t)
	start := time.Now()
	for i := 0; i < 4; i++ {
		if _, err := c.Pools(ctx(t)); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if f.blocked == 0 {
		t.Fatal("the fake never blocked")
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatal("the client did not wait out the block")
	}
	// Blocked for good: the client gives up with SCP's answer.
	f.mu.Lock()
	f.blockedUntil = time.Now().Add(time.Hour)
	f.mu.Unlock()
	_, err := c.Pools(ctx(t))
	var e *Error
	if !errors.As(err, &e) || e.Status != 429 {
		t.Fatalf("want 429 in the end, got %v", err)
	}
}

func TestClientPacesWrites(t *testing.T) {
	f := newFakeSCP(t)
	cfg := f.config()
	cfg.WritesPerMinute = 1200 // one per 50 ms
	c, _ := New(cfg)
	start := time.Now()
	for i := 0; i < 3; i++ {
		if _, err := c.CreateGroup(ctx(t), adminID, poolA, "g"); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Fatalf("3 writes in %s: not paced", d)
	}
}

func TestTaskFailureTextIsSCPs(t *testing.T) {
	f := newFakeSCP(t)
	f.tasks["task-x"] = &fakeTask{left: 1, status: "failure", desc: "开通公共服务失败，请重试或联系技术支持进行处理。"}
	c := f.client(t)
	desc, err := c.Wait(ctx(t), "task-x")
	var te *TaskError
	if !errors.As(err, &te) || err.Error() != "开通公共服务失败，请重试或联系技术支持进行处理。" || desc != err.Error() {
		t.Fatalf("got %q, %v", desc, err)
	}
	f.tasks["task-y"] = &fakeTask{status: "failure"}
	if _, err := c.Wait(ctx(t), "task-y"); err == nil || !strings.Contains(err.Error(), "operation log") {
		t.Fatalf("a failure without description: %v", err)
	}
}

// A task SCP has only just written down answers 500 for a while (seen on
// 6.12.0: three answers in a row, about 15 s). The task goes on, so the
// wait goes on, and none of those answers is a warning in the job's log.
func TestTaskRecordNotReadableAtFirst(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the client's own pauses between attempts (about 7 s)")
	}
	f := newFakeSCP(t)
	var mu sync.Mutex
	var warns []string
	cfg := f.config()
	cfg.Trace = trace.New(trace.Options{Stderr: io.Discard, Sink: func(e *trace.Event) {
		if e.Level == trace.Warn || e.Level == trace.Error {
			mu.Lock()
			warns = append(warns, e.Msg)
			mu.Unlock()
		}
	}})
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.tasks["task-late"] = &fakeTask{unread: 5, status: "finish", desc: "done"}
	desc, err := c.Wait(ctx(t), "task-late")
	if err != nil || desc != "done" {
		t.Fatalf("got %q, %v", desc, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(warns) != 1 || !strings.Contains(warns[0], "-> 500") {
		// The fourth answer in a row is the one attempt that was not sent
		// again by itself: it stays a warning; the wait then goes on.
		t.Fatalf("warnings: %q", warns)
	}
}

func TestRefusalKeepsSCPMessage(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	_, err := c.Server(ctx(t), "no-such-vm")
	var e *Error
	if !errors.As(err, &e) || e.Message != "云主机不存在" || !IsNotFound(err) || !strings.Contains(err.Error(), "云主机不存在") {
		t.Fatalf("got %v", err)
	}
}

func TestReadCalls(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	v, err := c.Version(cx)
	if err != nil || v.Number != "6.12.0" {
		t.Fatalf("version %+v %v", v, err)
	}
	pools, _ := c.Pools(cx)
	if len(pools) != 3 || pools[2].Type != "vmware" || pools[0].Version != "6.12.0" {
		t.Fatalf("pools %+v", pools)
	}
	cls, _ := c.Clusters(cx)
	if len(cls) != 1 || cls[0].PoolID != poolA || cls[0].StorageUsedMB != 1000000.5 || cls[0].CPUUsedMHz != 25000.5 || len(cls[0].TenantIDs) != 2 {
		t.Fatalf("clusters %+v", cls)
	}
	hs, _ := c.Hosts(cx)
	if len(hs) != 1 || hs[0].CPUCores != 16 || hs[0].MemoryAllocMaxMB != 98304 || hs[0].CPUAllocRatio != 2.5 {
		t.Fatalf("hosts %+v", hs)
	}
	ts, _ := c.Tenants(cx)
	if len(ts) != 3 || !ts[1].HasPool(poolB) || ts[1].HasPool(poolV) || !ts[2].Enabled {
		t.Fatalf("tenants %+v", ts)
	}
	adm, err := c.AdminTenant(cx)
	if err != nil || adm.ID != adminID {
		t.Fatalf("admin %+v %v", adm, err)
	}
	vpcs, _ := c.VPCs(cx, tenant1, poolA)
	if len(vpcs) != 1 || vpcs[0].ID != "vpc-1" {
		t.Fatalf("vpcs %+v", vpcs)
	}
	subs, _ := c.Subnets(cx, tenant1, "vpc-1")
	if len(subs) != 2 || subs[0].Visible || !subs[1].Visible || subs[1].CIDR != "192.168.77.0/24" {
		t.Fatalf("subnets %+v", subs)
	}
	sw, _ := c.ClassicSwitches(cx, adminID, poolA)
	if len(sw) != 1 || sw[0].Name != "copy-net" {
		t.Fatalf("switches %+v", sw)
	}
	gs, _ := c.Groups(cx, adminID, poolA)
	if len(gs) != 1 || gs[0].ID != "grp-admin-default" {
		t.Fatalf("groups %+v", gs)
	}
	s, err := c.Server(cx, "srv-mig")
	if err != nil || s.HostName != "<自动选择>" || len(s.Cards) != 1 || s.Cards[0].SwitchID != "dvs-admin" || len(s.Disks) != 2 || s.MemoryMB != 4096 {
		t.Fatalf("server %+v %v", s, err)
	}
}

func TestLooseNumbers(t *testing.T) {
	var v struct {
		A, B, C, D, E num
		S, T          str
	}
	if err := json.Unmarshal([]byte(`{"A":2,"B":"3","C":4.5,"D":null,"E":"","S":12,"T":null}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.A != 2 || v.B != 3 || v.C != 4.5 || v.D != 0 || v.E != 0 || v.S != "12" || v.T != "" {
		t.Fatalf("%+v", v)
	}
	if json.Unmarshal([]byte(`{"A":"many"}`), &v) == nil {
		t.Fatal("text accepted as a number")
	}
}

func TestQuotasAndFit(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	q, err := c.Quotas(ctx(t), tenant1)
	if err != nil {
		t.Fatal(err)
	}
	a := q.Pool(poolA)
	if q.TenantName != "tenant-one" || a.Cores != (Amount{4, 3}) || a.MemoryMB != (Amount{8192, 2048}) || a.Storage[tagFast].Name != "Fast storage" || a.Storage[tagFast].Limit != 102400 {
		t.Fatalf("quotas %+v pool A %+v", q, a)
	}
	if b := q.Pool(poolB); b.Cores.Limit != Unlimited || b.Cores.Left() != Unlimited {
		t.Fatalf("pool B cores %+v", b.Cores)
	}

	small := Need{Count: 1, Cores: 1, MemoryMB: 1024, DiskMB: map[string]int64{tagFast: 10240}}
	if ok, why := Fit(q, poolA, small); !ok {
		t.Fatalf("small VM does not fit: %s", why)
	}
	ok, why := Fit(q, poolA, Need{Count: 2, Cores: 2, MemoryMB: 4096, DiskMB: map[string]int64{tagFast: 40960, tagBulk: 20480}})
	if ok {
		t.Fatal("two big VMs fit")
	}
	for _, want := range []string{
		"tenant tenant-one has 1 cores left in pool Pool-A: needs 4 for 2 VMs",
		"has 6144 MB of memory left in pool Pool-A: needs 8192 MB for 2 VMs",
		"has 0 MB of storage " + tagBulk + " left in pool Pool-A: needs 40960 MB",
	} {
		if !strings.Contains(why, want) {
			t.Errorf("missing %q in %q", want, why)
		}
	}
	if strings.Contains(why, "Fast storage") {
		t.Errorf("fast storage fits (81920 of 102400): %q", why)
	}
	// -1: cores unlimited in pool B; the rest has no row there, so 0.
	ok, why = Fit(q, poolB, Need{Cores: 64})
	if !ok {
		t.Fatalf("unlimited cores refused: %s", why)
	}
	if ok, why = Fit(q, poolB, Need{Cores: 1, MemoryMB: 1}); ok || !strings.Contains(why, "0 MB of memory left in pool Pool-B") {
		t.Fatalf("no memory row must mean 0: %v %q", ok, why)
	}
	// A new tenant: no rows at all.
	q2, _ := c.Quotas(ctx(t), tenant2)
	if ok, why = Fit(q2, poolA, Need{Cores: 2}); ok || why != "tenant tenant-two has 0 cores left in pool "+poolA+": needs 2" {
		t.Fatalf("new tenant: %v %q", ok, why)
	}
	// No tenant: no quota applies.
	if ok, _ := Fit(nil, poolA, Need{Cores: 1000}); !ok {
		t.Fatal("no tenant must mean no quota")
	}
}

func TestRoom(t *testing.T) {
	cl := Cluster{Name: "cluster-a", CPUTotalMHz: 1000, CPUUsedMHz: 500, MemoryTotalMB: 10000, MemoryUsedMB: 6000, StorageTotalMB: 100000, StorageUsedMB: 50000}
	if ok, why := Room(cl, Need{Count: 2, Cores: 4, MemoryMB: 2000, DiskMB: map[string]int64{tagFast: 20000, tagBulk: 5000}}); !ok {
		t.Fatalf("fits: %s", why)
	}
	ok, why := Room(cl, Need{Count: 3, Cores: 1, MemoryMB: 2000, DiskMB: map[string]int64{tagFast: 20000}})
	if ok || !strings.Contains(why, "cluster cluster-a has 4000 MB of memory free: needs 6000 MB for 3 VMs") || !strings.Contains(why, "50000 MB of storage free: needs 60000 MB") {
		t.Fatalf("%v %q", ok, why)
	}
	cl.CPUUsedMHz = 950
	if ok, why := Room(cl, Need{Cores: 1}); ok || !strings.Contains(why, "95% busy") {
		t.Fatalf("%v %q", ok, why)
	}
}

func TestFindServer(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	s, err := c.FindServer(cx, poolA, "mig-web", []string{"fe-fc-fe-12-34-56"})
	if err != nil || s.ID != "srv-mig" {
		t.Fatalf("got %+v %v", s, err)
	}
	if _, err := c.FindServer(cx, poolA, "dup", []string{"FE:FC:FE:00:00:AA"}); err == nil || !strings.Contains(err.Error(), "2 VMs named \"dup\" in pool "+poolA) || !strings.Contains(err.Error(), "srv-dup1, srv-dup2") {
		t.Fatalf("ambiguity: %v", err)
	}
	if s, err := c.FindServer(cx, poolB, "dup", []string{"fe:fc:fe:00:00:aa"}); err != nil || s.ID != "srv-dup3" {
		t.Fatalf("other pool: %+v %v", s, err)
	}
	if _, err := c.FindServer(cx, poolA, "nobody", []string{migMAC}); err == nil || !strings.Contains(err.Error(), "no VM named \"nobody\"") {
		t.Fatalf("none: %v", err)
	}
	if _, err := c.FindServer(cx, poolA, "same-name", []string{migMAC}); err == nil || !strings.Contains(err.Error(), "none of its network cards (fe:fc:fe:00:00:bb)") {
		t.Fatalf("wrong MAC: %v", err)
	}
	if _, err := c.FindServer(cx, poolA, "dup", nil); err == nil {
		t.Fatal("name alone is not unique")
	}
	// The list leaves the cards of a VM out (as the real SCP did for one VM
	// in 138): the VM's own record is read and decides, both ways.
	f.mu.Lock()
	f.listNoCards = map[string]bool{"srv-mig": true, "srv-same": true}
	f.mu.Unlock()
	if s, err := c.FindServer(cx, poolA, "mig-web", []string{"fe-fc-fe-12-34-56"}); err != nil || s.ID != "srv-mig" || len(s.Cards) == 0 {
		t.Fatalf("cards missing in the list: %+v %v", s, err)
	}
	if _, err := c.FindServer(cx, poolA, "same-name", []string{migMAC}); err == nil || !strings.Contains(err.Error(), "none of its network cards (fe:fc:fe:00:00:bb)") {
		t.Fatalf("cards missing in the list, wrong MAC: %v", err)
	}
}

// The whole hand-over as it was run on the real SCP 6.12: find the VM,
// check the quota, allocate (refused while the quota is short), put it into
// a new group on the tenant's VPC with one edit, start, stop.
func TestHandOverSequence(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	s, err := c.FindServer(cx, poolA, "mig-web", []string{migMAC})
	if err != nil {
		t.Fatal(err)
	}
	q, _ := c.Quotas(cx, tenant1)
	need := Need{Count: 1, Cores: s.Cores, MemoryMB: s.MemoryMB, DiskMB: map[string]int64{}}
	for _, d := range s.Disks {
		need.DiskMB[d.StorageTagID] += d.SizeMB
	}
	if ok, why := Fit(q, poolA, need); ok || !strings.Contains(why, "1 cores left") {
		t.Fatalf("fit says %v %q", ok, why)
	}
	// SCP checks too and fails the task with its own text.
	err = c.Allocate(cx, s.ID, tenant1)
	var te *TaskError
	if !errors.As(err, &te) || !strings.Contains(err.Error(), "insufficient quota for storage tag "+tagBulk+", CPU") {
		t.Fatalf("allocation with short quota: %v", err)
	}
	if f.server(s.ID)["project_id"] != adminID {
		t.Fatal("a failed allocation moved the VM")
	}
	f.mu.Lock()
	f.setQuota(tenant1, "cores", poolA, 8, 3, "")
	f.setQuota(tenant1, "storage_tag::"+tagBulk, poolA, 51200, 0, "Bulk storage")
	f.mu.Unlock()
	if q, _ = c.Quotas(cx, tenant1); !func() bool { ok, _ := Fit(q, poolA, need); return ok }() {
		t.Fatal("still does not fit")
	}
	if err := c.Allocate(cx, s.ID, tenant1); err != nil {
		t.Fatal(err)
	}
	if b := string(f.bodies["POST /janus/20190725/servers/srv-mig/allocation"]); b != `{"project_id":"`+tenant1+`"}` {
		t.Fatalf("allocation body %s", b)
	}
	after, _ := c.Server(cx, s.ID)
	if after.TenantID != tenant1 || after.GroupName != "Default group" || after.Cards[0].SwitchID != "" || !after.Cards[0].Connected || after.Cards[0].MAC != migMAC {
		t.Fatalf("after allocation %+v", after)
	}
	if q, _ = c.Quotas(cx, tenant1); q.Pool(poolA).Cores.InUse != 5 || q.Pool(poolA).Storage[tagFast].InUse != 40960 {
		t.Fatalf("in use after allocation %+v", q.Pool(poolA))
	}

	g, err := c.CreateGroup(cx, tenant1, poolA, "migrated")
	if err != nil || g.ID == "" || g.TenantID != tenant1 {
		t.Fatalf("group %+v %v", g, err)
	}
	card := after.Cards[0]
	card.Model, card.VPCID, card.SubnetID, card.IP = "virtio", "vpc-1", "sub-1", "192.168.77.50"
	desc, err := c.Place(cx, s.ID, g.ID, []Card{card})
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]interface{}
	json.Unmarshal(f.bodies["PUT /janus/20210725/servers/srv-mig"], &sent)
	n := sent["networks"].([]interface{})[0].(map[string]interface{})
	if sent["group_id"] != g.ID || n["vif_id"] != "net0" || n["connect"] != 1.0 || n["model"] != "virtio" || n["vpc_id"] != "vpc-1" ||
		n["subnet_id"] != "sub-1" || n["mac_address"] != migMAC || n["ip_info"].(map[string]interface{})["ip_address"] != "192.168.77.50" || n["device_id"] != nil {
		t.Fatalf("edit body %v", sent)
	}
	if !strings.Contains(desc, `Group: "Default group" -> "migrated"`) || !strings.Contains(desc, `Image file = "hcimig-site.iso" -> ""`) {
		t.Fatalf("task text %q", desc)
	}
	placed, _ := c.Server(cx, s.ID)
	if placed.GroupID != g.ID || placed.Cards[0].NetworkType != "vpc" || placed.Cards[0].SubnetID != "sub-1" || placed.Cards[0].MAC != migMAC {
		t.Fatalf("after place %+v", placed)
	}
	if err := c.Start(cx, s.ID); err != nil {
		t.Fatal(err)
	}
	if on, _ := c.Server(cx, s.ID); on.Status != "running" || on.HostName != "192.0.2.21" {
		t.Fatalf("after start %+v", on)
	}
	if err := c.Stop(cx, s.ID, true); err != nil {
		t.Fatal(err)
	}
	if b := string(f.bodies["POST /janus/20180725/servers/srv-mig/stop"]); b != `{"force":1}` {
		t.Fatalf("stop body %s", b)
	}
	// Every write went with its own X-Client-Token (the fake refuses
	// repeats) and every task was polled through "doing".
	if n := len(f.callsMatching("GET /janus/20180725/tasks/")); n < 4*3 {
		t.Fatalf("%d task polls", n)
	}
}

// No tenant: the VM stays under the admin project. Only a group (of the
// admin project in that pool); the network stays; the edit ejects the ISO.
func TestNoTenantPlacement(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	adm, err := c.AdminTenant(cx)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := c.FindServer(cx, poolA, "mig-web", []string{migMAC})
	g, err := c.CreateGroup(cx, adm.ID, poolA, "hcimig-migrated")
	if err != nil {
		t.Fatal(err)
	}
	desc, err := c.Place(cx, s.ID, g.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b := string(f.bodies["PUT /janus/20210725/servers/srv-mig"]); b != `{"group_id":"`+g.ID+`"}` {
		t.Fatalf("edit body %s", b)
	}
	// Pinned side effect of SCP 6.12: the CD/DVD image goes, said in the task text.
	if !strings.Contains(desc, `Image file = "hcimig-site.iso" -> ""`) || !strings.Contains(desc, `Async IO Mode = "native"`) {
		t.Fatalf("task text %q", desc)
	}
	if f.server(s.ID)["_cdrom"] != "" {
		t.Fatal("the fake did not eject the ISO")
	}
	after, _ := c.Server(cx, s.ID)
	if after.TenantID != adminID || after.GroupID != g.ID || after.Cards[0].SwitchID != "dvs-admin" {
		t.Fatalf("after %+v", after)
	}
	if len(f.callsMatching("POST /janus/20190725/servers/srv-mig/allocation")) != 0 {
		t.Fatal("no allocation without a tenant")
	}
	// Only cards, no group: a classic switch (the document's form).
	card := after.Cards[0]
	card.SwitchID, card.SwitchName = "dvs-admin", "copy-net"
	if _, err := c.Place(cx, s.ID, "", []Card{card}); err != nil {
		t.Fatal(err)
	}
	var sent map[string]interface{}
	json.Unmarshal(f.bodies["PUT /janus/20210725/servers/srv-mig"], &sent)
	n := sent["networks"].([]interface{})[0].(map[string]interface{})
	if _, has := sent["group_id"]; has || n["device_id"] != "dvs-admin" || n["name"] != "copy-net" || n["port_id"] != "12345678" || n["vpc_id"] != nil || n["model"] != "e1000" {
		t.Fatalf("classic edit body %v", sent)
	}
}

func TestPlaceChecksCards(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	for _, tc := range []struct {
		card Card
		want string
	}{
		{Card{MAC: migMAC, VPCID: "v", SubnetID: "s"}, "no vif id"},
		{Card{VIFID: "net0", VPCID: "v", SubnetID: "s"}, "no MAC"},
		{Card{VIFID: "net0", MAC: migMAC}, "no network"},
		{Card{VIFID: "net0", MAC: migMAC, VPCID: "v"}, "both the VPC and the subnet"},
		{Card{VIFID: "net0", MAC: migMAC, VPCID: "v", SubnetID: "s", SwitchID: "d"}, "onto one of them"},
	} {
		if _, err := c.Place(cx, "srv-mig", "", []Card{tc.card}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v", tc.card, err)
		}
	}
	if _, err := c.Place(cx, "srv-mig", "", nil); err == nil {
		t.Error("nothing to place accepted")
	}
	if n := len(f.callsMatching("PUT ")); n != 0 {
		t.Fatalf("%d edits sent", n)
	}
}

func TestCertificate(t *testing.T) {
	f := newFakeSCP(t)
	cfg := f.config()
	cfg.Fingerprint = strings.Repeat("ab", 32)
	c, _ := New(cfg)
	if _, err := c.Pools(ctx(t)); err == nil || !strings.Contains(err.Error(), "does not match the configured fingerprint") {
		t.Fatalf("wrong pin: %v", err)
	}
	cfg.Fingerprint = ""
	c, _ = New(cfg)
	if _, err := c.Pools(ctx(t)); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("an untrusted certificate was accepted without asking: %v", err)
	}
	cfg.Insecure = true
	c, _ = New(cfg)
	if _, err := c.Pools(ctx(t)); err != nil {
		t.Fatalf("insecure asked for: %v", err)
	}
	if _, err := New(Config{URL: "http://127.0.0.1", AccessKey: "a", SecretKey: "b"}); err == nil {
		t.Fatal("plain http accepted")
	}
	if _, err := New(Config{URL: "127.0.0.1", AccessKey: "a", SecretKey: "b", User: "u", Password: "p"}); err == nil {
		t.Fatal("two kinds of credentials accepted")
	}
	if _, err := New(Config{URL: "127.0.0.1", AccessKey: "a", SecretKey: "b", Fingerprint: "12:34"}); err == nil {
		t.Fatal("a short fingerprint accepted")
	}
}

// A source VM's cards are switched off the network and back by "connect"
// alone: every card goes back in the edit as SCP returned it, a card that
// is as asked already is left alone, only the named cards come back, and
// the result is read back from SCP.
func TestSetCardsConnected(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := context.Background()
	before, err := c.Server(cx, "srv-mig")
	if err != nil || len(before.Cards) == 0 || !before.Cards[0].Connected {
		t.Fatalf("before: %+v %v", before.Cards, err)
	}
	was, _, err := c.SetCardsConnected(cx, "srv-mig", false, nil)
	if err != nil || len(was) != len(before.Cards) || was[0].VIFID != "net0" || !was[0].Connected {
		t.Fatalf("disconnect: %+v %v", was, err)
	}
	var sent map[string]interface{}
	json.Unmarshal(f.bodies["PUT /janus/20210725/servers/srv-mig"], &sent)
	n := sent["networks"].([]interface{})[0].(map[string]interface{})
	if _, has := sent["group_id"]; has || n["connect"] != 0.0 || n["mac_address"] != migMAC || n["device_id"] != before.Cards[0].SwitchID || len(sent["networks"].([]interface{})) != len(before.Cards) {
		t.Fatalf("edit body %v", sent)
	}
	after, _ := c.Server(cx, "srv-mig")
	if after.Cards[0].Connected || after.Cards[0].MAC != before.Cards[0].MAC || after.Cards[0].SwitchID != before.Cards[0].SwitchID {
		t.Fatalf("after the disconnect: %+v", after.Cards[0])
	}
	if !strings.Contains(was[0].Where(), "switch") {
		t.Fatalf("where the card was: %q", was[0].Where())
	}
	// Already off: nothing is sent.
	delete(f.bodies, "PUT /janus/20210725/servers/srv-mig")
	if again, _, err := c.SetCardsConnected(cx, "srv-mig", false, nil); err != nil || again != nil || f.bodies["PUT /janus/20210725/servers/srv-mig"] != nil {
		t.Fatalf("a second disconnect: %+v %v", again, err)
	}
	// Back: a card that is not named stays as it is; the named one comes back.
	if back, _, err := c.SetCardsConnected(cx, "srv-mig", true, []string{"net7"}); err != nil || back != nil {
		t.Fatalf("a card the VM does not have: %+v %v", back, err)
	}
	back, _, err := c.SetCardsConnected(cx, "srv-mig", true, []string{"net0"})
	if err != nil || len(back) != 1 {
		t.Fatalf("reconnect: %+v %v", back, err)
	}
	if after, _ = c.Server(cx, "srv-mig"); !after.Cards[0].Connected {
		t.Fatalf("after the reconnect: %+v", after.Cards[0])
	}
	if _, _, err := c.SetCardsConnected(cx, "", false, nil); err == nil {
		t.Fatal("no VM id taken")
	}
}
