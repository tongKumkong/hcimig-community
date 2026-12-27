package manager

// The account scope on the side routes: waves, batches, imported lists and
// SCP targets follow the same rule as the job routes. A read-only account
// still reads everything inside its scope, and an admin sees everything.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp/scptest"
)

func a1Status(t *testing.T, label string, got int, want ...int) {
	t.Helper()
	for _, w := range want {
		if got == w {
			return
		}
	}
	t.Errorf("%s: answered %d, want %v", label, got, want)
}

// A wave's settings and its removal are an admin's, however the path is
// written: with a slash at its end an operator is refused as without it,
// and nothing changes. A path the handler would read differently from the
// route policy is refused to a named account. An operator still acts on a
// wave in its scope, and an admin still writes the path either way.
func TestSecfixA1WaveSlashIsAdminOnly(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	m.mu.Lock()
	mapNode(m, "nX", "db-outside", &Origin{Site: "local", Connection: "vc-bravo"})
	m.Waves["wave-empty"] = &Wave{Name: "wave-empty"}
	m.mu.Unlock()
	jX, err := m.CreateJob(&Job{SourceNode: "nX", Destination: "dest-bravo", Wave: "wave-alpha"})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"source_after":"disconnect","interval_min":7}`
	for _, p := range []string{"/api/waves/wave-alpha", "/api/waves/wave-alpha/", "/api/waves/wave-alpha//"} {
		code, b := w.call("PUT", p, w.opA, body)
		if code == 200 {
			t.Errorf("operator PUT %s: 200 %s", p, b)
		}
	}
	code, _ := w.call("POST", "/api/waves/wave-alpha/", w.opA, body)
	if code == 200 {
		t.Errorf("operator POST /api/waves/wave-alpha/: 200")
	}
	m.mu.Lock()
	after, iv := m.Jobs[jX.ID].SourceAfter, m.Waves["wave-alpha"].IntervalMin
	m.mu.Unlock()
	if after == "disconnect" || iv == 7 {
		t.Errorf("the operator changed the wave: source_after %q, interval %d", after, iv)
	}
	if code, b := apiPost(t, m, w.url+"/api/accounts", `{"name":"ope","role":"operator","password":"`+auditPW+`","scope":{"connections":["vc-alpha"],"destinations":["dest-alpha"],"waves":["wave-empty"]}}`); code != 200 {
		t.Fatalf("account: %d %s", code, b)
	}
	ope := login(t, w.url, "ope", auditPW)
	for _, p := range []string{"/api/waves/wave-empty", "/api/waves/wave-empty/"} {
		if code, b := w.call("DELETE", p, ope, ""); code == 200 {
			t.Errorf("operator DELETE %s: 200 %s", p, b)
		}
	}
	// A name that is not one of the wave's actions is refused by the policy.
	if code, _ := w.call("POST", "/api/waves/wave-alpha/nonsense", w.opA, "{}"); code == 200 {
		t.Errorf("operator POST an unknown wave action: 200")
	}
	m.mu.Lock()
	_, exists := m.Waves["wave-empty"]
	m.mu.Unlock()
	if !exists {
		t.Errorf("the operator deleted wave-empty")
	}
	// Other routes written with a slash at the end are refused to an
	// account too (the handlers drop it, the route policy did not).
	if code, _ := w.call("GET", "/api/jobs/"+w.jA+"/", w.ro, ""); code == 200 {
		t.Errorf("read-only GET of a job with a slash at the end: 200")
	}

	// Still allowed: the operator's wave actions, the read-only account's
	// reads, and an admin's change of the wave with or without the slash.
	code, b := w.call("POST", "/api/waves/wave-alpha/pause", w.opA, "{}")
	a1Status(t, "operator pause on its wave: "+b, code, 200)
	code, _ = w.call("GET", "/api/waves/wave-alpha", w.ro, "")
	a1Status(t, "read-only GET its wave", code, 200)
	code, _ = w.call("GET", "/api/jobs/"+w.jA, w.ro, "")
	a1Status(t, "read-only GET its job", code, 200)
	code, b = w.call("PUT", "/api/waves/wave-alpha/", m.Admin, `{"interval_min":9}`)
	a1Status(t, "admin PUT with the slash: "+b, code, 200)
	code, _ = w.call("DELETE", "/api/waves/wave-empty", m.Admin, "")
	a1Status(t, "admin DELETE", code, 200)
}

// A limited account sees, reads and cancels a batch only when the batch is
// in its scope by the whole rule (source connection, destination or tenant,
// wave), or when it started the batch. An admin sees every batch.
func TestSecfixA1BatchFollowsTheScopeRule(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	mk := func(id, conn, wave, dest, acct string) *Batch {
		return &Batch{ID: id, Connection: conn, Wave: wave, Account: acct, Created: time.Now().UTC(), State: "running",
			Items: []BatchItem{{Ref: "vm-" + id, Name: id + "-vm", State: "waiting"}}, Total: 1,
			setup: BatchSetup{Destination: dest}, cancel: make(chan struct{})}
	}
	out := mk("a1out", "vc-alpha", "wave-bravo", "dest-bravo", "")
	in := mk("a1in", "vc-alpha", "wave-alpha", "dest-alpha", "")
	own := mk("a1own", "vc-alpha", "", "", "opa")
	m.bt.mu.Lock()
	for _, b := range []*Batch{out, in, own} {
		m.bt.byID[b.ID] = b
	}
	m.bt.mu.Unlock()
	closed := func(b *Batch) bool {
		select {
		case <-b.cancel:
			return true
		default:
			return false
		}
	}

	_, list := w.call("GET", "/api/jobs/batch", w.opA, "")
	if strings.Contains(list, "a1out") || !strings.Contains(list, "a1in") || !strings.Contains(list, "a1own") {
		t.Errorf("operator's list: %s", list)
	}
	code, _ := w.call("GET", "/api/jobs/batch/a1out", w.ro, "")
	a1Status(t, "read-only GET out-of-scope batch", code, 404)
	code, _ = w.call("POST", "/api/jobs/batch/a1out/cancel", w.opA, "")
	a1Status(t, "operator cancel out-of-scope batch", code, 404)
	if closed(out) {
		t.Errorf("the operator cancelled a batch outside its scope")
	}
	// Inside the scope: read by the read-only account, cancelled by the operator.
	code, b := w.call("GET", "/api/jobs/batch/a1in", w.ro, "")
	a1Status(t, "read-only GET in-scope batch", code, 200)
	if !strings.Contains(b, "a1in-vm") {
		t.Errorf("read-only in-scope batch: %s", b)
	}
	_, rl := w.call("GET", "/api/jobs/batch", w.ro, "")
	if !strings.Contains(rl, "a1in") || strings.Contains(rl, "a1out") || strings.Contains(rl, "a1own") {
		t.Errorf("read-only list: %s", rl)
	}
	code, _ = w.call("GET", "/api/jobs/batch/a1own", w.opA, "")
	a1Status(t, "operator GET its own batch", code, 200)
	code, _ = w.call("POST", "/api/jobs/batch/a1in/cancel", w.opA, "")
	a1Status(t, "operator cancel in-scope batch", code, 200)
	if !closed(in) {
		t.Errorf("the in-scope batch was not cancelled")
	}
	_, al := w.call("GET", "/api/jobs/batch", m.Admin, "")
	for _, id := range []string{"a1out", "a1in", "a1own"} {
		if !strings.Contains(al, id) {
			t.Errorf("admin's list misses %s", id)
		}
	}
}

// A batch's key is the caller's own: another account's key starts the
// caller's own batch and says nothing of the other one. The same key again
// from the same caller still answers with its first batch.
func TestSecfixA1BatchKeyIsPerAccount(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	var calls int32
	rows := []vmRow{{Ref: "vm-77", Name: "payroll-bravo", Power: "poweredOn"}, {Ref: "vm-1", Name: "web-alpha", Power: "poweredOn"}}
	connKinds["a1-batchkey"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "a1-batchkey") })
	m.mu.Lock()
	m.Conns["vc-alpha"].Kind = "a1-batchkey"
	m.Conns["vc-bravo"].Kind = "a1-batchkey"
	m.mu.Unlock()
	m.attachFn = func(c *Connection, ref, name string) error { return errors.New("nothing is attached in this test") }

	code, body := apiPost(t, m, w.url+"/api/jobs/batch", `{"key":"nightly-wave1","connection":"vc-bravo","refs":["vm-77"],"setup":{"destination":"dest-bravo"}}`)
	var ab Batch
	json.Unmarshal(body, &ab)
	if code != 202 || ab.ID == "" {
		t.Fatalf("admin batch: %d %s", code, body)
	}
	code, s := w.call("POST", "/api/jobs/batch", w.opA, `{"connection":"vc-alpha","key":"nightly-wave1","refs":["vm-1"],"setup":{"destination":"dest-alpha"}}`)
	var ob Batch
	json.Unmarshal([]byte(s), &ob)
	if code != 202 || ob.ID == "" || ob.ID == ab.ID || ob.Account != "opa" || strings.Contains(s, "payroll-bravo") || strings.Contains(s, "vc-bravo") {
		t.Fatalf("operator with the admin's key: %d %s", code, s)
	}
	// The same key again from each caller: its own first batch.
	code, s = w.call("POST", "/api/jobs/batch", w.opA, `{"connection":"vc-alpha","key":"nightly-wave1","refs":["vm-1"],"setup":{"destination":"dest-alpha"}}`)
	var ob2 Batch
	json.Unmarshal([]byte(s), &ob2)
	if code != 200 || ob2.ID != ob.ID {
		t.Errorf("operator's key again: %d %s", code, s)
	}
	code, body = apiPost(t, m, w.url+"/api/jobs/batch", `{"key":"nightly-wave1","connection":"vc-bravo","refs":["vm-77"],"setup":{"destination":"dest-bravo"}}`)
	var ab2 Batch
	json.Unmarshal(body, &ab2)
	if code != 200 || ab2.ID != ab.ID {
		t.Errorf("admin's key again: %d %s", code, body)
	}
}

// A list's group column puts an account's machine only into a group that
// account may use (one it sees, or a new one, which is then its own). A
// group with machines outside its scope is not joined: the machine is
// added without it, the preview and the apply say so, and the group's own
// operator still sees its group. An admin's list joins any group.
func TestSecfixA1ListGroupFollowsTheScope(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	m, url, _ := planManager(t)
	m.mu.Lock()
	m.Waves = map[string]*Wave{"W1": {Name: "W1"}}
	mapNode(m, "nVictim", "victim-db", &Origin{Site: "local", Connection: "vc-b"})
	m.mu.Unlock()
	vj, err := m.CreateJob(&Job{SourceNode: "nVictim", Destination: "hci-b"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if err := m.assignAppGroup(m.Jobs[vj.ID], "payroll", 1, true); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	pw := "a long enough secret"
	for _, a := range []string{
		`{"name":"tenanta","role":"operator","password":"` + pw + `","scope":{"connections":["lab"],"destinations":["hci-a"],"waves":["W1"]}}`,
		`{"name":"tenantb","role":"operator","password":"` + pw + `","scope":{"connections":["vc-b"],"destinations":["hci-b"]}}`,
	} {
		if code, b := apiPost(t, m, url+"/api/accounts", a); code != 200 {
			t.Fatalf("create account: %d %s", code, b)
		}
	}
	ta, tb := login(t, url, "tenanta", pw), login(t, url, "tenantb", pw)
	code, body := planUpload(t, url+"/api/plans?name=a.csv", ta, planCSV(
		"web-01,"+pu1+",,,,,Debian 12,,W1,payroll,2,hci-a,,,,,,",
		"db-01,"+pu2+",,,,,Debian 12,,W1,shop-a,1,hci-a,,,,,,"))
	if code != 200 {
		t.Fatalf("import: %d %s", code, body)
	}
	var p PlanList
	json.Unmarshal(body, &p)
	code, ab := asTok(t, "POST", url+"/api/plans/"+p.ID+"/apply", ta, `{"connection":"lab"}`)
	var out planOutcome
	json.Unmarshal([]byte(ab), &out)
	if code != 200 || out.Batch == "" {
		t.Fatalf("apply: %d %s", code, ab)
	}
	if !strings.Contains(ab, "may not use application group payroll") {
		t.Errorf("the apply does not say the group was not used: %s", ab)
	}
	waitBatch(t, m, url, out.Batch)
	var web, db *Job
	m.mu.Lock()
	for _, j := range m.Jobs {
		switch j.SourceRef {
		case "vm-1":
			web = j
		case "vm-2":
			db = j
		}
	}
	if web == nil || db == nil {
		m.mu.Unlock()
		t.Fatalf("jobs not made: %v %v", web, db)
	}
	webGroup, dbGroup, n := web.AppGroup, db.AppGroup, len(m.groupJobs("payroll"))
	shop := m.AppGroups["shop-a"]
	m.mu.Unlock()
	if webGroup != "" || n != 1 {
		t.Errorf("the list put the machine into the other scope's group: %q, payroll has %d", webGroup, n)
	}
	if dbGroup != "shop-a" || shop == nil || shop.Account != "tenanta" {
		t.Errorf("a new group from the list: %q %+v", dbGroup, shop)
	}
	if c, _ := asTok(t, "GET", url+"/api/app-groups/payroll", tb, ""); c != 200 {
		t.Errorf("the group's own operator: %d", c)
	}
	if c, _ := asTok(t, "GET", url+"/api/app-groups/shop-a", ta, ""); c != 200 {
		t.Errorf("tenanta's new group: %d", c)
	}
	// The preview of the same list says it too.
	pv := planPreview(t, m, url, ta, p.ID, `{"connection":"lab"}`)
	b, _ := json.Marshal(pv)
	if !strings.Contains(string(b), "payroll") || !strings.Contains(string(b), "may not use") {
		t.Errorf("preview: %s", b)
	}
	// An admin's list (no account) joins the group.
	m.mu.Lock()
	note := m.planGroup(web, nil)
	g := web.AppGroup
	m.mu.Unlock()
	if g != "payroll" {
		t.Errorf("admin list: %q %s", g, note)
	}
}

// The wave's "plan the cutover" plans an application group's cutover only
// for an account that sees every machine of the group; otherwise that
// machine is refused and the group's plan and its machines' own plans stay.
// A group wholly in the account's scope is still planned, and an admin
// plans any.
func TestSecfixA1WavePlanGroupNeedsTheWholeGroup(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	m.mu.Lock()
	jA, jB := m.Jobs[w.jA], m.Jobs[w.jB]
	if err := m.joinWave(jB, "wave-alpha"); err != nil {
		t.Fatal(err)
	}
	own := time.Now().Add(96 * time.Hour).UTC().Truncate(time.Second)
	jB.CutoverPlan = &own
	if err := m.assignAppGroup(jA, "svc", 1, true); err != nil {
		t.Fatal(err)
	}
	if err := m.assignAppGroup(jB, "svc", 2, false); err != nil {
		t.Fatal(err)
	}
	m.AppGroups["svc"].Account = ""
	m.mu.Unlock()
	at := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	body := `{"at":"` + at.Format(time.RFC3339) + `"}`
	code, b := w.call("POST", "/api/waves/wave-alpha/plan-cutover", w.opA, body)
	a1Status(t, "operator plan-cutover", code, 200)
	if !strings.Contains(b, "outside your") {
		t.Errorf("the refusal is not said: %s", b)
	}
	m.mu.Lock()
	gp, bp := m.AppGroups["svc"].Plan, jB.CutoverPlan
	m.mu.Unlock()
	if gp != nil || bp == nil || !bp.Equal(own) {
		t.Errorf("group plan %v, out-of-scope machine's own plan %v (was %v)", gp, bp, own)
	}
	// An admin plans the same group.
	code, _ = w.call("POST", "/api/waves/wave-alpha/plan-cutover", m.Admin, body)
	a1Status(t, "admin plan-cutover", code, 200)
	m.mu.Lock()
	gp = m.AppGroups["svc"].Plan
	m.mu.Unlock()
	if gp == nil || !gp.Equal(at) {
		t.Errorf("admin: group plan %v", gp)
	}

	// A group wholly inside the operator's scope.
	w2 := newAuditWorld(t)
	m2 := w2.m
	m2.mu.Lock()
	if err := m2.assignAppGroup(m2.Jobs[w2.jA], "mine", 1, true); err != nil {
		t.Fatal(err)
	}
	m2.mu.Unlock()
	code, b = w2.call("POST", "/api/waves/wave-alpha/plan-cutover", w2.opA, body)
	a1Status(t, "operator plan-cutover of its own group", code, 200)
	m2.mu.Lock()
	gp = m2.AppGroups["mine"].Plan
	m2.mu.Unlock()
	if gp == nil || !gp.Equal(at) {
		t.Errorf("operator's own group: plan %v (%s)", gp, b)
	}
}

// A scoped operator releases a wave's hold only when it sees the machine
// that holds it and every machine of the wave still to cut over; otherwise
// an admin does. Inside its scope the operator still releases it.
func TestSecfixA1ReleaseHoldNeedsTheWholeWave(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	m.mu.Lock()
	mapNode(m, "nA2", "app-alpha-2", &Origin{Site: "local", Connection: "vc-alpha"})
	m.mu.Unlock()
	a2, err := m.CreateJob(&Job{SourceNode: "nA2", Destination: "dest-alpha", Wave: "wave-alpha"})
	if err != nil {
		t.Fatal(err)
	}
	hold := func(j *Job) {
		m.mu.Lock()
		defer m.mu.Unlock()
		j.State = "done"
		j.Check = &AfterCheck{State: checkPending}
		m.checkRow(j, rowCards, rowLook, "network not given back")
		if m.Waves["wave-alpha"].Hold == nil {
			t.Fatalf("no hold")
		}
	}
	held := func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.Waves["wave-alpha"].Hold != nil
	}
	m.mu.Lock()
	jA, jB, j2 := m.Jobs[w.jA], m.Jobs[w.jB], m.Jobs[a2.ID]
	at := time.Now().Add(time.Hour)
	j2.CutoverPlan = &at
	m.mu.Unlock()

	// Everything in the operator's scope: it releases the hold.
	hold(jA)
	code, b := w.call("POST", "/api/waves/wave-alpha/release-hold", w.opA, "{}")
	a1Status(t, "operator release in scope: "+b, code, 200)
	if held() {
		t.Errorf("not released")
	}

	// A machine of another scope waits in the wave: an admin releases.
	m.mu.Lock()
	if err := m.joinWave(jB, "wave-alpha"); err != nil {
		t.Fatal(err)
	}
	jA.Check = nil
	jA.State = "synced"
	m.mu.Unlock()
	hold(j2)
	code, _ = w.call("POST", "/api/waves/wave-alpha/release-hold", w.opA, "{}")
	a1Status(t, "operator release with a machine outside its scope", code, 403)
	if !held() {
		t.Errorf("the operator released a hold that covers a machine outside its scope")
	}
	code, _ = w.call("POST", "/api/waves/wave-alpha/release-hold", m.Admin, "{}")
	a1Status(t, "admin release", code, 200)

	// The machine that holds the wave is outside the scope.
	m.mu.Lock()
	j2.Check = nil
	j2.State = "synced"
	jA.State = "synced"
	m.mu.Unlock()
	hold(jB)
	code, _ = w.call("POST", "/api/waves/wave-alpha/release-hold", w.opA, "{}")
	a1Status(t, "operator release of a hold by a machine outside its scope", code, 403)
	if !held() {
		t.Errorf("released")
	}

	// It does not hold the wave, and would once the one that does is put right.
	code, _ = w.call("POST", "/api/waves/wave-alpha/release-hold", m.Admin, "{}")
	a1Status(t, "admin release", code, 200)
	hold(jA)
	hold(jB)
	code, _ = w.call("POST", "/api/waves/wave-alpha/release-hold", w.opA, "{}")
	a1Status(t, "operator release while a machine outside its scope needs a look too", code, 403)
}

// A wave's detail, the list of waves and the summary count and name only
// the machines an account sees; a hold raised by a machine it does not see
// shows that the wave is held, not which machine or why. An admin sees all.
func TestSecfixA1WaveReadsFollowTheScope(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	if code, b := apiPost(t, m, w.url+"/api/jobs/"+w.jB+"/set-wave?arg=wave-alpha", ""); code != 200 {
		t.Fatalf("set-wave: %d %s", code, b)
	}
	m.mu.Lock()
	m.Jobs[w.jB].Name = "bravo-db-vm"
	m.Waves["wave-alpha"].Hold = &WaveHold{Job: w.jB, Name: "bravo-db-vm", Why: "bravo cutover check", At: time.Now()}
	st := time.Now().Add(time.Hour)
	m.Waves["wave-alpha"].WindowStart = &st
	m.mu.Unlock()
	leaks := func(s string) bool {
		return strings.Contains(s, w.jB) || strings.Contains(s, "bravo-db-vm") || strings.Contains(s, "bravo cutover check")
	}
	for _, tok := range []string{w.ro, w.opA} {
		code, d := w.call("GET", "/api/waves/wave-alpha", tok, "")
		a1Status(t, "wave detail", code, 200)
		var dv struct {
			Wave   Wave       `json:"wave"`
			Counts waveCounts `json:"counts"`
			Jobs   []string   `json:"jobs"`
		}
		json.Unmarshal([]byte(d), &dv)
		if leaks(d) || dv.Counts.Machines != 1 || len(dv.Jobs) != 1 || dv.Jobs[0] != w.jA || dv.Wave.Hold == nil {
			t.Errorf("wave detail for an account: %s", d)
		}
		_, l := w.call("GET", "/api/waves", tok, "")
		if leaks(l) || !strings.Contains(l, `"machines":1`) || !strings.Contains(l, `"hold"`) {
			t.Errorf("list of waves for an account: %s", l)
		}
		_, s := w.call("GET", "/api/summary", tok, "")
		if strings.Contains(s, `"machines":2`) || !strings.Contains(s, `"machines":1`) {
			t.Errorf("summary for an account: %s", s)
		}
	}
	code, d := w.call("GET", "/api/waves/wave-alpha", m.Admin, "")
	if code != 200 || !strings.Contains(d, w.jB) || !strings.Contains(d, "bravo-db-vm") || !strings.Contains(d, `"machines":2`) {
		t.Errorf("admin's wave detail: %d %s", code, d)
	}
	_, l := w.call("GET", "/api/waves", m.Admin, "")
	if !strings.Contains(l, "bravo-db-vm") {
		t.Errorf("admin's list of waves: %s", l)
	}
	m.mu.Lock()
	hn := m.Waves["wave-alpha"].Hold.Name
	m.mu.Unlock()
	if hn != "bravo-db-vm" {
		t.Errorf("the stored hold was changed: %q", hn)
	}
}

// An SCP target names a tenant in the account's scope before anything SCP
// says about it is looked at: a tenant, pool, group or destination outside
// the scope gets one answer that tells nothing about it. Inside the scope
// (named by id or by name) the answer is as detailed as before, and an
// admin's too.
func TestSecfixA1SCPTargetScopeFirst(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	t.Cleanup(func() { pbkdf2Iter = old })
	m, srv := testManagerSCP(t)
	m.mu.Lock()
	m.Conns["vc-alpha"] = &Connection{Name: "vc-alpha", Kind: "vsphere", URL: "https://127.0.0.1:1/vc-alpha", User: "u", password: "p"}
	mapNode(m, "nA", "app-alpha", &Origin{Site: "local", Connection: "vc-alpha"})
	m.mu.Unlock()
	for _, a := range []string{
		`{"name":"op2","role":"operator","password":"` + auditPW + `","scope":{"connections":["vc-alpha"],"tenants":["scp/tenant-two"]}}`,
		`{"name":"op1","role":"operator","password":"` + auditPW + `","scope":{"connections":["vc-alpha"],"tenants":["scp/tenant-one"]}}`,
	} {
		if code, b := apiPost(t, m, srv.URL+"/api/accounts", a); code != 200 {
			t.Fatalf("create account: %d %s", code, b)
		}
	}
	op2, op1 := login(t, srv.URL, "op2", auditPW), login(t, srv.URL, "op1", auditPW)
	w := &auditWorld{m: m, url: srv.URL}
	resolve := func(tok, target string) string {
		code, b := w.call(http.MethodPost, "/api/mappings/resolve", tok, `{"nodes":["nA"],"target":`+target+`}`)
		if code != 200 {
			t.Fatalf("resolve %s: %d %s", target, code, b)
		}
		var out struct {
			Items []struct {
				Problems []string `json:"problems"`
			} `json:"items"`
		}
		json.Unmarshal([]byte(b), &out)
		if len(out.Items) != 1 {
			t.Fatalf("resolve %s: %s", target, b)
		}
		return strings.Join(out.Items[0].Problems, "; ")
	}
	secret := []string{"one-subnet", "192.168.77", "one-switch", "has no group", "hci-itg", "tenant-one", "no tenant", "no resource pool"}
	var first string
	for i, tg := range []string{
		`{"pool":"Pool-A","tenant":"` + scptest.Tenant1 + `","group":"Default group","cards":[{"network":"zz"}]}`,
		`{"pool":"Pool-A","tenant":"tenant-one","group":"nope"}`,
		`{"pool":"Pool-A","tenant":"tenant-one","group":"Default group"}`,
		`{"pool":"Pool-A","tenant":"nosuch"}`,
		`{"pool":"Pool-A","destination":"zzz"}`,
		`{"pool":"Pool-Q","tenant":"tenant-one"}`,
	} {
		p := resolve(op2, tg)
		for _, s := range secret {
			if strings.Contains(p, s) {
				t.Errorf("out of scope %s: the answer says %q: %s", tg, s, p)
			}
		}
		if i == 0 {
			first = p
		} else if p != first {
			t.Errorf("out of scope answers differ: %q and %q", first, p)
		}
	}
	if first == "" {
		t.Errorf("an out-of-scope target was not refused")
	}
	code, b := w.call(http.MethodPost, "/api/jobs", op2, `{"source_node":"nA","target":{"pool":"Pool-A","tenant":"tenant-one","group":"Default group","cards":[{"network":"zz"}]}}`)
	if code != 403 || strings.Contains(b, "one-subnet") || strings.Contains(b, "one-switch") {
		t.Errorf("job out of scope: %d %s", code, b)
	}
	// In scope: named by id while the scope names it, the detail is given.
	if p := resolve(op1, `{"pool":"Pool-A","tenant":"`+scptest.Tenant1+`","group":"Default group","cards":[{"network":"zz"}]}`); !strings.Contains(p, "one-subnet") {
		t.Errorf("in scope, by id: %s", p)
	}
	if p := resolve(op1, `{"pool":"Pool-A","tenant":"tenant-one","group":"Default group","cards":[{"network":"one-switch"},{"network":"one-switch"}]}`); strings.Contains(p, "may not") {
		t.Errorf("in scope, a good target: %s", p)
	}
	if p := resolve(m.Admin, `{"pool":"Pool-A","tenant":"tenant-one","group":"nope"}`); !strings.Contains(p, "has no group") {
		t.Errorf("admin: %s", p)
	}
}
