package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

type nearRig struct {
	*finishRig
	zone *time.Location
}

// newNearRig: the rig of finish_test.go with one destination that is told everything.
func newNearRig(t *testing.T) *nearRig {
	f := &nearRig{newFinishRig(t), time.UTC}
	f.with(func(m *Manager) {
		m.Notify = &NotifySettings{Destinations: []*NotifyDest{{ID: "d", Name: "d", Kind: "webhook", Events: notifyCategories}}}
		m.ntf.running = true
	})
	return f
}

// look: the messages that the look at that time puts in line.
func (f *nearRig) look(at string) []*NotifyMessage {
	f.t.Helper()
	return f.lookAt(f.clock(at))
}

// tickTold: the scheduler's part in these messages. Not its whole round: that starts what is planned, by the
// real clock, so a test with a fixed date would fail from that day on.
func (f *nearRig) tickTold(at time.Time) {
	f.with(func(m *Manager) { f.at = at; m.toldTick(at); m.longPlansTick(at) })
}

func (f *nearRig) lookAt(at time.Time) []*NotifyMessage {
	f.tickTold(at)
	f.m.notifyStarts(at)
	f.m.ntf.mu.Lock()
	defer f.m.ntf.mu.Unlock()
	evs := f.m.ntf.queue
	f.m.ntf.queue = nil
	return notifyMessages(evs, "id", "", "https://m", f.at, f.zone)
}

// says: the texts of these messages, none of them "".
func (f *nearRig) says(what, at string, want ...string) {
	f.t.Helper()
	if got := texts(f.look(at)); got != strings.Join(want, "\n") {
		f.t.Errorf("%s, at %s:\n got %s\nwant %s", what, at, got, strings.Join(want, "\n"))
	}
}

// anew: nobody was told anything.
func (f *nearRig) anew() { f.with(func(m *Manager) { m.Notify.Told = nil }) }

func texts(ms []*NotifyMessage) string {
	var l []string
	for _, x := range ms {
		l = append(l, x.Text)
	}
	return strings.Join(l, "\n")
}

func (f *nearRig) plan(at string, js ...*Job) {
	t := f.clock(at)
	f.with(func(m *Manager) {
		for _, j := range js {
			j.CutoverPlan = &t
		}
	})
}

// begin: the scheduler, or a person, starts these at that time.
func (f *nearRig) begin(at string, js ...*Job) {
	f.with(func(m *Manager) {
		f.at = f.clock(at)
		for _, j := range js {
			j.CutoverPlan, j.PlanWait, j.State = nil, "", "cutover"
			j.Progress, j.Passes = nil, append(j.Passes, Pass{Start: f.at, Final: true})
		}
	})
}

// A planned cutover began without a word to anybody. Now it is said half an hour ahead and when it
// starts: once, for all of a wave together.
func TestAPlannedCutoverIsSaidBeforeItComes(t *testing.T) {
	f := newNearRig(t)
	a, b, c := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 120), f.machine("charlie", "esx-c", 90)
	f.says("nothing is planned", "12:00")
	f.plan("22:00", a, b, c)
	f.says("it is long to go", "21:29")
	f.says("half an hour ahead", "21:30", "Wave night: the cutover of 3 machines is planned for 22:00 (UTC). It is expected to be finished at about 00:05. Machines: alpha, bravo, charlie")
	f.says("once", "21:31")
	f.says("its minute", "22:00")
	f.begin("22:00", a, b)
	f.says("they start, one later than the others", "22:01", "Wave night: the cutover of 3 machines has started. It is expected to be finished at about 00:05 (UTC). Machines: alpha, bravo, charlie")
	f.begin("22:01", c)
	f.says("once", "22:02")
	f.says("once", "22:03")
	if len(f.m.starts) != 0 {
		t.Errorf("what has begun is kept: %v", f.m.starts)
	}

	// One machine, whose own page it links to; the rest of what a program can use.
	d := f.machine("delta", "esx-d", 30)
	f.with(func(m *Manager) { d.Plan = &JobPlan{Owner: "Acme"} })
	f.plan("23:00", d)
	f.zone = zoneOf("Asia/Bangkok")
	ms := f.look("22:30")
	if len(ms) != 1 || ms[0].Text != "delta (wave night, owner Acme): its cutover is planned for 06:00 (UTC+07:00). It is expected to be finished at about 06:35" {
		t.Fatalf("one machine: %+v", ms)
	}
	x := ms[0]
	if x.Kind != "cutover.soon" || x.Category != "cutover-start" || x.Count != 1 || x.Wave != "night" || x.Machine == nil || x.Machine.Name != "delta" || x.Machine.Owner != "Acme" || x.Machines != nil || x.Link != "https://m/#/machine/"+d.ID {
		t.Errorf("one machine: %+v", x)
	}
	if b, _ := json.Marshal(x.Cutover); string(b) != `{"planned_at":"2026-12-22T23:00:00Z","finish":"2026-12-22T23:35:00Z"}` {
		t.Errorf("its times: %s", b)
	}
}

