package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// groupTold gives the manager of a group's test a place to send its messages to; what it
// returns makes one round and gives the messages of that round.
func groupTold(t *testing.T, f *groupFix) func() []NotifyMessage {
	t.Helper()
	retry, manual := notifyRetry, notifyManual
	notifyRetry, notifyManual = []time.Duration{0}, true
	t.Cleanup(func() { notifyRetry, notifyManual = retry, manual })
	h := newHookSrv(t)
	trustSrv(t, h)
	dest := map[string]interface{}{"name": "ops", "kind": "webhook", "url": h.URL + "/hook/T", "secret": "s"}
	if code, out := api(t, f.m, f.srv, "POST", "/api/notifications", map[string]interface{}{"destination": dest}); code != 200 {
		t.Fatalf("a destination for messages: %d %v", code, out)
	}
	round := func() []NotifyMessage {
		h.reset()
		f.m.testRound()
		return h.msgs(t)
	}
	round() // what is so already is no news
	return round
}

// A time for the cutover of an application group is one for each of its machines, and one at
// which it did not start did not come for them: the lists, what Today and a wave count and
// what waits for a cutover that is near say the same as for a machine with a time of its own.
func TestTheTimeOfAGroupIsThatOfItsMachines(t *testing.T) {
	f := newGroupFix(t)
	db, app := f.add("db", "shop", 1, "keep", "linux", ""), f.add("app", "shop", 2, "keep", "linux", "")
	f.add("mail", "", 0, "keep", "linux", "")
	m := f.m
	if code, out := f.post("/api/waves", `{"name":"night"}`); code != 200 {
		t.Fatal(out["_raw"])
	}
	for _, id := range []string{"db", "app", "mail"} {
		if err := m.Action(id, "set-wave", "night"); err != nil {
			t.Fatal(err)
		}
	}
	// says: the plans of the two rows, what Today counts, what the wave counts.
	says := func() string {
		atomic.StoreInt32(&m.mc.stale, 1)
		_, b := apiGet(t, m, f.srv.URL+"/api/summary")
		var s struct {
			Plans, Groups map[string]int
		}
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		_, wc := m.waveState("night")
		m.mu.Unlock()
		return fmt.Sprintf("db %s, app %s; today %d planned %d waiting %d missed, %d ready; wave %d planned %d waiting %d missed", rowOf(t, m, db).Plan, rowOf(t, m, app).Plan,
			s.Plans["planned"], s.Plans["waiting"], s.Plans["missed"], s.Groups["ready"], wc.Planned, wc.PlanWaiting, wc.PlanMissed)
	}
	want := func(when, words string) {
		t.Helper()
		if got := says(); got != words {
			t.Fatalf("%s:\n got %s\nwant %s", when, got, words)
		}
	}
	plan := func(at string) {
		t.Helper()
		if code, out := f.post("/api/app-groups/shop/plan", at); code != 200 {
			t.Fatal(out["_raw"])
		}
	}
	soon := `{"at":"` + time.Now().Add(20*time.Minute).UTC().Format(time.RFC3339) + `"}`
	by := ""         // who ordered it for now; "": it was planned
	late := func() { // its time is long over, and app is not ready
		t.Helper()
		f.with(func(m *Manager) {
			at := time.Now().Add(-cutoverPlanGrace - time.Minute)
			m.AppGroups["shop"].Plan, m.AppGroups["shop"].PlanBy, app.State = &at, by, "syncing"
			m.appGroupTick()
			what := "the cutover planned for "
			if by != "" {
				what = "the cutover ordered at "
			}
			l := m.tr.Recent(1)
			if len(l) != 1 || !strings.HasPrefix(l[0].Msg, "application group shop: "+what) {
				t.Errorf("the manager's record, by %q: %+v", by, l)
			}
		})
	}

	want("nothing planned", "db , app ; today 0 planned 0 waiting 0 missed, 3 ready; wave 0 planned 0 waiting 0 missed")
	plan(soon)
	want("planned", "db planned, app planned; today 2 planned 0 waiting 0 missed, 1 ready; wave 2 planned 0 waiting 0 missed")
	if r := rowOf(t, m, db); r.Turn != "auto" {
		t.Fatalf("its cutover starts by itself, and the list asks for a person: %+v", r)
	}
	// An update waits until the cutover is over, that of the agent and that of the reader.
	f.with(func(m *Manager) {
		if !m.agentPassBusy(m.Nodes["s-db"]) || m.agentPassBusy(m.Nodes["s-mail"]) {
			t.Fatal("an agent may update itself right before the cutover of its group")
		}
		m.Nodes["s-app"].Via = "reader"
		if why := m.collectorKeep(&Collector{Name: "reader"}, true); !strings.HasPrefix(why, "the cutover of app is planned for ") {
			t.Fatalf("a collector may be replaced right before the cutover of a group: %q", why)
		}
		if why := m.hostKeep(&Node{Name: "reader"}); !strings.HasPrefix(why, "the cutover of app is planned for ") {
			t.Fatalf("a host service may be replaced right before the cutover of a group: %q", why)
		}
		m.Nodes["s-app"].Via = ""
		at := time.Now().Add(-10 * time.Minute)
		m.AppGroups["shop"].Plan, app.State = &at, "syncing"
		m.appGroupTick()
	})
	want("its time has come", "db waiting, app waiting; today 0 planned 2 waiting 0 missed, 1 ready; wave 2 planned 2 waiting 0 missed")

	late()
	want("it did not start", "db missed, app missed; today 0 planned 0 waiting 2 missed, 2 ready; wave 0 planned 0 waiting 2 missed")
	f.with(func(m *Manager) {
		// Each says what it knows of itself; who else is in the group is on the group's page.
		if a, d := app.PlanMissed, db.PlanMissed; a.Group != "shop" || d.Group != "shop" || !strings.Contains(a.Why, "a copy is running") || strings.Contains(d.Why, "app") || !strings.Contains(d.Why, "1 of its machines is not ready") {
			t.Fatalf("why: %+v, %+v", app.PlanMissed, db.PlanMissed)
		}
		if !logHas(db, "with its application group shop was not started") {
			t.Fatalf("nothing in the record: %q", db.Log)
		}
	})
	// A person has seen it, for one machine or for the group.
	if err := m.Action("db", "cutover-at", "off"); err != nil {
		t.Fatal(err)
	}
	want("seen for one", "db , app missed; today 0 planned 0 waiting 1 missed, 2 ready; wave 0 planned 0 waiting 1 missed")
	plan(`{}`)
	want("seen for the group", "db , app ; today 0 planned 0 waiting 0 missed, 2 ready; wave 0 planned 0 waiting 0 missed")
	// Ordered for now, planned again.
	by = "ann"
	late()
	by = ""
	plan(soon)
	want("another time", "db planned, app planned; today 2 planned 0 waiting 0 missed, 1 ready; wave 2 planned 0 waiting 0 missed")
	// A machine that left the group keeps what is so for itself, and no more than that.
	late()
	f.with(func(m *Manager) {
		if err := m.assignAppGroup(db, "", 0, true); err != nil {
			t.Fatal(err)
		}
	})
	plan(soon)
	want("one left the group", "db missed, app planned; today 1 planned 0 waiting 1 missed, 2 ready; wave 1 planned 0 waiting 1 missed")
}

