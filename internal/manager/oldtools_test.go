package manager

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	otReporter  = "[finalize] first start: the new system reports to the manager (https://127.0.0.1:8443) when the new VM can reach it"
	otScheduled = "[finalize] RESULT oldtools=scheduled|VMware Tools|12.3.5.22544099|uninstalled at the first start, after the platform's tools (result in %SystemRoot%\\Temp\\hcimig-oldtools.log)"
)

// oldRig: the cutover rig plus the manager's own listener, so that a
// report goes through POST /api/tools-report as a new VM sends it.
type oldRig struct {
	*checkRig
	url string
}

func newOldRig(t *testing.T) *oldRig {
	t.Helper()
	r := &oldRig{checkRig: newCheckRig(t)}
	srv := httptest.NewServer(r.m.Handler())
	t.Cleanup(srv.Close)
	r.url = srv.URL
	return r
}

// cutWithCode cuts a job over whose adaptation was given a report code, as
// the final copy does, and returns the code.
func (r *oldRig) cutWithCode(t *testing.T, id, log string) (*Job, string) {
	t.Helper()
	o := map[string]string{}
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.source("src-"+id, "192.0.2.30", true, "Windows Server 2019")
	j := r.cut(t, id, log, func(j *Job) { r.m.toolsReportOptions(j, o) })
	return j, o["tools_report_token"]
}

