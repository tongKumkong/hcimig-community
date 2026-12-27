package manager

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func openOfPage(t *testing.T, m *Manager, query string) *openReport {
	t.Helper()
	w := httptest.NewRecorder()
	m.hReportOpen(w, httptest.NewRequest("GET", "/api/migration-report/open?"+query, nil))
	var o openReport
	if err := json.Unmarshal(w.Body.Bytes(), &o); w.Code != 200 || err != nil {
		t.Fatalf("%s: %d %v %s", query, w.Code, err, w.Body.String())
	}
	return &o
}

func marksOf(t *testing.T, m *Manager, query string, req MarksReq) (int, MarksResult, string) {
	t.Helper()
	b, _ := json.Marshal(req)
	w := httptest.NewRecorder()
	m.hReportMarks(w, httptest.NewRequest("POST", "/api/migration-report/marks?"+query, strings.NewReader(string(b))))
	var res MarksResult
	json.Unmarshal(w.Body.Bytes(), &res)
	return w.Code, res, w.Body.String()
}

func (o *openReport) point(id string) *openPoint {
	for _, p := range o.Points {
		if p.ID == id {
			return p
		}
	}
	return &openPoint{}
}

func (p *openPoint) names() string {
	var l []string
	for _, x := range p.Machines {
		s := x.Name
		if x.Done != nil {
			s += "*"
		}
		l = append(l, s)
	}
	return strings.Join(l, " ")
}

func times(n int) *int { return &n }

// withBitLocker gives machines of pageFixture something that a person has to do there.
func withBitLocker(m *Manager, ids ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		if j := m.Jobs[id]; j != nil {
			j.BitLockerAgent = []string{"D:"}
			continue
		}
		for _, a := range m.archive {
			if a.ID == id {
				a.Report.BitLocker = []string{"D:"}
			}
		}
	}
}

