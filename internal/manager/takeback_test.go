package manager

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// asked: an order to m as the page and ctl give it, and the answer.
func asked(t *testing.T, m *Manager, method, path, body string) (code int, out map[string]interface{}) {
	t.Helper()
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	code, b := apiDo(t, m, method, srv.URL+path, body)
	json.Unmarshal(b, &out)
	return code, out
}

// has: v holds each of these words.
func has(v interface{}, words ...string) bool {
	for _, w := range words {
		if !strings.Contains(fmt.Sprint(v), w) {
			return false
		}
	}
	return true
}

// ticks: some rounds of all that starts something by itself.
func ticks(m *Manager) {
	m.mu.Lock()
	for i := 0; i < 3; i++ {
		m.cmpStarts = nil
		m.compareTick()
		m.cutoverPlanTick()
		m.queueTick()
		m.sourceWaitTick()
		m.collectorWaitTick()
		m.readerWaitTick()
	}
	m.mu.Unlock()
	m.schedulerTick()
}

// The lab, 2026-12-25: "cutover started" was the answer to a cutover that only
// waited for the new VM's disks, the list of machines said nothing of it, "stop"
// answered "no copy is running on this machine", and minutes later it began.
func TestACutoverThatWaitsIsSaidAndStopTakesItBack(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	disks := func(b *transfer.Blank) {
		w.m.mu.Lock()
		w.m.Nodes["r"].Status = blankStatus(b)
		w.m.mu.Unlock()
	}
	const reads = "still reads its new disks through"
	disks(&transfer.Blank{Left: 900 << 30, Total: 1 << 40, Speed: 150 << 20})
	for _, again := range []string{"once", "asked for again"} {
		if code, a := asked(t, w.m, "POST", "/api/jobs/j1/cutover", ""); code != 200 || !has(a["cutover_waits"], reads) || a["until"] == nil {
			t.Fatalf("%s: the answer to the order: %d %v", again, code, a)
		}
	}
	_, one := asked(t, w.m, "GET", "/api/jobs/j1", "")
	for where, v := range map[string]map[string]interface{}{"the job": one, "the state": viewJob(t, w.m, "j1")} {
		if !has(v["cutover_waits"], reads) || v["cutover_ordered"] == nil || v["cutover_ordered"] != v["cutover_plan"] {
			t.Errorf("%s says %v, ordered %v, planned %v", where, v["cutover_waits"], v["cutover_ordered"], v["cutover_plan"])
		}
	}
	if r := rowOf(t, w.m, w.j); r.Plan != "waiting" || r.Turn != "auto" || !has(r.CutoverWaits, reads) || r.CutoverOrdered == nil {
		t.Errorf("its row: plan %q, turn %q, waits %q, ordered %v", r.Plan, r.Turn, r.CutoverWaits, r.CutoverOrdered)
	}
	if n := strings.Count(w.log(), "the planned time is dropped"); n != 0 {
		t.Errorf("a cutover that waited was said to have had a planned time:\n%s", w.log())
	}

	code, a := asked(t, w.m, "POST", "/api/jobs/j1/stop", "")
	if code != 200 || !has(a["took_back"], "[cutover]") || !has(a["said"], "the cutover ordered at ", " is taken back. It waited: ", reads, "Nothing was done to the source") || a["plan_stays"] != nil {
		t.Fatalf("the answer to Stop: %d %v", code, a)
	}
	disks(nil)
	ticks(w.m)
	if s, n, d := w.state(); s != "synced" || n != 1 || !has(d, "is taken back") || len(w.polls()) != 0 {
		t.Fatalf("the disks are read: %s, copy %d, %q\n%s", s, n, d, w.log())
	}
	_, one = asked(t, w.m, "GET", "/api/jobs/j1", "")
	if r := rowOf(t, w.m, w.j); one["cutover_waits"] != nil || one["cutover_ordered"] != nil || r.Plan != "" || r.CutoverWaits != "" {
		t.Errorf("still said: %v %v, row %q %q", one["cutover_waits"], one["cutover_ordered"], r.Plan, r.CutoverWaits)
	}
	if code, a = asked(t, w.m, "POST", "/api/jobs/j1/stop", ""); code != 400 || !has(a["error"], "no copy is running or waiting on this machine, and no cutover of it waits") {
		t.Errorf("nothing is left to stop: %d %v", code, a)
	}
}

