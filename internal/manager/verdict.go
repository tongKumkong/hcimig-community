package manager

// One verdict for a machine that is cut over.
//
// The console and the command line said what the check after the cutover
// said ("Migrated, checked"), the migration report what all its statements
// say ("One thing needs a look"): an adaptation that warned, a disk the
// system cannot see, a hook that did not answer were in the report only.
// The lab, 2026-12-10, saw them disagree; the fix of that night mirrored
// two such statements into the check (rowAddr, rowHook), not the others.
//
// Now the report's verdict (resultOf over its statements: reportVerdict) is
// the one: when it says "needs a look" and the check's own rows do not, or
// only for what no other machine waits for (wayRows), the check gets one more
// row (rowReport) with the first statement that needs a person, and so its
// state, which the console and the command line show.
// The report reads the check without that row, so it is not counted twice.
// The statements rest partly on the machine's stored steps (files): they
// are read outside the lock, by the scheduler's tick, for the machines
// whose check changed (verdictTick), and once for every cut-over machine
// after a start of the manager.

import (
	"time"
)

// rowReport: the check's row that carries the report's verdict.
const rowReport = "report"

// reportVerdict: the machine's result as the migration report gives it,
// and for needs-a-look, why (the first statement that needs a person).
func reportVerdict(r *reportMachine) (res, why string) {
	res, why, _, _ = reportFindings(r)
	return res, why
}

// reportFindings is reportVerdict, with the keys of the statements that found
// something, those a person's word settles (checkword.go) among them. way: all that
// needs a person is something that no other machine waits for (wayRows).
func reportFindings(r *reportMachine) (res, why string, way bool, keys []string) {
	c := reportCtx{w: reportWords["en"], z: time.UTC, rec: true}
	gs := c.checks(r)
	for _, g := range gs {
		for _, row := range g.Rows {
			if row.K == rsBad || row.K == rsSeen {
				keys = append(keys, row.Key)
			}
		}
	}
	res = resultOf(r, gs)
	if res != resLook {
		return res, "", false, keys
	}
	if why, way = c.firstFound(r, gs); why == "" {
		why, way = orText(r.Check.Why, "the migration report finds something that needs a look"), r.Check.wayOnly()
	}
	return res, clip(why, 900), way, keys
}

// firstFound: the first statement that needs a person, before those that no other machine waits for
// (way), and how many more there are. "" for none.
func (c reportCtx) firstFound(r *reportMachine, gs []reportRowGroup) (why string, way bool) {
	n := 0
	for _, g := range gs {
		for _, row := range g.Rows {
			if row.K != rsBad {
				continue
			}
			if n == 0 || way && !wayRows[row.Key] {
				why, way = needTitle(c.w, r, row)+": "+row.Ev, wayRows[row.Key]
			}
			n++
		}
	}
	if n > 1 {
		why += c.f("p.need.more", n-1)
	}
	return why, way
}

// reportWhyTH: the why of reportFindings in Thai, for the console ("" when the report has no words of
// its own for it).
func reportWhyTH(r *reportMachine) string {
	c := reportCtx{w: reportWords["th"], z: time.UTC, rec: true}
	why, _ := c.firstFound(r, c.checks(r))
	return clip(why, 900)
}

// checkWithoutReport: a copy of a check without rowReport, judged by its
// own rows (what the report reads).
func checkWithoutReport(c *AfterCheck) *AfterCheck {
	cc := *c
	cc.Rows = nil
	for _, r := range c.Rows {
		if r.Key != rowReport {
			cc.Rows = append(cc.Rows, r)
		}
	}
	if len(cc.Rows) != len(c.Rows) && c.State != "" {
		cc.State, cc.Why = cc.worst()
	}
	return &cc
}

// drop takes a row out; true when there was one.
func (c *AfterCheck) drop(key string) bool {
	for i := range c.Rows {
		if c.Rows[i].Key == key {
			c.Rows = append(c.Rows[:i], c.Rows[i+1:]...)
			return true
		}
	}
	return false
}

// verdictWanted: j's verdict is to be worked out again. m.mu held.
func (m *Manager) verdictWanted(j *Job) {
	if j == nil || j.Check == nil || j.State != "done" {
		return
	}
	if m.verdictDirty == nil {
		m.verdictDirty = map[string]bool{}
	}
	m.verdictDirty[j.ID] = true
}

// verdictTick starts the work on the machines whose verdict is wanted, one
// at a time in the background. m.mu held.
func (m *Manager) verdictTick() {
	if !m.verdictAll {
		m.verdictAll = true
		for _, j := range m.Jobs {
			m.verdictWanted(j)
		}
	}
	if m.verdictBusy || len(m.verdictDirty) == 0 {
		return
	}
	var ids []string
	for id := range m.verdictDirty {
		ids = append(ids, id)
	}
	m.verdictDirty = nil
	m.verdictBusy = true
	go func() {
		for _, id := range ids {
			m.verdictNow(id)
		}
		m.mu.Lock()
		m.verdictBusy = false
		m.mu.Unlock()
	}()
}

// verdictNow works out one machine's verdict and puts it into its check.
// Not under m.mu: it reads the machine's stored steps.
func (m *Manager) verdictNow(id string) {
	m.mu.Lock()
	j := m.Jobs[id]
	if j == nil || j.Check == nil || j.State != "done" {
		m.mu.Unlock()
		return
	}
	since := j.Check.Since
	r := m.reportFacts(j)
	m.mu.Unlock()
	m.reportTrails([]*reportMachine{r})
	res, why, way, keys := reportFindings(r)
	whyTH := reportWhyTH(r)
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.Jobs[id]; j != nil && j.Check != nil && j.State == "done" && j.Check.Since.Equal(since) {
		m.verdictSet(j, res, why, whyTH, way)
		if w := j.Check.Person; w != nil && !w.ReportRead && r.Check != nil && r.Check.Person != nil && r.Check.Person.At.Equal(w.At) {
			w.reportWasRead(keys)
			m.save()
		}
	}
}

// verdictSet puts the report's verdict into j's check. m.mu held.
func (m *Manager) verdictSet(j *Job, res, why, whyTH string, way bool) {
	c := j.Check
	own := checkWithoutReport(c)
	if res == resLook && (own.State != checkLook || own.wayOnly() && !way) {
		m.checkRow(j, rowReport, rowLook, why)
		if r := c.row(rowReport); r != nil && r.TextTH != whyTH {
			r.TextTH = whyTH
			c.setWhy(c.Why)
			m.save()
		}
		return
	}
	if c.drop(rowReport) {
		m.checkJudge(j, time.Now())
	}
}
