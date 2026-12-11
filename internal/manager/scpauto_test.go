package manager

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp/scptest"
)

// autoSCP: a manager with the fake SCP as connection "scp", added in this
// release (AutoRoute "new") unless old. Pool-A has no HCI sign-in and one
// network of the admin project (copy-net); Pool-B has none.
func autoSCP(t *testing.T, old bool) (*Manager, *scptest.Fake) {
	t.Helper()
	f := scptest.New(t)
	m := scpManager(t, t.TempDir(), f)
	m.mu.Lock()
	c := &Connection{Name: "scp", Kind: "scp", URL: f.URL(), User: scptest.AccessKey, password: scptest.SecretKey, Thumbprint: f.Fingerprint(), Auth: "keys"}
	if !old {
		c.AutoRoute = "new"
	}
	m.Conns["scp"] = c
	m.mu.Unlock()
	return m, f
}

// listPools: GET /api/connections/scp/scp, as the console reads it (refresh:
// "List again").
func listPools(t *testing.T, m *Manager, refresh bool) map[string]scpPoolView {
	t.Helper()
	u := "/api/connections/scp/scp"
	if refresh {
		u += "?refresh=1"
	}
	w := httptest.NewRecorder()
	m.hSCP(w, httptest.NewRequest("GET", u, nil), m.Conns["scp"], "scp")
	if w.Code != 200 {
		t.Fatalf("pools: %d %s", w.Code, w.Body.String())
	}
	var out struct{ Pools []scpPoolView }
	json.Unmarshal(w.Body.Bytes(), &out)
	by := map[string]scpPoolView{}
	for _, p := range out.Pools {
		by[p.ID] = p
	}
	return by
}

func autoDests(m *Manager) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for n, d := range m.Dests {
		if d.Params["auto"] == "1" {
			out = append(out, n)
		}
	}
	return out
}

// One network to copy on: the pool's SCP destination is made at the first
// read of the pools after the add, marked as made by itself, and the pool
// is ready through SCP in that same answer. A pool with no network is
// left alone. Read again: nothing more is made.
func TestSCPAutoRouteOneNetwork(t *testing.T) {
	m, f := autoSCP(t, false)
	pools := listPools(t, m, false)
	m.mu.Lock()
	d := m.Dests["scp-pool-a"]
	ar := m.Conns["scp"].AutoRoute
	m.mu.Unlock()
	if d == nil || d.Driver != "scp" || d.Params["auto"] != "1" || d.Params["network"] != "dvs-admin" || d.Params["network_name"] != "copy-net" ||
		d.Params["pool"] != scptest.PoolA || d.Params["storage"] != "" || d.Params["connection"] != "scp" {
		t.Fatalf("destination: %+v", d)
	}
	if ar != "on" {
		t.Fatalf("AutoRoute %q after the first pass", ar)
	}
	if p := pools[scptest.PoolA]; p.State != "ready" || p.Route != "scp" || len(p.SCPDests) != 1 {
		t.Fatalf("Pool-A in the same answer: %+v", p)
	}
	if p := pools[scptest.PoolB]; p.State != "needs-sign-in" || len(p.SCPDests) != 0 {
		t.Fatalf("Pool-B (no network) changed: %+v", p)
	}
	// The check of the new destination runs in the background and lists
	// the networks too: counted only once it is quiet (it raced with this
	// count on one run in three).
	settled := func() int {
		n, same := len(f.Calls("GET /janus/20180725/classic-dvswitches")), 0
		for i := 0; i < 400 && same < 25; i++ {
			time.Sleep(10 * time.Millisecond)
			if k := len(f.Calls("GET /janus/20180725/classic-dvswitches")); k != n {
				n, same = k, 0
			} else {
				same++
			}
		}
		return n
	}
	routeReads := settled()
	listPools(t, m, false)
	listPools(t, m, true)
	if got := autoDests(m); len(got) != 1 {
		t.Fatalf("made again: %v", got)
	}
	// "List again" reads no route: Pool-A has its destination, and Pool-B
	// is not looked at while scp-pool-a is the manager's one destination
	// (a second would change where a job without a destination goes).
	if n := settled() - routeReads; n != 0 {
		t.Fatalf("%d route reads on List again", n)
	}
}

// Two networks: a person chooses; nothing is made.
func TestSCPAutoRouteTwoNetworks(t *testing.T) {
	m, f := autoSCP(t, false)
	f.AddSwitch("dvs-admin-2", "second-net", scptest.AdminID, scptest.PoolA)
	if p := listPools(t, m, false)[scptest.PoolA]; p.State != "needs-sign-in" {
		t.Fatalf("Pool-A: %+v", p)
	}
	if got := autoDests(m); len(got) != 0 {
		t.Fatalf("made with two networks: %v", got)
	}
}

