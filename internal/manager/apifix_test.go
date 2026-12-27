package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// callAs: one API call with a session token (or the admin token).
func callAs(t *testing.T, url, method, tok, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewBufferString(body))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Content-Type", "application/json")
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

// loginAs: a named account's session token.
func loginAs(t *testing.T, url, name, pw string) string {
	t.Helper()
	code, b := callAs(t, url+"/api/login", "POST", "", `{"name":"`+name+`","password":"`+pw+`"}`)
	var lg struct{ Token string }
	json.Unmarshal([]byte(b), &lg)
	if code != 200 || lg.Token == "" {
		t.Fatalf("login %s: %d %s", name, code, b)
	}
	return lg.Token
}

// An operator limited to one wave and one connection: a wave action does
// not reach, nor pull in, machines outside its scope; renaming the wave is
// an admin's.
func TestWaveActionsKeepToTheScope(t *testing.T) {
	m, srv := testManager(t)
	ph, _ := hashPassword("wave-scope-pw-1")
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m, "n-in", "in-vm", &Origin{Connection: "vc"})
	mapNode(m, "n-out", "out-vm", &Origin{Connection: "other"})
	mapNode(m, "n-out2", "out-vm2", &Origin{Connection: "other"})
	m.Accounts = map[string]*Account{"op": {Name: "op", Role: RoleOperator, Hash: ph, Created: time.Now(),
		Scope: Scope{Connections: []string{"vc"}, Destinations: []string{"d"}, Waves: []string{"w"}}}}
	m.mu.Unlock()
	if code, b := apiPost(t, m, srv.URL+"/api/waves", `{"name":"w"}`); code != 200 {
		t.Fatalf("wave: %d %s", code, b)
	}
	in, err := m.CreateJob(&Job{SourceNode: "n-in", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := m.CreateJob(&Job{SourceNode: "n-out", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	// One outside the scope that an admin put into the wave.
	out2, err := m.CreateJob(&Job{SourceNode: "n-out2", Destination: "d", Wave: "w"})
	if err != nil {
		t.Fatal(err)
	}
	op := loginAs(t, srv.URL, "op", "wave-scope-pw-1")
	code, b := callAs(t, srv.URL+"/api/waves/w/add", "POST", op, `{"ids":["`+in.ID+`","`+out.ID+`"]}`)
	if code != 200 || !strings.Contains(b, `"done":["`+in.ID+`"]`) || !strings.Contains(b, "no such job") {
		t.Fatalf("add: %d %s", code, b)
	}
	m.mu.Lock()
	pulled := m.Jobs[out.ID].Wave
	m.mu.Unlock()
	if pulled != "" {
		t.Fatalf("an operator pulled a machine outside its scope into its wave: %q", pulled)
	}
	code, b = callAs(t, srv.URL+"/api/waves/w/pause", "POST", op, `{}`)
	m.mu.Lock()
	paused := m.Jobs[out2.ID].Paused
	m.mu.Unlock()
	if code != 200 || paused || strings.Contains(b, out2.ID) {
		t.Fatalf("pause reached a machine outside the scope: %d %s", code, b)
	}
	if code, b := callAs(t, srv.URL+"/api/waves/w/remove", "POST", op, `{"ids":["`+out2.ID+`"]}`); code != 200 || !strings.Contains(b, "no such job") {
		t.Fatalf("remove: %d %s", code, b)
	}
	if code, b := callAs(t, srv.URL+"/api/waves/w/rename", "POST", op, `{"to":"w2"}`); code != 403 {
		t.Fatalf("an operator renamed a wave: %d %s", code, b)
	}
	// The admin still reaches every machine of the wave.
	if code, b := apiPost(t, m, srv.URL+"/api/waves/w/pause", `{}`); code != 200 || !strings.Contains(string(b), out2.ID) {
		t.Fatalf("admin pause: %d %s", code, b)
	}
}

// apiJob: a test manager with one job of a VM read through connection vc.
func apiJob(t *testing.T) (*Manager, string, *Job) {
	t.Helper()
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m, "n1", "vm1", &Origin{Connection: "vc"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "n1", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	return m, srv.URL, j
}

// One job's answer hides what /api/state hides: its token and the hashed
// code its new VM's tools report with.
func TestJobAnswerHidesTheToolsCode(t *testing.T) {
	m, url, j := apiJob(t)
	m.mu.Lock()
	j.ToolsKey = &ToolsKey{Hash: "hash-that-must-not-show", Issued: time.Now(), Expires: time.Now().Add(time.Hour)}
	tok := j.Token
	m.mu.Unlock()
	code, b := apiDo(t, m, "GET", url+"/api/jobs/"+j.ID, "")
	if code != 200 || strings.Contains(string(b), "tools_key") || strings.Contains(string(b), "hash-that-must-not-show") {
		t.Fatalf("the job's answer shows its tools code: %d %s", code, b)
	}
	if tok != "" && strings.Contains(string(b), tok) {
		t.Fatal("the job's answer shows its token")
	}
}

// A failed sign-in by name names the account tried as the target, and
// nobody as the actor: not the admin, and not that account acting.
func TestFailedSignInIsNotTheAdmin(t *testing.T) {
	m, srv := testManager(t)
	ph, _ := hashPassword("signin-pw-123")
	m.mu.Lock()
	m.Accounts = map[string]*Account{"op": {Name: "op", Role: RoleOperator, Hash: ph, Created: time.Now()}}
	m.mu.Unlock()
	if code, b := callAs(t, srv.URL+"/api/login", "POST", "", `{"name":"op","password":"not-the-password"}`); code != 401 {
		t.Fatalf("wrong password: %d %s", code, b)
	}
	_, b := apiDo(t, m, "GET", srv.URL+"/api/audit?action=account.login", "")
	if !strings.Contains(string(b), `"actor":"anonymous","action":"account.login","target":"op"`) {
		t.Fatalf("the failed sign-in: %s", b)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"anonymous","role":"operator","password":"a-long-password-1"}`); code != 400 {
		t.Fatalf("an account named anonymous: %d %s", code, b)
	}
}

// A boot image download that cannot be prepared says what failed, without
// a path on the manager's disk.
func TestSiteImageFailureHidesThePath(t *testing.T) {
	m, srv := testManager(t)
	code, b := apiDo(t, m, "GET", srv.URL+"/dl/site.iso", "")
	if code != 500 || !strings.Contains(string(b), "no base boot image") || strings.Contains(string(b), m.cfg.DistDir) {
		t.Fatalf("site.iso without a base image: %d %s", code, b)
	}
}

// The first set-up of a manager is in the audit record, and a wrong setup
// code too; neither carries the password or the code.
func TestSetupIsAudited(t *testing.T) {
	m, srv := testManager(t)
	code := readCode(t, m)
	wrong := "0000 0000"
	if code == "00000000" {
		wrong = "1111 1111"
	}
	if rec := direct(m.hSetup, "/api/setup", "10.9.2.1", map[string]string{"code": wrong, "password": "setup-password-one"}); rec.Code != 401 {
		t.Fatalf("wrong code: %d", rec.Code)
	}
	if rec := direct(m.hSetup, "/api/setup", "10.9.2.2", map[string]string{"code": code, "password": "setup-password-one"}); rec.Code != 200 {
		t.Fatalf("set-up: %d %s", rec.Code, rec.Body.String())
	}
	_, b := apiDo(t, m, "GET", srv.URL+"/api/audit?action=console.setup", "")
	s := string(b)
	if !strings.Contains(s, `"actor":"anonymous","action":"console.setup","target":"admin","remote":"10.9.2.1:40000","result":"wrong setup code"`) ||
		!strings.Contains(s, `"actor":"admin","action":"console.setup","target":"admin","remote":"10.9.2.2:40000"`) {
		t.Fatalf("the set-up in the audit record: %s", s)
	}
	if strings.Contains(s, "setup-password-one") || strings.Contains(s, code) {
		t.Fatal("the audit record carries the password or the code")
	}
}

// A settings change with one field refused changes nothing, also the
// fields before it.
func TestOptionsRefusedChangeNothing(t *testing.T) {
	m, srv := testManager(t)
	for _, body := range []string{`{"agent_auto_update":false,"copies_per_host":99}`, `{"guest_tools":false,"time_zone":"Nowhere/Nothing"}`,
		`{"skip_unused":true,"copies_total_max":-1}`, `{"restore_ip":false,"source_free_pct":1000}`} {
		code, b := apiPost(t, m, srv.URL+"/api/options", body)
		if code != 400 {
			t.Fatalf("%s: %d %s", body, code, b)
		}
	}
	m.mu.Lock()
	o := m.Options
	m.mu.Unlock()
	if o.NoAgentAutoUpdate || o.NoGuestTools || o.SkipUnused || o.NoRestoreIP {
		t.Fatalf("a refused settings change applied its other fields: %+v", o)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/options", `{"agent_auto_update":false,"copies_per_host":3}`); code != 200 {
		t.Fatalf("accepted: %d %s", code, b)
	}
	m.mu.Lock()
	ok := m.Options.NoAgentAutoUpdate && m.Options.CopiesPerHost == 3
	m.mu.Unlock()
	if !ok {
		t.Fatal("an accepted settings change was not applied")
	}
}

// A notification request whose destination is refused does not apply its
// settings either.
func TestNotifyRefusedChangesNothing(t *testing.T) {
	m, srv := testManager(t)
	code, b := apiPost(t, m, srv.URL+"/api/notifications", `{"settings":{"per_hour":7},"destination":{"kind":"pigeon","name":"x"}}`)
	if code != 400 {
		t.Fatalf("refused destination: %d %s", code, b)
	}
	m.mu.Lock()
	ph := 0
	if m.Notify != nil {
		ph = m.Notify.PerHour
	}
	m.mu.Unlock()
	if ph == 7 {
		t.Fatal("a refused notification request applied its settings")
	}
	if code, b := apiPost(t, m, srv.URL+"/api/notifications", `{"settings":{"per_hour":7}}`); code != 200 {
		t.Fatalf("settings alone: %d %s", code, b)
	}
	m.mu.Lock()
	ph = m.Notify.PerHour
	m.mu.Unlock()
	if ph != 7 {
		t.Fatalf("settings alone were not applied: %d", ph)
	}
}

// A verify that is refused does not make the next copy one that compares
// everything, and leaves no line in the job's record.
func TestRefusedVerifyChangesNothing(t *testing.T) {
	m, _, j := apiJob(t)
	m.mu.Lock()
	j.State = "ready"
	j.Receiver = "" // no new VM yet: the copy cannot start
	logs := len(j.Log)
	m.mu.Unlock()
	if err := m.Action(j.ID, "verify", ""); err == nil {
		t.Fatal("a verify without a new VM was accepted")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.RehashNext || j.RehashAsked || len(j.Log) != logs {
		t.Fatalf("a refused verify changed the job: next %v asked %v, log %d -> %d", j.RehashNext, j.RehashAsked, logs, len(j.Log))
	}
}

// An order on a machine that is refused stands in its record with the reason; a page that
// asks for something that is not there does not.
func TestARefusedOrderSaysWhy(t *testing.T) {
	m, base, j := apiJob(t)
	m.mu.Lock()
	j.State, j.Receiver = "ready", ""
	m.mu.Unlock()
	code, b := apiPost(t, m, base+"/api/jobs/"+j.ID+"/verify", "")
	if code < 400 {
		t.Fatalf("a verify without a new VM was accepted: %d %s", code, b)
	}
	var said struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(b, &said); err != nil || said.Error == "" {
		t.Fatalf("the refusal has no reason: %s", b)
	}
	log := func() string {
		_, b := apiGet(t, m, base+"/api/jobs/"+j.ID+"/trail")
		return string(b)
	}
	if l := log(); !strings.Contains(l, "was refused (verify): "+said.Error) || strings.Contains(l, `"msg":"admin POST`) {
		t.Fatalf("the record does not say why: %s", l)
	}
	apiGet(t, m, base+"/api/jobs/"+j.ID+"/nothing-of-the-kind")
	if l := log(); strings.Contains(l, "nothing-of-the-kind") {
		t.Fatalf("a page's question is in the record: %s", l)
	}
}

// A network change that does not send "dns" keeps the DNS servers; one
// that sends it empty removes them.
func TestNetworkChangeKeepsTheDNSNotSent(t *testing.T) {
	defer func(d time.Duration) { netAnswer = d }(netAnswer)
	netAnswer = time.Millisecond
	m, srv := testManager(t)
	dir := t.TempDir()
	env := &netEnv{modeFile: filepath.Join(dir, "mode.manager"), static: filepath.Join(dir, "net", "10-hcimig-static.network"),
		resolv: filepath.Join(dir, "resolv.conf"), route: filepath.Join(dir, "route"), wait: time.Hour,
		apply: func(string) error { return nil }}
	m.netst.env = env
	os.WriteFile(env.modeFile, nil, 0o644)
	os.MkdirAll(filepath.Dir(env.static), 0o755)
	os.WriteFile(env.static, []byte("[Match]\nName=eth0\n[Network]\nAddress=192.0.2.50/24\nGateway=192.0.2.1\nDNS=192.0.2.53\n"), 0o644)
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", `{"net":"static","gw":"192.0.2.2"}`); code != 200 {
		t.Fatalf("gateway: %d %s", code, b)
	}
	if got, _ := os.ReadFile(env.static); !strings.Contains(string(got), "DNS=192.0.2.53") || !strings.Contains(string(got), "Gateway=192.0.2.2") {
		t.Fatalf("a gateway change dropped the DNS servers: %s", got)
	}
	time.Sleep(50 * time.Millisecond)
	if code, b := apiPost(t, m, srv.URL+"/api/manager/network/confirm", `{}`); code != 200 {
		t.Fatalf("confirm: %d %s", code, b)
	}
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", `{"dns":""}`); code != 200 {
		t.Fatalf("no DNS: %d %s", code, b)
	}
	if got, _ := os.ReadFile(env.static); strings.Contains(string(got), "DNS=") {
		t.Fatalf("dns sent empty kept the DNS servers: %s", got)
	}
}

// One job's answer carries pause_hold as /api/state does: hcimig ctl
// cutover reads it from there for its note before a cutover.
func TestJobAnswerCarriesPauseHold(t *testing.T) {
	m, url, j := apiJob(t)
	code, b := apiDo(t, m, "GET", url+"/api/jobs/"+j.ID, "")
	var out map[string]interface{}
	json.Unmarshal(b, &out)
	if ph, _ := out["pause_hold"].(map[string]interface{}); code != 200 || ph == nil || ph["fits"] == nil {
		t.Fatalf("the job's answer has no pause_hold: %d %s", code, b)
	}
}

// A job with no copy planned has no next_sync, not the zero time; one
// with a copy planned has it.
func TestNoNextSyncIsLeftOut(t *testing.T) {
	m, url, j := apiJob(t)
	for _, p := range []string{"/api/jobs/" + j.ID, "/api/state"} {
		if _, b := apiDo(t, m, "GET", url+p, ""); strings.Contains(string(b), "next_sync") {
			t.Fatalf("%s: %s", p, b)
		}
	}
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	m.mu.Lock()
	j.NextSync = at
	m.mu.Unlock()
	for _, p := range []string{"/api/jobs/" + j.ID, "/api/state"} {
		if _, b := apiDo(t, m, "GET", url+p, ""); !strings.Contains(string(b), `"next_sync":"`+at.Format(time.RFC3339)+`"`) {
			t.Fatalf("%s: %s", p, b)
		}
	}
}

// The page of a machine and "hcimig ctl job" ask for that one machine only, so what the state says
// of a job its own answer says too. How long the running copy still takes was missing there.
func TestTheAnswerForOneJobSaysWhatTheStateSays(t *testing.T) {
	m, url, j := apiJob(t)
	m.mu.Lock()
	now := m.now()
	j.State, j.PassNo = "syncing", 1
	for s := int64(60); s >= 0; s -= 10 {
		j.Progress = &transfer.Progress{Phase: "syncing", TotalSize: 100 << 30, TotalDone: (60 - s) << 24}
		j.leftSeen(j.Progress, 1, now.Add(-time.Duration(s)*time.Second))
	}
	m.mu.Unlock()
	var all struct {
		Jobs []struct {
			ID   string `json:"id"`
			Left int64  `json:"left_s"`
		}
	}
	var one struct {
		Left int64 `json:"left_s"`
	}
	_, b := apiDo(t, m, "GET", url+"/api/state", "")
	json.Unmarshal(b, &all)
	_, b = apiDo(t, m, "GET", url+"/api/jobs/"+j.ID, "")
	json.Unmarshal(b, &one)
	if len(all.Jobs) != 1 || all.Jobs[0].Left == 0 || one.Left != all.Jobs[0].Left {
		t.Errorf("the state says %+v, the job's own answer %+v", all.Jobs, one)
	}

	// And every field that is added to the one is added to the other.
	fields := func(file, from, to string) map[string]bool {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		_, s, _ := strings.Cut(string(b), from)
		s, _, ok := strings.Cut(s, to)
		if !ok {
			t.Fatalf("%s: no %q before a %q", file, from, to)
		}
		out := map[string]bool{}
		for _, f := range regexp.MustCompile(`json:"([a-z_0-9]+)`).FindAllStringSubmatch(s, -1) {
			out[f[1]] = true
		}
		return out
	}
	has := fields("server.go", "b = lockedJSON(struct {", "}{aheadView:")
	for f := range fields("manager.go", "type jobView struct {", "\n\t}\n") {
		if !has[f] && f != "pass_count" && f != "last_pass" { // these two stand for passes, which it has whole
			t.Errorf("%s is in the state and not in the job's own answer", f)
		}
	}
}

// Empty lists answer [] rather than null.
func TestEmptyListsAreNotNull(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Conns["vc"] = &Connection{Name: "vc", Kind: "vmware", URL: "https://vc.example"}
	m.mu.Unlock()
	if _, b := apiDo(t, m, "GET", srv.URL+"/api/connections", ""); !strings.Contains(string(b), `"sources":[]`) {
		t.Fatalf("a connection with no VMs read: %s", b)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/app-groups", `{"name":"g"}`); code != 200 {
		t.Fatalf("group: %d %s", code, b)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/app-groups/g/cutover", `{}`); code < 400 || !strings.Contains(string(b), `"refused":[]`) {
		t.Fatalf("the cutover of an empty group: %d %s", code, b)
	}
}

// A new job, and the interval action, refuse a data path, speed limit or
// copy interval that cannot work.
func TestJobCopyLimitsAreChecked(t *testing.T) {
	m, url, j := apiJob(t)
	m.mu.Lock()
	mapNode(m, "n2", "vm2", &Origin{Connection: "vc"})
	m.mu.Unlock()
	for body, want := range map[string]string{
		`{"source_node":"n2","destination":"d","path":"carrier-pigeon"}`:  "path: auto, direct or relay",
		`{"source_node":"n2","destination":"d","limit_mbps":-5}`:          "limit_mbps:",
		`{"source_node":"n2","destination":"d","interval_min":-1}`:        "interval_min:",
		`{"source_node":"n2","destination":"d","interval_min":999999999}`: "interval_min:",
	} {
		if code, b := apiPost(t, m, url+"/api/jobs", body); code != 400 || !strings.Contains(string(b), want) {
			t.Fatalf("%s: %d %s", body, code, b)
		}
	}
	for _, arg := range []string{"-5", "999999999", "soon"} {
		if err := m.Action(j.ID, "interval", arg); err == nil || !strings.Contains(err.Error(), "interval_min:") {
			t.Fatalf("interval %s: %v", arg, err)
		}
	}
	if err := m.Action(j.ID, "interval", "60"); err != nil {
		t.Fatal(err)
	}
}

// An unknown action is refused on a wave with no machines too.
func TestUnknownWaveActionOnAnEmptyWave(t *testing.T) {
	m, srv := testManager(t)
	if code, b := apiPost(t, m, srv.URL+"/api/waves", `{"name":"empty"}`); code != 200 {
		t.Fatalf("wave: %d %s", code, b)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/waves/empty/dance", `{}`); code != 404 || !strings.Contains(string(b), "actions are rename, add") {
		t.Fatalf("unknown action: %d %s", code, b)
	}
}

// Taking a machine over is refused where it would have no effect: a VM
// that is not read through vSphere or Nutanix.
func TestTakeoverOnlyWhereItWorks(t *testing.T) {
	m, _, j := apiJob(t)
	for _, kind := range []string{"hci", "scp", "hyperv"} {
		m.mu.Lock()
		m.Conns["vc"] = &Connection{Name: "vc", Kind: kind}
		m.mu.Unlock()
		if err := m.Action(j.ID, "takeover", "aaaa1111"); err == nil || !strings.Contains(err.Error(), "VMware vSphere or Nutanix AHV") {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	m.mu.Lock()
	m.Conns["vc"] = &Connection{Name: "vc", Kind: "nutanix"}
	m.mu.Unlock()
	if err := m.Action(j.ID, "takeover", "aaaa1111"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(j.Adopt) != 1 {
		t.Fatalf("adopt: %v", j.Adopt)
	}
}

// Paging the audit record with before loses no entry that shares its time
// with the last one of a page.
func TestAuditPagingKeepsEntriesOfTheSameTime(t *testing.T) {
	m, srv := testManager(t)
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	var lines []byte
	for i, at := range []time.Time{t0, t0.Add(time.Second), t0.Add(time.Second), t0.Add(time.Second), t0.Add(2 * time.Second)} {
		b, _ := json.Marshal(AuditEntry{At: at, Actor: "admin", Action: "test.page", Target: string(rune('a' + i))})
		lines = append(append(lines, b...), '\n')
	}
	os.MkdirAll(filepath.Join(m.cfg.DataDir, "logs"), 0o700)
	if err := os.WriteFile(filepath.Join(m.cfg.DataDir, "logs", "audit.jsonl"), lines, 0o600); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	before := ""
	for page := 0; page < 10; page++ {
		_, b := apiDo(t, m, "GET", srv.URL+"/api/audit?action=test.page&limit=2&before="+before, "")
		var out struct {
			Entries []AuditEntry `json:"entries"`
			Next    string       `json:"next_before"`
		}
		json.Unmarshal(b, &out)
		for _, e := range out.Entries {
			seen[e.Target] = true
		}
		if out.Next == "" {
			break
		}
		before = out.Next
	}
	if len(seen) != 5 {
		t.Fatalf("pages gave %d of 5 entries: %v", len(seen), seen)
	}
}

// Refusals are sentences: a wrong method names the methods the call takes,
// and a list of actions is not printed as a Go slice.
func TestRefusalsAreSentences(t *testing.T) {
	m, url, j := apiJob(t)
	for _, c := range []struct{ method, path, want string }{
		{"GET", "/api/jobs", "this call takes POST only"},
		{"PUT", "/api/destinations", "this call takes GET or POST only"},
		{"PUT", "/api/connections", "this call takes GET or POST only"},
		{"GET", "/api/jobs/" + j.ID + "/trail?since=yesterday", "since: an RFC 3339 time"},
		{"POST", "/api/machines/act", "action is one of: accept-clock, apply-rules, handover,"},
	} {
		body := ""
		if c.path == "/api/machines/act" {
			body = `{"action":"dance","ids":["x"]}`
		}
		code, b := apiDo(t, m, c.method, url+c.path, body)
		if !strings.Contains(string(b), c.want) || strings.Contains(string(b), "[") {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, b)
		}
	}
	m.mu.Lock()
	j.State = "synced"
	m.mu.Unlock()
	if err := m.Action(j.ID, "provision", ""); err == nil || !strings.Contains(err.Error(), "no new VM can be created now: this machine is copied and waiting for its cutover") {
		t.Errorf("provision: %v", err)
	}
}

// Calls that only read refuse another method, and nothing is changed.
func TestReadOnlyCallsRefuseOtherMethods(t *testing.T) {
	m, srv := testManager(t)
	for _, p := range []string{"/api/state", "/api/audit"} {
		code, b := apiPost(t, m, srv.URL+p, `{}`)
		if code != 405 || !strings.Contains(string(b), "this call takes GET only") {
			t.Fatalf("POST %s: %d %s", p, code, b)
		}
	}
}

// callAllow: one admin call; its status, body and Allow header.
func callAllow(t *testing.T, m *Manager, method, url, body string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hcimig", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	return resp.StatusCode, b.String(), resp.Header.Get("Allow")
}

// A wrong method is 405 with the methods the call takes, a path that
// names nothing under a known call is 404, and a name in use is 409: the
// same for every call.
func TestStatusesAreConsistent(t *testing.T) {
	m, url, j := apiJob(t)
	m.mu.Lock()
	m.Conns["vc"] = &Connection{Name: "vc", Kind: "hci"}
	m.Conns["s"] = &Connection{Name: "s", Kind: "scp"}
	m.bt.byID["b1"] = &Batch{ID: "b1", State: "done"}
	m.Notify = &NotifySettings{Destinations: []*NotifyDest{{ID: "nd1", Name: "dup", Kind: "webhook"}, {ID: "nd2", Name: "other", Kind: "webhook"}}}
	m.mu.Unlock()
	for _, body := range []string{`{"name":"g1"}`, `{"name":"g2"}`} {
		if code, b := apiPost(t, m, url+"/api/app-groups", body); code != 200 {
			t.Fatalf("group: %d %s", code, b)
		}
	}
	if code, b := apiPost(t, m, url+"/api/waves", `{"name":"w"}`); code != 200 {
		t.Fatalf("wave: %d %s", code, b)
	}
	for _, c := range []struct {
		method, path, body string
		code               int
		want               string // in the body; for 405 the Allow header
	}{
		// Jobs.
		{"GET", "/api/jobs/" + j.ID + "/sync", "", 405, "POST"},
		{"DELETE", "/api/jobs/" + j.ID, "", 405, "GET"},
		{"POST", "/api/jobs/" + j.ID + "/trail", "", 405, "GET"},
		{"POST", "/api/jobs/" + j.ID + "/dance", "", 404, "there is no call /api/jobs/" + j.ID + "/dance"},
		{"GET", "/api/jobs/" + j.ID + "/a/b", "", 404, "there is no call"},
		{"POST", "/api/jobs", `{"source_node":"n1","destination":"d"}`, 409, "already has job"},
		// Batches.
		{"PUT", "/api/jobs/batch", "", 405, "GET, POST"},
		{"GET", "/api/jobs/batch/nope", "", 404, "no such batch"},
		{"DELETE", "/api/jobs/batch/b1", "", 405, "GET"},
		{"GET", "/api/jobs/batch/b1/cancel", "", 405, "POST"},
		{"GET", "/api/jobs/batch/b1/dance", "", 404, "there is no call"},
		// Connections.
		{"PUT", "/api/connections/vc", "", 405, "GET, DELETE"},
		{"GET", "/api/connections/vc/attach", "", 405, "POST"},
		{"POST", "/api/connections/vc/vms", "", 405, "GET"},
		{"GET", "/api/connections/vc/dance", "", 404, "there is no call"},
		{"POST", "/api/connections/s/scp", "", 405, "GET"},
		{"GET", "/api/connections/s/scp/pools/az1", "", 405, "PUT"},
		{"GET", "/api/connections/s/scp/dance", "", 404, "there is no call"},
		// Destinations.
		{"GET", "/api/destinations/d", "", 405, "DELETE"},
		{"GET", "/api/destinations/d/rename", "", 405, "POST"},
		{"GET", "/api/destinations/d/dance", "", 404, "there is no call"},
		// Lists.
		{"PUT", "/api/plans", "", 405, "GET, POST"},
		{"PUT", "/api/plans/p1", "", 405, "GET, DELETE"},
		{"GET", "/api/plans/p1/apply", "", 405, "POST"},
		{"POST", "/api/plans/p1/csv", "", 405, "GET"},
		{"GET", "/api/plans/p1/dance", "", 404, "there is no call"},
		// Application groups.
		{"POST", "/api/app-groups/g1/rename", `{"to":"g2"}`, 409, "there is already an application group called"},
		{"POST", "/api/app-groups/g1/dance", "", 404, "there is no call"},
		{"GET", "/api/app-groups/g1/rename", "", 405, "POST"},
		{"GET", "/api/app-groups/g1/dance", "", 404, "there is no call"},
		{"PATCH", "/api/app-groups", "", 405, "GET, POST"},
		{"POST", "/api/app-groups/g1", "", 405, "GET, PUT, DELETE"},
		// Waves.
		{"PATCH", "/api/waves", "", 405, "GET, POST"},
		{"GET", "/api/waves/w/add", "", 405, "POST"},
		{"GET", "/api/waves/w/dance", "", 404, "there is no call"},
		// Notifications.
		{"POST", "/api/notifications", `{"destination":{"id":"nope","name":"x"}}`, 404, "no such notification destination"},
		{"POST", "/api/notifications", `{"destination":{"kind":"webhook","name":"dup"}}`, 409, "already a notification destination"},
		{"POST", "/api/notifications", `{"destination":{"id":"nd2","name":"dup"}}`, 409, "already a notification destination"},
		{"POST", "/api/notifications/nope", "", 404, "no such notification destination"},
		{"DELETE", "/api/notifications/nope/test", "", 404, "no such notification destination"},
		{"POST", "/api/notifications/nd1", "", 405, "DELETE"},
		{"GET", "/api/notifications/nd1/test", "", 405, "POST"},
		{"GET", "/api/notifications/nd1/dance", "", 404, "there is no call"},
		{"PUT", "/api/notifications", "", 405, "GET, POST"},
		// Hooks.
		{"PUT", "/api/hooks", "", 405, "GET, POST, DELETE"},
		{"GET", "/api/hooks/test", "", 405, "POST"},
		{"GET", "/api/hooks/dance", "", 404, "there is no call"},
		// Accounts.
		{"PATCH", "/api/accounts", "", 405, "GET, POST"},
		{"GET", "/api/accounts/x", "", 405, "PUT, DELETE"},
		{"GET", "/api/accounts/x/signout", "", 405, "POST"},
		{"GET", "/api/accounts/x/dance", "", 404, "there is no call"},
		// Nodes.
		{"POST", "/api/nodes/n1", "", 405, "GET, DELETE"},
		{"GET", "/api/nodes/n1/uninstall", "", 405, "POST"},
		{"GET", "/api/nodes/n1/dance", "", 404, "there is no call"},
		{"POST", "/api/nodes/nope/uninstall", "", 404, "no such node"},
		// The rest that answered 405 without the methods.
		{"GET", "/api/wan/codes", "", 405, "POST"},
		{"GET", "/api/wan/codes/c1", "", 405, "DELETE"},
		{"PUT", "/api/archive/run", "", 405, "POST"},
		{"PUT", "/api/archive", "", 405, "GET"},
	} {
		code, b, allow := callAllow(t, m, c.method, url+c.path, c.body)
		ok := code == c.code
		if c.code == 405 {
			ok = ok && allow == c.want && strings.Contains(b, "this call takes ")
		} else {
			ok = ok && strings.Contains(b, c.want)
		}
		if !ok || !strings.Contains(b, `"error":"`) {
			t.Errorf("%s %s: %d %s (Allow %q), want %d %s", c.method, c.path, code, strings.TrimSpace(b), allow, c.code, c.want)
		}
	}
}

// A request refused because what it names is outside the caller's
// account is 403 at create, in a batch and on a job's target, as it is on
// the other per-job calls and /api/machines/act.
func TestScopeRefusalIs403(t *testing.T) {
	m, url, j := apiJob(t)
	ph, _ := hashPassword("scope-403-pw-1")
	m.mu.Lock()
	m.Dests["d2"] = &Destination{Name: "d2", Driver: "auto-test"}
	mapNode(m, "n2", "vm2", &Origin{Connection: "vc"})
	m.Accounts = map[string]*Account{"op": {Name: "op", Role: RoleOperator, Hash: ph, Created: time.Now(),
		Scope: Scope{Connections: []string{"vc"}, Destinations: []string{"d"}, Waves: []string{"w"}}}}
	m.mu.Unlock()
	tok := loginAs(t, url, "op", "scope-403-pw-1")
	for _, c := range []struct{ method, path, body, want string }{
		{"POST", "/api/jobs", `{"source_node":"n2","destination":"d2"}`, "may not migrate to destination d2"},
		{"POST", "/api/jobs/batch", `{"connection":"other","refs":["x"]}`, "may not add machines of other"},
		{"POST", "/api/jobs/batch", `{"connection":"vc","refs":["x"],"wave":"w9"}`, "may not use wave w9"},
		{"PUT", "/api/jobs/" + j.ID + "/target", `{"destination":"d2"}`, "may not migrate to destination d2"},
	} {
		code, b := callAs(t, url+c.path, c.method, tok, c.body)
		if code != 403 || !strings.Contains(b, c.want) {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, b)
		}
	}
	// A bad value from the same account stays 400.
	if code, b := callAs(t, url+"/api/jobs", "POST", tok, `{"source_node":"nope","destination":"d"}`); code != 400 {
		t.Errorf("a bad value: %d %s", code, b)
	}
}

// jobActions names every action Action takes, and nothing else: an action
// left out would be answered 404.
func TestJobActionsListMatchesAction(t *testing.T) {
	src, err := os.ReadFile("manager.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	i := strings.Index(s, "func (m *Manager) Action(id, action string, arg string) (err error) {")
	end := strings.Index(s[i:], "\n}\n")
	if i < 0 || end < 0 {
		t.Fatal("Action not found")
	}
	body := s[i : i+end]
	seen := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "\tcase \"") {
			continue // the switches on action are the function's own, one tab in
		}
		for _, f := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "\tcase "), ":"), ",") {
			seen[strings.Trim(strings.TrimSpace(f), `"`)] = true
		}
	}
	for a := range seen {
		if !listHas(jobActions, a) {
			t.Errorf("Action takes %q but jobActions does not list it", a)
		}
	}
	for _, a := range jobActions {
		if !seen[a] {
			t.Errorf("jobActions lists %q but Action has no case for it", a)
		}
	}
}
