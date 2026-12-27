package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// on: a day and an hour, as "2026-12-28 22:00".
func (f *nearRig) on(s string) time.Time {
	f.t.Helper()
	at, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		f.t.Fatal(err)
	}
	return at
}

func (f *nearRig) planOn(at string, js ...*Job) {
	f.t.Helper()
	t := f.on(at)
	f.with(func(m *Manager) {
		for _, j := range js {
			j.CutoverPlan = &t
		}
	})
}

func (f *nearRig) saysOn(what, at string, want ...string) {
	f.t.Helper()
	if got := texts(f.lookAt(f.on(at))); got != strings.Join(want, "\n") {
		f.t.Errorf("%s, on %s:\n got %s\nwant %s", what, at, got, strings.Join(want, "\n"))
	}
}

// restart: the manager reads its state anew.
func (f *nearRig) restart() {
	f.t.Helper()
	f.with(func(m *Manager) {
		type kept struct {
			Notify    *NotifySettings
			LongPlans map[string]time.Time
		}
		b, err := json.Marshal(kept{m.Notify, m.LongPlans})
		var k kept
		if err == nil {
			err = json.Unmarshal(b, &k)
		}
		if err != nil {
			f.t.Fatal(err)
		}
		m.Notify, m.LongPlans, m.starts = k.Notify, k.LongPlans, nil
	})
}

