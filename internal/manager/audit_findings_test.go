package manager

// Security review (round 10): one test per finding. Each asserts what the
// code should do; the ones that fail on the current code are skipped unless
// HCIMIG_AUDIT=1, so the normal suite stays green until they are fixed:
//
//	HCIMIG_AUDIT=1 scripts/go.sh test ./internal/manager/ -run TestAudit -count=1 -v

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
)

func auditKnown(t *testing.T) {
	t.Helper()
	if os.Getenv("HCIMIG_AUDIT") != "1" {
		t.Skip("known finding of the security review; HCIMIG_AUDIT=1 runs it")
	}
}

// nodeCall posts to the node API with a node credential or the enrollment
// secret.
func nodeCall(t *testing.T, url, path, nodeID, secret, enroll, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", url+path, strings.NewReader(body))
	if nodeID != "" {
		req.Header.Set("X-Hcimig-Node", nodeID+":"+secret)
	}
	if enroll != "" {
		req.Header.Set("X-Hcimig-Enroll", enroll)
	}
	resp, err := auditClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 64<<10)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, b.String()
}

// collectorWorld: a vCenter connection whose VMs a collector reads.
func collectorWorld(t *testing.T) (*Manager, string, *Node) {
	m, srv := testManager(t)
	oldWait := PollWait
	PollWait = 200 * time.Millisecond
	t.Cleanup(func() { PollWait = oldWait })
	col, err := m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-ab12"}, "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Conns["vc-prod"] = &Connection{Name: "vc-prod", Kind: "vsphere", URL: "https://127.0.0.1:1", User: "svc-migration", password: "the-vcenter-password",
		Collector: &Collector{Name: "hcimig-collector-ab12", State: "ready", NodeID: col.ID, VMs: []CollectorVM{{VM: "vm-1", Name: "db-1"}}}}
	m.mu.Unlock()
	return m, srv.URL, col
}

// CRITICAL. Whoever holds the enrollment secret (it is in every site ISO
// and in the one-line command typed on every source machine) registers as
// kind "collector" under the name of the real collector: findNode hands it
// the real collector's node (and a new secret, which locks the real one
// out), and its next poll carries the vCenter password in an attach.
//
// Fixed (round 10): the enrollment secret creates agents and receivers only;
// a collector enrolls with the join code made for it (nodeidentity.go).
func TestAuditEnrollSecretTakesOverCollector(t *testing.T) {
	m, url, real := collectorWorld(t)
	code, b := nodeCall(t, url, "/api/node/register", "", "", m.Enroll, `{"kind":"collector","name":"hcimig-collector-ab12","version":"x"}`)
	if code == 200 {
		t.Errorf("the enrollment secret enrolled a collector: %s", b)
	}
	m.mu.Lock()
	sec := m.Nodes[real.ID].Secret
	m.mu.Unlock()
	if sec != real.Secret {
		t.Errorf("the real collector's secret was replaced")
	}
	// The join code of another collector does not make this one, nor does
	// a collector code an admin made by hand while this one reports.
	m.mu.Lock()
	other, _, err := m.collectorCodeLocked("hcimig-collector-zz99", false)
	byHand, _, err2 := m.makeCodeLocked("collector", "site B", 24, 1, false)
	m.mu.Unlock()
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	for what, c := range map[string]string{"the join code of another collector": other, "a hand-made collector code": byHand} {
		if code, b := nodeCall(t, url, "/api/node/register", "", "", c, `{"kind":"collector","name":"hcimig-collector-ab12","version":"x"}`); code == 200 {
			t.Errorf("%s enrolled a second collector under this one's name: %s", what, b)
		}
	}
	if code != 200 {
		return
	}
	var who struct{ ID, Secret string }
	json.Unmarshal([]byte(b), &who)
	_, polled := nodeCall(t, url, "/api/node/poll", who.ID, who.Secret, "", `{}`)
	if who.ID == real.ID {
		t.Errorf("a new registration took over the existing collector's identity %s (its secret was replaced)", real.ID)
	}
	if strings.Contains(polled, "the-vcenter-password") {
		t.Errorf("a node that only knew the enrollment secret received the vCenter password: %s", polled)
	}
}

// CRITICAL. A compromised source machine needs not even the enrollment
// secret: its own agent's node id and secret re-register it as kind
// "collector" with the collector's name (registerWith overwrites Kind and
// Name of a known node), and the vCenter password follows on its poll.
//
// Fixed (round 10): a node's kind is fixed at its first enrolment.
func TestAuditAgentReRegistersAsCollector(t *testing.T) {
	m, url, _ := collectorWorld(t)
	m.mu.Lock()
	ag := mapNode(m, "agent-1", "web-1", &Origin{Site: "local", Connection: "vc-prod"})
	ag.Secret = "agent-secret-0123456789"
	m.mu.Unlock()
	code, b := nodeCall(t, url, "/api/node/register", "agent-1", "agent-secret-0123456789", "",
		`{"id":"agent-1","secret":"agent-secret-0123456789","kind":"collector","name":"hcimig-collector-ab12","version":"x"}`)
	if code == 200 {
		var who struct{ ID, Secret string }
		json.Unmarshal([]byte(b), &who)
		_, polled := nodeCall(t, url, "/api/node/poll", who.ID, who.Secret, "", `{}`)
		if strings.Contains(polled, "the-vcenter-password") {
			t.Errorf("a source agent re-registered as the collector and received the vCenter password: %s", polled)
		}
	}
	m.mu.Lock()
	kind := m.Nodes["agent-1"].Kind
	m.mu.Unlock()
	if kind != "agent" {
		t.Errorf("a node changed its own kind from agent to %s by registering again", kind)
	}
}

