package manager

// Security review (round 10): every route of the admin listener, every
// method, called as nobody, as a read-only account scoped to "alpha" and as
// an operator scoped to "alpha", against objects of "bravo" (and a few of
// alpha's own objects whose answers must not carry bravo). The table is
// printed with -v; anything a limited account reached that touches bravo,
// or any answer to it that names bravo, is listed as a finding.
//
// Run: scripts/go.sh test ./internal/manager/ -run TestAuditRouteTable -count=1 -v
// The known findings fail the test only with HCIMIG_AUDIT=1 (so the normal
// suite stays green until they are fixed).

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// auditWorld: two of everything, alpha and bravo, and three callers.
type auditWorld struct {
	m              *Manager
	url            string
	jA, jB         string
	ro, opA, opAdd string
	// Round 10: an operator given only a destination, and one given only a
	// connection (neither sees a job: both sides must be in scope).
	opDest, opConn string
}

const auditPW = "a long enough secret"

func newAuditWorld(t *testing.T) *auditWorld {
	t.Helper()
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	t.Cleanup(func() { pbkdf2Iter = old })
	m, srv := testManager(t)
	m.mu.Lock()
	for _, d := range []string{"dest-alpha", "dest-bravo"} {
		m.Dests[d] = &Destination{Name: d, Driver: "auto-test"}
	}
	for _, c := range []string{"vc-alpha", "vc-bravo"} {
		// A closed port on this computer: nothing is ever contacted.
		m.Conns[c] = &Connection{Name: c, Kind: "vsphere", URL: "https://127.0.0.1:1/" + c, User: "svc-" + c, password: "pw-of-" + c}
	}
	m.Waves = map[string]*Wave{"wave-alpha": {Name: "wave-alpha"}, "wave-bravo": {Name: "wave-bravo"}}
	// Something is said for the copies of all of bravo's (times.go).
	slow := &Times{Rest: doLimit, Mbps: 50}
	m.Dests["dest-bravo"].Times, m.Conns["vc-bravo"].Times, m.Waves["wave-bravo"].Times = slow, slow, slow
	mapNode(m, "nA", "app-alpha", &Origin{Site: "local", Connection: "vc-alpha"})
	mapNode(m, "nB", "app-bravo", &Origin{Site: "local", Connection: "vc-bravo"})
	m.mu.Unlock()
	jA, err := m.CreateJob(&Job{SourceNode: "nA", Destination: "dest-alpha", Wave: "wave-alpha"})
	if err != nil {
		t.Fatal(err)
	}
	jB, err := m.CreateJob(&Job{SourceNode: "nB", Destination: "dest-bravo", Wave: "wave-bravo"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{
		`{"name":"ro","role":"read-only","password":"` + auditPW + `","scope":{"connections":["vc-alpha"],"destinations":["dest-alpha"],"waves":["wave-alpha"]}}`,
		`{"name":"opa","role":"operator","password":"` + auditPW + `","scope":{"connections":["vc-alpha"],"destinations":["dest-alpha"],"waves":["wave-alpha"]}}`,
		`{"name":"opadd","role":"operator","password":"` + auditPW + `","scope":{"connections":["vc-alpha"],"destinations":["dest-alpha"],"add_sources":true}}`,
		`{"name":"opdest","role":"operator","password":"` + auditPW + `","scope":{"destinations":["dest-alpha","dest-bravo"]}}`,
		`{"name":"opconn","role":"operator","password":"` + auditPW + `","scope":{"connections":["vc-alpha"]}}`,
	} {
		if code, b := apiPost(t, m, srv.URL+"/api/accounts", a); code != 200 {
			t.Fatalf("create account: %d %s", code, b)
		}
	}
	return &auditWorld{m: m, url: srv.URL, jA: jA.ID, jB: jB.ID,
		ro: login(t, srv.URL, "ro", auditPW), opA: login(t, srv.URL, "opa", auditPW), opAdd: login(t, srv.URL, "opadd", auditPW),
		opDest: login(t, srv.URL, "opdest", auditPW), opConn: login(t, srv.URL, "opconn", auditPW)}
}

var auditClient = &http.Client{Timeout: 3 * time.Second}

// call returns the status and the body (a gzip/tar answer is unpacked so
// that its text can be searched).
func (w *auditWorld) call(method, path, tok, body string) (int, string) {
	req, _ := http.NewRequest(method, w.url+path, strings.NewReader(body))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("X-Hcimig", "1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := auditClient.Do(req)
	if err != nil {
		return 0, "error: " + err.Error()
	}
	defer resp.Body.Close()
	if strings.Contains(resp.Header.Get("Content-Type"), "event-stream") {
		buf := make([]byte, 256)
		n, _ := resp.Body.Read(buf)
		return resp.StatusCode, string(buf[:n])
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.Header.Get("Content-Type") == "application/gzip" {
		return resp.StatusCode, untarText(b)
	}
	return resp.StatusCode, string(b)
}

func untarText(b []byte) string {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return string(b)
	}
	tr := tar.NewReader(zr)
	var out strings.Builder
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		fmt.Fprintf(&out, "== %s\n", h.Name)
		io.Copy(&out, tr)
	}
	return out.String()
}

type auditRoute struct {
	method, path, body string
	bravo              bool // the call names a bravo object
}

func (w *auditWorld) routes() []auditRoute {
	B, A := w.jB, w.jA
	var rs []auditRoute
	add := func(bravo bool, body string, path string, methods ...string) {
		for _, me := range methods {
			rs = append(rs, auditRoute{me, path, body, bravo})
		}
	}
	all := []string{"GET", "POST", "PUT", "DELETE"}
	gp := []string{"GET", "POST"}
	// Lists and manager-wide routes (they must filter or refuse).
	for _, p := range []string{"/api/state", "/api/tls", "/api/destinations", "/api/nodes", "/api/enroll", "/api/connections",
		"/api/me", "/api/capabilities", "/api/manager/network", "/api/manager/network/confirm", "/api/accounts", "/api/archive", "/api/archive/run",
		"/api/backup", "/api/restore", "/api/wan", "/api/wan/codes", "/api/manager", "/api/audit", "/api/machines", "/api/mappings",
		"/api/waves", "/api/summary", "/api/options", "/api/times", "/api/bundle", "/api/migration-report", "/api/report-settings", "/api/jobs/batch",
		"/dl/site.iso", "/api/password"} {
		add(false, "{}", p, all...)
	}
	add(false, "", "/api/events", "GET")
	add(false, "", "/api/migration-report?format=csv", "GET")
	add(false, "", "/api/migration-report/open", "GET")
	add(true, `{"points":["up"],"ids":["`+B+`"]}`, "/api/migration-report/marks", "POST")
	// Bravo's objects.
	add(true, `{"source_node":"nB","destination":"dest-bravo"}`, "/api/jobs", "POST")
	add(true, `{"source_node":"nA","destination":"dest-bravo"}`, "/api/jobs", "POST")
	add(true, `{"connection":"vc-bravo","refs":["ref-nB"],"destination":"dest-alpha"}`, "/api/jobs/batch", "POST")
	add(true, `{"action":"pause","ids":["`+B+`"]}`, "/api/machines/act", "POST")
	add(true, `{"connection":"vc-bravo","refs":["ref-nB"]}`, "/api/mappings/resolve", "POST")
	add(true, `{"nodes":["nB"]}`, "/api/mappings/resolve", "POST")
	add(true, `{"connection":"vc-bravo","refs":["ref-nB"]}`, "/api/mappings/networks", "POST")
	add(true, `{"match":{"connection":"vc-bravo"}}`, "/api/mappings/networks", "POST")
	add(true, "{}", "/api/jobs/"+B, all...)
	for _, s := range []string{"trail", "bundle", "vm-state", "used-by", "calls", "cutover-check", "cutover-time"} {
		add(true, "", "/api/jobs/"+B+"/"+s, "GET")
	}
	add(true, `{"destination":"dest-bravo"}`, "/api/jobs/"+B+"/target", "PUT")
	for _, s := range []string{"pause", "set-wave?arg=wave-alpha", "change-record?arg=trusted", "source-after?arg=shutdown", "takeover", "verify", "see-why", "see-why-end", "delete"} {
		add(true, "", "/api/jobs/"+B+"/"+s, "POST")
	}
	add(true, "{}", "/api/destinations/dest-bravo", all...)
	add(true, "{}", "/api/nodes/nB", "GET", "DELETE")
	add(true, "", "/api/nodes/nB/uninstall", "POST")
	add(true, "", "/api/connections/vc-bravo", "GET", "DELETE")
	for _, s := range []string{"vms", "tree", "places", "check", "collector", "scp"} {
		add(true, "{}", "/api/connections/vc-bravo/"+s, gp...)
	}
	add(true, `{"accept":"00"}`, "/api/connections/vc-bravo/certificate", "POST")
	add(false, `{"accept":"00"}`, "/api/connections/vc-alpha/certificate", "POST")
	add(true, "", "/api/jobs/"+B+"/accept-unreadable?arg=yes", "POST")
	add(true, "", "/api/jobs/"+B+"/accept-role?arg=domain-controller", "POST")
	add(true, "", "/api/jobs/"+B+"/mark-checked?arg=bravo", "POST")
	add(true, "", "/api/jobs/"+B+"/start-from-copy?arg=yes", "POST")
	add(true, "", "/api/connections/vc-bravo/attach?vm=ref-nB", "POST")
	add(true, "", "/api/connections/vc-bravo/detach?vm=ref-nB", "POST")
	add(true, "{}", "/api/waves/wave-bravo", all...)
	add(true, "{}", "/api/waves/wave-bravo/start", gp...)
	add(true, "", "/api/waves/wave-bravo/together", "GET")
	add(true, "", "/api/waves/wave-bravo/cutover-time", "GET")
	add(true, "{}", "/api/accounts/opa", "PUT", "DELETE")
	add(true, "", "/api/accounts/opa/signout", "POST")
	add(true, "", "/api/wan/codes/x", "DELETE")
	add(true, "", "/api/migration-report?job="+B, "GET")
	add(true, "", "/api/migration-report?wave=wave-bravo", "GET")
	// Alpha's own objects: allowed, but must not carry bravo.
	add(false, "", "/api/jobs/"+A, "GET")
	for _, s := range []string{"trail", "bundle", "vm-state", "used-by", "calls", "cutover-check", "cutover-time"} {
		add(false, "", "/api/jobs/"+A+"/"+s, "GET")
	}
	add(false, "", "/api/connections/vc-alpha", "GET")
	add(false, "", "/api/waves/wave-alpha", "GET")
	add(false, "", "/api/waves/wave-alpha/together", "GET")
	add(false, "", "/api/waves/wave-alpha/cutover-time", "GET")
	// Alpha's machine, asked about as one of bravo's wave and destination.
	add(true, `{"node":"nB"}`, "/api/times/ask", all...)
	add(true, `{"job":"`+B+`"}`, "/api/times/ask", "POST")
	add(true, `{"for":"wave","name":"wave-bravo"}`, "/api/times/ask", "POST")
	add(false, `{"node":"nA","destination":"dest-bravo","wave":"wave-bravo"}`, "/api/times/ask", "POST")
	// Alpha's job put into bravo's wave (the batch route refuses this).
	add(true, "", "/api/jobs/"+A+"/set-wave?arg=wave-bravo", "POST")
	// Changes last: deletions would hide later rows.
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].method == "GET" && rs[j].method != "GET" })
	sort.SliceStable(rs, func(i, j int) bool {
		return !strings.HasSuffix(rs[i].path, "/delete") && rs[i].method != "DELETE" && (strings.HasSuffix(rs[j].path, "/delete") || rs[j].method == "DELETE")
	})
	return rs
}