// Whatever a cutover, or a copy, waits for: Stop takes it back, says so, and it
// does not begin when the wait is over.
func TestStopTakesBackWhateverWaits(t *testing.T) {
	since := time.Now().Add(-time.Minute)
	rig := func(change func(m *Manager, j *Job, src *Node)) func(*testing.T) (*Manager, *Job) {
		return func(t *testing.T) (*Manager, *Job) {
			m, j, src := noRecRig(t)
			m.mu.Lock()
			defer m.mu.Unlock()
			change(m, j, src)
			return m, j
		}
	}
	for _, c := range []struct {
		name string
		rig  func(t *testing.T) (*Manager, *Job)
		took string
		said []string
	}{
		{"a cutover whose source still ends another copy", func(t *testing.T) (*Manager, *Job) {
			w := newWaitWorld(t, "2026.12.24.0900")
			w.stopUnheard()
			if err := w.act("cutover", ""); err != nil {
				t.Fatal(err)
			}
			return w.m, w.j
		}, "[cutover]", []string{"the cutover ordered at ", "is still ending the copy that was stopped at"}},
		{"a cutover whose first copy waits for the reader", rig(func(m *Manager, j *Job, src *Node) {
			j.State, j.Passes, j.ReaderWait, j.ThenCutover, j.CutoverAsked = "ready", nil, &since, true, &since
			j.Detail = "the reader of this VM is started again" + readerStarts
		}), "[cutover copy]", []string{"the cutover ordered at " + clockAt(since), "with the copy that was to come before it", "It waited: the reader of this VM is started again. "}},
		{"a cutover whose copy waits for the collector", rig(func(m *Manager, j *Job, src *Node) {
			j.CollectorWait, j.ThenCutover = &since, true
			j.Detail = "waits: the collector c1 of vc-a is being updated (step upload); the copy starts after it, at the latest at 05:30 on the old collector"
		}), "[cutover copy]", []string{"the cutover is taken back", "It waited: the collector c1 of vc-a is being updated (step upload). "}},
		{"a cutover that waits for a backup", rig(func(m *Manager, j *Job, src *Node) {
			j.State, j.RetryAt, j.RetryNo, j.RetryFinal, j.RetryWhy = "failed", &since, 1, true, retryWhyHeld
		}), "[retry cutover]", []string{"the cutover is not tried again by itself"}},
		{"a cutover whose planned time has come", rig(func(m *Manager, j *Job, src *Node) {
			j.CutoverPlan, j.PlanWait = &since, "a copy is still running"
		}), "[cutover]", []string{"the cutover planned for ", "It waited: a copy is still running. "}},
		{"a copy that waits its turn", func(t *testing.T) (*Manager, *Job) {
			w := newPaceWorld(t)
			w.m.mu.Lock()
			defer w.m.mu.Unlock()
			w.m.Options.CopiesPerHost = 1
			j := w.job("g1", "esx01")
			w.start(w.job("busy", "esx01"))
			w.start(j)
			w.m.queueTick()
			return w.m, j
		}, "[copy]", []string{"the copy that waited is taken back. It waited: its turn at host esx01 has not come, it is number 1 of 1 there"}},
		{"a copy that is tried again", rig(func(m *Manager, j *Job, src *Node) {
			j.State, j.RetryAt, j.RetryNo, j.Detail = "failed", &since, 1, "connection lost: EOF"
		}), "[retry]", []string{"the copy is not tried again by itself"}},
		{"a copy that was to go on after a pause", rig(func(m *Manager, j *Job, src *Node) {
			j.Paused, j.PausedCopy = true, true
		}), "[copy]", []string{"the copy that was to go on after the pause is taken back"}},
		{"the first copy of a new VM that has not reported in", rig(func(m *Manager, j *Job, src *Node) {
			j.State, j.Passes, j.Receiver, j.AutoStart = "provisioned", nil, "", true
		}), "[first-copy]", []string{"the first copy does not start by itself any more when the new VM reports in"}},
		{"a new VM that was ordered and has no room yet", rig(func(m *Manager, j *Job, src *Node) {
			j.State, j.Passes, j.Receiver, j.VM, j.Creating = "new", nil, "", nil, &since
		}), "[creation]", []string{"the new VM is not created by itself any more"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, j := c.rig(t)
			m.mu.Lock()
			before, copies := m.orderViewOf(j), j.PassNo
			m.mu.Unlock()
			if want := has(c.took, "cutover") && !has(c.took, "retry"); want != (before.CutoverWaits != "") {
				t.Errorf("before it: %+v", before)
			}
			code, a := asked(t, m, "POST", "/api/jobs/"+j.ID+"/stop", "")
			if code != 200 || fmt.Sprint(a["took_back"]) != c.took || !has(a["said"], c.said...) {
				t.Fatalf("the answer: %d %v", code, a)
			}
			// What it waited for is over.
			m.mu.Lock()
			if o := m.Jobs["busy"]; o != nil {
				o.State = "synced"
			}
			for _, n := range m.Nodes {
				n.ending = nil
			}
			m.mu.Unlock()
			ticks(m)
			m.mu.Lock()
			defer m.mu.Unlock()
			if j.State == "syncing" || j.State == "cutover" || j.PassNo != copies || copyStands(j) || j.ThenCutover || j.CutoverPlan != nil || j.RetryAt != nil || j.AutoStart || j.PausedCopy {
				t.Errorf("it began all the same, or still stands: %s, copy %d after %d, %+v\n%s", j.State, j.PassNo, copies, m.orderViewOf(j), logOf(j))
			}
		})
	}
}