// Whoever was told a time counted on it, and nobody said when it was no longer that one. Now it is said
// once, with both times, when the change has stood for two minutes.
func TestATimeThatWasToldAndIsChangedIsSaid(t *testing.T) {
	f := newNearRig(t)
	a, b, c := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 30), f.machine("charlie", "esx-c", 30)
	f.look("12:00")
	f.plan("21:50", a, b, c)
	f.look("21:00")
	f.plan("22:00", a, b, c)
	f.says("nobody was told yet", "21:10")
	f.look("21:30")
	f.plan("23:10", a, b)
	f.says("somebody is at it", "21:40")
	f.plan("23:10", c)
	f.says("one after the other", "21:41")
	f.says("two minutes after the last", "21:42")
	ms := f.look("21:43")
	if texts(ms) != "Wave night: the cutover of 3 machines, planned for 22:00, is moved to 23:10 (UTC). It is expected to be finished at about 23:45. Machines: alpha, bravo, charlie" {
		t.Fatalf("moved: %s", texts(ms))
	}
	if b, _ := json.Marshal(ms[0].Cutover); ms[0].Kind != "cutover.moved" || ms[0].Category != catStart || ms[0].Count != 3 || ms[0].Link != "https://m/#/waves/night" ||
		string(b) != `{"planned_at":"2026-12-22T23:10:00Z","moved_from":"2026-12-22T22:00:00Z","finish":"2026-12-22T23:45:00Z"}` {
		t.Errorf("moved: %+v, %s", ms[0], b)
	}
	f.says("once", "21:44")
	f.says("nothing starts at the old time", "22:01")
	x, y := f.machine("xray", "esx-x", 30), f.machine("yankee", "esx-y", 30)
	f.with(func(m *Manager) { x.Wave, y.Wave = "", "" })
	f.plan("22:30", x, y)
	f.look("22:02")
	f.plan("22:33", x)
	f.says("moved within the half hour before it, and not said yet", "22:05")
	f.says("without a wave it is named by itself", "22:07", "xray: its cutover, planned for 22:30, is moved to 22:33 (UTC). It is expected to be finished at about 23:10")
	f.with(func(m *Manager) {
		delete(m.Jobs, x.ID)
		delete(m.Jobs, y.ID)
		delete(m.Notify.Told, x.ID)
		delete(m.Notify.Told, y.ID)
	})
	f.says("half an hour before the new one", "22:40", "Wave night: the cutover of 3 machines is planned for 23:10 (UTC). It is expected to be finished at about 23:45. Machines: alpha, bravo, charlie")

	// Moved again, into the half hour before it: the message of the change is the one that names it.
	f.plan("23:20", a, b, c)
	f.look("22:41")
	f.says("once more", "22:43", "Wave night: the cutover of 3 machines, planned for 23:10, is moved to 23:20 (UTC). It is expected to be finished at about 23:55. Machines: alpha, bravo, charlie")
	f.says("that was said a moment ago", "22:50")

	// One of them to another day, one is removed from hcimig, one stays.
	f.planOn("2026-12-24 22:00", b)
	f.with(func(m *Manager) { delete(m.Jobs, c.ID) })
	f.look("22:51")
	f.says("each is said", "22:53",
		"Wave night: the cutover of 1 of 3 machines, planned for 23:20, is moved to Thursday 2026-12-24 22:00 (UTC). It is expected to be finished at about 2026-12-24 22:35. Machine: bravo",
		"Wave night: the cutover of 1 of 3 machines, planned for 23:20 (UTC), is cancelled. No other time is planned. Machine: charlie")
	f.begin("23:20", a)
	f.says("the one that stays starts", "23:20", "alpha (wave night): its cutover has started. It is expected to be finished at about 23:55 (UTC)")

	// Cancelled to plan it anew: that is one change.
	f.with(func(m *Manager) { b.CutoverPlan = nil })
	f.saysOn("cancelled", "2026-12-24 09:00")
	f.saysOn("a moment later", "2026-12-24 09:01")
	f.planOn("2026-12-24 23:00", b)
	f.saysOn("another time", "2026-12-24 09:01")
	f.saysOn("the two minutes begin anew", "2026-12-24 09:02")
	ms = f.lookAt(f.on("2026-12-24 09:03"))
	if texts(ms) != "bravo (wave night): its cutover, planned for 22:00, is moved to 23:00 (UTC). It is expected to be finished at about 23:35" {
		t.Errorf("another time: %s", texts(ms))
	}
	f.with(func(m *Manager) { b.CutoverPlan = nil })
	f.lookAt(f.on("2026-12-24 09:10"))
	ms = f.lookAt(f.on("2026-12-24 09:12"))
	if texts(ms) != "bravo (wave night): its cutover, planned for 23:00 (UTC), is cancelled. No other time is planned" {
		t.Fatalf("cancelled: %s", texts(ms))
	}
	if j, _ := json.Marshal(ms[0].Cutover); ms[0].Kind != "cutover.cancelled" || string(j) != `{"planned_at":"2026-12-24T23:00:00Z"}` || ms[0].Machine == nil || ms[0].Machine.ID != b.ID {
		t.Errorf("cancelled: %+v, %s", ms[0], j)
	}
	if n := len(f.m.Notify.Told); n != 0 {
		t.Errorf("%d are kept", n)
	}
	f.planOn("2026-12-25 03:00", b)
	f.saysOn("planned anew: the first message of it is still to come", "2026-12-24 09:20")

	// A minute is a minute, and what was put back is no change.
	f.lookAt(f.on("2026-12-25 02:30"))
	f.with(func(m *Manager) { at := f.on("2026-12-25 03:00").Add(20 * time.Second); b.CutoverPlan = &at })
	f.saysOn("the same minute", "2026-12-25 02:33")
	f.planOn("2026-12-25 04:00", b)
	f.lookAt(f.on("2026-12-25 02:34"))
	f.planOn("2026-12-25 03:00", b)
	f.saysOn("put back", "2026-12-25 02:35")
	f.planOn("2026-12-25 04:00", b)
	f.saysOn("and changed once more", "2026-12-25 02:37")
}

