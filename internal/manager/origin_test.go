package manager

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/inventory"
)

// listKind is a connection kind whose VM list a test sets.
type listKind struct {
	rows  *[]vmRow
	calls *int32
}

func (k listKind) signIn(*Manager, *Connection) (string, error) { return "test", nil }
func (k listKind) listVMs(*Manager, *Connection) ([]vmRow, map[string]interface{}, error) {
	atomic.AddInt32(k.calls, 1)
	return append([]vmRow(nil), (*k.rows)...), nil, nil
}
func (k listKind) agentArgs(*Manager, *Connection, string, string) ([]string, string, error) {
	return nil, "", errors.New("no")
}
func (k listKind) check(*Manager, *Connection, bool, checkOpts) *compat.Report {
	return &compat.Report{}
}

func TestOriginAndConnectionList(t *testing.T) {
	m, srv := testManager(t)
	var calls int32
	rows := []vmRow{
		{Ref: "vm-1", Name: "web01", Power: "poweredOn", Origin: &Origin{Datacenter: "DC", Cluster: "A", Host: "esx1", Folder: "Fin/Web", Networks: []string{"VLAN10"}, Datastores: []string{"ds1"}}},
		{Ref: "vm-2", Name: "db01", Power: "poweredOff", Origin: &Origin{Datacenter: "DC", Cluster: "A", Host: "esx2", Folder: "Fin"}},
		{Ref: "vm-3", Name: "app01", Power: "poweredOn", Origin: &Origin{Datacenter: "DC", Cluster: "B", Host: "esx3", Folder: "Ops"}},
	}
	connKinds["origin-test"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "origin-test") })
	m.mu.Lock()
	m.Conns["lab"] = &Connection{Name: "lab", Kind: "origin-test", URL: "https://vc.lab/sdk"}
	m.mu.Unlock()

	// A reader says which VM it reads; the address may differ in case and
	// a trailing slash.
	machine := func() *inventory.Machine {
		return &inventory.Machine{Platform: "vmware", OS: "Debian", Firmware: "bios", CPUs: 1, MemoryMB: 512,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}
	}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", SourceURL: "https://VC.lab/sdk/", VMRef: "vm-1", Machine: machine()}, "127.0.0.1")
	if err != nil || n.Conn != "lab" || n.VMRef != "vm-1" || n.Origin == nil || n.Origin.Connection != "lab" {
		t.Fatalf("reader: %v %+v %+v", err, n, n.Origin)
	}
	j, err := m.CreateJob(&Job{SourceNode: n.ID})
	if err != nil || j.Origin == nil || j.SourceRef != "vm-1" {
		t.Fatalf("job: %v %+v", err, j)
	}

	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	_, body := get(t, srv.URL+"/api/connections/lab/vms?cluster=A&page_size=1&page=2", hdr)
	var res struct {
		VMs    []vmRow `json:"vms"`
		Total  int     `json:"total"`
		Listed int     `json:"listed"`
	}
	json.Unmarshal([]byte(body), &res)
	// Sorted by name: db01, web01 in cluster A; page 2 of size 1 is web01.
	if res.Total != 2 || res.Listed != 3 || len(res.VMs) != 1 || res.VMs[0].Name != "web01" || res.VMs[0].Added != j.ID ||
		res.VMs[0].Origin.Site != "local" || res.VMs[0].Origin.Connection != "lab" || res.VMs[0].Origin.Platform != "origin-test" {
		t.Fatalf("%s", body)
	}
	// The node and the job now know the VM's place.
	m.mu.Lock()
	if o := m.Jobs[j.ID].Origin; o == nil || o.Cluster != "A" || o.Host != "esx1" || o.Folder != "Fin/Web" || o.Networks[0] != "VLAN10" {
		t.Fatalf("job origin %+v", o)
	}
	m.mu.Unlock()
	// Filters: folder takes its subfolders; q searches names; added.
	for q, want := range map[string]int{"folder=Fin": 2, "q=APP": 1, "added=no": 2, "added=yes": 1, "host=esx3": 1} {
		_, body := get(t, srv.URL+"/api/connections/lab/vms?"+q, hdr)
		json.Unmarshal([]byte(body), &res)
		if res.Total != want {
			t.Errorf("%s: %d, want %d", q, res.Total, want)
		}
	}
	// All of those were answered from memory.
	if c := atomic.LoadInt32(&calls); c != 1 {
		t.Fatalf("%d listings", c)
	}
	_, body = get(t, srv.URL+"/api/connections/lab/tree", hdr)
	var tree struct {
		VMs         int         `json:"vms"`
		Added       int         `json:"added"`
		Datacenters []*treeNode `json:"datacenters"`
	}
	json.Unmarshal([]byte(body), &tree)
	if tree.VMs != 3 || tree.Added != 1 || len(tree.Datacenters) != 1 || len(tree.Datacenters[0].Children) != 2 ||
		tree.Datacenters[0].Children[0].Name != "A" || tree.Datacenters[0].Children[0].VMs != 2 || tree.Datacenters[0].Children[0].Added != 1 {
		t.Fatalf("tree %s", body)
	}

	// The VM goes away: the job keeps its place, marked gone.
	rows = rows[1:]
	if r, body := get(t, srv.URL+"/api/connections/lab/vms?refresh=1", hdr); r.StatusCode != http.StatusOK {
		t.Fatalf("%s", body)
	}
	m.mu.Lock()
	if o := m.Jobs[j.ID].Origin; o == nil || !o.Gone || o.Cluster != "A" {
		t.Fatalf("job origin after the VM went %+v", o)
	}
	m.gen++
	m.mu.Unlock()
	m.mc.mu.Lock()
	m.mc.set = nil
	m.mc.mu.Unlock()
	_, body = get(t, srv.URL+"/api/machines?q="+m.Jobs[j.ID].Name, hdr)
	var mr struct {
		Rows []machineRow `json:"machines"`
	}
	json.Unmarshal([]byte(body), &mr)
	if len(mr.Rows) != 1 || !mr.Rows[0].OriginGone {
		t.Fatalf("the row does not say the VM is gone: %s", body)
	}

	// An agent inside its machine says what it can.
	a, _ := m.register(&RegisterReq{Kind: "agent", Name: "phys01", Machine: &inventory.Machine{Platform: "linux", OS: "Debian", Firmware: "bios"}}, "127.0.0.1")
	if a.Origin == nil || a.Origin.Platform != "agent" || a.Origin.Site != "local" || len(a.Origin.Reports) == 0 {
		t.Fatalf("agent origin %+v", a.Origin)
	}
}
