package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func asTok(t *testing.T, method, url, tok, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewBufferString(body))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("X-Hcimig", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	return resp.StatusCode, b.String()
}

func login(t *testing.T, url, name, pw string) string {
	t.Helper()
	code, b := asTok(t, "POST", url+"/api/login", "", `{"name":"`+name+`","password":"`+pw+`"}`)
	var out struct{ Token string }
	json.Unmarshal([]byte(b), &out)
	if code != 200 || out.Token == "" {
		t.Fatalf("login %s: %d %s", name, code, b)
	}
	return out.Token
}

func TestAccountsScope(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000 // the test's own hashes; the rule is checked in auth_test
	defer func() { pbkdf2Iter = old }()
	m, srv := testManager(t)
	m.mu.Lock()
	for _, d := range []string{"hci-a", "hci-b", "hci-c"} {
		m.Dests[d] = &Destination{Name: d, Driver: "auto-test"}
	}
	for _, c := range []string{"vc-a", "vc-b"} {
		m.Conns[c] = &Connection{Name: c, Kind: "vsphere", URL: "https://" + c + ".example"}
	}
	mapNode(m, "n1", "app-1", &Origin{Site: "local", Connection: "vc-a"})
	mapNode(m, "n2", "app-2", &Origin{Site: "local", Connection: "vc-b"})
	mapNode(m, "n3", "app-3", &Origin{Site: "local", Connection: "vc-b"})
	mapNode(m, "n4", "app-4", &Origin{Site: "local", Connection: "vc-a"})
	mapNode(m, "n5", "app-5", &Origin{Site: "local", Connection: "vc-b"})
	m.mu.Unlock()
	j1, _ := m.CreateJob(&Job{SourceNode: "n1", Destination: "hci-a"})
	j2, _ := m.CreateJob(&Job{SourceNode: "n2", Destination: "hci-b"})
	j3, _ := m.CreateJob(&Job{SourceNode: "n3", Destination: "hci-c"})

	pw := "a long enough secret"
	for _, a := range []string{
		`{"name":"noi","role":"operator","password":"` + pw + `","scope":{"connections":["vc-a"],"destinations":["hci-a"],"add_sources":true}}`,
		// Round 10: both sides must be in scope (vc-b's job to hci-c is not).
		`{"name":"lek","role":"read-only","password":"` + pw + `","scope":{"connections":["vc-b"],"destinations":["hci-b"]}}`} {
		if code, b := apiPost(t, m, srv.URL+"/api/accounts", a); code != 200 {
			t.Fatalf("create: %d %s", code, b)
		}
	}
	if code, _ := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"x","role":"operator","password":"short"}`); code != 400 {
		t.Fatal("a short password")
	}
	_, list := apiDo(t, m, "GET", srv.URL+"/api/accounts", "")
	if strings.Contains(string(list), "hash") || strings.Contains(string(list), "salt") {
		t.Fatalf("the hash is never shown: %s", list)
	}
	if code, _ := asTok(t, "POST", srv.URL+"/api/login", "", `{"name":"noi","password":"wrong wrong wrong"}`); code != 401 {
		t.Fatal("a wrong password")
	}
	noi, lek := login(t, srv.URL, "noi", pw), login(t, srv.URL, "lek", pw)

	// Lists, filtered by the manager.
	_, b := asTok(t, "GET", srv.URL+"/api/machines", noi, "")
	if !strings.Contains(b, j1.ID) || strings.Contains(b, j2.ID) || strings.Contains(b, j3.ID) || strings.Contains(b, "app-2") {
		t.Fatalf("noi's machines: %s", b)
	}
	_, b = asTok(t, "GET", srv.URL+"/api/machines", lek, "")
	if !strings.Contains(b, j2.ID) || strings.Contains(b, j1.ID) || strings.Contains(b, j3.ID) {
		t.Fatalf("lek's machines: %s", b)
	}
	_, b = asTok(t, "GET", srv.URL+"/api/summary", lek, "")
	if strings.Contains(b, "app-1") || strings.Contains(b, "app-3") {
		t.Fatalf("lek's summary: %s", b)
	}
	_, b = asTok(t, "GET", srv.URL+"/api/connections", noi, "")
	if !strings.Contains(b, `"vc-a"`) || strings.Contains(b, `"vc-b"`) {
		t.Fatalf("noi's connections: %s", b)
	}
	if code, _ := asTok(t, "GET", srv.URL+"/api/state", noi, ""); code != 403 {
		t.Fatalf("state is admin only: %d", code)
	}
	if code, _ := asTok(t, "GET", srv.URL+"/api/jobs/"+j3.ID, noi, ""); code != 404 {
		t.Fatalf("a job out of scope: %d", code)
	}
	_, b = asTok(t, "GET", srv.URL+"/api/me", noi, "")
	if !strings.Contains(b, `"actor":"noi"`) || !strings.Contains(b, `"break_glass":false`) {
		t.Fatalf("me: %s", b)
	}

	// Use: only within the scope.
	if code, b := asTok(t, "POST", srv.URL+"/api/jobs", noi, `{"source_node":"n4","destination":"hci-b"}`); code != 403 || !strings.Contains(b, "may not migrate to destination hci-b") {
		t.Fatalf("out of scope: %d %s", code, b)
	}
	if code, b := asTok(t, "POST", srv.URL+"/api/jobs", noi, `{"source_node":"n5","destination":"hci-a"}`); code != 403 || !strings.Contains(b, "may not add machines of vc-b") {
		t.Fatalf("source out of scope: %d %s", code, b)
	}
	code, b := asTok(t, "POST", srv.URL+"/api/jobs", noi, `{"source_node":"n4","destination":"hci-a"}`)
	if code != 200 {
		t.Fatalf("in scope: %d %s", code, b)
	}
	// The answer carries what was said at creation (ctl create prints it).
	if !strings.Contains(b, `"id":"`) || !strings.Contains(b, `"log":[`) || !strings.Contains(b, "job created for source") {
		t.Fatalf("the answer of a creation lacks its id or what was said: %s", b)
	}
	if code, b := asTok(t, "POST", srv.URL+"/api/jobs", lek, `{"source_node":"n4","destination":"hci-b"}`); code != 403 {
		t.Fatalf("read-only: %d %s", code, b)
	}
	_, b = asTok(t, "POST", srv.URL+"/api/machines/act", noi, `{"action":"pause","ids":["`+j3.ID+`","`+j1.ID+`"]}`)
	if !strings.Contains(b, "no such machine") || !strings.Contains(b, `"id":"`+j1.ID+`"`) {
		t.Fatalf("act: %s", b)
	}
	if code, b := asTok(t, "POST", srv.URL+"/api/jobs/batch", noi, `{"connection":"vc-b","refs":["ref-n2"],"destination":"hci-a"}`); code != 403 || !strings.Contains(b, "may not add machines of vc-b") {
		t.Fatalf("batch out of scope: %d %s", code, b)
	}
	_, b = asTok(t, "GET", srv.URL+"/api/jobs/batch", lek, "")
	if !strings.Contains(b, `"batches":[]`) {
		t.Fatalf("lek's batches: %s", b)
	}
	if code, _ := asTok(t, "POST", srv.URL+"/api/accounts", noi, `{}`); code != 403 {
		t.Fatal("accounts are admin only")
	}
	if code, b := asTok(t, "POST", srv.URL+"/api/connections", noi, `{"name":"scp-x","kind":"scp","url":"https://192.0.2.9"}`); code != 403 {
		t.Fatalf("a destination by an account: %d %s", code, b)
	}

	// The audit names the account.
	_, b2 := apiDo(t, m, "GET", srv.URL+"/api/audit?action=job.create", "")
	if !strings.Contains(string(b2), `"actor":"noi"`) {
		t.Fatalf("audit: %s", b2)
	}
	// Disabled: its session ends.
	apiDo(t, m, "PUT", srv.URL+"/api/accounts/noi", `{"disabled":true}`)
	if code, _ := asTok(t, "GET", srv.URL+"/api/machines", noi, ""); code != 401 {
		t.Fatalf("disabled: %d", code)
	}
}