// A group whose cutover did not start in the night, or waits for a person in the middle of
// it, is told like a machine: one message, with the group and the reason in it.
func TestAGroupThatNeedsAPersonIsTold(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	told := groupTold(t, f)
	f.with(func(m *Manager) {
		at := time.Now().Add(-cutoverPlanGrace - time.Minute)
		m.AppGroups["shop"].Plan, app.State = &at, "syncing"
		m.appGroupTick()
	})
	msgs := told()
	if len(msgs) != 1 || msgs[0].Kind != "cutover.missed" || msgs[0].Count != 2 || msgs[0].AppGroup != "shop" ||
		!strings.HasPrefix(msgs[0].Text, "Application group shop: the cutover of 2 machines did not start: 1 of its machines is not ready (app: a copy is running") ||
		!strings.HasSuffix(msgs[0].Text, "Plan it again, or cut the group over now. Machines: app, db") {
		t.Fatalf("the planned cutover did not start: %+v", msgs)
	}
	if msgs = told(); len(msgs) != 0 {
		t.Fatalf("told twice: %+v", msgs)
	}
	// In its cutover: a machine that keeps the others waiting. What its own row says is told there.
	app.State = "synced"
	if code, out := f.post("/api/app-groups/shop/cutover", `{}`); code != 200 {
		t.Fatal(out["_raw"])
	}
	told()
	f.with(func(m *Manager) {
		m.groupHold(m.AppGroups["shop"], "too-long", nil, "after 30 min only 1 of 2 machines are ready", []string{"retry", "give-up"})
	})
	if msgs = told(); len(msgs) != 1 || msgs[0].Kind != "group.held" || msgs[0].Category != "problem" || msgs[0].AppGroup != "shop" ||
		msgs[0].Text != "Application group shop: its cutover waits for you: after 30 min only 1 of 2 machines are ready. No new VM of the group was started. Choose on the group's page: Wait longer, Give up this cutover" {
		t.Fatalf("held: %+v", msgs)
	}
	f.with(func(m *Manager) {
		m.AppGroups["shop"].Cut.unhold()
		m.groupHold(m.AppGroups["shop"], "member-failed", app, "its final copy failed", []string{"retry"})
	})
	if msgs = told(); len(msgs) != 0 {
		t.Fatalf("said by the machine and by its group: %+v", msgs)
	}
}