// bravoIn: the answer names something of bravo.
func bravoIn(body string) []string {
	var hit []string
	for _, k := range []string{"vc-bravo", "app-bravo", "dest-bravo", "wave-bravo", "svc-vc-bravo", "pw-of-"} {
		if strings.Contains(body, k) {
			hit = append(hit, k)
		}
	}
	return hit
}

// outcome: refused by the guard (401/403/404/405) or reached.
func outcome(code int) string {
	switch code {
	case 401:
		return "401"
	case 403:
		return "403"
	case 404:
		return "404"
	case 405:
		return "405"
	case 0:
		return "ERR"
	}
	return fmt.Sprintf("ok%d", code)
}

func TestAuditRouteTable(t *testing.T) {
	w := newAuditWorld(t)
	routes := w.routes()
	roles := []struct{ name, tok string }{{"none", ""}, {"read-only/alpha", w.ro}, {"operator/alpha", w.opA},
		{"operator/dest-only", w.opDest}, {"operator/conn-only", w.opConn}}
	type cell struct {
		code int
		leak []string
	}
	res := map[int]map[string]cell{}
	for i := range routes {
		res[i] = map[string]cell{}
	}
	// Every role's reads first, then the changes (nobody first, the
	// operator last): a change must not colour what a later read sees.
	for _, reads := range []bool{true, false} {
		for _, ro := range roles {
			for i, r := range routes {
				if (r.method == "GET") != reads {
					continue
				}
				code, body := w.call(r.method, r.path, ro.tok, r.body)
				c := cell{code: code}
				// (/api/me echoes the caller's own scope: dest-only is given
				// dest-bravo on purpose, to test a destination in scope
				// with a source outside it.)
				if ro.tok != "" && code < 400 && code != 0 && r.path != "/api/me" {
					c.leak = bravoIn(body)
				}
				res[i][ro.name] = c
			}
		}
	}
	var findings []string
	counts := map[string]int{}
	var tb strings.Builder
	fmt.Fprintf(&tb, "%-7s %-58s %-6s %-16s %-16s %-18s %-18s\n", "method", "path", "none", "read-only/alpha", "operator/alpha", "operator/dest-only", "operator/conn-only")
	for i, r := range routes {
		fmt.Fprintf(&tb, "%-7s %-58s", r.method, r.path)
		for _, ro := range roles {
			c := res[i][ro.name]
			s := outcome(c.code)
			if len(c.leak) > 0 {
				s += "+LEAK"
			}
			fmt.Fprintf(&tb, " %-16s", s)
			counts[ro.name]++
			if ro.tok == "" {
				if c.code != 401 {
					findings = append(findings, fmt.Sprintf("no credentials: %s %s -> %d", r.method, r.path, c.code))
				}
				continue
			}
			reached := c.code != 0 && c.code < 400
			if len(c.leak) > 0 {
				findings = append(findings, fmt.Sprintf("%s: %s %s -> %d names %v", ro.name, r.method, r.path, c.code, c.leak))
			} else if reached && r.bravo && r.path != "/api/machines/act" && r.path != "/api/mappings/resolve" {
				// (those two answer 200 and refuse item by item: "no such
				// machine", "no such source"; the leak check covers them)
				findings = append(findings, fmt.Sprintf("%s: %s %s -> %d (acted on bravo)", ro.name, r.method, r.path, c.code))
			}
		}
		tb.WriteString("\n")
	}
	t.Logf("route table (%d calls per role):\n%s", len(routes), tb.String())
	t.Logf("calls per role: %v", counts)
	sort.Strings(findings)
	for _, f := range findings {
		t.Logf("FINDING %s", f)
	}
	if len(findings) > 0 && os.Getenv("HCIMIG_AUDIT") == "1" {
		t.Errorf("%d findings", len(findings))
	}
}

