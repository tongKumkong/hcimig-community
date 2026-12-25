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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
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
	// Groups: the application groups of the machines in the report, with
	// what their cutover did (reportGroups).
	Groups []reportGroup
	// Solo: the report of one machine alone (job=). Kind, Name: what a
	// report of several is of (wave | group | all, and the wave's or
	// group's name). Brief: only the machines that are not closed get a page
	// of their own after the list (what the manager serves unless full=1 is
	// asked); otherwise every machine does.
	Solo       bool
	Kind, Name string
	Brief      bool
}

// reportGroup is one application group in the report: its machines by
// tier, and its cutover (the one that runs, or the last).
type reportGroup struct {
	Name, Note string
	Asked      time.Time
	By         string
	Ended      time.Time
	// Result: done | given-up | not-started | held | run.
	Result, Why string
	Decisions   []string
	Machines    []reportGroupMachine
	// Holds: when it was held for a person, and for how long.
	Holds []GroupHoldSpan
	// Away: how long the service was away, tier by tier and for the whole
	// stack: from the first source of it that went off (or whose writes
	// stayed paused until then) to the last new VM counted as up.
	Tiers []reportGroupTier
	Away  reportSpan
}

// reportSpan: from, to and how long (zero: not known).
type reportSpan struct {
	From, To time.Time
	Secs     float64
}

func (s *reportSpan) widen(from, to time.Time) {
	if from.IsZero() || to.IsZero() || to.Before(from) {
		return
	}
	if s.From.IsZero() || from.Before(s.From) {
		s.From = from
	}
	if to.After(s.To) {
		s.To = to
	}
	s.Secs = s.To.Sub(s.From).Seconds()
}

type reportGroupTier struct {
	Tier int
	Away reportSpan
}

type reportGroupMachine struct {
	ID, Name, State string
	Tier            int
	// Status: memberStatus, "" when it had no part in the cutover.
	Status, Note, UpHow string
	Started, Up         time.Time
	// Moment: when its final copy's view of the source was taken, and how
	// (moments.go); PausedSecs: how long its writes were paused for that
	// copy (until it was off, where the pause was kept); RanOnSecs: how
	// long it ran on after the copy before it went off (-1: not known).
	Moment     time.Time
	MomentHow  string
	PausedSecs float64
	RanOn      *RanOn
}

// awayFrom: when a member's source stopped serving: its services were
// stopped, its writes paused until it was off (the pause kept), or it went
// off. Zero: not known, or it stays on.
func awayFrom(j *Job, mem *GroupMember) time.Time {
	switch {
	case j.SvcDownAt != nil && len(j.SrcSvcStopped)+len(j.SvcLeftStopped) > 0:
		return *j.SvcDownAt
	case j.RanOn != nil && j.RanOn.Kept:
		return j.RanOn.From
	case j.RanOn != nil && !j.RanOn.To.IsZero():
		return j.RanOn.To
	case (j.OffBeforeFinal != "" || j.SrcOffFirst || j.SrcNetOffFirst) && mem.FinalAsked != nil:
		return *mem.FinalAsked
	}
	return time.Time{}
}

