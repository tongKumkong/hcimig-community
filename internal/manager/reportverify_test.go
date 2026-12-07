package manager

import (
	"html/template"
	"strings"
	"testing"
	"time"
)

// The report says when a machine's copy was compared block by block (a
// verify), how much was compared and how much differed.
func TestReportShowsTheVerify(t *testing.T) {
	m := reportManager(t)
	at := time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	m.mu.Lock()
	j := m.Jobs["j2"]
	j.Passes = append(j.Passes, Pass{Start: at, Seconds: 705, OK: true, Rehash: true, Compared: 60 << 30, Changed: 0})
	ms := m.reportData("")
	m.mu.Unlock()
	var r *reportMachine
	for _, x := range ms {
		if x.ID == "j2" {
			r = x
		}
	}
	if r == nil || !r.Verified.Equal(at) || r.VerifyCompared != 60<<30 || r.VerifyRepaired != 0 {
		t.Fatalf("%+v", r)
	}
	for lang, want := range map[string]string{"en": "Compared every block", "th": "เทียบข้อมูลทุก block"} {
		b, err := renderReport(ms, lang, "v", time.Now(), reportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if h := string(b); !strings.Contains(h, want) || !strings.Contains(h, "60.0 GiB "+reportWords[lang]["verifycompared"]) || !strings.Contains(h, reportWords[lang]["verifyrepaired"]+" 0 B") {
			t.Errorf("%s report: no verify line", lang)
		}
	}
	c, _ := renderReportCSV(ms)
	if !strings.Contains(string(c), "verified_at,verify_compared_bytes,verify_repaired_bytes") || !strings.Contains(string(c), "2026-12-02T11:00:00Z,64424509440,0") {
		t.Fatalf("CSV: %s", c)
	}
}

// A copy after the first that compared every block says why: next to a copy
// of two minutes one of nine read as a fault (the lab, 2026-12-05).
func TestReportSaysWhyACopyComparedEverything(t *testing.T) {
	m := reportManager(t)
	at := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	g := int64(1 << 30)
	m.mu.Lock()
	j := m.Jobs["j2"]
	j.Passes = []Pass{
		{Start: at, Seconds: 800, OK: true, Compared: 100 * g},
		{Start: at.Add(15 * time.Minute), Seconds: 110, OK: true, Compared: 100 * g, Written: g, NotRead: 98 * g},
		{Start: at.Add(20 * time.Minute), Seconds: 560, OK: true, Compared: 100 * g, ReportWrong: true},
		{Start: at.Add(30 * time.Minute), Seconds: 560, OK: true, Compared: 100 * g},
		{Start: at.Add(40 * time.Minute), Seconds: 800, OK: true, Compared: 100 * g, Rehash: true},
		{Start: at.Add(55 * time.Minute), Seconds: 3, OK: true, Compared: 100 * g, Unchanged: true},
	}
	j.PassNo = len(j.Passes)
	ms := m.reportData("")
	m.mu.Unlock()
	var r *reportMachine
	for _, x := range ms {
		if x.ID == "j2" {
			r = x
		}
	}
	if r == nil || len(r.Copies) != 6 {
		t.Fatalf("%+v", r)
	}
	for i, want := range []string{"", "", "record-wrong", "no-record", "verify", ""} {
		if got := r.Copies[i].Why; got != want {
			t.Errorf("copy %d: why %q, want %q", i+1, got, want)
		}
	}
	for _, lang := range []string{"en", "th"} {
		b, err := renderReport(ms, lang, "v", time.Now(), reportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"why.record-wrong", "why.no-record", "why.verify"} {
			w := reportWords[lang][k]
			if w == "" || strings.Count(string(b), template.HTMLEscapeString(w)) != 1 {
				t.Errorf("%s report: %s is there %d times, want once", lang, k, strings.Count(string(b), template.HTMLEscapeString(w)))
			}
		}
		if w := reportWords[lang]["why.all"]; w == "" || strings.Contains(string(b), template.HTMLEscapeString(w)) {
			t.Errorf("%s report: the general reason where a named one fits", lang)
		}
	}
	// A second copy of a source that keeps no record: the general reason.
	m.mu.Lock()
	j.Passes = j.Passes[:1]
	j.Passes = append(j.Passes, Pass{Start: at.Add(time.Hour), Seconds: 700, OK: true, Compared: 100 * g})
	j.PassNo = 2
	rm := m.reportOf(j)
	m.mu.Unlock()
	if rm.Copies[0].Why != "" || rm.Copies[1].Why != "all" {
		t.Fatalf("first %q, second %q", rm.Copies[0].Why, rm.Copies[1].Why)
	}
}
