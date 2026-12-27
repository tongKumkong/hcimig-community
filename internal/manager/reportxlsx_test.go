package manager

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// bookOf asks for the Excel file and reads it back: per sheet its rows, each cell as
// text (a number as it is stored).
func bookOf(t *testing.T, m *Manager, query string) (names []string, sheets map[string][]map[string]string) {
	t.Helper()
	w := httptest.NewRecorder()
	m.hMigrationReport(w, httptest.NewRequest("GET", "/api/migration-report?format=xlsx&"+query, nil))
	if w.Code != 200 || w.Header().Get("Content-Type") != xlsxType || !strings.Contains(w.Header().Get("Content-Disposition"), `.xlsx"`) {
		t.Fatalf("%s: %d %v %s", query, w.Code, w.Header(), clip(w.Body.String(), 300))
	}
	return readBook(t, w.Body.Bytes())
}

func readBook(t *testing.T, b []byte) (names []string, sheets map[string][]map[string]string) {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	part := func(name string, v interface{}) {
		for _, f := range z.File {
			if f.Name == name {
				r, err := f.Open()
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				if err := xml.NewDecoder(r).Decode(v); err != nil && err != io.EOF {
					t.Fatalf("%s: %v", name, err)
				}
				return
			}
		}
		t.Fatalf("no %s", name)
	}
	var wb struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
		} `xml:"sheets>sheet"`
	}
	part("xl/workbook.xml", &wb)
	sheets = map[string][]map[string]string{}
	col := regexp.MustCompile("^[A-Z]+")
	for i, s := range wb.Sheets {
		var ws struct {
			Rows []struct {
				Cells []struct {
					Ref string `xml:"r,attr"`
					V   string `xml:"v"`
					F   string `xml:"f"`
					T   string `xml:"is>t"`
				} `xml:"c"`
			} `xml:"sheetData>row"`
		}
		part(fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), &ws)
		names = append(names, s.Name)
		var head map[string]string
		for _, r := range ws.Rows {
			row := map[string]string{}
			for _, c := range r.Cells {
				if c.F != "" {
					t.Errorf("%s %s is a formula: %s", s.Name, c.Ref, c.F)
				}
				k := col.FindString(c.Ref)
				if head != nil && head[k] != "" {
					k = head[k]
				}
				row[k] = c.V + c.T
			}
			if head == nil {
				head = row
				if s.Name != "About this file" && s.Name != "เกี่ยวกับไฟล์นี้" {
					row = map[string]string{"": strings.Join(valuesInOrder(head), "|")}
				} else {
					head = map[string]string{}
				}
			}
			sheets[s.Name] = append(sheets[s.Name], row)
		}
	}
	return names, sheets
}

func valuesInOrder(head map[string]string) (out []string) {
	for i := 0; i < len(head)+4; i++ {
		k := string(rune('A' + i%26))
		if i >= 26 {
			k = "A" + k
		}
		if head[k] != "" {
			out = append(out, head[k])
		}
	}
	return out
}