// reportGroups: the groups that the machines of a report are in, by name.
// A machine that was archived is listed from the report's own record.
// m.mu held.
func (m *Manager) reportGroups(ms []*reportMachine) []reportGroup {
	by := map[string]*reportGroup{}
	var names []string
	for _, r := range ms {
		if r.AppGroup == "" {
			continue
		}
		g := by[r.AppGroup]
		if g == nil {
			g = &reportGroup{Name: r.AppGroup}
			by[r.AppGroup] = g
			names = append(names, r.AppGroup)
			if ag := m.AppGroups[r.AppGroup]; ag != nil {
				g.Note = ag.Note
				if c := ag.Cut; c != nil {
					g.Asked, g.By, g.Why, g.Decisions, g.Holds = c.Asked, c.By, c.Why, c.Decisions, c.Holds
					g.Result = "run"
					switch {
					case c.Ended != nil:
						g.Ended, g.Result = *c.Ended, c.Phase
					case c.Hold != nil:
						g.Result, g.Why = "held", c.Hold.Text
						if c.Hold.Name != "" {
							g.Why = c.Hold.Name + ": " + c.Hold.Text
						}
					}
				}
			}
		}
		rm := reportGroupMachine{ID: r.ID, Name: r.Name, State: r.State, Tier: r.AppTier}
		if rm.Tier < 1 {
			rm.Tier = 1
		}
		if ag := m.AppGroups[r.AppGroup]; ag != nil && ag.Cut != nil {
			if mem, j := ag.Cut.Members[r.ID], m.Jobs[r.ID]; mem != nil && j != nil {
				rm.Status, rm.Note, rm.UpHow = memberStatus(ag.Cut, mem, j), mem.Out, mem.UpHow
				if mem.Err != "" {
					rm.Note = mem.Err
				}
				if mem.Started != nil {
					rm.Started = *mem.Started
				}
				if mem.Up != nil {
					rm.Up = *mem.Up
				}
				if mem.Moment != nil {
					rm.Moment, rm.MomentHow = *mem.Moment, mem.MomentHow
				}
				if j.RanOn != nil {
					ro := *j.RanOn
					rm.RanOn = &ro
				}
				if mem.Moment != nil && mem.MomentHow == momentSteps["source.freeze"] || j.RanOn != nil && j.RanOn.Kept && !j.RanOn.Net {
					rm.PausedSecs = pausedSecs(j)
				}
				if from := awayFrom(j, mem); !from.IsZero() && mem.Up != nil && memberStatus(ag.Cut, mem, j) == "up" {
					g.Away.widen(from, *mem.Up)
					t := g.tier(mem.Tier)
					t.Away.widen(from, *mem.Up)
				}
			}
		}
		g.Machines = append(g.Machines, rm)
	}
	sort.Strings(names)
	out := make([]reportGroup, 0, len(names))
	for _, n := range names {
		g := by[n]
		sort.Slice(g.Tiers, func(a, b int) bool { return g.Tiers[a].Tier < g.Tiers[b].Tier })
		sort.Slice(g.Machines, func(a, b int) bool {
			if g.Machines[a].Tier != g.Machines[b].Tier {
				return g.Machines[a].Tier < g.Machines[b].Tier
			}
			return g.Machines[a].Name < g.Machines[b].Name
		})
		out = append(out, *g)
	}
	return out
}

// tier: the group's line for one tier (made when first asked).
func (g *reportGroup) tier(n int) *reportGroupTier {
	for i := range g.Tiers {
		if g.Tiers[i].Tier == n {
			return &g.Tiers[i]
		}
	}
	g.Tiers = append(g.Tiers, reportGroupTier{Tier: n})
	return &g.Tiers[len(g.Tiers)-1]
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
	return t.In(z).Format("2006-01-02 15:04:05") + LocalTimes(line[len(form):], z, t)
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
	// Msg: what the step said when it ended well (clipped). The page reads
	// from it whether the source went off before the final copy (offFirstMark).
	Msg string
	// Released: the line of a look at the source made when a cutover held
	// by its hook was released (srcLookedAtRelease): kept beside the
	// source's own line of the same step.
	Released bool
}

// fieldTrue: the event's field k is true (a stored event's fields come
// back from JSON as plain values).
func fieldTrue(f map[string]interface{}, k string) bool {
	v, _ := f[k].(bool)
	return v
}

// offFirstMark is in the line of "power.source-off" for a source that was
// shut down or taken off the network before its final copy (manager.go).
const offFirstMark = "before the final copy"

// reportFact is one notable step of the record after the final copy began:
// the look for the source's address, a hook, the source's free space, the
// group's order. The page's lines rest on them (reportpage.go).
type reportFact struct {
	At   time.Time
	Step string
	Ph   string // ok | fail | skip | "" (a plain line)
	Warn bool   // written as a warning or an error
	Msg  string
}

var reportFactSteps = map[string]bool{
	"finalize.starts": true, "address.look": true, "source.space": true, "hook.before-cutover": true, "hook.before-start": true, "hook.after-cutover": true,
	"group.wait": true, "group.hold": true, "group.start": true, "group.up": true, "group.give-up": true,
	"power.source-on": true, // a source put back after its final copy (reportMachine.ranAgain)
}