// What starts together is one message, with its own name: a wave, an application group, machines
// without either.
func TestOneMessageForAllThatStartTogether(t *testing.T) {
	f := newNearRig(t)
	out := func(js ...*Job) {
		f.with(func(m *Manager) {
			for _, j := range js {
				j.Wave = ""
			}
		})
	}
	group := func(at string, name string) {
		t := f.clock(at)
		f.with(func(m *Manager) { m.AppGroups[name].planFor(&t) })
	}
	db, app := f.inGroup(f.machine("db", "esx-a", 20), "shop", 1), f.inGroup(f.machine("app", "esx-b", 20), "shop", 2)
	f.look("12:00")
	group("22:00", "shop")
	f.says("a group in its wave", "21:30", "Application group shop (wave night): its cutover is planned for 22:00 (UTC). It is expected to be finished at about 22:25")
	if u := f.m.starts; len(u) != 1 {
		t.Errorf("%d units", len(u))
	}
	web := f.machine("web", "esx-c", 20)
	f.anew()
	f.plan("22:20", web)
	group("22:20", "shop")
	ms := f.look("21:55")
	if len(ms) != 1 || ms[0].Text != "Wave night: the cutover of 3 machines is planned for 22:20 (UTC). It is expected to be finished at about 22:45. Machines: app, db, web" || ms[0].AppGroup != "" || ms[0].Link != "https://m/#/waves/night" || len(ms[0].Machines) != 3 || ms[0].Machine != nil {
		t.Fatalf("a group with another machine of its wave: %s", texts(ms))
	}

	// Its machines are in two waves, or in none: the group has its own message.
	f.anew()
	f.with(func(m *Manager) { m.Waves["day"] = &Wave{Name: "day"}; app.Wave = "day" })
	group("23:00", "shop")
	f.plan("23:00", web)
	ms = f.look("22:30")
	if len(ms) != 2 || texts(ms) != "Application group shop: its cutover is planned for 23:00 (UTC). It is expected to be finished at about 23:25\nweb (wave night): its cutover is planned for 23:00 (UTC). It is expected to be finished at about 23:25" {
		t.Fatalf("a group in two waves: %s", texts(ms))
	}
	if ms[0].AppGroup != "shop" || ms[0].Link != "https://m/#/groups/shop" || ms[0].Wave != "" || ms[0].Count != 2 {
		t.Errorf("the group: %+v", ms[0])
	}
	out(db, app, web)
	f.anew()
	group("23:40", "shop")
	x, y := f.machine("xray", "esx-d", 20), f.machine("yankee", "esx-e", 0)
	out(x, y)
	f.plan("23:40", web, x, y)
	f.with(func(m *Manager) {
		x.Plan, y.Plan = &JobPlan{Owner: "Acme"}, &JobPlan{Owner: "Globex"}
		at := f.clock("23:40").Add(20 * time.Second)
		x.CutoverPlan = &at // the same minute
	})
	ms = f.look("23:10")
	if len(ms) != 2 || ms[0].Text != "3 machines: their cutover is planned for 23:40 (UTC). It is expected to be finished at about 00:05, 1 machine not counted. Machines: web, xray (owner Acme), yankee (owner Globex)" || !strings.HasPrefix(ms[1].Text, "Application group shop: ") {
		t.Fatalf("machines without a wave: %s", texts(ms))
	}
	if ms[0].Link != "https://m/#/machines?view=table" || ms[0].Cutover.Unknown != 1 {
		t.Errorf("machines without a wave: %+v", ms[0])
	}

	// A person starts the group by hand before its time.
	f.anew()
	group("23:55", "shop")
	f.look("23:46")
	f.begin("23:47", db, app)
	f.with(func(m *Manager) { m.AppGroups["shop"].planFor(nil) })
	if ms = f.look("23:47"); len(ms) != 1 || !strings.HasPrefix(ms[0].Text, "Application group shop: its cutover has started. ") {
		t.Fatalf("the group by hand: %s", texts(ms))
	}
	f.with(func(m *Manager) {
		for _, j := range []*Job{db, app} {
			j.State, j.Passes = "synced", j.Passes[:len(j.Passes)-1]
		}
	})

	// One of the group is cut over already, and one is by itself before the others: the group is the
	// rest. Machines of one owner.
	f.with(func(m *Manager) {
		m.AppGroups["shop"].planFor(nil)
		web.CutoverPlan, x.CutoverPlan, y.CutoverPlan = nil, nil, nil
	})
	mq, old := f.inGroup(f.machine("mq", "esx-f", 20), "shop", 2), f.inGroup(f.machine("old", "esx-g", 20), "shop", 2)
	out(mq, old)
	f.with(func(m *Manager) { old.State, y.Plan = "done", x.Plan })
	f.anew()
	group("02:00", "shop")
	f.plan("02:00", x, y)
	ms = f.look("01:30")
	if len(ms) != 2 || ms[0].Count != 3 || !strings.HasPrefix(ms[1].Text, "2 machines (owner Acme): their cutover is planned for 02:00 (UTC). ") || !strings.HasSuffix(ms[1].Text, ". Machines: xray, yankee") {
		t.Fatalf("one of the group is cut over already: %s", texts(ms))
	}
	f.begin("01:40", mq)
	f.says("one of the group begins", "01:40", "mq: its cutover has started. It is expected to be finished at about 02:05 (UTC)")
	f.begin("02:00", app)
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		g.planFor(nil)
		g.Cut = &GroupCut{Phase: "final-copies", Members: map[string]*GroupMember{db.ID: {}, app.ID: {}}}
	})
	if ms = f.look("02:00"); len(ms) != 1 || !strings.HasPrefix(ms[0].Text, "Application group shop: its cutover has started") || ms[0].Count != 2 {
		t.Fatalf("and then the group: %s", texts(ms))
	}
}

