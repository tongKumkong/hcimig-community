package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

// Several scopes in one batch: their VMs and the refs, each VM once.
func TestBatchSeveralScopes(t *testing.T) {
	m, srv := testManager(t)
	var calls int32
	var rows []vmRow
	for i := 1; i <= 30; i++ {
		cl, folder := "A", "Apps"
		if i > 10 {
			cl = "B"
		}
		if i > 20 {
			cl, folder = "C", "Finance/Web"
		}
		rows = append(rows, vmRow{Ref: fmt.Sprintf("vm-%d", i), Name: fmt.Sprintf("s%02d", i), Power: "poweredOn", Origin: &Origin{Cluster: cl, Folder: folder}})
	}
	connKinds["batch-sel"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "batch-sel") })
	m.mu.Lock()
	m.Conns["lab"] = &Connection{Name: "lab", Kind: "batch-sel", URL: "https://vc.example/sdk", password: "x"}
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.mu.Unlock()
	m.attachFn = func(c *Connection, ref, name string) error { return errors.New("not in this test") }

	// Cluster B (10), folder Finance (10, the C ones), vm-1 by ref, and
	// cluster C again: 21 VMs, each once.
	code, body := apiPost(t, m, srv.URL+"/api/jobs/batch",
		`{"connection":"lab","refs":["vm-1","vm-12"],"selects":[{"cluster":"B"},{"folder":"Finance"},{"cluster":"C"}],"setup":{"destination":"hci-a"}}`)
	var b Batch
	json.Unmarshal(body, &b)
	if code != 202 || b.Total != 21 {
		t.Fatalf("%d %s", code, body)
	}
	seen := map[string]bool{}
	for _, it := range b.Items {
		if seen[it.Ref] {
			t.Fatalf("%s twice", it.Ref)
		}
		seen[it.Ref] = true
	}
	// The old single select and select + selects together still work.
	code, body = apiPost(t, m, srv.URL+"/api/jobs/batch", `{"connection":"lab","select":{"cluster":"A"},"selects":[{"host":"nope"}],"setup":{"destination":"hci-a"}}`)
	json.Unmarshal(body, &b)
	if code != 202 || b.Total != 10 {
		t.Fatalf("select+selects %d %s", code, body)
	}
	// An empty scope would take every VM: refused.
	if code, body := apiPost(t, m, srv.URL+"/api/jobs/batch", `{"connection":"lab","selects":[{}],"setup":{"destination":"hci-a"}}`); code != 400 {
		t.Fatalf("empty scope %d %s", code, body)
	}
	if code, body := apiPost(t, m, srv.URL+"/api/jobs/batch", `{"connection":"lab","setup":{"destination":"hci-a"}}`); code != 400 {
		t.Fatalf("no scope %d %s", code, body)
	}

	// The folder tree: Apps 20, Finance 10 > Web 10.
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	r, s := get(t, srv.URL+"/api/connections/lab/tree?by=folder", hdr)
	var tr struct {
		By  string      `json:"by"`
		VMs int         `json:"vms"`
		DCs []*treeNode `json:"datacenters"`
	}
	json.Unmarshal([]byte(s), &tr)
	if r.StatusCode != 200 || tr.By != "folder" || tr.VMs != 30 || len(tr.DCs) != 1 || len(tr.DCs[0].Children) != 2 {
		t.Fatalf("tree %d %s", r.StatusCode, s)
	}
	apps, fin := tr.DCs[0].Children[0], tr.DCs[0].Children[1]
	if apps.Name != "Apps" || apps.VMs != 20 || fin.VMs != 10 || len(fin.Children) != 1 || fin.Children[0].Path != "Finance/Web" || fin.Children[0].VMs != 10 {
		t.Fatalf("tree %s", s)
	}
	if r, _ := get(t, srv.URL+"/api/connections/lab/tree?by=nope", hdr); r.StatusCode != 400 {
		t.Fatalf("by=nope %d", r.StatusCode)
	}
}
