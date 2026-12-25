package manager

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// toolsWorld: a manager with two cut-over jobs, each with a tools report
// code issued as the final pass would issue it.
type toolsWorld struct {
	m          *Manager
	url        string
	j1, j2     *Job
	code1      string
	code2      string
	opts1      map[string]string
	httpClient *http.Client
}

func newToolsWorld(t *testing.T) *toolsWorld {
	t.Helper()
	m, srv := testManager(t)
	if err := m.Prepare(); err != nil { // the certificate: its pins go to the guest
		t.Fatal(err)
	}
	w := &toolsWorld{m: m, url: srv.URL, httpClient: &http.Client{Timeout: 5 * time.Second}}
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m, "n1", "app-one", &Origin{Site: "local", Connection: "vc", Platform: "vsphere"})
	mapNode(m, "n2", "app-two", &Origin{Site: "local", Connection: "vc", Platform: "vsphere"})
	m.mu.Unlock()
	var err error
	if w.j1, err = m.CreateJob(&Job{SourceNode: "n1", Destination: "d"}); err != nil {
		t.Fatal(err)
	}
	if w.j2, err = m.CreateJob(&Job{SourceNode: "n2", Destination: "d"}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	w.opts1, w.code1 = map[string]string{}, ""
	m.toolsReportOptions(w.j1, w.opts1)
	w.code1 = w.opts1["tools_report_token"]
	o2 := map[string]string{}
	m.toolsReportOptions(w.j2, o2)
	w.code2 = o2["tools_report_token"]
	now := time.Now().Add(-90 * time.Second)
	w.j1.ToolsSince, w.j1.Tools, w.j1.VM = &now, "waiting", &dest.VM{ID: "1", Name: "app-one"}
	w.j1.Passes = []Pass{{Start: now, Final: true, OK: true, Finalized: true, Tools: true, Virtio: true,
		Finalize: "[finalize] source: app-one / x / bios\n[finalize] RESULT os=linux|rocky|9.6|Rocky Linux 9.6 (Blue Onyx)\n[finalize] RESULT initramfs=dracut ok\n[finalize] WARN: fstab: cannot find /dev/sdb1 on 192.0.2.44 for app-one\n[finalize] RESULT virtio=yes (the guest can start from a VirtIO disk)\n[finalize] RESULT tools=scheduled\n[finalize] RESULT warnings=1"}}
	m.mu.Unlock()
	return w
}

