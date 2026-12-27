package manager

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/compat"
)

// Waves, the summary's sign-ins, resolve and the event stream, per account.
func TestAccountsScopeMore(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	m, srv := testManager(t)
	m.mu.Lock()
	for _, d := range []string{"hci-a", "hci-b"} {
		m.Dests[d] = &Destination{Name: d, Driver: "auto-test"}
	}
	for _, c := range []string{"vc-a", "vc-b"} {
		m.Conns[c] = &Connection{Name: c, Kind: "vsphere", URL: "https://" + c + ".example"} // no password: both need a sign-in
	}
	mapNode(m, "n1", "app-1", &Origin{Site: "local", Connection: "vc-a"})
	mapNode(m, "n2", "app-2", &Origin{Site: "local", Connection: "vc-b"})
	m.clocks.notes = []Notice{{ID: "clock-destination", Text: "the clock of hci-a", dest: "hci-a"}, {ID: "clock-destination", Text: "the clock of hci-b", dest: "hci-b"}, {ID: "clock-manager", Text: "the manager's own clock"}}
	m.clocks.at = time.Now()
	m.mu.Unlock()
	apiPost(t, m, srv.URL+"/api/waves", `{"name":"w-a"}`)
	apiPost(t, m, srv.URL+"/api/waves", `{"name":"w-b"}`)
	pw := "a long enough secret"
	apiPost(t, m, srv.URL+"/api/accounts", `{"name":"noi","role":"operator","password":"`+pw+`","scope":{"connections":["vc-a"],"destinations":["hci-a"],"waves":["w-a"]}}`)
	noi := login(t, srv.URL, "noi", pw)
	_, b := asTok(t, "GET", srv.URL+"/api/waves", noi, "")
	if !strings.Contains(b, `"w-a"`) || strings.Contains(b, `"w-b"`) {
		t.Fatalf("waves: %s", b)
	}
	_, b = asTok(t, "GET", srv.URL+"/api/summary", noi, "")
	if !strings.Contains(b, "vc-a") || strings.Contains(b, "vc-b") || !strings.Contains(b, "the clock of hci-a") || strings.Contains(b, "the clock of hci-b") || !strings.Contains(b, "own clock") {
		t.Fatalf("summary: %s", b)
	}
	if _, b := apiGet(t, m, srv.URL+"/api/summary"); !strings.Contains(string(b), "the clock of hci-b") {
		t.Fatalf("summary of an admin: %s", b)
	}
	code, b := asTok(t, "POST", srv.URL+"/api/mappings/resolve", noi, `{"nodes":["n1","n2"],"target":{"destination":"hci-b"}}`)
	if code != 200 || !strings.Contains(b, "no such source") || !strings.Contains(b, "may not migrate to destination hci-b") {
		t.Fatalf("resolve: %d %s", code, b)
	}
	if code, b := asTok(t, "POST", srv.URL+"/api/mappings/resolve", noi, `{"nodes":["n1"],"mappings":{"rules":[]}}`); code != 403 {
		t.Fatalf("draft rules: %d %s", code, b)
	}
	if code, _ := asTok(t, "POST", srv.URL+"/api/mappings/resolve", noi, `{"nodes":["n1"],"wave":"w-b"}`); code != 400 {
		t.Fatalf("a wave out of scope: %d", code)
	}
	req, _ := http.NewRequest("GET", srv.URL+"/api/events", nil)
	req.Header.Set("Authorization", "Bearer "+noi)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("events: %d", resp.StatusCode)
	}
}

// A check report and an SCP read say a name-lookup failure in one sentence.
func TestPlainReport(t *testing.T) {
	m, _ := testManager(t)
	r := &compat.Report{Checks: []compat.Check{{ID: "login", Status: "failed",
		Detail: "Post \"https://vc.example.test/sdk\": dial tcp: lookup vc.example.test on [::1]:53: read: connection refused"}, {ID: "x", Detail: "3 datastores"}}}
	m.plainReport(r, "https://vc.example.test")
	if !strings.Contains(r.Checks[0].Detail, "cannot look up names") || r.Checks[1].Detail != "3 datastores" {
		t.Fatalf("%+v", r.Checks)
	}
	if s := m.plainReach(errors.New("dial tcp: lookup scp.example.test on 192.0.2.53:53: i/o timeout"), "https://scp.example.test", "reading"); !strings.Contains(s, "cannot look up names") {
		t.Fatal(s)
	}
}