// The points of the report: what a person sees before the export is what the report
// then says, with the same numbers, and every point has the same key in both languages.
func TestReportOpenPoints(t *testing.T) {
	m := pageFixture(t)
	withBitLocker(m, "sql", "app")
	o := openOfPage(t, m, "wave=W07+Finance&lang=en")
	if o.Machines != 11 || o.CutOver != 6 || o.NotFinished != 5 || o.Checked != 1 || o.Look != 2 || o.Pending != 3 || o.Done != 0 {
		t.Errorf("numbers: %+v", o)
	}
	for id, want := range map[string]string{"look.cards": "fin-sql01", "look.hook.after-cutover": "fin-sql01", "look.role": "fin-ad01", "up": "fin-rpt02 fin-old01 fin-arch01",
		"bitlocker": "fin-sql01 fin-app01"} {
		if got := o.point(id).names(); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
	// Advice that holds for every machine, what was chosen so and what hcimig does by
	// itself is no work to tick off, machine by machine.
	for _, p := range o.Points {
		for _, no := range []string{"app", "role", "backup", "licence", "source", "agent", "asis", "oldtools", "tools.running", "tools.first"} {
			if p.ID == no || strings.HasPrefix(p.ID, no+":") {
				t.Errorf("%s is an open point on %s", p.ID, p.names())
			}
		}
	}
	// What needs a look first, then what nothing confirmed, then what is left to do.
	last, rank := 0, map[string]int{"look": 0, "check": 1, "todo": 2}
	n := 0
	for _, p := range o.Points {
		if rank[p.Kind] < last {
			t.Errorf("%s (%s) comes after a point of less weight", p.ID, p.Kind)
		}
		last = rank[p.Kind]
		n += p.Open
		if p.Text == "" || strings.Contains(p.Text, "%!") || p.Open+p.Done != len(p.Machines)+p.More {
			t.Errorf("%s: %+v", p.ID, p)
		}
	}
	if n != o.Open {
		t.Errorf("open: %d, the points have %d", o.Open, n)
	}
	th := openOfPage(t, m, "wave=W07+Finance&lang=th")
	if len(th.Points) != len(o.Points) || th.Open != o.Open {
		t.Fatalf("%d points in English, %d in Thai", len(o.Points), len(th.Points))
	}
	for i, p := range th.Points {
		if e := o.Points[i]; e.ID != p.ID || e.Text == p.Text || e.names() != p.names() {
			t.Errorf("point %d: %s %q, in Thai %s %q", i, e.ID, e.Text, p.ID, p.Text)
		}
	}
	// The report has every one of them, and nothing of what is open is only a number.
	h := reportPageOf(t, m, "wave=W07+Finance&lang=en")
	for _, p := range o.Points {
		s := p.Text
		if p.Kind == "todo" { // a short title here, the whole of it there
			s = p.Sub
		}
		if !strings.Contains(h, strings.ReplaceAll(strings.ReplaceAll(s, "'", "&#39;"), `"`, "&#34;")) {
			t.Errorf("the report does not say %q", s)
		}
	}
	// The advice stands there once, whatever the number of machines.
	for _, s := range (reportCtx{w: reportWords["en"]}).goodToKnow() {
		if strings.Count(h, strings.ReplaceAll(s, `"`, "&#34;")) != 1 {
			t.Errorf("%d times in the report: %q", strings.Count(h, s), s)
		}
	}
	// One machine, a filter of the list, and only machines that are cut over.
	if o := openOfPage(t, m, "job=sql"); o.Machines != 1 || o.Name != "fin-sql01" || o.point("look.cards").Open != 1 || o.point("up").Open != 0 {
		t.Errorf("one machine: %+v", o)
	}
	if o := openOfPage(t, m, "q=fin-old"); o.Machines != 1 || o.point("up").names() != "fin-old01" {
		t.Errorf("a search: %+v", o)
	}
	if o := openOfPage(t, m, "done=1"); o.Machines != 6 || o.NotFinished != 0 {
		t.Errorf("only those that are cut over: %+v", o)
	}
	w := httptest.NewRecorder()
	if m.hReportOpen(w, httptest.NewRequest("GET", "/api/migration-report/open?job=nosuch", nil)); w.Code != 404 {
		t.Errorf("no such machine: %d", w.Code)
	}
}

// "Check that the new system is up" is ticked for all machines at once: also for one that
// a version without a check cut over, and for an archived one. Taking it back leaves
// everything as it was.
func TestReportMarkUpOnMany(t *testing.T) {
	m := pageFixture(t)
	before := reportPageOf(t, m, "wave=W07+Finance&tz=0")
	code, res, body := marksOf(t, m, "wave=W07+Finance", MarksReq{Points: []string{"up"}, Expect: times(4)})
	if code != 409 || !strings.Contains(body, "3 points now, not 4") {
		t.Fatalf("another number than expected: %d %s", code, body)
	}
	if o := openOfPage(t, m, ""); o.Done != 0 {
		t.Fatalf("refused, and %d are done", o.Done)
	}
	if code, _, body = marksOf(t, m, "", MarksReq{Points: []string{"up"}}); code != 400 || !strings.Contains(body, "expect") {
		t.Fatalf("all machines without a number: %d %s", code, body)
	}
	note := "opened each console,  signed in"
	code, res, body = marksOf(t, m, "wave=W07+Finance", MarksReq{Points: []string{"up"}, Expect: times(3), Note: note})
	if code != 200 || res.Points != 3 || res.Machines != 3 || len(res.Refused) != 0 {
		t.Fatalf("%d %s", code, body)
	}
	m.mu.Lock()
	rpt, win, a := m.Jobs["rpt"].Check, m.Jobs["win"].Check, m.archive[0].Report.Check
	for name, c := range map[string]*AfterCheck{"rpt": rpt, "win": win, "arch": a} {
		if c == nil || c.State != checkOK || c.Person == nil || c.Person.By == "" || c.Person.Note != "opened each console, signed in" || c.Person.Was != checkPending {
			t.Errorf("%s: %+v", name, c)
		}
	}
	if !rpt.ByWord || win.ByWord || rpt.UpAt == nil {
		t.Error("which check was made for the word is not kept")
	}
	m.mu.Unlock()
	if b, err := os.ReadFile(m.archivePath()); err != nil || !strings.Contains(string(b), "opened each console, signed in") {
		t.Errorf("the archive was not written: %v", err)
	}
	o := openOfPage(t, m, "wave=W07+Finance")
	if p := o.point("up"); p.Open != 0 || p.Done != 3 || !p.Machines[0].Word || p.Machines[0].By == "" || p.Machines[0].Note == "" || o.Checked != 4 || o.Pending != 0 {
		t.Errorf("after it: %+v %+v", p, o)
	}
	h := reportPageOf(t, m, "wave=W07+Finance&tz=0")
	if s := strings.Join(strings.Fields(tagsOf.ReplaceAllString(h, " ")), " "); !strings.Contains(s, "0 Not checked yet") || !strings.Contains(s, "2 Needs a look") || !strings.Contains(s, "5 Not finished") {
		t.Errorf("the numbers of the wave's report: %.400s", s)
	}
	for _, s := range []string{"7 of 11 still open", "opened each console, signed in", "3 machines: Done: "} {
		if !strings.Contains(h, s) {
			t.Errorf("the wave's report lacks %q", s)
		}
	}
	one := reportPageOf(t, m, "job=rpt&tz=0")
	if !strings.Contains(one, `class="verdict ok"`) || strings.Contains(one, `class="need`) || !strings.Contains(one, `<ul class="todo done">`) || !strings.Contains(one, "The record has no check after the cutover") {
		t.Errorf("the page of a machine that was looked at still asks for it")
	}
	if one = reportPageOf(t, m, "job=arch&tz=0"); !strings.Contains(one, `class="verdict ok"`) || !strings.Contains(one, "opened each console") {
		t.Error("the archived machine's report does not say it")
	}
	// Taken back: as before.
	code, res, body = marksOf(t, m, "wave=W07+Finance", MarksReq{Points: []string{"up"}, Expect: times(3), Undo: true})
	if code != 200 || res.Points != 3 {
		t.Fatalf("undo: %d %s", code, body)
	}
	m.mu.Lock()
	if m.Jobs["rpt"].Check != nil || m.archive[0].Report.Check != nil || m.Jobs["win"].Check == nil || m.Jobs["win"].Check.State != checkPending || m.Jobs["win"].Check.Person != nil {
		t.Error("a word that was taken back left something")
	}
	m.mu.Unlock()
	strip := func(s string) string { return s[strings.Index(s, `<div class="verdict`):] }
	if after := reportPageOf(t, m, "wave=W07+Finance&tz=0"); strip(after) != strip(before) {
		t.Error("the report is not as it was before")
	}
}

// What the check, or only the report, found on one machine is ticked one by one; its state
// follows at once. What is found again after it was put right is open again.
func TestReportMarkFindings(t *testing.T) {
	m := pageFixture(t)
	state := func(want string) *AfterCheck {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		c := *m.Jobs["sql"].Check
		if c.State != want {
			t.Errorf("sql is %q (%s), want %q", c.State, c.Why, want)
		}
		return &c
	}
	mark := func(undo bool, note string, keys ...string) {
		t.Helper()
		if code, res, body := marksOf(t, m, "job=sql", MarksReq{Points: keys, IDs: []string{"sql"}, Note: note, Undo: undo}); code != 200 || res.Points != len(keys) {
			t.Fatalf("%v: %d %s", keys, code, body)
		}
	}
	mark(false, "typed 192.0.2.149 on the console", "look.cards")
	if c := state(checkLook); !strings.Contains(c.Why, "hook") {
		t.Errorf("the hook's failure is still open, and the check says: %s", c.Why)
	}
	mark(false, "", "look.hook.after-cutover")
	if c := state(checkOK); c.Person != nil || len(c.Settled) != 2 || c.row(rowReport) != nil {
		t.Errorf("all is ticked: %+v", c)
	}
	h := reportPageOf(t, m, "job=sql&tz=0")
	if !strings.Contains(h, `class="verdict ok"`) || strings.Contains(h, `class="need`) || strings.Count(h, "typed 192.0.2.149 on the console") < 2 || !strings.Contains(h, "Looked at") {
		t.Error("the page does not show what was ticked")
	}
	if o := openOfPage(t, m, "job=sql"); o.Look != 0 || o.Checked != 1 || o.point("look.cards").Done != 1 || o.point("look.cards").Machines[0].Word || strings.Contains(o.point("look.cards").Machines[0].Why, "admin") {
		t.Errorf("%+v %+v", o, o.point("look.cards"))
	}
	ids := ""
	for _, p := range openOfPage(t, m, "job=sql").Points {
		ids += p.ID + " "
	}
	if ids != "look.hook.after-cutover look.cards " {
		t.Error(ids)
	}
	mark(true, "", "look.hook.after-cutover")
	state(checkLook)
	mark(false, "", "look.hook.after-cutover")
	// The cards are found right, and later wrong again.
	m.mu.Lock()
	j := m.Jobs["sql"]
	m.checkRow(j, rowCards, rowChecked, "2 of 2 cards have their addresses")
	m.checkRow(j, rowCards, rowLook, "the system reported 0 of 2 cards set")
	m.mu.Unlock()
	state(checkLook)
	if o := openOfPage(t, m, "job=sql"); o.point("look.cards").Open != 1 {
		t.Error("found again, and the old tick covers it")
	}
	// The source is started long after a tick on the statement about it.
	r := &reportMachine{ID: "x", Done: true, Check: &AfterCheck{State: checkOK, Settled: []PointMark{{Key: "source", At: time.Unix(1000, 0)}}}}
	c := reportCtx{w: reportWords["en"], z: time.UTC}
	for _, x := range []struct {
		at   int64
		want string
	}{{0, rsSeen}, {900, rsSeen}, {1100, rsBad}} {
		rw := reportRow{Key: "source", K: rsBad}
		if x.at > 0 {
			rw.At = time.Unix(x.at, 0)
		}
		gs := []reportRowGroup{{"", []reportRow{rw}}}
		if c.personSaid(r.Check, gs); gs[0].Rows[0].K != x.want {
			t.Errorf("found at %d, ticked at 1000: %s, want %s", x.at, gs[0].Rows[0].K, x.want)
		}
	}
	// A new cutover begins without any of it.
	m.mu.Lock()
	j.Marks = []PointMark{{Key: "backup"}}
	m.checkBegin(j, checkDriver{}, true)
	if j.Marks != nil || j.Check == nil || len(j.Check.Settled) != 0 || j.Check.Person != nil {
		t.Errorf("a new cutover keeps ticks: %+v %+v", j.Marks, j.Check)
	}
	m.mu.Unlock()
}

// What is left to do is ticked on some of the machines that have it, and shown so. It
// changes no result, and the word on the whole machine covers the line about its address.
func TestReportMarkTodo(t *testing.T) {
	m := pageFixture(t)
	withBitLocker(m, "sql", "app", "rpt", "win", "dc", "arch")
	code, res, body := marksOf(t, m, "", MarksReq{Points: []string{"bitlocker"}, IDs: []string{"app", "win", "sql", "test", "nosuch"}, Note: "on again, key NIGHT-7"})
	if code != 200 || res.Points != 3 || res.Machines != 3 || len(res.Refused) != 2 { // test is not cut over
		t.Fatalf("%d %s", code, body)
	}
	o := openOfPage(t, m, "")
	if p := o.point("bitlocker"); p.Open != 3 || p.Done != 3 || p.names() != "fin-rpt02 fin-ad01 fin-arch01 fin-sql01* fin-app01* fin-old01*" || p.Machines[3].Word {
		t.Errorf("bitlocker: %+v", p)
	}
	if o.Checked != 1 || o.Look != 2 || o.Pending != 3 {
		t.Errorf("a tick on what is left to do changed a result: %+v", o)
	}
	h := reportPageOf(t, m, "tz=0")
	if !strings.Contains(h, "done on 3 of 6 machines · still open: 3 machines: fin-rpt02 · fin-ad01 · fin-arch01") {
		t.Error("the first page does not say on how many it is done")
	}
	if one := reportPageOf(t, m, "job=app&tz=0"); !strings.Contains(one, "on again, key NIGHT-7") {
		t.Error("the machine's page does not show the tick")
	}
	if code, res, body = marksOf(t, m, "", MarksReq{Points: []string{"bitlocker"}, IDs: []string{"sql"}, Undo: true}); code != 200 || res.Points != 1 {
		t.Fatalf("%d %s", code, body)
	}
	if p := openOfPage(t, m, "").point("bitlocker"); p.names() != "fin-sql01 fin-rpt02 fin-ad01 fin-arch01 fin-app01* fin-old01*" {
		t.Errorf("taken back on one machine, and now: %s", p.names())
	}
	// One machine is named: whatever comes after it in the list is not touched.
	if code, res, body = marksOf(t, m, "", MarksReq{Points: []string{ptAll}, IDs: []string{"rpt", "rpt"}}); code != 200 || res.Machines != 1 || len(res.Refused) != 0 {
		t.Errorf("one machine: %d %s", code, body)
	}
	if p := openOfPage(t, m, "").point("bitlocker"); p.names() != "fin-sql01 fin-ad01 fin-arch01 fin-app01* fin-rpt02* fin-old01*" {
		t.Errorf("one machine was named, and now: %s", p.names())
	}
	// Nothing has confirmed that its system is up, nor its address: one look at it, one
	// point. Once the system is known to be up, the address alone is left.
	if o := openOfPage(t, m, "job=win"); o.point("up").Open != 1 || o.point("ip.first").Open != 0 {
		t.Fatalf("win: %+v", o)
	}
	m.mu.Lock()
	m.checkUp(m.Jobs["win"], "the platform reports its guest tools from inside the VM")
	m.mu.Unlock()
	if o := openOfPage(t, m, "job=win"); o.point("up").Open != 0 || o.point("ip.first").Open != 1 {
		t.Errorf("win is up, and its address is not known: %+v", o)
	}
	if code, _, body = marksOf(t, m, "", MarksReq{Points: []string{"ip.first"}, IDs: []string{"win"}}); code != 200 || openOfPage(t, m, "job=win").Open != 0 {
		t.Errorf("its address is ticked by itself: %d %s %+v", code, body, openOfPage(t, m, "job=win"))
	}
	// A person's word on a machine that nothing has confirmed covers its address, too.
	m = pageFixture(t)
	marksOf(t, m, "", MarksReq{Points: []string{"up"}, IDs: []string{"win"}})
	if o := openOfPage(t, m, "job=win"); o.point("up").Done != 1 || o.point("ip.first").Open+o.point("ip.first").Done != 0 {
		t.Errorf("a person looked at the new VM, and its address is still asked for: %+v", o)
	}
}

// Everything at once: with one order nothing is open any more, and the report of the
// machines that are cut over says that all is well. The same way back.
func TestReportMarkAll(t *testing.T) {
	m := pageFixture(t)
	withBitLocker(m, "sql", "arch")
	o := openOfPage(t, m, "done=1")
	if o.Open < 7 {
		t.Fatalf("%+v", o)
	}
	code, res, body := marksOf(t, m, "done=1", MarksReq{Points: []string{ptAll}, Expect: times(o.Open), Note: "looked at with the owners"})
	if code != 200 || res.Points != o.Open || len(res.Refused) != 0 {
		t.Fatalf("%d %s", code, body)
	}
	if a := openOfPage(t, m, "done=1"); a.Open != 0 || a.Done != o.Open || a.Checked != a.Machines {
		t.Errorf("after the order: %+v", a)
	}
	if h := reportPageOf(t, m, "done=1&tz=0"); !strings.Contains(h, `class="verdict ok"`) || strings.Contains(h, `class="need`) || !strings.Contains(h, "looked at with the owners") {
		t.Error("nothing is open, and the report does not say that all is well")
	}
	if code, res, body = marksOf(t, m, "done=1", MarksReq{Points: []string{ptAll}, Expect: times(o.Open), Undo: true}); code != 200 || res.Points != o.Open {
		t.Fatalf("back: %d %s", code, body)
	}
	if a := openOfPage(t, m, "done=1"); a.Open != o.Open || a.Done != 0 || a.Look != o.Look {
		t.Errorf("taken back: %+v, before %+v", a, o)
	}
}

// The old word on a machine (mark-checked) works where no check was made, too.
func TestMarkCheckedWithoutACheck(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs["rpt"]
	if err := m.checkedByPerson(j, "looked"); err != nil || j.Check == nil || j.Check.State != checkOK || !j.Check.ByWord {
		t.Fatalf("%v %+v", err, j.Check)
	}
	if m.checkedByPersonBy(j, "somchai"); j.Check.Person.By != "somchai" {
		t.Errorf("%+v", j.Check.Person)
	}
	if err := m.checkedByPerson(j, ""); err == nil {
		t.Error("marked twice")
	}
	if err := m.checkedByPerson(m.Jobs["gw"], ""); err == nil {
		t.Error("a machine that is not cut over was marked")
	}
}

// Who may: an operator on the machines of its scope, nobody who only reads.
func TestReportMarksScope(t *testing.T) {
	w := newAuditWorld(t)
	w.m.mu.Lock()
	for _, id := range []string{w.jA, w.jB} {
		j := w.m.Jobs[id]
		j.State, j.Passes = "done", []Pass{{Start: time.Now().Add(-time.Hour), Seconds: 60, OK: true, Final: true}}
	}
	w.m.mu.Unlock()
	do := func(tok, method, path, body string) (int, string) {
		return asTok(t, method, w.url+path, tok, body)
	}
	if code, b := do(w.opA, "GET", "/api/migration-report/open", ""); code != 200 || !strings.Contains(b, "app-alpha") || strings.Contains(b, "bravo") {
		t.Fatalf("an operator's points: %d %s", code, b)
	}
	if code, b := do(w.ro, "GET", "/api/migration-report/open", ""); code != 200 || !strings.Contains(b, "app-alpha") || strings.Contains(b, "bravo") {
		t.Fatalf("a reader's points: %d %s", code, b)
	}
	if code, _ := do(w.ro, "POST", "/api/migration-report/marks", `{"points":["up"],"expect":1}`); code != 403 {
		t.Errorf("a read-only account ticked: %d", code)
	}
	if code, b := do(w.opA, "POST", "/api/migration-report/marks", fmt.Sprintf(`{"points":["up"],"ids":[%q,%q],"note":"seen"}`, w.jA, w.jB)); code != 200 || !strings.Contains(b, `"machines":1`) || !strings.Contains(b, w.jB) || strings.Contains(b, "bravo") {
		t.Fatalf("an operator on another's machine: %d %s", code, b)
	}
	w.m.mu.Lock()
	a, b := w.m.Jobs[w.jA], w.m.Jobs[w.jB]
	if a.Check == nil || a.Check.Person == nil || a.Check.Person.By != "opa" || b.Check != nil {
		t.Errorf("%+v %+v", a.Check, b.Check)
	}
	w.m.mu.Unlock()
	if code, _ := do("", "GET", "/api/migration-report/open", ""); code != http.StatusUnauthorized {
		t.Errorf("nobody signed in: %d", code)
	}
}

// A list of what is open has a few words for each point, the same for every machine, and
// what the report says in full stands under them: in both languages, for every point
// that a machine can have, and with the name of what it is about where there is one.
func TestReportPointTitles(t *testing.T) {
	keys := map[string]string{} // a point's key, to the name its title must hold
	for k := range reportWords["en"] {
		if !strings.HasPrefix(k, "pt.") {
			continue
		}
		k = strings.TrimPrefix(k, "pt.")
		if strings.Contains(reportWords["en"]["pt."+k], "%s") {
			name := "Acme, Inc. 100%"
			keys[k+":"+name] = name
			if k == "db" {
				delete(keys, k+":"+name)
				keys["db.repl:"+name], keys["db.galera:"+name] = name, name
			}
			continue
		}
		keys[k] = ""
	}
	if len(keys) < 15 {
		t.Fatalf("%d kinds of points", len(keys))
	}
	for _, lang := range []string{"en", "th"} {
		w := reportWords[lang]
		for k, name := range keys {
			p := reportPoint{Key: k, T: "The whole instruction for this machine.", Many: "The whole instruction.", Sub: "More of it."}
			s, sub := p.title(w)
			if s == "" || s == p.Many || strings.Contains(s, "%!") || strings.Contains(s, "%s") || strings.Contains(s, "EXTRA") || !strings.Contains(s, name) || len([]rune(s)) > 90 {
				t.Errorf("%s, %s: %q", lang, k, s)
			}
			if sub != "The whole instruction. More of it." {
				t.Errorf("%s, %s: under it stands %q", lang, k, sub)
			}
		}
		// What a check found has its own words, and so has a point without a title.
		for _, p := range []reportPoint{{Key: ptLook + "addr", Look: true, T: "Look at its address", Sub: "x"}, {Key: "nosuch", T: "Look what it is used for", Sub: "x"}} {
			if s, sub := p.title(w); s != p.T || sub != "x" {
				t.Errorf("%s, %s: %q, %q", lang, p.Key, s, sub)
			}
		}
	}
	// What machines really have: a point of a follow-up has a title of its own.
	m := pageFixture(t)
	withBitLocker(m, "sql", "app")
	p := openOfPage(t, m, "").point("bitlocker")
	if p.Text != "Turn BitLocker on again" || !strings.HasPrefix(p.Sub, "Turn BitLocker on again") && !strings.Contains(p.Sub, "BitLocker") || p.Sub == p.Text || p.Open != 2 {
		t.Errorf("%+v", p)
	}
}

// The report is shown in the browser on the manager's own address: the browser is told
// that nothing in it runs or is read from anywhere, and that no page may frame it.
func TestReportShownInTheBrowser(t *testing.T) {
	m := pageFixture(t)
	for q, disp := range map[string]string{"job=sql&view=1": "inline; ", "job=sql": "attachment; ", "view=1&full=1": "inline; ", "format=xlsx": "attachment; "} {
		w := httptest.NewRecorder()
		m.hMigrationReport(w, httptest.NewRequest("GET", "/api/migration-report?"+q, nil))
		h := w.Header()
		if w.Code != 200 || !strings.HasPrefix(h.Get("Content-Disposition"), disp) {
			t.Fatalf("%s: %d %s", q, w.Code, h.Get("Content-Disposition"))
		}
		if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "script-src") || !strings.Contains(csp, "frame-ancestors 'none'") ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %v", q, h)
		}
		if b := w.Body.String(); strings.Contains(q, "view") && (strings.Contains(b, "<script") || strings.Contains(b, "http://") || strings.Contains(b, "https://")) {
			t.Errorf("%s: the page holds a script or reads something from elsewhere", q)
		}
	}
	w := httptest.NewRecorder()
	if m.hMigrationReport(w, httptest.NewRequest("GET", "/api/migration-report?format=pdf", nil)); w.Code != 400 || !strings.Contains(w.Body.String(), "format=pdf is not known") {
		t.Errorf("another format: %d %s", w.Code, w.Body)
	}
}