// What is known already is not said: what was told before a restart, what a person orders for now, and
// what is planned for a moment from now (its start is).
func TestWhatIsKnownIsNotSaidAgain(t *testing.T) {
	f := newNearRig(t)
	a, b := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 30)
	f.plan("22:00", a)
	f.says("the manager was away half an hour before", "21:45", "alpha (wave night): its cutover is planned for 22:00 (UTC). It is expected to be finished at about 22:35")
	f.with(func(m *Manager) { m.starts = nil })
	f.says("and is started anew", "21:46")
	f.begin("22:00", a)
	f.says("but it starts", "22:00", "alpha (wave night): its cutover has started. It is expected to be finished at about 22:35 (UTC)")

	w := f.machine("whisky", "esx-w", 30)
	f.plan("22:00", w)
	f.with(func(m *Manager) { m.starts, w.PlanWait = nil, "a copy is still running" })
	f.says("the manager comes back, and it waits", "22:02", "whisky (wave night): its cutover, planned for 22:00 (UTC), waits: a copy is still running. It starts by itself as soon as that is over, at the latest at 23:00. After that it does not")
	f.with(func(m *Manager) { m.starts = nil })
	f.says("and is started anew", "22:03")
	f.begin("22:03", w)
	f.look("22:03")

	f.plan("22:10", b)
	f.says("in four minutes", "22:06")
	f.begin("22:10", b)
	f.says("its start is said", "22:10", "bravo (wave night): its cutover has started. It is expected to be finished at about 22:45 (UTC)")

	c := f.machine("charlie", "esx-c", 30)
	f.look("22:11")
	f.with(func(m *Manager) { c.waitsToCutOver(f.at, "a copy is still running") })
	f.says("ordered for now, it waits", "22:15")
	f.begin("22:15", c)
	f.says("and starts", "22:16")

	// Nobody wants to be told.
	e := f.machine("echo", "esx-e", 30)
	f.plan("23:59", e)
	f.with(func(m *Manager) { m.Notify.Destinations[0].Off = true })
	f.says("switched off", "23:30")
	f.with(func(m *Manager) { m.Notify.Destinations[0].Off, m.Notify.Destinations[0].Events = false, nil })
	f.says("a destination of before", "23:31")
	if f.m.starts != nil {
		t.Error("it is looked at although nobody wants to be told")
	}
	f.with(func(m *Manager) { m.Notify = nil })
	f.says("no destination", "23:32")
}

