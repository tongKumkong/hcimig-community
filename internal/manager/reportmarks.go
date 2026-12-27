package manager

// The open points of the migration report, and a person's ticks on them.
//
// The report names what a person has to do on machines that were cut over: what the
// check after the cutover found, what nothing could confirm, and what hcimig leaves
// open on a machine (BitLocker to turn on again, a replication to look at). Whoever had
// done it could tell hcimig so for a machine as a whole only, one by one, and only
// where that check exists; the rest could be ticked on paper. A report was never ready
// to hand over (the owner, 2026-12-25). What is no finding of a machine is no point:
// see reportMachine.follow.
//
// A point has one key, the same in every language and on every machine it is found
// on, so that all machines with the same open point can be ticked at once, with a
// note. The report, the Excel file and the console then show it as done, by whom and
// when.
//
//   - What needs a look is settled in the check after the cutover
//     (AfterCheck.Settled), and so the machine's result changes everywhere. The tick
//     covers what was found: when that statement is put right and is found wrong
//     again later, the point is open again.
//   - "Check that the new system is up" is a person's word on the whole machine
//     (checkword.go), also for one cut over by a version that made no check.
//   - The follow-ups are on the job (Job.Marks). They change no result.
//
// All of it goes into the archive with the machine. A new cutover begins anew.
//
//	GET  /api/migration-report/open    the points of the machines a report would hold
//	POST /api/migration-report/marks   ticks them, or takes ticks back
//
// Both take the report's own selection (job, wave, app_group), the filters of
// GET /api/machines, and done=1 for machines that are cut over only.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"hcimig/internal/trace"
)

// PointMark is a person's word that one open point of a machine is done.
type PointMark struct {
	Key  string    `json:"key"`
	By   string    `json:"by,omitempty"` // the account's name
	At   time.Time `json:"at"`
	Note string    `json:"note,omitempty"`
}

func markOf(l []PointMark, key string) *PointMark {
	for i := range l {
		if l[i].Key == key {
			return &l[i]
		}
	}
	return nil
}

// withMark: the list with this mark in it, in place of an earlier one of the same
// key; withoutMark: the list without the key. Both leave l as it is: a report that is
// being made may read it.
func withMark(l []PointMark, mk PointMark) []PointMark {
	return append(withoutMark(l, mk.Key), mk)
}

func withoutMark(l []PointMark, key string) []PointMark {
	var out []PointMark
	for _, x := range l {
		if x.Key != key {
			out = append(out, x)
		}
	}
	return out
}

// settled: a person's word covers what this statement of the check found: the word
// on the whole machine, or a tick on this finding alone.
func (c *AfterCheck) settled(key string) bool {
	return c.Person.settles(key) || markOf(c.Settled, key) != nil
}

// The keys of the points that decide a machine's result.
const (
	ptUp   = "up"      // its system is up: the word on the whole machine
	ptGone = "up.gone" // the same where the platform no longer has the new VM,
	ptOff  = "up.off"  // where hcimig did not start it, as chosen,
	ptHand = "up.hand" // and at a destination that a person operates
	ptLook = "look."   // and the key of a statement that needs a look
)

// isUp: the word on the whole machine, in one of these cases.
func isUp(key string) bool { return key == ptUp || strings.HasPrefix(key, ptUp+".") }

// ptAll is every open point of the machines a report is of.
const ptAll = "*"

// ptVariants: findings of one statement that ask for something else than the
// statement itself.
var ptVariants = map[string]string{"answers.unseen": rowAnswers, "source.goneback": "source", "started.gone": rowStarted,
	"source." + foundOnAgain: "source", "source." + foundNotShut: "source"}

// lookRow is the statement a point "look.…" is about.
func lookRow(key string) string {
	k := strings.TrimPrefix(key, ptLook)
	return orText(ptVariants[k], k)
}

// reportPoint is one thing a machine that is cut over leaves to a person, in the
// words of one language.
type reportPoint struct {
	Key  string
	Look bool   // it decides the machine's result; else a follow-up
	K    string // of a point that decides: rsBad, or rsWarn for one nothing has confirmed
	T    string
	Many string // the same without what only this machine has in it; empty: T is that
	Sub  string // one line under it
	Why  string // what was found
	Mark *PointMark
	said bool // reportMachine.todo has it, but the statements above say it already
	note bool // advice, or a state that somebody chose: nothing to do on this machine
}