func (w *toolsWorld) post(code, body string) (int, string) {
	req, _ := http.NewRequest("POST", w.url+"/api/tools-report", strings.NewReader(body))
	if code != "" {
		req.Header.Set("Authorization", "HcimigTools "+code)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.httpClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func report(job, ev string, try int, exit string, text string) string {
	return `{"job":"` + job + `","event":"` + ev + `","try":` + itoa(try) + `,"exit":` + exit + `,"seconds":42,"stage":"initramfs","wrapper":"left-for-a-run-by-hand","tls":"pinned","tool":"curl",` +
		`"installer":"VMOptimizationToolsLinux.tar.gz md5 0123456789ab","unknown_field":{"x":1},` +
		`"env":{"system":"linux","os_id":"rocky","os_version":"9.6","os_name":"Rocky Linux 9.6","kernel":"5.14.0-570.el9.x86_64","arch":"x86_64","init":"systemd","packages":"rpm","selinux":"enforcing","apparmor":"off","firmware":"uefi","root_bus":"virtio-blk","initramfs":"dracut","bogus":"dropped"},` +
		`"text":` + jsonStr(text) + `}`
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }
func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// A migrated Windows says with its tools report what its first-start
// script found after it gave the cards their fixed settings: the job's
// line stops saying only what was scheduled (on the lab it went on saying
// "given back by themselves" beside a log that said FAILED), and a "not
// all set" is a warning in the record.
func TestToolsReportCarriesTheNetworkResult(t *testing.T) {
	w := newToolsWorld(t)
	w.m.mu.Lock()
	w.j1.Detail = "the new VM boots from its own disk (VirtIO disk); " + netScheduled + "Ethernet: 192.0.2.10/24 gw 192.0.2.1), result in %SystemRoot%\\Temp\\hcimig-net.log"
	w.m.mu.Unlock()
	with := func(ev, nw string) string {
		return strings.Replace(report(w.j1.ID, ev, 1, "null", ""), `"env":{`, `"env":{"network":`+jsonStr(nw)+`,`, 1)
	}
	look := func() (string, string) {
		w.m.mu.Lock()
		defer w.m.mu.Unlock()
		return w.j1.Detail, strings.Join(w.j1.Log, "\n")
	}
	bad := "not all set: 1 of 2 card(s) have their settings, see above"
	if code, b := w.post(w.code1, with("start", bad)); code != 200 {
		t.Fatalf("start: %d %s", code, b)
	}
	d, lg := look()
	if !strings.Contains(d, netBadSaid+"Ethernet: 192.0.2.10/24") || strings.Contains(d, netScheduled) || !strings.Contains(lg, "look at the fixed IP settings on the new VM") || !strings.Contains(lg, bad) {
		t.Fatalf("a first start that says not all set:\n%s\n%s", d, lg)
	}
	// The same words again change nothing and are not said twice.
	w.post(w.code1, with("try", bad))
	if _, lg2 := look(); strings.Count(lg2, "look at the fixed IP settings on the new VM") != 1 {
		t.Fatalf("said %d times", strings.Count(lg2, "look at the fixed IP settings on the new VM"))
	}
	good := "set: 2 of 2 card(s) have their fixed settings"
	if code, b := w.post(w.code1, with("ok", good)); code != 200 {
		t.Fatalf("ok: %d %s", code, b)
	}
	d, lg = look()
	if !strings.Contains(d, netSetSaid+"Ethernet: 192.0.2.10/24") || strings.Contains(d, netBadSaid) || !strings.Contains(lg, "the new system reports from its first start: "+good) {
		t.Fatalf("a first start that says set:\n%s\n%s", d, lg)
	}
	w.m.mu.Lock()
	kept := w.j1.ToolsReport.Env["network"]
	w.m.mu.Unlock()
	if kept != good {
		t.Fatalf("env.network kept as %q", kept)
	}
}

// The options the final pass hands the adaptation, and a good report.
func TestToolsReportHappyPath(t *testing.T) {
	w := newToolsWorld(t)
	o := w.opts1
	if len(w.code1) != 40 || o["tools_report_job"] != w.j1.ID || !strings.HasPrefix(o["tools_report_url"], "https://127.0.0.1:8443") ||
		!strings.HasPrefix(o["tools_report_pin"], "sha256//") || o["tools_report_fp"] == "" {
		t.Fatalf("options: %v", o)
	}
	if w.j1.ToolsKey == nil || w.j1.ToolsKey.Hash == w.code1 || w.j1.ToolsKey.Hash != hashToolsCode(w.code1) || !w.j1.ToolsKey.Expires.After(time.Now().Add(6*24*time.Hour)) {
		t.Fatalf("the code must be kept hashed, with a week to go: %+v", w.j1.ToolsKey)
	}
	if code, b := w.post(w.code1, report(w.j1.ID, "start", 1, "null", "")); code != 200 {
		t.Fatalf("start: %d %s", code, b)
	}
	if code, b := w.post(w.code1, report(w.j1.ID, "gave-up", 3, "3", "unpacking\ndracut: FAILED\x01 to build initramfs")); code != 200 {
		t.Fatalf("gave-up: %d %s", code, b)
	}
	w.m.mu.Lock()
	rp := w.j1.ToolsReport
	detail := w.j1.Detail
	w.m.mu.Unlock()
	if rp == nil || rp.Event != "gave-up" || rp.Try != 3 || rp.Exit == nil || *rp.Exit != 3 || rp.Reports != 2 || rp.OS != "Rocky Linux 9.6" ||
		rp.Kernel != "5.14.0-570.el9.x86_64" || rp.Stage != "initramfs" || rp.Env["selinux"] != "enforcing" || rp.Env["bogus"] != "" ||
		rp.AfterStart == nil || *rp.AfterStart < 80 || strings.Contains(rp.Text, "\x01") || !strings.Contains(rp.Text, "dracut: FAILED to build") {
		t.Fatalf("report: %+v", rp)
	}
	if !strings.Contains(detail, "guest tools: their install failed in the new VM") {
		t.Fatalf("detail: %q", detail)
	}
	// The API shows tools_report and never the code's hash.
	_, st := get(t, w.url+"/api/state", map[string]string{"Authorization": "Bearer " + w.m.Admin})
	if !strings.Contains(st, `"tools_report":{`) || strings.Contains(st, hashToolsCode(w.code1)) || strings.Contains(st, w.code1) || strings.Contains(st, "tools_key") {
		t.Fatalf("state: tools_report missing or the code's hash shown")
	}
	// The trail and the bundle carry the events and the one-line summary.
	resp, b := get(t, w.url+"/api/jobs/"+w.j1.ID+"/bundle", map[string]string{"Authorization": "Bearer " + w.m.Admin, "X-Hcimig": "1"})
	if resp.StatusCode != 200 {
		t.Fatalf("bundle: %d", resp.StatusCode)
	}
	txt := untarText([]byte(b))
	for _, want := range []string{"tools.gave-up", "tools.install", "dracut: FAILED to build", "== hcimig-", "/os-results.jsonl"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("bundle lacks %q", want)
		}
	}
	if strings.Contains(txt, w.code1) || strings.Contains(txt, hashToolsCode(w.code1)) {
		t.Fatal("the bundle carries the code or its hash")
	}
	line := ""
	for _, l := range strings.Split(txt[strings.Index(txt, "/os-results.jsonl"):], "\n")[1:] {
		if strings.HasPrefix(l, "{") {
			line = l
			break
		}
	}
	var r osResult
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		t.Fatalf("os-results line %q: %v", line, err)
	}
	if r.Kind != "migration" || r.Job != w.j1.ID || r.Source["route"] != "vsphere" || r.Source["platform"] != "vmware" || r.OS["name"] != "Debian GNU/Linux 12" ||
		r.Adapt == nil || r.Adapt.OSID != "rocky" || r.Adapt.OSVersion != "9.6" || r.Adapt.Initramfs != "dracut ok" || r.Adapt.Virtio == nil || !*r.Adapt.Virtio ||
		r.Adapt.Warnings != 1 || len(r.Adapt.Warn) != 1 || r.Tools == nil || r.Tools.Result != "gave-up" || r.Tools.Tries != 3 || r.Tools.Exit == nil || *r.Tools.Exit != 3 ||
		r.Tools.FirstReportAfter == nil || r.Tools.Env["kernel"] == "" {
		t.Fatalf("os-results: %s", line)
	}
	for _, leak := range []string{"app-one", "192.0.2.44"} {
		if strings.Contains(line, leak) {
			t.Fatalf("os-results names %q: %s", leak, line)
		}
	}
	// The manager's own bundle has the same line.
	resp, b = get(t, w.url+"/api/bundle", map[string]string{"Authorization": "Bearer " + w.m.Admin, "X-Hcimig": "1"})
	if resp.StatusCode != 200 || !strings.Contains(untarText([]byte(b)), `"kind":"migration","job":"`+w.j1.ID+`"`) {
		t.Fatalf("manager bundle: %d", resp.StatusCode)
	}
}

