package manager

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

func reportManager(t *testing.T) *Manager {
	t.Helper()
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	t0 := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "web<01>", LastSeen: time.Now(), Machine: &inventory.Machine{
		Hostname: "web01", Platform: "vmware", OS: "Microsoft Windows Server 2016 (64-bit)", Firmware: "bios", CPUs: 4, MemoryMB: 8192,
		Disks: []inventory.Disk{{Name: "Hard disk 1", Size: 60 << 30}}, NICs: []inventory.NIC{{Name: "Network adapter 1", MAC: "00:50:56:00:00:01", Addrs: []string{"192.0.2.10"}}}}}
	cut := 64.0
	m.Jobs["j1"] = &Job{ID: "j1", Name: "mig_web01_20261202-0900", SourceNode: "s", State: "done", Destination: "manual", Path: "auto",
		Token: "SECRET-JOB-TOKEN", Created: t0, Freeze: true, StartDest: true, PassNo: 3, Tools: "running",
		VM:   &dest.VM{ID: "6095326346864", Name: "mig_web01_20261202-0900", MACs: []string{"fe:fc:fe:00:00:01"}},
		Spec: &dest.VMSpec{Name: "web01", CPUs: 4, MemoryMB: 8192, DiskMB: []int64{61440}, OS: "Microsoft Windows Server 2016 (64-bit)"},
		Passes: []Pass{
			{Start: t0, Seconds: 3600, OK: true, Compared: 60 << 30, Changed: 12 << 30, Wire: 5 << 30},
			{Start: t0.Add(2 * time.Hour), Seconds: 30, OK: false, Error: "connection lost", Compared: 1 << 30},
			{Start: t0.Add(3 * time.Hour), Seconds: 47, OK: true, Final: true, Cutover: cut, Compared: 60 << 30, Unchanged: true, Virtio: true, Tools: true, Finalized: true,
				Finalize: "[finalize] source: web01\n[finalize] WARN: something to read <b>\n[finalize] RESULT virtio=yes (Windows carries the VirtIO disk driver)\n[finalize] RESULT tools=scheduled\n"},
		},
		Log: []string{"12-02 09:00:00 job created", "12-02 12:01:04 CUTOVER complete"}}
	m.Jobs["j2"] = &Job{ID: "j2", Name: "mig_db01", SourceNode: "gone", State: "synced", Destination: "manual", Created: t0.Add(time.Hour), IntervalMin: 30,
		Spec: &dest.VMSpec{Name: "db01", CPUs: 2, MemoryMB: 4096, DiskMB: []int64{20480}, OS: "Ubuntu 22.04"}}
	return m
}

