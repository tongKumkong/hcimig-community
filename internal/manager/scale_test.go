package manager

// Scale harness: what the manager costs at hundreds and thousands of
// machines. Skipped unless HCIMIG_SCALE=1 (it takes minutes and a few GB):
//
//	HCIMIG_SCALE=1 scripts/go.sh test ./internal/manager/ -run Scale -count=1 -v
//
// HCIMIG_SCALE_SIZES="100,1000,5000" chooses the numbers of jobs. Every job
// has a source and a destination VM node (5,000 jobs = 10,000 nodes); there
// are also 300 platform connections (30 with a collector reading 100 VMs),
// 100 HCI destinations and 500 ESXi hosts the VMware sources are spread over.

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/compat"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware"
)

func scaleOn(t *testing.T) {
	t.Helper()
	if os.Getenv("HCIMIG_SCALE") != "1" {
		t.Skip("scale harness: set HCIMIG_SCALE=1")
	}
}

func scaleSizes() []int {
	s := os.Getenv("HCIMIG_SCALE_SIZES")
	if s == "" {
		s = "100,1000,5000"
	}
	var out []int
	for _, f := range strings.Split(s, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(f)); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

func newScaleManager(t *testing.T, dir string) *Manager {
	t.Helper()
	m, err := New(Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: dir, LogOut: io.Discard, Version: "2026.12.02.0900"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.store.closeAll)
	t.Cleanup(m.Close)
	return m
}

const (
	scaleHosts = 500 // ESXi hosts the VMware sources run on
	scaleDests = 100 // HCI destinations
	scaleConns = 300 // platform connections
	scaleCols  = 30  // of them with a collector
	colVMs     = 100 // VMs each collector reads
)

// A line as long as the console's job log lines usually are.
func scaleLine(i int) string {
	return fmt.Sprintf("12-02 10:%02d:%02d pass %d: 60.0 GiB compared, 3.1 GiB sent (1.5 GiB on the wire) in 412 s, 0 read errors; limited by reading the source (95%% of the time)", i%60, (i*7)%60, i%9)
}

func fakeReport(kind, target string, n int) *compat.Report {
	r := &compat.Report{Kind: kind, Target: target, Product: "Sangfor HCI", Version: "6.12.0", Tested: true, When: time.Now(), Verdict: compat.Ready}
	for i := 0; i < n; i++ {
		r.Checks = append(r.Checks, compat.Check{ID: fmt.Sprintf("check-%d", i), Title: "The account may create VMs on the datastore", Status: compat.OK,
			Detail: "3 datastores, 2.1 TB free; policy 2_replica; switch DefaultEdge with 4 port groups", DurMS: 120})
	}
	return r
}

var scaleStates = []struct {
	state string
	share int // percent
	logs  int
}{{"new", 8, 10}, {"provisioned", 8, 15}, {"ready", 20, 25}, {"syncing", 4, 40}, {"synced", 30, 60}, {"failed", 10, 60}, {"done", 20, 120}}

func stateFor(i, n int) (string, int) {
	p := i * 100 / n
	acc := 0
	for _, s := range scaleStates {
		acc += s.share
		if p < acc {
			return s.state, s.logs
		}
	}
	return "done", 120
}

// scaleFill puts n jobs (and their 2n nodes), the connections and the
// destinations into m, the way they look after weeks of running.
func scaleFill(m *Manager, n int) {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	for d := 0; d < scaleDests; d++ {
		name := fmt.Sprintf("hci-%03d", d)
		m.Conns[name] = &Connection{Name: name, Kind: "hci", URL: fmt.Sprintf("https://10.%d.0.10", d), User: "admin", Check: fakeReport("hci", name, 7), password: "x"}
		m.Dests["dest-"+name] = &Destination{Name: "dest-" + name, Driver: "hci", Params: map[string]string{"connection": name, "storage": "DS1", "storage_policy": "2_replica", "network": "DefaultEdge/vlan10"},
			Check: fakeReport("hci-destination", "dest-"+name, 7), Image: &ImageState{State: "ready", Name: "hcimig-boot-2026.12.02.iso", Datastore: "DS1", Result: "uploaded", When: now}}
	}
	for c := 0; c < scaleConns; c++ {
		name := fmt.Sprintf("vc-%03d", c)
		kind := []string{"vsphere", "vsphere", "vsphere", "hyperv", "nutanix"}[c%5]
		cn := &Connection{Name: name, Kind: kind, URL: fmt.Sprintf("https://vc%03d.example.local", c), User: "administrator@vsphere.local", Check: fakeReport(kind, name, 12), password: "x"}
		if c < scaleCols {
			kind = "vsphere"
			cn.Kind = kind
			col := &Node{ID: fmt.Sprintf("col-%03d", c), Kind: "collector", Name: "hcimig-collector-" + name, Secret: proto.NewToken(), LastSeen: now, wasOn: true, wake: make(chan struct{}, 1), Version: "2026.12.02.0900", IPs: []string{"10.1.0.5"}}
			cn.Collector = &Collector{Name: col.Name, State: "ready", NodeID: col.ID, Place: "cluster-1", Datastore: "ds-1", Network: "VM Network", Built: "2026.12.02.0900"}
			st := collector.Status{Collector: true}
			for v := 0; v < colVMs; v++ {
				ref := fmt.Sprintf("vm-%d", 1000+v)
				cn.Collector.VMs = append(cn.Collector.VMs, CollectorVM{VM: ref, Name: fmt.Sprintf("srv-%03d-%03d", c, v)})
				st.VMs = append(st.VMs, collector.VMStatus{VM: ref, Connection: name, Name: fmt.Sprintf("srv-%03d-%03d", c, v), Running: true, Since: now})
			}
			col.Status, _ = json.Marshal(st)
			m.Nodes[col.ID] = col
		}
		m.Conns[name] = cn
	}
	for i := 0; i < n; i++ {
		state, logs := stateFor(i, n)
		name := fmt.Sprintf("app-%05d", i)
		mach := &inventory.Machine{Hostname: name, Platform: "vmware", Host: fmt.Sprintf("esx-%03d.dc1.example.local", i%scaleHosts), OS: "Ubuntu 22.04.5 LTS", Firmware: "bios", CPUs: 4, MemoryMB: 8192,
			Disks: []inventory.Disk{{Index: 0, Name: "Hard disk 1", Size: 60 << 30, Boot: true, Bootable: true, Table: "gpt"}, {Index: 1, Name: "Hard disk 2", Size: 200 << 30, Table: "gpt"}},
			NICs:  []inventory.NIC{{Name: "Network adapter 1", MAC: fmt.Sprintf("00:50:56:%02x:%02x:%02x", i>>16&255, i>>8&255, i&255), Network: "VM Network", Addrs: []string{fmt.Sprintf("10.20.%d.%d/16", i/250, i%250+1)}}},
			Notes: []string{"VMware Tools is installed: uninstall it after the first start on HCI"}}
		var files *inventory.AgentFiles
		if i%5 == 4 {
			// An agent inside the machine: the platform host is not known.
			mach.Platform, mach.Host = "linux", ""
			files = linuxFiles()
		}
		src := &Node{ID: "s" + proto.NewToken()[:9], Kind: "agent", Name: name, Secret: proto.NewToken(), Remote: "10.20.0.1:50000", Version: "2026.12.02.0900", Machine: mach,
			MACs: []string{mach.NICs[0].MAC}, IPs: []string{fmt.Sprintf("10.20.%d.%d", i/250, i%250+1)}, LastSeen: now, wasOn: true, wake: make(chan struct{}, 1), AgentFiles: files}
		if mach.Platform == "vmware" {
			src.Via = fmt.Sprintf("hcimig-collector-vc-%03d", i%scaleCols)
		}
		m.Nodes[src.ID] = src
		rcv := &Node{ID: "r" + proto.NewToken()[:9], Kind: "receiver", Name: "hcimig-" + name, Secret: proto.NewToken(), Remote: "10.30.0.1:50000", Version: "2026.12.02.0900",
			MACs: []string{fmt.Sprintf("fe:fc:fe:%02x:%02x:%02x", i>>16&255, i>>8&255, i&255)}, IPs: []string{fmt.Sprintf("10.30.%d.%d", i/250, i%250+1)}, DiskMB: []int64{61440, 204800}, DiskData: []bool{false, false},
			LastSeen: now, wasOn: true, wake: make(chan struct{}, 1), Run: "run-" + name,
			Status: json.RawMessage(`{"run":"run-` + name + `","state":"waiting","disks":[{"dev":"/dev/vda","mb":61440},{"dev":"/dev/vdb","mb":204800}],"version":"2026.12.02.0900","uptime_s":86400}`)}
		m.Nodes[rcv.ID] = rcv
		j := &Job{ID: "j" + proto.NewToken()[:9], Name: name + "_20261202-0846", SourceNode: src.ID, Destination: fmt.Sprintf("dest-hci-%03d", i%scaleDests), Token: proto.NewToken(), Path: "auto",
			Params: map[string]string{"disk_bus": "virtio"}, Freeze: true, SourceAfter: "shutdown", ShutdownSrc: true, StartDest: true, AutoStart: true, State: state,
			Created: now.Add(-time.Duration(n-i) * time.Minute)}
		j.Spec = dest.SpecFor(mach, j.Name, false)
		src.JobID = j.ID
		if state != "new" {
			j.VM = &dest.VM{ID: strconv.Itoa(4000000 + i), Name: j.Name, MACs: rcv.MACs}
			pa := now.Add(-time.Hour)
			if state == "provisioned" {
				// Its new VM is starting now (one started an hour ago and
				// silent since is late: vm-late, a problem).
				pa = now.Add(-time.Minute)
			}
			j.ProvisionedAt, j.ReportInSec = &pa, 75
		}
		if state == "new" || state == "provisioned" {
			rcv.LastSeen = now.Add(-time.Hour) // an old VM of an earlier try, offline
		} else {
			j.Receiver, rcv.JobID = rcv.ID, j.ID
		}
		passes := map[string]int{"syncing": 2, "synced": 2, "failed": 2, "done": 3}[state]
		for p := 0; p < passes; p++ {
			ps := Pass{Start: now.Add(-time.Duration(passes-p) * time.Hour), Seconds: 595, OK: true, Compared: 260 << 30, Changed: 3 << 30, Wire: 1 << 30, Written: 1 << 20, Network: "ens18 keeps 10.20.0.5/16", Virtio: true}
			if state == "done" && p == passes-1 {
				ps.Final, ps.Finalized, ps.Cutover = true, true, 67
				ps.Finalize = strings.Repeat("[finalize] Linux root on /dev/sda1: Ubuntu 22.04.5 LTS; initramfs rebuilt with virtio_blk virtio_pci; netplan ens160 -> ens18\n", 25)
			}
			if state == "failed" && p == passes-1 {
				ps.OK, ps.Error = false, "the source stopped reporting during the copy: check that it is on and that hcimig still runs on it (what was copied is kept)"
			}
			if state == "syncing" && p == passes-1 {
				ps.OK, ps.Seconds = false, 0
			}
			j.Passes = append(j.Passes, ps)
		}
		j.PassNo = len(j.Passes)
		if state == "synced" || state == "done" {
			j.Memo = &transfer.PassMemo{Seal: proto.NewToken(), BlockSize: 4 << 20, Tokens: []string{proto.NewToken(), proto.NewToken()}, Sizes: []int64{60 << 30, 200 << 30}, Changes: []string{"52 d3 2c ... /8812", "52 d3 2c ... /8813"}}
		}
		if state == "syncing" {
			j.Progress = &transfer.Progress{Disk: 0, Disks: 2, DiskSize: 60 << 30, Scanned: 20 << 30, SentBytes: 1 << 30, WireBytes: 512 << 20, TotalSize: 260 << 30, TotalDone: 20 << 30, Phase: "syncing", ReadMS: 120000, ReadBytes: 20 << 30, Mode: "direct", Secure: "TLS 1.3", Effort: 1}
		}
		if state == "failed" {
			j.Detail, j.FailedStep = "the source stopped reporting during the copy: check that it is on and that hcimig still runs on it (what was copied is kept)", "pass.done"
		}
		if state == "done" {
			j.Detail = "the new VM runs on HCI; guest tools: running"
			rcv.LastSeen = now.Add(-24 * time.Hour)
		}
		for l := 0; l < logs; l++ {
			j.Log = append(j.Log, scaleLine(l))
		}
		m.track(j)
		m.Jobs[j.ID] = j
	}
}

// ---------------------------------------------------------------------------
// helpers

type countW struct{ n int64 }

func (c *countW) Write(b []byte) (int, error) { c.n += int64(len(b)); return len(b), nil }

func median(ds []time.Duration) time.Duration {
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(a, b int) bool { return s[a] < s[b] })
	return s[len(s)/2]
}