func (r *oldRig) post(code, body string) int {
	req, _ := http.NewRequest("POST", r.url+"/api/tools-report", strings.NewReader(body))
	req.Header.Set("Authorization", "HcimigTools "+code)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func oldRep(job, ev, exit, stage, inst string) string {
	return `{"job":"` + job + `","event":"` + ev + `","try":0,"exit":` + exit + `,"seconds":95,"stage":"` + stage + `","tls":"pinned","tool":"powershell",` +
		`"installer":` + jsonStr(inst) + `,"env":{"system":"windows","os_name":"Windows Server 2019","ps_version":"5.1.17763.5830"},"text":"2026-12-14 10:00:00 hcimig: old tools: msiexec ended with status 0"}`
}

func (r *oldRig) guardFails() int {
	r.m.guard.mu.Lock()
	defer r.m.guard.mu.Unlock()
	n := 0
	for k, f := range r.m.guard.fails {
		if strings.HasPrefix(k, failToolsReport+"|") {
			n += f.n
		}
	}
	return n
}

func (r *oldRig) events(step string) int {
	n := 0
	for _, e := range r.m.tr.Recent(5000) {
		if e.Step == step {
			n++
		}
	}
	return n
}

// The adaptation's result lines are read where the adaptation itself wrote
// them: at the start of one of its own lines, with the exact key. Text of
// a guest that got into the record cannot say one.
func TestOldToolsResultIsReadAtLineStart(t *testing.T) {
	log := strings.Join([]string{
		"[finalize] source: app / x / bios",
		"dracut: [finalize] RESULT oldtools=removed|Forged|1|in a tool's output",
		"[finalize] initramfs: said RESULT oldtools=failed|Forged|2|in the middle of a line",
		"RESULT oldtools=removed|Forged|3|without the mark",
		"[finalize] RESULT oldtoolsx=removed|Forged|4|another key",
		"[finalize] RESULT oldtools=burned|Forged|5|a state that does not exist",
		"[finalize] RESULT oldtools=removed|open-vm-tools|2:12.3.5-3|packages removed with the system's own dpkg: open-vm-tools",
		"[finalize] RESULT oldtools=manual|Nutanix Guest Tools||hcimig does not uninstall it: a | b",
	}, "\n")
	got := oldToolsResult(log)
	if strings.Contains(got, "Forged") {
		t.Fatalf("a forged line was read:\n%s", got)
	}
	ts := oldToolsOf(got, time.Now())
	if len(ts) != 2 || ts[0].Name != "open-vm-tools" || ts[0].State != "removed" || ts[0].Version != "2:12.3.5-3" || ts[0].FirstStart ||
		ts[1].Name != "Nutanix Guest Tools" || ts[1].State != "manual" || ts[1].Why != "hcimig does not uninstall it: a   b" {
		t.Fatalf("read as %+v\nfrom\n%s", ts, got)
	}
	if r := oldToolsResult("[finalize] RESULT oldtools=none\n"); r != "none" || oldToolsOf(r, time.Now()) != nil {
		t.Fatalf("none: %q", r)
	}
	if r := oldToolsResult("[finalize] RESULT virtio=yes\n"); r != "" {
		t.Fatalf("an adaptation that says nothing of old tools: %q", r)
	}
	// Never more than oldToolsMax products, whatever a record says.
	many := strings.Repeat("[finalize] RESULT oldtools=manual|P|1|x\n", 50)
	if n := len(oldToolsOf(oldToolsResult(many), time.Now())); n != oldToolsMax {
		t.Fatalf("%d products kept", n)
	}
	// The reporter's line, the same way.
	if reporterPlaced("x [finalize] first start: the new system reports to the manager (u)\n[finalize] WARN: guest tools: the install reports to the manager (u)") {
		t.Fatal("a reporter line that is not at the start of the adaptation's own line was taken")
	}
	if !reporterPlaced(otReporter) || !reporterPlaced("[finalize] guest tools: the install reports to the manager (https://m:8443) when the new VM can reach it") {
		t.Fatal("the reporter's line is not recognised")
	}
}

// A new system whose adaptation placed a reporter but scheduled no tools
// install (tools switched off, or no tools image): its first-start script
// says "up" with the job's report code. Before, the code was dropped with
// the final copy whenever no tools install was scheduled: the "up" was
// refused with 401 and counted against the new VM's address.
func TestReportCodeStaysWhereAReporterWasPlaced(t *testing.T) {
	r := newOldRig(t)
	up := func(job string) string {
		return `{"job":"` + job + `","event":"up","env":{"system":"windows","os_name":"Windows Server 2019"}}`
	}
	// No reporter in the new system: the code goes, as before.
	j0, code0 := r.cutWithCode(t, "norep", "[finalize] RESULT virtio=yes")
	r.m.mu.Lock()
	gone := j0.ToolsKey == nil
	r.m.mu.Unlock()
	if !gone || code0 == "" {
		t.Fatal("no reporter was placed: the report code must go with the final copy")
	}
	if c := r.post(code0, up(j0.ID)); c != 401 {
		t.Fatalf("a report for a job without a code: %d", c)
	}
	if n := r.guardFails(); n != 1 {
		t.Fatalf("the refused report counts %d times against its address, want 1", n)
	}
	// A reporter was placed, no tools install: the code stays, the "up"
	// is taken, and the address is cleared.
	j1, code1 := r.cutWithCode(t, "rep", "[finalize] RESULT virtio=yes\n"+otReporter)
	r.m.mu.Lock()
	kept := j1.ToolsKey != nil && j1.ToolsKey.Hash == hashToolsCode(code1) && !j1.Passes[len(j1.Passes)-1].Tools
	r.m.mu.Unlock()
	if !kept {
		t.Fatal("a reporter was placed: the report code must stay good, hashed")
	}
	if c := r.post(code1, up(j1.ID)); c != 200 {
		t.Fatalf("the first start's \"up\": %d, want 200", c)
	}
	if n := r.guardFails(); n != 0 {
		t.Fatalf("after a good report the address still has %d failures", n)
	}
	r.m.mu.Lock()
	said := logCount(j1, "reports from its first start that its system is up")
	used := j1.ToolsKey.Used
	r.m.mu.Unlock()
	if said != 1 || used != 1 {
		t.Fatalf("the up report: said %d times, code used %d times", said, used)
	}
	// The code keeps its limits: another job's code is refused.
	if c := r.post(code0, up(j1.ID)); c != 401 {
		t.Fatalf("another code: %d", c)
	}
}

// The platform sees its tools a few seconds after their install, and the
// uninstall of the old platform's tools only starts then: the report code
// must still be good for it, and ends with its last word.
func TestReportCodeWaitsForTheOldTools(t *testing.T) {
	r := newOldRig(t)
	j, code := r.cutWithCode(t, "w7", otScheduled+"\n"+otReporter)
	old := func(ev string) string {
		return `{"job":"` + j.ID + `","event":"` + ev + `","installer":"VMware Tools 12.3.5.22544099","exit":3010,"env":{"system":"windows"}}`
	}
	if c := r.post(code, `{"job":"`+j.ID+`","event":"ok","exit":0,"env":{"system":"windows"}}`); c != 200 {
		t.Fatalf("the install's last report: %d", c)
	}
	r.m.mu.Lock()
	now := time.Now()
	j.Tools, j.ToolsSince = "waiting", &now
	r.m.toolsAnswer(j, true, nil)
	tools := j.Tools
	r.m.mu.Unlock()
	if tools != "running" {
		t.Fatalf("tools: %q, want running", tools)
	}
	for _, ev := range []string{"old-start", "old-ok"} {
		if c := r.post(code, old(ev)); c != 200 {
			t.Fatalf("%s after the platform saw its tools: %d, want 200", ev, c)
		}
	}
	r.m.mu.Lock()
	state, ended := j.OldTools[0].State, j.ToolsKey == nil
	r.m.mu.Unlock()
	if state != "removed" || !ended {
		t.Fatalf("after the last word: state %q, code ended: %v", state, ended)
	}
	if c := r.post(code, old("old-ok")); c != 401 {
		t.Fatalf("the code after everything was reported: %d, want 401", c)
	}
}

// A scheduled uninstall reports from the first start: its line changes,
// the trail gets an event, and nothing else of the job moves.
func TestOldToolsFirstStartReports(t *testing.T) {
	r := newOldRig(t)
	j, code := r.cutWithCode(t, "w2019", otScheduled+"\n"+otReporter)
	type snap struct {
		state, tools, detail string
		rep                  *ToolsReport
		ot                   []OldTool
		since                bool
		check                string
	}
	look := func() snap {
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		return snap{j.State, j.Tools, j.Detail, j.ToolsReport, append([]OldTool(nil), j.OldTools...), j.OldToolsSince != nil, j.Check.State}
	}
	s := look()
	if len(s.ot) != 1 || s.ot[0].State != "scheduled" || s.ot[0].Name != "VMware Tools" || s.ot[0].Version != "12.3.5.22544099" || !s.ot[0].FirstStart || !s.since {
		t.Fatalf("after the cutover: %+v (waiting: %v)", s.ot, s.since)
	}
	if !strings.Contains(s.detail, "; old platform tools: VMware Tools 12.3.5.22544099 is uninstalled at the first start") {
		t.Fatalf("the job's line: %s", s.detail)
	}
	before := s
	if c := r.post(code, oldRep(j.ID, "old-start", "null", "na", "VMware Tools 12.3.5.22544099")); c != 200 {
		t.Fatalf("old-start: %d", c)
	}
	s = look()
	if s.ot[0].State != "removing" || !strings.Contains(s.detail, "VMware Tools 12.3.5.22544099 is being uninstalled in the new VM") || strings.Contains(s.detail, "is uninstalled at the first start") {
		t.Fatalf("after old-start: %+v / %s", s.ot[0], s.detail)
	}
	if c := r.post(code, oldRep(j.ID, "old-ok", "3010", "edited,restart", "VMware Tools 12.3.5.22544099")); c != 200 {
		t.Fatalf("old-ok: %d", c)
	}
	s = look()
	o := s.ot[0]
	if psVersion("5.1; rm") != "" || psVersion("2.0") != "2.0" {
		t.Error("a PowerShell version is kept only when it is digits and dots")
	}
	if o.PS != "5.1.17763.5830" {
		t.Errorf("the PowerShell the uninstall ran under is kept for the record: %q", o.PS)
	}
	if o.State != "removed" || o.Exit == nil || *o.Exit != 3010 || o.Seconds == nil || *o.Seconds != 95 || o.Method != "edited" || !o.Restart || o.NetChanged ||
		!strings.Contains(o.Why, "the cached installer was changed first") || !strings.Contains(o.Why, "complete at the next restart of Windows") {
		t.Fatalf("after old-ok: %+v", o)
	}
	if strings.Contains(s.detail, "old platform tools") || s.since {
		t.Fatalf("a removal that worked leaves nothing on the job's line and ends the wait: %s (waiting %v)", s.detail, s.since)
	}
	// Nothing else of the job moved.
	if s.state != before.state || s.tools != before.tools || s.rep != before.rep || s.check != before.check {
		t.Fatalf("an old-tools report moved the job: state %q>%q tools %q>%q report %v>%v check %q>%q", before.state, s.state, before.tools, s.tools, before.rep, s.rep, before.check, s.check)
	}
	if r.events("oldtools.start") != 1 || r.events("oldtools.removed") != 1 {
		t.Fatalf("trail: %d start, %d removed", r.events("oldtools.start"), r.events("oldtools.removed"))
	}
	// A start that arrives after the end changes nothing.
	r.post(code, oldRep(j.ID, "old-start", "null", "na", "VMware Tools 12.3.5.22544099"))
	if s = look(); s.ot[0].State != "removed" || r.events("oldtools.start") != 1 {
		t.Fatalf("a late start: %+v", s.ot[0])
	}
	// The report and its to-do: removed is no work for anybody.
	r.m.mu.Lock()
	rm := r.m.reportOf(j)
	r.m.mu.Unlock()
	todo := strings.Join(rm.todo(reportWords["en"]), "\n")
	if strings.Contains(todo, "VMware Tools") || strings.Contains(todo, "old platform") {
		t.Fatalf("a removed product is still in the to-do:\n%s", todo)
	}
	if v := reportViewOf(rm, reportWords["en"]); v.OldToolsText != "VMware Tools 12.3.5.22544099: removed (complete at the next restart of Windows)" {
		t.Fatalf("the report's line: %q", v.OldToolsText)
	}
	if c := oldToolsCell(rm); c != "VMware Tools 12.3.5.22544099: removed" {
		t.Fatalf("the CSV cell: %q", c)
	}
}

// What the uninstall can say besides "removed", and what each makes of the
// report's to-do.
func TestOldToolsOutcomes(t *testing.T) {
	r := newOldRig(t)
	cases := []struct {
		id, ev, exit, stage string
		state, why, todo    string
		level               string
	}{
		{"fail", "old-failed", "1603", "edited,msi", "failed", "did not remove it (status 1603, 95 s)", "is still installed in the new VM: its uninstall failed", "oldtools.failed"},
		{"busy", "old-left", "null", "in-use", "kept", "works with a VMware driver", "", "oldtools.left"},
		{"onvm", "old-left", "null", "on-vmware", "kept", "runs on VMware", "", "oldtools.left"},
		{"net", "old-ok", "0", "edited,net-changed", "removed", "Look at the network of the new VM", "an IP address was no longer on its network card", "oldtools.removed"},
		{"boot", "old-failed", "null", "restarted", "failed", "Windows restarted while its uninstall ran", "is still installed in the new VM", "oldtools.failed"},
		{"held", "old-failed", "null", "locked", "failed", "held the cached installer open", "is still installed in the new VM", "oldtools.failed"},
		{"odd", "old-failed", "99999999", "<script>,../x,msi", "failed", "did not remove it (95 s)", "is still installed in the new VM", "oldtools.failed"},
	}
	for _, c := range cases {
		j, code := r.cutWithCode(t, c.id, otScheduled+"\n"+otReporter)
		n := r.events(c.level)
		if got := r.post(code, oldRep(j.ID, c.ev, c.exit, c.stage, "VMware Tools 12.3.5.22544099")); got != 200 {
			t.Fatalf("%s: %d", c.id, got)
		}
		r.m.mu.Lock()
		o := j.OldTools[0]
		state := j.State
		todo := strings.Join(r.m.reportOf(j).todo(reportWords["en"]), "\n")
		th := strings.Join(r.m.reportOf(j).todo(reportWords["th"]), "\n")
		r.m.mu.Unlock()
		if o.State != c.state || !strings.Contains(o.Why, c.why) || state != "done" {
			t.Errorf("%s: %+v (job %s)", c.id, o, state)
		}
		if strings.ContainsAny(o.Why+o.Method, "<>") {
			t.Errorf("%s: text of the report got into the line: %+v", c.id, o)
		}
		if c.todo == "" && strings.Contains(todo, "VMware Tools") {
			t.Errorf("%s: left on purpose is no to-do:\n%s", c.id, todo)
		}
		if c.todo != "" && (!strings.Contains(todo, c.todo) || !strings.Contains(th, "VMware Tools 12.3.5.22544099")) {
			t.Errorf("%s: to-do\n%s\n%s", c.id, todo, th)
		}
		if strings.Contains(todo, "Windows: uninstall the old platform's guest tools") {
			t.Errorf("%s: the to-do from before the adaptation knew is still there:\n%s", c.id, todo)
		}
		if r.events(c.level) != n+1 {
			t.Errorf("%s: no %s event", c.id, c.level)
		}
	}
}

// What the report code cannot do with these events.
func TestOldToolsReportsCannotDoMore(t *testing.T) {
	r := newOldRig(t)
	// A job whose adaptation scheduled nothing: a report changes nothing.
	j, code := r.cutWithCode(t, "none", "[finalize] RESULT oldtools=none\n"+otReporter)
	if c := r.post(code, oldRep(j.ID, "old-ok", "0", "edited", "VMware Tools 1")); c != 200 {
		t.Fatalf("%d", c)
	}
	r.m.mu.Lock()
	n, d := len(j.OldTools), j.Detail
	r.m.mu.Unlock()
	if n != 0 || strings.Contains(d, "old platform tools") || r.events("oldtools.removed") != 0 {
		t.Fatalf("a report made a product up: %d %s", n, d)
	}
	// A product hcimig does not uninstall keeps its line whatever is sent,
	// and so does one with another name.
	j2, code2 := r.cutWithCode(t, "manual", "[finalize] RESULT oldtools=manual|Nutanix Guest Tools|2.1.5|hcimig does not uninstall it\n"+otScheduled+"\n"+otReporter)
	for _, inst := range []string{"Nutanix Guest Tools 2.1.5", "VMware Tools Extra 9", "", strings.Repeat("V", 5000)} {
		r.post(code2, oldRep(j2.ID, "old-ok", "0", "plain", inst))
	}
	r.m.mu.Lock()
	a, b := j2.OldTools[0], j2.OldTools[1]
	r.m.mu.Unlock()
	if a.State != "manual" || b.State != "scheduled" {
		t.Fatalf("reports about other products changed lines: %+v %+v", a, b)
	}
	// A wrong code: refused, counted, and no event per request.
	ev := r.events("tools.report-refused")
	for i := 0; i < 4; i++ {
		if c := r.post(strings.Repeat("0", 40), oldRep(j2.ID, "old-ok", "0", "plain", "VMware Tools 12")); c != 401 {
			t.Fatalf("wrong code: %d", c)
		}
	}
	r.m.mu.Lock()
	b = j2.OldTools[1]
	r.m.mu.Unlock()
	if b.State != "scheduled" || r.guardFails() != 4 || r.events("tools.report-refused")-ev > 1 {
		t.Fatalf("wrong code: line %+v, %d failures counted, %d events", b, r.guardFails(), r.events("tools.report-refused")-ev)
	}
	// The code is good for a fixed number of reports, old-tools ones too.
	r.m.mu.Lock()
	j2.ToolsKey.Used = toolsReportMax
	r.m.mu.Unlock()
	if c := r.post(code2, oldRep(j2.ID, "old-ok", "0", "plain", "VMware Tools 12.3.5.22544099")); c != http.StatusGone {
		t.Fatalf("a used-up code: %d", c)
	}
}

// No report: after oldToolsWait the line says so, once, and a report that
// comes later still counts.
func TestOldToolsNotReported(t *testing.T) {
	r := newOldRig(t)
	j, code := r.cutWithCode(t, "quiet", otScheduled+"\n"+otReporter)
	r.m.mu.Lock()
	r.m.oldToolsTick()
	early := j.OldTools[0].State
	past := time.Now().Add(-oldToolsWait - time.Minute)
	j.OldToolsSince = &past
	// A machine that is no longer cut over (it went back) is not judged.
	j.State = "failed"
	r.m.oldToolsTick()
	if j.OldTools[0].State != "scheduled" {
		t.Errorf("a machine that is not cut over was judged: %+v", j.OldTools[0])
	}
	j.State = "done"
	r.m.oldToolsTick()
	r.m.oldToolsTick()
	o, d := j.OldTools[0], j.Detail
	todo := strings.Join(r.m.reportOf(j).todo(reportWords["en"]), "\n")
	said := logCount(j, "no report came from the new VM")
	r.m.mu.Unlock()
	if early != "scheduled" {
		t.Fatalf("before the wait is over: %s", early)
	}
	if o.State != "not-reported" || !strings.Contains(o.Why, "hcimig-oldtools.log") || said != 1 || !strings.Contains(d, "the new VM has not said whether it was uninstalled") ||
		!strings.Contains(todo, "no report came back. Look in the new VM") {
		t.Fatalf("not reported: %+v\n%s\n%s (said %d times)", o, d, todo, said)
	}
	if c := r.post(code, oldRep(j.ID, "old-ok", "0", "plain", "VMware Tools 12.3.5.22544099")); c != 200 {
		t.Fatalf("%d", c)
	}
	r.m.mu.Lock()
	o, d = j.OldTools[0], j.Detail
	r.m.mu.Unlock()
	if o.State != "removed" || strings.Contains(d, "old platform tools") {
		t.Fatalf("a late report: %+v / %s", o, d)
	}
}

// What the adaptation itself settled, in the report; and a system whose
// adaptation said nothing keeps the line from before.
func TestOldToolsInTheReport(t *testing.T) {
	r := newOldRig(t)
	todoOf := func(id, log string) (string, string, string) {
		j, _ := r.cutWithCode(t, id, log)
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		rm := r.m.reportOf(j)
		return strings.Join(rm.todo(reportWords["en"]), "\n"), reportViewOf(rm, reportWords["en"]).OldToolsText, oldToolsCell(rm)
	}
	todo, text, cell := todoOf("older", "[finalize] RESULT virtio=yes")
	if !strings.Contains(todo, "Windows: uninstall the old platform's guest tools") || text != "" || cell != "" {
		t.Errorf("an adaptation that did not say: %q %q\n%s", text, cell, todo)
	}
	todo, text, cell = todoOf("clean", "[finalize] RESULT oldtools=none")
	if strings.Contains(todo, "old platform") || text != "none found" || cell != "none" {
		t.Errorf("none found: %q %q\n%s", text, cell, todo)
	}
	todo, text, _ = todoOf("ntx", "[finalize] RESULT oldtools=manual|Nutanix Guest Tools|2.1.5|hcimig does not uninstall it")
	if !strings.Contains(todo, `keep "Nutanix VirtIO" and "Nutanix VM Mobility"`) || text != "Nutanix Guest Tools 2.1.5: still installed: hcimig does not uninstall it" {
		t.Errorf("Nutanix Guest Tools: %q\n%s", text, todo)
	}
	todo, text, cell = todoOf("off", "[finalize] RESULT oldtools=off|VMware Tools|12.3.5|switched off, in Settings or for this migration")
	if !strings.Contains(todo, "VMware Tools 12.3.5 stays in the new VM, because its removal was switched off") || cell != "VMware Tools 12.3.5: off" {
		t.Errorf("switched off: %q %q\n%s", text, cell, todo)
	}
	todo, text, _ = todoOf("lin", "[finalize] RESULT oldtools=removed|open-vm-tools|2:12.3.5-3|packages removed\n[finalize] RESULT oldtools=kept|Linux Integration Services (Hyper-V)|4.3|another installed package needs it")
	if strings.Contains(todo, "open-vm-tools") || strings.Contains(todo, "Integration") || text != "open-vm-tools 2:12.3.5-3: removed; Linux Integration Services (Hyper-V) 4.3: left installed on purpose" {
		t.Errorf("settled by the adaptation: %q\n%s", text, todo)
	}
	for _, lang := range []string{"en", "th"} {
		for _, k := range []string{"oldtools", "ot.none", "ot.scheduled", "ot.removing", "ot.removed", "ot.removed.restart", "ot.kept", "ot.manual", "ot.failed", "ot.off", "ot.not-reported",
			"do.oldtools.failed", "do.oldtools.manual", "do.oldtools.nutanix", "do.oldtools.unknown", "do.oldtools.pending", "do.oldtools.off", "do.oldtools.net"} {
			if reportWords[lang][k] == "" {
				t.Errorf("no words for %s in %s", k, lang)
			}
		}
	}
	// The per-system results carry it without a name of the machine.
	r.m.mu.Lock()
	line := string(r.m.osResultsJSONL(map[string]bool{"lin": true}))
	r.m.mu.Unlock()
	if !strings.Contains(line, `"old_tools":[{"name":"open-vm-tools","version":"2:12.3.5-3","state":"removed"`) {
		t.Errorf("os-results: %s", line)
	}
}

// The switch: in Settings, and for one migration.
func TestRemoveOldToolsSwitch(t *testing.T) {
	r := newOldRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := &Job{ID: "sw", Name: "sw", Destination: "d", Params: map[string]string{}}
	opts := func() map[string]string {
		o := map[string]string{}
		m.adaptOptions(j, nil, nil, o, true)
		return o
	}
	if v, set := opts()["remove_old_tools"]; set {
		t.Fatalf("by default the adaptation is not told to leave them: %q", v)
	}
	j.Params["remove_old_tools"] = "off"
	if opts()["remove_old_tools"] != "0" {
		t.Fatal("switched off for this migration: the adaptation must be told")
	}
	j.Params = map[string]string{}
	m.Options.NoRemoveOldTools = true
	if opts()["remove_old_tools"] != "0" {
		t.Fatal("switched off in Settings: the adaptation must be told")
	}
	m.Options.NoRemoveOldTools = false
	if err := checkJobParams(map[string]string{"remove_old_tools": "off"}); err != nil {
		t.Fatal(err)
	}
	if err := checkJobParams(map[string]string{"remove_old_tools": "0"}); err == nil || !strings.Contains(err.Error(), "never of the source") {
		t.Fatalf("a value that is not off or on: %v", err)
	}
}