// The report says, per machine, what the manager recorded, in English or
// Thai, and never carries a secret or unescaped text from a machine.
func TestMigrationReport(t *testing.T) {
	m := reportManager(t)
	m.mu.Lock()
	ms := m.reportData("")
	m.mu.Unlock()
	if len(ms) != 2 || ms[0].ID != "j1" {
		t.Fatalf("want two machines, oldest first: %+v", ms)
	}
	r := ms[0]
	if !r.Done || r.Bus != "virtio" || r.CutoverSecs != 64 || len(r.Copies) != 3 || r.Copies[0].No != 1 || r.Copies[1].Result != "failed" ||
		len(r.Warnings) != 1 || len(r.Adaptation) != 2 || r.Wire != 5<<30 || r.DiskBytes != 60<<30 {
		t.Fatalf("numbers of the migrated machine are wrong: %+v", r)
	}
	if !r.CutoverAt.Equal(time.Date(2026, 12, 2, 12, 1, 4, 0, time.UTC)) {
		t.Fatalf("cutover time: %v", r.CutoverAt)
	}
	if ms[1].Done || ms[1].Bus != "" || ms[1].SourceKnown || ms[1].DiskBytes != 20<<30 {
		t.Fatalf("the machine that is not cut over: %+v", ms[1])
	}
	for _, lang := range []string{"en", "th"} {
		b, err := renderReport(ms, lang, "2026.12.02.1100", time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC), reportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		h := string(b)
		// Times in the page's own words (the Thai page said "1 min 4 s").
		dur := map[string]string{"en": "1 min 4 s", "th": "1 นาที 4 วินาที"}[lang]
		for _, want := range []string{"mig_web01_20261202-0900", "web&lt;01&gt;", "6095326346864", dur, "60.0 GiB", "connection lost",
			"something to read &lt;b&gt;", reportWords[lang]["a.virtio.yes"], reportWords[lang]["a.tools"], "CUTOVER complete", "2026.12.02.1100", "mig_db01"} {
			if !strings.Contains(h, want) {
				t.Errorf("%s report lacks %q", lang, want)
			}
		}
		for _, never := range []string{"SECRET-JOB-TOKEN", "read <b>", "web<01>", "http://", "https://", "<script", "virtio=yes", "tools=scheduled", "<img"} {
			if strings.Contains(h, never) {
				t.Errorf("%s report contains %q", lang, never)
			}
		}
	}
	th, _ := renderReport(ms, "th", "v", time.Now(), reportOptions{})
	if !strings.Contains(string(th), "รายงานการย้ายเครื่อง") || !strings.Contains(string(th), "ผู้ตรวจดูรายงาน") {
		t.Error("the Thai report is not in Thai")
	}
	// Every word used in English exists in Thai.
	for k := range reportWords["en"] {
		if reportWords["th"][k] == "" {
			t.Errorf("no Thai text for %q", k)
		}
	}
	c, err := renderReportCSV(ms)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(c)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "mig_web01_20261202-0900") || !strings.Contains(lines[1], ",64,virtio,running,1") {
		t.Fatalf("CSV: %q", lines)
	}
}

func TestMigrationReportOverHTTP(t *testing.T) {
	m := reportManager(t)
	get := func(url string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		m.hMigrationReport(w, httptest.NewRequest("GET", url, nil))
		return w
	}
	w := get("/api/migration-report?job=j1&lang=th")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Disposition"), "hcimig-report-mig_web01_20261202-0900-") ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || strings.Contains(w.Body.String(), "mig_db01") {
		t.Fatalf("one machine: %d %v", w.Code, w.Header())
	}
	if w := get("/api/migration-report?job=nope"); w.Code != 404 {
		t.Fatalf("unknown job: %d", w.Code)
	}
	if w := get("/api/migration-report?format=csv"); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/csv") ||
		!strings.HasSuffix(strings.Trim(strings.Split(w.Header().Get("Content-Disposition"), "=")[1], `"`), ".csv") {
		t.Fatalf("csv: %d %v", w.Code, w.Header())
	}
}

const tinyPNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