// One Excel file instead of two CSVs: every sheet has readable headings in the reader's
// language, the numbers are numbers, the words are those of the page.
func TestReportXLSX(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	m.Jobs["rpt"].Name = `=cmd|' /C calc'!A0`
	m.mu.Unlock()
	names, b := bookOf(t, m, "lang=en&tz=420&customer=Example+Co.")
	if s := strings.Join(names, ", "); s != "Machines, Left to do, Network cards, Disks, For the CMDB, About this file" {
		t.Errorf("sheets: %s", s)
	}
	thNames, th := bookOf(t, m, "lang=th&tz=420")
	for i, n := range names[:5] {
		e, h := b[n][0][""], th[thNames[i]][0][""]
		if len(b[n]) != len(th[thNames[i]]) || strings.Count(e, "|") != strings.Count(h, "|") || e == h {
			t.Errorf("%s: %d rows, in Thai %d\n%s\n%s", n, len(b[n]), len(th[thNames[i]]), e, h)
		}
		for _, x := range append(strings.Split(e, "|"), strings.Split(h, "|")...) {
			if x == "" || strings.HasPrefix(x, "x.") || strings.Contains(x, "%") || strings.Contains(x, "_") {
				t.Errorf("%s: a heading is %q", n, x)
			}
		}
	}
	find := func(sheet string, f map[string]string) (out []map[string]string) {
		for _, r := range b[sheet] {
			ok := true
			for k, v := range f {
				ok = ok && r[k] == v
			}
			if ok {
				out = append(out, r)
			}
		}
		return out
	}
	one := func(sheet string, f map[string]string) map[string]string {
		t.Helper()
		l := find(sheet, f)
		if len(l) != 1 {
			t.Fatalf("%s: %d rows with %v", sheet, len(l), f)
		}
		return l[0]
	}
	sql := one("Machines", map[string]string{"Machine": "fin-sql01"})
	if sql["Result"] != "Needs a look" || !strings.Contains(sql["What needs a person"], "Set the IP addresses of the new VM's network cards\n") && !strings.Contains(sql["What needs a person"], "\nSet the IP addresses of the new VM's network cards") ||
		sql["Points open"] != "2" || sql["Wave"] != "W07 Finance" || sql["Disks"] == "" || strings.Contains(sql["Size (GiB)"], "GiB") || !strings.Contains(sql["Old IP address"], "192.0.2.149/25") {
		t.Errorf("sql: %q", sql)
	}
	var days float64
	fmt.Sscan(sql["Cut over at (UTC+07:00)"], &days)
	m.mu.Lock()
	want := m.reportFacts(m.Jobs["sql"]).CutoverAt.In(time.FixedZone("", 7*3600))
	m.mu.Unlock()
	if got := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC).Add(time.Duration(days*86400+0.5) * time.Second); got.Format("2006-01-02 15:04") != want.Format("2006-01-02 15:04") {
		t.Errorf("cut over at %v, the sheet says %v (%s)", want, got, sql["Cut over at (UTC+07:00)"])
	}
	if r := one("Machines", map[string]string{"Machine": `=cmd|' /C calc'!A0`}); r["Result"] != "Not checked yet" || r["What needs a person"] != "Check that the new system is up" {
		t.Errorf("a name that looks like a formula, and a machine nothing has confirmed: %q", r)
	}
	if r := one("Machines", map[string]string{"Machine": "fin-app01"}); r["Result"] != "Checked" || r["Checked by"] != "hcimig" || r["What needs a person"] != "" {
		t.Errorf("a checked machine: %q", r)
	}
	if n := len(b["Machines"]); n != 12 {
		t.Errorf("%d rows of machines", n)
	}
	// Every open point of the page is a line, and what a machine that is not cut over needs.
	o := openOfPage(t, m, "lang=en")
	if n := len(find("Left to do", map[string]string{"Open or done": "Open"})) - len(find("Left to do", map[string]string{"Kind": "Needs a person"})); n != o.Open {
		t.Errorf("%d lines left to do, the page has %d points", n, o.Open)
	}
	if l := find("Left to do", map[string]string{"Kind": "Needs a person"}); len(l) < 3 {
		t.Errorf("what the machines that are not finished need: %q", l)
	}
	card := one("Network cards", map[string]string{"Machine": "fin-sql01", "Card": "2"})
	if card["Old MAC address"] == "" || card["New MAC address"] == "" || card["Same MAC"] == "" || card["IP address"] == "" {
		t.Errorf("card: %q", card)
	}
	if d := find("Disks", map[string]string{"Machine": "fin-sql01"}); len(d) == 0 || d[0]["Copied"] != "Yes" || d[0]["Size (GiB)"] == "" {
		t.Errorf("disks: %q", d)
	}
	about := fmt.Sprint(b["About this file"])
	for _, s := range []string{"Example Co.", "11 machines", "All times are in UTC+07:00.", "6 of 11 machines are cut over. 2 need a look", "not a Sangfor product"} {
		if !strings.Contains(about, s) {
			t.Errorf("about this file lacks %q: %s", s, about)
		}
	}
	// What is ticked in hcimig is done in the file.
	marksOf(t, m, "", MarksReq{Points: []string{"look.cards"}, IDs: []string{"sql"}, Note: "typed on the console"})
	marksOf(t, m, "", MarksReq{Points: []string{"up"}, IDs: []string{"win"}, Note: "signed in"})
	_, b = bookOf(t, m, "lang=en&tz=420")
	r := one("Left to do", map[string]string{"Machine": "fin-sql01", "Open or done": "Done"})
	if r["Marked by"] != "admin" || r["Note"] != "typed on the console" || r["Marked at (UTC+07:00)"] == "" || !strings.HasPrefix(r["What to do"], "Set the IP addresses") {
		t.Errorf("a ticked line: %q", r)
	}
	if r := one("Machines", map[string]string{"Machine": "fin-old01"}); r["Result"] != "Checked" || r["Checked by"] != "admin" || r["Note"] != "signed in" {
		t.Errorf("a machine a person looked at: %q", r)
	}
	// The list's filter, and one machine.
	if _, b = bookOf(t, m, "q=fin-old"); len(b["Machines"]) != 2 {
		t.Errorf("with a filter: %d rows", len(b["Machines"]))
	}
	if _, b = bookOf(t, m, "job=sql"); len(b["Machines"]) != 2 || len(b["Network cards"]) != 3 {
		t.Errorf("one machine: %d rows, %d cards", len(b["Machines"]), len(b["Network cards"]))
	}
	w := httptest.NewRecorder()
	if m.hMigrationReport(w, httptest.NewRequest("GET", "/api/migration-report?format=pdf", nil)); w.Code != 400 || !strings.Contains(w.Body.String(), "xlsx") {
		t.Errorf("a format nobody knows: %d %s", w.Code, w.Body.String())
	}
}
