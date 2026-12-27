package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The recheck of 2026-12-22: ways a cutover could run on the wrong night, a
// new VM start beside its working source, a held wave go on, and a sign-in
// lockout be wiped. Each test fails on the code before its fix.

// A machine moved from one wave straight into another is not cut over at
// the time that was planned for the wave it left.
func TestWaveMoveCancelsTheOldNight(t *testing.T) {
	f := newGroupFix(t)
	web := f.add("web", "", 0, "keep", "linux", "")
	own := f.add("own", "", 0, "keep", "linux", "")
	for _, w := range []string{"night-a", "night-b"} {
		if code, out := f.post("/api/waves", `{"name":"`+w+`"}`); code != 200 {
			t.Fatalf("wave %s: %v", w, out["_raw"])
		}
	}
	if err := f.m.Action("web", "set-wave", "night-a"); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	if code, out := f.post("/api/waves/night-a/plan-cutover", `{"at":"`+at.Format(time.RFC3339)+`"}`); code != 200 {
		t.Fatalf("plan: %v", out["_raw"])
	}
	f.with(func(m *Manager) {
		if web.CutoverPlan == nil || !web.CutoverPlan.Equal(at) {
			t.Fatalf("not planned with its wave: %v", web.CutoverPlan)
		}
	})
	if err := f.m.Action("web", "set-wave", "night-b"); err != nil {
		t.Fatal(err)
	}
	// The same wave again changes nothing; a machine with a time of its own
	// that joins its first wave keeps it.
	f.with(func(m *Manager) { p := at; own.CutoverPlan = &p })
	if err := f.m.Action("own", "set-wave", "night-b"); err != nil {
		t.Fatal(err)
	}
	f.with(func(m *Manager) {
		if web.CutoverPlan != nil {
			t.Fatalf("web was moved to night-b and is still cut over at night-a's time, %s", web.CutoverPlan)
		}
		if web.Wave != "night-b" || !logHas(web, "was moved from wave night-a to wave night-b. Plan it again") {
			t.Fatalf("the record does not say why:\n%s", strings.Join(web.Log, "\n"))
		}
		if own.CutoverPlan == nil {
			t.Fatal("a machine that joined its first wave lost the time a person gave it")
		}
	})
}

// A person takes a started machine of a running group cutover back to its
// source: the group never starts that new VM again, whatever is pressed.
func TestGroupNeverStartsAMachineThatWentBack(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	f.drv.power["db"] = "off" // never counts as up, so tier 2 waits
	f.post("/api/app-groups/shop/cutover", "")
	f.finish("db", "")
	f.finish("app", "")
	f.until("db started", func(m *Manager) bool { return db.State == "done" })
	before := len(f.drv.did("start"))
	// What going back leaves (goback.go): off, failed at that step.
	f.with(func(m *Manager) {
		db.Passes[len(db.Passes)-1].GivenUp = true
		db.State, db.FailedStep, db.Detail = "failed", stepGoBack, "went back after the cutover"
		db.Back = &WentBack{At: time.Now().UTC()}
	})
	f.until("held", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil })
	f.with(func(m *Manager) {
		h := m.AppGroups["shop"].Cut.Hold
		if h.Why != "went-back" || strings.Join(h.Choices, ",") != "start-good,give-up" || !strings.Contains(h.Text, "its source works again") {
			t.Fatalf("the hold: %+v", h)
		}
	})
	code, out := f.post("/api/app-groups/shop/retry", "")
	if code == 200 || !strings.Contains(fmt.Sprint(out["_raw"]), "went back") {
		t.Fatalf("try again was taken: %d %v", code, out["_raw"])
	}
	if got := f.drv.did("start"); len(got) != before {
		t.Fatalf("the new VM was started again beside its source: %v", got)
	}
	f.with(func(m *Manager) {
		if db.Back == nil || db.State != "failed" {
			t.Fatalf("the record of going back is gone: %s %+v", db.State, db.Back)
		}
	})
	if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
		t.Fatalf("go on without it: %d %v", code, out["_raw"])
	}
	f.until("the rest", func(m *Manager) bool { return app.State == "done" })
}

// "Try again" in a group asks the customer's hook before the start again,
// as the machine's own Start does; a no keeps the new VM off.
func TestGroupRetryAsksTheHookBeforeTheStart(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	h := newHookSrv(t)
	trustSrv(t, h)
	h.set(503, "the DNS change failed", 0)
	setHook(t, f.m, f.srv, map[string]interface{}{"scope": "global", "point": hookStart, "url": h.URL + "/dns/switch", "timeout_seconds": 1})
	f.post("/api/app-groups/shop/cutover", "")
	f.finish("db", "")
	f.until("held", func(m *Manager) bool { h := m.AppGroups["shop"].Cut.Hold; return h != nil && h.Why == "start-failed" })
	n := len(h.calls())
	if c, out := f.post("/api/app-groups/shop/retry", ""); c == 200 {
		t.Fatalf("started although the hook still says no: %v", out["_raw"])
	}
	if got := len(h.calls()); got != n+1 {
		t.Fatalf("the hook was asked %d times by try again, not once", got-n)
	}
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("started: %v", got)
	}
	h.set(200, "", 0)
	if c, out := f.post("/api/app-groups/shop/retry", ""); c != 200 {
		t.Fatalf("the hook agrees now: %d %v", c, out["_raw"])
	}
	f.until("through", func(m *Manager) bool { return db.State == "done" })
}