// Removed by a person: kept on the connection, said on the pool, and never
// made again by itself, also not on "List again".
func TestSCPAutoRouteRemovedStaysRemoved(t *testing.T) {
	m, _ := autoSCP(t, false)
	listPools(t, m, false)
	if _, err := m.removeDestination("scp-pool-a"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	rr := append([]string(nil), m.Conns["scp"].RouteRemoved...)
	m.mu.Unlock()
	if len(rr) != 1 || rr[0] != scptest.PoolA {
		t.Fatalf("RouteRemoved %v", rr)
	}
	p := listPools(t, m, true)[scptest.PoolA]
	if p.State != "needs-sign-in" || !p.RouteRemoved {
		t.Fatalf("Pool-A after the removal: %+v", p)
	}
	if got := autoDests(m); len(got) != 0 {
		t.Fatalf("made again after a person removed it: %v", got)
	}
	// A person may still set it up by hand.
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net"}`); code != 200 {
		t.Fatalf("by hand: %d %v", code, out)
	}
	m.mu.Lock()
	auto := m.Dests["scp-pool-a"].Params["auto"]
	m.mu.Unlock()
	if auto != "" {
		t.Fatal("a destination saved by a person is marked as made by itself")
	}
}

// The name scp-<pool> belongs to another destination: not made.
func TestSCPAutoRouteNameTaken(t *testing.T) {
	m, _ := autoSCP(t, false)
	m.mu.Lock()
	m.Dests["scp-pool-a"] = &Destination{Name: "scp-pool-a", Driver: "hci", Params: map[string]string{"connection": "hci-x"}}
	m.Dests["hci-y"] = &Destination{Name: "hci-y", Driver: "hci", Params: map[string]string{"connection": "hci-y"}}
	m.mu.Unlock()
	listPools(t, m, false)
	m.mu.Lock()
	d := m.Dests["scp-pool-a"]
	m.mu.Unlock()
	if d.Driver != "hci" || len(autoDests(m)) != 0 {
		t.Fatalf("the other destination was replaced or a second made: %+v %v", d, autoDests(m))
	}
}

// What is set up already keeps working: on a connection added before this
// release nothing is made, also not on "List again"; and while the manager
// has exactly one destination (the one a machine added without a
// destination goes to) nothing is made either.
func TestSCPAutoRouteKeepsExistingSetUp(t *testing.T) {
	m, _ := autoSCP(t, true)
	listPools(t, m, false)
	listPools(t, m, true)
	if got := autoDests(m); len(got) != 0 {
		t.Fatalf("made on a connection added before: %v", got)
	}

	m, _ = autoSCP(t, false)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "hci", Params: map[string]string{"connection": "hci-a"}}
	m.mu.Unlock()
	listPools(t, m, false)
	listPools(t, m, true)
	if got := autoDests(m); len(got) != 0 {
		t.Fatalf("made beside the one destination: %v", got)
	}
	m.mu.Lock()
	d, err := m.defaultDestination()
	m.mu.Unlock()
	if err != nil || d != "hci-a" {
		t.Fatalf("a job without a destination: %q %v", d, err)
	}
}

// Added through the API by an admin: marked new, and the first read of
// the pools answers with the pool made ready. Signing in again keeps what
// was noted.
func TestSCPAutoRouteOnAdd(t *testing.T) {
	m, srv := testManagerSCP(t)
	m.mu.Lock()
	delete(m.Conns, "scp")
	for n, d := range m.Dests {
		if d.Driver != "manual" {
			delete(m.Dests, n) // a fresh manager: no destination yet
		}
	}
	m.mu.Unlock()
	f := scpTestFake
	body := `{"kind":"scp","name":"scp2","url":"` + f.URL() + `","access_key":"` + scptest.AccessKey + `","secret_key":"` + scptest.SecretKey + `"}`
	if code, b := apiPost(t, m, srv.URL+"/api/connections", body); code != 200 {
		t.Fatalf("add: %d %s", code, b)
	}
	code, b := apiDo(t, m, "GET", srv.URL+"/api/connections/scp2/scp", "")
	if code != 200 || !strings.Contains(string(b), `"route":"scp"`) {
		t.Fatalf("pools after the add: %d %s", code, b)
	}
	m.mu.Lock()
	d := m.Dests["scp-pool-a"]
	ar := m.Conns["scp2"].AutoRoute
	m.mu.Unlock()
	if d == nil || d.Params["auto"] != "1" || ar != "on" {
		t.Fatalf("after the add: %+v %q", d, ar)
	}
	if _, err := m.removeDestination("scp-pool-a"); err != nil {
		t.Fatal(err)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/connections", body); code != 200 {
		t.Fatalf("sign in again: %d %s", code, b)
	}
	m.mu.Lock()
	c := m.Conns["scp2"]
	ar, rr := c.AutoRoute, append([]string(nil), c.RouteRemoved...)
	m.mu.Unlock()
	if ar != "on" || len(rr) != 1 {
		t.Fatalf("signing in again lost what was noted: %q %v", ar, rr)
	}
}
