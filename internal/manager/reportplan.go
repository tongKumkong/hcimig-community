package manager

// The plan: what is to happen to the machines that are not cut over yet, as a page to
// print and to have approved before anything is switched off. It has the head, the look
// and the lines to sign of the report, and it says what hcimig holds already: the times
// that were chosen, how long a cutover takes by the copies so far, what stands in its
// way. Nobody fills anything in for it.

import (
	"bytes"
	"fmt"
	"html/template"
	"net/netip"
	"sort"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// reportAhead is what is known of a cutover that is still to come.
type reportAhead struct {
	At       time.Time // when it is to start
	From, To time.Time // without that: the window of its wave
	Secs     float64   // how long it takes until the new VM is on its own disk; 0: no copy says so
	Up       float64   // and then until its system is up; 0: not known
	Second   bool      // the second copy, which says so, is still to come
	// Of the plan only.
	After   string // what becomes of the source: keep | disconnect | shutdown | off (it is off)
	Late    bool   // that happens only after the final copy
	LeftOff bool   // the new VM is left off, as its source is off
	NoStart bool   // a person chose that hcimig does not start it
	ByHand  bool   // hcimig cannot start it: a person operates its destination
	Addrs   []string
	Risks   []reportRisk
}

// reportRisk: Kind is one of planRisks. What: which, where there is something to name.
type reportRisk struct{ Kind, What string }

// planRisks, in the order of the plan: what holds a cutover, then what to arrange before.
var planRisks = []string{"hold", "problem", "back", "nocopy", "unread", "added", "asis", "net", "taken", "addr", "attached", "licence"}

// aheadOf is nil for a machine that is cut over, or whose cutover has begun. m.mu held.
func (m *Manager) aheadOf(j *Job, plan bool) *reportAhead {
	if j.State == "done" || j.State == "cutover" || j.SourceHold != nil || j.HookHold != nil || j.GroupWait != nil {
		return nil
	}
	a := &reportAhead{}
	if at := m.plannedAt(j); at != nil {
		a.At = *at
	} else if w := m.Waves[j.Wave]; w != nil && w.WindowStart != nil && !m.waveWindowOver(j, time.Now()) {
		if a.From = *w.WindowStart; w.WindowEnd != nil {
			a.To = *w.WindowEnd
		}
	}
	if f := m.forecastWith(j, copiesForecast(j)); f != nil && f.Seconds > 0 {
		a.Secs, a.Up = f.Seconds, f.UpSeconds
	}
	copies := 0
	for i := range j.Passes {
		if p := &j.Passes[i]; p.OK && !p.Final {
			copies++
		}
	}
	a.Second = copies < 2
	if !plan {
		return a
	}
	src := m.Nodes[j.SourceNode]
	a.After, a.Late = j.after(), j.Params["shutdown_order"] == "after"
	if m.srcOffNow(j) || src != nil && src.Machine != nil && (src.Machine.BootImage || src.Machine.Platform == "image") {
		a.After = "off"
	}
	a.LeftOff, a.NoStart = j.FoundOff != nil, !j.StartDest
	if drv, err := m.driverFor(j); err == nil && drv.Manual() {
		a.ByHand = true
	}

	risk := func(kind, what string) { a.Risks = append(a.Risks, reportRisk{kind, what}) }
	roles, role := m.cutoverRoles(j)
	live, moment, stay := m.liveHoldOf(j), m.momentHoldOf(j), m.stayHoldOf(j)
	if role != nil && role.Holds || live != nil && live.Holds || moment != nil && moment.Holds || stay != nil && stay.Holds || j.emptyHoldOf() != nil {
		risk("hold", "")
	} else if m.scpCheckBeforeCutover(j, false) != nil {
		risk("hold", "SCP")
	}
	if lastCopy(j) == nil {
		risk("nocopy", "")
	}
	if u := j.Unreadable; u != nil && !u.Accepted {
		risk("unread", unreadableAmount(u.Bytes))
	}
	if l := m.disksAddedTo(j); len(l) > 0 {
		risk("added", disksSaid(l))
	}
	if os := m.notAdaptedAhead(j); os != "" {
		risk("asis", strings.Trim(os, "?"))
	}
	if j.needsAddress() {
		risk("net", "")
	}
	if m.addressTaken(j) {
		var ips []string
		for _, x := range m.takenAhead(j) {
			ips = append(ips, x.IP)
		}
		risk("taken", strings.Join(ips, ", "))
	}
	now := m.readdressed(j)
	was := make([]netip.Addr, 0, len(now))
	for x := range now {
		was = append(was, x)
	}
	sort.Slice(was, func(i, k int) bool { return was[i].Less(was[k]) })
	for _, x := range was {
		a.Addrs = append(a.Addrs, x.String()+" → "+strings.ReplaceAll(addrLines(now[x]), "\n", ", "))
	}
	if len(a.Addrs) > 0 {
		risk("addr", "")
	}
	if l := attachedAhead(j.Attached); len(l) > 0 {
		risk("attached", inventory.AttachedNames(l))
	}
	for _, x := range roles {
		if x.Kind == inventory.RoleLicence && x.Note != "" {
			risk("licence", x.Label)
		}
	}
	return a
}

// start: when it is planned (zero: no time is set). takes: how long it is expected to take,
// in seconds (0: not known).
func (a *reportAhead) start() time.Time {
	if a == nil {
		return time.Time{}
	}
	return a.At
}

func (a *reportAhead) takes() float64 {
	if a == nil || a.Secs <= 0 {
		return 0
	}
	return a.Secs + a.Up
}

type planRow struct {
	Start, End      string // End: of a window
	StartSub        string
	Name            string
	Subs            []string
	Takes, TakesSub string
	To, New         string
	Addrs           []string
	Old, OldSub     string
	at              time.Time
	group           string
	tier            int
}

type reportPlan struct {
	K, Pill, H, P string
	Tiles         []reportTile
	Risks         []reportNeed
	Rows          []planRow
	Steps, Back   []string
}

// plan makes it from the machines that are still to be cut over.
func (c reportCtx) plan(ms []*reportMachine) *reportPlan {
	w := c.w
	p := &reportPlan{K: rsOK, Pill: w["pl.k.ok"]}
	over, disks, timed, windows, noSecs, stuck := 0, 0, 0, 0, 0, 0
	var bytes int64
	var first, last, from, to time.Time // of the machines with a time, and of the windows of the others
	open := false                       // one of them has no end
	var longest float64
	longestOf, groups, hand := "", false, 0 // hand: new VMs that a person has to start
	dests := map[string]bool{}
	named := map[string][]reportKV{}
	for _, r := range ms {
		a := r.Ahead
		if a == nil {
			over++
			continue
		}
		disks, bytes = disks+len(r.Disks), bytes+r.DiskBytes
		row := planRow{Name: r.Name, Start: w["pl.unset"], Takes: w["pl.unknown"], To: c.destination(r), Addrs: a.Addrs, at: a.At, group: r.AppGroup, tier: r.AppTier}
		dests[row.To] = true
		switch {
		case !a.At.IsZero():
			row.Start = c.short(a.At)
			timed++
			if first.IsZero() || a.At.Before(first) {
				first = a.At
			}
			if a.At.After(last) {
				last = a.At
			}
		case !a.From.IsZero():
			row.at = a.From
			if row.Start, row.StartSub = c.f("pl.from", c.short(a.From)), w["pl.bywave"]; !a.To.IsZero() {
				row.Start, row.End = c.short(a.From)+" –", c.short(a.To)
			}
			windows++
			if from.IsZero() || a.From.Before(from) {
				from = a.From
			}
			if open = open || a.To.IsZero(); a.To.After(to) {
				to = a.To
			}
		}
		if t := a.takes(); t > 0 {
			row.Takes, row.TakesSub = c.dur(t), w["pl.until.on"]
			if a.ByHand || a.NoStart {
				row.TakesSub = w["pl.until.hand"]
			} else if a.Up > 0 {
				row.TakesSub = w["pl.until.up"]
			}
			if t > longest {
				longest, longestOf = t, r.Name
			}
		} else {
			if noSecs++; a.Second {
				row.TakesSub = w["pl.second"]
			}
		}
		if r.AppGroup != "" {
			groups = true
			row.Subs = append(row.Subs, r.AppGroup+" · "+w["g.tier"]+" "+tierText(r))
		}
		if len(r.Roles) > 0 && r.RoleNames != "" {
			row.Subs = append(row.Subs, r.RoleNames)
		}
		if r.PlanOwner != "" {
			row.Subs = append(row.Subs, c.f("pl.owner", r.PlanOwner))
		}
		if r.VMName != "" && r.VMName != r.Name {
			row.New = r.VMName
		}
		switch {
		case a.LeftOff:
			row.New = joinDot(row.New, w["pl.new.off"])
		case a.ByHand:
			hand++
			row.New = joinDot(row.New, w["pl.new.hand"])
		case a.NoStart:
			hand++
			row.New = joinDot(row.New, w["pl.new.nostart"])
		}
		if row.Old = w["pl.old."+a.After]; a.Late && (a.After == "shutdown" || a.After == "disconnect") {
			row.OldSub = w["pl.old.late"]
		}
		p.Rows = append(p.Rows, row)

		risks := a.Risks
		if r.Back != nil {
			risks = append(risks, reportRisk{"back", c.day(r.Back.At.In(c.z))})
		} else if why := c.problem(r); why != "" || r.failed() {
			risks = append(risks, reportRisk{"problem", orText(why, w["p.res.failed"])})
		}
		held := false
		for _, x := range risks {
			named[x.Kind] = append(named[x.Kind], reportKV{r.Name, x.What})
			held = held || x.Kind == "hold" || x.Kind == "problem" || x.Kind == "back"
		}
		if held {
			stuck++
		}
	}
	for _, k := range planRisks {
		if l := named[k]; len(l) > 0 {
			nd := reportNeed{K: rsWarn, T: w["pl.r."+k], Why: w["pl.r."+k+".d"], Chips: l}
			if k == "hold" || k == "problem" || k == "unread" {
				nd.K = rsBad
			}
			p.Risks = append(p.Risks, nd)
		}
	}
	sort.SliceStable(p.Rows, func(i, k int) bool {
		a, b := p.Rows[i], p.Rows[k]
		switch {
		case !a.at.Equal(b.at):
			return !a.at.IsZero() && (b.at.IsZero() || a.at.Before(b.at))
		case a.group != b.group:
			return a.group != "" && (b.group == "" || a.group < b.group)
		case a.tier != b.tier:
			return a.tier < b.tier
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})

	n := len(p.Rows)
	if n == 0 {
		p.K, p.Pill, p.H = rsNone, w["pl.k.none"], w["pl.nothing"]
		return p
	}
	where := p.Rows[0].To
	if len(dests) > 1 {
		where = c.f("pl.dests", len(dests))
	}
	if p.H = c.f("pl.h", n, where); n == 1 {
		p.H = c.f("pl.h1", p.Rows[0].Name, where)
	}
	var say []string
	noTime := n - timed - windows
	switch {
	case timed == 0 && windows == 0:
	case timed == 0 && open:
		say = append(say, c.f("pl.when1", c.f("pl.from", c.short(from))))
	case timed == 0:
		say = append(say, c.f("pl.when1", c.f("pl.window", c.short(from), c.short(to))))
	case last.Equal(first):
		say = append(say, c.f("pl.when1", c.short(first)))
	default:
		say = append(say, c.f("pl.when", c.short(first), c.short(last)))
	}
	if timed > 0 && windows > 0 {
		say = append(say, c.f("pl.inwindow", windows))
	}
	if noTime > 0 {
		say = append(say, c.f("pl.notime", noTime))
	}
	if noSecs > 0 {
		say = append(say, c.f("pl.nosecs", noSecs))
	}
	switch {
	case stuck > 0:
		p.K, p.Pill, say = rsBad, w["pl.k.bad"], append(say, c.f("pl.stuck", stuck))
	case noTime+noSecs > 0:
		p.K, p.Pill = rsWarn, w["pl.k.warn"]
	}
	p.P = strings.Join(say, " ")

	count := reportTile{K: w["pl.t.machines"], V: numHTML(fmt.Sprint(n), "")}
	if over > 0 {
		count.D = c.f("pl.t.over", over)
	}
	start := reportTile{K: w["pl.t.first"], V: "—", D: w["pl.unset"]}
	switch hm := "15:04"; {
	case timed > 0 && (windows == 0 || first.Before(from)):
		start.V, start.D = template.HTML(template.HTMLEscapeString(c.day(first.In(c.z)))), first.In(c.z).Format(hm)
	case windows > 0:
		start.V, start.D = template.HTML(template.HTMLEscapeString(c.day(from.In(c.z)))), c.f("pl.t.earliest", from.In(c.z).Format(hm))
	}
	long := reportTile{K: w["pl.t.longest"], V: "—", D: w["pl.unknown"]}
	if longest > 0 {
		long.V, long.D = c.durHTML(longest), longestOf
	}
	p.Tiles = []reportTile{count, start, long, {K: w["p.t.data"], V: sizeHTML(bytes), D: c.f("pl.t.disks", disks)}}
	// Whoever approves it has to know that somebody must be there to start the new VM.
	second := w["pl.step.2"]
	if hand > 0 && hand == len(p.Rows) {
		second = w["pl.step.2.hand"]
	} else if hand > 0 {
		second += " " + c.f("pl.step.2.some", hand)
	}
	p.Steps = []string{w["pl.step.1"], second, w["pl.step.3"], w["p.n.apps"]}
	if groups {
		p.Steps = append(p.Steps, w["pl.step.group"])
	}
	p.Back = []string{w["pl.back.1"], w["pl.back.2"], w["pl.back.3"]}
	return p
}

// renderPlan makes the page.
func renderPlan(ms []*reportMachine, lang, version string, now time.Time, opt reportOptions) ([]byte, error) {
	lang = reportLang(lang)
	c := reportCtx{w: reportWords[lang], z: opt.zone()}
	tmpl, err := c.template(now)
	if err != nil {
		return nil, err
	}
	w := c.w
	top := c.head(lang, version, now, opt)
	kind := "p.kind." + orText(opt.Kind, "all")
	if opt.Solo {
		kind = "p.kind.machine"
		if len(ms) == 1 {
			opt.Name = ms[0].Name
		}
	}
	top["Title"], top["Eyebrow"], top["H1"] = w["pl.title"], w["pl.title"]+" · "+w[kind], opt.Name
	if opt.Name == "" {
		top["Eyebrow"], top["H1"] = w[kind], w["pl.title"]
	}
	plan := c.plan(ms)
	top["Sub"] = joinDot(append([]string{c.f("p.s.machines", len(plan.Rows))}, c.onlyWords(opt)...)...)
	if len(opt.Paper.Sign) == 0 {
		if top["Sign"] = []string{w["pl.sign.a"], w["pl.sign.bs"]}; opt.Solo {
			top["Sign"] = []string{w["pl.sign.a"], w["p.sign.b"]}
		}
	}
	top["Plan"], top["Foot"] = plan, w["pl.foot"]
	var b bytes.Buffer
	for _, part := range []string{"head", "plan", "bottom"} {
		if err := tmpl.ExecuteTemplate(&b, part, top); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}