func (p *reportPoint) general() string { return orText(p.Many, p.T) }

// title: the point in a few words, for a list, and what is left to say under it.
func (p *reportPoint) title(w map[string]string) (string, string) {
	k, name := p.Key, ""
	if i := strings.IndexByte(k, ':'); i > 0 {
		k, name = k[:i], k[i+1:]
	}
	s := w["pt."+k]
	if s == "" && strings.HasPrefix(k, "db.") {
		s = w["pt.db"]
	}
	if s == "" || p.Look {
		return p.general(), p.Sub
	}
	if strings.Contains(s, "%s") {
		s = fmt.Sprintf(s, name)
	}
	return s, strings.TrimSpace(p.general() + " " + p.Sub)
}

// pointOrder: the follow-ups in the order in which they matter: what the people who
// use the machine notice first, then what protects it, then what is tidied up.
var pointOrder = []string{"fromcopy", "attached", "usb", "newdisk", "powercut", "old", "rolesblind", "mac", "ip", "bitlocker", "samename", "second", "db", "tools", "licence", "ide", "oldtools", "testvm"}

func pointRank(key string) int {
	if i := strings.IndexAny(key, ".:"); i > 0 {
		key = key[:i]
	}
	for i, k := range pointOrder {
		if k == key {
			return i
		}
	}
	return len(pointOrder)
}

// points: what a machine leaves to a person, the points that decide its result
// first; those that are ticked have their mark. gs: its statements (checks).
func (c reportCtx) points(r *reportMachine, gs []reportRowGroup) []reportPoint {
	if !r.Done {
		return nil
	}
	w := c.w
	var out []reportPoint
	for _, g := range gs {
		for _, x := range g.Rows {
			if x.K != rsBad && (x.K != rsSeen || x.Mark == nil) || x.Key == "app" {
				continue
			}
			key := x.Key
			switch {
			case x.Key == rowAnswers && r.Check != nil && unseenRow(r.Check.row(rowAnswers)):
				key = "answers.unseen"
			case x.Key == "source" && r.cameBack():
				key = "source.goneback"
			case x.Key == "source" && r.OldLater.Found != "":
				key = "source." + r.OldLater.Found
			case x.Key == rowStarted && r.Tools == "vm-gone":
				key = "started.gone"
			}
			p := reportPoint{Key: ptLook + key, Look: true, K: rsBad, T: needTitle(w, r, x), Why: x.Ev, Mark: x.Mark}
			if x.Key == "adapt" && len(r.AdaptWarn) > 0 {
				p.Why = strings.Join(r.AdaptWarn, " · ")
			}
			p.Why = strings.TrimSuffix(p.Why, hookAfterDo)    // its title says that
			if len(out) > 0 && out[len(out)-1].Key == p.Key { // two statements about one thing (a machine with two roles)
				out[len(out)-1].Why += " " + p.Why
				continue
			}
			out = append(out, p)
		}
	}
	up := reportPoint{Key: ptUp, Look: true, K: rsWarn, T: w["p.need.pending"], Why: w["p.need.pending.why"]}
	gone := r.Tools == "vm-gone"
	if st := r.Check.row(rowStarted); gone {
		up.Key, up.T = ptGone, w["p.need.gone"]
	} else if st != nil && st.State == rowUnknown && r.Driver == "manual" {
		up.Key, up.T = ptHand, w["p.need.start.hand"]
	} else if st != nil && st.State == rowUnknown {
		up.Key, up.T = ptOff, w["p.need.start"]
	}
	// A new VM that waits for a person to start it needs that also where another check found something.
	byHand := (up.Key == ptHand || up.Key == ptOff) && r.Done && r.Back == nil && !r.newOff() && r.Check.State == checkPending
	switch ck := r.Check; {
	case resultOf(r, gs) == resPending || byHand:
		switch {
		case gone:
			up.Why = w["p.need.gone.why"]
		case up.Key == ptHand:
			up.Why = c.fromRecord(r.Detail)
		case up.Key == ptOff:
			up.Why = w["p.need.start.why"]
		case ck == nil || ck.ByWord:
			up.Why = w["p.up.nocheck"]
		case ck.Why != "":
			up.Why = c.fromRecord(ck.Why)
		}
		out = append(out, up)
	case ck != nil && ck.Person != nil && ck.Person.Was == checkPending:
		up.Why, up.Mark = "", ck.Person.mark(up.Key)
		out = append(out, up)
	}
	var l []reportPoint
	for _, p := range r.follow(w) {
		if p.said || p.note {
			continue
		}
		if p.Mark = markOf(r.Marks, p.Key); p.Mark == nil && strings.HasPrefix(p.Key, "ip") &&
			(gone || r.Check != nil && r.Check.Person != nil || len(out) > 0 && isUp(out[len(out)-1].Key)) {
			// Who says that the new VM is in order has seen that it is reached; where
			// nothing has confirmed that its system is up, both are one look at it.
			continue
		}
		l = append(l, p)
	}
	sort.SliceStable(l, func(a, b int) bool { return pointRank(l[a].Key) < pointRank(l[b].Key) })
	return append(out, l...)
}

