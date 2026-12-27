package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// startedShop: a group whose first new VM was started and does not come up. db and app are
// read through their platform (shut down, taken off the network), the source of web is left
// as it is. The group is held.
func startedShop(t *testing.T) (f *groupFix, db, app, web *Job) {
	t.Helper()
	f = newGroupFix(t)
	a, b, c := groupOffAgain, groupOffHeld, giveUpAgain
	t.Cleanup(func() { groupOffAgain, groupOffHeld, giveUpAgain = a, b, c })
	groupOffAgain, groupOffHeld = time.Millisecond, 5*time.Millisecond
	groupBackWait, groupTierLimit = 10*time.Second, 20*time.Millisecond // the word of one tier lets the next one follow
	db = f.add("db", "shop", 1, "shutdown", "vmware", "esx-b")
	app = f.add("app", "shop", 2, "disconnect", "vmware", "esx-a")
	web = f.add("web", "shop", 3, "keep", "linux", "")
	f.with(func(m *Manager) { m.Nodes["s-db"].VMRef, m.Nodes["s-app"].VMRef = "vm-1", "vm-2" })
	f.staysOff("db", "app")
	f.drv.power["db"] = "stopped" // it never comes up
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	f.offSaid("app", NetCard{ID: "4000"})
	f.offSaid("db")
	for _, n := range []string{"db", "app", "web"} {
		f.finish(n, "")
	}
	f.until("tier 1 does not come up", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil })
	f.with(func(m *Manager) {
		if h := m.AppGroups["shop"].Cut.Hold; h.Why != "not-up" || !contains(h.Choices, "give-up") {
			t.Fatalf("held: %+v", h)
		}
	})
	return f, db, app, web
}

// answers: the reader of a source says that it runs again, or is connected again.
func (f *groupFix) answers(j *Job) {
	f.with(func(m *Manager) {
		e := &trace.Event{T: time.Now(), Step: "power.source-on", Role: "source", Ph: trace.PhOK, Pass: j.PassNo}
		m.groupSourceBack(j, e)
		m.backSourceEvent(j, e)
	})
}

// The first tier was started and does not come up, and every other machine waits, with its
// source off. The group is given up as one: that new VM goes off, the others go back to the
// boot image, and the sources come back in start order, without waiting for any round.
func TestAGroupIsGivenUpAfterItsFirstTierWasStarted(t *testing.T) {
	f, db, app, web := startedShop(t)
	code, out := f.post("/api/app-groups/shop/give-up", "")
	if code != 400 || !strings.Contains(out["_raw"].(string), "new VMs of this group were started: db. Giving up powers them off") || !strings.Contains(out["_raw"].(string), "To confirm, type: shop\"") {
		t.Fatalf("without a confirmation: %d %v", code, out["_raw"])
	}
	_, out = api(t, f.m, f.srv, "GET", "/api/app-groups/shop", nil)
	u, _ := out["cutover"].(map[string]interface{})["give_up"].(map[string]interface{})
	if b, _ := json.Marshal(u); string(b) != `{"by_hand":[],"confirm":"shop","domain_controllers":[],"started":["db"],"stays":[],"stop_first":[],"unlicensed":[]}` {
		t.Fatalf("what the page is told: %s", b)
	}
	if len(f.drv.did("stop"))+len(f.drv.did("reimage")) != 0 || f.phase("shop") != "starting held:not-up" {
		t.Fatalf("done without the confirmation: %v", f.drv.calls)
	}

	if code, out := f.post("/api/app-groups/shop/give-up", `{"confirm":"shop"}`); code != 200 {
		t.Fatalf("give up: %d %v", code, out["_raw"])
	}
	// No round of the scheduler from here on: each step leads to the next.
	wait := func(what string, cond func(m *Manager) bool) {
		t.Helper()
		for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
			ok := false
			if f.with(func(m *Manager) { ok = cond(m) }); ok {
				return
			}
		}
		t.Fatalf("never happened: %s; %v, %s, db %s %q, app %s %q", what, f.drv.calls, f.phase("shop"), db.State, db.Detail, app.State, app.Detail)
	}
	f.tick()
	wait("tier 1's source is started again", func(*Manager) bool { return len(f.cmds("db", "start-source")) == 1 })
	f.with(func(m *Manager) {
		if got := f.drv.did("stop"); !reflect.DeepEqual(got, []string{"db"}) {
			t.Fatalf("powered off: %v", got)
		}
		if len(f.cmds("app", "reconnect-source")) != 0 {
			t.Fatal("tier 2's source came back before tier 1's had answered")
		}
		if db.State != "failed" || db.FailedStep != stepGoBack || db.Back == nil || db.Back.By != "an admin" || !db.Passes[len(db.Passes)-1].GivenUp {
			t.Fatalf("db after giving up: %s %s %+v", db.State, db.FailedStep, db.Back)
		}
		for _, j := range []*Job{app, web} {
			if j.State != "failed" || j.GroupWait != nil || !strings.Contains(j.Detail, "was given up. This machine's new VM was not started") {
				t.Fatalf("%s after giving up: %s %q", j.ID, j.State, j.Detail)
			}
		}
	})
	f.answers(db)
	wait("tier 2's is connected again", func(*Manager) bool { return len(f.cmds("app", "reconnect-source")) == 1 })
	f.answers(app)
	wait("it is over", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
	f.with(func(m *Manager) {
		c := m.AppGroups["shop"].Cut
		if c.Phase != "given-up" || c.view(m).WentBack != 1 || !strings.Contains(db.Back.Source, "The source VM was started again at") || !strings.Contains(app.Detail, "network cards") {
			t.Fatalf("after it: %s, %+v, %q, %q", c.Phase, c.view(m), db.Back.Source, app.Detail)
		}
		if n := len(m.Nodes["s-web"].queue) - len(f.cmds("web", "sync")); n != 0 {
			t.Fatalf("web's source was left as it is, and got %d orders", n)
		}
	})
	wait("the two that waited are on the boot image", func(*Manager) bool { return len(f.drv.did("reimage")) == 2 && app.busy == "" && web.busy == "" })
	if got := f.drv.did("start"); !reflect.DeepEqual(got, []string{"db"}) {
		t.Fatalf("started: %v", got)
	}
}

