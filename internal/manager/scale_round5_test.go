package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/scp"
	"hcimig/internal/transfer"
)

// TestScaleRound5 measures the manager with everything added since round
// 1 at once: n jobs (HCIMIG_SCALE_SIZES, e.g. "5000,20000"), 300
// connections, 100 destinations, 50 waves, 500 mapping rules, 20 accounts
// and 2,000 SCP tenants with their quotas cached. Lines start with "R5".
//
//	HCIMIG_SCALE=1 HCIMIG_SCALE_SIZES=5000,20000 scripts/go.sh test ./internal/manager -run ScaleRound5 -v -timeout 30m
func TestScaleRound5(t *testing.T) {
	scaleOn(t)
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	for _, n := range scaleSizes() {
		t.Run(fmt.Sprint(n), func(t *testing.T) { scaleR5(t, n) })
	}
}

func scaleR5(t *testing.T, n int) {
	m := newScaleManager(t, t.TempDir())
	logf := func(f string, a ...interface{}) { t.Logf("R5 [%d jobs] "+f, append([]interface{}{n}, a...)...) }
	h0 := heapNow()
	scaleFill(m, n)
	// The fill writes whole logs into the jobs, as a state of an older
	// build holds them: they move to their files (round 6), as at the first
	// save after an update.
	tl := time.Now()
	m.mu.Lock()
	m.loadLogs()
	m.save()
	m.mu.Unlock()
	m.Flush()
	logf("LOGS moved to %d job log files in %s; that save wrote %d state files, %s, longest hold of the lock %s", n, time.Since(tl).Round(time.Millisecond),
		m.sf.last.Files, mib(m.sf.last.Bytes), ms(m.sf.last.MaxHold))
	now := time.Now()
	ws, we := now.Add(24*time.Hour), now.Add(28*time.Hour)
	m.mu.Lock()
	if m.Waves == nil {
		m.Waves = map[string]*Wave{}
	}
	for w := 0; w < 50; w++ {
		name := fmt.Sprintf("wave-%02d", w)
		m.Waves[name] = &Wave{Name: name, Created: now, WindowStart: &ws, WindowEnd: &we, MaxCopies: 20}
	}
	i := 0
	var srcIDs, jobIDs []string
	for _, j := range m.Jobs {
		j.Origin = &Origin{Site: fmt.Sprintf("site-%d", i%12), Connection: fmt.Sprintf("vc-%03d", i%300), Platform: "vsphere", Datacenter: "DC",
			Cluster: fmt.Sprintf("cl-%d", i%200), Host: fmt.Sprintf("esx-%d", i%500), Folder: fmt.Sprintf("F-%d/app", i%500), Networks: []string{"VM Network"}}
		if i%5 < 2 {
			j.Wave = fmt.Sprintf("wave-%02d", i%50)
		}
		if src := m.Nodes[j.SourceNode]; src != nil {
			src.Origin = j.Origin
			if len(srcIDs) < 500 {
				srcIDs = append(srcIDs, src.ID)
			}
		}
		if (j.State == "ready" || j.State == "synced") && len(jobIDs) < 1000 {
			jobIDs = append(jobIDs, j.ID)
		}
		i++
	}
	var rules []*MappingRule
	for k := 0; k < 500; k++ {
		rules = append(rules, &MappingRule{Name: fmt.Sprintf("rule-%03d", k), Match: MappingMatch{Folder: fmt.Sprintf("F-%d", (k*7)%500)},
			Target: Target{Destination: fmt.Sprintf("dest-hci-%03d", k%scaleDests), Networks: map[string]string{"VM Network": fmt.Sprintf("Edge/vlan%d", k%40)}}})
	}
	m.Mappings = &Mappings{Version: 1, Rules: rules}
	if m.Accounts == nil {
		m.Accounts = map[string]*Account{}
	}
	ph, _ := hashPassword("scale-pw-1")
	for a := 0; a < 20; a++ {
		var conns []string
		for c := 0; c < 15; c++ {
			conns = append(conns, fmt.Sprintf("vc-%03d", (a*15+c)%300))
		}
		name := fmt.Sprintf("op-%02d", a)
		m.Accounts[name] = &Account{Name: name, Role: RoleOperator, Scope: Scope{Connections: conns, Waves: []string{"wave-01", "wave-02"}}, Hash: ph, Created: now}
	}
	m.Conns["scp-a"] = &Connection{Name: "scp-a", Kind: "scp", URL: "https://198.51.100.20", password: "x"}
	inv := &scpInv{At: now, Version: "6.12.0"}
	for p := 0; p < 10; p++ {
		inv.Pools = append(inv.Pools, scp.Pool{ID: fmt.Sprintf("az-%02d", p), Name: fmt.Sprintf("Pool-%02d", p)})
	}
	m.scpc.mu.Lock()
	e := m.scpc.entry("scp-a")
	for k := 0; k < 2000; k++ {
		id := fmt.Sprintf("proj%06d", k)
		p1, p2 := inv.Pools[k%10], inv.Pools[(k+1)%10]
		inv.Tenants = append(inv.Tenants, scp.Tenant{ID: id, Name: fmt.Sprintf("tenant-%04d", k), Role: "tenant", Enabled: true,
			Pools: []scp.TenantPool{{ID: p1.ID, Name: p1.Name}, {ID: p2.ID, Name: p2.Name}}})
		q := &scp.Quotas{TenantID: id, Pools: map[string]*scp.PoolQuota{}}
		for _, p := range []scp.Pool{p1, p2} {
			q.Pools[p.ID] = &scp.PoolQuota{PoolID: p.ID, PoolName: p.Name, Cores: scp.Amount{Limit: 200, InUse: 40}, MemoryMB: scp.Amount{Limit: 409600, InUse: 1024},
				Storage: map[string]scp.StorageAmount{"tag-1": {Amount: scp.Amount{Limit: 4 << 20}, TagID: "tag-1", Name: "Gold"}}}
		}
		e.places[placeKey(id, p1.ID)] = &scpPlace{At: now, Quota: q}
	}
	e.inv = inv
	m.scpc.mu.Unlock()
	m.mu.Unlock()
	h1 := heapNow()
	logf("MEM heap held by the state and caches: %s (%.1f KiB per job)", mib(int64(h1-h0)), float64(h1-h0)/1024/float64(n))

	h := m.Handler()
	call := func(method, path, tok, body string) (time.Duration, int, []byte) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		r.Header.Set("X-Hcimig", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		t0 := time.Now()
		h.ServeHTTP(w, r)
		return time.Since(t0), w.Code, w.Body.Bytes()
	}
	must := func(method, path, tok, body string, want int) (time.Duration, []byte) {
		d, code, b := call(method, path, tok, body)
		if code != want {
			t.Fatalf("%s %s: %d %.300s", method, path, code, b)
		}
		return d, b
	}
	medianOf := func(k int, f func() time.Duration) time.Duration {
		var ds []time.Duration
		for x := 0; x < k; x++ {
			ds = append(ds, f())
		}
		return median(ds)
	}
	_, lb := must("POST", "/api/login", "", `{"name":"op-03","password":"scale-pw-1"}`, 200)
	var lg struct{ Token string }
	json.Unmarshal(lb, &lg)
	admin, op := m.Admin, lg.Token

	// Tick and save.
	tick := medianOf(5, func() time.Duration {
		t0 := time.Now()
		m.schedulerTick() // takes the lock itself
		return time.Since(t0)
	})
	m.Flush()
	tickSave := m.sf.last
	// One job changed (a person's order), and 500 copies reporting
	// progress at once (only progress: written at most once a minute).
	var one saveStats
	medianOf(5, func() time.Duration {
		m.mu.Lock()
		for _, j := range m.Jobs {
			j.IntervalMin++
			break
		}
		m.save()
		m.mu.Unlock()
		m.Flush()
		one = m.sf.last
		return one.Took
	})
	logf("TICK schedulerTick %s | SAVE after the ticks: %d files, %s, index %v, longest hold %s, %s in all | one job changed: %d file(s), %s, index %v, longest hold %s (index %s), %s in all",
		ms(tick), tickSave.Files, mib(tickSave.Bytes), tickSave.Index, ms(tickSave.MaxHold), ms(tickSave.Took), one.Files, mib(one.Bytes), one.Index, ms(one.MaxHold), ms(one.IdxHold), ms(one.Took))
	m.mu.Lock()
	np := 0
	for _, j := range m.Jobs {
		if np++; np > 500 {
			break
		}
		j.Progress = &transfer.Progress{Phase: "syncing", TotalDone: int64(np) << 20}
	}
	m.save()
	m.mu.Unlock()
	m.Flush()
	pr := m.sf.last
	t1 := time.Now()
	m.saveFiles(true)
	all := m.sf.last
	logf("SAVE 500 copies' progress only: %d files, %s, longest hold %s | everything (the conversion): %d files, %s, longest hold %s, %s in all (%s)",
		pr.Files, mib(pr.Bytes), ms(pr.MaxHold), all.Files, mib(all.Bytes), ms(all.MaxHold), ms(all.Took), ms(time.Since(t1)))

	// Lists.
	m.mu.Lock()
	m.gen++
	m.mu.Unlock()
	cold, _ := must("GET", "/api/machines?page_size=100", admin, "", 200)
	build := m.mc.set.build
	page := medianOf(20, func() time.Duration { d, _ := must("GET", "/api/machines?page_size=100", admin, "", 200); return d })
	pipe := medianOf(20, func() time.Duration {
		d, _ := must("GET", "/api/machines?page_size=100&queued=yes&sort=-created", admin, "", 200)
		return d
	})
	opPage := medianOf(20, func() time.Duration { d, _ := must("GET", "/api/machines?page_size=100", op, "", 200); return d })
	sum := medianOf(20, func() time.Duration { d, _ := must("GET", "/api/summary", admin, "", 200); return d })
	opSum := medianOf(20, func() time.Duration { d, _ := must("GET", "/api/summary", op, "", 200); return d })
	logf("MACHINES first page after a change %s (lock held %s); page %s; queued filter %s; as a scoped operator %s | SUMMARY %s; as operator %s",
		ms(cold), ms(build), ms(page), ms(pipe), ms(opPage), ms(sum), ms(opSum))
	ten := medianOf(20, func() time.Duration {
		d, _ := must("GET", "/api/connections/scp-a/scp/tenants?limit=50&q=tenant-1", admin, "", 200)
		return d
	})
	_, tb := must("GET", "/api/connections/scp-a/scp/tenants?limit=50&q=tenant-1", admin, "", 200)
	logf("TENANTS 2,000 tenants, a page of 50 with quotas: %s (%d bytes)", ms(ten), len(tb))

	// Resolve 500 machines against 500 rules.
	rb, _ := json.Marshal(map[string]interface{}{"nodes": srcIDs})
	res := medianOf(5, func() time.Duration { d, _ := must("POST", "/api/mappings/resolve", admin, string(rb), 200); return d })
	logf("RESOLVE %d machines against 500 rules: %s", len(srcIDs), ms(res))

	// Act on 1,000.
	ab, _ := json.Marshal(map[string]interface{}{"action": "pause", "ids": jobIDs})
	actP, apb := must("POST", "/api/machines/act", admin, string(ab), 200)
	ab, _ = json.Marshal(map[string]interface{}{"action": "resume", "ids": jobIDs})
	actR, _ := must("POST", "/api/machines/act", admin, string(ab), 200)
	var ar ActResult
	json.Unmarshal(apb, &ar)
	logf("ACT pause on %d: %s (%d done, %d refused); resume %s", len(jobIDs), ms(actP), len(ar.Done), len(ar.Refused), ms(actR))
	ab, _ = json.Marshal(map[string]interface{}{"action": "plan-cutover", "ids": jobIDs, "arg": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)})
	actC, acb := must("POST", "/api/machines/act", admin, string(ab), 200)
	ar = ActResult{}
	json.Unmarshal(acb, &ar)
	logf("ACT plan-cutover on %d: %s (%d done, %d refused)", len(jobIDs), ms(actC), len(ar.Done), len(ar.Refused))

	// Batch add of 1,000.
	var calls int32
	var rows []vmRow
	for k := 0; k < 1000; k++ {
		rows = append(rows, vmRow{Ref: fmt.Sprintf("vm-b%d", k), Name: fmt.Sprintf("new-%04d", k), Power: "poweredOn",
			Origin: &Origin{Cluster: fmt.Sprintf("cl-%d", k%20), Folder: fmt.Sprintf("F-%d", k%500), Networks: []string{"VM Network"}}})
	}
	connKinds["scale-batch"] = listKind{rows: &rows, calls: &calls}
	defer delete(connKinds, "scale-batch")
	m.mu.Lock()
	m.Conns["vc-batch"] = &Connection{Name: "vc-batch", Kind: "scale-batch", URL: "https://vc-batch.example/sdk", password: "x"}
	m.mu.Unlock()
	var attached int32
	m.attachFn = func(c *Connection, ref, name string) error {
		atomic.AddInt32(&attached, 1)
		go m.register(&RegisterReq{Kind: "agent", Name: name, SourceURL: c.URL, VMRef: ref, Machine: &inventory.Machine{Platform: "vmware", OS: "Debian",
			Firmware: "bios", CPUs: 2, MemoryMB: 2048, Disks: []inventory.Disk{{Name: "sda", Size: 20 << 30, Boot: true}}}}, "127.0.0.1")
		return nil
	}
	t0 := time.Now()
	_, bb := must("POST", "/api/jobs/batch", admin, `{"connection":"vc-batch","selects":[{"q":"new-"}],"setup":{"destination":"dest-hci-001"}}`, 202)
	var bt Batch
	json.Unmarshal(bb, &bt)
	start := time.Since(t0)
	var lockMax time.Duration
	for bt.State == "running" && time.Since(t0) < 10*time.Minute {
		time.Sleep(200 * time.Millisecond)
		t1 := time.Now()
		m.mu.Lock()
		m.mu.Unlock()
		if d := time.Since(t1); d > lockMax {
			lockMax = d
		}
		_, b := must("GET", "/api/jobs/batch/"+bt.ID, admin, "", 200)
		bt = Batch{}
		json.Unmarshal(b, &bt)
	}
	logf("BATCH add of %d: answered in %s, all added in %s (%d added, %d refused, %d at once at the end); longest wait for the lock meanwhile %s",
		bt.Total, ms(start), time.Since(t0).Round(time.Millisecond), bt.Added, bt.Refused, bt.Parallel, ms(lockMax))

	// Archive sweep.
	m.mu.Lock()
	k := 0
	for _, j := range m.Jobs {
		if j.State == "done" && k%2 == 0 {
			for p := range j.Passes {
				j.Passes[p].Start = time.Now().Add(-40 * 24 * time.Hour) // finished long ago
			}
		}
		k++
	}
	m.archiveNow = true
	t0 = time.Now()
	na := m.archiveTick(time.Now())
	sweep := time.Since(t0)
	left := len(m.Jobs)
	m.mu.Unlock()
	logf("ARCHIVE sweep: %d archived in %s under the lock; %d jobs left", na, ms(sweep), left)

	// Backup.
	var bsize int
	bk := medianOf(3, func() time.Duration {
		d, b := must("GET", "/api/backup", admin, "", 200)
		bsize = len(b)
		return d
	})
	var gz bytes.Buffer
	_ = gz
	logf("BACKUP %s in %s", mib(int64(bsize)), ms(bk))
	h2 := heapNow()
	logf("MEM heap at the end: %s", mib(int64(h2-h0)))
	// Start-up on that data directory (one file per job and node).
	dir := m.cfg.DataDir
	m.Close()
	liveManagers.Delete(dir)
	runtime.GC()
	h3 := heapNow()
	t2 := time.Now()
	m2, err := New(Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	up := time.Since(t2)
	logf("START %d jobs, %d nodes read in %s; heap after the start %s; first save wrote %d files", len(m2.Jobs), len(m2.Nodes), ms(up), mib(int64(heapNow()-h3)), m2.sf.last.Files)
	m2.Close()
	_ = http.StatusOK
}
