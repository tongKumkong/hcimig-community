package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	neturl "net/url"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/planlist"
)

// planUpload posts a file as POST /api/plans does it: the bytes as the body.
func planUpload(t *testing.T, url, tok string, data []byte) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest("POST", url, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Hcimig", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	return resp.StatusCode, b.Bytes()
}

const (
	pu1 = "5001aaaa-0000-0000-0000-000000000001"
	pu2 = "5001aaaa-0000-0000-0000-000000000002"
	pu8 = "5001aaaa-0000-0000-0000-000000000008"
	pb1 = "4201bbbb-0000-0000-0000-000000000001"
	pb2 = "4201bbbb-0000-0000-0000-000000000002"
	pbx = "4201bbbb-0000-0000-0000-0000000000ff"
)

// planManager: a manager with one connection of eight listed VMs, two
// destinations, and readers that report in when a VM is attached.
func planManager(t *testing.T) (*Manager, string, *int32) {
	m, srv := testManager(t)
	var calls int32
	rows := []vmRow{
		{Ref: "vm-1", Name: "web-01", Power: "poweredOn", CPUs: 4, MemoryMB: 8192, DiskBytes: 100 << 30, UUID: pu1, BIOSUUID: pb1, Origin: &Origin{Datacenter: "DC", Cluster: "A", Folder: "Fin/Web", Networks: []string{"VM Network"}}},
		{Ref: "vm-2", Name: "db-01", Power: "poweredOn", CPUs: 8, MemoryMB: 16384, DiskBytes: 200 << 30, UUID: pu2, BIOSUUID: pb2, Origin: &Origin{Datacenter: "DC", Cluster: "A", Folder: "Fin", Networks: []string{"VM Network"}}},
		{Ref: "vm-3", Name: "app-01", Power: "poweredOn", UUID: "5001aaaa-0000-0000-0000-000000000003", Origin: &Origin{Datacenter: "DC", Cluster: "A", Folder: "Ops"}},
		{Ref: "vm-4", Name: "app-01", Power: "poweredOn", UUID: "5001aaaa-0000-0000-0000-000000000004", Origin: &Origin{Datacenter: "DC", Cluster: "B", Folder: "Ops"}},
		{Ref: "vm-5", Name: "clone-a", Power: "poweredOff", UUID: "5001aaaa-0000-0000-0000-000000000005", BIOSUUID: pbx, ManagedBy: "com.example.desktops", Origin: &Origin{Datacenter: "DC", Cluster: "B"}},
		{Ref: "vm-6", Name: "clone-b", Power: "poweredOff", UUID: "5001aaaa-0000-0000-0000-000000000006", BIOSUUID: pbx, Origin: &Origin{Datacenter: "DC", Cluster: "B"}},
		{Ref: "vm-7", Name: "old-01", Power: "poweredOn", UUID: "5001aaaa-0000-0000-0000-000000000007", Blocked: "hs.blk.unread", Origin: &Origin{Datacenter: "DC", Cluster: "B"}},
		{Ref: "vm-8", Name: "other-01", Power: "poweredOn", UUID: pu8, Origin: &Origin{Datacenter: "DC", Cluster: "B"}},
	}
	connKinds["plan-test"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "plan-test") })
	m.mu.Lock()
	m.Conns["lab"] = &Connection{Name: "lab", Kind: "plan-test", URL: "https://vc.example.test/sdk", password: "x"}
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	m.mu.Unlock()
	var attached int32
	m.attachFn = func(c *Connection, ref, name string) error {
		atomic.AddInt32(&attached, 1)
		go func() {
			time.Sleep(10 * time.Millisecond)
			m.register(&RegisterReq{Kind: "agent", Name: name, SourceURL: c.URL, VMRef: ref, Machine: &inventory.Machine{Platform: "vmware", OS: "Debian",
				Firmware: "bios", CPUs: 1, MemoryMB: 512, Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}},
				NICs: []inventory.NIC{{Name: "eth0", Network: "VM Network"}}}}, "127.0.0.1")
		}()
		return nil
	}
	return m, srv.URL, &attached
}

const planHead = "name,uuid,bios_uuid,datacenter,cluster,folder,os,flags,wave,group,order,destination,datastore,network_map,window_start,window_end,owner,note\n"

func planCSV(lines ...string) []byte { return []byte(planHead + strings.Join(lines, "\n") + "\n") }

var planFirst = []string{
	// Found by its instance UUID although the list still has an old name.
	"web-01-old-name," + pu1 + ",,DC,A,,Windows Server 2019,,W1,shop,2,hci-a,,,2027-01-16T15:00:00Z,2027-01-16T19:00:00Z,A. Person,front end",
	// Found by its BIOS UUID; a datastore and a network map.
	"db-01,," + pb2 + ",DC,A,,Amazon Linux 2,,W1,shop,1,hci-a,ds-9,VM Network=prod-10,2027-01-16T15:00:00Z,2027-01-16T19:00:00Z,,",
	// Two VMs are called app-01: the one in cluster B is meant.
	"app-01,,,DC,B,,Ubuntu Linux,,W2,,,hci-b,,,,,,",
	// The same name with no place: two candidates, none taken.
	"app-01,,,,,,Ubuntu Linux,,W2,,,hci-b,,,,,,",
	// Clones share a BIOS UUID: the name decides, or nothing does.
	"clone-a,," + pbx + ",,,,Debian 12,,,,,hci-b,,,,,,",
	"clone-x,," + pbx + ",,,,Debian 12,,,,,hci-b,,,,,,",
	"ghost-01,,,,,,Debian 12,,W1,,,hci-a,,,,,,",
	// A VM of that name with another UUID is not the same machine.
	"other-01,5001aaaa-0000-0000-0000-0000000000ee,,,,,Debian 12,,W1,,,hci-a,,,,,,",
	"old-01,,,,,,Debian 12,,W1,,,hci-a,,,,,,",
	"tpl-01,,,,,,Debian 12,template,W1,,,hci-a,,,,,,",
}