// A new VM that cannot be powered off: no source comes back beside it. After some tries a
// person is asked; when it goes off after all, giving up goes on by itself, and a person can
// go on without that machine.
func TestAGroupIsGivenUpAndANewVMStaysOn(t *testing.T) {
	for _, left := range []bool{false, true} {
		t.Run(fmt.Sprint("left out ", left), func(t *testing.T) {
			f, db, _, _ := startedShop(t)
			refuse := func(err error) {
				f.drv.mu.Lock()
				defer f.drv.mu.Unlock()
				f.drv.stopErr = map[string]error{"db": err}
			}
			refuse(errors.New("the platform is busy"))
			if code, out := f.post("/api/app-groups/shop/give-up", `{"confirm":"shop"}`); code != 200 {
				t.Fatalf("give up: %d %v", code, out["_raw"])
			}
			f.until("a person is asked", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil })
			f.with(func(m *Manager) {
				h := m.AppGroups["shop"].Cut.Hold
				if h.Why != "not-off" || h.Name != "db" || !strings.Contains(h.Text, "its new VM could not be powered off: the platform is busy. No source is brought back before it is off. hcimig tries again every minute") {
					t.Fatalf("held: %+v", h)
				}
				if n := len(f.drv.did("stop-refused")); n < groupOffTries {
					t.Fatalf("tried %d times", n)
				}
				m.srcBackOnTick()
				if len(f.cmds("db", "start-source"))+len(f.cmds("app", "reconnect-source")) != 0 || db.State != "done" {
					t.Fatalf("a source came back beside a new VM that runs: db %s", db.State)
				}
			})
			if left {
				if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
					t.Fatalf("go on without it: %d %v", code, out["_raw"])
				}
				f.until("tier 2's source is connected again", func(*Manager) bool { return len(f.cmds("app", "reconnect-source")) == 1 })
				if db.State != "done" || len(f.cmds("db", "start-source")) != 0 {
					t.Fatalf("db was to be left as it is: %s %q", db.State, db.Detail)
				}
				return
			}
			refuse(nil)
			f.until("tier 1's source is started again", func(*Manager) bool { return len(f.cmds("db", "start-source")) == 1 })
		})
	}
}