// mark: the word on the whole machine as the tick of one point.
func (w *CheckWord) mark(key string) *PointMark {
	return &PointMark{Key: key, By: w.By, At: w.At, Note: w.Note}
}

// ---------------------------------------------------------------------------
// The points of many machines

// openMachine is one machine with a point.
type openMachine struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Archived bool       `json:"archived,omitempty"`
	Why      string     `json:"why,omitempty"` // what was found, or the point's text where it names what only this machine has
	Done     *time.Time `json:"done,omitempty"`
	By       string     `json:"by,omitempty"`
	Note     string     `json:"note,omitempty"`
	// Word: it is done by the person's word on the whole machine: taking it back
	// takes that word back.
	Word bool `json:"word,omitempty"`
}

// openPoint is one point, with the machines that have it.
type openPoint struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // look | check | todo
	Text string `json:"text"`
	Sub  string `json:"sub,omitempty"`
	Open int    `json:"open"`
	Done int    `json:"done"`
	// Machines: those it is open on first; More: how many are not listed.
	Machines []openMachine `json:"machines"`
	More     int           `json:"more,omitempty"`
	full     string        // the whole instruction, for the paper: Text is a short title in a list
}

// openReport is the answer of GET /api/migration-report/open.
type openReport struct {
	Name        string `json:"name,omitempty"` // the machine, when it was asked for one (job=)
	Machines    int    `json:"machines"`
	CutOver     int    `json:"cut_over"`
	NotFinished int    `json:"not_finished"`
	Checked     int    `json:"checked"`
	Look        int    `json:"look"`
	Pending     int    `json:"pending"`
	LeftOff     int    `json:"left_off"`
	// Open, Done: points, counted on every machine that has them.
	Open   int          `json:"open"`
	Done   int          `json:"done"`
	Points []*openPoint `json:"points"`
}

// openListed: the machines named for one point.
const openListed = 200

// openSum puts the machines' points together. listed: how many machines to name for
// each point, open ones first.
type openSum struct {
	openReport
	c      reportCtx
	listed int
	by     map[string]*openPoint
	rank   map[string]int
	done   map[string][]openMachine // named after those it is open on
	late   []string                 // the machines the platform can say more of (latelook.go)
}

func (c reportCtx) openSum(listed int) *openSum {
	return &openSum{openReport: openReport{Points: []*openPoint{}}, c: c, listed: listed, by: map[string]*openPoint{}, rank: map[string]int{}, done: map[string][]openMachine{}}
}

