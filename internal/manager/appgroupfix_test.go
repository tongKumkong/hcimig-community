package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// G2: the final copies of a tier start only when the tier in front of it
// has taken its moments (an agent's writes paused, a snapshot made), not
// when its copies were merely asked for; a source that never says is not
// waited for longer than groupMomentWait.
func TestAppGroupTierWaitsForMoment(t *testing.T) {
	f := newGroupFix(t)
	groupMomentWait = time.Hour
	db := f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	if f.finals("app") != 1 || f.finals("db") != 0 {
		t.Fatalf("tier 1 started before tier 2 took its moment: app %d db %d", f.finals("app"), f.finals("db"))
	}
	f.tick()
	if f.finals("db") != 0 {
		t.Fatal("tier 1 started on a tick, without tier 2's moment")
	}
	at := time.Now().UTC()
	f.with(func(m *Manager) {
		m.sourceMoment(app, &trace.Event{T: at, Role: "source", Pass: app.PassNo, Step: "source.freeze", Ph: trace.PhOK})
	})
	if f.finals("db") != 1 {
		t.Fatal("tier 2's writes are paused: tier 1's final copy should follow at once")
	}
	f.with(func(m *Manager) {
		mem := m.AppGroups["shop"].Cut.Members["app"]
		if mem.Moment == nil || mem.MomentHow != "writes paused" || app.WritesPaused == nil {
			t.Fatalf("app's moment: %+v", mem)
		}
		if !logHas(app, "this machine's final copy holds its data as of") {
			t.Fatalf("app's record: %q", app.Log)
		}
		if notes := m.groupCutNotes(m.AppGroups["shop"].Cut); len(notes) == 0 || !strings.Contains(notes[0], "app: writes on the source paused since") {
			t.Fatalf("the group's notes: %v", notes)
		}
	})
	_ = db

	// A source that does not say: not waited for beyond the bound.
	f2 := newGroupFix(t)
	groupMomentWait = 30 * time.Millisecond
	f2.add("db", "shop", 1, "keep", "linux", "")
	app2 := f2.add("app", "shop", 2, "keep", "linux", "")
	f2.post("/api/app-groups/shop/cutover", "")
	if f2.finals("db") != 0 {
		t.Fatal("tier 1 did not wait at all")
	}
	time.Sleep(40 * time.Millisecond)
	f2.tick()
	if f2.finals("db") != 1 || !logHas(app2, "did not report the point in time of its final copy within") {
		t.Fatalf("after the bound: db %d; %q", f2.finals("db"), app2.Log)
	}
}

// G4: a copy before the cutover that fails holds the group at once when it
// is not tried again by itself, names the machine and why, and offers the
// choices; one that is tried again holds it after the group's hold time.
func TestAppGroupCopyBeforeFailureHolds(t *testing.T) {
	for _, retry := range []bool{false, true} {
		f := newGroupFix(t)
		groupHoldAfter = 20 * time.Millisecond
		a := f.add("a", "shop", 1, "keep", "linux", "")
		b := f.add("b", "shop", 1, "keep", "linux", "")
		f.with(func(m *Manager) {
			now := time.Now()
			g := m.AppGroups["shop"]
			g.Cut = &GroupCut{Phase: "copies-before", Asked: now, By: "anna", Tiers: 1, Members: map[string]*GroupMember{
				"a": {Tier: 1, CopyAsked: &now, CaughtUp: true}, "b": {Tier: 1, CopyAsked: &now}}}
			b.State, b.Detail = "failed", "the connection to the new VM was refused"
			if retry {
				later := now.Add(10 * time.Minute)
				b.RetryAt = &later
			}
			m.groupStep(g)
		})
		want := "copies-before held:copy-failed"
		if retry {
			if got := f.phase("shop"); got != "copies-before" {
				t.Fatalf("retried by itself, at once: %s", got)
			}
			time.Sleep(30 * time.Millisecond)
			f.tick()
		}
		if got := f.phase("shop"); got != want {
			t.Fatalf("retry=%v: %s", retry, got)
		}
		f.with(func(m *Manager) {
			c := m.AppGroups["shop"].Cut
			h := c.Hold
			if h.Job != "b" || !strings.Contains(h.Text, "its copy before the cutover failed: the connection to the new VM was refused") || strings.Join(h.Choices, ",") != "retry,start-good,give-up" {
				t.Fatalf("the hold: %+v", h)
			}
			if notes := m.groupCutNotes(c); len(notes) == 0 || !strings.Contains(strings.Join(notes, "|"), "b: its copy before the cutover failed") {
				t.Fatalf("notes: %v", notes)
			}
		})
		if !retry {
			// Leave it out: the others go on to their final copies.
			if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
				t.Fatalf("start-good: %d %v", code, out["_raw"])
			}
			if f.finals("a") != 1 || f.finals("b") != 0 {
				t.Fatalf("after leaving b out: a %d b %d (%s)", f.finals("a"), f.finals("b"), f.phase("shop"))
			}
			f.with(func(m *Manager) {
				c := m.AppGroups["shop"].Cut
				if c.Members["b"].Out == "" || len(c.Holds) != 1 || c.Holds[0].Until == nil {
					t.Fatalf("b out %q, holds %+v", c.Members["b"].Out, c.Holds)
				}
			})
		} else {
			if code, out := f.post("/api/app-groups/shop/retry", ""); code != 200 || !strings.Contains(out["_raw"].(string), "") {
				t.Fatalf("retry: %d %v", code, out["_raw"])
			}
			f.with(func(m *Manager) {
				c := m.AppGroups["shop"].Cut
				if c.Hold != nil || b.RetryAt != nil || len(c.Decisions) != 1 || !strings.Contains(c.Decisions[0], "try again: b") {
					t.Fatalf("after try again: hold %+v retry %v decisions %v", c.Hold, b.RetryAt, c.Decisions)
				}
			})
		}
		_ = a
	}
}