// The report is written in the reader's time zone, names the customer set in
// Settings, and lists the cutover's steps with their times from the job's
// stored events.
func TestMigrationReportZoneCustomerAndSteps(t *testing.T) {
	m := reportManager(t)
	at := time.Date(2026, 12, 2, 12, 0, 20, 0, time.UTC)
	ev := func(sec int, role, step, ph string, durMS int64, msg, errText string) *trace.Event {
		return &trace.Event{T: at.Add(time.Duration(sec) * time.Second), RT: at.Add(time.Duration(sec) * time.Second), Seq: uint64(100 + sec), Role: role, Job: "j1", Pass: 3,
			Step: step, Ph: ph, Level: "info", Msg: msg, DurMS: durMS, Err: errText}
	}
	m.store.append(
		ev(0, "source", "disk.send", trace.PhOK, 12000, "disk 1 compared", ""),
		ev(1, "source", "disk.send", trace.PhProgress, 0, "progress", ""),
		ev(2, "manager", "api.hci", trace.PhOK, 100, "an API call", ""),
		ev(20, "manager", "boot.switch-to-disk", trace.PhStart, 0, "powering off", ""),
		ev(30, "manager", "boot.switch-to-disk", trace.PhOK, 9700, "VM boots from disk 1", ""),
		ev(31, "manager", "power.source-off", trace.PhStart, 0, "source told to shut down", ""),
		ev(40, "source", "power.source-off", trace.PhOK, 8000, "source shutdown requested", ""),
		ev(41, "manager", "power.source-off", trace.PhOK, 0, "the source is off", ""),
		ev(44, "manager", "power.dest-on", trace.PhFail, 3000, "start failed", "no memory <on> the host"),
		&trace.Event{T: at, RT: at, Seq: 999, Role: "manager", Job: "j1", Pass: 2, Step: "pass.done", Ph: trace.PhOK, Level: "info", Msg: "an earlier copy"},
	)
	steps := m.reportSteps("j1", 3)
	var got []string
	for _, s := range steps {
		got = append(got, s.Step+"="+s.Result)
	}
	if strings.Join(got, " ") != "disk.send=ok boot.switch-to-disk=ok power.source-off=ok power.dest-on=failed" || steps[2].Seconds != 8 {
		t.Fatalf("steps of the cutover: %v", got)
	}

	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		m.hReportSettings(w, httptest.NewRequest("POST", "/api/report-settings", strings.NewReader(body)))
		return w
	}
	if w := post(`{"customer":" ACME <Co> ","logo":"` + tinyPNG + `"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"customer":"ACME \u003cCo\u003e"`) {
		t.Fatalf("settings: %d %s", w.Code, w.Body.String())
	}
	for _, bad := range []string{`{"logo":"data:image/svg+xml;base64,PHN2Zy8+"}`, `{"logo":"data:image/png;base64,PHN2Zy8+"}`, `{"logo":"javascript:alert(1)"}`,
		`{"customer":"` + strings.Repeat("x", 121) + `"}`} {
		if w := post(bad); w.Code != 400 {
			t.Fatalf("%s accepted: %d", bad[:30], w.Code)
		}
	}
	w := httptest.NewRecorder()
	m.hMigrationReport(w, httptest.NewRequest("GET", "/api/migration-report?job=j1&tz=420", nil))
	h := w.Body.String()
	// The store stamps an event when it takes it: that time, in the reader's zone.
	stepClock := steps[1].At.In(reportZone("420")).Format("15:04:05")
	for _, want := range []string{"UTC&#43;07:00", "2026-12-02 19:01:04", "Prepared for", "ACME &lt;Co&gt;", `<img class="logo" src="data:image/png;base64,iVBOR`,
		"The cutover, step by step", "New VM switched to its own disk", stepClock, "Source shut down", "no memory &lt;on&gt; the host", "10 s"} {
		if !strings.Contains(h, want) {
			t.Errorf("the report lacks %q", want)
		}
	}
	if zoneName(time.Now().In(reportZone("420"))) != "UTC+07:00" || zoneName(time.Now().UTC()) != "UTC" ||
		zoneName(time.Now().In(time.FixedZone("ICT", 7*3600))) != "ICT (+07:00)" {
		t.Error("the zone is not named as it should be")
	}
	if strings.Contains(h, "an API call") || strings.Contains(h, "ZgotmplZ") {
		t.Error("the report carries a line it should not")
	}
	// Removing the logo; a name given with the request wins over the saved one.
	if w := post(`{"logo":""}`); w.Code != 200 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	m.hMigrationReport(w, httptest.NewRequest("GET", "/api/migration-report?job=j1&customer=Other+Ltd&tz=nonsense", nil))
	if h := w.Body.String(); strings.Contains(h, "<img") || !strings.Contains(h, "Other Ltd") || strings.Contains(h, "ACME") {
		t.Error("logo removed and the name from the request: not as asked")
	}
}