// A person begins before the time that was said.
func TestACutoverThatBeginsBeforeItsTimeIsSaid(t *testing.T) {
	f := newNearRig(t)
	a, b, c := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 30), f.machine("charlie", "esx-c", 30)
	f.look("12:00")
	f.plan("22:00", a, b, c)
	f.look("21:30")
	f.begin("21:40", a)
	f.says("one of them", "21:40", "alpha (wave night): its cutover has started. It is expected to be finished at about 22:15 (UTC)")
	f.says("the others keep their time", "22:00")
	f.begin("22:00", b, c)
	f.says("and start then", "22:00", "Wave night: the cutover of 2 machines has started. It is expected to be finished at about 22:35 (UTC). Machines: bravo, charlie")

	d, e := f.machine("delta", "esx-d", 30), f.machine("echo", "esx-e", 30)
	x := f.machine("xray", "esx-x", 30)
	f.plan("23:00", d, e, x)
	f.look("22:30")
	f.with(func(m *Manager) {
		d.ThenCutover, d.CutoverPlan, d.State = true, nil, "syncing" // a copy comes first
		x.CutoverPlan = nil                                          // taken back
	})
	f.begin("22:35", e)
	f.says("all of them", "22:35", "Wave night: the cutover of 2 machines has started. It is expected to be finished at about 23:10 (UTC). Machines: delta, echo")
	f.says("nothing is left", "23:00", "xray (wave night): its cutover, planned for 23:00 (UTC), is cancelled. No other time is planned")
	f.says("once", "23:01")
}

// Its time has come and something is in its way: what that is, and until when it still starts.
func TestAPlannedCutoverThatWaitsIsSaid(t *testing.T) {
	f := newNearRig(t)
	var js []*Job
	for _, n := range []string{"alpha", "bravo", "charlie", "delta"} {
		js = append(js, f.machine(n, "esx-"+n, 30))
	}
	a, b, c, d := js[0], js[1], js[2], js[3]
	wait := func(why string, js ...*Job) {
		f.with(func(m *Manager) {
			for _, j := range js {
				j.PlanWait = why
			}
		})
	}
	const copying, away = "a copy is still running", "the source is not reporting in"
	f.look("12:00")
	f.plan("22:00", a)
	f.look("21:30")
	wait(copying, a)
	f.says("not at once", "22:00")
	ms := f.look("22:01")
	if len(ms) != 1 || ms[0].Text != "alpha (wave night): its cutover, planned for 22:00 (UTC), waits: a copy is still running. It starts by itself as soon as that is over, at the latest at 23:00. After that it does not" {
		t.Fatalf("one waits: %+v", ms)
	}
	if b, _ := json.Marshal(ms[0].Cutover); ms[0].Kind != "cutover.waits" || ms[0].Detail != copying || !strings.HasSuffix(string(b), `,"until":"2026-12-22T23:00:00Z"}`) {
		t.Errorf("one waits: %+v, %s", ms[0], b)
	}
	wait(away+".", a)
	f.says("once, whatever it waits for", "22:10")
	f.begin("22:20", a)
	f.says("then it starts", "22:20", "alpha (wave night): its cutover has started. It is expected to be finished at about 22:55 (UTC)")

	// Some of a wave, for two reasons, and its window ends before the hour is over.
	f.with(func(m *Manager) { f.window("22:00", "23:30") })
	f.plan("23:00", b, c, d)
	f.look("22:30")
	f.begin("23:00", b)
	f.look("23:00")
	wait(copying, c)
	f.says("one of three", "23:02", "Wave night: the cutover of 1 of 3 machines, planned for 23:00 (UTC), waits: a copy is still running. It starts by itself as soon as that is over, at the latest at 23:30. After that it does not. Machine: charlie")
	f.anew()
	f.plan("23:10", c, d)
	f.look("23:05")
	wait(away, d)
	f.says("for two reasons", "23:11", "Wave night: the cutover of 2 machines, planned for 23:10 (UTC), waits: a copy is still running (charlie); the source is not reporting in (delta). It starts by itself as soon as that is over, at the latest at 23:30. After that it does not")

	// Without a wave, for one reason.
	f.with(func(m *Manager) { c.Wave, d.Wave, b.Wave, b.State = "", "", "", "synced" })
	f.anew()
	f.plan("23:40", b, c, d)
	wait("", b, c)
	f.look("23:30")
	wait(away, c, d)
	f.says("two of three", "23:45", "3 machines: the cutover of 2 of them, planned for 23:40 (UTC), waits: the source is not reporting in. It starts by itself as soon as that is over, at the latest at 00:40. After that it does not. Machines: charlie, delta")
	wait("", c, d)
	f.anew()
	f.plan("23:50", b, c, d)
	f.look("23:49")
	wait(away+".", b, c, d)
	f.says("all three", "23:52", "3 machines: their cutover, planned for 23:50 (UTC), waits: the source is not reporting in. It starts by itself as soon as that is over, at the latest at 00:50. After that it does not. Machines: bravo, charlie, delta")
}