// HIGH. The same with "receiver": a source agent re-registers as a
// receiver with the MAC of another migration's new VM (with keep_mac it is
// the source's own, known on the network) and is bound to that job: the
// manager sends it the job's token and the source copies its disks to it.
//
// Fixed (round 10): the kind is fixed, and a new VM is bound once.
func TestAuditAgentReRegistersAsReceiver(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m, "victim", "payroll-db", &Origin{Site: "local", Connection: "vc"})
	ag := mapNode(m, "evil", "web-1", &Origin{Site: "local", Connection: "vc"})
	ag.Secret = "evil-secret-0123456789"
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "victim", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.VM = "provisioned", &dest.VM{ID: "vm-9", MACs: []string{"00:50:56:aa:bb:cc"}}
	m.mu.Unlock()
	nodeCall(t, srv.URL, "/api/node/register", "evil", "evil-secret-0123456789", "",
		`{"id":"evil","secret":"evil-secret-0123456789","kind":"receiver","name":"x","macs":["00:50:56:aa:bb:cc"],"version":"x"}`)
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Receiver == "evil" {
		t.Errorf("a source agent made itself the receiver of another machine's migration (it gets the job token and the disks)")
	}
}

// HIGH. An operator with add_sources adds a "source" under the name of a
// connection outside its scope: the admin's connection is replaced (URL,
// user, password), the new one is marked as the operator's, and connIn
// then puts every job of that connection in the operator's scope.
func TestAuditOperatorReplacesConnectionByName(t *testing.T) {
	w := newAuditWorld(t)
	var rows []vmRow
	var calls int32
	connKinds["audit-k"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "audit-k") })
	code, b := w.call("POST", "/api/connections", w.opAdd, `{"name":"vc-bravo","kind":"audit-k","url":"https://127.0.0.1:1","user":"mine","password":"mine-mine"}`)
	w.m.mu.Lock()
	c := w.m.Conns["vc-bravo"]
	owner, url := c.Account, c.URL
	w.m.mu.Unlock()
	if code == 200 || owner == "opadd" || url != "https://127.0.0.1:1/vc-bravo" {
		t.Errorf("operator replaced the out-of-scope connection vc-bravo: %d %s (owner %q, url %s)", code, b, owner, url)
	}
	if code, _ := w.call("GET", "/api/jobs/"+w.jB, w.opAdd, ""); code == 200 {
		t.Errorf("after that, bravo's job is in the operator's scope")
	}
}

// MEDIUM. A job's diagnostics bundle (allowed to read-only accounts that
// see the job) carries every connection (name, URL, user, the VMs it
// reads) and the manager's own events of all jobs in a time window.
func TestAuditJobBundleShowsOtherScopes(t *testing.T) {
	// Fixed (round 10): connections and the event tail filtered by scope.
	w := newAuditWorld(t)
	code, b := w.call("GET", "/api/jobs/"+w.jA+"/bundle", w.ro, "")
	if code != 200 {
		t.Fatalf("bundle: %d", code)
	}
	if hit := bravoIn(b); len(hit) > 0 {
		t.Errorf("read-only/alpha's bundle of its own job names bravo: %v", hit)
	}
}

// LOW. POST /api/jobs/{id}/set-wave skips the wave scope check that
// /api/machines/act makes: an operator moves its machine into a wave it
// was not given (the wave's window, limits and source_after then apply).
func TestAuditSetWaveOutsideScope(t *testing.T) {
	w := newAuditWorld(t)
	code, b := w.call("POST", "/api/jobs/"+w.jA+"/set-wave?arg=wave-bravo", w.opA, "")
	if code == 200 {
		t.Errorf("operator/alpha put its job into wave-bravo: %d %s", code, b)
	}
}

// MEDIUM (design). A job is in an account's scope when ANY of its
// connection, destination, tenant or wave is (seesJob), and an operator
// may then do everything to it. An operator given only the destination
// dest-bravo (its sources are vc-alpha) can order bravo's production
// source vc-bravo shut down at the cutover, or cut it over.
func TestAuditDestinationScopeActsOnForeignSource(t *testing.T) {
	// Fixed (round 10): one scope rule (inScope): source AND destination side.
	w := newAuditWorld(t)
	if code, b := apiPost(t, w.m, w.url+"/api/accounts", `{"name":"opd","role":"operator","password":"`+auditPW+`","scope":{"connections":["vc-alpha"],"destinations":["dest-bravo"]}}`); code != 200 {
		t.Fatalf("account: %d %s", code, b)
	}
	tok := login(t, w.url, "opd", auditPW)
	if code, b := w.call("POST", "/api/jobs/"+w.jB+"/source-after?arg=shutdown", tok, ""); code == 200 {
		t.Errorf("an operator scoped to the destination ordered the shutdown of a source outside its connections: %d %s", code, b)
	}
}

// MEDIUM. The CSV report writes names as the platform gave them: a VM
// called "=HYPERLINK(...)" becomes a formula in the spreadsheet of whoever
// opens the report.
//
// Fixed (round 10): proto.CSVCell on every cell of every CSV.
func TestAuditReportCSVFormula(t *testing.T) {
	out, err := renderReportCSV([]*reportMachine{{Name: `=HYPERLINK("https://192.0.2.1/x","open")`, Source: "+cmd", OS: "@SUM(1)", Destination: "-2+3"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(out), "\n")[1:] {
		for _, f := range strings.Split(l, ",") {
			f = strings.TrimPrefix(f, `"`)
			if f != "" && strings.ContainsAny(f[:1], "=+-@") {
				t.Errorf("a cell starts with %q: a spreadsheet reads it as a formula: %s", f[:1], l)
				break
			}
		}
	}
}