func planPreview(t *testing.T, m *Manager, url, tok, id, body string) planOutcome {
	t.Helper()
	code, b := asTok(t, "GET", url+"/api/plans/"+id+"/preview?"+planQuery(t, body), tok, "")
	if code != 200 {
		t.Fatalf("preview: %d %s", code, b)
	}
	var o planOutcome
	if err := json.Unmarshal([]byte(b), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

// planQuery: a preview's question, written as the body of an apply, as
// the query of the GET.
func planQuery(t *testing.T, body string) string {
	t.Helper()
	var req planReq
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	q := neturl.Values{"connection": {req.Connection}}
	for _, w := range req.Waves {
		q.Add("wave", w)
	}
	if req.State != "" {
		q.Set("state", req.State)
	}
	if req.Q != "" {
		q.Set("q", req.Q)
	}
	if req.PageSize > 0 {
		q.Set("page_size", strconv.Itoa(req.PageSize))
	}
	if req.Page > 0 {
		q.Set("page", strconv.Itoa(req.Page))
	}
	return q.Encode()
}

func itemNamed(t *testing.T, o planOutcome, name, state string) planItem {
	t.Helper()
	for _, it := range o.Items {
		if it.Name == name && (state == "" || it.State == state) {
			return it
		}
	}
	t.Fatalf("no item %q in state %q among %d", name, state, len(o.Items))
	return planItem{}
}

func waitBatch(t *testing.T, m *Manager, url, id string) Batch {
	t.Helper()
	var b Batch
	deadline := time.Now().Add(20 * time.Second)
	for {
		_, s := get(t, url+"/api/jobs/batch/"+id, map[string]string{"Authorization": "Bearer " + m.Admin})
		json.Unmarshal([]byte(s), &b)
		if b.State != "running" || time.Now().After(deadline) {
			return b
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPlanImportMatchPreviewApply(t *testing.T) {
	m, url, attached := planManager(t)
	code, body := planUpload(t, url+"/api/plans?name=estate.csv", m.Admin, planCSV(planFirst...))
	var p PlanList
	json.Unmarshal(body, &p)
	if code != 200 || p.ID == "" || p.Rows != 10 || p.Kind != planlist.KindCSV || p.Assessment == nil || p.Assessment.Machines != 9 || p.Assessment.Templates != 1 ||
		p.Assessment.Verdicts[planlist.Tested] != 8 || p.Assessment.Verdicts[planlist.Untested] != 1 || p.Version != 1 || p.Assessment.Basis == "" {
		t.Fatalf("import: %d %s", code, body)
	}

	// Nothing was asked of the platform to import and assess.
	if n := atomic.LoadInt32(attached); n != 0 {
		t.Fatal("an import attached readers")
	}
	o := planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab","page_size":500}`)
	want := map[string]int{"add": 4, "update": 0, "same": 0, "not-planned": 0, "skip": 1, "ambiguous": 2, "unmatched": 2, "refused": 1}
	for k, n := range want {
		if o.Counts[k] != n {
			t.Fatalf("preview counts: %v, want %v", o.Counts, want)
		}
	}
	if it := itemNamed(t, o, "web-01-old-name", "add"); it.By != "uuid" || it.Ref != "vm-1" || it.VM != "web-01" || it.Destination != "hci-a" || it.Decided != "the list" || it.Wave != "W1" || it.Group != "shop" || it.Order != 2 {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "db-01", "add"); it.By != "bios-uuid" || it.Ref != "vm-2" || it.Datastore != "ds-9" || it.Networks["VM Network"] != "prod-10" {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "app-01", "add"); it.By != "name+place" || it.Ref != "vm-4" {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "app-01", "ambiguous"); !strings.Contains(it.Reason, "2 VMs have this name") || !strings.Contains(it.Reason, "vm-3") || !strings.Contains(it.Reason, "vm-4") || it.Ref != "" {
		t.Fatalf("%+v", it)
	}
	// Another product made this one: said with the row.
	if it := itemNamed(t, o, "clone-a", "add"); it.By != "bios-uuid" || it.Ref != "vm-5" || !strings.Contains(strings.Join(it.Notes, " "), "another product (com.example.desktops)") {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "clone-x", "ambiguous"); !strings.Contains(it.Reason, "clones of one machine") {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "ghost-01", "unmatched"); !strings.Contains(it.Reason, "no VM of this name") {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "other-01", "unmatched"); !strings.Contains(it.Reason, "another UUID") {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "old-01", "refused"); !strings.Contains(it.Reason, "cannot be read") {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "tpl-01", "skip"); !strings.Contains(it.Reason, "template") {
		t.Fatalf("%+v", it)
	}
	if len(o.Waves) != 2 || o.Waves[0].Name != "W1" || !o.Waves[0].Make || o.Waves[0].Machines != 2 || o.Waves[0].WindowStart == nil || o.Waves[1].Name != "W2" || o.Waves[1].WindowStart != nil {
		t.Fatalf("waves: %+v", o.Waves)
	}
	if len(o.Adds) != 2 || o.Adds[0].Destination != "hci-a" || o.Adds[0].Machines != 2 || o.Adds[0].CPUs != 12 || o.Adds[0].DiskMB != 300<<10 || o.Adds[1].Machines != 2 {
		t.Fatalf("destinations: %+v", o.Adds)
	}
	// A preview changes nothing.
	m.mu.Lock()
	if len(m.Waves) != 0 || len(m.Jobs) != 0 {
		t.Fatal("a preview made waves or machines")
	}
	m.mu.Unlock()
	// One state, a search and a page of it.
	f := planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab","state":"ambiguous","q":"clone","page_size":1}`)
	if f.Total != 1 || len(f.Items) != 1 || f.Items[0].Name != "clone-x" || f.Counts["add"] != 4 {
		t.Fatalf("filtered: %+v", f)
	}

	// Apply: what the preview said, and no more.
	code, ab := asTok(t, "POST", url+"/api/plans/"+p.ID+"/apply", m.Admin, `{"connection":"lab","key":"k1"}`)
	var done planOutcome
	json.Unmarshal([]byte(ab), &done)
	if code != 200 || !done.Applied || done.Batch == "" || strings.Join(done.WavesMade, ",") != "W1,W2" || done.Counts["add"] != 4 {
		t.Fatalf("apply: %d %s", code, ab)
	}
	b := waitBatch(t, m, url, done.Batch)
	if b.State != "done" || b.Added != 4 || b.Refused != 0 || b.Total != 4 {
		t.Fatalf("batch: %+v", b)
	}
	var previewRefs, addedRefs []string
	for _, it := range o.Items {
		if it.State == "add" {
			previewRefs = append(previewRefs, it.Ref)
		}
	}
	m.mu.Lock()
	byRef := map[string]*Job{}
	for _, j := range m.Jobs {
		addedRefs = append(addedRefs, j.SourceRef)
		byRef[j.SourceRef] = j
	}
	sort.Strings(previewRefs)
	sort.Strings(addedRefs)
	if strings.Join(previewRefs, ",") != strings.Join(addedRefs, ",") || strings.Join(addedRefs, ",") != "vm-1,vm-2,vm-4,vm-5" {
		t.Fatalf("the apply added %v, the preview said %v", addedRefs, previewRefs)
	}
	w1 := m.Waves["W1"]
	if w1 == nil || w1.WindowStart == nil || !w1.WindowStart.Equal(time.Date(2027, 1, 16, 15, 0, 0, 0, time.UTC)) || w1.WindowEnd == nil || m.Waves["W2"] == nil || m.Waves["W2"].WindowStart != nil {
		t.Fatalf("waves made: %+v %+v", w1, m.Waves["W2"])
	}
	j1, j2, j4, j5 := byRef["vm-1"], byRef["vm-2"], byRef["vm-4"], byRef["vm-5"]
	if j1.Wave != "W1" || j1.Destination != "hci-a" || j1.Plan == nil || j1.Plan.List != p.ID || j1.Plan.Group != "shop" || j1.Plan.Order != 2 || j1.Plan.Owner != "A. Person" || j1.Plan.Note != "front end" {
		t.Fatalf("web-01: wave %q dest %q plan %+v", j1.Wave, j1.Destination, j1.Plan)
	}
	// Added, not started; the source left alone at cutover.
	if !j1.Freeze || !j1.StartDest || j1.AutoStart || j1.IntervalMin != 0 || j1.SourceAfter != "" && j1.SourceAfter != "keep" {
		t.Fatalf("set-up of a machine from a list: freeze %v start %v auto %v interval %d after %q", j1.Freeze, j1.StartDest, j1.AutoStart, j1.IntervalMin, j1.SourceAfter)
	}
	if j2.Wave != "W1" || j2.Destination != "hci-a" || j2.Target == nil || j2.Target.Datastore != "ds-9" || j2.Target.Networks["VM Network"] != "prod-10" || j2.Plan.Order != 1 {
		t.Fatalf("db-01: wave %q dest %q target %+v plan %+v", j2.Wave, j2.Destination, j2.Target, j2.Plan)
	}
	if j4.Wave != "W2" || j4.Destination != "hci-b" || j5.Wave != "" || j5.Destination != "hci-b" || j5.Plan == nil || j5.Plan.Group != "" {
		t.Fatalf("app-01 %q %q, clone-a %q %q %+v", j4.Wave, j4.Destination, j5.Wave, j5.Destination, j5.Plan)
	}
	if !strings.Contains(strings.Join(j1.Log, "\n"), "added from an imported list of machines: wave W1; group shop; order 2; owner A. Person; note front end") {
		t.Fatalf("the machine's record does not say where its plan came from:\n%s", strings.Join(j1.Log, "\n"))
	}
	id1 := j1.ID
	m.mu.Unlock()
	// What the list said is on the machine, and not in the slim state.
	if full, slim := m.view(stateOpts{}), m.view(stateOpts{slim: true}); !bytes.Contains(full, []byte(`"plan":{"list"`)) || bytes.Contains(slim, []byte(`"plan":{`)) {
		t.Fatalf("plan in the full state %v, in the slim state %v", bytes.Contains(full, []byte(`"plan":{"list"`)), bytes.Contains(slim, []byte(`"plan":{`)))
	}

	// The same again: nothing is added twice, and the preview says "same".
	if code, b := asTok(t, "POST", url+"/api/plans/"+p.ID+"/apply", m.Admin, `{"connection":"lab","key":"k2"}`); code != 400 || !strings.Contains(b, "nothing to do") {
		t.Fatalf("a second apply: %d %s", code, b)
	}
	o = planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab","page_size":500}`)
	if o.Counts["add"] != 0 || o.Counts["same"] != 4 || o.Counts["update"] != 0 {
		t.Fatalf("after the apply: %v", o.Counts)
	}

	// A newer list over it: a group and an order changed, a machine moved
	// to another wave, a row gone, a row new. No machine is added twice.
	second := []string{
		strings.Replace(strings.Replace(planFirst[0], ",shop,2,", ",billing,3,", 1), "web-01-old-name", "web-01", 1),
		strings.Replace(planFirst[1], ",W1,shop,1,", ",W2,shop,1,", 1),
		planFirst[2], planFirst[4],
		"other-01," + pu8 + ",,,,,Debian 12,,W3,,,hci-b,,,,,,",
	}
	code, body = planUpload(t, url+"/api/plans?name=estate-2.csv&replace="+p.ID, m.Admin, planCSV(second...))
	var p2 PlanList
	json.Unmarshal(body, &p2)
	if code != 200 || p2.ID != p.ID || p2.Version != 2 || p2.Changes == nil || p2.Changes.Added != 1 || p2.Changes.Removed != 6 || p2.Changes.Changed != 2 || p2.Changes.Same != 2 ||
		strings.Join(p2.Changes.AddedNames, ",") != "other-01" || p2.Name != "estate-2.csv" {
		t.Fatalf("re-import: %d %s", code, body)
	}
	o = planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab","page_size":500}`)
	if o.Counts["add"] != 1 || o.Counts["update"] != 2 || o.Counts["same"] != 2 || o.Version != 2 {
		t.Fatalf("after the re-import: %v", o.Counts)
	}
	if it := itemNamed(t, o, "web-01", "update"); it.Job != id1 || strings.Join(it.Changes, "|") != "group: shop -> billing|order: 2 -> 3" {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "db-01", "update"); strings.Join(it.Changes, "|") != "wave: W1 -> W2" {
		t.Fatalf("%+v", it)
	}
	before := atomic.LoadInt32(attached)
	code, ab = asTok(t, "POST", url+"/api/plans/"+p.ID+"/apply", m.Admin, `{"connection":"lab"}`)
	done = planOutcome{}
	json.Unmarshal([]byte(ab), &done)
	if code != 200 || done.Updated != 2 || strings.Join(done.WavesMade, ",") != "W3" || done.Batch == "" {
		t.Fatalf("second apply: %d %s", code, ab)
	}
	if b := waitBatch(t, m, url, done.Batch); b.Added != 1 || b.Total != 1 {
		t.Fatalf("batch: %+v", b)
	}
	if n := atomic.LoadInt32(attached) - before; n != 1 {
		t.Fatalf("%d readers attached for one new machine", n)
	}
	m.mu.Lock()
	if len(m.Jobs) != 5 || j1.Plan.Group != "billing" || j1.Plan.Order != 3 || j2.Wave != "W2" || !strings.Contains(strings.Join(j1.Log, "\n"), "(import 2) was applied to this machine: group: shop -> billing; order: 2 -> 3") {
		t.Fatalf("after the second apply: %d jobs, plan %+v, wave %s\n%s", len(m.Jobs), j1.Plan, j2.Wave, strings.Join(j1.Log, "\n"))
	}
	m.mu.Unlock()

	// Only one wave of the list.
	o = planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab","waves":["W3"],"page_size":500}`)
	if len(o.Items) != 1 || o.Items[0].Name != "other-01" || o.Items[0].State != "same" {
		t.Fatalf("one wave: %+v", o.Items)
	}
}

// A list that gives thousands of machines a new address does not go through all of them
// for each of its rows: the manager answers nobody meanwhile.
func TestPlanNewAddressesOfThousands(t *testing.T) {
	m, _, _ := planManager(t)
	const n = 2000
	var vms []vmRow
	var plain, given []planlist.Row
	m.locked(func() {
		m.Waves = map[string]*Wave{"W1": {Name: "W1"}}
		for i := 0; i < n; i++ {
			ref, name := fmt.Sprintf("vm-%d", i), fmt.Sprintf("srv-%04d", i)
			uuid := fmt.Sprintf("5001aaaa-0000-0000-0000-%012d", i)
			vms = append(vms, vmRow{Ref: ref, Name: name, UUID: uuid, Origin: &Origin{Connection: "lab"}})
			m.Jobs[ref] = &Job{ID: ref, Name: name, SourceRef: ref, Origin: &Origin{Connection: "lab"}, Destination: "hci-a", State: "synced", Wave: "W1",
				Spec: &dest.VMSpec{NICs: []dest.NICSpec{{}}}, NewAddrs: []CardAddress{{Address: fmt.Sprintf("198.18.%d.%d/16", i/250, 1+i%250)}}}
			r := planlist.Row{Key: ref, Name: name, UUID: uuid, Wave: "W1", Destination: "hci-a"}
			plain = append(plain, r)
			r.NewAddress = fmt.Sprintf("198.19.%d.%d/16", i/250, 1+i%250)
			given = append(given, r)
		}
		m.Jobs["vm-7"].NewAddrs[0].Address = "198.19.0.4/16" // the list gives it to vm-3
		given[7].NewAddress = "198.19.0.4/16"
	})
	connKinds["plan-test"] = listKind{rows: &vms, calls: new(int32)}
	look := func(rows []planlist.Row) (*planOutcome, time.Duration) {
		t0 := time.Now()
		o, err := m.planOutcomeOf(&PlanList{ID: "p1"}, rows, planReq{Connection: "lab"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return o, time.Since(t0)
	}
	look(plain) // the VMs are listed once
	times := math.Inf(1)
	for try := 0; try < 3 && times > 10; try++ { // this machine may have other work
		_, a := look(plain)
		o, b := look(given)
		times = math.Min(times, float64(b)/float64(a))
		if o.Counts["update"] != n-2 || o.Counts["same"] != 2 {
			t.Fatalf("%v", o.Counts)
		}
		if it := o.all[3]; len(it.Notes) != 1 || !strings.Contains(it.Notes[0], "198.19.0.4 is the new address of srv-0007 as well") {
			t.Fatalf("%+v", it)
		}
	}
	if times > 10 {
		t.Errorf("with new addresses it takes %.0f times as long", times)
	}
	if m.given != nil {
		t.Error("who has which address is still noted")
	}
}

// The columns new_address, new_gateway and new_dns: a machine that is added gets them
// with it, one that is there already is changed, and a list that says nothing of them
// changes nothing.
func TestPlanNewAddresses(t *testing.T) {
	m, url, _ := planManager(t)
	head := "name,uuid,wave,destination,new_address,new_gateway,new_dns\n"
	up := func(replace string, rows ...string) PlanList {
		t.Helper()
		code, b := planUpload(t, url+"/api/plans?name=move.csv"+replace, m.Admin, []byte(head+strings.Join(rows, "\n")+"\n"))
		var p PlanList
		json.Unmarshal(b, &p)
		if code != 200 {
			t.Fatalf("import: %d %s", code, b)
		}
		return p
	}
	apply := func(id, key string) planOutcome {
		t.Helper()
		code, b := asTok(t, "POST", url+"/api/plans/"+id+"/apply", m.Admin, `{"connection":"lab","key":"`+key+`"}`)
		var o planOutcome
		json.Unmarshal([]byte(b), &o)
		if code != 200 {
			t.Fatalf("apply: %d %s", code, b)
		}
		return o
	}
	at := func(ref string) *Job {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, j := range m.Jobs {
			if j.SourceRef == ref {
				return j
			}
		}
		t.Fatalf("%s is not a machine", ref)
		return nil
	}
	has := func(j *Job, want string) {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		if got := fmt.Sprint(j.NewAddrs); got != want {
			t.Errorf("%s has %s, want %s", j.SourceRef, got, want)
		}
	}
	same := func(id, what string) {
		t.Helper()
		if o := planPreview(t, m, url, m.Admin, id, `{"connection":"lab"}`); o.Counts["update"] != 0 {
			t.Errorf("%s: %v %+v", what, o.Counts, o.Items)
		}
	}
	web1, other := "web-01,"+pu1+",W1,hci-a,198.51.100.20/24,198.51.100.1,198.51.100.53", "other-01,"+pu8+",W1,hci-a,,,"
	p := up("", web1, other, "db-01,"+pu2+",W1,hci-a,198.51.100.20/24,,") // the same address by mistake
	over := "&replace=" + p.ID
	o := planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab"}`)
	if it := itemNamed(t, o, "web-01", "add"); len(it.Addresses) != 1 || it.Addresses[0].Address != "198.51.100.20/24" || len(it.Notes) != 0 {
		t.Errorf("web-01: %+v", it)
	}
	if it := itemNamed(t, o, "db-01", "add"); strings.Join(it.Notes, "|") != `the row "web-01" of the list has the same new address, 198.51.100.20` {
		t.Errorf("db-01: %q", it.Notes)
	}
	up(over, web1, other)
	waitBatch(t, m, url, apply(p.ID, "k1").Batch)
	web := at("vm-1")
	has(web, "[{198.51.100.20/24 198.51.100.1 [198.51.100.53] }]")
	has(at("vm-8"), "[]")
	// A list that leaves the columns out, or only the gateway and the DNS servers.
	up(over, "web-01,"+pu1+",W1,hci-a,,,", other)
	same(p.ID, "a list without addresses")
	up(over, "web-01,"+pu1+",W1,hci-a,198.51.100.20/255.255.255.0,,", other)
	same(p.ID, "the same address without its gateway")
	// Another address, one that stays, and one that is free only after that.
	db1 := "db-01," + pu2 + ",W1,hci-a,198.51.100.20/24,,"
	up(over, db1, other)
	waitBatch(t, m, url, apply(p.ID, "k2").Batch)
	has(at("vm-2"), "[]")
	up(over, db1, "web-01,"+pu1+",W1,hci-a,203.0.113.20/24,203.0.113.1,", "other-01,"+pu8+",W1,hci-a,source,,",
		"old-app,5001aaaa-0000-0000-0000-000000000004,W1,hci-a,203.0.113.20/24,,")
	o = planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab"}`)
	for name, want := range map[string]string{"web-01": "new_address: 198.51.100.20/24 -> 203.0.113.20/24|new_gateway: 198.51.100.1 -> 203.0.113.1",
		"db-01": "new_address: none -> 198.51.100.20/24", "other-01": "new_address: none -> source"} {
		if it := itemNamed(t, o, name, "update"); strings.Join(it.Changes, "|") != want || len(it.Notes) > 0 {
			t.Errorf("%s: %q %q, want %q", name, it.Changes, it.Notes, want)
		}
	}
	b := waitBatch(t, m, url, apply(p.ID, "k3").Batch)
	has(web, "[{203.0.113.20/24 203.0.113.1 [] }]")
	has(at("vm-2"), "[{198.51.100.20/24  [] }]")
	has(at("vm-8"), "[{  [] }]")
	has(at("vm-4"), "[]")
	if len(b.Items) != 1 || b.Items[0].State != "added" || b.Items[0].Reason != "the new address in the list is not used: card 1: 203.0.113.20 is the new address of "+web.Name+" as well, on the same network" {
		t.Errorf("a machine that is added with the address of another: %+v", b.Items)
	}
	m.mu.Lock()
	web.State = "done"
	m.mu.Unlock()
	up(over, "web-01,"+pu1+",W1,hci-a,203.0.113.20/24,,", other)
	if it := itemNamed(t, planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab"}`), "web-01", "same"); len(it.Notes) > 0 {
		t.Errorf("a machine that is over and has it: %q", it.Notes)
	}
	up(over, "web-01,"+pu1+",W1,hci-a,203.0.113.21/24,,", "db-01,"+pu2+",W1,hci-a,;198.51.100.20/24,,")
	o = planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab"}`)
	if it := itemNamed(t, o, "web-01", "same"); !strings.Contains(strings.Join(it.Notes, "|"), "is not used: the cutover has started or is over") {
		t.Errorf("a machine that is over: %q", it.Notes)
	}
	if it := itemNamed(t, o, "db-01", "same"); !strings.Contains(strings.Join(it.Notes, "|"), "is not used: card 2: the new VM has 1 network card(s)") {
		t.Errorf("a card that is not there: %q", it.Notes)
	}
}

func TestPlanScopes(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	m, url, _ := planManager(t)
	m.mu.Lock()
	m.Waves = map[string]*Wave{"W1": {Name: "W1"}, "W2": {Name: "W2"}}
	m.mu.Unlock()
	pw := "a long enough secret"
	for _, a := range []string{
		`{"name":"noi","role":"operator","password":"` + pw + `","scope":{"connections":["lab"],"destinations":["hci-a"],"waves":["W1"]}}`,
		`{"name":"far","role":"operator","password":"` + pw + `","scope":{"connections":["elsewhere"],"destinations":["hci-a"]}}`,
		`{"name":"lek","role":"read-only","password":"` + pw + `","scope":{"connections":["lab"],"destinations":["hci-a"]}}`} {
		if code, b := apiPost(t, m, url+"/api/accounts", a); code != 200 {
			t.Fatalf("create: %d %s", code, b)
		}
	}
	noi, far, lek := login(t, url, "noi", pw), login(t, url, "far", pw), login(t, url, "lek", pw)
	list := planCSV(
		"web-01,"+pu1+",,,,,Debian 12,,W1,,,hci-a,,,,,,",   // allowed
		"db-01,"+pu2+",,,,,Debian 12,,W1,,,hci-b,,,,,,",    // a destination outside the scope
		"clone-a,,"+pbx+",,,,Debian 12,,W2,,,hci-a,,,,,,",  // a wave outside the scope
		"other-01,"+pu8+",,,,,Debian 12,,W9,,,hci-a,,,,,,", // a wave that does not exist
		"app-01,,,DC,B,,Debian 12,,,,,,,,,,,",              // no wave, no destination
	)
	// A read-only account imports nothing.
	if code, b := planUpload(t, url+"/api/plans?name=a.csv", lek, list); code != 403 {
		t.Fatalf("read-only import: %d %s", code, b)
	}
	// The admin's list is not the operator's to see or apply.
	_, body := planUpload(t, url+"/api/plans?name=admin.csv", m.Admin, list)
	var pa PlanList
	json.Unmarshal(body, &pa)
	if code, b := asTok(t, "GET", url+"/api/plans/"+pa.ID, noi, ""); code != 404 {
		t.Fatalf("another's list: %d %s", code, b)
	}
	if code, b := asTok(t, "POST", url+"/api/plans/"+pa.ID+"/apply", noi, `{"connection":"lab"}`); code != 404 {
		t.Fatalf("another's list applied: %d %s", code, b)
	}
	if _, b := asTok(t, "GET", url+"/api/plans", noi, ""); strings.Contains(b, pa.ID) {
		t.Fatalf("another's list listed: %s", b)
	}
	code, body := planUpload(t, url+"/api/plans?name=mine.csv", noi, list)
	var p PlanList
	json.Unmarshal(body, &p)
	if code != 200 || p.Account != "noi" {
		t.Fatalf("operator import: %d %s", code, body)
	}
	// A connection outside the scope does not exist for the account.
	if code, b := asTok(t, "GET", url+"/api/plans/"+p.ID+"/preview?connection=lab", far, ""); code != 404 {
		t.Fatalf("list of another account: %d %s", code, b)
	}
	_, body = planUpload(t, url+"/api/plans?name=far.csv", far, list)
	var pf PlanList
	json.Unmarshal(body, &pf)
	if code, b := asTok(t, "GET", url+"/api/plans/"+pf.ID+"/preview?connection=lab", far, ""); code == 200 || !strings.Contains(b, "no connection called") {
		t.Fatalf("a connection outside the scope: %d %s", code, b)
	}
	o := planPreview(t, m, url, noi, p.ID, `{"connection":"lab","page_size":500}`)
	if o.Counts["add"] != 1 || o.Counts["refused"] != 3 || o.Counts["not-planned"] != 1 {
		t.Fatalf("operator preview: %v", o.Counts)
	}
	if it := itemNamed(t, o, "db-01", "refused"); it.Reason != "your account noi may not migrate to destination hci-b" {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "clone-a", "refused"); it.Reason != "your account noi may not use wave W2" {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "other-01", "refused"); !strings.Contains(it.Reason, "wave W9 does not exist yet: an admin makes waves") {
		t.Fatalf("%+v", it)
	}
	if len(o.Waves) != 1 || o.Waves[0].Name != "W1" || o.Waves[0].Make {
		t.Fatalf("waves: %+v", o.Waves)
	}
	code, ab := asTok(t, "POST", url+"/api/plans/"+p.ID+"/apply", noi, `{"connection":"lab"}`)
	var done planOutcome
	json.Unmarshal([]byte(ab), &done)
	if code != 200 || done.Batch == "" || len(done.WavesMade) != 0 {
		t.Fatalf("operator apply: %d %s", code, ab)
	}
	if b := waitBatch(t, m, url, done.Batch); b.Added != 1 || b.Total != 1 || b.Account != "noi" {
		t.Fatalf("batch: %+v", b)
	}
	m.mu.Lock()
	if len(m.Jobs) != 1 || m.Waves["W9"] != nil {
		t.Fatalf("%d jobs, W9 %v", len(m.Jobs), m.Waves["W9"])
	}
	for _, j := range m.Jobs {
		if j.SourceRef != "vm-1" || j.Account != "noi" || j.Wave != "W1" || j.Destination != "hci-a" {
			t.Fatalf("%+v", j)
		}
	}
	m.mu.Unlock()
	// The admin sees and may remove the operator's list; a read-only
	// account may not even see it.
	if code, b := asTok(t, "GET", url+"/api/plans/"+p.ID, lek, ""); code == 200 {
		t.Fatalf("read-only: %d %s", code, b)
	}
	if code, b := asTok(t, "DELETE", url+"/api/plans/"+p.ID, m.Admin, ""); code != 200 {
		t.Fatalf("remove: %d %s", code, b)
	}
	if code, _ := asTok(t, "GET", url+"/api/plans/"+p.ID, noi, ""); code != 404 {
		t.Fatal("a removed list is still there")
	}
}

// Where a row without a destination goes is decided as for any new
// machine: a rule, the wave's target, the one destination; with several
// destinations and nothing to decide, the row is refused in the preview.
func TestPlanWhereItGoes(t *testing.T) {
	m, url, _ := planManager(t)
	m.mu.Lock()
	m.Waves = map[string]*Wave{"W1": {Name: "W1"}, "WT": {Name: "WT", Target: &Target{Destination: "hci-b"}}}
	m.mu.Unlock()
	_, body := planUpload(t, url+"/api/plans?name=a.csv", m.Admin, planCSV(
		"web-01,"+pu1+",,,,,Debian 12,,W1,,,,,,,,,",
		"db-01,"+pu2+",,,,,Debian 12,,WT,,,,,,,,,",
		"other-01,"+pu8+",,,,,Debian 12,,W1,,,nowhere,,,,,,"))
	var p PlanList
	json.Unmarshal(body, &p)
	o := planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab"}`)
	if it := itemNamed(t, o, "web-01", "refused"); !strings.Contains(it.Reason, "there are 2 destinations (hci-a, hci-b)") {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "db-01", "add"); it.Destination != "hci-b" || it.Decided != "the target of wave WT" {
		t.Fatalf("%+v", it)
	}
	if it := itemNamed(t, o, "other-01", "refused"); !strings.Contains(it.Reason, `destination "nowhere" is not configured`) {
		t.Fatalf("%+v", it)
	}
	// A rule decides for the web servers of cluster A; db-01 still follows
	// its wave.
	m.mu.Lock()
	m.Mappings = &Mappings{Rules: []*MappingRule{{Name: "web servers", Match: MappingMatch{Cluster: "A", Name: "web-*"}, Target: Target{Destination: "hci-a"}}}}
	m.mu.Unlock()
	o = planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab"}`)
	if it := itemNamed(t, o, "web-01", "add"); it.Destination != "hci-a" || it.Decided != "rule web servers (1 of 1)" {
		t.Fatalf("%+v", it)
	}
	code, ab := asTok(t, "POST", url+"/api/plans/"+p.ID+"/apply", m.Admin, `{"connection":"lab"}`)
	var done planOutcome
	json.Unmarshal([]byte(ab), &done)
	if code != 200 {
		t.Fatalf("%d %s", code, ab)
	}
	if b := waitBatch(t, m, url, done.Batch); b.Added != 2 || b.Refused != 0 {
		t.Fatalf("batch: %+v", b)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.Jobs {
		if (j.SourceRef == "vm-1" && j.Destination != "hci-a") || (j.SourceRef == "vm-2" && j.Destination != "hci-b") {
			t.Fatalf("%s went to %s", j.SourceRef, j.Destination)
		}
	}
}

func TestPlanListsAPI(t *testing.T) {
	m, url, _ := planManager(t)
	// What cannot be read is said plainly, and nothing is kept.
	for _, c := range []struct{ data, want string }{
		{"", "empty"}, {"a,b\n1,2\n", "no list of machines"}, {"name\n", "no machines"},
	} {
		if code, b := planUpload(t, url+"/api/plans?name=x.csv", m.Admin, []byte(c.data)); code != 400 || !strings.Contains(string(b), c.want) {
			t.Fatalf("%q: %d %s", c.data, code, b)
		}
	}
	oldMax := planUploadMax
	planUploadMax = 64
	if code, b := planUpload(t, url+"/api/plans?name=x.csv", m.Admin, planCSV(planFirst...)); code != 400 || !strings.Contains(string(b), "MiB at most") {
		t.Fatalf("too large: %d %s", code, b)
	}
	planUploadMax = oldMax
	if _, b := asTok(t, "GET", url+"/api/plans", m.Admin, ""); !strings.Contains(b, `"plans":[]`) {
		t.Fatalf("lists after refused imports: %s", b)
	}
	// A file name is only a label: nothing of it reaches the data disk.
	code, body := planUpload(t, url+"/api/plans?name=..%2F..%2Fetc%2F%3Cb%3Eestate%0A.csv", m.Admin, planCSV(planFirst...))
	var p PlanList
	json.Unmarshal(body, &p)
	if code != 200 || p.Name != "<b>estate .csv" || !planID(p.ID) {
		t.Fatalf("%d %q %s", code, p.Name, body)
	}
	// One list, its rows paged and filtered.
	_, s := asTok(t, "GET", url+"/api/plans/"+p.ID+"?rows=1&page_size=3&page=2", m.Admin, "")
	var got struct {
		PlanList
		Total int            `json:"total"`
		List  []planlist.Row `json:"list"`
	}
	json.Unmarshal([]byte(s), &got)
	if got.Total != 10 || len(got.List) != 3 || got.List[0].Name != "app-01" || got.Assessment == nil {
		t.Fatalf("rows: %s", s)
	}
	_, s = asTok(t, "GET", url+"/api/plans/"+p.ID+"?rows=1&verdict=untested&q=db", m.Admin, "")
	got.List = nil
	json.Unmarshal([]byte(s), &got)
	if got.Total != 1 || got.List[0].Name != "db-01" || got.List[0].Route != planlist.RouteAgentless {
		t.Fatalf("filtered rows: %s", s)
	}
	// The CSV to fill in: hcimig's own columns, readable again.
	code, s = asTok(t, "GET", url+"/api/plans/"+p.ID+"/csv", m.Admin, "")
	if code != 200 || !strings.HasPrefix(s, strings.Join(planlist.Columns, ",")) || !strings.Contains(s, "web-01-old-name") {
		t.Fatalf("csv: %d %.200s", code, s)
	}
	l, err := planlist.Parse([]byte(s), "back.csv", nil, planlist.Limits{})
	if err != nil || len(l.Rows) != 10 {
		t.Fatalf("the CSV does not read back: %v", err)
	}
	// It survives a restart of the manager (the index and rows are on the
	// data disk).
	m.plans = planStore{}
	if code, s := asTok(t, "GET", url+"/api/plans/"+p.ID+"?rows=1", m.Admin, ""); code != 200 || !strings.Contains(s, "web-01-old-name") {
		t.Fatalf("after a restart: %d %.200s", code, s)
	}
	// The audit record has the import by name, size and hash, not its content.
	_, au := asTok(t, "GET", url+"/api/audit?action=plan.import", m.Admin, "")
	if !strings.Contains(au, p.SHA256) || strings.Contains(au, "web-01-old-name") {
		t.Fatalf("audit: %.400s", au)
	}
	// At most planListsMax lists.
	for i := 1; i < planListsMax; i++ {
		if code, b := planUpload(t, url+"/api/plans?name="+fmt.Sprintf("l%d.csv", i), m.Admin, []byte("name\nvm\n")); code != 200 {
			t.Fatalf("list %d: %d %s", i, code, b)
		}
	}
	if code, b := planUpload(t, url+"/api/plans?name=one-more.csv", m.Admin, []byte("name\nvm\n")); code != 400 || !strings.Contains(string(b), "remove one") {
		t.Fatalf("one list too many: %d %s", code, b)
	}
	// A newer list over an existing one is not one more.
	if code, b := planUpload(t, url+"/api/plans?name=again.csv&replace="+p.ID, m.Admin, []byte("name\nvm\n")); code != 200 {
		t.Fatalf("replace at the limit: %d %s", code, b)
	}
}

// Twenty thousand rows against twenty thousand VMs: a preview in bounded
// time, the manager's lock held briefly.
func TestPlanPreviewAtScale(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	m, srv := testManager(t)
	const n = 20000
	var calls int32
	rows := make([]vmRow, n)
	var csv strings.Builder
	csv.WriteString("name,uuid,wave,destination\n")
	for i := range rows {
		u := fmt.Sprintf("5001aaaa-0000-0000-0000-%012d", i)
		rows[i] = vmRow{Ref: fmt.Sprintf("vm-%d", i), Name: fmt.Sprintf("vm-%05d", i), UUID: u, Origin: &Origin{Cluster: fmt.Sprintf("C%02d", i%40)}}
		fmt.Fprintf(&csv, "vm-%05d,%s,W%02d,hci-a\n", i, u, i%50)
	}
	connKinds["plan-scale"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "plan-scale") })
	m.mu.Lock()
	m.Conns["big"] = &Connection{Name: "big", Kind: "plan-scale", URL: "https://vc.example.test/sdk", password: "x"}
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.mu.Unlock()
	start := time.Now()
	code, body := planUpload(t, srv.URL+"/api/plans?name=big.csv", m.Admin, []byte(csv.String()))
	var p PlanList
	json.Unmarshal(body, &p)
	if code != 200 || p.Rows != n {
		t.Fatalf("%d %.200s", code, body)
	}
	imp := time.Since(start)
	start = time.Now()
	o := planPreview(t, m, srv.URL, m.Admin, p.ID, `{"connection":"big"}`)
	pre := time.Since(start)
	t.Logf("%d rows: import %s, preview %s", n, imp, pre)
	if o.Counts["add"] != n || len(o.Waves) != 50 || len(o.Items) != 100 || o.Total != n {
		t.Fatalf("%v, %d waves, %d items", o.Counts, len(o.Waves), len(o.Items))
	}
	if imp > 30*time.Second || pre > 15*time.Second {
		t.Fatalf("too slow: import %s, preview %s", imp, pre)
	}
}

// V4a, the lab 2026-12-11: `list from` called a VM whose copied disks said
// "Windows Server 2022 Standard" "Windows Server 2016, untested". A VM
// already added is named by what was found on its disks; one that is not
// keeps the platform's words, "2016 or later", not "2016".
func TestListFromNamesBySeenSystem(t *testing.T) {
	m, url, _ := planManager(t)
	m.mu.Lock()
	m.Nodes["src-web"] = &Node{ID: "src-web", Kind: "agent", Name: "web-01", Conn: "lab", VMRef: "vm-1", SeenOS: "Windows Server 2022 Standard"}
	m.mu.Unlock()
	_, body := get(t, url+"/api/connections/lab/vms?format=csv", map[string]string{"Authorization": "Bearer " + m.Admin})
	l, err := planlist.Parse([]byte(body), "lab.csv", nil, planlist.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range l.Rows {
		if r.Name == "web-01" {
			found = true
			if r.OS != "Windows Server 2022 Standard" || r.System != "Windows Server 2022" {
				t.Fatalf("web-01: os %q system %q", r.OS, r.System)
			}
		}
	}
	if !found {
		t.Fatal("web-01 is not in the list")
	}
}

// A connection's VMs as hcimig's own list to fill in: what the connection
// lists, hcimig's first look, the plan columns empty, and it imports again
// as it is (lab r139, ops 8: there was no way to get such a list).
func TestConnectionVMsAsAListToFillIn(t *testing.T) {
	m, url, attached := planManager(t)
	resp, body := get(t, url+"/api/connections/lab/vms?format=csv", map[string]string{"Authorization": "Bearer " + m.Admin})
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/csv") || !strings.Contains(resp.Header.Get("Content-Disposition"), "hcimig-list-lab-") {
		t.Fatalf("%d %v\n%s", resp.StatusCode, resp.Header, body)
	}
	if !strings.HasPrefix(body, strings.Join(planlist.Columns, ",")+"\n") {
		t.Fatalf("not hcimig's own columns:\n%s", body)
	}
	l, err := planlist.Parse([]byte(body), "lab.csv", nil, planlist.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var web *planlist.Row
	for i := range l.Rows {
		if l.Rows[i].Name == "web-01" {
			web = &l.Rows[i]
		}
	}
	if web == nil || web.Ref != "vm-1" || web.UUID != strings.ToLower(pu1) || web.Power != "on" || web.CPUs != 4 || web.MemoryMB != 8192 || web.ProvisionedMB != 100<<10 ||
		web.Folder != "Fin/Web" || web.Cluster != "A" || web.Wave != "" || web.Destination != "" {
		t.Fatalf("web-01: %+v", web)
	}
	if n := atomic.LoadInt32(attached); n != 0 {
		t.Fatal("the export attached readers")
	}
	code, out := planUpload(t, url+"/api/plans?name=lab.csv", m.Admin, []byte(body))
	if code != 200 {
		t.Fatalf("the exported list does not import: %d %s", code, out)
	}
}