// One that has its turn after the machine that stands in for it is as it should be. A group waits as
// a whole.
func TestAGroupThatWaitsAndATurnThatDoesNot(t *testing.T) {
	f := newNearRig(t)
	a, b := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 30)
	f.look("12:00")
	f.plan("22:00", a, b)
	f.look("21:30")
	f.begin("22:00", a)
	f.with(func(m *Manager) {
		b.PairWait = &PairWait{why: "alpha, which stands in for it, is away"}
		b.PlanWait = b.PairWait.why
	})
	f.look("22:00")
	f.says("its turn comes", "22:05")
	f.with(func(m *Manager) { b.PlanWait = "the source is not reporting in" })
	f.says("but then something is in its way", "22:10", "Wave night: the cutover of 1 of 2 machines, planned for 22:00 (UTC), waits: the source is not reporting in. It starts by itself as soon as that is over, at the latest at 23:00. After that it does not. Machine: bravo")

	db, app := f.inGroup(f.machine("db", "esx-c", 20), "shop", 1), f.inGroup(f.machine("app", "esx-d", 20), "shop", 2)
	at := f.clock("22:30")
	f.with(func(m *Manager) { m.AppGroups["shop"].planFor(&at) })
	ant := f.machine("ant", "esx-e", 20)
	f.plan("22:30", ant)
	f.look("22:11")
	f.with(func(m *Manager) {
		until := f.clock("01:30")
		g := m.AppGroups["shop"]
		g.PlanWait, g.PlanUntil, ant.PlanWait = "1 of its machines is not ready", &until, "a copy is still running"
	})
	f.says("a group and a machine of its wave", "22:32", "Wave night: the cutover of 3 machines, planned for 22:30 (UTC), waits: a copy is still running (ant); 1 of its machines is not ready (application group shop). It starts by itself as soon as that is over, at the latest at 23:30. After that it does not")
	f.with(func(m *Manager) { ant.CutoverPlan = nil })

	f.anew()
	at = f.clock("23:00")
	f.with(func(m *Manager) { m.AppGroups["shop"].planFor(&at) })
	f.look("22:40")
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		g.PlanWait, g.PlanWaitFor = "web, which stands in for db, is away", &PairWait{}
	})
	f.says("its turn comes", "23:05")
	f.with(func(m *Manager) {
		until := f.clock("01:30")
		g := m.AppGroups["shop"]
		g.PlanWait, g.PlanWaitFor, g.PlanUntil = "1 of its machines is not ready (db: a copy is still running)", nil, &until
	})
	f.says("a machine of it is not ready", "23:06", "Application group shop (wave night): its cutover, planned for 23:00 (UTC), waits: 1 of its machines is not ready (db: a copy is still running). It starts by itself as soon as that is over, at the latest at 01:30. After that it does not")
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		g.planFor(nil)
		g.Cut = &GroupCut{Phase: "copies-before", Members: map[string]*GroupMember{db.ID: {}, app.ID: {}}}
	})
	if ms := f.look("23:20"); len(ms) != 1 || !strings.HasPrefix(ms[0].Text, "Application group shop (wave night): its cutover has started") {
		t.Errorf("the group starts: %+v", ms)
	}
	// The next part of it, and a group that a person ordered for now, are planned by hcimig.
	f.with(func(m *Manager) {
		g, now := m.AppGroups["shop"], f.at
		g.Cut = nil
		m.groupWaits(g, now, "admin", nil)
		g.PlanWait = "something"
	})
	f.says("ordered for now", "23:30")
}