// hcimig is not signed in to the new VM's platform any more: a person is asked at once, and
// when they choose Try again they have shut it down there.
func TestAGroupIsGivenUpWithoutThePlatform(t *testing.T) {
	f, db, _, _ := startedShop(t)
	f.with(func(m *Manager) {
		m.Dests["g"].Params = map[string]string{"connection": "hci1"}
		m.Conns["hci1"] = &Connection{Name: "hci1", Kind: "hci"}
	})
	if code, out := f.post("/api/app-groups/shop/give-up", `{"confirm":"shop"}`); code != 200 {
		t.Fatalf("give up: %d %v", code, out["_raw"])
	}
	f.until("a person is asked", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil })
	time.Sleep(20 * time.Millisecond)
	f.tick() // what it tries by itself is not their word
	f.with(func(m *Manager) {
		if h := m.AppGroups["shop"].Cut.Hold; h == nil || h.Why != "not-off" || !strings.Contains(h.Text, "sign in to hci1 again") || len(f.cmds("db", "start-source")) != 0 {
			t.Fatalf("held: %+v", h)
		}
	})
	if code, out := f.post("/api/app-groups/shop/retry", ""); code != 200 {
		t.Fatalf("try again: %d %v", code, out["_raw"])
	}
	f.until("the source of db is started again", func(*Manager) bool { return len(f.cmds("db", "start-source")) == 1 })
	if len(f.drv.did("stop")) != 0 || !strings.Contains(db.Back.VM, "could not reach the destination") {
		t.Fatalf("the record: %+v", db.Back)
	}
}

// A domain controller among those that were started: its old machine must not come back
// beside the others, so its own word is typed.
func TestAGroupWithADomainControllerIsGivenUp(t *testing.T) {
	f, db, _, _ := startedShop(t)
	f.with(func(m *Manager) {
		db.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC}}}
	})
	if code, out := f.post("/api/app-groups/shop/give-up", `{"confirm":"shop"}`); code != 400 || !strings.Contains(out["_raw"].(string), "Domain controllers among them: db. Once the new VM of one has replicated") {
		t.Fatalf("with the group's name alone: %d %v", code, out["_raw"])
	}
	if code, out := f.post("/api/app-groups/shop/give-up", `{"confirm":"shop domain-controller"}`); code != 200 {
		t.Fatalf("with its word: %d %v", code, out["_raw"])
	}
	f.until("its source is started again", func(*Manager) bool { return len(f.cmds("db", "start-source")) == 1 })
}

// The sources were told to go off, and no new VM is started yet: an agent took its machine
// off (a person starts it), another one says that it could not, a third never fetched the
// order. Nothing has to be typed.
func TestAGroupIsGivenUpWhileItsSourcesGoOff(t *testing.T) {
	f := newGroupFix(t)
	SourceOffWait, AgentWordWait = 10*time.Second, 10*time.Second
	db := f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "shutdown", "linux", "")
	web := f.add("web", "shop", 2, "shutdown", "linux", "")
	api1 := f.add("api", "shop", 2, "shutdown", "linux", "")
	f.post("/api/app-groups/shop/cutover", "")
	for _, n := range []string{"db", "app", "web", "api"} {
		f.finish(n, "")
	}
	if got := f.phase("shop"); got != "sources-off" {
		t.Fatalf("the group: %s", got)
	}
	took := func(m *Manager, j *Job) { // the agent has fetched its order
		n := m.Nodes[j.SourceNode]
		n.queue, n.tookAt = nil, time.Now().Add(time.Second)
	}
	f.with(func(m *Manager) {
		took(m, app)
		took(m, web)
		m.sourceSaid(app, true, 0)
		if u := m.groupUndoes(m.AppGroups["shop"]); u == nil || u.Confirm != "" || !reflect.DeepEqual(u.ByHand, []string{"api", "app", "web"}) {
			t.Fatalf("what giving up means: %+v", u)
		}
	})
	if code, out := f.post("/api/app-groups/shop/give-up", ""); code != 200 {
		t.Fatalf("give up: %d %v", code, out["_raw"])
	}
	f.tick()
	f.with(func(m *Manager) {
		if web.GroupWait == nil || !m.AppGroups["shop"].Cut.active() {
			t.Fatalf("web is at its shutdown, and nobody waits for its word: %s %q", web.State, web.Detail)
		}
		m.sourceSaid(web, false, 0)
	})
	f.until("it is over", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
	for j, says := range map[*Job]string{
		db:   "Nothing was done to its source",
		app:  "it was shut down from inside, and hcimig cannot start a machine that is off. Start it yourself",
		web:  "The source could not be shut down for this cutover: it works on",
		api1: "the order had not reached it and is taken back",
	} {
		if !strings.Contains(j.Detail, says) {
			t.Errorf("%s: %q does not say %q", j.ID, j.Detail, says)
		}
	}
	if len(f.drv.did("start"))+len(f.drv.did("stop")) != 0 {
		t.Fatalf("started or stopped: %v", f.drv.calls)
	}
}