// G5: after going back the group does not say "done", the member says it
// went back, and a reimaged new VM is not called powered off.
func TestAppGroupAfterGoingBack(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	f.with(func(m *Manager) {
		now := time.Now().UTC()
		g := m.AppGroups["shop"]
		up := now.Add(-time.Minute)
		g.Cut = &GroupCut{Phase: "done", Asked: now.Add(-10 * time.Minute), Ended: &up, Tiers: 1, Members: map[string]*GroupMember{"db": {Tier: 1, Up: &up}}}
		db.State, db.FailedStep = "failed", stepGoBack
		db.Back = &WentBack{At: now, VM: "the new VM \"db\" is powered off", Source: "the source is started again"}
		db.Detail = "went back after the cutover: " + db.Back.VM + ". " + db.Back.Source + ". " + goBackAgain
		if st := memberStatus(g.Cut, g.Cut.Members["db"], db); st != "went-back" {
			t.Fatalf("member: %s", st)
		}
		if st := groupStateOf(g, groupCountsOf(m.groupJobs("shop"))); st != "went-back" {
			t.Fatalf("group: %s", st)
		}
		m.backReimaged(db)
		if strings.Contains(db.Detail, "is powered off") || !strings.Contains(db.Detail, "started from the boot image again") || db.Back.Reimaged == nil {
			t.Fatalf("after the reimage: %q", db.Detail)
		}
	})
}

// G6: decisions and "counted as up" reasons in the report's language and
// zone; the Thai report has no English duration units.
func TestGroupReportWordsInThai(t *testing.T) {
	w := reportWords["th"]
	z := time.FixedZone("ICT", 7*3600)
	d := decisionText("2026-12-10 11:30:00Z anna: start the ones that are good, without app", w, z)
	if !strings.HasPrefix(d, "2026-12-10 18:30:00 anna: เปิดเครื่องที่พร้อม โดยไม่รอ app") {
		t.Fatalf("decision: %q", d)
	}
	if u := upHowText("the set wait passed", w); u != w["gup.the set wait passed"] {
		t.Fatalf("up how: %q", u)
	}
	if u := upHowText("something new: details", w); u != "something new: details" {
		t.Fatalf("unknown reason changed: %q", u)
	}
	if s := durWords(193, w); strings.Contains(s, "min") {
		t.Fatalf("Thai duration: %q", s)
	}
}

// G6: the report does not ask a person to install the tools while the
// install set up at the cutover is still at work.
func TestReportDoesNotAskForToolsWhileTheyInstall(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	since := time.Now().Add(-2 * time.Minute)
	j := &Job{ID: "j1", Name: "w", State: "done", Tools: "waiting", ToolsSince: &since, Passes: []Pass{{OK: true, Final: true, Start: time.Now(), Tools: true}}}
	has := func(key string) bool {
		for _, l := range m.reportOf(j).todo(reportWords["en"]) {
			if l == reportWords["en"][key] {
				return true
			}
		}
		return false
	}
	if has("do.tools") || !has("do.tools.running") {
		t.Fatal("2 min after the start, nothing reported: the install may still run")
	}
	j.ToolsReport = &ToolsReport{At: time.Now(), Event: "try", Try: 2}
	if has("do.tools") || !has("do.tools.running") {
		t.Fatal("the install said it tries: still at work")
	}
	j.ToolsReport.Event = "gave-up"
	if !has("do.tools") || has("do.tools.look") {
		t.Fatal("the install gave up: a person installs them")
	}
	j.ToolsReport = nil
	old := time.Now().Add(-toolsWait - time.Minute)
	j.ToolsSince = &old
	if !has("do.tools.look") || has("do.tools") {
		t.Fatal("nothing reported long after the start: a person looks whether they run")
	}
	// A platform that never says (SCP): the same. A new VM that hcimig did
	// not start installs them when a person starts it.
	j.Tools, j.ToolsSince = "not-known", nil
	if !has("do.tools.look") || has("do.tools") {
		t.Fatal("a platform that does not say whether they run: a person looks")
	}
	j.Tools = ""
	if !has("do.tools.first") || has("do.tools") || has("do.tools.look") {
		t.Fatal("a new VM that was not started: its first start installs them")
	}
	j.Passes[0].Tools = false
	if !has("do.tools") {
		t.Fatal("nothing was set to install them: a person installs them")
	}
}