// add counts one machine: gs its statements, res its result.
func (o *openSum) add(r *reportMachine, gs []reportRowGroup, res string) {
	o.Machines++
	switch res {
	case resChecked:
		o.Checked++
	case resLook:
		o.Look++
	case resPending:
		o.Pending++
	case resOff:
		o.LeftOff++
	default:
		o.NotFinished++
		return
	}
	o.CutOver++
	pts := o.c.points(r, gs)
	if r.mark != "archived" && lateWants(pts) {
		o.late = append(o.late, r.ID)
	}
	for _, p := range pts {
		g := o.by[p.Key]
		if g == nil {
			g = &openPoint{ID: p.Key, Kind: "todo", Machines: []openMachine{}}
			g.Text, g.Sub = p.title(o.c.w)
			g.full = p.general()
			o.rank[p.Key] = 2 + pointRank(p.Key)
			if p.Look && p.K == rsBad {
				g.Kind, o.rank[p.Key] = "look", 0
			} else if p.Look {
				g.Kind, o.rank[p.Key] = "check", 1
			}
			o.by[p.Key], o.Points = g, append(o.Points, g)
		}
		om := openMachine{ID: r.ID, Name: r.Name, Archived: r.mark == "archived", Why: p.Why}
		if p.Many != "" {
			om.Why = p.T
		}
		if p.Mark == nil {
			g.Open++
			o.Open++
			if len(g.Machines) < o.listed {
				g.Machines = append(g.Machines, om)
			}
			continue
		}
		at := p.Mark.At
		om.Done, om.By, om.Note = &at, p.Mark.By, p.Mark.Note
		om.Word = p.Look && (r.Check == nil || markOf(r.Check.Settled, lookRow(p.Key)) == nil)
		g.Done++
		o.Done++
		if len(o.done[p.Key]) < o.listed {
			o.done[p.Key] = append(o.done[p.Key], om)
		}
	}
}

// end puts the points in order: what needs a look, what nothing has confirmed, then the
// follow-ups in the order in which they matter.
func (o *openSum) end() *openReport {
	sort.SliceStable(o.Points, func(a, b int) bool {
		x, y := o.Points[a], o.Points[b]
		if o.rank[x.ID] != o.rank[y.ID] {
			return o.rank[x.ID] < o.rank[y.ID]
		}
		return x.Open+x.Done > y.Open+y.Done
	})
	for _, g := range o.Points {
		for _, om := range o.done[g.ID] {
			if len(g.Machines) < o.listed {
				g.Machines = append(g.Machines, om)
			}
		}
		g.More = g.Open + g.Done - len(g.Machines)
	}
	return &o.openReport
}

// ---------------------------------------------------------------------------
// Which machines

// reportOnly is one filter of the list of machines that a report was asked for with.
type reportOnly struct {
	Dim    string // q (the search), or one of machineDims
	Values []string
}

// reportPickOf reads which machines a report is asked for: one (job), a wave, an
// application group, those the list of machines shows with its filters, or all; of
// them only the ones that are cut over (done=1). For a named account, in its scope.
// only: the filters, for the head of the report. An empty wave has always meant "any";
// with list=1 it is the list's own filter for machines without a wave. Not under m.mu.
func (m *Manager) reportPickOf(q url.Values, acct *Account) (p reportPick, only []reportOnly) {
	p = reportPick{only: q.Get("job"), wave: q.Get("wave"), group: q.Get("app_group"), done: q.Get("done") == "1", acct: acct}
	if p.only != "" {
		return p, nil
	}
	if t := strings.TrimSpace(q.Get("q")); t != "" {
		only = append(only, reportOnly{"q", []string{t}})
	}
	for _, d := range machineDims {
		if vs := q[d]; len(vs) > 0 && d != "wave" {
			only = append(only, reportOnly{d, vs})
		}
	}
	if vs := q["wave"]; len(vs) > 1 || len(vs) == 1 && (len(only) > 0 || q.Get("list") == "1") {
		only = append(only, reportOnly{"wave", vs})
	}
	if len(only) == 0 {
		return p, nil
	}
	rows, _ := selectMachines(m.scopedSet(m.machines(), acct), machineQueryOf(&http.Request{URL: &url.URL{RawQuery: q.Encode()}}), false)
	p.wave, p.ids = "", map[string]bool{}
	for _, r := range rows {
		p.ids[r.ID] = true
	}
	return p, only
}

// onlyWords: the same in words, for the head of the report.
func (c reportCtx) onlyWords(opt reportOptions) []string {
	var out []string
	if opt.Done {
		out = append(out, c.w["p.f.done"])
	}
	for _, x := range opt.Only {
		var vs []string
		for _, v := range x.Values {
			if s := c.w["p.ff."+x.Dim+"."+v]; s != "" {
				vs = append(vs, s)
				continue
			}
			switch {
			case v == "":
				v = c.w["p.f.none"]
			case x.Dim == "site" && v == "local":
				v = c.w["p.f.local"]
			case x.Dim == "group":
				v = orText(c.w["p.fg."+v], v)
			case x.Dim == "platform":
				v = orText(c.w["plat."+v], v)
			case x.Dim == "cause":
				v = c.causeSaid(v)
			}
			vs = append(vs, clip(v, 80))
		}
		t := strings.Join(vs, ", ")
		if n := c.w["p.f."+x.Dim]; n != "" {
			t = n + ": " + t
		}
		out = append(out, t)
	}
	return out
}