// Who is told: a destination that is there already is not, a new one is, one of LINE only where that
// was asked for; "everything" is everything. Its times are those of whoever set it up.
func TestWhoIsToldBeforeACutover(t *testing.T) {
	h := newHookSrv(t)
	m, srv, id := notifyTestManager(t, h, nil)
	zone := ""
	ask := func(d map[string]interface{}) map[string]interface{} {
		t.Helper()
		b, _ := json.Marshal(map[string]interface{}{"destination": d})
		req, _ := http.NewRequest("POST", srv.URL+"/api/notifications", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+m.Admin)
		req.Header.Set("X-Hcimig", "1")
		if zone != "" {
			req.Header.Set("X-Hcimig-TZ", zone)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out map[string]interface{}
		if json.NewDecoder(r.Body).Decode(&out); r.StatusCode != 200 {
			t.Fatalf("%d %v", r.StatusCode, out)
		}
		for _, x := range out["destinations"].([]interface{}) {
			if v := x.(map[string]interface{}); v["id"] == d["id"] || v["name"] == d["name"] {
				return v
			}
		}
		t.Fatalf("not there: %v", out)
		return nil
	}
	all := "[problem offline platform cutover-start cutover-done wave-done]"
	if d := ask(map[string]interface{}{"id": id}); fmt.Sprint(d["events"]) != all || d["zone"] != "" {
		t.Errorf("a new one: %v", d)
	}
	m.mu.Lock()
	m.Notify.Destinations[0].Events = nil // as it was kept until 2026-12-26
	m.mu.Unlock()
	if d := ask(map[string]interface{}{"id": id, "off": false}); fmt.Sprint(d["events"]) != "[problem offline platform cutover-done wave-done]" {
		t.Errorf("one of before: %v", d)
	}
	if d := ask(map[string]interface{}{"id": id, "events": []string{}}); fmt.Sprint(d["events"]) != all {
		t.Errorf("everything: %v", d)
	}
	for _, c := range []struct{ asks, want string }{{"Asia/Bangkok", "Asia/Bangkok"}, {"", "Asia/Bangkok"}, {"no zone", "Asia/Bangkok"}} {
		zone = c.asks
		if d := ask(map[string]interface{}{"id": id}); d["zone"] != c.want {
			t.Errorf("the zone after %q: %v", c.asks, d["zone"])
		}
	}
	zone = ""
	if d := ask(map[string]interface{}{"name": "line", "kind": "line", "token": "t", "to": []string{lineMe}}); fmt.Sprint(d["events"]) != "[problem platform]" {
		t.Errorf("a new one of LINE: %v", d)
	}

	// The messages themselves, at the watcher's looks and through the webhook.
	at := time.Now().Add(20 * time.Minute).Truncate(time.Minute).UTC()
	m.mu.Lock()
	m.Jobs["ja"] = &Job{ID: "ja", Name: "web-01", Token: "t", State: "synced", CutoverPlan: &at}
	m.Jobs["jb"] = &Job{ID: "jb", Name: "db-01", Token: "t", State: "synced", Wave: "night", CutoverPlan: &at}
	m.mu.Unlock()
	said := func(what string, want ...string) {
		t.Helper()
		m.testRound()
		var got []string
		for _, x := range h.msgs(t) {
			if got = append(got, x.Text); x.Cutover == nil || !x.Cutover.PlannedAt.Equal(at) {
				t.Errorf("%s: %+v", what, x)
			}
		}
		if h.reset(); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s:\n got %s\nwant %s", what, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
		}
	}
	m.testWatch(time.Now().Add(-time.Hour)) // the first look: it is not near yet
	clock := at.Add(7 * time.Hour).Format("15:04")
	said("before", "web-01: its cutover is planned for "+clock+" (UTC+07:00)", "db-01 (wave night): its cutover is planned for "+clock+" (UTC+07:00)")
	said("once")
	m.mu.Lock()
	m.Options.TimeZone = "UTC" // set for all in Settings
	m.Jobs["ja"].CutoverPlan, m.Jobs["ja"].State = nil, "cutover"
	m.Jobs["jc"] = &Job{ID: "jc", Name: "mq-01", Token: "t", State: "synced", CutoverPlan: &at, Wave: "day"}
	m.mu.Unlock()
	said("one starts", "web-01: its cutover has started", "mq-01 (wave day): its cutover is planned for "+at.Format("15:04")+" (UTC)")
	m.mu.Lock()
	m.ntf.running, m.Jobs["jb"].Name = false, "db-02" // nobody was told for a while
	at = at.Add(time.Minute)
	m.notifyEnsure()
	m.mu.Unlock()
	said("they have another time since a moment ago")
}

// Many machines, and a cutover that takes longer than a day.
func TestAMessageBeforeALargeCutover(t *testing.T) {
	f := newNearRig(t)
	f.look("12:00")
	var js []*Job
	for i := 0; i < notifyListMax+2; i++ {
		js = append(js, f.machine(fmt.Sprintf("web-%02d", i), fmt.Sprint("esx-", i), 1500))
	}
	f.plan("22:00", js...)
	ms := f.look("21:30")
	if len(ms) != 1 || ms[0].Text != "Wave night: the cutover of 22 machines is planned for 22:00 (UTC). It is expected to be finished at about 2026-12-24 08:30. Machines: web-00, web-01, web-02, web-03, web-04 and 17 more" {
		t.Fatalf("a large wave: %s", texts(ms))
	}
	if ms[0].Count != 22 || len(ms[0].Machines) != notifyListMax || ms[0].Machines[0].Name != "web-00" {
		t.Errorf("a large wave: %d, %+v", ms[0].Count, ms[0].Machines)
	}
}