// A new VM that a person has to start, on which something else needs a look (what the role
// of a domain controller needs): each has its own tick. The one of the start said that the
// whole machine is in order, and closed the other one in that person's name.
func TestTickOfTheStartLeavesWhatElseNeedsALook(t *testing.T) {
	const role = ptLook + "role"
	rig := func(start string) *Manager {
		m := pageFixture(t)
		m.mu.Lock()
		j := m.Jobs["dc"]
		if start == ptHand {
			m.Dests["by-hand"] = &Destination{Name: "by-hand", Driver: "manual"}
			j.Destination, j.Detail = "by-hand", "Set it to boot from disk 1, then start it."
			m.checkBegin(j, nil, false)
		} else {
			j.StartDest = false
			m.checkBegin(j, checkDriver{}, false)
		}
		m.mu.Unlock()
		m.verdictNow("dc")
		return m
	}
	// what: which of the two is open, whose word it is done by, and the machine's state.
	what := func(m *Manager, start string) string {
		o, l := openOfPage(t, m, "job=dc"), ""
		for _, k := range []string{role, start} {
			p := o.point(k)
			l += fmt.Sprintf("%s %d/%d", k, p.Open, p.Done)
			if p.Done > 0 {
				l += fmt.Sprintf(" word=%v note=%s", p.Machines[0].Word, p.Machines[0].Note)
			}
			l += ", "
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return l + m.Jobs["dc"].Check.State
	}
	tick := func(m *Manager, undo bool, note string, keys ...string) {
		t.Helper()
		if code, res, body := marksOf(t, m, "", MarksReq{Points: keys, IDs: []string{"dc"}, Note: note, Undo: undo}); code != 200 || res.Machines != 1 {
			t.Errorf("%v: %d %s", keys, code, body)
		}
	}
	for _, start := range []string{ptHand, ptOff} {
		m := rig(start)
		is := func(when, want string) {
			t.Helper()
			if got := what(m, start); got != want {
				t.Errorf("%s:\n got %s\nwant %s", when, got, want)
			}
		}
		is("before", role+" 1/0, "+start+" 1/0, look")
		m.mu.Lock()
		told := logCount(m.Jobs["dc"], "look at the new VM")
		m.mu.Unlock()
		tick(m, false, "runs", start)
		is("the start alone", role+" 1/0, "+start+" 0/1 word=true note=runs, look")
		m.verdictNow("dc") // (worked out again, as after every start of the manager)
		is("and later", role+" 1/0, "+start+" 0/1 word=true note=runs, look")
		m.mu.Lock()
		if j := m.Jobs["dc"]; logCount(j, "look at the new VM") != told || logCount(j, "says that the new VM was started: runs. Until then: ") != 1 || logCount(j, "in order") != 0 || logCount(j, "..") != 0 {
			t.Errorf("the record: %s", strings.Join(j.Log, "\n"))
		} else if strings.Contains(j.Check.Person.Why, "replication") {
			t.Errorf("what is open is not over: %s", j.Check.Person.Why)
		}
		m.mu.Unlock()
		if l := pageLines(t, m, "tz=0&job=dc", "needs a look", "was started", "is in order"); !strings.Contains(l, "One thing needs a look") || !strings.Contains(l, ": the new VM was started. runs") || strings.Contains(l, "is in order") {
			t.Errorf("its page: %s", l)
		}
		tick(m, false, "replicates", role)
		is("then the other", role+" 0/1 word=false note=replicates, "+start+" 0/1 word=true note=runs, checked")
		tick(m, true, "", start)
		is("the start open again", role+" 0/1 word=false note=replicates, "+start+" 1/0, pending")

		m = rig(start)
		if l := pageLines(t, m, "tz=0&job=dc", "needs a look", "need a look"); !strings.Contains(l, "2 things need a look") {
			t.Errorf("its page names two: %s", l)
		}
		tick(m, false, "both", ptAll)
		is("both at once", role+" 0/1 word=false note=both, "+start+" 0/1 word=true note=both, checked")

		// The word on the whole machine, given on its own page, before and after such a tick.
		for _, before := range []bool{false, true} {
			if m = rig(start); before {
				tick(m, false, "runs", start)
			}
			m.mu.Lock()
			err := m.checkedByPerson(m.Jobs["dc"], "all")
			m.mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			m.verdictNow("dc")
			is("the whole machine", role+" 0/1 word=true note=all, "+start+" 0/1 word=true note=all, checked")
		}
	}

	// The same on the report of a machine that is archived.
	m := rig(ptHand)
	c := reportCtx{w: reportWords["en"], z: time.UTC, rec: true}
	m.mu.Lock()
	r := m.reportFacts(m.Jobs["dc"])
	m.mu.Unlock()
	o := marksOrder{r: r, left: []string{"role"}}
	for _, pt := range c.points(r, c.checks(r)) {
		if pt.Key == ptHand {
			o.pts = append(o.pts, pt)
		}
	}
	r.markPoints(o, "runs", "somchai", false, time.Now())
	open := map[string]bool{}
	for _, pt := range c.points(r, c.checks(r)) {
		open[pt.Key] = pt.Mark == nil
	}
	if isOpen, there := open[ptHand]; len(o.pts) != 1 || !open[role] || isOpen || !there {
		t.Errorf("archived: %d ticked, open now: %v", len(o.pts), open)
	}
}