func TestAdaptationResultsAsSentences(t *testing.T) {
	w := reportWords["en"]
	for line, want := range map[string]string{
		"virtio=no (the disk stays on IDE)":                         "stays on IDE",
		"network=scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)": "at its first start (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)",
		"network=not-restored (this VM has 2 network cards)":        "not set (this VM has 2 network cards)",
		"network=dhcp (nothing to restore)":                         "DHCP",
		"network=off (switched off in Settings)":                    "as chosen (switched off in Settings)",
		"initramfs=dracut ok":                                       "ready for the new hardware (dracut)",
		"initramfs=update-initramfs failed":                         "could not be made anew with update-initramfs",
		"adapted=as-is":                                             "Left as it is, as chosen",
		"agent-cleanup removed=3 not-found=1 refused=0 skipped=0":   "3 removed, 1 not found, 0 refused, 0 skipped",
		"adapted=none":                                "Nothing was adapted",
		"encrypted=bitlocker,luks":                    "BitLocker, LUKS",
		"something=new that this build does not know": "something=new that this build does not know",
	} {
		if got := adaptText(line, w); !strings.Contains(got, want) || strings.Contains(got, "%!") {
			t.Errorf("%q became %q", line, got)
		}
	}
}

// What a real adaptation writes, whole: every line of it in the report is a
// sentence; what has its own place, or is no change, is not listed.
func TestAdaptationLinesOfTheReportAreSentences(t *testing.T) {
	r := &reportMachine{Adaptation: []string{"os=linux|ubuntu|22.04|Ubuntu 22.04.4 LTS", "initramfs=update-initramfs ok", "virtio=yes (the guest can start from a VirtIO disk)",
		"virtio_net=yes (in every kernel)", "display=vmware,cirrus (display adapters the kernel that starts has a driver for)", "tools=scheduled", "oldtools=none", "starts=yes",
		"look=placed", "services=placed", `needed=[{"serial":"6000c29","size":10737418240}]`, "ramdisks_left=dracut tool:5.14.0-570.18.1.el9_6.x86_64",
		"nic_model=rtl8139 (this Windows has a driver of its own for that card and none for the e1000)",
		"network=dhcp (nothing to restore)", "addrs=192.0.2.10", "dhcp-addrs=192.0.2.10=id", "addr-probe=clear 192.0.2.10#0=-", "agent-cleanup removed=3 not-found=1 refused=0 skipped=0", "warnings=0"}}
	for _, l := range []string{"en", "th"} {
		var got []string
		for _, a := range adaptLines(r) {
			got = append(got, adaptText(a, reportWords[l]))
		}
		if s := strings.Join(got, "\n"); len(got) != 6 || strings.ContainsAny(s, "=|") || strings.Contains(s, "%!") {
			t.Errorf("%s:\n%s", l, s)
		}
	}
	for raw, want := range map[string]string{"clear 192.0.2.10#0=- 192.0.2.11=-": "192.0.2.10; 192.0.2.11", "answered 192.0.2.10#0=00:50:56:aa:bb:01@eth0 192.0.2.11=-": "192.0.2.10, MAC 00:50:56:aa:bb:01",
		"not-known 192.0.2.10=? (192.0.2.10: eth1: the card has no link)": "192.0.2.10: eth1: the card has no link", "not-known 192.0.2.10=? (no card)": "192.0.2.10: no card", "192.0.2.10": "192.0.2.10"} {
		if got := addrFoundText(raw); got != want {
			t.Errorf("%q became %q", raw, got)
		}
	}
}

// A source that was meant to stay on is not listed as "Source shut down:
// skipped": the step reads "Source not shut down", with the reason.
func TestReportStepForASourceLeftOn(t *testing.T) {
	at := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	steps := cutoverSteps([]trace.Event{
		{T: at, RT: at, Role: "manager", Job: "j1", Pass: 2, Step: "power.source-off", Ph: trace.PhSkip, Level: "info", Msg: "nothing is done to the source, as chosen: it stays as it is"},
	}, 2)
	if len(steps) != 1 || steps[0].Step != "power.source-keep" || steps[0].Result != "ok" || !strings.Contains(steps[0].Note, "as chosen") {
		t.Fatalf("%+v", steps)
	}
	for _, l := range []string{"en", "th"} {
		if reportWords[l]["s.power.source-keep"] == "" {
			t.Errorf("no words for the step in %s", l)
		}
	}
}

