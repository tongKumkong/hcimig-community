package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Round 5, the console's gaps: the account cookie, /api/me abilities,
// /api/auth accounts, audit filters and pages, set-target arg as an
// object, an operator's own connection's inventory.
func TestConsoleGaps(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	m, srv := testManager(t)
	if _, b := get(t, srv.URL+"/api/auth", nil); !strings.Contains(b, `"accounts":false`) {
		t.Fatalf("auth before accounts: %s", b)
	}
	var calls int32
	rows := []vmRow{{Ref: "vm-1", Name: "web01", Power: "poweredOn", Origin: &Origin{Cluster: "A"}}}
	connKinds["gaps-test"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "gaps-test") })
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Conns["vc-own"] = &Connection{Name: "vc-own", Kind: "gaps-test", URL: "https://vc-own.example", password: "x"}
	m.Conns["vc-other"] = &Connection{Name: "vc-other", Kind: "gaps-test", URL: "https://vc-other.example", password: "x"}
	mapNode(m, "n1", "app-1", &Origin{Site: "local", Connection: "vc-own"})
	m.mu.Unlock()
	j, _ := m.CreateJob(&Job{SourceNode: "n1", Destination: "hci-a"})
	pw := "a long enough secret"
	if code, b := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"noi","role":"operator","password":"`+pw+`","scope":{"add_sources":true}}`); code != 200 {
		t.Fatalf("create: %d %s", code, b)
	}
	// The account added vc-own (after it was created: a record that names
	// an account before it exists was left by a removed one).
	m.mu.Lock()
	m.Conns["vc-own"].Account = "noi"
	m.mu.Unlock()
	if _, b := get(t, srv.URL+"/api/auth", nil); !strings.Contains(b, `"accounts":true`) {
		t.Fatalf("auth: %s", b)
	}
	// The sign-in sets a cookie that works like the token.
	resp, err := http.Post(srv.URL+"/api/login", "application/json", strings.NewReader(`{"name":"noi","password":"`+pw+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var ck *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == acctCookie {
			ck = c
		}
	}
	if ck == nil || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie: %+v", ck)
	}
	req, _ := http.NewRequest("GET", srv.URL+"/api/me", nil)
	req.AddCookie(&http.Cookie{Name: acctCookie, Value: ck.Value})
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		Actor     string   `json:"actor"`
		Accounts  bool     `json:"accounts"`
		Abilities []string `json:"abilities"`
	}
	json.NewDecoder(r2.Body).Decode(&me)
	r2.Body.Close()
	abil := strings.Join(me.Abilities, ",")
	if r2.StatusCode != 200 || me.Actor != "noi" || !me.Accounts || !strings.Contains(abil, "sources.add") || strings.Contains(abil, "backup") {
		t.Fatalf("me by cookie: %d %+v", r2.StatusCode, me)
	}
	tok := ck.Value
	// Its own connection's inventory; not another's.
	if code, b := asTok(t, "GET", srv.URL+"/api/connections/vc-own/vms", tok, ""); code != 200 || !strings.Contains(b, "web01") {
		t.Fatalf("own vms: %d %s", code, b)
	}
	if code, _ := asTok(t, "GET", srv.URL+"/api/connections/vc-own/tree", tok, ""); code != 200 {
		t.Fatalf("own tree: %d", code)
	}
	if code, _ := asTok(t, "GET", srv.URL+"/api/connections/vc-other/vms", tok, ""); code != 404 {
		t.Fatalf("other vms: %d", code)
	}
	// set-target: arg as an object, or as a JSON string.
	for _, arg := range []string{`{"destination":"hci-a","datastore":"DS2"}`, `"{\"destination\":\"hci-a\",\"datastore\":\"DS3\"}"`} {
		body := fmt.Sprintf(`{"action":"set-target","ids":["%s"],"arg":%s}`, j.ID, arg)
		code, b := apiPost(t, m, srv.URL+"/api/machines/act", body)
		if code != 200 || !strings.Contains(string(b), `"done":[{`) {
			t.Fatalf("set-target %s: %d %s", arg, code, b)
		}
	}
	m.mu.Lock()
	ds := j.Target.Datastore
	m.mu.Unlock()
	if ds != "DS3" {
		t.Fatalf("datastore %q", ds)
	}
	// Audit: by actor, by action prefix, paged.
	for i := 0; i < 5; i++ {
		apiPost(t, m, srv.URL+"/api/machines/act", `{"action":"pause","ids":["`+j.ID+`"]}`)
		time.Sleep(2 * time.Millisecond)
	}
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	_, s := get(t, srv.URL+"/api/audit?action_prefix=machines.&limit=3", hdr)
	var page struct {
		Entries []AuditEntry `json:"entries"`
		Next    string       `json:"next_before"`
	}
	json.Unmarshal([]byte(s), &page)
	if len(page.Entries) != 3 || page.Next == "" || !strings.HasPrefix(page.Entries[0].Action, "machines.") {
		t.Fatalf("page 1: %s", s)
	}
	_, s = get(t, srv.URL+"/api/audit?action_prefix=machines.&limit=3&before="+page.Next, hdr)
	var p2 struct {
		Entries []AuditEntry `json:"entries"`
	}
	json.Unmarshal([]byte(s), &p2)
	if len(p2.Entries) == 0 || !p2.Entries[0].At.Before(page.Entries[2].At) {
		t.Fatalf("page 2: %s", s)
	}
	_, s = get(t, srv.URL+"/api/audit?actor=noi", hdr)
	if !strings.Contains(s, "account.login") || strings.Contains(s, "machines.pause") {
		t.Fatalf("by actor: %s", s)
	}
	if r, _ := get(t, srv.URL+"/api/audit?since=yesterday", hdr); r.StatusCode != 400 {
		t.Fatalf("bad since: %d", r.StatusCode)
	}
	// Sign-out clears the cookie and ends the session.
	lo, _ := http.NewRequest("POST", srv.URL+"/api/logout", bytes.NewBufferString(""))
	lo.Header.Set("X-Hcimig", "1")
	lo.AddCookie(&http.Cookie{Name: acctCookie, Value: tok})
	r3, _ := http.DefaultClient.Do(lo)
	r3.Body.Close()
	if code, _ := asTok(t, "GET", srv.URL+"/api/me", tok, ""); code != 401 {
		t.Fatalf("after sign-out: %d", code)
	}
}