// Between two looks a small machine is through, and one that cannot start has failed: that it began is
// said all the same. Not of a try before it was planned.
func TestACutoverThatIsOverAtTheNextLookIsSaid(t *testing.T) {
	f := newNearRig(t)
	a, b, c := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 30), f.machine("charlie", "esx-c", 30)
	f.look("12:00")
	f.plan("22:00", a, b, c)
	f.look("21:30")
	f.with(func(m *Manager) { early := f.clock("21:29"); c.CutoverAsked = &early })
	f.says("an earlier try", "21:31")
	f.says("their minute", "22:00")
	f.with(func(m *Manager) {
		began := f.clock("22:00").Add(2 * time.Second)
		a.CutoverPlan, a.CutoverAsked, a.State = nil, &began, "done"
		b.CutoverPlan, b.CutoverAsked, b.State = nil, &began, "failed"
		c.CutoverPlan = nil // taken back
	})
	f.says("over", "22:01", "Wave night: the cutover of 2 machines has started. Machines: alpha, bravo")
	f.says("once", "22:02")

	db, app := f.inGroup(f.machine("db", "esx-c", 20), "shop", 1), f.inGroup(f.machine("app", "esx-d", 20), "shop", 2)
	at := f.clock("23:00")
	f.with(func(m *Manager) { m.AppGroups["shop"].planFor(&at) })
	f.look("22:30")
	f.with(func(m *Manager) {
		g, end := m.AppGroups["shop"], at.Add(9*time.Second)
		g.planFor(nil)
		g.Cut = &GroupCut{Asked: at.Add(time.Second), Ended: &end, Phase: "not-started", Members: map[string]*GroupMember{db.ID: {}, app.ID: {}}}
	})
	f.says("a group", "23:01", "Application group shop (wave night): its cutover has started")
}

// Where both fall into one round, the start is told before the end.
func TestAStartIsToldBeforeItsEnd(t *testing.T) {
	f := newNearRig(t)
	manual := notifyManual
	notifyManual = true
	t.Cleanup(func() { notifyManual = manual })
	f.with(func(m *Manager) { m.ntf.running = false; m.notifyEnsure() })
	watch := func(at time.Time) (kinds []string) {
		f.with(func(m *Manager) { f.at = at })
		f.m.testWatch(at)
		f.m.ntf.mu.Lock()
		defer f.m.ntf.mu.Unlock()
		for _, x := range notifyMessages(f.m.ntf.queue, "id", "", "", at, f.zone) {
			kinds = append(kinds, x.Kind)
		}
		f.m.ntf.queue = nil
		return kinds
	}
	a, b := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 30)
	watch(f.clock("12:00"))
	f.plan("22:00", a, b)
	watch(f.clock("21:30"))
	began := f.clock("22:00").Add(2 * time.Second)
	f.with(func(m *Manager) {
		for _, j := range []*Job{a, b} {
			j.CutoverPlan, j.CutoverAsked, j.State = nil, &began, "done"
		}
		m.save()
	})
	if got := watch(began.Add(10 * time.Second)); fmt.Sprint(got) != "[cutover.starts cutover.done wave.done]" {
		t.Errorf("in this order: %v", got)
	}
}

