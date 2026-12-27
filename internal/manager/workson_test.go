package manager

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// Who orders a cutover from the machine that is about to be moved is told so: known by
// the address of the request, and only where that is one machine's own.
func TestTheSourceThatARequestComesFrom(t *testing.T) {
	m, _ := testManager(t)
	now := time.Now()
	source := func(id, from string, addrs ...string) (*Node, *Job) {
		n := &Node{ID: "n-" + id, Kind: "agent", Name: id, LastSeen: now, Remote: from, JobID: id,
			AgentFiles: &inventory.AgentFiles{Program: "x", InGuest: from != ""}, Machine: &inventory.Machine{Hostname: id, NICs: []inventory.NIC{{Addrs: addrs}}}}
		j := &Job{ID: id, Name: id, SourceNode: n.ID, State: "synced", SourceAfter: "shutdown", AppGroup: "shop", Wave: "w1"}
		m.Nodes[n.ID], m.Jobs[id] = n, j
		return n, j
	}
	pos, posJob := source("pos", "192.0.2.10:50123", "192.0.2.10/24", "fe80::1/64")
	far, _ := source("far", "203.0.113.7:50124", "192.0.2.20/24") // at another site, behind its address translation
	vm, vmJob := source("vm", "", "192.0.2.30/24")                // read through its platform
	vm.Remote = "192.0.2.5:40000"
	on := func(remote string) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/me", nil)
		r.RemoteAddr = remote
		m.hMe(w, r)
		var got struct {
			Role string   `json:"role"`
			On   *WorksOn `json:"works_on"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Role != RoleAdmin {
			t.Fatalf("%v: %s", err, w.Body.String())
		}
		if got.On == nil {
			return ""
		}
		if got.On.Name != got.On.Job || got.On.Group != "shop" || got.On.Wave != "w1" {
			t.Fatalf("%+v", got.On)
		}
		return got.On.Job + " " + got.On.After
	}
	want := func(remote, want string) {
		t.Helper()
		if got := on(remote); got != want {
			t.Errorf("a request from %s: %q, want %q", remote, got, want)
		}
	}
	want("192.0.2.10:61000", "pos shutdown")
	want("[::ffff:192.0.2.10]:61000", "pos shutdown")
	want("192.0.2.30:61000", "vm shutdown")
	want("192.0.2.99:61000", "")  // another PC
	want("127.0.0.1:61000", "")   // the manager's own
	want("[fe80::1]:61000", "")   // an address that every network has
	want("192.0.2.20:61000", "")  // a PC here with the address that a machine has there
	want("203.0.113.7:61000", "") // some PC of that site
	posJob.SourceAfter = ""       // left as it is
	want("192.0.2.10:61000", "pos keep")
	far.Remote = "192.0.2.10:50125" // both come through one door
	far.Machine.NICs[0].Addrs = []string{"192.0.2.10/24"}
	want("192.0.2.10:61000", "")
	far.Machine.NICs[0].Addrs = nil
	vm.WAN = true // its reader is at another site
	want("192.0.2.30:61000", "")
	vm.WAN, vmJob.State = false, "done"
	want("192.0.2.30:61000", "")
	pos.LastSeen = now.Add(-time.Hour)
	want("192.0.2.10:61000", "")
}