// A person went back from one machine while the others wait: its source comes back at once,
// also when its reader has to report first.
func TestASourceGoneBackToDoesNotWaitForItsGroup(t *testing.T) {
	f, db, _, _ := startedShop(t)
	seen := func(at time.Time) {
		f.with(func(m *Manager) { m.Nodes["s-db"].LastSeen, m.upSince = at, time.Now().Add(-time.Hour) })
	}
	seen(time.Now().Add(-time.Hour))
	if err := f.m.Action("db", "go-back", "db"); err != nil {
		t.Fatal(err)
	}
	seen(time.Now())
	f.with(func(m *Manager) {
		m.srcBackOnTick()
		if len(f.cmds("db", "start-source")) != 1 {
			t.Fatalf("the source of db stays off: %q, orders %+v", db.Detail, m.Nodes["s-db"].queue)
		}
	})
}

// movedShop: a group whose cutover is over, every new VM up. The sources of db and app are read
// through their platform (shut down, taken off the network), web's agent shut its machine down.
func movedShop(t *testing.T) (f *groupFix, db, app, web *Job) {
	t.Helper()
	f = newGroupFix(t)
	a, b := groupOffAgain, groupOffHeld
	t.Cleanup(func() { groupOffAgain, groupOffHeld = a, b })
	groupOffAgain, groupOffHeld = time.Millisecond, 5*time.Millisecond
	groupBackWait = 10 * time.Second // the word of one tier lets the next one follow
	db = f.add("db", "shop", 1, "shutdown", "vmware", "esx-b")
	app = f.add("app", "shop", 2, "disconnect", "vmware", "esx-a")
	web = f.add("web", "shop", 3, "shutdown", "linux", "")
	f.with(func(m *Manager) { m.Nodes["s-db"].VMRef, m.Nodes["s-app"].VMRef = "vm-1", "vm-2" })
	f.staysOff("db", "app", "web")
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	f.offSaid("app", NetCard{ID: "4000"})
	f.offSaid("db")
	f.offSaid("web")
	for _, n := range []string{"db", "app", "web"} {
		f.finish(n, "")
	}
	f.until("the group is cut over", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
	if got := f.phase("shop"); got != "done" {
		t.Fatalf("the group: %s, %s %q, %s %q, %s %q", got, db.State, db.Detail, app.State, app.Detail, web.State, web.Detail)
	}
	return f, db, app, web
}

// goBack is what the page is told about going back with the group, as JSON.
func (f *groupFix) goBack(group string) string {
	_, out := api(f.t, f.m, f.srv, "GET", "/api/app-groups/"+group, nil)
	b, _ := json.Marshal(out["go_back"])
	return string(b)
}

// Hours after the cutover of a group its application turns out to be broken. One order takes
// all of it back: every new VM off, then the sources in start order.
func TestAWholeGroupGoesBack(t *testing.T) {
	f, db, app, web := movedShop(t)
	if got := f.goBack("shop"); got != `{"by_hand":["web"],"confirm":"shop","domain_controllers":[],"started":["db","app","web"],"stays":[],"stop_first":[],"unlicensed":[]}` {
		t.Fatalf("what the page is told: %s", got)
	}
	if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"db"}`); code != 400 || !strings.Contains(out["_raw"].(string), "new VMs of this group were started: db, app, web. Going back powers them off") {
		t.Fatalf("with another word: %d %v", code, out["_raw"])
	}
	if n := len(f.drv.did("stop")); n != 0 {
		t.Fatalf("%d powered off without the confirmation", n)
	}
	code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`)
	cut, _ := out["cutover"].(map[string]interface{})
	if code != 200 || cut["phase"] != "going-back" || cut["active"] != true || cut["back_by"] != "an admin" || cut["back_asked"] == nil {
		t.Fatalf("go back: %d %v", code, out["_raw"])
	}
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		if st := groupStateOf(g, groupCountsOf(m.groupJobs("shop"))); st != "going-back" {
			t.Fatalf("its state: %s", st)
		}
		if m.groupWayBack(g, m.groupJobs("shop")) != nil {
			t.Fatal("it is offered again while it goes on")
		}
	})
	if code, out := f.post("/api/app-groups/shop/go-back", ""); code != 200 {
		t.Fatalf("ordered twice: %d %v", code, out["_raw"])
	}
	if code, out := f.post("/api/app-groups/shop/give-up", ""); code != 400 || !strings.Contains(out["_raw"].(string), "goes back to its sources already") {
		t.Fatalf("given up meanwhile: %d %v", code, out["_raw"])
	}
	for _, o := range [][3]string{
		{"/api/app-groups/shop/cutover", "", "this group goes back to its sources now: order its next cutover when that is over"},
		{"/api/app-groups/shop/plan", `{"at":"2099-01-01T00:00:00Z"}`, "this group goes back to its sources now"},
		{"/api/app-groups/shop/rename", `{"to":"shop2"}`, "application group shop goes back to its sources: rename it when that is over"},
		{"/api/app-groups/shop/set-tier", `{"ids":["db"],"tier":2}`, "application group shop goes back to its sources: its machines stay as they are"},
		{"/api/jobs/web/sync", "", "application group shop goes back to its sources, and this machine with it: wait until that is over"},
	} {
		if _, out := f.post(o[0], o[1]); !strings.Contains(out["_raw"].(string), o[2]) {
			t.Fatalf("%s meanwhile: %v", o[0], out["_raw"])
		}
	}

	f.until("tier 1's source is started again", func(*Manager) bool { return len(f.cmds("db", "start-source")) == 1 })
	got := f.drv.did("stop")
	if sort.Strings(got); !reflect.DeepEqual(got, []string{"app", "db", "web"}) {
		t.Fatalf("powered off before the first source came back: %v", got)
	}
	f.with(func(m *Manager) {
		m.srcBackDue(app) // what puts sources back in every round knows of the group's order
		if len(f.cmds("app", "reconnect-source")) != 0 {
			t.Fatal("tier 2's source came back before tier 1's had answered")
		}
	})
	f.answers(db)
	f.until("tier 2's is connected again", func(*Manager) bool { return len(f.cmds("app", "reconnect-source")) == 1 })
	f.answers(app)
	f.until("it is over", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		for _, j := range []*Job{db, app, web} {
			if !wentBackNow(j) || j.Back.By != "an admin" || !j.Passes[len(j.Passes)-1].GivenUp {
				t.Fatalf("%s: %s %s %+v", j.ID, j.State, j.FailedStep, j.Back)
			}
			if logHas(j, "gave up the cutover") || !logHas(j, "an admin chose to go back with the whole application group shop") {
				t.Fatalf("the record of %s:\n%s", j.ID, strings.Join(j.Log, "\n"))
			}
		}
		c, v := g.Cut, g.Cut.view(m)
		if c.Phase != "went-back" || v.Machines != 3 || v.WentBack != 3 || v.Up != 0 || !strings.HasSuffix(strings.Join(c.Decisions, "|"), "an admin: go back with the whole group") {
			t.Fatalf("after it: %s, %+v, %v", c.Phase, v, c.Decisions)
		}
		if st := groupStateOf(g, groupCountsOf(m.groupJobs("shop"))); st != "went-back" {
			t.Fatalf("its state: %s", st)
		}
		for _, v := range m.groupDetail(g, m.groupJobs("shop"))["members"].([]groupMemberView) {
			if v.State != "failed" || !v.WentBack {
				t.Fatalf("the page would say that it failed: %+v", v)
			}
		}
		if l := m.groupBringBack(m.groupJobs("shop")); l == nil || !reflect.DeepEqual(l.Names, []string{"web"}) {
			t.Fatalf("what is left to a person: %+v", l)
		}
		if r := m.reportGroups([]*reportMachine{{ID: "db", Name: "db", AppGroup: "shop", AppTier: 1}}); r[0].Result != "went-back" || r[0].Machines[0].Status != "went-back" || r[0].Machines[0].Up.IsZero() {
			t.Fatalf("the report: %+v", r[0])
		}
		for _, r := range m.groupNotReady(g, m.groupJobs("shop")) {
			if want := "a person went back from its cutover: start its new VM from the boot image again on its page, then copy"; r.Reason != want {
				t.Fatalf("why it cannot be cut over again yet: %q", r.Reason)
			}
		}
		at := time.Now()
		web.Back.Reimaged = &at
		if r := m.groupNotReady(g, []*Job{web}); r[0].Reason != "a person went back from its cutover: run a copy first" {
			t.Fatalf("its new VM runs the boot image again: %q", r[0].Reason)
		}
		web.Back.At = web.Back.At.Add(-25 * time.Hour) // they have started it since, and nobody tells hcimig
		if l := m.groupBringBack(m.groupJobs("shop")); l != nil {
			t.Fatalf("told for ever: %+v", l)
		}
		db.SrcDown = &SrcDown{At: time.Now()} // its platform could not start it
		if l := m.groupBringBack(m.groupJobs("shop")); l == nil || !reflect.DeepEqual(l.Names, []string{"db"}) {
			t.Fatalf("a source that did not start: %+v", l)
		}
	})
	if got := f.goBack("shop"); got != "null" {
		t.Fatalf("still offered: %s", got)
	}
	if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 400 || !strings.Contains(out["_raw"].(string), "no machine of this group runs on its new VM") {
		t.Fatalf("a third time: %d %v", code, out["_raw"])
	}
}

