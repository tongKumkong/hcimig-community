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

// A copy that was read while Windows ran is no state to start a VM from, and the
// report says so at that copy, where it ended well.
func TestReportMarksCopiesReadWithoutShadowCopies(t *testing.T) {
	m := reportManager(t)
	at := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	m.mu.Lock()
	j := m.Jobs["j2"]
	j.Passes = []Pass{
		{Start: at, Seconds: 800, OK: true, Shadow: passLive},
		{Start: at.Add(time.Hour), Seconds: 60, Error: "broke off", Shadow: passLive},
		{Start: at.Add(2 * time.Hour), Seconds: 60, OK: true, Shadow: "writers"},
	}
	j.PassNo = len(j.Passes)
	ms := m.reportData("")
	var c []reportCopy
	for _, x := range ms {
		if x.ID == "j2" {
			c = x.Copies
		}
	}
	m.mu.Unlock()
	if len(c) != 3 || !c[0].Live || c[1].Live || c[2].Live {
		t.Fatalf("%+v", c)
	}
	for _, lang := range []string{"en", "th"} {
		b, err := renderReport(ms, lang, "v", time.Now(), reportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if w := reportWords[lang]["live"]; w == "" || strings.Count(string(b), template.HTMLEscapeString(w)) != 1 {
			t.Errorf("%s report: the line is there %d times, want once", lang, strings.Count(string(b), template.HTMLEscapeString(w)))
		}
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

// The first copy that went through is no comparison, also where others broke off or were paused before
// it: nothing has compared the rest since. Until 2026-12-27 the report said "Checked" then.
func TestTheFirstGoodCopyIsNoCompare(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	j := m.Jobs["app"]
	first, final := j.Passes[0], j.Passes[1]
	final.NotRead, final.Written = 178<<30, 2<<30
	m.mu.Unlock()
	const never, all = "nothing has compared the rest since the first copy", "compared every block"
	broke, again := first, first
	broke.OK, broke.Error, broke.Compared = false, "connection lost", 60<<30
	broke.Start, again.Start = first.Start.Add(-2*time.Hour), first.Start.Add(time.Hour)
	paused := broke
	paused.Error, paused.Stopped, paused.Paused = "", true, true
	for _, x := range []struct {
		what, says string
		l          []Pass
	}{
		{"one good first copy", never, []Pass{first, final}},
		{"the first copy broke off, the next was good", never, []Pass{broke, first, final}},
		{"the first copy was paused, the next went on", never, []Pass{paused, first, final}},
		{"a second good copy read everything", all, []Pass{broke, first, again, final}},
	} {
		for i := range x.l {
			x.l[i].No = i + 1
		}
		m.mu.Lock()
		j.Passes, j.PassNo = x.l, len(x.l)
		m.mu.Unlock()
		if l := pageLines(t, m, "job=app&tz=0", "Everything on the disks was copied", never, all); !strings.Contains(l, x.says) {
			t.Errorf("%s: %q", x.what, l)
		}
	}
	good, bad := Pass{OK: true, No: 7}, Pass{No: 7}
	for n, l := range map[bool][]Pass{true: make([]Pass, passesKept), false: make([]Pass, 3)} {
		for i := range l {
			l[i] = good
		}
		if l[len(l)-1] = bad; (&Job{Passes: l}).goodBefore() != n {
			t.Errorf("%d copies: a good one before them is %v", len(l), !n)
		}
	}
}