// Light reads for list pages: /api/state?jobs=0 and ?ids=, the whole job
// with the fields the state adds, capabilities with version.
func TestStateLean(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	mapNode(m, "n1", "app-1", &Origin{Site: "local"})
	mapNode(m, "n2", "app-2", &Origin{Site: "local"})
	m.mu.Unlock()
	a, _ := m.CreateJob(&Job{SourceNode: "n1", Destination: "hci-a"})
	b, _ := m.CreateJob(&Job{SourceNode: "n2", Destination: "hci-a"})
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	var st struct {
		Jobs    []map[string]interface{} `json:"jobs"`
		Nodes   []map[string]interface{} `json:"nodes"`
		Options json.RawMessage          `json:"options"`
	}
	_, s := get(t, srv.URL+"/api/state?jobs=0", hdr)
	json.Unmarshal([]byte(s), &st)
	if len(st.Jobs) != 0 || st.Options == nil {
		t.Fatalf("jobs=0: %s", s)
	}
	for _, n := range st.Nodes {
		if id, _ := n["job_id"].(string); id != "" {
			t.Fatalf("jobs=0 kept a job's node: %v", n)
		}
	}
	_, s = get(t, srv.URL+"/api/state?slim=1&ids="+b.ID, hdr)
	st.Jobs = nil
	json.Unmarshal([]byte(s), &st)
	if len(st.Jobs) != 1 || st.Jobs[0]["id"] != b.ID || st.Jobs[0]["log"] != nil {
		t.Fatalf("ids: %s", s)
	}
	// What the console needs from passes and log without them.
	m.mu.Lock()
	t0 := time.Now()
	b.Passes = []Pass{{Start: t0, OK: false}, {Start: t0.Add(time.Minute), OK: true}, {Start: t0.Add(2 * time.Minute), OK: true, Finalize: "long text"}, {Start: t0.Add(3 * time.Minute), OK: false, Paused: true}}
	b.addLog("one line")
	b.NoStart, b.NoStartKey = &NoStart{State: nsOver, Log: "the last lines"}, &ToolsKey{Hash: "h"}
	m.mu.Unlock()
	for _, u := range []string{"/api/state?slim=1&ids=" + b.ID, "/api/jobs/" + b.ID} {
		_, s = get(t, srv.URL+u, hdr)
		var one struct {
			Jobs []struct {
				OKCopies   int   `json:"ok_copies"`
				LastOKPass *Pass `json:"last_ok_pass"`
				LogLines   int   `json:"log_lines"`
				LastPass   *Pass `json:"last_pass"`
			} `json:"jobs"`
		}
		if strings.HasPrefix(u, "/api/jobs/") {
			s = `{"jobs":[` + s + `]}`
		}
		json.Unmarshal([]byte(s), &one)
		if len(one.Jobs) != 1 || one.Jobs[0].OKCopies != 2 || one.Jobs[0].LastOKPass == nil || !one.Jobs[0].LastOKPass.Start.Equal(t0.Add(2*time.Minute)) ||
			one.Jobs[0].LastOKPass.Finalize != "" || one.Jobs[0].LogLines < 1 {
			t.Fatalf("%s: %.600s", u, s)
		}
		if u[5] == 's' && (one.Jobs[0].LastPass == nil || !one.Jobs[0].LastPass.Paused) {
			t.Fatalf("slim last_pass: %.600s", s)
		}
		if strings.Contains(s, "the last lines") != (u[5] == 'j') || strings.Contains(s, "no_start_key") {
			t.Fatalf("%s: what hcimig found on a new VM's disks is on the machine's own answer, its code nowhere: %.900s", u, s)
		}
	}
	m.mu.Lock()
	a.State, a.FailedStep = "failed", "provision"
	m.mu.Unlock()
	if _, s = get(t, srv.URL+"/api/jobs/"+a.ID, hdr); !strings.Contains(s, `"failed_step":"provision"`) {
		t.Fatalf("job: %s", s)
	}
	if _, s = get(t, srv.URL+"/api/capabilities", hdr); !strings.Contains(s, `"version":`) || !strings.Contains(s, `"audit.filters"`) {
		t.Fatalf("caps: %s", s)
	}
}