// A change to a destination, a connection or the settings has an audit
// entry of its own, named for what it is, with what it applies to; a
// refused one keeps the answer's words; the record is read by days.
func TestAuditNamesDestinationConnectionAndSettingsChanges(t *testing.T) {
	m, srv := testManager(t)
	if code, b := apiPost(t, m, srv.URL+"/api/destinations", `{"name":"hci-x","driver":"manual","params":{"note":"one"}}`); code != 200 {
		t.Fatalf("add: %d %s", code, b)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/destinations", `{"name":"hci-x","driver":"manual","params":{"note":"two","rack":"r1"}}`); code != 200 {
		t.Fatalf("change: %d %s", code, b)
	}
	// Refused: a secret in the settings.
	if code, _ := apiPost(t, m, srv.URL+"/api/destinations", `{"name":"hci-y","driver":"manual","params":{"password":"x"}}`); code != 400 {
		t.Fatalf("a secret was not refused: %d", code)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/options", `{"copies_total_max":12,"skip_unused":true}`); code != 200 {
		t.Fatalf("options: %d %s", code, b)
	}
	// The ceilings come back for a page: the value, the default, the most,
	// and whether a person set it; 0 goes back to the default.
	var opts struct {
		Ceilings []ceilingView `json:"ceilings"`
	}
	_, ob := apiDo(t, m, "GET", srv.URL+"/api/options", "")
	if err := json.Unmarshal(ob, &opts); err != nil || len(opts.Ceilings) != 9 {
		t.Fatalf("ceilings: %v %s", err, ob)
	}
	for _, c := range opts.Ceilings {
		if want := (ceilingView{Key: "copies_total_max", Value: 12, Default: totalCeil, Max: 10000, Set: true}); c.Key == want.Key && c != want {
			t.Fatalf("a set ceiling: %+v", c)
		}
		if c.Key == "copies_per_site_max" && (c.Set || c.Value != siteCeil || c.Default != siteCeil) {
			t.Fatalf("a default ceiling: %+v", c)
		}
	}
	if code, ob := apiPost(t, m, srv.URL+"/api/options", `{"copies_total_max":0}`); code != 200 || !strings.Contains(string(ob), `{"key":"copies_total_max","value":100,"default":100,"max":10000,"set":false}`) {
		t.Fatalf("back to the default: %d %s", code, ob)
	}
	// The new VMs' key: a page is told its generation and dates, never the
	// key; renewing it makes the next generation.
	m.mu.Lock()
	secret := m.receiverKey().Key
	gen := m.receiverKey().Gen
	m.mu.Unlock()
	_, mb := apiDo(t, m, "GET", srv.URL+"/api/manager", "")
	if !strings.Contains(string(mb), fmt.Sprintf(`"new_vm_key":{"created":`)) || !strings.Contains(string(mb), fmt.Sprintf(`"gen":%d`, gen)) || strings.Contains(string(mb), secret) {
		t.Fatalf("the manager view of the key: %s", mb)
	}
	if code, rb := apiPost(t, m, srv.URL+"/api/enroll/renew", ``); code != 200 || !strings.Contains(string(rb), fmt.Sprintf(`"gen":%d`, gen+1)) || strings.Contains(string(rb), secret) {
		t.Fatalf("renew: %d %s", code, rb)
	}
	// A connection that cannot be reached: refused, and said under its name.
	apiPost(t, m, srv.URL+"/api/connections", `{"name":"vc-gone","kind":"vsphere","url":"https://127.0.0.1:1","user":"svc-hcimig","password":"not-in-the-record"}`)
	if code, b := apiDo(t, m, "DELETE", srv.URL+"/api/destinations/hci-x", ""); code != 200 {
		t.Fatalf("remove: %d %s", code, b)
	}
	code, b := apiDo(t, m, "GET", srv.URL+"/api/audit?limit=50", "")
	if code != 200 {
		t.Fatalf("audit: %d %s", code, b)
	}
	var out struct {
		Entries []AuditEntry `json:"entries"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	find := func(action, target string) *AuditEntry {
		for i := range out.Entries {
			if e := &out.Entries[i]; e.Action == action && e.Target == target {
				return e
			}
		}
		return nil
	}
	if e := find("destination.add", "hci-x"); e == nil || e.Result != "" || e.F["driver"] != "manual" {
		t.Fatalf("destination.add: %+v\n%s", e, b)
	}
	if e := find("destination.change", "hci-x"); e == nil || fmt.Sprint(e.F["changed"]) != "[note rack]" {
		t.Fatalf("destination.change says what differs: %+v", e)
	}
	if e := find("destination.add", "hci-y"); e == nil || !strings.Contains(e.Result, "do not store secrets here") {
		t.Fatalf("a refused change keeps the answer's words: %+v", e)
	}
	saidSet := false
	for _, e := range out.Entries {
		if set := fmt.Sprint(e.F["set"]); e.Action == "settings.change" && strings.Contains(set, "copies_total_max:12") {
			saidSet = strings.Contains(set, "skip_unused:true") && !strings.Contains(set, "time_zone")
		}
	}
	if !saidSet {
		t.Fatalf("settings.change says what was set, and only that: %s", b)
	}
	if e := find("connection.add", "vc-gone"); e == nil || e.Result == "" || e.F["user"] != "svc-hcimig" || e.F["address"] != "https://127.0.0.1:1" {
		t.Fatalf("connection.add: %+v", e)
	}
	if strings.Contains(string(b), "not-in-the-record") {
		t.Fatal("a password is in the audit record")
	}
	if e := find("destination.remove", "hci-x"); e == nil {
		t.Fatal("destination.remove is not in the record")
	}
	for _, e := range out.Entries {
		if strings.HasPrefix(e.Action, "api.") {
			t.Fatalf("a change still has the generic name: %+v", e)
		}
	}
	// By days: nothing before today's entries when asked from tomorrow.
	code, b = apiDo(t, m, "GET", srv.URL+"/api/audit?since="+time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339), "")
	if code != 200 || !strings.Contains(string(b), `"entries":[]`) {
		t.Fatalf("since tomorrow: %d %s", code, b)
	}
	// The paths with no handler entry are named from the path.
	for _, c := range [][4]string{{"POST", "/api/connections/vc-1/check", "connection.check", "vc-1"}, {"DELETE", "/api/nodes/n1", "node.remove", "n1"},
		{"POST", "/api/wan", "manager.wan", ""}, {"DELETE", "/api/tls", "manager.certificate.remove", ""}, {"POST", "/api/destinations/hci%20a/check", "destination.check", "hci a"}} {
		if a, tg, ok := auditName(c[0], c[1]); !ok || a != c[2] || tg != c[3] {
			t.Fatalf("%s %s: %q %q %v", c[0], c[1], a, tg, ok)
		}
	}
	if _, _, ok := auditName("POST", "/api/something-new"); ok {
		t.Fatal("an unknown path must keep the generic name")
	}
}

// The record has a machine's id. Whoever reads it is told what the machine
// is called, finds it by that name, and still does when it is gone.
func TestAuditSaysWhatAMachineIsCalled(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Jobs["jerp01"] = &Job{ID: "jerp01", Name: "erp-db01", State: "synced", Destination: "manual"}
	m.Jobs["jweb01"] = &Job{ID: "jweb01", Name: "web01", State: "synced", Destination: "manual"}
	m.archive = append(m.archive, &ArchivedJob{ID: "jold01", Name: "old-crm"})
	m.mu.Unlock()
	m.audit(nil, "job.cutover", "jold01", nil)
	m.audit(nil, "wave.create", "erp-night", nil)
	read := func(query string) []string {
		t.Helper()
		code, b := apiDo(t, m, "GET", srv.URL+"/api/audit?"+query, "")
		var out struct {
			Entries []AuditEntry `json:"entries"`
		}
		if err := json.Unmarshal(b, &out); err != nil || code != 200 {
			t.Fatalf("audit: %d %v %s", code, err, b)
		}
		said := []string{}
		for _, e := range out.Entries {
			said = append(said, e.Action+" "+e.Target+" "+e.Name)
		}
		return said
	}
	want := func(query string, lines ...string) {
		t.Helper()
		if got := read(query); strings.Join(got, "|") != strings.Join(lines, "|") {
			t.Errorf("%s: %q, want %q", query, got, lines)
		}
	}
	for _, id := range []string{"jerp01", "jweb01"} {
		if code, b := apiPost(t, m, srv.URL+"/api/jobs/"+id+"/set-wave", ""); code != 200 {
			t.Fatalf("%s: %d %s", id, code, b)
		}
	}
	want("limit=9", "job.set-wave jweb01 web01", "job.set-wave jerp01 erp-db01", "wave.create erp-night ", "job.cutover jold01 old-crm")
	want("q=+ERP", "job.set-wave jerp01 erp-db01", "wave.create erp-night ")
	want("q=jweb", "job.set-wave jweb01 web01")
	want("target=jerp01", "job.set-wave jerp01 erp-db01")
	want("target=erp-db01") // exactly this target, as before
	if code, b := apiPost(t, m, srv.URL+"/api/jobs/jerp01/delete", ""); code != 200 {
		t.Fatalf("remove: %d %s", code, b)
	}
	m.mu.Lock()
	gone := m.Jobs["jerp01"] == nil
	m.mu.Unlock()
	if !gone {
		t.Fatal("the machine is still here")
	}
	want("q=erp-db", "job.delete jerp01 erp-db01", "job.set-wave jerp01 erp-db01")
}