// Stop of a running copy ends the cutover that was to follow it, and one that
// waited for this copy to end, and says so.
func TestStopOfACopyEndsTheCutoverBehindIt(t *testing.T) {
	for _, behind := range []string{"follows the copy", "its time has come"} {
		m, j, src := lateRig(t)
		m.mu.Lock()
		if behind == "its time has come" {
			at := *j.CutoverPlan
			j.CutoverPlan = nil
			if err := m.startPass(j, false); err != nil {
				t.Fatal(err)
			}
			j.CutoverPlan = &at
		}
		m.cutoverPlanTick()
		if j.State != "syncing" || j.ThenCutover == (j.CutoverPlan != nil) {
			t.Fatalf("%s: not the case that is meant: %s, follows %v, planned %v", behind, j.State, j.ThenCutover, j.CutoverPlan)
		}
		m.mu.Unlock()
		code, a := asked(t, m, "POST", "/api/jobs/j1/stop", "")
		if code != 200 || fmt.Sprint(a["took_back"]) != "[cutover]" || !has(a["said"], "is taken back with the copy") {
			t.Errorf("%s: %d %v", behind, code, a)
		}
		m.mu.Lock()
		m.passStopped(j, true, "")
		src.queue = nil
		m.mu.Unlock()
		ticks(m)
		if j.State != "synced" || j.CutoverPlan != nil || lastSync(src) != "none" {
			t.Errorf("%s: %s, planned %v\n%s", behind, j.State, j.CutoverPlan, logOf(j))
		}
	}
}