func pct(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(a, b int) bool { return s[a] < s[b] })
	i := int(float64(len(s)-1) * p)
	return s[i]
}

func heapNow() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func allocsOf(f func()) (n uint64, bytes uint64) {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.Mallocs - a.Mallocs, b.TotalAlloc - a.TotalAlloc
}

func ms(d time.Duration) string { return fmt.Sprintf("%.2f ms", float64(d.Microseconds())/1000) }

func mib(n int64) string { return fmt.Sprintf("%.2f MiB", float64(n)/(1<<20)) }

// latencies runs f for dur, back to back, and returns how long each took.
func latencies(dur time.Duration, f func()) []time.Duration {
	var out []time.Duration
	end := time.Now().Add(dur)
	for time.Now().Before(end) {
		t0 := time.Now()
		f()
		out = append(out, time.Since(t0))
	}
	return out
}

// ---------------------------------------------------------------------------
// 1, 2, 3, 4, 7: state, saving, scheduler, node requests, memory

func TestScaleManager(t *testing.T) {
	scaleOn(t)
	for _, n := range scaleSizes() {
		t.Run(fmt.Sprint(n), func(t *testing.T) { scaleOne(t, n) })
	}
}

func scaleOne(t *testing.T, n int) {
	dir := t.TempDir()
	m := newScaleManager(t, dir)
	h0 := heapNow()
	scaleFill(m, n)
	h1 := heapNow()
	logf := func(f string, a ...interface{}) { t.Logf("[%d jobs] "+f, append([]interface{}{n}, a...)...) }
	logf("nodes %d, jobs %d, connections %d, destinations %d", len(m.Nodes), len(m.Jobs), len(m.Conns), len(m.Dests))
	logf("MEM heap held by the state: %s (%.1f KiB per job incl. its 2 nodes)", mib(int64(h1-h0)), float64(h1-h0)/1024/float64(n))

	// --- 1. GET /api/state
	var holds, encs []time.Duration
	var size int64
	for i := 0; i < 5; i++ {
		t0 := time.Now()
		v := m.View() // the lock is held for all of View
		holds = append(holds, time.Since(t0))
		cw := &countW{}
		t1 := time.Now()
		json.NewEncoder(cw).Encode(v) // outside the lock (reads the live jobs: a data race)
		encs = append(encs, time.Since(t1))
		size = cw.n
	}
	na, nb := allocsOf(func() { json.NewEncoder(io.Discard).Encode(m.View()) })
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	json.NewEncoder(zw).Encode(m.View())
	zw.Close()
	logf("STATE /api/state: %s (gzip %s); View() under lock %s; JSON encode %s; %d allocations, %s allocated per request",
		mib(size), mib(int64(gz.Len())), ms(median(holds)), ms(median(encs)), na, mib(int64(nb)))
	var parts []string
	var viewParts map[string]json.RawMessage
	json.Unmarshal(m.View(), &viewParts)
	for key, b := range viewParts {
		if len(b) > 10<<10 {
			parts = append(parts, fmt.Sprintf("%s %s", key, mib(int64(len(b)))))
		}
	}
	sort.Strings(parts)
	logf("STATE parts over 10 KiB: %s", strings.Join(parts, ", "))
	m.mu.Lock()
	t0c := time.Now()
	m.connView()
	logf("STATE connView alone (also inside every look of the watcher): %s", ms(time.Since(t0c)))
	m.mu.Unlock()
	// Through the real handler, as a browser asks.
	srvH := m.Handler()
	req := func() *http.Request {
		r := httptest.NewRequest("GET", "/api/state", nil)
		r.Header.Set("Authorization", "Bearer "+m.Admin)
		return r
	}
	var hs []time.Duration
	for i := 0; i < 3; i++ {
		rec := httptest.NewRecorder()
		t0 := time.Now()
		srvH.ServeHTTP(rec, req())
		hs = append(hs, time.Since(t0))
	}
	logf("STATE handler end to end (no network): %s", ms(median(hs)))
	var looks []time.Duration
	w := newStateLook()
	for i := 0; i < 5; i++ {
		t0 := time.Now()
		m.changedSince(w)
		looks = append(looks, time.Since(t0))
	}
	logf("EVENTS a look for changes (once a second while a console is open): %s", ms(median(looks)))
	// Does the fingerprint change by itself? A node's poll moves LastSeen.
	var anyRcv *Node
	for _, nd := range m.Nodes {
		if nd.Kind == "receiver" && nd.online() {
			anyRcv = nd
			break
		}
	}
	m.poll(anyRcv.ID, anyRcv.Secret, nil, 0)
	logf("EVENTS one idle poll by one node is a change (every open console re-fetches /api/state): %v", m.changedSince(w))

	// --- 2. save and start-up
	var saves, whole []time.Duration
	for i := 0; i < 3; i++ {
		m.mu.Lock()
		t0 := time.Now()
		m.encodeState()
		saves = append(saves, time.Since(t0))
		m.save()
		m.mu.Unlock()
		t0 = time.Now()
		m.Flush()
		whole = append(whole, time.Since(t0))
	}
	fi, _ := os.Stat(filepath.Join(dir, "state.json"))
	logf("SAVE state.json %s; lock held to encode it %s; a whole write (encode, write, fsync, rename) %s", mib(fi.Size()), ms(median(saves)), ms(median(whole)))
	t0 := time.Now()
	m2, err := New(Config{DataDir: dir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: dir, LogOut: io.Discard, Version: "2026.12.02.0900"})
	if err != nil {
		t.Fatal(err)
	}
	logf("START New() loading that state (incl. its own save): %s", ms(time.Since(t0)))
	m2.store.closeAll()
	m2 = nil

	// saves per event
	before := atomic.LoadInt64(&saveCount)
	t0 = time.Now()
	nn, err := m.register(&RegisterReq{Kind: "agent", Name: "late-source", Version: "x", Machine: &inventory.Machine{Hostname: "late", Platform: "linux", OS: "Debian 12", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
		Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}}, NICs: []inventory.NIC{{Name: "eth0", MAC: "02:00:00:00:00:01"}}}}, "10.9.9.9:1")
	if err != nil {
		t.Fatal(err)
	}
	reg := time.Since(t0)
	logf("NODE register one source: %s, %d change(s) marked", ms(reg), atomic.LoadInt64(&saveCount)-before)
	before = atomic.LoadInt64(&saveCount)
	t0 = time.Now()
	nj, err := m.CreateJob(&Job{SourceNode: nn.ID, Destination: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	logf("JOB CreateJob one: %s, %d change(s) marked", ms(time.Since(t0)), atomic.LoadInt64(&saveCount)-before)
	m.Action(nj.ID, "delete", "")

	// --- 4. node requests
	var running []*Job
	m.mu.Lock()
	for _, j := range m.Jobs {
		if j.State == "syncing" {
			running = append(running, j)
		}
	}
	m.mu.Unlock()
	srcOf := func(j *Job) *Node { m.mu.Lock(); defer m.mu.Unlock(); return m.Nodes[j.SourceNode] }
	k := 0
	progress := func() {
		j := running[k%len(running)]
		k++
		s := srcOf(j)
		p := *j.Progress
		if err := m.report(s.ID, s.Secret, &Report{Job: j.ID, Progress: &p, Pass: j.PassNo}); err != nil {
			t.Errorf("progress report refused: %v", err)
		}
	}
	before = atomic.LoadInt64(&saveCount)
	base := latencies(2*time.Second, progress)
	logf("NODE progress report alone: %d/s, p50 %s p99 %s max %s, %d change(s) marked", len(base)/2, ms(pct(base, .5)), ms(pct(base, .99)), ms(pct(base, 1)), atomic.LoadInt64(&saveCount)-before)
	// Four open consoles that re-fetch on every "changed" (once a second here).
	stop := make(chan struct{})
	var wg sync.WaitGroup
	tabs := func(count int, every time.Duration) {
		for i := 0; i < count; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := newStateLook()
				for {
					select {
					case <-stop:
						return
					default:
					}
					rec := httptest.NewRecorder()
					srvH.ServeHTTP(rec, req())
					m.changedSince(w)
					time.Sleep(every)
				}
			}()
		}
	}
	tabs(4, time.Second)
	loaded := latencies(4*time.Second, progress)
	close(stop)
	wg.Wait()
	logf("NODE progress report while 4 consoles refresh each second: p50 %s p99 %s max %s", ms(pct(loaded, .5)), ms(pct(loaded, .99)), ms(pct(loaded, 1)))

	// Polls through the real handler (no network), commands answered at once.
	oldWait := PollWait
	PollWait = 0
	var nodes []*Node
	m.mu.Lock()
	for _, nd := range m.Nodes {
		if nd.Kind == "receiver" || nd.Kind == "agent" {
			nodes = append(nodes, nd)
		}
	}
	m.mu.Unlock()
	pollReq := func(nd *Node) {
		body := `{}`
		if nd.Kind == "receiver" {
			body = `{"status":` + string(nd.Status) + `}`
		}
		r := httptest.NewRequest("POST", "/api/node/poll", strings.NewReader(body))
		r.Header.Set("X-Hcimig-Node", nd.ID+":"+nd.Secret)
		rec := httptest.NewRecorder()
		srvH.ServeHTTP(rec, r)
		if rec.Code != 200 {
			t.Errorf("poll answered %d: %s", rec.Code, rec.Body.String())
		}
	}
	pk := 0
	pl := latencies(2*time.Second, func() { pollReq(nodes[pk%len(nodes)]); pk++ })
	var par int64
	stop2 := make(chan struct{})
	var wg2 sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg2.Add(1)
		go func(g int) {
			defer wg2.Done()
			for i := g; ; i += 8 {
				select {
				case <-stop2:
					return
				default:
				}
				pollReq(nodes[i%len(nodes)])
				atomic.AddInt64(&par, 1)
			}
		}(g)
	}
	time.Sleep(2 * time.Second)
	close(stop2)
	wg2.Wait()
	PollWait = oldWait
	logf("NODE poll handler: one at a time %d/s (p50 %s, p99 %s); 8 at once %d/s. Needed: %d nodes every 20 s = %d/s",
		len(pl)/2, ms(pct(pl, .5)), ms(pct(pl, .99)), par/2, len(nodes), len(nodes)/20)
	// One end-of-pass report.
	j := running[0]
	s := srcOf(j)
	before = atomic.LoadInt64(&saveCount)
	t0 = time.Now()
	m.report(s.ID, s.Secret, &Report{Job: j.ID, Done: true, Pass: j.PassNo, Result: &transfer.SendResult{}})
	logf("NODE end-of-pass report: %s, %d change(s) marked", ms(time.Since(t0)), atomic.LoadInt64(&saveCount)-before)

	// --- 3. scheduler
	var ticks []time.Duration
	before = atomic.LoadInt64(&saveCount)
	for i := 0; i < 5; i++ {
		t0 := time.Now()
		m.schedulerTick()
		ticks = append(ticks, time.Since(t0))
	}
	logf("TICK schedulerTick, nothing due (every 15 s, lock held throughout): %s, %d change(s) marked in 5 ticks", ms(median(ticks)), atomic.LoadInt64(&saveCount)-before)
	// Everything due at once: every waiting job has a schedule that came.
	m.mu.Lock()
	due := 0
	past := time.Now().Add(-time.Minute)
	for _, j := range m.Jobs {
		if j.State == "ready" || j.State == "synced" || j.State == "failed" {
			j.IntervalMin, j.NextSync = 60, past
			j.RetryAt = nil
			due++
		}
	}
	m.mu.Unlock()
	before = atomic.LoadInt64(&saveCount)
	t0 = time.Now()
	m.schedulerTick()
	t1 := time.Since(t0)
	saves1 := atomic.LoadInt64(&saveCount) - before
	count := func() (syncing, queued, noHost int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, j := range m.Jobs {
			if j.State == "syncing" || j.State == "cutover" {
				syncing++
				if turnKey(m.Nodes[j.SourceNode]) == "" {
					noHost++
				}
			}
			if j.QueuedAt != nil {
				queued++
			}
		}
		return
	}
	sy, qu, nh := count()
	logf("TICK %d schedules due at once: first tick %s with %d change(s) marked under the lock; now %d copies run (%d with no known host, never held back), %d wait their turn",
		due, ms(t1), saves1, sy, nh, qu)
	before = atomic.LoadInt64(&saveCount)
	t0 = time.Now()
	m.schedulerTick()
	logf("TICK next tick with %d waiting (queueTick walks all jobs per waiting job): %s, %d change(s) marked", qu, ms(time.Since(t0)), atomic.LoadInt64(&saveCount)-before)
	fi, _ = os.Stat(filepath.Join(dir, "state.json"))
	logf("SAVE state.json after that: %s", mib(fi.Size()))
	h2 := heapNow()
	logf("MEM heap at the end: %s", mib(int64(h2-h0)))
	// Logs written by the manager itself so far.
	var lb int64
	var lf int
	filepath.Walk(filepath.Join(dir, "logs"), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			lb += fi.Size()
			lf++
		}
		return nil
	})
	m.store.mu.Lock()
	open := len(m.store.files)
	m.store.mu.Unlock()
	logf("LOGS %d files, %s; %d kept open by the log store", lf, mib(lb), open)
}