// G6: the group's report says how long the service was away, per tier and
// for the stack, each machine's final copy moment and how long its writes
// were paused or it ran on, and how long the group was held.
func TestGroupReportAwayAndMoments(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "shutdown", "linux", "")
	web := f.add("web", "shop", 2, "shutdown", "linux", "")
	t0 := time.Date(2026, 12, 10, 18, 28, 0, 0, time.UTC)
	at := func(s int) *time.Time { x := t0.Add(time.Duration(s) * time.Second); return &x }
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		g.Cut = &GroupCut{Phase: "done", Asked: t0, By: "anna", Ended: at(300), Tiers: 2,
			Holds: []GroupHoldSpan{{At: *at(60), Until: at(150), Why: "member-failed", Name: "web", Text: "its final copy failed"}},
			Members: map[string]*GroupMember{
				"web": {Tier: 2, FinalAsked: at(10), Moment: at(12), MomentHow: "writes paused", Up: at(260)},
				"db":  {Tier: 1, FinalAsked: at(20), Moment: at(22), MomentHow: "writes paused", Up: at(240)}}}
		web.State, db.State = "done", "done"
		web.RanOn = &RanOn{Kept: true, From: *at(12), To: *at(200), Seconds: 188, How: "shutdown"}
		db.RanOn = &RanOn{From: *at(100), To: *at(160), Seconds: 60, How: "shutdown", DB: "PostgreSQL"}
	})
	code, b := apiGet(t, f.m, f.srv.URL+"/api/migration-report?view=1&lang=en&app_group=shop&tz=0")
	page := string(b)
	for _, want := range []string{"Downtime", "18:28:12 – 18:32:20 (4 min 8 s)", "Tier 1: 18:30:40 – 18:32:00 (1 min 20 s)", "Tier 2: 18:28:12 – 18:32:20",
		"Waited for a person", "18:29:00 UTC&#43;00:00 – 18:30:30 (1 min 30 s): web: its final copy failed", "writes paused for 3 min 8 s", "ran on for 1 min after it"} {
		if code != 200 || !strings.Contains(page, want) {
			t.Errorf("the group's report lacks %q", want)
		}
	}
	_, b = apiGet(t, f.m, f.srv.URL+"/api/migration-report?view=1&lang=th&app_group=shop&tz=420")
	th := string(b)
	for _, want := range []string{"ช่วงที่ระบบหยุด", "01:28:12 – 01:32:20 (4 นาที 8 วินาที)", "รอคนตัดสินใจ:"} {
		if !strings.Contains(th, want) {
			t.Errorf("the Thai group report lacks %q", want)
		}
	}
}

// A machine whose source was told to start again after a cutover that did not
// happen is cut over with its group at once: that source runs by now. The
// machines it works with keep theirs until this one is off.
func TestAGroupWaitsForASourceThatWasComingBack(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "shutdown", "vmware", "esx-1")
	app := f.add("app", "shop", 2, "shutdown", "vmware", "esx-2")
	f.with(func(m *Manager) {
		m.Nodes["s-db"].VMRef, m.Nodes["s-app"].VMRef = "vm-1", "vm-2"
		m.srcBackAsked(app, "the cutover did not happen", "", false, nil)
	})
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	f.until("the final copy of app is ordered", func(*Manager) bool { return app.State == "cutover" })
	for i := 0; i < 5; i++ {
		f.tick()
	}
	if n := f.finals("db"); n != 0 {
		t.Fatal("the source of db is told to go off while the one of app works")
	}
	if err := f.m.report("s-app", "ss-app", &Report{Job: "app", Pass: app.PassNo, SourceOff: true}); err != nil {
		t.Fatal(err)
	}
	f.until("the final copy of db is ordered", func(m *Manager) bool { return m.Jobs["db"].State == "cutover" })
}