// Wrong, another job's, expired, used-up codes; deleted jobs; size.
func TestToolsReportRefusals(t *testing.T) {
	w := newToolsWorld(t)
	ok := report(w.j1.ID, "try", 1, "null", "")
	cases := []struct {
		name, code, body string
		want             int
	}{
		{"no code", "", ok, 401},
		{"wrong code", strings.Repeat("0", 40), ok, 401},
		{"another job's code", w.code2, ok, 401},
		{"unknown job", w.code1, report("nosuchjob", "try", 1, "null", ""), 401},
		{"not JSON", w.code1, "hello", 400},
		{"too large", w.code1, report(w.j1.ID, "failed", 1, "1", strings.Repeat("x", 17<<10)), 413},
	}
	for _, c := range cases {
		if code, b := w.post(c.code, c.body); code != c.want {
			t.Fatalf("%s: %d %s (want %d)", c.name, code, b, c.want)
		}
	}
	w.m.mu.Lock()
	if w.j1.ToolsReport != nil || w.j2.ToolsReport != nil {
		t.Fatal("a refused report was recorded")
	}
	w.m.guard.ok(failToolsReport, "127.0.0.1")
	w.j1.ToolsKey.Expires = time.Now().Add(-time.Minute)
	w.m.mu.Unlock()
	if code, _ := w.post(w.code1, ok); code != 410 {
		t.Fatalf("expired: %d", code)
	}
	w.m.mu.Lock()
	w.j1.ToolsKey.Expires = time.Now().Add(time.Hour)
	w.j1.ToolsKey.Used = toolsReportMax - 1
	w.m.mu.Unlock()
	if code, _ := w.post(w.code1, ok); code != 200 {
		t.Fatalf("the last allowed report: %d", code)
	}
	if code, _ := w.post(w.code1, ok); code != 410 {
		t.Fatalf("used up: %d", code)
	}
	// A deleted job: its code goes with it.
	w.m.mu.Lock()
	delete(w.m.Jobs, w.j2.ID)
	w.m.mu.Unlock()
	if code, _ := w.post(w.code2, report(w.j2.ID, "try", 1, "null", "")); code != 401 {
		t.Fatalf("deleted job: %d", code)
	}
	// The code opens nothing else: not the admin API, not the node API.
	for _, p := range []string{"/api/state", "/api/jobs/" + w.j1.ID, "/api/jobs/" + w.j1.ID + "/bundle"} {
		for _, h := range []string{"Bearer " + w.code1, "HcimigTools " + w.code1} {
			r, _ := get(t, w.url+p, map[string]string{"Authorization": h, "X-Hcimig": "1"})
			if r.StatusCode != 401 {
				t.Fatalf("%s with the tools code (%s): %d", p, h[:6], r.StatusCode)
			}
		}
	}
	if code, _ := nodeCall(t, w.url, "/api/node/poll", w.j1.ID, w.code1, "", `{}`); code == 200 {
		t.Fatal("the tools code is taken as a node secret")
	}
	if code, _ := nodeCall(t, w.url, "/api/node/register", "", "", w.code1, `{"kind":"agent","name":"x","version":"x"}`); code == 200 {
		t.Fatal("the tools code is taken as an enrolment code")
	}
}