// Who takes part in going back: the machines that run on their new VM, whoever cut them over,
// and nobody else.
func TestWhoGoesBackWithItsGroup(t *testing.T) {
	over := func(t *testing.T) (f *groupFix, a, b, c *Job) {
		f = newGroupFix(t)
		a = f.add("a", "shop", 1, "keep", "linux", "")
		b = f.add("b", "shop", 2, "keep", "linux", "")
		c = f.add("c", "shop", 2, "keep", "linux", "")
		f.with(func(m *Manager) {
			for _, j := range []*Job{a, b, c} { // each on its own: the group itself was never cut over
				j.State, j.CutSrc, j.VM = "done", "kept", &dest.VM{ID: j.ID, Name: j.ID}
				j.Passes = append(j.Passes, Pass{OK: true, Final: true, Start: time.Now(), Seconds: 1})
			}
		})
		return f, a, b, c
	}
	t.Run("cut over one by one", func(t *testing.T) {
		f, a, b, c := over(t)
		if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 200 {
			t.Fatalf("go back: %d %v", code, out["_raw"])
		}
		f.until("it is over", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
		f.with(func(m *Manager) {
			if v := m.AppGroups["shop"].Cut.view(m); !wentBackNow(a) || !wentBackNow(b) || !wentBackNow(c) || v.WentBack != 3 || !v.Asked.IsZero() {
				t.Fatalf("a %s, b %s, c %s, %+v", a.State, b.State, c.State, v)
			}
		})
	})
	t.Run("one copies again, one has lost its source, one is planned", func(t *testing.T) {
		f, a, b, c := over(t)
		at := time.Now().Add(time.Hour)
		f.with(func(m *Manager) {
			b.State = "syncing" // a person had gone back from it, and it is copied again
			c.Origin = &Origin{Gone: true}
			m.AppGroups["shop"].Plan = &at
			m.AppGroups["shop"].Cut = &GroupCut{ID: "shop-1", Phase: "done", Ended: &at, Tiers: 2, Later: []string{"b"}, Members: map[string]*GroupMember{
				"a": {Name: "a", Tier: 1, Up: &at, Out: "left out by an admin"}, "b": {Name: "b", Tier: 2}, "c": {Name: "c", Tier: 2, Up: &at}}}
		})
		if got := f.goBack("shop"); !strings.Contains(got, `"started":["a"]`) || !strings.Contains(got, `"stays":["c"]`) {
			t.Fatalf("what the page is told: %s", got)
		}
		if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 200 {
			t.Fatalf("go back: %d %v", code, out["_raw"])
		}
		f.until("it is over", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
		f.with(func(m *Manager) {
			g := m.AppGroups["shop"]
			if !wentBackNow(a) || b.State != "syncing" || b.Stopping != nil || c.State != "done" || !reflect.DeepEqual(f.drv.did("stop"), []string{"a"}) {
				t.Fatalf("a %s, b %s, c %s, %v", a.State, b.State, c.State, f.drv.calls)
			}
			if g.Plan != nil || len(g.Cut.Later) != 0 {
				t.Fatalf("the rest of it is still to be cut over: %v %v", g.Plan, g.Cut.Later)
			}
			if mem := g.Cut.member("c"); mem == nil || memberStatus(g.Cut, mem, c) != "up" {
				t.Fatalf("c after it: %+v", mem)
			}
			c.State, a.State = "done", "synced"
			if a.FailedStep, b.State = "", "synced"; m.groupWayBack(g, m.groupJobs("shop")) == nil {
				t.Fatal("c is on its new VM")
			}
		})
		if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 400 || !strings.Contains(out["_raw"].(string), "there is nothing to go back to: the sources of c are gone") {
			t.Fatalf("only c is left: %d %v", code, out["_raw"])
		}
	})
	t.Run("one is at its cutover", func(t *testing.T) {
		f, _, b, _ := over(t)
		f.with(func(*Manager) { b.State = "cutover" })
		if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 400 || !strings.Contains(out["_raw"].(string), "b is being cut over on its own now") || len(f.drv.did("stop")) != 0 {
			t.Fatalf("go back: %d %v", code, out["_raw"])
		}
	})
	t.Run("one is cut over when its copy ends", func(t *testing.T) {
		f, _, b, _ := over(t)
		f.with(func(*Manager) { b.State, b.ThenCutover = "syncing", true })
		if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 400 || !strings.Contains(out["_raw"].(string), "b is being cut over on its own now") {
			t.Fatalf("go back: %d %v", code, out["_raw"])
		}
	})
	t.Run("cut over in parts", func(t *testing.T) {
		f, _, _, _ := over(t)
		first, then := time.Now().Add(-time.Hour), time.Now()
		f.with(func(m *Manager) {
			m.AppGroups["shop"].Cut = &GroupCut{ID: "shop-2", Phase: "done", Ended: &then, Tiers: 2, Members: map[string]*GroupMember{"b": {Name: "b", Tier: 2, Up: &then}, "c": {Name: "c", Tier: 2, Up: &then}},
				Before: map[string]*GroupMember{"a": {Name: "a", Tier: 1, Up: &first}}}
		})
		if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 200 {
			t.Fatalf("go back: %d %v", code, out["_raw"])
		}
		f.with(func(m *Manager) {
			c := m.AppGroups["shop"].Cut
			if len(c.Members) != 3 || len(c.Before) != 0 || c.Members["a"].Up == nil || !c.Members["a"].Up.Equal(first) || !c.Members["b"].Up.Equal(then) {
				t.Fatalf("what was known of the cutover: %+v, before %+v", c.Members, c.Before)
			}
		})
	})
	t.Run("the group is cutting over", func(t *testing.T) {
		f, _, _, _ := startedShop(t)
		if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 400 || !strings.Contains(out["_raw"].(string), "still running: to return to the sources, give it up") || f.goBack("shop") != "null" {
			t.Fatalf("go back: %d %v", code, out["_raw"])
		}
	})
	t.Run("twice", func(t *testing.T) {
		f, a, _, _ := over(t)
		back := func() {
			t.Helper()
			n := len(f.drv.did("stop"))
			if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 200 {
				t.Fatalf("go back: %d %v", code, out["_raw"])
			}
			f.until("it is over", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
			if !wentBackNow(a) || len(f.drv.did("stop")) == n {
				t.Fatalf("a: %s, %v", a.State, f.drv.calls)
			}
		}
		back()
		f.with(func(*Manager) { a.State, a.FailedStep = "done", "" }) // cut over again on its own
		back()
	})
}

// A new VM of the group that cannot be powered off: no source comes back beside it. They can
// go on without that machine, which then stays on its new VM.
func TestAGroupGoesBackWithoutAMachineThatStaysOn(t *testing.T) {
	f, db, _, _ := movedShop(t)
	f.drv.mu.Lock()
	f.drv.stopErr = map[string]error{"db": errors.New("the platform is busy")}
	f.drv.mu.Unlock()
	if code, out := f.post("/api/app-groups/shop/go-back", `{"confirm":"shop"}`); code != 200 {
		t.Fatalf("go back: %d %v", code, out["_raw"])
	}
	f.until("a person is asked", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil })
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		if h := g.Cut.Hold; h.Why != "not-off" || h.Name != "db" || groupStateOf(g, groupCountsOf(m.groupJobs("shop"))) != "held" {
			t.Fatalf("held: %+v", h)
		}
		if len(f.cmds("app", "reconnect-source")) != 0 {
			t.Fatal("a source came back beside a new VM that runs")
		}
	})
	n := len(f.drv.did("stop-refused"))
	if code, out := f.post("/api/app-groups/shop/retry", ""); code != 200 {
		t.Fatalf("try again: %d %v", code, out["_raw"])
	}
	f.until("it is tried again, and they are asked again", func(m *Manager) bool {
		return len(f.drv.did("stop-refused")) > n && m.AppGroups["shop"].Cut.Hold != nil
	})
	if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
		t.Fatalf("go on without it: %d %v", code, out["_raw"])
	}
	f.until("the source of app is connected again", func(*Manager) bool { return len(f.cmds("app", "reconnect-source")) == 1 })
	f.answers(f.m.Jobs["app"])
	f.until("it is over", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
	f.with(func(m *Manager) {
		if db.State != "done" || len(f.cmds("db", "start-source")) != 0 || m.AppGroups["shop"].Cut.Phase != "went-back" {
			t.Fatalf("db was to be left as it is: %s %q", db.State, db.Detail)
		}
	})
}

