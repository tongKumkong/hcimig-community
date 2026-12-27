package manager

// What makes a migration report a paper that can be handed over: whose machines these
// are and the work it belongs to, who prepared it, a remark, the lines for as many
// signatures as the paper needs (a committee has three to seven), a sheet on which the
// people who use the machines write down their test, and dates as an office writes
// them: in the Thai report with the Buddhist year.
//
// All of it is set once and used by every report, and every part is optional: where
// nothing is filled in, the report has the two signature lines it always had.
//
//	GET  /api/report-settings    {"customer", "logo", "project", "prepared_by", "remark", "sign", "tests"}
//	POST /api/report-settings    any of them; what is not in the body stays as it is

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hcimig/internal/trace"
)

// ReportPaper is kept with the options (Options.ReportPaper).
type ReportPaper struct {
	Project    string   `json:"project,omitempty"`     // the project, the contract, the instalment
	PreparedBy string   `json:"prepared_by,omitempty"` // the company or team that did the work
	Remark     string   `json:"remark,omitempty"`      // some lines on the first page
	Sign       []string `json:"sign,omitempty"`        // who signs, one line each; none: the two usual ones
	Tests      bool     `json:"tests,omitempty"`       // the sheet for the owners' test
}

const (
	reportLineMax   = 120  // characters: a name on one line
	reportWorkMax   = 200  // the project and the contract
	reportRemarkMax = 1500 // some sentences
	reportRemarkLn  = 20   // lines
	reportSignMax   = 7    // a committee
)

// paperLine cleans a text of one line, or says what is wrong with it.
func paperLine(what, s string, max int) (string, error) {
	s = strings.TrimSpace(s)
	if n := utf8.RuneCountInString(s); n > max || strings.ContainsAny(s, "\r\n") {
		return "", fmt.Errorf("%s is too long (%d characters at most, one line)", what, max)
	}
	return s, nil
}

// paperRemark cleans the remark: line ends as everywhere, no empty ones at its end.
func paperRemark(s string) (string, error) {
	s = strings.TrimSpace(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s))
	if n := utf8.RuneCountInString(s); n > reportRemarkMax {
		return "", fmt.Errorf("the remark has %d characters: at most %d", n, reportRemarkMax)
	}
	if n := strings.Count(s, "\n") + 1; n > reportRemarkLn {
		return "", fmt.Errorf("the remark has %d lines: at most %d", n, reportRemarkLn)
	}
	return s, nil
}

// paperSign cleans the list of those who sign; empty lines fall away.
func paperSign(l []string) ([]string, error) {
	var out []string
	for _, s := range l {
		s, err := paperLine("the name of a signature line", s, reportLineMax)
		if err != nil {
			return nil, err
		}
		if s != "" {
			out = append(out, s)
		}
	}
	if len(out) > reportSignMax {
		return nil, fmt.Errorf("%d signature lines: at most %d", len(out), reportSignMax)
	}
	return out, nil
}