// hReportOpen: GET /api/migration-report/open.
func (m *Manager) hReportOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	q := r.URL.Query()
	p, _ := m.reportPickOf(q, acctOf(r))
	p.light = true
	ms := m.reportMachines(p)
	if p.only != "" && len(ms) == 0 {
		fail(w, 404, errors.New("no such job"))
		return
	}
	m.reportTrails(ms)
	c := reportCtx{w: reportWords[reportLang(q.Get("lang"))], z: reportOptions{Zone: reportZone(q.Get("tz"))}.zone()}
	o := c.openSum(openListed)
	for _, r := range ms {
		gs := c.checks(r)
		o.add(r, gs, resultOf(r, gs))
	}
	m.lateAsk(o.late)
	m.oldLook(ms)
	if p.only != "" {
		o.Name = ms[0].Name
	}
	writeJSON(w, 200, o.end())
}

// ---------------------------------------------------------------------------
// The ticks

// MarksReq is the body of POST /api/migration-report/marks.
type MarksReq struct {
	// Points: the ids that GET /api/migration-report/open gives; "*": all of them.
	Points []string `json:"points"`
	// IDs: only these machines of the selection. Without them all that have the
	// point, and Expect is needed: how many points (each counted on every machine)
	// the order is about, as the caller saw it. When that is no longer so, nothing is
	// done.
	IDs    []string `json:"ids,omitempty"`
	Expect *int     `json:"expect,omitempty"`
	Note   string   `json:"note,omitempty"`
	Undo   bool     `json:"undo,omitempty"` // take the ticks back
}

// MarksResult says what was ticked (or taken back) and what was not.
type MarksResult struct {
	Points   int       `json:"points"`
	Machines int       `json:"machines"`
	Refused  []actItem `json:"refused"`
}

// marksOrder: the points of one machine an order is about.
type marksOrder struct {
	r    *reportMachine
	pts  []reportPoint
	left []string // the statements that need a look and are not among pts
	note string   // of the refused: why
}

func (m *Manager) hReportMarks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var req MarksReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		fail(w, 400, err)
		return
	}
	req.Note = strings.Join(strings.Fields(req.Note), " ")
	switch n := utf8.RuneCountInString(req.Note); {
	case len(req.Points) == 0:
		fail(w, 400, errors.New("say which points (points): the ids of GET /api/migration-report/open"))
		return
	case len(req.IDs) == 0 && req.Expect == nil:
		fail(w, 400, errors.New("give the machines (ids), or say how many points you expect this to change (expect)"))
		return
	case n > checkNoteMax:
		fail(w, 400, fmt.Errorf("the note has %d characters: at most %d", n, checkNoteMax))
		return
	}
	res, code, err := m.markReport(r, r.URL.Query(), req)
	if err != nil {
		fail(w, code, err)
		return
	}
	writeJSON(w, 200, res)
}