// The record's lines are written on the report's clock, like the tables
// above them (a lab report of 2026-12-06 had the tables in UTC+07:00 and
// the record in +00:00).
func TestRecordLineInTheReportsZone(t *testing.T) {
	z := reportZone("420")
	for in, want := range map[string]string{
		"2026-12-05 18:35:34 +00:00 nothing is done to the source": "2026-12-06 01:35:34 nothing is done to the source",
		"2026-12-06 01:35:34 +07:00 pass done in 825s":             "2026-12-06 01:35:34 pass done in 825s",
		"2026-12-05 23:59:59 -05:00 x":                             "2026-12-06 11:59:59 x",
		"a line without a time":                                    "a line without a time",
		"2026-12-05 18:35 short":                                   "2026-12-05 18:35 short",
		"":                                                         "",
	} {
		if got := recordLineIn(in, z); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if got := recordLineIn("2026-12-05 18:35:34 +00:00 x", time.UTC); got != "2026-12-05 18:35:34 x" {
		t.Errorf("UTC report: %q", got)
	}
}

// A pass the manager paused (to wait its turn) is not "stopped by a
// person" in the report.
func TestReportPausedPassIsNotStoppedByAPerson(t *testing.T) {
	m := reportManager(t)
	m.mu.Lock()
	j := m.Jobs["j1"]
	j.Passes = append(j.Passes,
		Pass{Start: time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC), Stopped: true, Paused: true, Error: PausedByManager},
		Pass{Start: time.Date(2026, 12, 2, 13, 5, 0, 0, time.UTC), Stopped: true, Error: StoppedByOperator})
	j.PassNo += 2
	ms := m.reportData("")
	m.mu.Unlock()
	c := ms[0].Copies
	if n := len(c); n < 2 || c[n-2].Result != "paused" || c[n-1].Result != "stopped" {
		t.Fatalf("results: %+v", c)
	}
	for _, lang := range []string{"en", "th"} {
		w := reportWords[lang]
		if w["paused"] == "" || w["paused"] == w["stopped"] {
			t.Fatalf("%s: the word for a paused pass: %q", lang, w["paused"])
		}
	}
}

// The lab, release 144 (lane hyperv, 2026-12-11): a job whose earlier
// cutovers were gone back from carried their adaptation's warnings into the
// check and the report of the cutover that completed, which had none.
func TestReportWarningsAreTheCompletedCutoversOwn(t *testing.T) {
	m := reportManager(t)
	m.mu.Lock()
	j := m.Jobs["j1"]
	n := len(j.Passes)
	last := j.Passes[n-1]
	if !last.Final || !last.OK {
		m.mu.Unlock()
		t.Fatalf("the test's job does not end in a final copy: %+v", last)
	}
	// An earlier cutover, given up, with a warning of its own; the one that
	// completed says something else.
	old := last
	old.Start, old.GivenUp = last.Start.Add(-time.Hour), true
	old.Finalize = "[finalize] WARN: network: given back except (type these by hand): IPv6 DNS servers ::1\n[finalize] RESULT network=partly\n"
	j.Passes = append(j.Passes[:n-1:n-1], old, last)
	j.PassNo++
	ms := m.reportData("")
	m.mu.Unlock()
	r := ms[0]
	for _, w := range append(append([]string{}, r.Warnings...), r.Adaptation...) {
		if strings.Contains(w, "IPv6 DNS") || strings.Contains(w, "network=partly") {
			t.Fatalf("the given-up cutover's adaptation is in the report: %q (warnings %q, adaptation %q)", w, r.Warnings, r.Adaptation)
		}
	}
	found := false
	for _, w := range r.Warnings {
		found = found || strings.Contains(w, "something to read")
	}
	if !found || len(r.Adaptation) != 2 {
		t.Fatalf("the completed cutover's own lines are missing: warnings %q, adaptation %q", r.Warnings, r.Adaptation)
	}
}