func (m *Manager) hReportSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var in struct {
			Customer   *string   `json:"customer"`
			Logo       *string   `json:"logo"`
			Project    *string   `json:"project"`
			PreparedBy *string   `json:"prepared_by"`
			Remark     *string   `json:"remark"`
			Sign       *[]string `json:"sign"`
			Tests      *bool     `json:"tests"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, reportLogoMax+16<<10)).Decode(&in); err != nil {
			fail(w, 400, errors.New("the request could not be read (a picture larger than allowed?)"))
			return
		}
		var err error
		line := func(what string, s *string, max int) {
			if s != nil && err == nil {
				*s, err = paperLine(what, *s, max)
			}
		}
		line("the name", in.Customer, reportLineMax)
		line("the project", in.Project, reportWorkMax)
		line("the name of who prepared it", in.PreparedBy, reportLineMax)
		if in.Remark != nil && err == nil {
			*in.Remark, err = paperRemark(*in.Remark)
		}
		if in.Sign != nil && err == nil {
			*in.Sign, err = paperSign(*in.Sign)
		}
		if in.Logo != nil && err == nil {
			err = checkLogo(*in.Logo)
		}
		if err != nil {
			fail(w, 400, err)
			return
		}
		m.mu.Lock()
		o, p := &m.Options, &m.Options.ReportPaper
		var set []string
		text := func(what string, to, s *string) {
			if s != nil {
				*to, set = *s, append(set, what)
			}
		}
		text("customer", &o.ReportCustomer, in.Customer)
		text("logo", &o.ReportLogo, in.Logo)
		text("project", &p.Project, in.Project)
		text("prepared_by", &p.PreparedBy, in.PreparedBy)
		text("remark", &p.Remark, in.Remark)
		if in.Sign != nil {
			p.Sign, set = *in.Sign, append(set, "sign")
		}
		if in.Tests != nil {
			p.Tests, set = *in.Tests, append(set, "tests")
		}
		m.save()
		m.mu.Unlock()
		m.tr.Event(trace.Info, "api", "what stands on every report was changed: "+strings.Join(set, ", "), trace.F{"set": strings.Join(set, ", ")})
	} else if r.Method != http.MethodGet {
		wrongMethod(w, "GET or POST")
		return
	}
	m.mu.Lock()
	p := m.Options.ReportPaper
	out := map[string]interface{}{"customer": m.Options.ReportCustomer, "logo": m.Options.ReportLogo,
		"project": p.Project, "prepared_by": p.PreparedBy, "remark": p.Remark, "sign": append([]string{}, p.Sign...), "tests": p.Tests}
	m.mu.Unlock()
	writeJSON(w, 200, out)
}

// ---------------------------------------------------------------------------
// Signatures

// signLines: the lines at the end of a report: those that were set, else the two it
// always had. each: which of them come one below the other in a row of two.
func (c reportCtx) signLines(opt reportOptions) []string {
	if len(opt.Paper.Sign) == 0 {
		if opt.Solo {
			return []string{c.w["p.sign.a"], c.w["p.sign.b"]}
		}
		return []string{c.w["p.sign.a"], c.w["p.sign.bs"]}
	}
	var out []string
	for _, s := range opt.Paper.Sign {
		out = append(out, c.f("p.sign.line", s))
	}
	return out
}

// ---------------------------------------------------------------------------
// The test by the people who use the machines

// reportTest is one machine on the sheet: hcimig checks machines and never says that an
// application works, so its people write it down here, on paper.
type reportTest struct {
	Name, VM, Addr string
	What           []string
}

func (c reportCtx) testSheet(ms []*reportMachine) []reportTest {
	var out []reportTest
	for _, r := range ms {
		if !r.Done {
			continue
		}
		x := reportTest{Name: r.Name, Addr: strings.Join(r.newAddrs(), " · "), What: r.RoleAsk}
		if r.VMName != r.Name {
			x.VM = r.VMName
		}
		out = append(out, x)
	}
	return out
}

// ---------------------------------------------------------------------------
// Good to know

// goodToKnow: the advice that holds for every machine that was cut over, once for all of
// them.
func (c reportCtx) goodToKnow() []string {
	return []string{c.w["p.n.apps"], c.w["p.n.backup"], c.w["p.n.licence"], c.w["p.n.source"], c.w["p.n.startup"]}
}

// notes: the same for one machine, with what was chosen for it and what hcimig still does
// by itself.
func (c reportCtx) notes(r *reportMachine) []string {
	if !r.Done {
		return nil
	}
	out := []string{c.w["p.n.apps"], c.w["p.n.backup"]}
	if r.newOff() {
		out = out[1:] // nobody uses it now
	} else if len(r.RoleAsk) > 0 {
		out[0] = c.f("p.n.apps.roles", strings.Join(r.RoleAsk, ", "))
	}
	for _, p := range r.follow(c.w) {
		switch {
		case !p.note || p.Key == "backup" || p.Key == "app" || strings.HasPrefix(p.Key, "role:"):
		case p.Key == "licence":
			out = append(out, c.w["p.n.licence"])
		default:
			out = append(out, c.days(LocalTimes(p.T, c.z, time.Now())))
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Dates

// thaiMonths: the short names of the months.
var thaiMonths = [...]string{"ม.ค.", "ก.พ.", "มี.ค.", "เม.ย.", "พ.ค.", "มิ.ย.", "ก.ค.", "ส.ค.", "ก.ย.", "ต.ค.", "พ.ย.", "ธ.ค."}

// buddhist: this report's dates have the Buddhist year (the words say so: only the Thai
// ones do). What goes into the record never has it.
func (c reportCtx) buddhist() bool { return !c.rec && c.w["d.era"] == "be" }

// day writes a date.
func (c reportCtx) day(t time.Time) string {
	if c.buddhist() {
		return fmt.Sprintf("%d %s %d", t.Day(), thaiMonths[t.Month()-1], t.Year()+543)
	}
	return t.Format("2006-01-02")
}

// full: a time with its day, its second and its zone.
func (c reportCtx) full(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	t = t.In(c.z)
	return c.day(t) + t.Format(" 15:04:05 MST")
}

var isoDay = regexp.MustCompile(`\b(20\d\d)-(\d\d)-(\d\d)( \d\d:\d\d)`)

// days: a sentence in the report's own words whose times were written as the record
// writes them gets them as this report writes its dates.
func (c reportCtx) days(s string) string {
	if !c.buddhist() {
		return s
	}
	return isoDay.ReplaceAllStringFunc(s, func(m string) string {
		p := isoDay.FindStringSubmatch(m)
		y, _ := strconv.Atoi(p[1])
		mo, _ := strconv.Atoi(p[2])
		d, _ := strconv.Atoi(p[3])
		if mo < 1 || mo > 12 {
			return m
		}
		return fmt.Sprintf("%d %s %d%s", d, thaiMonths[mo-1], y+543, p[4])
	})
}