// What has begun, what was not started in time and what is long over is no change of its time.
func TestWhatIsNoChangeOfAToldTime(t *testing.T) {
	f := newNearRig(t)
	js := map[string]*Job{}
	for _, n := range []string{"alpha", "bravo", "charlie", "delta", "echo", "golf"} {
		js[n] = f.machine(n, "esx-"+n, 30)
	}
	a, b, c, d, e, g := js["alpha"], js["bravo"], js["charlie"], js["delta"], js["echo"], js["golf"]
	f.look("12:00")
	f.plan("22:00", a, b, c, d, e, g)
	f.with(func(m *Manager) { e.CutoverAsked = ptrTime(f.clock("21:00")) }) // a try before that
	f.look("21:30")
	f.with(func(m *Manager) {
		began := f.clock("22:00").Add(time.Second)
		a.CutoverPlan, a.State = nil, "cutover"
		b.CutoverPlan, b.CutoverAsked, b.State = nil, &began, "failed"
		at := f.clock("22:00").Add(10 * time.Second)
		c.CutoverPlan, c.PlanMissed = nil, &PlanMiss{At: at}
		d.CutoverPlan, d.ThenCutover = nil, true
		g.CutoverPlan, g.State = nil, "done"
		e.PlanWait = "a copy is still running"
	})
	f.look("22:01")
	f.says("they have begun, or were not started", "22:10")
	if told := f.m.Notify.Told; len(told) != 1 || told[e.ID] == nil {
		t.Errorf("kept: %v", told)
	}
	f.with(func(m *Manager) { e.CutoverPlan, e.PlanWait = nil, "" })
	f.look("22:20")
	f.says("it waited, and was cancelled", "22:22", "echo (wave night): its cutover, planned for 22:00 (UTC), is cancelled. No other time is planned")

	// Nobody looked for more than a day: the scheduler forgets it.
	f.with(func(m *Manager) { a.State, a.Passes, d.ThenCutover = "synced", a.Passes[:2], false })
	f.planOn("2026-12-26 22:00", a)
	f.lookAt(f.on("2026-12-26 21:30"))
	f.planOn("2026-12-29 22:00", a)
	f.tickTold(f.on("2026-12-27 21:59"))
	if n := len(f.m.Notify.Told); n != 1 {
		t.Errorf("within the day: %d", n)
	}
	f.tickTold(f.on("2026-12-27 22:01"))
	if n := len(f.m.Notify.Told); n != 0 {
		t.Errorf("it is long over: %d", n)
	}

	// Ordered for now after a time was told, it waits for a moment: that is neither moved nor cancelled,
	// and those who came for that time hear that it starts.
	f.with(func(m *Manager) {
		a.CutoverPlan = nil
		m.Waves["night"].WindowStart, m.Waves["night"].WindowEnd = nil, nil
	})
	f.planOn("2026-12-28 22:00", d)
	f.lookAt(f.on("2026-12-28 21:30"))
	f.with(func(m *Manager) { d.waitsToCutOver(f.on("2026-12-28 21:40"), "a copy is still running") })
	f.lookAt(f.on("2026-12-28 21:40"))
	f.saysOn("ordered for now, it waits", "2026-12-28 21:45")
	f.with(func(m *Manager) { d.CutoverPlan, d.CutoverOrdered, d.State = nil, nil, "cutover" })
	f.saysOn("and starts", "2026-12-28 21:46", "delta (wave night): its cutover has started. It is expected to be finished at about 22:20 (UTC)")
	f.with(func(m *Manager) { d.State = "synced" })
	f.planOn("2026-12-29 22:00", d)
	f.lookAt(f.on("2026-12-29 21:30"))
	f.with(func(m *Manager) { d.waitsToCutOver(f.on("2026-12-29 21:40"), "a copy is still running") })
	f.lookAt(f.on("2026-12-29 21:40"))
	ms := f.lookAt(f.on("2026-12-29 22:01"))
	if len(ms) != 1 || !strings.HasPrefix(ms[0].Text, "delta (wave night): its cutover, planned for 22:00 (UTC), waits: a copy is still running. It starts by itself as soon as that is over, at the latest at 22:40. ") {
		t.Errorf("it waits for long: %s", texts(ms))
	}
}