// reportFactsMax: the facts kept of one machine (the latest).
const reportFactsMax = 40

// trailFacts picks the facts of a cutover from the job's stored events:
// those of its final copy (number pass) and those written after it began.
func trailFacts(evs []trace.Event, pass int, since time.Time) []reportFact {
	var out []reportFact
	for i := range evs {
		e := &evs[i]
		if !reportFactSteps[e.Step] || (e.Ph != trace.PhOK && e.Ph != trace.PhFail && e.Ph != trace.PhSkip && e.Ph != "" && !(e.Ph == trace.PhStart && e.Step == "power.source-on")) {
			continue
		}
		at := e.RT
		if at.IsZero() {
			at = e.T
		}
		if e.Pass != pass && (since.IsZero() || at.Before(since)) {
			continue
		}
		msg := e.Msg
		if e.Ph == trace.PhFail && e.Err != "" && msg == "" {
			msg = e.Err
		}
		step := e.Step
		if step == "power.source-on" && fieldTrue(e.F, "was_off") {
			// Going back left it off, as it was before the cutover:
			// "Source started again" was false (the lab, release 145).
			step = "power.source-leftoff"
		}
		if step == "power.source-on" && (fieldTrue(e.F, "was_running") || fieldTrue(e.F, "already_connected")) {
			// Found as it should be: nothing
			// was started or connected (the lab, release 148).
			step = "power.source-wasback"
		}
		out = append(out, reportFact{At: at, Step: step, Ph: e.Ph, Warn: trace.LevelRank(e.Level) >= trace.LevelRank(trace.Warn), Msg: clip(trace.Redact(msg), 400)})
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].At.Before(out[b].At) })
	if len(out) > reportFactsMax {
		out = out[len(out)-reportFactsMax:]
	}
	return out
}

// reportTrailCache keeps what was read from the stored steps of a machine
// until its record changes: a report of thousands of machines reads each
// machine's steps once, not at every download.
type reportTrailCache struct {
	mu sync.Mutex
	m  map[string]reportTrailEntry
}

type reportTrailEntry struct {
	mark  string
	steps []reportStep
	facts []reportFact
}

// reportTrails reads, for every machine whose final copy ended well, the
// steps of its cutover and the facts after them. Not under m.mu: it reads
// files. The machines are the report's own copies.
func (m *Manager) reportTrails(ms []*reportMachine) {
	if m.store == nil {
		return
	}
	c := &m.trails
	for _, r := range ms {
		if r.FinalNo <= 0 || (!r.Done && !r.FinalOK) {
			continue
		}
		c.mu.Lock()
		e, ok := c.m[r.ID]
		c.mu.Unlock()
		if !ok || e.mark != r.mark || r.mark == "" {
			evs, _ := m.store.trail(r.ID, trailQuery{Level: trace.NormLevel("info"), Limit: 20000})
			if len(evs) == 0 {
				continue // the steps are no longer kept: the page says "not known"
			}
			e = reportTrailEntry{mark: r.mark, steps: cutoverSteps(evs, r.FinalNo), facts: trailFacts(evs, r.FinalNo, r.FinalStart)}
			c.mu.Lock()
			if c.m == nil || len(c.m) > 50000 {
				c.m = map[string]reportTrailEntry{}
			}
			c.m[r.ID] = e
			c.mu.Unlock()
		}
		r.Steps, r.Trail, r.TrailRead = e.steps, e.facts, true
	}
}