// The list of accounts says how many sign-ins of each are open, and an
// admin ends another account's sessions: its token stops working, the
// account and its password stay.
func TestAnotherAccountsSessionsCanBeEnded(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	m, srv := testManager(t)
	const pw = "a long enough password"
	if code, b := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"noi","role":"operator","password":"`+pw+`","scope":{"destinations":["*"],"connections":["*"]}}`); code != 200 {
		t.Fatalf("create: %d %s", code, b)
	}
	tok1 := login(t, srv.URL, "noi", pw)
	login(t, srv.URL, "noi", pw)
	code, b := apiDo(t, m, "GET", srv.URL+"/api/accounts", "")
	if code != 200 || !strings.Contains(string(b), `"sessions":2`) {
		t.Fatalf("the list says two sessions: %d %s", code, b)
	}
	if code, _ := asTok(t, "GET", srv.URL+"/api/me", tok1, ""); code != 200 {
		t.Fatalf("the session works before: %d", code)
	}
	code, b = apiPost(t, m, srv.URL+"/api/accounts/noi/signout", ``)
	if code != 200 || !strings.Contains(string(b), `"signed_out":2`) {
		t.Fatalf("signout: %d %s", code, b)
	}
	if code, _ := asTok(t, "GET", srv.URL+"/api/me", tok1, ""); code != 401 {
		t.Fatalf("an ended session still works: %d", code)
	}
	code, b = apiDo(t, m, "GET", srv.URL+"/api/accounts", "")
	if strings.Contains(string(b), `"sessions"`) {
		t.Fatalf("no session is left: %s", b)
	}
	// The account is as it was: it signs in again.
	login(t, srv.URL, "noi", pw)
}

// Five wrong passwords for one name within a minute lock the name for a
// minute, from whatever addresses they come. Found when the documents were
// checked against the code, 2026-12-11: the count started over at every
// wrong password, so no name was ever locked.
func TestWrongPasswordsLockTheName(t *testing.T) {
	m := &Manager{}
	t0 := time.Now()
	locked := func(now time.Time) bool {
		f := m.acctFails["noi"]
		return f != nil && now.Before(f.until)
	}
	for i := 0; i < 4; i++ {
		m.noteAcctFail("noi", t0.Add(time.Duration(i)*time.Second))
	}
	if locked(t0.Add(4 * time.Second)) {
		t.Fatal("locked after 4 wrong passwords")
	}
	m.noteAcctFail("noi", t0.Add(4*time.Second))
	if !locked(t0.Add(5 * time.Second)) {
		t.Fatal("5 wrong passwords within a minute did not lock the name")
	}
	if !locked(t0.Add(63*time.Second)) || locked(t0.Add(65*time.Second)) {
		t.Fatalf("the lock does not last a minute: until %v, last wrong password %v", m.acctFails["noi"].until, t0.Add(4*time.Second))
	}
	// Wrong passwords spread over more than a minute do not add up.
	m = &Manager{}
	for i := 0; i < 8; i++ {
		m.noteAcctFail("noi", t0.Add(time.Duration(i)*20*time.Second))
	}
	if f := m.acctFails["noi"]; f == nil || !f.until.IsZero() {
		t.Fatalf("one wrong password every 20 s locked the name: %+v", f)
	}
	// Another name is not touched.
	if m.acctFails["som"] != nil {
		t.Fatal("another name has a count")
	}
}