// An application group is moved as a whole, and is not named where one of its machines alone is meant.
func TestATimeOfAGroupThatIsChanged(t *testing.T) {
	f := newNearRig(t)
	group := func(at string) {
		t := f.clock(at)
		f.with(func(m *Manager) { m.AppGroups["shop"].planFor(&t) })
	}
	db, app, mq := f.inGroup(f.machine("db", "esx-a", 20), "shop", 1), f.inGroup(f.machine("app", "esx-b", 20), "shop", 2), f.inGroup(f.machine("mq", "esx-c", 20), "shop", 2)
	f.look("12:00")
	group("22:00")
	f.look("21:30")
	group("23:00")
	f.look("21:40")
	ms := f.look("21:42")
	if texts(ms) != "Application group shop (wave night): its cutover, planned for 22:00, is moved to 23:00 (UTC). It is expected to be finished at about 23:25" || ms[0].AppGroup != "shop" {
		t.Fatalf("moved: %s", texts(ms))
	}
	f.look("22:30")
	web := f.inGroup(f.machine("web", "esx-d", 20), "shop", 2)
	f.says("one more in the group, which was told", "22:31")
	f.with(func(m *Manager) { mq.AppGroup = "" })
	f.look("22:32")
	if ms = f.look("22:34"); texts(ms) != "mq (wave night): its cutover, planned for 23:00 (UTC), is cancelled. No other time is planned" || ms[0].AppGroup != "" {
		t.Errorf("one left the group: %s", texts(ms))
	}
	f.with(func(m *Manager) {
		m.AppGroups["shop"].planFor(nil)
		m.groupWaits(m.AppGroups["shop"], f.at, "admin", nil)
	})
	f.look("22:35")
	f.says("the group is ordered for now, and waits", "22:40")
	f.with(func(m *Manager) { m.AppGroups["shop"].planFor(nil) })
	f.look("22:41")
	f.says("that is taken back", "22:43", "Application group shop (wave night): its cutover, planned for 23:00 (UTC), is cancelled. No other time is planned")
	for _, j := range []*Job{db, app, web} {
		if f.m.Notify.Told[j.ID] != nil {
			t.Errorf("%s is kept", j.Name)
		}
	}

	// Without a wave, those that left it are named by themselves.
	f.with(func(m *Manager) { db.Wave, app.Wave, web.Wave = "", "", "" })
	group("23:50")
	f.look("23:20")
	group("23:59")
	f.look("23:25")
	f.says("moved without a wave", "23:27", "Application group shop: its cutover, planned for 23:50, is moved to 23:59 (UTC). It is expected to be finished at about 00:25")
	f.with(func(m *Manager) { app.AppGroup, web.AppGroup = "", "" })
	f.look("23:30")
	f.says("two left the group", "23:32", "2 machines: their cutover, planned for 23:59 (UTC), is cancelled. No other time is planned. Machines: app, web")
}

// After a restart nothing is said twice, and what happened meanwhile is.
func TestWhatWasToldIsKnownAfterARestart(t *testing.T) {
	f := newNearRig(t)
	a, b, c := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 30), f.machine("charlie", "esx-c", 30)
	f.look("12:00")
	f.plan("22:00", a, b)
	f.plan("23:00", c)
	f.with(func(m *Manager) { a.CutoverAsked = ptrTime(f.clock("21:00")) }) // a try before that
	f.look("21:30")
	f.restart()
	f.says("nothing is new", "21:35")
	f.plan("23:00", b)
	f.restart()
	f.look("21:40")
	f.says("moved meanwhile", "21:42", "Wave night: the cutover of 1 of 2 machines, planned for 22:00, is moved to 23:00 (UTC). It is expected to be finished at about 23:35. Machine: bravo")
	f.begin("22:00", a)
	f.restart()
	f.says("it began meanwhile", "22:01", "alpha (wave night): its cutover has started. It is expected to be finished at about 22:35 (UTC)")
	f.restart()
	f.says("once", "22:02")
	f.restart()
	f.says("half an hour before", "22:30", "Wave night: the cutover of 2 machines is planned for 23:00 (UTC). It is expected to be finished at about 23:35. Machines: bravo, charlie")
	f.with(func(m *Manager) { c.PlanWait = "a copy is still running" })
	f.look("23:02")
	f.restart()
	f.says("that it waits was said", "23:03")
	f.plan("23:10", c)
	f.look("23:10")
	f.says("the message that it waits names the other time", "23:11", "charlie (wave night): its cutover, planned for 23:10 (UTC), waits: a copy is still running. It starts by itself as soon as that is over, at the latest at 00:10. After that it does not")
	f.says("so it is not said again", "23:12")
	f.plan("23:30", c)
	f.look("23:13")
	f.says("another time once more", "23:15", "charlie (wave night): its cutover, planned for 23:10, is moved to 23:30 (UTC). It is expected to be finished at about 00:05")
	f.restart()
	f.says("it waits at that time too", "23:32", "charlie (wave night): its cutover, planned for 23:30 (UTC), waits: a copy is still running. It starts by itself as soon as that is over, at the latest at 00:30. After that it does not")

	// Every destination was switched off for hours: what began meanwhile is no news.
	manual := notifyManual
	notifyManual = true
	t.Cleanup(func() { notifyManual = manual })
	f.with(func(m *Manager) { m.ntf.running = false })
	f.begin("23:40", c)
	f.with(func(m *Manager) { m.notifyEnsure() })
	f.says("it began long ago", "02:00")
	if n := len(f.m.Notify.Told); n != 1 || f.m.Notify.Told[b.ID] == nil {
		t.Errorf("kept: %v", f.m.Notify.Told)
	}
}