// A wave held because one of its machines needs a look holds the planned
// cutover of a group in it too, and counts its machines as planned.
func TestHeldWaveHoldsItsGroups(t *testing.T) {
	f := newGroupFix(t)
	bad := f.add("bad", "", 0, "keep", "linux", "")
	x := f.add("x", "shop", 1, "keep", "linux", "")
	f.add("y", "shop", 2, "keep", "linux", "")
	f.post("/api/waves", `{"name":"night"}`)
	for _, id := range []string{"bad", "x", "y"} {
		if err := f.m.Action(id, "set-wave", "night"); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if code, out := f.post("/api/waves/night/plan-cutover", `{"at":"`+at.Format(time.RFC3339)+`"}`); code != 200 {
		t.Fatalf("plan: %v", out["_raw"])
	}
	f.with(func(m *Manager) {
		bad.State, bad.CutoverPlan = "done", nil
		bad.Check = &AfterCheck{State: checkPending, Since: time.Now(), At: time.Now()}
		m.checkRow(bad, rowDisks, rowLook, "a disk is offline")
		w := m.Waves["night"]
		if w.Hold == nil || !logHas(bad, "2 planned now") {
			t.Fatalf("held: %+v\n%s", w.Hold, strings.Join(bad.Log, "\n"))
		}
		g := m.AppGroups["shop"]
		past := time.Now().Add(-time.Minute)
		g.Plan = &past
		m.appGroupTick()
		if g.Cut != nil || !strings.Contains(g.PlanWait, "the planned cutovers of wave night wait") {
			t.Fatalf("the group cut over although its wave is held: cut=%+v wait=%q", g.Cut, g.PlanWait)
		}
		// Released: it goes on.
		w.Hold = nil
		m.appGroupTick()
		if !g.Cut.active() {
			t.Fatalf("did not start after the release: %q", g.PlanWait)
		}
	})
	if x.Name == "" || f.finals("y") == 0 {
		t.Fatal("no final copy after the release")
	}
}

// A time given to many machines from the list does not plan a machine of an
// application group alone; on the machine itself it still can be.
func TestBulkPlanLeavesGroupsWhole(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	lone := f.add("lone", "", 0, "keep", "linux", "")
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	code, out := f.post("/api/machines/act", `{"action":"plan-cutover","arg":"`+at+`","ids":["db","lone"]}`)
	if code != 200 || !strings.Contains(fmt.Sprint(out["_raw"]), "application group shop") {
		t.Fatalf("bulk plan: %d %v", code, out["_raw"])
	}
	f.with(func(m *Manager) {
		if db.CutoverPlan != nil || lone.CutoverPlan == nil {
			t.Fatalf("db %v, lone %v", db.CutoverPlan, lone.CutoverPlan)
		}
	})
	if err := f.m.Action("db", "cutover-at", at); err != nil || db.CutoverPlan == nil {
		t.Fatalf("one machine alone, on its own page: %v", err)
	}
	if code, _ := f.post("/api/machines/act", `{"action":"plan-cutover","arg":"off","ids":["db"]}`); code != 200 || db.CutoverPlan != nil {
		t.Fatal("a plan of a group's machine can be taken back in bulk")
	}
}

// Whoever holds any account cannot wipe the wrong console passwords tried
// from the same address by signing in to that account in between.
func TestAccountSignInKeepsTheConsoleLockout(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	g := newGuard(func() time.Time { return now })
	const ip = "192.0.2.7"
	for i := 0; i < g.pol.FreeFails; i++ {
		g.fail(failLogin, ip) // the console password, wrong
		g.failAs(failLogin, ip, "noi")
		g.okAs(failLogin, ip, "noi") // the account's own, right
	}
	if d := g.fail(failLogin, ip); d == 0 {
		t.Fatal("the lockout never comes: an account's good sign-in wiped the wrong console passwords")
	}
	// Another account's failures stay as well; its own are gone.
	g = newGuard(func() time.Time { return now })
	for i := 0; i < g.pol.FreeFails; i++ {
		g.failAs(failLogin, ip, "som")
	}
	g.okAs(failLogin, ip, "noi")
	if d := g.failAs(failLogin, ip, "som"); d == 0 {
		t.Fatal("wrong passwords for another account were wiped")
	}
	g = newGuard(func() time.Time { return now })
	for i := 0; i < g.pol.FreeFails; i++ {
		g.failAs(failLogin, ip, "noi")
	}
	g.okAs(failLogin, ip, "noi")
	if d := g.failAs(failLogin, ip, "noi"); d != 0 {
		t.Fatal("a person who mistyped and then signed in well is still slowed down")
	}
}

// A refused call cannot fill the audit record with what the caller wrote.
func TestAuditEntryIsBounded(t *testing.T) {
	long := strings.Repeat("a", 60<<10)
	if got := auditCut(long); len(got) > 700 || !strings.Contains(got, "characters more") {
		t.Fatalf("%d bytes kept of %d", len(got), len(long))
	}
	if auditCut("je1a952640") != "je1a952640" {
		t.Fatal("an ordinary target was changed")
	}
}