func (m *Manager) markReport(r *http.Request, q url.Values, req MarksReq) (*MarksResult, int, error) {
	p, _ := m.reportPickOf(q, acctOf(r))
	p.light, p.done = true, true
	ms := m.reportMachines(p)
	m.reportTrails(ms)
	want, chosen, found := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, k := range req.Points {
		want[k] = true
	}
	for _, id := range req.IDs {
		chosen[id] = true
	}
	res := &MarksResult{Refused: []actItem{}}
	c := reportCtx{w: reportWords["en"], z: time.UTC, rec: true}
	var orders []marksOrder
	n := 0
	for _, rm := range ms {
		if len(chosen) > 0 && !chosen[rm.ID] {
			continue // somebody named machines, and this is none of them
		}
		found[rm.ID] = true
		var pts []reportPoint
		var left []string
		for _, pt := range c.points(rm, c.checks(rm)) {
			if (want[ptAll] || want[pt.Key]) && (pt.Mark != nil) == req.Undo {
				pts = append(pts, pt)
			} else if pt.Look && pt.Mark == nil && !isUp(pt.Key) {
				left = append(left, lookRow(pt.Key))
			}
		}
		switch {
		case len(pts) > 0:
			orders = append(orders, marksOrder{r: rm, pts: pts, left: left})
			n += len(pts)
		case len(req.IDs) > 0:
			why := "this point is no longer open on it"
			if req.Undo {
				why = "nobody has marked this point as done on it"
			}
			res.Refused = append(res.Refused, actItem{ID: rm.ID, Name: rm.Name, Reason: why})
		}
	}
	for _, id := range req.IDs {
		if !found[id] {
			found[id] = true
			res.Refused = append(res.Refused, actItem{ID: id, Reason: "no such machine among those that are cut over"})
		}
	}
	if req.Expect != nil && *req.Expect != n {
		return nil, 409, fmt.Errorf("this is about %d points now, not %d: nothing was done; look at the list again", n, *req.Expect)
	}
	who := whoOf(r)
	action := "report.mark"
	if req.Undo {
		action = "report.unmark"
	}
	if len(orders) > 1 {
		defer m.manyBegins()()
	}
	archived := false
	for _, o := range orders {
		var keys []string
		for _, pt := range o.pts {
			keys = append(keys, pt.Key)
		}
		m.mu.Lock()
		err := m.markMachine(o, req.Note, who, req.Undo)
		m.mu.Unlock()
		why := ""
		if err != nil {
			why = err.Error()
			res.Refused = append(res.Refused, actItem{ID: o.r.ID, Name: o.r.Name, Reason: why})
		} else {
			res.Points += len(o.pts)
			res.Machines++
			archived = archived || o.r.mark == "archived"
		}
		m.auditMany(r, action, o.r.ID, why, trace.F{"points": strings.Join(keys, ", "), "note": req.Note, "name": o.r.Name})
	}
	m.auditSync()
	if archived {
		m.mu.Lock()
		err := m.saveArchive()
		m.mu.Unlock()
		if err != nil {
			return nil, 500, fmt.Errorf("the archive of finished machines could not be written: %w", err)
		}
	}
	return res, 200, nil
}

// markMachine ticks points of one machine that is cut over, or takes the ticks back.
// m.mu held.
func (m *Manager) markMachine(o marksOrder, note, who string, undo bool) error {
	now := time.Now()
	if o.r.mark == "archived" {
		for _, a := range m.archive {
			if a.ID == o.r.ID && a.Report != nil {
				a.Report.markPoints(o, note, who, undo, now)
				return nil
			}
		}
		return errors.New("no such machine any more")
	}
	j := m.Jobs[o.r.ID]
	switch {
	case j == nil:
		return errors.New("no such machine any more")
	case j.State != "done":
		return errors.New("it is no longer cut over: it is " + stateWords(j.State))
	case j.Check != nil && (o.r.Check == nil || !j.Check.Since.Equal(o.r.Check.Since)), !sameCutover(j, o.r):
		return errors.New("it was cut over again in the meantime")
	}
	before := reportMark(j)
	var texts []string
	word, judge := false, false
	for _, pt := range o.pts {
		texts = append(texts, pt.T)
		mk := PointMark{Key: pt.Key, By: who, At: now.UTC(), Note: note}
		switch {
		case undo && pt.Look && j.Check != nil && j.Check.Person != nil && markOf(j.Check.Settled, lookRow(pt.Key)) == nil:
			// It was the word on the whole machine that covered this one.
			if !word {
				m.wordBack(j)
			}
			word = true
		case isUp(pt.Key):
			if err := m.checkedByPerson(j, note, o.left...); err != nil {
				return err
			}
			m.checkedByPersonBy(j, who)
			word = true
		case pt.Look:
			m.checkForWord(j).settle(mk, lookRow(pt.Key), undo)
			judge = true
		case undo:
			j.Marks = withoutMark(j.Marks, pt.Mark.Key)
		default:
			j.Marks = withMark(j.Marks, mk)
		}
	}
	if judge {
		m.checkJudge(j, now)
	}
	if j.Check.idle() {
		j.Check = nil
	} else if j.Check != nil {
		// What only the report finds is a row of the check too (verdict.go): worked out
		// here, so that the machine's state is right at once.
		r := m.reportFacts(j)
		r.Steps, r.Trail, r.TrailRead = o.r.Steps, o.r.Trail, o.r.TrailRead
		res, why, way, keys := reportFindings(r)
		if p := j.Check.Person; p != nil {
			p.reportWasRead(keys)
		}
		m.verdictSet(j, res, why, reportWhyTH(r), way)
	}
	step, msg := "report.mark", who+" marked as done: "+strings.Join(texts, "; ")
	if undo {
		step, msg = "report.unmark", who+" marked as open again: "+strings.Join(texts, "; ")
	}
	if note != "" {
		msg += ". Note: " + note
	}
	if !(word && len(o.pts) == 1 && !undo) { // (check.person says it already)
		j.logStep(trace.Info, step, trace.PhOK, msg, trace.F{"by": who})
	}
	m.trails.stillGood(j.ID, before, reportMark(j))
	m.save()
	return nil
}