// A change is said to those who were told the time before, and to nobody else.
func TestAChangeIsSaidToThoseWhoKnewTheTime(t *testing.T) {
	h := newHookSrv(t)
	m, _, first := notifyTestManager(t, h, nil)
	now := time.Now()
	m.mu.Lock()
	m.now = func() time.Time { return now }
	at := now.Add(20 * time.Minute)
	j := &Job{ID: "ja", Name: "web-01", Token: "t", State: "synced", CutoverPlan: &at}
	m.Jobs["ja"] = j
	m.mu.Unlock()
	round := func(what string, after time.Duration, want ...string) {
		t.Helper()
		now = now.Add(after)
		m.testWatch(now)
		m.notifyFlush()
		m.ntf.wg.Wait()
		var got []string
		for _, x := range h.msgs(t) {
			got = append(got, x.Kind)
		}
		if h.reset(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	round("the first is told", 0, "cutover.soon")
	m.mu.Lock()
	d := *m.Notify.Destinations[0]
	d.ID, d.Name = "second", "second"
	m.secretSet("notify/second/url", m.secretGet("notify/"+first+"/url"))
	m.Notify.Destinations = append(m.Notify.Destinations, &d)
	later := at.Add(3 * time.Hour)
	j.CutoverPlan = &later
	m.mu.Unlock()
	round("a new one, and the time is moved", time.Second)
	round("the first alone knew the old time", startQuiet, "cutover.moved")
	round("both half an hour before", later.Sub(now)-startAhead, "cutover.soon", "cutover.soon")
	m.mu.Lock()
	m.Notify.Destinations[0].Off = true
	j.CutoverPlan = nil
	m.mu.Unlock()
	round("the first is switched off", time.Second)
	round("and hears nothing", startQuiet, "cutover.cancelled")
	m.mu.Lock()
	m.Notify.Destinations[0].Off = false
	m.mu.Unlock()
	round("nor later", time.Minute)
}

// What was planned three weeks ago is forgotten by many: it is said on the last working day before it.
func TestATimePlannedLongBeforeIsSaidAWorkingDayAhead(t *testing.T) {
	f := newNearRig(t)
	a, b, c := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 30), f.machine("charlie", "esx-c", 30)
	d, e := f.machine("delta", "esx-d", 30), f.machine("echo", "esx-e", 30)
	// 2026-12-28 is a Monday.
	f.planOn("2026-12-28 22:00", a, b)
	f.with(func(m *Manager) { d.Wave, d.CutoverPlan = "", ptrTime(f.on("2026-12-28 22:00").Add(20*time.Second)) })
	f.tickTold(f.on("2026-12-07 10:00")) // it is noted while nobody looks
	f.with(func(m *Manager) {
		if len(m.LongPlans) != 3 {
			t.Errorf("noted: %v", m.LongPlans)
		}
		e.Wave = "day"
	})
	f.planOn("2026-12-28 22:00", c, e) // planned later for the same time: one with the others, one of another wave
	f.saysOn("two weeks", "2026-12-14 22:00")
	f.restart()
	f.saysOn("it is too early", "2026-12-25 07:59")
	ms := f.lookAt(f.on("2026-12-25 08:00"))
	if texts(ms) != "Wave night: the cutover of 3 machines is planned for Monday 2026-12-28 22:00 (UTC). It is expected to be finished at about 2026-12-28 22:35. If that no longer suits, the time can still be changed in hcimig. Machines: alpha, bravo, charlie\n"+
		"delta: its cutover is planned for Monday 2026-12-28 22:00 (UTC). It is expected to be finished at about 2026-12-28 22:35. If that no longer suits, the time can still be changed in hcimig" {
		t.Fatalf("on Friday: %s", texts(ms))
	}
	if ms[0].Kind != "cutover.ahead" || ms[0].Category != catStart || ms[0].Count != 3 {
		t.Errorf("on Friday: %+v", ms[0])
	}
	f.saysOn("once", "2026-12-25 08:01")
	f.restart()
	f.saysOn("once", "2026-12-28 09:00")
	f.planOn("2026-12-28 09:30", d)
	f.saysOn("somebody is at it", "2026-12-28 09:01")
	f.planOn("2026-12-28 23:30", d)
	f.lookAt(f.on("2026-12-28 09:02"))
	f.saysOn("it can still be moved", "2026-12-28 09:04", "delta: its cutover, planned for 22:00, is moved to 23:30 (UTC). It is expected to be finished at about 00:05")
	f.with(func(m *Manager) { d.CutoverPlan, d.State = nil, "cutover" })
	f.saysOn("one of them is started by hand long before", "2026-12-28 12:00", "delta: its cutover has started. It is expected to be finished at about 12:35 (UTC)")
	f.with(func(m *Manager) { e.CutoverPlan, e.State = nil, "cutover" })
	f.saysOn("another, of which nobody was told", "2026-12-28 12:01")
	f.saysOn("half an hour before all the same", "2026-12-28 21:30", "Wave night: the cutover of 3 machines is planned for 22:00 (UTC). It is expected to be finished at about 22:35. Machines: alpha, bravo, charlie")
	f.with(func(m *Manager) { a.CutoverPlan, a.State = nil, "cutover"; delete(m.Jobs, b.ID) })
	f.lookAt(f.on("2026-12-28 22:00"))
	if n := len(f.m.LongPlans); n != 0 {
		t.Errorf("%d are kept", n)
	}

	// Moved to a time that is long ahead again, it is said on the working day before that one too; the
	// manager was away in the morning, or for too long.
	g, h := f.machine("golf", "esx-g", 30), f.machine("hotel", "esx-h", 30)
	f.planOn("2027-01-20 22:00", g) // a Wednesday
	f.planOn("2027-01-20 21:00", h)
	f.lookAt(f.on("2026-12-29 10:00"))
	f.lookAt(f.on("2027-01-19 08:00"))
	f.planOn("2027-02-20 22:00", g) // a Saturday
	f.lookAt(f.on("2027-01-19 09:00"))
	f.saysOn("moved", "2027-01-19 09:02", "golf (wave night): its cutover, planned for Wednesday 2027-01-20 22:00, is moved to Saturday 2027-02-20 22:00 (UTC). It is expected to be finished at about 2027-02-20 22:35")
	f.with(func(m *Manager) { h.CutoverPlan, h.State = nil, "cutover" })
	f.lookAt(f.on("2027-01-20 21:00"))
	f.restart()
	f.saysOn("the manager comes back at noon", "2027-02-19 12:00", "golf (wave night): its cutover is planned for Saturday 2027-02-20 22:00 (UTC). It is expected to be finished at about 2027-02-20 22:35. If that no longer suits, the time can still be changed in hcimig")
	f.with(func(m *Manager) { h.State = "synced"; g.CutoverPlan, g.State = nil, "cutover" })
	f.planOn("2027-03-20 22:00", h)
	f.lookAt(f.on("2027-03-01 12:00"))
	f.restart()
	f.saysOn("only just before", "2027-03-20 21:30", "hotel (wave night): its cutover is planned for 22:00 (UTC). It is expected to be finished at about 22:35")

	// At night after a working day.
	f.planOn("2027-04-20 02:00", h) // a Tuesday
	f.lookAt(f.on("2027-04-01 12:00"))
	f.saysOn("in the night after Monday", "2027-04-19 08:00", "hotel (wave night): its cutover is planned for Tuesday 2027-04-20 02:00 (UTC). It is expected to be finished at about 02:35. If that no longer suits, the time can still be changed in hcimig")
}

// The scheduler's round notes what is planned long ahead and forgets what is over, also while nobody looks.
func TestTheSchedulerKeepsWhatWasTold(t *testing.T) {
	f := newNearRig(t)
	a, now := f.machine("alpha", "esx-a", 30), time.Now().UTC()
	at := now.Add(startLong + time.Hour).Truncate(time.Minute)
	f.with(func(m *Manager) {
		f.at, a.CutoverPlan = now, &at
		m.Notify.Told = map[string]*startTold{"over": {At: now.Add(-startOver - time.Minute)}, "today": {At: now.Add(time.Minute - startOver)}}
	})
	f.m.schedulerTick()
	f.with(func(m *Manager) {
		if m.Notify.Told["over"] != nil || m.Notify.Told["today"] == nil {
			t.Errorf("told: %v", m.Notify.Told)
		}
		if len(m.LongPlans) != 1 || !m.LongPlans[a.ID].Equal(at) {
			t.Errorf("noted: %v", m.LongPlans)
		}
	})
}

// The day before is a day of those who are told: Monday to Friday, by their clock.
func TestTheLastWorkingDayBeforeACutover(t *testing.T) {
	bangkok, lima := zoneOf("Asia/Bangkok"), zoneOf("America/Lima")
	for _, x := range []struct {
		at   string // UTC
		l    *time.Location
		want string
	}{
		{"2026-12-24 22:00", time.UTC, "Wed 2026-12-23 08:00"},
		{"2026-12-26 22:00", time.UTC, "Fri 2026-12-25 08:00"},
		{"2026-12-27 01:00", time.UTC, "Fri 2026-12-25 08:00"},
		{"2026-12-28 01:00", time.UTC, "Fri 2026-12-25 08:00"},
		{"2026-12-28 16:59", bangkok, "Fri 2026-12-25 08:00"},
		{"2026-12-28 17:00", bangkok, "Mon 2026-12-28 08:00"}, // midnight there: Tuesday
		{"2026-12-29 02:00", lima, "Fri 2026-12-25 08:00"},    // still Monday there
		{"2027-01-01 12:00", time.UTC, "Thu 2026-12-31 08:00"},
	} {
		at, _ := time.Parse("2006-01-02 15:04", x.at)
		if got := workdayBefore(at, x.l).Format("Mon 2006-01-02 15:04"); got != x.want {
			t.Errorf("%s in %v: %s, want %s", x.at, x.l, got, x.want)
		}
	}

	// Two destinations in two zones: each on its morning.
	f := newNearRig(t)
	f.with(func(m *Manager) {
		m.Notify.Destinations[0].Zone = "Asia/Bangkok"
		m.Notify.Destinations = append(m.Notify.Destinations, &NotifyDest{ID: "l", Name: "l", Kind: "webhook", Events: notifyCategories, Zone: "America/Lima"},
			&NotifyDest{ID: "x", Name: "x", Kind: "webhook", Events: []string{"problem"}, Zone: "Asia/Bangkok"})
	})
	a := f.machine("alpha", "esx-a", 30)
	f.planOn("2026-12-24 15:00", a)
	to := func(at string) string {
		f.t.Helper()
		f.with(func(m *Manager) { f.at = f.on(at); m.longPlansTick(f.at) })
		f.m.notifyStarts(f.at)
		f.m.ntf.mu.Lock()
		defer f.m.ntf.mu.Unlock()
		out := ""
		for _, ev := range f.m.ntf.queue {
			out += ev.Kind + fmt.Sprint(ev.start.to)
		}
		f.m.ntf.queue = nil
		return out
	}
	for _, x := range [][2]string{{"2026-12-01 10:00", ""}, {"2026-12-23 00:59", ""}, {"2026-12-23 01:00", "cutover.ahead[d]"}, {"2026-12-23 12:59", ""},
		{"2026-12-23 13:00", "cutover.ahead[l]"}, {"2026-12-23 13:01", ""}, {"2026-12-24 14:30", "cutover.soon[d l]"}} {
		if got := to(x[0]); got != x[1] {
			t.Errorf("%s: %q, want %q", x[0], got, x[1])
		}
	}
}