// Text from the guest is masked like every log: a password the installer
// printed does not reach the trail, the job or the bundle.
func TestToolsReportRedaction(t *testing.T) {
	w := newToolsWorld(t)
	secret := "S3cr3t-P4ssw0rd-xyz"
	body := report(w.j1.ID, "failed", 1, "2", "connecting with password="+secret+"\nfailed")
	if code, b := w.post(w.code1, body); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	w.m.mu.Lock()
	txt := w.j1.ToolsReport.Text
	w.m.mu.Unlock()
	if strings.Contains(txt, secret) || !strings.Contains(txt, "failed") {
		t.Fatalf("text: %q", txt)
	}
	_, b := get(t, w.url+"/api/jobs/"+w.j1.ID+"/bundle", map[string]string{"Authorization": "Bearer " + w.m.Admin, "X-Hcimig": "1"})
	if strings.Contains(untarText([]byte(b)), secret) {
		t.Fatal("the bundle carries the password from the guest's output")
	}
}

// Failed codes from one address lock it out, as on the other endpoints
// that need no sign-in.
func TestToolsReportRateLimit(t *testing.T) {
	w := newToolsWorld(t)
	codes := []int{}
	for i := 0; i < 8; i++ {
		c, _ := w.post(strings.Repeat("1", 40), report(w.j1.ID, "try", 1, "null", ""))
		codes = append(codes, c)
	}
	if codes[0] != 401 || codes[7] != 429 {
		t.Fatalf("codes: %v", codes)
	}
	// Even the right code waits out the lockout.
	if c, _ := w.post(w.code1, report(w.j1.ID, "try", 1, "null", "")); c != 429 {
		t.Fatalf("right code while locked out: %d", c)
	}
}

// The public listener (machines at other sites) takes reports too.
func TestToolsReportOnPublicListener(t *testing.T) {
	w := newToolsWorld(t)
	srv := httptest.NewServer(w.m.PublicHandler())
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/api/tools-report", bytes.NewBufferString(report(w.j1.ID, "ok", 1, "0", "done")))
	req.Header.Set("Authorization", "HcimigTools "+w.code1)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("public listener: %d", resp.StatusCode)
	}
}

