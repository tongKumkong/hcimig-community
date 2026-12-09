package manager

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hcimig/internal/trace"
)

// reportOptions is what a report is made with, apart from its machines.
type reportOptions struct {
	// Zone: times are written in this zone (the reader's; nil: the
	// manager's own).
	Zone *time.Location
	// Customer: whose machines these are, for the first page. Logo: a
	// picture for the first page (a data URL, PNG or JPEG), "" for none.
	Customer, Logo string
}

func (o reportOptions) zone() *time.Location {
	if o.Zone == nil {
		return time.Local
	}
	return o.Zone
}

// reportZone turns the reader's offset from UTC in minutes (what a browser
// knows about its own clock, east positive) into a zone; "" or nonsense
// gives nil (the manager's zone).
func reportZone(tz string) *time.Location {
	if tz == "" {
		return nil
	}
	min, err := strconv.Atoi(tz)
	if err != nil || min < -12*60 || min > 14*60 {
		return nil
	}
	sign, a := "+", min
	if a < 0 {
		sign, a = "-", -a
	}
	return time.FixedZone(fmt.Sprintf("UTC%s%02d:%02d", sign, a/60, a%60), min*60)
}

// recordLineIn rewrites the time a record line starts with (stamp: date,
// time and the offset of the manager's zone) into the report's zone, so the
// record reads on the same clock as everything above it (a real report
// had its tables in UTC+07:00 and its record in +00:00). A line that does
// not start with such a time is left as it is.
func recordLineIn(line string, z *time.Location) string {
	const form = "2006-01-02 15:04:05 -07:00"
	if len(line) < len(form) || z == nil {
		return line
	}
	t, err := time.Parse(form, line[:len(form)])
	if err != nil {
		return line
	}
	return t.In(z).Format("2006-01-02 15:04:05") + line[len(form):]
}

// zoneName names the zone a report's times are in: its name, and its offset
// from UTC when the name does not say it ("ICT (+07:00)", "UTC+07:00").
func zoneName(t time.Time) string {
	name, off := t.Format("MST"), t.Format("-07:00")
	if strings.Contains(name, off) || name == "UTC" {
		return name
	}
	return name + " (" + off + ")"
}

// reportStep is one step of a cutover, from the job's stored events.
type reportStep struct {
	At      time.Time
	Step    string
	Result  string // ok | failed | skipped
	Seconds float64
	Note    string
}

// reportStepOrder: the steps of a cutover a report names, in no order (the
// events' own times order them). Everything else in the trail (API calls,
// progress, the steps inside the adaptation) is detail for the trail.
var reportStepNames = map[string]bool{
	"pass.start": true, "source.freeze": true, "source.vss": true, "source.snapshot": true, "disk.send": true,
	"source.snapshot-remove": true, "source.thaw": true, "finalize": true, "pass.done": true, "cleanup.agent": true,
	"boot.switch-to-disk": true, "power.source-off": true, "power.dest-on": true, "tools.load": true,
}

// reportSteps reads the steps of the job's cutover (its final copy, number
// pass) from the stored events. Not under m.mu: it reads files.
func (m *Manager) reportSteps(job string, pass int) []reportStep {
	if m.store == nil || pass <= 0 {
		return nil
	}
	evs, _ := m.store.trail(job, trailQuery{Level: trace.NormLevel("info"), Limit: 20000})
	return cutoverSteps(evs, pass)
}

func cutoverSteps(evs []trace.Event, pass int) []reportStep {
	var out []reportStep
	fromSource := map[string]bool{}
	var roles []string
	for i := range evs {
		e := &evs[i]
		if e.Pass != pass || !reportStepNames[e.Step] {
			continue
		}
		s := reportStep{At: e.RT, Step: e.Step, Seconds: float64(e.DurMS) / 1000}
		if s.At.IsZero() {
			s.At = e.T
		}
		switch e.Ph {
		case trace.PhOK:
			s.Result = "ok"
		case trace.PhFail:
			s.Result, s.Note = "failed", e.Err
			if s.Note == "" {
				s.Note = e.Msg
			}
		case trace.PhSkip:
			s.Result, s.Note = "skipped", e.Msg
			if s.Step == "power.source-off" {
				// "Source shut down: skipped" read as something left out;
				// the source was meant to stay on (the lab, 2026-12-05).
				s.Step, s.Result = "power.source-keep", "ok"
			}
		default:
			if e.Step != "pass.start" {
				continue // a start or a progress line
			}
			s.Result = "ok"
		}
		s.Note = clip(trace.Redact(s.Note), 300)
		if e.Role != "manager" {
			fromSource[e.Step] = true
		}
		out = append(out, s)
		roles = append(roles, e.Role)
	}
	// A step both the manager and the machine itself reported (shutting the
	// source down, removing the agent) is named once, by the machine that
	// did it; a failure the manager noted is kept.
	kept := out[:0]
	for i, s := range out {
		if roles[i] == "manager" && fromSource[s.Step] && s.Result == "ok" && (s.Step == "power.source-off" || s.Step == "cleanup.agent") {
			continue
		}
		kept = append(kept, s)
	}
	sort.SliceStable(kept, func(a, b int) bool { return kept[a].At.Before(kept[b].At) })
	if len(kept) > 60 {
		kept = kept[len(kept)-60:]
	}
	return kept
}

