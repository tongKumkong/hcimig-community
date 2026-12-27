package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A named account's console starts from the shell held to its scope: its
// connections, its destinations (none of their settings), and the machines
// it may set up. Nothing of another account's, whatever is asked for.
func TestScopedShellAndNodes(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	m, srv := testManager(t)
	secret := map[string]string{"storage": "SECRET-DATASTORE", "connection": "SECRET-HCI"}
	agent := func(id, account, conn string) *Node {
		return &Node{ID: id, Kind: "agent", Name: "name-" + id, Account: account, Conn: conn, Secret: "secret-of-" + id, LastSeen: time.Now(),
			Machine: &inventory.Machine{Platform: "linux", OS: "Debian 12", Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30}}}, wake: make(chan struct{}, 1)}
	}
	m.mu.Lock()
	for _, d := range []string{"hci-mine", "hci-used", "hci-other"} {
		m.Dests[d] = &Destination{Name: d, Driver: "auto-test", Params: secret}
	}
	m.Conns["vc-mine"] = &Connection{Name: "vc-mine", Kind: "vsphere", URL: "https://vc-mine"}
	m.Conns["vc-other"] = &Connection{Name: "vc-other", Kind: "vsphere", URL: "https://vc-other"}
	for _, n := range []*Node{agent("own", "noi", ""), agent("theirs", "som", ""), agent("nobodys", "", ""), agent("vm-mine", "", "vc-mine"), agent("vm-other", "", "vc-other")} {
		m.Nodes[n.ID] = n
	}
	m.Nodes["col"] = &Node{ID: "col", Kind: "collector", Name: "collector", Account: "noi", LastSeen: time.Now()}
	m.Nodes["rcv"] = &Node{ID: "rcv", Kind: "receiver", Name: "new-vm", Account: "noi", LastSeen: time.Now()}
	// A machine it sees that goes to a destination it may not choose.
	src := agent("src", "", "vc-mine")
	src.JobID = "j1"
	m.Nodes["src"] = src
	j := &Job{ID: "j1", Name: "j1", SourceNode: "src", Account: "noi", Destination: "hci-mine", State: "synced", Origin: &Origin{Connection: "vc-mine"}}
	m.Jobs["j1"] = j
	m.track(j)
	m.mu.Unlock()
	pw := "a long enough secret"
	for name, role := range map[string]string{"noi": "operator", "lek": "read-only"} {
		if code, b := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"`+name+`","role":"`+role+`","password":"`+pw+`","scope":{"connections":["vc-mine"],"destinations":["hci-mine"]}}`); code != 200 {
			t.Fatalf("%s: %d %s", name, code, b)
		}
	}
	// Enrolled with the account's install code after it was made (a new
	// account does not inherit the machines of an earlier one of its name).
	m.mu.Lock()
	for id, who := range map[string]string{"own": "noi", "theirs": "som", "col": "noi", "rcv": "noi"} {
		m.Nodes[id].Account = who
	}
	j.Account = "noi"
	m.mu.Unlock()
	noi, lek := login(t, srv.URL, "noi", pw), login(t, srv.URL, "lek", pw)
	get := func(tok, p string) (int, string) { return asTok(t, "GET", srv.URL+p, tok, "") }

	// The whole state stays with the admins.
	for _, p := range []string{"/api/state", "/api/state?slim=1", "/api/state?jobs=1", "/api/destinations"} {
		if code, _ := get(noi, p); code != 403 {
			t.Errorf("%s for an operator: %d", p, code)
		}
	}
	for who, tok := range map[string]string{"operator": noi, "read-only": lek} {
		code, b := get(tok, "/api/state?jobs=0&ids=theirs,j1&slim=0")
		if code != 200 {
			t.Fatalf("%s: the shell: %d %s", who, code, b)
		}
		var s struct {
			Scoped       bool
			Destinations []scopedDest
			Connections  []struct{ Name string }
			Nodes, Jobs  []json.RawMessage
		}
		if err := json.Unmarshal([]byte(b), &s); err != nil {
			t.Fatal(err)
		}
		if !s.Scoped || len(s.Destinations) != 1 || s.Destinations[0].Name != "hci-mine" || s.Destinations[0].SeenOnly || len(s.Connections) != 1 || s.Connections[0].Name != "vc-mine" || len(s.Nodes)+len(s.Jobs) != 0 {
			t.Errorf("%s: %s", who, b)
		}
		for _, no := range []string{"SECRET", "hci-other", "vc-other", "name-theirs", "secret-of", "manager_url"} {
			if strings.Contains(b, no) {
				t.Errorf("%s is told %q: %s", who, no, b)
			}
		}
	}
	// A machine of its scope that goes elsewhere: that destination is named,
	// as one it may not choose.
	m.mu.Lock()
	m.Accounts["noi"].Scope.Destinations = []string{"hci-mine", "hci-used"}
	j.Destination = "hci-used"
	if !m.seesJob(m.Accounts["noi"], j) {
		t.Fatal("the fixture")
	}
	m.mu.Unlock()

	// The machines to set up: its own agents and the VMs of its connections.
	if code, _ := get(noi, "/api/nodes"); code != 403 {
		t.Errorf("every node: %d", code)
	}
	code, b := get(noi, "/api/nodes?free=1")
	if code != 200 || !strings.Contains(b, "name-own") || !strings.Contains(b, "name-vm-mine") {
		t.Errorf("its machines: %d %s", code, b)
	}
	for _, q := range []string{"/api/nodes?free=1", "/api/nodes?free=1&kind=receiver", "/api/nodes?free=1&kind=collector", "/api/nodes?free=1&q=theirs", "/api/nodes?free=1&q=vc-other"} {
		_, b := get(noi, q)
		for _, no := range []string{"name-theirs", "name-nobodys", "name-vm-other", `"col"`, `"rcv"`} {
			if strings.Contains(b, no) {
				t.Errorf("%s tells it %s: %s", q, no, b)
			}
		}
	}
	for id, want := range map[string]int{"own": 200, "vm-mine": 200, "theirs": 404, "nobodys": 404, "vm-other": 404, "col": 404, "rcv": 404, "none": 404} {
		code, b := get(noi, "/api/nodes/"+id)
		if code != want || strings.Contains(b, "secret-of") {
			t.Errorf("GET /api/nodes/%s: %d, want %d: %s", id, code, want, b)
		}
	}
	if code, _ := get(lek, "/api/nodes?free=1"); code != 403 {
		t.Errorf("a read-only account sets nothing up: %d", code)
	}
	// Reading them is all it gets: no removal, no uninstall.
	if code, _ := asTok(t, "DELETE", srv.URL+"/api/nodes/own", noi, ""); code != 403 {
		t.Errorf("DELETE: %d", code)
	}
	if code, _ := asTok(t, "POST", srv.URL+"/api/nodes/own/uninstall", noi, ""); code != 403 {
		t.Errorf("uninstall: %d", code)
	}
	// The report: of its machines, also those archived; the rest is not there.
	m.mu.Lock()
	hidden := &Job{ID: "j2", Name: "hidden-machine", SourceNode: "vm-other", Destination: "hci-other", State: "synced", Origin: &Origin{Connection: "vc-other"}, Wave: "night"}
	m.Jobs["j2"] = hidden
	m.track(hidden)
	m.archive = append(m.archive, &ArchivedJob{ID: "a1", Name: "old-mine", Origin: &Origin{Connection: "vc-mine"}, Destination: "hci-mine", Report: &reportMachine{Name: "old-mine", Done: true}},
		&ArchivedJob{ID: "a2", Name: "old-other", Origin: &Origin{Connection: "vc-other"}, Destination: "hci-mine", Report: &reportMachine{Name: "old-other", Done: true}})
	m.AppGroups = map[string]*AppGroup{"mixed": {Name: "mixed", Note: "GROUP-NOTE"}}
	j.AppGroup, hidden.AppGroup, j.Name = "mixed", "mixed", "seen-machine"
	m.mu.Unlock()
	for _, q := range []string{"", "?format=csv", "?format=csv&rows=cards", "?full=1", "?wave=night", "?app_group=mixed", "/open", "/open?wave=night", "/open?q=machine", "?q=machine"} {
		if _, b := get(lek, "/api/migration-report"+q); strings.Contains(b, "seen-machine") {
			t.Errorf("the report%s of an account without that destination names the machine", q)
		}
		code, b := get(noi, "/api/migration-report"+q)
		if code != 200 {
			t.Errorf("the report%s: %d", q, code)
		}
		for _, no := range []string{"hidden-machine", "old-other", "GROUP-NOTE"} {
			if strings.Contains(b, no) {
				t.Errorf("the report%s names %s", q, no)
			}
		}
		if q == "?format=csv" && (!strings.Contains(b, "seen-machine") || !strings.Contains(b, "old-mine")) {
			t.Errorf("its own machines are missing: %s", b)
		}
	}
	for id, want := range map[string]int{"j1": 200, "a1": 200, "j2": 404, "a2": 404, "none": 404} {
		if code, _ := get(noi, "/api/migration-report?job="+id); code != want {
			t.Errorf("the report of %s: %d, want %d", id, code, want)
		}
	}
	if code, b := apiGetAdmin(t, m, srv.URL+"/api/migration-report?format=csv"); code != 200 || !strings.Contains(b, "hidden-machine") || !strings.Contains(b, "old-other") {
		t.Errorf("the admin's report: %d", code)
	}
	// An admin's answers are as before.
	if code, b := apiGetAdmin(t, m, srv.URL+"/api/nodes"); code != 200 || !strings.Contains(b, "name-theirs") {
		t.Errorf("admin: %d", code)
	}
}

func apiGetAdmin(t *testing.T, m *Manager, url string) (int, string) {
	t.Helper()
	code, b := apiGet(t, m, url)
	return code, string(b)
}