// markPoints does the same to the report of an archived machine.
func (r *reportMachine) markPoints(o marksOrder, note, who string, undo bool, now time.Time) {
	if r.Check != nil {
		c := *r.Check // a report that is being made reads the old one
		r.Check = &c
	}
	for _, pt := range o.pts {
		mk := PointMark{Key: pt.Key, By: who, At: now.UTC(), Note: note}
		if pt.Look && r.Check == nil {
			r.Check = newWordCheck(r.CutoverEnd, now)
		}
		switch {
		case undo && pt.Look && r.Check != nil && r.Check.Person != nil && markOf(r.Check.Settled, lookRow(pt.Key)) == nil:
			r.Check.Person = nil
		case isUp(pt.Key):
			r.Check.takeWord(note, now, o.left...)
			r.Check.Person.By = who
		case pt.Look:
			r.Check.settle(mk, lookRow(pt.Key), undo)
		case undo:
			r.Marks = withoutMark(r.Marks, pt.Mark.Key)
		default:
			r.Marks = withMark(r.Marks, mk)
		}
	}
	switch c := r.Check; {
	case c.idle():
		r.Check = nil
	case c != nil:
		if st, why := c.worst(); st != c.State || why != c.Why {
			c.State, c.At = st, now
			c.setWhy(why)
		}
	}
}

// settle ticks one statement of the check, or one that only the report makes, or takes
// the tick back. That the source may still run is a statement of both.
func (c *AfterCheck) settle(mk PointMark, key string, undo bool) {
	keys := []string{key}
	if r := c.row(rowSource); key == "source" && r != nil && r.State == rowLook {
		keys = append(keys, rowSource)
	}
	for _, k := range keys {
		mk.Key = k
		if c.Settled = withoutMark(c.Settled, k); !undo {
			c.Settled = append(c.Settled, mk)
		}
	}
}

// newWordCheck: the check of a machine that was cut over by a version that made none.
// It has no statements and is there for what a person says of the machine.
func newWordCheck(since, now time.Time) *AfterCheck {
	return &AfterCheck{State: checkPending, Since: since, At: now, Looks: len(answerAt), Closed: true, ByWord: true}
}

// idle: a check that was made for a person's word, which has been taken back.
func (c *AfterCheck) idle() bool {
	return c != nil && c.ByWord && c.Person == nil && len(c.Settled) == 0
}

// checkForWord: j's check, made for a person's word where there is none. m.mu held.
func (m *Manager) checkForWord(j *Job) *AfterCheck {
	if j.Check == nil {
		j.Check = newWordCheck(doneAt(j), time.Now())
	}
	return j.Check
}

// sameCutover: j is where it was when its report was made.
func sameCutover(j *Job, r *reportMachine) bool {
	return len(j.Passes) == 0 || r.FinalStart.IsZero() || j.Passes[len(j.Passes)-1].Start.Equal(r.FinalStart)
}

// wordBack takes a person's word on the whole machine back: what it settled is open
// again, and the check goes on where it was. m.mu held.
func (m *Manager) wordBack(j *Job) {
	c := j.Check
	c.Person = nil
	if c.idle() {
		return // (markMachine takes it out)
	}
	if !c.ByWord {
		c.Waits = m.unseenWaits(j)
		m.checkReopen(j)
	}
	m.checkJudge(j, time.Now())
}

// stillGood keeps what was read of a machine's steps: the lines that were written
// since say nothing a report takes from them.
func (c *reportTrailCache) stillGood(id, before, now string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[id]; ok && e.mark == before {
		e.mark = now
		c.m[id] = e
	}
}