// nicReportText: the network cards' model after the cutover and why, in
// the report's language.
func nicReportText(model, why string, w map[string]string) string {
	f := w["nic."+why]
	if f == "" {
		return model
	}
	return fmt.Sprintf(f, model)
}

// adaptText turns one result line of the adaptation ("virtio=yes (...)")
// into a sentence in the report's language. A line it does not know is
// shown as recorded.
func adaptText(l string, w map[string]string) string {
	head, rest := l, ""
	if i := strings.Index(l, " "); i >= 0 {
		head, rest = l[:i], strings.TrimSpace(l[i+1:])
	}
	paren := strings.TrimSuffix(strings.TrimPrefix(rest, "("), ")")
	switch {
	case head == "virtio=yes":
		return w["a.virtio.yes"]
	case head == "virtio=no":
		return w["a.virtio.no"]
	case head == "virtio_net=yes":
		return w["a.virtionet.yes"]
	case head == "virtio_net=no":
		return w["a.virtionet.no"]
	case head == "tools=scheduled":
		return w["a.tools"]
	case head == "network=scheduled":
		return fmt.Sprintf(w["a.net.scheduled"], paren)
	case head == "network=dhcp":
		return w["a.net.dhcp"]
	case head == "network=not-restored":
		return fmt.Sprintf(w["a.net.not"], paren)
	case head == "network=off":
		return w["a.net.off"]
	case head == "adapted=none":
		return w["a.none"]
	case strings.HasPrefix(head, "encrypted="):
		names := strings.NewReplacer("bitlocker", "BitLocker", "luks", "LUKS", ",", ", ").Replace(strings.TrimPrefix(head, "encrypted="))
		return fmt.Sprintf(w["a.enc"], names)
	case head == "agent-cleanup":
		n := map[string]string{"removed": "0", "not-found": "0", "refused": "0", "skipped": "0"}
		for _, kv := range strings.Fields(rest) {
			if i := strings.Index(kv, "="); i > 0 {
				if _, ok := n[kv[:i]]; ok {
					n[kv[:i]] = kv[i+1:]
				}
			}
		}
		return fmt.Sprintf(w["a.agent"], n["removed"], n["not-found"], n["refused"], n["skipped"])
	}
	return l
}

// ---------------------------------------------------------------------------
// The customer's name and logo on the first page: set once (Settings), used
// by every report.
//
//	GET  /api/report-settings              {"customer": "...", "logo": "data:image/png;base64,..."}
//	POST /api/report-settings              {"customer": "..."} and/or {"logo": "data:..." | ""}

const reportLogoMax = 200 << 10 // of the data URL

// checkLogo accepts a PNG or JPEG as a data URL and nothing else: the value
// goes into a page as it is.
func checkLogo(s string) error {
	if s == "" {
		return nil
	}
	if len(s) > reportLogoMax {
		return fmt.Errorf("the picture is too large (%d KB at most): use a smaller one", reportLogoMax*3/4>>10)
	}
	var magic []byte
	var b64 string
	switch {
	case strings.HasPrefix(s, "data:image/png;base64,"):
		magic, b64 = []byte("\x89PNG\r\n\x1a\n"), strings.TrimPrefix(s, "data:image/png;base64,")
	case strings.HasPrefix(s, "data:image/jpeg;base64,"):
		magic, b64 = []byte("\xff\xd8\xff"), strings.TrimPrefix(s, "data:image/jpeg;base64,")
	default:
		return errors.New("the picture must be a PNG or a JPEG file")
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || !bytes.HasPrefix(raw, magic) {
		return errors.New("the picture is not a PNG or a JPEG file")
	}
	return nil
}

func (m *Manager) hReportSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var in struct {
			Customer *string `json:"customer"`
			Logo     *string `json:"logo"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, reportLogoMax+4096)).Decode(&in); err != nil {
			fail(w, 400, errors.New("the request could not be read (a picture larger than allowed?)"))
			return
		}
		if in.Customer != nil {
			c := strings.TrimSpace(*in.Customer)
			if utf8.RuneCountInString(c) > 120 || strings.ContainsAny(c, "\r\n") {
				fail(w, 400, errors.New("the name is too long (120 characters at most, one line)"))
				return
			}
			in.Customer = &c
		}
		if in.Logo != nil {
			if err := checkLogo(*in.Logo); err != nil {
				fail(w, 400, err)
				return
			}
		}
		m.mu.Lock()
		if in.Customer != nil {
			m.Options.ReportCustomer = *in.Customer
		}
		if in.Logo != nil {
			m.Options.ReportLogo = *in.Logo
		}
		m.save()
		m.mu.Unlock()
		m.tr.Event(trace.Info, "api", "the report's customer name or logo was changed", trace.F{"customer": in.Customer != nil, "logo": in.Logo != nil})
	} else if r.Method != http.MethodGet {
		fail(w, 405, errors.New("GET or POST"))
		return
	}
	m.mu.Lock()
	out := map[string]interface{}{"customer": m.Options.ReportCustomer, "logo": m.Options.ReportLogo}
	m.mu.Unlock()
	writeJSON(w, 200, out)
}

// logoURL marks a checked logo as safe to put into the page's img element.
func logoURL(s string) template.URL {
	if checkLogo(s) != nil {
		return ""
	}
	return template.URL(s)
}
