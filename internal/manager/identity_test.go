package manager

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/vmware"
)

// A manager has an id from its first start that survives a restart; every
// copy order carries it; "take over" adds the other manager's id to the
// orders of that one machine; orders are in the audit record.
func TestManagerIdentityAndTakeOver(t *testing.T) {
	m, j, src, _ := retryRig(t)
	m.mu.Lock()
	m.Conns["vc"] = &Connection{Name: "vc", Kind: "vsphere"} // a VM read through vSphere: takeover has an effect
	j.Origin = &Origin{Connection: "vc"}
	m.mu.Unlock()
	if !vmware.ValidOwner(m.ID) {
		t.Fatalf("id %q", m.ID)
	}
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	c := lastCmd(m, src)
	if c.Cmd != "sync" || c.Owner != m.ID || c.OwnerName == "" || len(c.Adopt) != 0 {
		t.Fatalf("order %+v", c)
	}
	m.mu.Lock()
	m.passDone(j, nil, "manager aaaa1111 is copying this VM")
	m.mu.Unlock()
	for _, bad := range []string{"xyz", m.ID} {
		if err := m.Action(j.ID, "takeover", bad); err == nil {
			t.Fatalf("takeover from %q accepted", bad)
		}
	}
	if err := m.Action(j.ID, "takeover", "AAAA1111"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.RetryAt = nil
	m.mu.Unlock()
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if c := lastCmd(m, src); len(c.Adopt) != 1 || c.Adopt[0] != "aaaa1111" {
		t.Fatalf("after takeover: %+v", c)
	}
	// The id survives a restart (it is in state.json).
	id := m.ID
	m.Flush()
	m2, err := New(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m2.Close)
	if m2.ID != id {
		t.Fatalf("id after restart %q, was %q", m2.ID, id)
	}
}

func TestManagerNameAndAudit(t *testing.T) {
	m, srv := testManager(t)
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	req, _ := http.NewRequest("POST", srv.URL+"/api/manager", strings.NewReader(`{"name":"Bangkok DC"}`))
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hcimig", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", err, resp)
	}
	_, body := get(t, srv.URL+"/api/manager", hdr)
	var raw map[string]interface{}
	json.Unmarshal([]byte(body), &raw)
	if raw["id"] != m.ID || raw["name"] != "Bangkok DC" {
		t.Fatalf("%s", body)
	}
	_, body = get(t, srv.URL+"/api/audit?action=manager.rename", hdr)
	if !strings.Contains(body, `"actor":"admin"`) || !strings.Contains(body, "Bangkok DC") {
		t.Fatalf("audit: %s", body)
	}
}

// A job created without a destination goes to the one real destination;
// "manual" only when there is none; with several the caller must choose.
func TestDefaultDestination(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	for _, id := range []string{"s1", "s2", "s3", "s4"} {
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: id, LastSeen: time.Now(), wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: id, Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024,
				Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
	}
	m.mu.Unlock()
	if j, err := m.CreateJob(&Job{SourceNode: "s1"}); err != nil || j.Destination != "manual" {
		t.Fatalf("no real destination: %v %+v", err, j)
	}
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.mu.Unlock()
	if j, err := m.CreateJob(&Job{SourceNode: "s2"}); err != nil || j.Destination != "hci-a" {
		t.Fatalf("one real destination: %v %+v", err, j)
	}
	if j, err := m.CreateJob(&Job{SourceNode: "s3", Destination: "manual"}); err != nil || j.Destination != "manual" {
		t.Fatalf("manual by name: %v %+v", err, j)
	}
	m.mu.Lock()
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	m.mu.Unlock()
	if _, err := m.CreateJob(&Job{SourceNode: "s4"}); err == nil || !strings.Contains(err.Error(), "hci-a, hci-b") {
		t.Fatalf("several: %v", err)
	}
}