// No report and no word from the platform: the hint names the log in the
// guest. A final pass that scheduled no tools takes the code back.
func TestToolsNoReportHint(t *testing.T) {
	w := newToolsWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	long := time.Now().Add(-2 * toolsWait)
	w.j1.ToolsSince, w.j1.ToolsLog = &long, m.toolsLogOf(w.j1)
	m.toolsAnswer(w.j1, false, nil)
	if !strings.Contains(w.j1.Detail, "no report from the new VM either") || !strings.Contains(w.j1.Detail, "/var/log/hcimig-vmtools.log") {
		t.Fatalf("detail: %q", w.j1.Detail)
	}
	// Guest tools switched off: the code is still issued, because the new
	// system's first start reports "I am up" with it (the check after the
	// cutover); nothing of a tools install is asked for.
	j := w.j2
	o := map[string]string{"guest_tools": "0"}
	m.toolsReportOptions(j, o)
	if j.ToolsKey == nil || o["tools_report_token"] == "" || o["tools_report_url"] == "" || o["guest_tools"] != "0" {
		t.Fatalf("tools off: %v %v", j.ToolsKey, o)
	}
}

// The report's "left to do": tools that the install inside the new VM
// reported as installed are not listed for a person to install, also where
// the platform has not said (or cannot say) that they run.
func TestReportToolsInstalledByOwnReport(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	j := &Job{ID: "j1", Name: "w", State: "done", Tools: "waiting", Passes: []Pass{{OK: true, Final: true, Start: time.Now(), Tools: true}}}
	has := func() bool {
		for _, l := range m.reportOf(j).todo(reportWords["en"]) {
			if strings.Contains(l, "vmTools") {
				return true
			}
		}
		return false
	}
	if !has() {
		t.Fatal("tools not reported by anyone: a look at them should be left to do")
	}
	j.ToolsReport = &ToolsReport{At: time.Now(), Event: "failed"}
	if !has() {
		t.Fatal("a failed install: still left to do")
	}
	j.ToolsReport = &ToolsReport{At: time.Now(), Event: "ok", Try: 1}
	if has() {
		t.Fatal("the install reported success and the report still tells a person to install the tools")
	}
	if r := m.reportOf(j); r.Tools != "installed" || reportWords["en"]["t."+r.Tools] == "" || reportWords["th"]["t."+r.Tools] == "" {
		t.Fatalf("tools state %q, words EN %q TH %q", r.Tools, reportWords["en"]["t."+r.Tools], reportWords["th"]["t."+r.Tools])
	}
	j.Tools = "running"
	if r := m.reportOf(j); r.Tools != "running" {
		t.Fatalf("the platform's own word comes first: %q", r.Tools)
	}
}

// Reports are sent one by one from a script: a "start" that arrives after
// the "ok" of the same try (CentOS 6 on release 72) must not turn the job
// back to "install running".
func TestToolsReportLateStartKeepsTheEnd(t *testing.T) {
	w := newToolsWorld(t)
	if code, b := w.post(w.code1, report(w.j1.ID, "ok", 1, "0", "done")); code != 200 {
		t.Fatalf("ok: %d %s", code, b)
	}
	if code, b := w.post(w.code1, report(w.j1.ID, "start", 1, "null", "")); code != 200 {
		t.Fatalf("late start: %d %s", code, b)
	}
	w.m.mu.Lock()
	rp, detail := w.j1.ToolsReport, w.j1.Detail
	w.m.mu.Unlock()
	if rp == nil || rp.Event != "ok" || rp.Try != 1 || rp.Reports != 2 {
		t.Fatalf("the report that ended the try must stay, with both counted: %+v", rp)
	}
	if !strings.Contains(detail, "reports the install ended well") || strings.Contains(detail, "install running") {
		t.Fatalf("detail after a late start: %q", detail)
	}
	// A new try after a failed one is not late.
	w2 := newToolsWorld(t)
	w2.post(w2.code1, report(w2.j1.ID, "failed", 1, "2", "x"))
	w2.post(w2.code1, report(w2.j1.ID, "try", 2, "null", ""))
	w2.m.mu.Lock()
	rp = w2.j1.ToolsReport
	w2.m.mu.Unlock()
	if rp == nil || rp.Event != "try" || rp.Try != 2 {
		t.Fatalf("the next try after a failed one must count: %+v", rp)
	}
}