// reportStepOrder: the steps of a cutover a report names, in no order (the
// events' own times order them). Everything else in the trail (API calls,
// progress, the steps inside the adaptation) is detail for the trail.
var reportStepNames = map[string]bool{
	"pass.start": true, "source.freeze": true, "source.moment": true, "source.vss": true, "source.snapshot": true, "disk.send": true,
	"source.snapshot-remove": true, "source.thaw": true, "finalize": true, "pass.done": true, "cleanup.agent": true,
	"boot.switch-to-disk": true, "power.source-off": true, "power.dest-on": true, "power.dest-net": true, "tools.load": true,
	"source.services": true, // the services stopped on a Windows source before the final copy (winsource.go)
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
		if s.Result == "ok" {
			s.Msg = clip(trace.Redact(e.Msg), 300)
		}
		s.Released = fieldTrue(e.F, "released")
		if s.Step == "power.source-off" && s.Result == "ok" && fieldTrue(e.F, "was_off") {
			// Off already, not shut down by hcimig: "Source shut down" was
			// false (the lab, release 145).
			s.Step = "power.source-wasoff"
		}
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
		if roles[i] == "manager" && fromSource[s.Step] && s.Result == "ok" && !s.Released && (s.Step == "power.source-off" || s.Step == "cleanup.agent") {
			continue
		}
		kept = append(kept, s)
	}
	sort.SliceStable(kept, func(a, b int) bool { return kept[a].At.Before(kept[b].At) })
	// "Writes on the source held": from the start of the freeze to the end
	// of its release, not the time the freeze step itself took (lab,
	// 2026-12-10: 2 s said, about 14.5 s held; empty when the step took
	// under a second).
	for i := range kept {
		if kept[i].Step != "source.freeze" || kept[i].Result != "ok" {
			continue
		}
		from := kept[i].At.Add(-time.Duration(kept[i].Seconds * float64(time.Second)))
		for k := i + 1; k < len(kept); k++ {
			if kept[k].Step == "source.thaw" && kept[k].Result == "ok" {
				if held := kept[k].At.Sub(from).Seconds(); held > kept[i].Seconds {
					kept[i].Seconds = held
				}
				break
			}
		}
	}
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
	case head == "network=platform":
		return w["a.net.platform"]
	case head == "network=not-restored":
		return fmt.Sprintf(w["a.net.not"], paren)
	case head == "network=off":
		return fmt.Sprintf(w["a.net.off"], orText(paren, "—"))
	case strings.HasPrefix(head, "initramfs="):
		k := "a.initrd"
		if rest == "failed" {
			k += ".not"
		}
		return fmt.Sprintf(w[k], strings.TrimPrefix(head, "initramfs="))
	case head == "adapted=as-is":
		return w["a.asis"]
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
		wrongMethod(w, "GET or POST")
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

// decisionText writes a decision of a held group cutover (GroupCut.decided:
// "2006-01-02 15:04:05Z <who>: <what>") in the report's zone and, where the
// report's language has them, its words (the Thai report kept them in
// English: lab, 2026-12-11). Names of machines and people stay as they are.
func decisionText(d string, w map[string]string, z *time.Location) string {
	const form = "2006-01-02 15:04:05Z"
	if len(d) > len(form) {
		if t, err := time.Parse(form, d[:len(form)]); err == nil && z != nil {
			d = t.In(z).Format("2006-01-02 15:04:05") + d[len(form):]
		}
	}
	i := strings.Index(d, ": ")
	if i < 0 {
		return d
	}
	head, what := whoText(d[:i+2], w), d[i+2:]
	// The longest known beginning wins ("go on without waiting for" before
	// "go on without").
	best := ""
	for k := range w {
		if p := strings.TrimPrefix(k, "gd."); p != k && strings.HasPrefix(what, p) && len(p) > len(best) {
			best = p
		}
	}
	if best == "" {
		return d
	}
	return head + w["gd."+best] + groupWords(what[len(best):], w)
}

// pausedSecs: how long the source's writes were paused for its last final
// copy: until it was off where the pause was kept, else until they were let
// go (0: not known, or still paused). The group report and the machine's
// own page show this same figure (the lab, release 141: only the group's
// did).
func pausedSecs(j *Job) float64 {
	switch {
	case j.RanOn != nil && j.RanOn.Net:
		return 0 // its network was shut, not its writes paused
	case j.RanOn != nil && j.RanOn.Kept:
		return j.RanOn.Seconds
	case j.FinalMoment != nil && j.FinalLetGo != nil && j.WritesPaused == nil:
		return j.FinalLetGo.Sub(*j.FinalMoment).Seconds()
	}
	return 0
}