// A cutover that a person gave a time to stays when its copy is stopped, and the
// answer says so. The copy ahead of it, which the person stopped, was ordered again
// within seconds; the cutover makes it itself at its time.
func TestAPlannedCutoverStaysAndStopSaysSo(t *testing.T) {
	m, j, src := lateRig(t)
	plan := time.Now().Add(10 * time.Minute)
	m.mu.Lock()
	j.CutoverPlan = &plan
	m.compareTick()
	if j.State != "syncing" || lastSync(src) != "copy" {
		t.Fatalf("no copy ahead of the cutover: %s", j.State)
	}
	m.mu.Unlock()
	stays := "Its cutover planned for " + plan.Format("2006-01-02 15:04 MST") + " stays and starts by itself then"
	code, a := asked(t, m, "POST", "/api/jobs/j1/stop", "")
	if code != 200 || a["took_back"] != nil || a["plan_stays"] == nil || !has(a["said"], stays, "hcimig ctl plan erp off") {
		t.Fatalf("the answer: %d %v", code, a)
	}
	m.mu.Lock()
	m.passStopped(j, true, "")
	src.queue = nil
	m.mu.Unlock()
	ticks(m)
	if j.State != "synced" || lastSync(src) != "none" || j.CutoverPlan == nil {
		t.Fatalf("the stopped copy: %s, planned %v\n%s", j.State, j.CutoverPlan, logOf(j))
	}
	if code, a = asked(t, m, "POST", "/api/jobs/j1/stop", ""); code != 400 || !has(a["error"], stays) {
		t.Errorf("nothing to stop but the plan: %d %v", code, a)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	later(m, j, 11*time.Minute)
	if m.cutoverPlanTick(); j.State != "syncing" || !j.ThenCutover {
		t.Fatalf("at its time: %s, the cutover follows %v\n%s", j.State, j.ThenCutover, logOf(j))
	}
}

// "Cancel the planned cutover" that comes when its time has just come: the copy before the
// final one goes on, or waits or is tried again, and no cutover follows it. Once the final
// copy has begun it is refused: it was answered "cancelled", and the source went off.
func TestAPlannedCutoverThatHasBegunIsTakenBack(t *testing.T) {
	for _, copies := range []string{"runs", "waits", "is tried again"} {
		m, j, _ := lateRig(t)
		m.mu.Lock()
		if copies == "waits" {
			at := time.Now()
			j.CutoverPlan, j.SourceWait, j.ThenCutover = nil, &at, true
		} else if m.cutoverPlanTick(); copies == "is tried again" {
			m.passDone(j, nil, "read tcp 192.0.2.1:7443: connection reset by peer")
		}
		if !j.ThenCutover || j.CutoverPlan != nil || (j.RetryAt != nil) != (copies == "is tried again") {
			t.Errorf("%s: not the case that is meant: %s, follows %v, planned %v, tried at %v", copies, j.State, j.ThenCutover, j.CutoverPlan, j.RetryAt)
		}
		state := j.State
		m.mu.Unlock()
		if code, a := asked(t, m, "POST", "/api/jobs/j1/cutover-at?arg=off", ""); code != 200 {
			t.Errorf("%s: %d %v", copies, code, a)
		}
		m.mu.Lock()
		if j.ThenCutover || j.State != state || !has(logOf(j), "the planned cutover was cancelled") {
			t.Errorf("%s: %s, the cutover follows %v\n%s", copies, j.State, j.ThenCutover, logOf(j))
		}
		m.mu.Unlock()
	}
	for _, at := range []string{"its final copy runs", "that is tried again", "it waits for a person"} {
		m, j, _ := lateRig(t)
		m.mu.Lock()
		again := time.Now().Add(time.Minute)
		switch j.CutoverPlan = nil; at {
		case "its final copy runs":
			j.State, j.final = "cutover", true
		case "that is tried again":
			j.State, j.RetryAt, j.RetryFinal, j.RetryNo = "failed", &again, true, 1
		default:
			j.State, j.SourceHold = "failed", &SourceHold{}
		}
		m.mu.Unlock()
		if code, a := asked(t, m, "POST", "/api/jobs/j1/cutover-at?arg=off", ""); code != 400 || !has(a["error"], "the cutover has begun", "hcimig ctl stop erp") {
			t.Errorf("%s: %d %v", at, code, a)
		}
	}
	// The same with the plan of an application group.
	f := newGroupFix(t)
	f.add("a", "shop", 1, "keep", "linux", "")
	f.with(func(m *Manager) {
		m.AppGroups["shop"].Cut = &GroupCut{Phase: "copies-before", Asked: time.Now(), By: "anna", Tiers: 1, Members: map[string]*GroupMember{"a": {Tier: 1}}}
	})
	if code, out := f.post("/api/app-groups/shop/plan", `{}`); code != 400 || !has(out["error"], "this group is cutting over already") {
		t.Errorf("a group that is cutting over: %d %v", code, out)
	}
}

// A copy that the manager was pausing for its own pace went back into the line
// although a person had stopped it.
func TestStopEndsACopyThatIsBeingPaused(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("g1", "esx01")
	w.start(j)
	if !m.pacePause(j, "with 2 copies at once host esx01 answered 7.1 times slower than with one") {
		t.Fatal("not paused")
	}
	m.mu.Unlock()
	err := m.Action("g1", "stop", "")
	m.mu.Lock()
	m.passStopped(j, true, "")
	if m.queueTick(); err != nil || j.QueuedAt != nil || j.State != "ready" || !has(j.Detail, "stopped by a person") {
		t.Fatalf("%v: %s, in the line since %v, %q", err, j.State, j.QueuedAt, j.Detail)
	}
}

// A pause takes back a cutover that was ordered for now: it does not begin when
// the machine is resumed. One with a time to come waits until then.
func TestAPauseTakesBackACutoverThatWaits(t *testing.T) {
	m, j, _ := noRecRig(t)
	now, plan := time.Now(), time.Now().Add(5*time.Hour)
	m.mu.Lock()
	j.waitsToCutOver(now, "the new VM still reads its new disks through")
	m.mu.Unlock()
	code, a := asked(t, m, "POST", "/api/jobs/j1/pause", "")
	if code != 200 || fmt.Sprint(a["took_back"]) != "[cutover]" || !has(a["said"], "the cutover ordered at "+clockAt(now)+" is taken back by the pause") || !j.Paused {
		t.Fatalf("the answer: %d %v", code, a)
	}
	if err := m.Action("j1", "resume", ""); err != nil {
		t.Fatal(err)
	}
	ticks(m)
	if j.State != "synced" || j.CutoverPlan != nil {
		t.Fatalf("resumed: %s, planned %v", j.State, j.CutoverPlan)
	}
	m.mu.Lock()
	j.CutoverPlan = &plan
	m.mu.Unlock()
	if code, a = asked(t, m, "POST", "/api/jobs/j1/pause", ""); code != 200 || a["took_back"] != nil || j.CutoverPlan == nil {
		t.Errorf("a planned one: %d %v, %v", code, a, j.CutoverPlan)
	}
}

// Stop on many machines, by their ids or by their wave: each says what was taken
// back; a machine with nothing to stop is not a refusal.
func TestStopOfManyMachines(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	cut, idle, planned, runs := w.job("cut", "h1"), w.job("idle", "h2"), w.job("planned", "h3"), w.job("runs", "h4")
	at := w.now.Add(5 * time.Hour)
	cut.State, planned.State, planned.CutoverPlan = "synced", "synced", &at
	cut.waitsToCutOver(w.now, "the new VM still reads its new disks through")
	w.start(runs)
	for _, j := range []*Job{cut, idle, planned, runs} {
		j.Wave = "w1"
	}
	m.Waves = map[string]*Wave{"w1": {Name: "w1"}}
	m.mu.Unlock()
	code, a := asked(t, m, "POST", "/api/machines/act", `{"action":"stop","filter":{"wave":["w1"]},"expect":4}`)
	notes := map[string]string{}
	done, _ := a["done"].([]interface{})
	for _, d := range done {
		r := d.(map[string]interface{})
		notes[r["id"].(string)] = fmt.Sprintf("%v|%v|%v", r["note"], r["took_back"], r["plan_stays"] != nil)
	}
	if code != 200 || len(done) != 4 || notes["idle"] != "unchanged|<nil>|false" || notes["runs"] != "<nil>|<nil>|false" ||
		!has(notes["cut"], "the cutover ordered at ", "|[cutover]|false") || notes["planned"] != "unchanged|<nil>|true" {
		t.Fatalf("%d %v\n%v", code, a, notes)
	}
	if cut.CutoverPlan != nil || planned.CutoverPlan == nil || runs.Stopping == nil {
		t.Errorf("cut over %v, planned %v, stopping %v", cut.CutoverPlan, planned.CutoverPlan, runs.Stopping)
	}
}

// "Give up" of an application group takes back what its cutover had ordered and
// had not begun: the copies of its machines, and a plan whose time has come. Stop
// on one of its machines leaves the group's plan, and names it.
func TestGiveUpOfAGroupTakesBackWhatWaits(t *testing.T) {
	f := newGroupFix(t)
	db, app, _ := groupOf(f, "vmware", "keep", 2*time.Hour)
	later, due := time.Now().Add(5*time.Hour), time.Now().Add(-time.Minute)
	f.with(func(m *Manager) { m.AppGroups["shop"].Plan = &later })
	if code, a := f.post("/api/jobs/db/stop", ""); code != 400 || !has(a["error"], "The cutover of its application group shop, planned for ", "hcimig ctl app-group plan shop off") {
		t.Errorf("a machine of a planned group: %d %v", code, a)
	}
	if code, _ := f.post("/api/app-groups/shop/give-up", ""); code != 400 {
		t.Errorf("a plan to come was given up: %d", code)
	}
	f.with(func(m *Manager) { m.AppGroups["shop"].Plan, m.AppGroups["shop"].PlanWait = &due, "app is offline" })
	if code, a := f.post("/api/app-groups/shop/give-up", ""); code != 200 {
		t.Fatalf("a plan that waits: %d %v", code, a)
	}
	f.with(func(m *Manager) {
		if g := m.AppGroups["shop"]; g.Plan != nil || g.PlanWait != "" || !has(logOf(db), "had not begun and was taken back by") {
			t.Errorf("the group's plan: %v %q\n%s", g.Plan, g.PlanWait, logOf(db))
		}
	})
	f.cutOver()
	f.tick()
	since := time.Now()
	f.with(func(m *Manager) {
		if g := m.AppGroups["shop"]; g.Cut == nil || g.Cut.Phase != "copies-before" {
			t.Fatalf("not the case that is meant: %+v", g.Cut)
		}
		app.State, app.ReaderWait, app.Detail = "synced", &since, "the reader of this VM is started again"+readerStarts
	})
	if code, a := f.post("/api/app-groups/shop/give-up", ""); code != 200 {
		t.Fatalf("%d %v", code, a)
	}
	f.with(func(m *Manager) {
		if copyStands(app) || !has(app.Detail, "the cutover of its application group was given up", "It waited: the reader of this VM is started again") {
			t.Errorf("its copy still waits: %v, %q", app.ReaderWait, app.Detail)
		}
	})
}