// What the question says of each source: who brings it back, and one whose host has no licence.
func TestWhatGoingBackLeavesToAPerson(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Hour)
	for name, c := range map[string]struct {
		change           func(m *Manager, j *Job, src *Node)
		hand, unlicensed bool
	}{
		"shut down by its agent":        {func(_ *Manager, j *Job, _ *Node) { j.CutSrc = "off" }, true, false},
		"off the network by its agent":  {func(_ *Manager, j *Job, _ *Node) { j.CutSrc = "net-off" }, true, false},
		"left running":                  {func(_ *Manager, j *Job, _ *Node) { j.CutSrc = "kept" }, false, false},
		"left running, shut down later": {func(_ *Manager, j *Job, _ *Node) { j.CutSrc, j.Old = "kept", &OldMachine{ShutAt: &past} }, true, false},
		"off before the cutover":        {func(_ *Manager, j *Job, _ *Node) { j.CutSrc = "was-off" }, false, false},
		"shut down, and found on again": {func(_ *Manager, j *Job, _ *Node) {
			j.CutSrc, j.SrcUnsure = "off", &SrcUnsure{On: true, At: past, Found: foundOnAgain}
		}, false, false},
		"off the network, and found on": {func(_ *Manager, j *Job, _ *Node) {
			j.CutSrc, j.SrcUnsure = "net-off", &SrcUnsure{On: true, At: past, Found: foundOnAgain}
		}, false, false},
		"found on, and off again": {func(_ *Manager, j *Job, _ *Node) {
			j.CutSrc, j.SrcUnsure = "kept", &SrcUnsure{On: true, At: past, Off: &past}
		}, true, false},
		"shut down through its platform": {func(_ *Manager, j *Job, src *Node) {
			j.CutSrc, src.Machine.Platform, src.VMRef = "off", "vmware", "vm-1"
		}, false, false},
		"from the boot image": {func(_ *Manager, j *Job, src *Node) { j.CutSrc, src.Machine.BootImage = "off", true }, true, false},
		"it was silent at the cutover": {func(_ *Manager, j *Job, src *Node) {
			j.CutSrc, j.FromCopy, src.LastSeen = "", &FromCopy{Gone: true}, past
		}, true, false},
		"silent then, and back": {func(_ *Manager, j *Job, _ *Node) { j.CutSrc, j.FromCopy = "", &FromCopy{Gone: true} }, false, false},
		"on a host without a licence": {func(m *Manager, j *Job, src *Node) {
			j.CutSrc, src.Machine.Platform, src.VMRef, src.Conn, j.Origin = "off", "vmware", "vm-1", "vc1", &Origin{Host: "esx-1"}
			m.Conns["vc1"] = &Connection{Name: "vc1", Kind: "vmware", Licences: &Licences{Ends: []vmware.LicenceEnd{{Name: "vSphere 6", At: past, Hosts: []string{"esx-1"}}}}}
		}, false, true},
		"left running on such a host": {func(m *Manager, j *Job, src *Node) {
			j.CutSrc, src.Machine.Platform, src.VMRef, src.Conn, j.Origin = "kept", "vmware", "vm-1", "vc1", &Origin{Host: "esx-1"}
			m.Conns["vc1"] = &Connection{Name: "vc1", Kind: "vmware", Licences: &Licences{Ends: []vmware.LicenceEnd{{Name: "vSphere 6", At: past, Hosts: []string{"esx-1"}}}}}
		}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGroupFix(t)
			j := f.add("a", "shop", 1, "keep", "linux", "")
			f.with(func(m *Manager) {
				j.State, j.VM = "done", &dest.VM{ID: "a", Name: "a"}
				c.change(m, j, m.Nodes["s-a"])
				u := m.groupWayBack(m.AppGroups["shop"], []*Job{j})
				if u == nil || (len(u.ByHand) == 1) != c.hand || (len(u.Unlicensed) == 1) != c.unlicensed || len(u.Started) != 1 {
					t.Fatalf("%+v", u)
				}
			})
		})
	}
}
