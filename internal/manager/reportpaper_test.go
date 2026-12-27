package manager

import (
	"encoding/csv"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

func setPaper(t *testing.T, m *Manager, body string) (int, map[string]interface{}) {
	t.Helper()
	w := httptest.NewRecorder()
	m.hReportSettings(w, httptest.NewRequest("POST", "/api/report-settings", strings.NewReader(body)))
	out := map[string]interface{}{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return w.Code, out
}

// What a report needs to be handed over as a paper: set once, on every report, and each
// part only where it was filled in.
func TestReportPaper(t *testing.T) {
	m := pageFixture(t)
	sign := `<div class="sign">`
	before := reportPageOf(t, m, "wave=W07+Finance&tz=0")
	for _, s := range []string{"For the team that ran the migration (name, date)", "For the owner of the machines (name, date)"} {
		if !strings.Contains(before, s) {
			t.Errorf("nothing filled in: the report lacks %q", s)
		}
	}
	for _, s := range []string{"Project:", "Prepared by", `class="remark"`, `class="tests"`} {
		if strings.Contains(before, s) {
			t.Errorf("nothing filled in: the report has %q", s)
		}
	}
	code, got := setPaper(t, m, `{"project":" Contract 12/2570, instalment 2 ","prepared_by":"Example Integrator","remark":"Two machines stay <behind>.\r\nSee annex 3.\r\n","sign":["Chair of the committee",""," Member ","Member"],"tests":true}`)
	if code != 200 || got["project"] != "Contract 12/2570, instalment 2" || got["remark"] != "Two machines stay <behind>.\nSee annex 3." || len(got["sign"].([]interface{})) != 3 || got["tests"] != true {
		t.Fatalf("settings: %d %v", code, got)
	}
	// What is not in the body stays.
	if _, got = setPaper(t, m, `{"customer":"Example Office"}`); got["prepared_by"] != "Example Integrator" || got["customer"] != "Example Office" || got["tests"] != true {
		t.Fatalf("settings after another change: %v", got)
	}
	h := reportPageOf(t, m, "wave=W07+Finance&tz=420")
	for _, s := range []string{"Project: <b>Contract 12/2570, instalment 2</b>", "Prepared by <b>Example Integrator</b>", "Two machines stay &lt;behind&gt;.\nSee annex 3.",
		sign + "<div>Chair of the committee (name, date)</div><div>Member (name, date)</div><div>Member (name, date)</div></div>", "Test by the people who use the machines", "does not work"} {
		if !strings.Contains(h, s) {
			t.Errorf("the report lacks %q", s)
		}
	}
	if strings.Contains(h, "For the team that ran the migration") {
		t.Error("the usual signature lines stand beside the ones that were set")
	}
	// Only machines that are cut over are tested; without the sheet when a report is asked for so.
	sheet := h[strings.Index(h, `<table class="tests">`):]
	sheet = sheet[:strings.Index(sheet, "</table>")]
	for name, in := range map[string]bool{"fin-sql01": true, "fin-app01": true, "fin-gw01": false, "fin-web01": false, "fin-test01": false} {
		if strings.Contains(sheet, "<b>"+name+"</b>") != in {
			t.Errorf("%s on the test sheet: want %v", name, in)
		}
	}
	if h := reportPageOf(t, m, "wave=W07+Finance&tests=0"); strings.Contains(h, `class="tests"`) {
		t.Error("tests=0: the sheet is there")
	}
	if h := reportPageOf(t, m, "job=sql"); !strings.Contains(h, `class="tests"`) || !strings.Contains(h, "Chair of the committee") || !strings.Contains(h, "Project:") {
		t.Error("the report of one machine: without the sheet, the signature lines or the project")
	}
	for body, why := range map[string]string{
		`{"sign":["a","b","c","d","e","f","g","h"]}`:       "8 signature lines: at most 7",
		`{"sign":["` + strings.Repeat("x", 121) + `"]}`:    "the name of a signature line is too long",
		`{"project":"` + strings.Repeat("ก", 201) + `"}`:   "the project is too long (200 characters at most, one line)",
		`{"project":"a\nb"}`:                               "one line",
		`{"remark":"` + strings.Repeat("a\\n", 21) + `b"}`: "lines: at most 20",
		`{"remark":"` + strings.Repeat("ก", 1501) + `"}`:   "at most 1500",
	} {
		if code, got := setPaper(t, m, body); code != 400 || !strings.Contains(got["error"].(string), why) {
			t.Errorf("%.40s: %d %v, want a refusal with %q", body, code, got, why)
		}
	}
	// A refusal changes nothing, also of the parts that were right.
	if code, _ := setPaper(t, m, `{"project":"other","sign":["a","b","c","d","e","f","g","h"]}`); code != 400 || m.Options.ReportPaper.Project != "Contract 12/2570, instalment 2" {
		t.Errorf("a refused change: %d, project %q", code, m.Options.ReportPaper.Project)
	}
	if _, got = setPaper(t, m, `{"sign":[],"tests":false,"project":"","remark":"","prepared_by":""}`); len(got["sign"].([]interface{})) != 0 {
		t.Errorf("emptied: %v", got)
	}
	if h := reportPageOf(t, m, "wave=W07+Finance&tz=0"); strings.Contains(h, "Prepared by") || !strings.Contains(h, "For the team that ran the migration") {
		t.Error("emptied: the report is not as it was")
	}
}

// The Thai report writes the Buddhist year, also at a change of year in the reader's
// zone; the English one, the record and the Excel file do not.
func TestReportDates(t *testing.T) {
	at := time.Date(2026, 12, 31, 18, 30, 5, 0, time.UTC)
	bkk := time.FixedZone("UTC+07:00", 7*3600)
	th, en := reportCtx{w: reportWords["th"], z: bkk}, reportCtx{w: reportWords["en"], z: bkk}
	for got, want := range map[string]string{
		th.short(at): "1 ม.ค. 2570 01:30", en.short(at): "2027-01-01 01:30", th.full(at): "1 ม.ค. 2570 01:30:05 UTC+07:00", en.full(at): "2027-01-01 01:30:05 UTC+07:00",
		th.short(time.Time{}): "—", th.full(time.Time{}): "—",
		reportCtx{w: reportWords["th"], z: bkk, rec: true}.short(at):    "2026-12-31 18:30 UTC",
		th.days("เริ่ม 2026-02-05 09:07 UTC+07:00 จบ 2026-12-31 10:00"): "เริ่ม 5 ก.พ. 2569 09:07 UTC+07:00 จบ 31 ธ.ค. 2569 10:00",
		en.days("began 2026-02-05 09:07"):                               "began 2026-02-05 09:07",
		th.days("mig_web01_2026-12-02 version 2026.12.25.1659"):         "mig_web01_2026-12-02 version 2026.12.25.1659",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	m := pageFixture(t)
	h := reportPageOf(t, m, "wave=W07+Finance&lang=th&tz=420")
	if d := isoDay.FindString(strings.Split(h, "<h2 class=\"mname\">")[0]); d != "" {
		i := strings.Index(h, d)
		t.Errorf("the Thai report's first pages have a date without the Buddhist year: …%s…", h[i-80:i+40])
	}
	if !strings.Contains(h, " 2569 ") {
		t.Error("the Thai report has no Thai date")
	}
}

// csvOfReport: the lines of the CSV by the names of its columns.
func csvOfReport(t *testing.T, m *Manager, query string) (out []map[string]string) {
	t.Helper()
	l, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(reportPageOf(t, m, "format=csv&"+query), "\ufeff"))).ReadAll()
	if err != nil || len(l) < 2 {
		t.Fatalf("%s: %d lines, %v", query, len(l), err)
	}
	for _, cells := range l[1:] {
		r := map[string]string{}
		for i, k := range l[0] {
			r[k] = cells[i]
		}
		out = append(out, r)
	}
	return out
}

// Who writes old equipment off wants a list of it: maker, model, serial and asset number,
// beside the new VM. They come from the firmware and from what people wrote about a VM.
func TestTheOldEquipmentStandsBesideTheNewVM(t *testing.T) {
	m := pageFixture(t)
	before := reportPageOf(t, m, "wave=W07+Finance&tz=0")
	for _, s := range []string{"serial number", "Serial number", "Asset number", "asset number", "Hardware"} {
		if strings.Contains(before, s) {
			t.Errorf("VMs only: the report has %q", s)
		}
	}
	m.mu.Lock()
	box, vm := m.Jobs["sql"], m.Jobs["rpt"]
	mc := m.Nodes[box.SourceNode].Machine
	mc.Platform, mc.Hardware = "windows", &inventory.Hardware{Physical: true, Vendor: "HPE", Model: "ProLiant DL380 Gen10", Serial: "SGH7XK2M93", Asset: "7440-001-0042"}
	box.Origin = nil
	m.Nodes[vm.SourceNode].Machine.Hardware = &inventory.Hardware{Vendor: "VMware, Inc.", Model: "VMware7,1", Hypervisor: "VMware"}
	vm.Origin.Attrs = map[string]string{"Backup": "daily", "Asset No.": "VM-0815"}
	boxName, vmName := box.Name, vm.Name
	m.mu.Unlock()

	for q, want := range map[string][]string{
		"wave=W07+Finance&tz=0&lang=en": {"HPE ProLiant DL380 Gen10 · serial number SGH7XK2M93 · asset number 7440-001-0042", `<div class="sub">asset number VM-0815</div>`},
		"wave=W07+Finance&tz=0&lang=th": {"HPE ProLiant DL380 Gen10 · serial number SGH7XK2M93 · เลขครุภัณฑ์/ทรัพย์สิน 7440-001-0042"},
		"job=sql&tz=0&lang=en":          {"<dt>Hardware</dt><dd>HPE ProLiant DL380 Gen10</dd>", `Serial number</td><td class="mono">SGH7XK2M93</td>`, `Asset number</td><td class="mono">7440-001-0042</td>`},
		"job=rpt&tz=0&lang=en":          {`Asset number</td><td class="mono">VM-0815</td>`},
	} {
		page := reportPageOf(t, m, q)
		for _, s := range want {
			if !strings.Contains(page, s) {
				t.Errorf("%s lacks %s", q, s)
			}
		}
		if strings.Contains(page, "VMware7,1") {
			t.Errorf("%s calls a VM equipment", q)
		}
	}
	_, book := bookOf(t, m, "wave=W07+Finance&lang=en&tz=0")
	for name, want := range map[string]string{boxName: "HPE|ProLiant DL380 Gen10|SGH7XK2M93|7440-001-0042", vmName: "|||VM-0815"} {
		n := 0
		for _, r := range book["For the CMDB"] {
			if r["Machine"] == name {
				n++
				if s := r["Old maker"] + "|" + r["Old model"] + "|" + r["Old serial number"] + "|" + r["Asset number"]; s != want {
					t.Errorf("Excel, %s: %q", name, s)
				}
			}
		}
		if n != 1 {
			t.Errorf("Excel, %s: %d lines", name, n)
		}
	}
	for _, r := range csvOfReport(t, m, "wave=W07+Finance") {
		want := map[string]string{boxName: "HPE|ProLiant DL380 Gen10|SGH7XK2M93|7440-001-0042", vmName: "|||VM-0815"}[r["machine"]]
		if s := r["source_maker"] + "|" + r["source_model"] + "|" + r["source_serial_number"] + "|" + r["source_asset_number"]; s != orText(want, "|||") {
			t.Errorf("CSV, %s: %q", r["machine"], s)
		}
	}
	for name, want := range map[string]string{"Asset Tag": "x", "asset_id": "x", "ASSET-NUMBER": "x", "เลขครุภัณฑ์": "x", "หมายเลขทรัพย์สิน": "x", "Assets team": "", "Asset owner": "", "Notes": ""} {
		if got := assetIn(map[string]string{name: "x"}); got != want {
			t.Errorf("an attribute %q: %q", name, got)
		}
	}
}
