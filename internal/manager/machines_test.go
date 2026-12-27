package manager

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

func TestMachinesAndSummary(t *testing.T) {
	m, srv := testManager(t)
	now := time.Now()
	old := now.Add(-time.Hour)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Conns["vc1"] = &Connection{Name: "vc1", Kind: "vsphere", URL: "https://vc1", password: "x"}
	m.Conns["vc2"] = &Connection{Name: "vc2", Kind: "vsphere", URL: "https://vc2"} // needs sign-in
	m.Nodes["col1"] = &Node{ID: "col1", Kind: "collector", Name: "col-bkk", LastSeen: old}
	add := func(id, state string, seen time.Time, via, conn, cluster string, f func(*Job)) {
		n := &Node{ID: "n-" + id, Kind: "agent", Name: "src-" + id, LastSeen: seen, Via: via, JobID: id,
			Machine: &inventory.Machine{Platform: "vmware", OS: "Debian", NICs: []inventory.NIC{{Addrs: []string{"10.0.0." + id[1:] + "/24"}}}}}
		m.Nodes[n.ID] = n
		j := &Job{ID: id, Name: "vm-" + id, SourceNode: n.ID, Destination: "hci-a", State: state, Created: now,
			Origin: &Origin{Site: "local", Connection: conn, Platform: "vsphere", Cluster: cluster}}
		if via != "" {
			j.Origin.Site = via
		}
		if f != nil {
			f(j)
		}
		m.Jobs[id] = j
	}
	add("j1", "done", now, "", "vc1", "A", nil)
	add("j2", "synced", now, "", "vc1", "A", nil)
	add("j3", "failed", now, "", "vc1", "B", func(j *Job) { j.FailedStep = "copy.disk" })
	add("j4", "failed", now, "", "vc1", "B", func(j *Job) { j.FailedStep = "copy.disk" })
	add("j5", "ready", old, "col-bkk", "vc1", "B", nil) // its collector is offline
	add("j6", "failed", now, "", "vc1", "A", func(j *Job) {
		j.Detail = `manager "Other" (aaaa1111) is copying this VM: VM "x" has its snapshot "hcimig-maaaa1111-1". Nothing was removed.`
	})
	add("j7", "ready", now, "", "vc2", "C", nil) // connection needs sign-in
	add("j8", "syncing", now, "", "vc1", "A", nil)
	// A source without a job.
	m.Nodes["n-free"] = &Node{ID: "n-free", Kind: "agent", Name: "free01", LastSeen: now, Machine: &inventory.Machine{Platform: "linux"}}
	m.mu.Unlock()

	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	type res struct {
		Total    int                     `json:"total"`
		All      int                     `json:"all"`
		Machines []machineRow            `json:"machines"`
		Facets   map[string][]facetCount `json:"facets"`
		Text     map[string]string       `json:"cause_text"`
	}
	q := func(p string) res {
		t.Helper()
		r, body := get(t, srv.URL+"/api/machines?"+p, hdr)
		if r.StatusCode != 200 {
			t.Fatalf("%s: %d %s", p, r.StatusCode, body)
		}
		var x res
		json.Unmarshal([]byte(body), &x)
		return x
	}
	facet := func(x res, d, v string) int {
		for _, f := range x.Facets[d] {
			if f.Value == v {
				return f.Count
			}
		}
		return 0
	}
	all := q("")
	if all.Total != 9 || all.All != 9 || all.Machines[0].Name != "free01" {
		t.Fatalf("all: %d %d %+v", all.Total, all.All, all.Machines)
	}
	if facet(all, "group", "problem") != 4 || facet(all, "group", "done") != 1 || facet(all, "group", "ready") != 1 ||
		facet(all, "group", "moving") != 1 || facet(all, "group", "to-start") != 2 {
		t.Fatalf("groups %+v", all.Facets["group"])
	}
	for cause, n := range map[string]int{"failed:copy.disk": 2, "collector-offline:col-bkk": 1, "other-manager:aaaa1111": 1, "connection-locked:vc2": 1} {
		if facet(all, "cause", cause) != n {
			t.Errorf("cause %s: %d, want %d (%+v)", cause, facet(all, "cause", cause), n, all.Facets["cause"])
		}
		if all.Text[cause] == "" {
			t.Errorf("no text for %s", cause)
		}
	}
	// A filter narrows the rows; its own facet still counts the others.
	b := q("cluster=B&page_size=2")
	if b.Total != 3 || len(b.Machines) != 2 || facet(b, "cluster", "A") != 4 || facet(b, "group", "problem") != 3 {
		t.Fatalf("cluster B: %+v", b)
	}
	// Search by IP; sort; pages.
	if x := q("q=10.0.0.7"); x.Total != 1 || x.Machines[0].ID != "j7" {
		t.Fatalf("ip search %+v", x.Machines)
	}
	if x := q("group=problem&sort=-name&page=2&page_size=3"); x.Total != 4 || len(x.Machines) != 1 || x.Machines[0].ID != "j3" {
		t.Fatalf("sorted page %+v", x.Machines)
	}
	if r, _ := get(t, srv.URL+"/api/machines?sort=nope", hdr); r.StatusCode != 400 {
		t.Fatal("bad sort accepted")
	}
	// The console's own order: what needs someone first, then what runs,
	// ready, to start, and the finished last.
	rank := map[string]int{"problem": 0, "moving": 1, "ready": 2, "to-start": 3, "done": 5}
	act := q("sort=activity")
	if act.Total != 9 || len(act.Machines) != 9 {
		t.Fatalf("sort=activity: %+v", act)
	}
	for i := 1; i < len(act.Machines); i++ {
		if rank[act.Machines[i-1].Group] > rank[act.Machines[i].Group] {
			t.Fatalf("sort=activity: %s (%s) comes before %s (%s)", act.Machines[i-1].Name, act.Machines[i-1].Group, act.Machines[i].Name, act.Machines[i].Group)
		}
	}
	if act.Machines[0].Group != "problem" || act.Machines[8].Group != "done" {
		t.Fatalf("sort=activity: first %s, last %s", act.Machines[0].Group, act.Machines[8].Group)
	}

	r, body := get(t, srv.URL+"/api/summary", hdr)
	var s struct {
		Groups   map[string]int `json:"groups"`
		Problems []problemGroup `json:"problems"`
		Signin   struct {
			Count int      `json:"count"`
			Names []string `json:"names"`
		} `json:"connections_signin"`
	}
	json.Unmarshal([]byte(body), &s)
	if r.StatusCode != 200 || s.Groups["problem"] != 4 || len(s.Problems) != 4 || s.Problems[0].Cause != "failed:copy.disk" ||
		s.Problems[0].Count != 2 || s.Signin.Count != 1 || s.Signin.Names[0] != "vc2" {
		t.Fatalf("summary %s", body)
	}
}

// Every filter of yes and no takes "1" and "true" as well: with those that came later such a
// list was empty, without a word.
func TestMachineFiltersOfYesAndNo(t *testing.T) {
	n := 0
	for _, d := range machineDims {
		no := (&machineRow{}).dim(d)
		if no != "no" {
			continue
		}
		n++
		for said, want := range map[string]string{"1": "yes", "true": "yes", "yes": "yes", "0": "no", "no": "no"} {
			if mq := machineQueryOf(httptest.NewRequest("GET", "/api/machines?"+d+"="+said, nil)); !mq.filter[d][want] || len(mq.filter[d]) != 1 {
				t.Errorf("%s=%s: %v", d, said, mq.filter[d])
			}
		}
	}
	if n < 11 {
		t.Errorf("%d filters of yes and no", n)
	}
}