// whoText: who asked or decided, in the report's words where the record
// names no person ("an admin": the console's admin; "account noi"). The
// Thai report said "by an admin" in English (the lab, release 141).
func whoText(s string, w map[string]string) string {
	if t := w["g.who.admin"]; t != "" {
		s = strings.Replace(s, "an admin", t, 1)
	}
	if t := w["g.who.account"]; t != "" {
		s = strings.Replace(s, "account ", t, 1)
	}
	return s
}

// groupPhrases: the fixed words of what a group's record says of a member
// (why it was left out, why the group was held), longest first; the
// report's word table has each under "gw.<phrase>" ("^" first: only at the
// start). What comes from elsewhere (a copy's own error, a machine's
// detail) stays as it was written. The Thai report said them in English
// (the lab, release 142). The second half is how earlier releases
// wrote them: the record of a cutover keeps its words.
var groupPhrases = []string{
	"its new VM was not started: its source has not confirmed that the services stopped on it stay stopped (see the machine's page). It starts by itself when the source has",
	"its new VM runs without its network: its source is not confirmed off (see the machine's page). It is connected by itself when the source is off",
	"its new VM was not started: its source is not confirmed off (see the machine's page). It starts by itself when the source is off",
	"its source worked on for too long after the final copy, so its new VM does not go on by itself: decide on the machine's page",
	"), and what they write is not on the new VM. Go on without it, and cut it over again when the group is through",
	"its new VM was not started: the services stopped for its final copy run again on its source (",
	"its new VM was not started: its source was started after the final copy, not by hcimig (",
	"somebody went back from its cutover: its new VM is off and its source works again",
	". It is a domain controller: its new VM cannot be started from that copy",
	"; or start it from that copy anyway, on the machine's page",
	"its cutover did not go on: the machine's log says why",
	". The machines after it were not started",
	" after the first machine was: ",
	". The machines after it wait",
	" ago and is not up yet: ",
	"its new VM was started ",
	"; see the machine's page)",
	"^not ready ",

	"its new VM was NOT started: its source is not confirmed off (see the machine's page). It starts by itself when the source's word comes; the tiers after it wait",
	"its cutover did not go on: see the machine's record",
	"its copy before the cutover cannot reach the new VM, retrying since ",
	"its copy before the cutover could not reach the new VM",
	"(its copy still tries by itself: waited for another ",
	"its copy before the cutover failed: ",
	"its copy before the cutover failed",
	"the machine was removed from hcimig",
	". The tiers after it were not started",
	" ago and not counted as up: ",
	" after the first one was: ",
	" machine(s) are not ready ",
	"its new VM could not be started: ",
	" (the group's hold time is ",
	"; hcimig tries again at ",
	"it was not ready (",
	"; no progress for ",
	" (failing for ",
	" by itself)",
	"^left out by ",
	"^started ",
}

var attemptOf = regexp.MustCompile(`\battempt (\d+) of (\d+)\b`)

// groupWords: s in the report's words where they are known (see
// groupPhrases), with who did it (whoText).
func groupWords(s string, w map[string]string) string {
	for _, p := range groupPhrases {
		t := w["gw."+p]
		if t == "" {
			continue
		}
		if strings.HasPrefix(p, "^") {
			if strings.HasPrefix(s, p[1:]) {
				s = t + s[len(p)-1:]
			}
			continue
		}
		s = strings.ReplaceAll(s, p, t)
	}
	if f := w["gw.attempt"]; f != "" {
		s = attemptOf.ReplaceAllString(s, strings.NewReplacer("%1", "${1}", "%2", "${2}").Replace(f))
	}
	return whoText(s, w)
}

// upHowText: why a machine of a group counted as up (memberUp), in the
// report's words where they are known; what a check row added after ": "
// stays as the check wrote it.
func upHowText(u string, w map[string]string) string {
	head, rest := u, ""
	if i := strings.Index(u, ": "); i >= 0 {
		head, rest = u[:i], u[i:]
	}
	if t := w["gup."+head]; t != "" {
		return t + rest
	}
	return u
}