// ---------------------------------------------------------------------------
// 3. "Save and start" for many jobs: how many VM creations hit one
// destination at once.

type scaleDriver struct {
	mu                  sync.Mutex
	inFlight, maxFlight int
	creates, news       int
	delay               time.Duration
}

func (d *scaleDriver) Check(*dest.VMSpec) error { time.Sleep(d.delay / 4); return nil }
func (d *scaleDriver) Create(s *dest.VMSpec) (*dest.VM, error) {
	d.mu.Lock()
	d.inFlight++
	d.creates++
	if d.inFlight > d.maxFlight {
		d.maxFlight = d.inFlight
	}
	d.mu.Unlock()
	time.Sleep(d.delay)
	d.mu.Lock()
	d.inFlight--
	d.mu.Unlock()
	return &dest.VM{ID: "1", Name: s.Name}, nil
}
func (d *scaleDriver) BootImage(*dest.VM, *dest.VMSpec) error    { time.Sleep(d.delay / 4); return nil }
func (d *scaleDriver) BootDisk(*dest.VM, dest.BootOptions) error { return nil }
func (d *scaleDriver) Manual() bool                              { return false }

func TestScaleSaveAndStartBurst(t *testing.T) {
	scaleOn(t)
	const jobs = 1000
	d := &scaleDriver{delay: 500 * time.Millisecond}
	dest.Register("scale-test", func(map[string]string) (dest.Driver, error) {
		d.mu.Lock()
		d.news++
		d.mu.Unlock()
		return d, nil
	})
	m := newScaleManager(t, t.TempDir())
	scaleFill(m, jobs)
	m.mu.Lock()
	m.Dests["one-hci"] = &Destination{Name: "one-hci", Driver: "scale-test"}
	n := 0
	for _, j := range m.Jobs {
		j.State, j.VM, j.Receiver, j.AutoStart, j.Destination = "new", nil, "", true, "one-hci"
		n++
	}
	m.mu.Unlock()
	before := atomic.LoadInt64(&saveCount)
	t0 := time.Now()
	m.mu.Lock()
	m.autoStartTick()
	m.mu.Unlock()
	waitDone := time.Now().Add(5 * time.Minute)
	for {
		m.mu.Lock()
		left := 0
		for _, j := range m.Jobs {
			if j.State == "new" || j.autoRunning {
				left++
			}
		}
		m.mu.Unlock()
		if left == 0 || time.Now().After(waitDone) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("BURST %d jobs saved with \"Save and start\" to ONE destination: %d VM creations, at most %d at the same moment; %d driver objects (each signs in to HCI anew); all created in %s; %d saves",
		n, d.creates, d.maxFlight, d.news, time.Since(t0).Round(time.Millisecond), atomic.LoadInt64(&saveCount)-before)
}

// ---------------------------------------------------------------------------
// 4. 10,000 nodes waiting in a long poll at the same moment.

func TestScaleLongPolls(t *testing.T) {
	scaleOn(t)
	m := newScaleManager(t, t.TempDir())
	scaleFill(m, 5000)
	var nodes []*Node
	m.mu.Lock()
	for _, nd := range m.Nodes {
		nodes = append(nodes, nd)
	}
	m.mu.Unlock()
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	const conc = 2000
	g0 := runtime.NumGoroutine()
	h0 := heapNow()
	// Direct calls first: the manager's own part of a waiting poll.
	var wg sync.WaitGroup
	for _, nd := range nodes {
		wg.Add(1)
		go func(nd *Node) { defer wg.Done(); m.poll(nd.ID, nd.Secret, nil, 3*time.Second) }(nd)
	}
	time.Sleep(1500 * time.Millisecond)
	g1 := runtime.NumGoroutine()
	h1 := heapNow()
	wg.Wait()
	t.Logf("POLL %d nodes waiting in poll() at once: %d goroutines, %s heap (%.1f KiB per waiting node, without HTTP)", len(nodes), g1-g0, mib(int64(h1-h0)), float64(h1-h0)/1024/float64(len(nodes)))
	// Through HTTP (client and server in this process, keep-alive).
	tr := &http.Transport{MaxIdleConnsPerHost: conc, MaxConnsPerHost: 0}
	cl := &http.Client{Transport: tr, Timeout: time.Minute}
	oldWait := PollWait
	PollWait = 4 * time.Second
	defer func() { PollWait = oldWait }()
	g0, h0 = runtime.NumGoroutine(), heapNow()
	var okN, failN int64
	for i := 0; i < conc; i++ {
		wg.Add(1)
		go func(nd *Node) {
			defer wg.Done()
			r, _ := http.NewRequest("POST", srv.URL+"/api/node/poll", strings.NewReader(`{}`))
			r.Header.Set("X-Hcimig-Node", nd.ID+":"+nd.Secret)
			resp, err := cl.Do(r)
			if err != nil {
				atomic.AddInt64(&failN, 1)
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			atomic.AddInt64(&okN, 1)
		}(nodes[i])
	}
	time.Sleep(2500 * time.Millisecond)
	g1, h1 = runtime.NumGoroutine(), heapNow()
	wg.Wait()
	t.Logf("POLL %d HTTP long polls at once (plain HTTP, client in the same process): %d goroutines, %s heap (%.1f KiB per poll, client side included); %d ok %d failed",
		conc, g1-g0, mib(int64(h1-h0)), float64(h1-h0)/1024/conc, okN, failN)
}

// ---------------------------------------------------------------------------
// 5. A vCenter with 20,000 VMs: what listing them costs.

type vcFake struct {
	n     int
	calls int64
	bytes int64
	vms   []string // per VM: its <objects> XML
}

var reTok = regexp.MustCompile(`<token>([^<]*)</token>`)

func vcDevices(i int) string {
	var b strings.Builder
	dev := func(typ string, key int, inner string) {
		fmt.Fprintf(&b, `<VirtualDevice xsi:type="%s"><key>%d</key><deviceInfo><label>%s %d</label><summary>%s summary text of the device as vCenter returns it</summary></deviceInfo>%s</VirtualDevice>`, typ, key, typ, key, typ, inner)
	}
	dev("VirtualIDEController", 200, `<busNumber>0</busNumber>`)
	dev("VirtualIDEController", 201, `<busNumber>1</busNumber>`)
	dev("VirtualPS2Controller", 300, `<busNumber>0</busNumber><device>600</device><device>700</device>`)
	dev("VirtualPCIController", 100, `<busNumber>0</busNumber><device>500</device><device>12000</device><device>1000</device><device>4000</device>`)
	dev("VirtualSIOController", 400, `<busNumber>0</busNumber>`)
	dev("VirtualKeyboard", 600, `<controllerKey>300</controllerKey><unitNumber>0</unitNumber>`)
	dev("VirtualPointingDevice", 700, `<backing xsi:type="VirtualPointingDeviceDeviceBackingInfo"><deviceName></deviceName><useAutoDetect>false</useAutoDetect><hostPointingDevice>autodetect</hostPointingDevice></backing><controllerKey>300</controllerKey><unitNumber>1</unitNumber>`)
	dev("VirtualMachineVideoCard", 500, `<controllerKey>100</controllerKey><unitNumber>0</unitNumber><videoRamSizeInKB>8192</videoRamSizeInKB><numDisplays>1</numDisplays><useAutoDetect>false</useAutoDetect><enable3DSupport>false</enable3DSupport><use3dRenderer>automatic</use3dRenderer><graphicsMemorySizeInKB>262144</graphicsMemorySizeInKB>`)
	dev("VirtualMachineVMCIDevice", 12000, `<controllerKey>100</controllerKey><unitNumber>17</unitNumber><id>-1</id><allowUnrestrictedCommunication>false</allowUnrestrictedCommunication><filterEnable>true</filterEnable>`)
	dev("ParaVirtualSCSIController", 1000, `<controllerKey>100</controllerKey><unitNumber>3</unitNumber><busNumber>0</busNumber><device>2000</device><device>2001</device><hotAddRemove>true</hotAddRemove><sharedBus>noSharing</sharedBus><scsiCtlrUnitNumber>7</scsiCtlrUnitNumber>`)
	for d := 0; d < 2; d++ {
		dev("VirtualDisk", 2000+d, fmt.Sprintf(`<backing xsi:type="VirtualDiskFlatVer2BackingInfo"><fileName>[datastore-%02d] app-%05d/app-%05d_%d.vmdk</fileName><datastore type="Datastore">datastore-%d</datastore><backingObjectId></backingObjectId><diskMode>persistent</diskMode><split>false</split><writeThrough>false</writeThrough><thinProvisioned>true</thinProvisioned><uuid>6000C29a-1b2c-3d4e-5f60-%012d</uuid><contentId>a1b2c3d4e5f60718293a4b5c6d7e8f90</contentId><changeId>52 d3 2c 1a 0b 9e 4f 77-8a 6b 5c 4d 3e 2f 10 01/%d</changeId><digestEnabled>false</digestEnabled><sharing>sharingNone</sharing></backing><controllerKey>1000</controllerKey><unitNumber>%d</unitNumber><capacityInKB>%d</capacityInKB><capacityInBytes>%d</capacityInBytes><shares><shares>1000</shares><level>normal</level></shares><storageIOAllocation><limit>-1</limit><shares><shares>1000</shares><level>normal</level></shares><reservation>0</reservation></storageIOAllocation><diskObjectId>%d-%d</diskObjectId><nativeUnmanagedLinkedClone>false</nativeUnmanagedLinkedClone>`,
			i%40, i, i, d, i%40, i, 8800+d, d, int64(60<<20)*(int64(d)+1), int64(60<<30)*(int64(d)+1), i, 2000+d))
	}
	dev("VirtualCdrom", 3002, `<backing xsi:type="VirtualCdromRemotePassthroughBackingInfo"><deviceName></deviceName><useAutoDetect>false</useAutoDetect><exclusive>false</exclusive></backing><connectable><migrateConnect>unset</migrateConnect><startConnected>false</startConnected><allowGuestControl>true</allowGuestControl><connected>false</connected><status>untried</status></connectable><controllerKey>201</controllerKey><unitNumber>0</unitNumber>`)
	dev("VirtualVmxnet3", 4000, fmt.Sprintf(`<backing xsi:type="VirtualEthernetCardDistributedVirtualPortBackingInfo"><port><switchUuid>50 2a 7b 1c 9d 3e 4f 50-61 72 83 94 a5 b6 c7 d8</switchUuid><portgroupKey>dvportgroup-%d</portgroupKey><portKey>%d</portKey><connectionCookie>%d</connectionCookie></port></backing><connectable><migrateConnect>unset</migrateConnect><startConnected>true</startConnected><allowGuestControl>true</allowGuestControl><connected>true</connected><status>ok</status></connectable><slotInfo xsi:type="VirtualDevicePciBusSlotInfo"><pciSlotNumber>192</pciSlotNumber></slotInfo><controllerKey>100</controllerKey><unitNumber>7</unitNumber><addressType>assigned</addressType><macAddress>00:50:56:%02x:%02x:%02x</macAddress><wakeOnLanEnabled>true</wakeOnLanEnabled><resourceAllocation><reservation>0</reservation><share><shares>50</shares><level>normal</level></share><limit>-1</limit></resourceAllocation><uptCompatibilityEnabled>true</uptCompatibilityEnabled>`,
		i%30, i, 100000+i, i>>16&255, i>>8&255, i&255))
	return b.String()
}

func newVCFake(n int) *vcFake {
	f := &vcFake{n: n}
	for i := 0; i < n; i++ {
		p := func(name, v string) string { return `<propSet><name>` + name + `</name>` + v + `</propSet>` }
		f.vms = append(f.vms, `<objects><obj type="VirtualMachine">vm-`+strconv.Itoa(1000+i)+`</obj>`+
			p("name", sval("xsd:string", fmt.Sprintf("app-%05d", i)))+p("runtime.powerState", sval("VirtualMachinePowerState", "poweredOn"))+
			p("config.guestFullName", sval("xsd:string", "Ubuntu Linux (64-bit)"))+p("config.hardware.numCPU", sval("xsd:int", "4"))+
			p("config.hardware.memoryMB", sval("xsd:int", "8192"))+p("config.template", sval("xsd:boolean", "false"))+
			p("config.changeTrackingEnabled", sval("xsd:boolean", "true"))+
			p("config.hardware.device", `<val xsi:type="ArrayOfVirtualDevice">`+vcDevices(i)+`</val>`)+`</objects>`)
	}
	return f
}

func (f *vcFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	body := string(b)
	mm := reMethod.FindStringSubmatch(body)
	if mm == nil {
		http.Error(w, "bad", 400)
		return
	}
	atomic.AddInt64(&f.calls, 1)
	method, out := mm[1], ""
	page := func(from int) string {
		to := from + 100
		if to > f.n {
			to = f.n
		}
		s := "<returnval>" + strings.Join(f.vms[from:to], "")
		if to < f.n {
			s += "<token>" + strconv.Itoa(to) + "</token>"
		}
		return s + "</returnval>"
	}
	switch method {
	case "RetrieveServiceContent":
		out = `<returnval><rootFolder type="Folder">group-d1</rootFolder><propertyCollector type="PropertyCollector">propertyCollector</propertyCollector><viewManager type="ViewManager">ViewManager</viewManager><about><name>VMware vCenter Server</name><fullName>VMware vCenter Server 7.0.3 build-1</fullName><version>7.0.3</version><build>1</build><apiType>VirtualCenter</apiType><apiVersion>7.0</apiVersion></about><sessionManager type="SessionManager">SessionManager</sessionManager><fileManager type="FileManager">FileManager</fileManager></returnval>`
	case "Login":
		w.Header().Add("Set-Cookie", `vmware_soap_session="s1"; Path=/; HttpOnly; Secure;`)
		out = `<returnval><key>k</key></returnval>`
	case "Logout", "DestroyView":
	case "CreateContainerView":
		out = `<returnval type="ContainerView">session[1]view-1</returnval>`
	case "RetrievePropertiesEx":
		out = page(0)
	case "ContinueRetrievePropertiesEx":
		from, _ := strconv.Atoi(reTok.FindStringSubmatch(body)[1])
		out = page(from)
	default:
		http.Error(w, "not in the fake: "+method, 500)
		return
	}
	w.Header().Set("Content-Type", "text/xml")
	s := fmt.Sprintf(`<?xml version="1.0"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema"><soapenv:Body><%sResponse xmlns="urn:vim25">%s</%sResponse></soapenv:Body></soapenv:Envelope>`, method, out, method)
	atomic.AddInt64(&f.bytes, int64(len(s)))
	io.WriteString(w, s)
}

func TestScaleVCenterList(t *testing.T) {
	scaleOn(t)
	for _, n := range []int{2000, 20000} {
		f := newVCFake(n)
		srv := httptest.NewTLSServer(f)
		m := newScaleManager(t, t.TempDir())
		m.mu.Lock()
		m.Conns["vc"] = &Connection{Name: "vc", Kind: "vsphere", URL: srv.URL, User: "administrator@vsphere.local", password: "pw"}
		m.mu.Unlock()
		h0 := heapNow()
		var peak uint64
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				if ms.HeapInuse > peak {
					peak = ms.HeapInuse
				}
				select {
				case <-stop:
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		}()
		r := httptest.NewRequest("GET", "/api/connections/vc/vms", nil)
		r.Header.Set("Authorization", "Bearer "+m.Admin)
		rec := httptest.NewRecorder()
		t0 := time.Now()
		m.Handler().ServeHTTP(rec, r)
		took := time.Since(t0)
		close(stop)
		<-done
		var out struct {
			VMs []map[string]interface{} `json:"vms"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		t.Logf("VCENTER %d VMs: GET /api/connections/<vc>/vms %s, %d SOAP calls (pages of 100), %s of XML received, peak heap %s above idle, %s of JSON to the browser, %d rows; nothing cached (the next request does it all again)",
			n, took.Round(time.Millisecond), atomic.LoadInt64(&f.calls), mib(atomic.LoadInt64(&f.bytes)), mib(int64(peak-h0)), mib(int64(rec.Body.Len())), len(out.VMs))
		// The same list through the vmware package alone (no JSON).
		cl, err := vmware.Connect(vmware.Config{URL: srv.URL, User: "u", Password: "p"})
		if err != nil {
			t.Fatal(err)
		}
		t0 = time.Now()
		vms, err := cl.ListVMs()
		if err != nil || len(vms) != n {
			t.Fatalf("%v %d", err, len(vms))
		}
		t.Logf("VCENTER %d VMs: vmware.ListVMs alone %s", n, time.Since(t0).Round(time.Millisecond))
		cl.Close()
		srv.Close()
	}
}

// ---------------------------------------------------------------------------
// 6. HCI: API calls per operation of the driver.

func TestScaleHCICalls(t *testing.T) {
	scaleOn(t)
	k, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	f := &hciFake{key: k, uploads: map[string][]byte{}}
	var calls int64
	var paths sync.Map
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&calls, 1)
		paths.Store(r.URL.Path, true)
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	f.srv = srv
	params := map[string]string{"url": srv.URL, "_user": "admin", "_pass": hciPW, "storage": "DS1", "network": "DefaultEdge", "iso": "hcimig.iso"}
	spec := &dest.VMSpec{Name: "x", CPUs: 2, MemoryMB: 2048, DiskMB: []int64{61440}, Firmware: "bios", DiskBus: "virtio", NICs: []dest.NICSpec{{Model: "e1000", Connect: true}}}
	drv, _ := dest.New("hci", params)
	c0 := atomic.LoadInt64(&calls)
	err = drv.Check(spec)
	t.Logf("HCI driver Check (part of every provision): %d API calls (err: %v)", atomic.LoadInt64(&calls)-c0, err)
	drv, _ = dest.New("hci", params)
	c0 = atomic.LoadInt64(&calls)
	_, err = drv.(dest.ToolsReporter).ToolsRunning(&dest.VM{ID: "1"})
	t.Logf("HCI driver ToolsRunning (asked every 30 s per new VM for up to 20 min, a new driver each time): %d API calls (err: %v)", atomic.LoadInt64(&calls)-c0, err)
}