// Those of a wave that had something in their way did not start with the others: that is said when
// they do. A wave that comes in one by one does not fill the chat.
func TestOneThatHadToWaitIsSaidWhenItStarts(t *testing.T) {
	f := newNearRig(t)
	a, b, c, d := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 30), f.machine("charlie", "esx-c", 30), f.machine("delta", "esx-d", 30)
	f.look("12:00")
	f.plan("22:00", a, b, c, d)
	f.look("21:30")
	f.with(func(m *Manager) {
		c.PlanWait, d.PairWait = "a copy is still running", &PairWait{why: "its turn is after alpha"}
		d.PlanWait = d.PairWait.why
	})
	f.begin("22:00", a)
	f.says("one begins, one follows in a moment", "22:00", "Wave night: the cutover of 2 of 4 machines has started. It is expected to be finished at about 22:35 (UTC). Machines: alpha, bravo")
	f.with(func(m *Manager) { b.PlanWait = "the source is not reporting in" })
	f.says("and did not", "22:02", "Wave night: the cutover of 2 of 4 machines, planned for 22:00 (UTC), waits: the source is not reporting in (bravo); a copy is still running (charlie). It starts by itself as soon as that is over, at the latest at 23:00. After that it does not")
	f.begin("22:03", c)
	f.says("the copy is over", "22:03", "Wave night: the cutover of 1 of 4 machines has started. It is expected to be finished at about 22:40 (UTC). Machine: charlie")
	f.with(func(m *Manager) { b.PlanWait = "" })
	f.begin("22:04", d)
	f.says("one more, and one in a moment", "22:04", "Wave night: the cutover of 2 of 4 machines has started. It is expected to be finished at about 22:40 (UTC). Machines: bravo, delta")
	f.says("once", "22:05")
	e, g := f.machine("echo", "esx-e", 30), f.machine("golf", "esx-g", 30)
	h := f.machine("hotel", "esx-h", 30)
	f.plan("22:20", e, g, h)
	f.look("22:06")
	f.with(func(m *Manager) { h.PlanWait = "a copy is still running" })
	f.begin("22:20", e)
	f.look("22:20")
	f.begin("22:21", h)
	f.says("golf is named already, and has not begun", "22:21", "Wave night: the cutover of 1 of 3 machines has started. It is expected to be finished at about 22:55 (UTC). Machine: hotel")
	f.begin("22:21", b, g)
	f.says("the others", "22:22")

	var js []*Job
	for i := 0; i < startMost+3; i++ {
		js = append(js, f.machine(fmt.Sprint("web-", i), fmt.Sprint("esx-w", i), 30))
	}
	f.plan("23:00", js...)
	f.look("22:30")
	f.with(func(m *Manager) {
		for _, j := range js {
			j.PlanWait = "a copy is still running"
		}
	})
	n := 0
	for i, j := range js {
		at := fmt.Sprintf("23:%02d", i)
		f.begin(at, j)
		for _, x := range f.look(at) {
			if x.Kind == "cutover.starts" {
				n++
			}
		}
	}
	if n != startMost {
		t.Errorf("%d messages that one more has started", n)
	}
}

// The scheduler itself: what it starts, and what it lets wait, is seen at the next look.
func TestWhatTheSchedulerStartsIsSaid(t *testing.T) {
	g := newGroupFix(t)
	alone, late := g.add("alone", "", 0, "keep", "linux", ""), g.add("late", "", 0, "keep", "linux", "")
	g.add("db", "shop", 1, "keep", "linux", "")
	g.add("app", "shop", 2, "keep", "linux", "")
	look := func() string {
		g.m.notifyStarts(time.Now())
		g.m.ntf.mu.Lock()
		defer g.m.ntf.mu.Unlock()
		evs := g.m.ntf.queue
		g.m.ntf.queue = nil
		return texts(notifyMessages(evs, "id", "", "", time.Now(), time.UTC))
	}
	g.with(func(m *Manager) {
		m.Notify = &NotifySettings{Destinations: []*NotifyDest{{ID: "d", Name: "d", Kind: "webhook", Events: notifyCategories}}}
		m.ntf.running = true
	})
	at := time.Now().Add(-2 * time.Minute)
	if s := look(); s != "" {
		t.Errorf("nothing is planned: %s", s)
	}
	g.with(func(m *Manager) {
		alone.CutoverPlan, late.CutoverPlan, late.State = &at, &at, "syncing"
		m.AppGroups["shop"].planFor(&at)
	})
	if s := look(); s != "" {
		t.Errorf("their time has come, and nothing is known to be in the way: %s", s)
	}
	g.with(func(m *Manager) { m.cutoverPlanTick(); m.appGroupTick() })
	want := "Application group shop: its cutover has started\n2 machines: the cutover of 1 of them has started. Machine: alone\n" +
		"2 machines: the cutover of 1 of them, planned for " + at.UTC().Format("15:04") + " (UTC), waits: a copy is still running. It starts by itself as soon as that is over, at the latest at " + at.UTC().Add(time.Hour).Format("15:04") + ". After that it does not. Machine: late"
	if s := look(); s != want {
		t.Errorf("the scheduler ran:\n got %s\nwant %s", s, want)
	}
	if s := look(); s != "" {
		t.Errorf("once: %s", s)
	}
	g.with(func(m *Manager) { late.State = "synced"; m.cutoverPlanTick() })
	if s := look(); s != "2 machines: the cutover of 1 of them has started. Machine: late" {
		t.Errorf("its copy is over: %s", s)
	}
}
