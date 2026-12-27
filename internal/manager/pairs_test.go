package manager

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// pairRig: srv1 and srv2, copied and ready, with an address to share that srv1 has now.
func pairRig(t *testing.T, group string) (f *groupFix, one, two *Job) {
	t.Helper()
	f = newGroupFix(t)
	one, two = f.add("srv1", group, 1, "shutdown", "linux", ""), f.add("srv2", group, 1, "shutdown", "linux", "")
	f.with(func(m *Manager) {
		pairSays(m, one, inventory.Machine{StandIns: []inventory.StandIn{vrrpAddress}}, "192.0.2.11", sharedIP)
		pairSays(m, two, inventory.Machine{StandIns: []inventory.StandIn{vrrpAddress}}, "192.0.2.12")
	})
	return f, one, two
}

// pairSays: the source of j reports this of itself, and these addresses.
func pairSays(m *Manager, j *Job, of inventory.Machine, addrs ...string) {
	src := m.Nodes[j.SourceNode]
	src.JobID = j.ID
	mc := src.Machine
	mc.Hostname, mc.StandIns, mc.Roles, mc.NICs = j.Name, of.StandIns, of.Roles, []inventory.NIC{{}}
	for _, a := range addrs {
		mc.NICs[0].Addrs = append(mc.NICs[0].Addrs, a+"/24")
	}
	m.takeStandIns(j, src)
}

// planned gives machines a time for their cutover that has come.
func planned(ago time.Duration, js ...*Job) {
	for _, j := range js {
		at := time.Now().Add(-ago)
		j.CutoverPlan = &at
	}
}

// over ends the cutover of j with this word of the check.
func over(j *Job, check string) {
	j.State, j.Check = "done", &AfterCheck{State: check, Since: time.Now(), At: time.Now()}
}

// A wave gives all its machines the same moment, and two servers of which one goes on
// while the other is away were off together. One goes first, the one that is not in
// charge; the other follows by itself when that one was checked.
func TestOneOfAPairStaysInService(t *testing.T) {
	f, one, two := pairRig(t, "")
	f.with(func(m *Manager) {
		planned(time.Minute, one, two)
		m.cutoverPlanTick()
		if two.State != "cutover" || one.State != "synced" || one.CutoverPlan == nil || one.PlanWait != "srv2, which stands in for srv1, is being cut over" {
			t.Fatalf("srv1 %s (%q), srv2 %s: wants srv2 on its way and srv1 waiting for it", one.State, one.PlanWait, two.State)
		}
		over(two, checkPending)
		m.cutoverPlanTick()
		if one.State != "synced" || one.PlanWait != "srv2, which stands in for srv1, is not checked yet after its cutover" {
			t.Fatalf("not checked yet: srv1 is %s and waits because %q", one.State, one.PlanWait)
		}
		lines := len(one.Log)
		m.cutoverPlanTick()
		if len(one.Log) != lines {
			t.Errorf("every round writes a line: %v", one.Log[lines:])
		}
		two.Check.State = checkOK
		m.cutoverPlanTick()
		if one.State != "cutover" || one.CutoverPlan != nil || one.PlanWait != "" {
			t.Fatalf("srv2 is checked: srv1 is %s, plan %v, %q", one.State, one.CutoverPlan, one.PlanWait)
		}
		if n := strings.Count(strings.Join(one.Log, "\n"), "waits: srv2"); n != 2 {
			t.Errorf("the record says %d times for what it waited, wants 2:\n%s", n, strings.Join(one.Log, "\n"))
		}
	})
}

// A person who orders the second one while the first is away gets it too, later: the
// order waits, says for what, and can be told not to.
func TestAnOrderWaitsForTheOtherOfThePair(t *testing.T) {
	f, one, two := pairRig(t, "")
	f.with(func(*Manager) { two.State = "cutover" })
	order := func() map[string]interface{} {
		t.Helper()
		code, out := asked(t, f.m, "POST", "/api/jobs/srv1/cutover", "")
		if code != 200 || out["cutover_waits"] != "srv2, which stands in for srv1, is being cut over" || out["until"] == nil {
			t.Fatalf("the order was answered %d %v", code, out)
		}
		return out
	}
	order()
	_, view := asked(t, f.m, "GET", "/api/jobs/srv1", "")
	if w, _ := view["cutover_waits_for"].(map[string]interface{}); w == nil || w["job"] != two.ID || w["name"] != "srv2" {
		t.Errorf("the machine's answer names the other one as %v", view["cutover_waits_for"])
	}
	f.with(func(m *Manager) {
		m.cutoverPlanTick()
		if one.State != "synced" || !one.orderedNow() {
			t.Fatalf("srv1 is %s, ordered %v", one.State, one.orderedNow())
		}
		over(two, checkOK)
		m.cutoverPlanTick()
		if one.State != "cutover" {
			t.Fatalf("srv2 is checked and srv1 is %s (%s)", one.State, one.PlanWait)
		}
		one.State, two.State = "synced", "cutover"
	})
	order()
	if code, out := asked(t, f.m, "POST", "/api/jobs/srv1/settings?arg="+url.QueryEscape(`{"pair_wait":false}`), ""); code != 200 {
		t.Fatalf("the setting was answered %d %v", code, out)
	}
	f.with(func(m *Manager) {
		if m.cutoverPlanTick(); one.State != "cutover" {
			t.Fatalf("told not to wait, srv1 is %s (%s)", one.State, one.PlanWait)
		}
	})
}

// What makes two machines a pair is what they say of each other, whichever of the two.
func TestWhoMakesAPair(t *testing.T) {
	stand := func(s ...inventory.StandIn) inventory.Machine { return inventory.Machine{StandIns: s} }
	role := func(r inventory.Role) inventory.Machine { return inventory.Machine{Roles: []inventory.Role{r}} }
	cluster := func(with ...string) inventory.StandIn {
		return inventory.StandIn{Kind: inventory.StandCluster, Name: "ERPCL", With: with}
	}
	domain := func(name string) inventory.StandIn { return inventory.StandIn{Kind: inventory.StandDomain, Name: name} }
	web := inventory.StandIn{Kind: inventory.StandBalance, Name: "www", Addrs: []string{"192.0.2.80"}}
	for name, c := range map[string]struct {
		one, two inventory.Machine
		pair     bool
	}{
		"nothing but names that look alike":   {},
		"nodes of one cluster":                {stand(cluster("SRV2")), stand(cluster("SRV1")), true},
		"one that names the other":            {stand(cluster("srv2.example.com")), stand(), true},
		"one that is named by the other":      {stand(), stand(cluster("192.0.2.11")), true},
		"a node of a cluster of others":       {stand(cluster("srv7")), stand(), false},
		"a standby that takes the changes":    {role(inventory.Role{Kind: inventory.RolePostgres, Partners: "it sends", With: nil}), role(inventory.Role{Kind: inventory.RolePostgres, Partners: "it takes", Link: inventory.LinkFollows, With: []string{"192.0.2.11"}}), true},
		"one that has subscribed to a part":   {stand(), role(inventory.Role{Kind: inventory.RolePostgres, Partners: "it takes", Link: inventory.LinkSubscribes, With: []string{"192.0.2.11"}}), false},
		"an Oracle that asks another one":     {role(inventory.Role{Kind: inventory.RoleOracle, With: []string{"192.0.2.12"}}), stand(), false},
		"domain controllers of one domain":    {stand(domain("corp.example.com")), stand(domain("corp.example.com")), true},
		"domain controllers of two domains":   {stand(domain("corp.example.com")), stand(domain("lab.example.com")), false},
		"two that share the load":             {stand(web), stand(web), true},
		"two with the same address elsewhere": {stand(vrrpAddress), stand(inventory.StandIn{Kind: inventory.StandAddress, Name: "77", Addrs: []string{sharedIP}}), false},
	} {
		f := newGroupFix(t)
		one, two := f.add("srv1", "", 1, "shutdown", "linux", ""), f.add("srv2", "", 1, "shutdown", "linux", "")
		f.with(func(m *Manager) {
			pairSays(m, one, c.one, "192.0.2.11")
			pairSays(m, two, c.two, "192.0.2.12")
			for _, js := range [][2]*Job{{one, two}, {two, one}} {
				js[1].State = "cutover"
				if w := m.pairWaits(js[0], true); (w != nil) != c.pair {
					t.Errorf("%s: %s waits for %s: %v, wants %v", name, js[0].Name, js[1].Name, w, c.pair)
				}
				js[1].State = "synced"
			}
		})
	}
}

// The other one is waited for while it is away for its cutover, or came to grief in it. A
// person who is there and orders the cutover waits only for one that does no work.
func TestWhenTheOtherOfAPairIsAway(t *testing.T) {
	final := []Pass{{Final: true, Start: time.Now().Add(-time.Hour)}}
	check := func(state string, ago time.Duration) *AfterCheck {
		return &AfterCheck{State: state, Since: time.Now().Add(-ago)}
	}
	// A finding that no other machine waits for, on a system that is up, or was never seen up.
	lesser := func(key, up string, ago time.Duration) *AfterCheck {
		c := check(checkLook, ago)
		c.set(rowUp, up, "its system", time.Now())
		c.set(key, rowLook, "a trouble of its own", time.Now())
		_, c.Why = c.worst()
		return c
	}
	retry := time.Now().Add(time.Minute)
	for name, c := range map[string]struct {
		is               Job
		image            bool
		planned, ordered bool
	}{
		"at work":                            {is: Job{State: "synced"}},
		"its copy runs":                      {is: Job{State: "syncing"}},
		"its cutover runs":                   {Job{State: "cutover"}, false, true, true},
		"the copy before its cutover runs":   {Job{State: "syncing", ThenCutover: true}, false, true, true},
		"its cutover is tried again":         {Job{State: "failed", RetryAt: &retry, RetryFinal: true}, false, true, true},
		"cut over, and not heard of yet":     {Job{State: "done", Check: check(checkPending, time.Hour)}, false, true, true},
		"cut over, and never heard of":       {is: Job{State: "done", Check: check(checkPending, 25*time.Hour)}},
		"cut over and checked":               {is: Job{State: "done", Check: check(checkOK, time.Hour)}},
		"cut over, and not in order":         {Job{State: "done", Check: check(checkLook, 48*time.Hour)}, false, true, true},
		"up, and its clock is wrong":         {is: Job{State: "done", Check: lesser(rowClock, rowChecked, time.Hour)}},
		"up, and not activated":              {is: Job{State: "done", Check: lesser(rowActivation, rowChecked, 48*time.Hour)}},
		"not up, and the old one works on":   {Job{State: "done", Check: lesser(rowOldWorks, rowUnknown, time.Hour)}, false, true, true},
		"never up, and the old one works on": {is: Job{State: "done", Check: lesser(rowOldWorks, rowUnknown, 25*time.Hour)}},
		"cut over by an older version":       {is: Job{State: "done"}},
		"its cutover failed":                 {Job{State: "failed", Passes: final}, false, true, false},
		"its cutover failed and left it off": {Job{State: "failed", Passes: final, CutSrc: "off"}, false, true, true},
		"its copy failed":                    {is: Job{State: "failed", Passes: []Pass{{Start: time.Now()}}}},
		"a person went back from it":         {Job{State: "failed", FailedStep: stepGoBack, Back: &WentBack{}, Passes: []Pass{{Final: true, GivenUp: true}}}, false, true, false},
		"it is started from the boot image":  {Job{State: "synced"}, true, true, true},
	} {
		f, one, two := pairRig(t, "")
		f.with(func(m *Manager) {
			src := m.Nodes[two.SourceNode]
			src.VMRef, src.Machine.BootImage = "vm-2", c.image
			two.State, two.ThenCutover, two.RetryAt, two.RetryFinal, two.Check = c.is.State, c.is.ThenCutover, c.is.RetryAt, c.is.RetryFinal, c.is.Check
			two.Passes, two.CutSrc, two.FailedStep, two.Back = c.is.Passes, c.is.CutSrc, c.is.FailedStep, c.is.Back
			if w := m.pairWaits(one, true); (w != nil) != c.planned {
				t.Errorf("%s: planned, srv1 waits: %v, wants %v", name, w, c.planned)
			}
			if w := m.pairWaits(one, false); (w != nil) != c.ordered {
				t.Errorf("%s: ordered, srv1 waits: %v, wants %v", name, w, c.ordered)
			}
			// One that does no work itself takes nothing away.
			m.Nodes[one.SourceNode].Machine.BootImage = true
			if w := m.pairWaits(one, true); w != nil {
				t.Errorf("%s: srv1 is started from the boot image and waits: %v", name, w)
			}
		})
	}
}

// Of more than two that do the same work at the same time half may be away; where one at
// a time does it, one.
func TestHalfOfThoseThatShareTheWorkMayBeAway(t *testing.T) {
	f := newGroupFix(t)
	var web, db []*Job
	for i, name := range []string{"web1", "web2", "web3", "web4", "web5", "db1", "db2", "db3", "db4"} {
		j := f.add(name, "", 1, "shutdown", "linux", "")
		s := inventory.StandIn{Kind: inventory.StandBalance, Name: "www", Addrs: []string{"192.0.2.80"}}
		if i > 4 {
			s = inventory.StandIn{Kind: inventory.StandCluster, Name: "CL", With: []string{"db1", "db2", "db3", "db4"}}
			db = append(db, j)
		} else {
			web = append(web, j)
		}
		f.with(func(m *Manager) {
			pairSays(m, j, inventory.Machine{StandIns: []inventory.StandIn{s}}, "192.0.2."+strconv.Itoa(11+i))
		})
	}
	f.with(func(m *Manager) {
		planned(time.Minute, append(web, db...)...)
		m.cutoverPlanTick()
		for name, c := range map[string]struct {
			js   []*Job
			want int
		}{"web": {web, 2}, "db": {db, 1}} {
			n := 0
			for _, j := range c.js {
				if j.State == "cutover" {
					n++
				}
			}
			if n != c.want {
				t.Errorf("%d of %d %s servers are off at the same time, wants %d", n, len(c.js), name, c.want)
			}
		}
	})
}

// Two customers can have the same private addresses: their machines do not wait for each
// other. Where an account only does not see all machines of one owner they do, and it is
// not told for which.
func TestMachinesOfTwoCustomersAreNoPair(t *testing.T) {
	f, one, two := pairRig(t, "")
	f.with(func(m *Manager) {
		two.State = "cutover"
		see := func(name string, waves ...string) *Account {
			return &Account{Name: name, Role: RoleOperator, Scope: Scope{Connections: []string{"vc"}, Destinations: []string{"g"}, Waves: waves}}
		}
		m.Accounts = map[string]*Account{"a": see("a"), "b": see("b")}
		if one.Account, two.Account = "a", "b"; m.pairWaits(one, true) != nil {
			t.Error("the machine of one customer waits for that of another")
		}
		m.Accounts = map[string]*Account{"a": see("a", "wa")}
		one.Account, two.Account, one.Wave, two.Wave = "", "", "wa", "wb"
		one.Origin, two.Origin = &Origin{Connection: "vc"}, &Origin{Connection: "vc"}
		if w := m.pairWaits(one, true); w == nil || w.Job != "" || w.why != "another machine, which stands in for srv1, is being cut over" {
			t.Errorf("an account that does not see srv2 is told %+v", w)
		}
	})
}

// The wait has an end: three hours, or the cutover window of the wave when that is longer.
func TestTheWaitForTheOtherOfAPairEnds(t *testing.T) {
	f, one, two := pairRig(t, "")
	f.with(func(m *Manager) {
		two.State = "cutover"
		planned(2*time.Hour, one)
		if m.cutoverPlanTick(); one.CutoverPlan == nil {
			t.Fatalf("given up after two hours: %+v", one.PlanMissed)
		}
		from, to := time.Now().Add(-6*time.Hour), time.Now().Add(time.Hour)
		m.Waves = map[string]*Wave{"night": {Name: "night", WindowStart: &from, WindowEnd: &to}}
		one.Wave, one.CutoverUntil = "night", nil
		planned(5*time.Hour, one)
		if m.cutoverPlanTick(); one.CutoverPlan == nil {
			t.Fatalf("given up in the window of its wave: %+v", one.PlanMissed)
		}
		to = time.Now().Add(-time.Minute)
		if m.cutoverPlanTick(); one.CutoverPlan != nil || one.PlanMissed == nil || !strings.HasPrefix(one.PlanMissed.Why, "srv2, which stands in for srv1, is being cut over; the cutover window of wave night is over") {
			t.Fatalf("the window is over: plan %v, %+v", one.CutoverPlan, one.PlanMissed)
		}
		one.Wave, one.CutoverUntil, one.PlanMissed = "", nil, nil
		planned(3*time.Hour+time.Minute, one)
		if m.cutoverPlanTick(); one.CutoverPlan != nil || one.PlanMissed == nil {
			t.Fatalf("still waits after three hours: %v", one.PlanWait)
		}
	})
}

// An application group with two servers for one work took both off together. It cuts over
// in parts: first the one that is not in charge, and when that is checked the rest, with
// all that has nobody to stand in for it. Nobody has to order the second part.
func TestAGroupWithAPairCutsOverInParts(t *testing.T) {
	f, one, two := pairRig(t, "shop")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	one.SourceAfter, two.SourceAfter = "keep", "keep"
	page := func() map[string]interface{} {
		t.Helper()
		_, out := asked(t, f.m, "GET", "/api/app-groups/shop", "")
		return out
	}
	if p := page()["parts"]; !has(p, "first:[srv2]", "later:[app srv1]", "at_once:false") {
		t.Fatalf("before it is ordered the page says %v", p)
	}
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 || !has(out["cutover"], "later:[app srv1]", "machines:1") {
		t.Fatalf("the order was answered %d %v", code, out["_raw"])
	}
	through := func(names ...string) {
		t.Helper()
		for _, n := range names {
			f.until("the final copy of "+n, func(m *Manager) bool { return m.Jobs[n].State == "cutover" })
			f.finish(n, "")
		}
		f.until("the end of this part", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
	}
	through("srv2")
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		if two.State != "done" || one.State != "synced" || app.State != "synced" {
			t.Fatalf("after the first part: srv2 %s, srv1 %s, app %s", two.State, one.State, app.State)
		}
		two.Check = &AfterCheck{State: checkPending, Since: time.Now()}
		m.appGroupTick()
		if g.Cut.active() || g.PlanWait != "srv2, which stands in for srv1, is not checked yet after its cutover" || g.PlanBy != "an admin" {
			t.Fatalf("srv2 is not checked: the next part runs: %v, waits because %q, by %q", g.Cut.active(), g.PlanWait, g.PlanBy)
		}
		two.Check.State = checkOK
		m.appGroupTick()
		if !g.Cut.active() || g.Plan != nil || len(g.Cut.Members) != 2 || len(g.Cut.Later) != 0 || g.Cut.By != "an admin" {
			t.Fatalf("srv2 is checked: %+v", g.Cut)
		}
	})
	if ms := page()["members"]; !has(ms, "name:srv2", "status:up") {
		t.Errorf("in the second part the page forgets the first: %v", ms)
	}
	through("app", "srv1")
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		if one.State != "done" || app.State != "done" || g.Plan != nil {
			t.Fatalf("at the end: srv1 %s, app %s, plan %v", one.State, app.State, g.Plan)
		}
		rep := m.reportGroups(m.reportOfMany(reportPick{group: "shop"}))
		if len(rep) != 1 || len(rep[0].Machines) != 3 || rep[0].Asked.After(*g.Cut.Before["srv2"].StartAsked) {
			t.Fatalf("the report: %+v", rep)
		}
		if !g.Cut.Before["srv2"].Covered || !g.Cut.Members["srv1"].Covered || g.Cut.Members["app"].Covered {
			t.Errorf("whose work went on: %+v, %+v", g.Cut.Before, g.Cut.Members)
		}
		for _, r := range rep[0].Machines {
			if r.Status != "up" {
				t.Errorf("the report says of %s: %q", r.Name, r.Status)
			}
			if by := m.Jobs[r.Name].CutoverBy; by != "admin" {
				t.Errorf("the record of %s: cutover by %q", r.Name, by)
			}
		}
	})
}

// A person can have the whole group cut over at once, and one that cannot begin for a
// machine outside of it begins later by itself.
func TestAGroupCutsOverAtOnceOrWaits(t *testing.T) {
	f, one, two := pairRig(t, "shop")
	f.with(func(m *Manager) {
		one.Params = map[string]string{"pair_wait": "off"}
		if now, later := m.groupParts([]*Job{one, two}, false); len(now) != 2 || len(later) != 0 {
			t.Errorf("switched off: %v now, %v later", jobNames(now), jobNames(later))
		}
		if d := m.groupDetail(m.AppGroups["shop"], []*Job{one, two}); !has(d["parts"], "[srv2] [srv1] true") {
			t.Errorf("the page says of it: %v", d["parts"])
		}
		// Now srv2 is on its own, and on its way.
		one.Params, two.AppGroup, two.State = nil, "", "cutover"
	})
	code, out := f.post("/api/app-groups/shop/cutover", "")
	if code != 200 || out["cutover_waits"] != "srv2, which stands in for srv1, is being cut over" || out["until"] == nil {
		t.Fatalf("the order was answered %d %v", code, out["_raw"])
	}
	if _, d := asked(t, f.m, "GET", "/api/app-groups/shop", ""); !has(d["group"], "plan_by:an admin", "plan_wait_for:map[job:srv2 name:srv2]") {
		t.Errorf("the page does not know what it waits for: %v", d["group"])
	}
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		if m.appGroupTick(); g.Cut.active() || g.Plan == nil {
			t.Fatalf("did not wait: %+v", g)
		}
		over(two, checkOK)
		if m.appGroupTick(); !g.Cut.active() || g.Cut.By != "an admin" {
			t.Fatalf("srv2 is checked: %+v, waits because %q", g.Cut, g.PlanWait)
		}
	})
}

// Asked for with "at once" the whole group goes together, and with the opposite one after
// the other again.
func TestAWholeGroupAtOnce(t *testing.T) {
	f, one, two := pairRig(t, "shop")
	web := f.add("web", "shop", 2, "keep", "linux", "")
	at := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for _, c := range []struct{ order, off, parts string }{
		{`{"at":"` + at + `"}`, "", "at_once:false"},
		{`{"at":"` + at + `","at_once":true}`, "off", "at_once:true"},
		{`{"at":"` + at + `"}`, "off", "at_once:true"},
		{`{"at":"` + at + `","at_once":false}`, "", "at_once:false"},
	} {
		if code, out := f.post("/api/app-groups/shop/plan", c.order); code != 200 {
			t.Fatalf("%s: %d %v", c.order, code, out["_raw"])
		}
		_, d := asked(t, f.m, "GET", "/api/app-groups/shop", "")
		if one.Params["pair_wait"] != c.off || two.Params["pair_wait"] != c.off || !has(d["parts"], c.parts) {
			t.Errorf("%s: srv1 %v, srv2 %v, the page %v", c.order, one.Params, two.Params, d["parts"])
		}
	}
	if code, out := f.post("/api/app-groups/shop/cutover", `{"at_once":true}`); code != 200 || !has(out["cutover"], "machines:3") {
		t.Errorf("the cutover of all three at once: %d %v", code, out["_raw"])
	}
	if web.Params["pair_wait"] != "" {
		t.Errorf("nothing stands in for web: %v", web.Params)
	}
}

// The rest of a group's cutover has an end as well: that of the window in which its first
// part began.
func TestTheRestOfAGroupIsNotCutOverAfterTheWindow(t *testing.T) {
	f, one, two := pairRig(t, "shop")
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		from, to := time.Now().Add(-2*time.Hour), time.Now().Add(time.Hour)
		m.Waves = map[string]*Wave{"night": {Name: "night", WindowStart: &from, WindowEnd: &to}}
		one.Wave = "night"
		over(two, checkLook)
		g.Cut = &GroupCut{Asked: from.Add(time.Hour), Ended: &from, Phase: "done", Later: []string{"srv1"}, Members: map[string]*GroupMember{two.ID: {Name: "srv2"}}}
		m.groupWaits(g, g.Cut.begun(), "an admin", nil)
		if m.appGroupTick(); g.Plan == nil || !strings.HasPrefix(g.PlanWait, "srv2, which stands in for srv1, needs a look") {
			t.Fatalf("in the window: plan %v, waits because %q, %+v", g.Plan, g.PlanWait, g.PlanMissed)
		}
		to = time.Now().Add(-time.Minute)
		if m.appGroupTick(); g.Plan != nil || g.PlanMissed == nil || !strings.Contains(g.PlanMissed.Why, "the cutover window of wave night is over") {
			t.Fatalf("after the window: plan %v, %+v", g.Plan, g.PlanMissed)
		}
	})
}

// Thousands of machines: who stands in for whom is worked out once a round.
func TestPairsAmongThousands(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	const n = 5000
	for i := 0; i < n; i++ {
		id := strconv.Itoa(i)
		other := "srv" + strconv.Itoa(i^1) // 0 and 1, 2 and 3, and so on
		src := &Node{ID: "s" + id, Name: "srv" + id, Kind: "agent", JobID: "j" + id, Machine: &inventory.Machine{Hostname: "srv" + id + ".example.com",
			NICs: []inventory.NIC{{Addrs: []string{"198.51." + strconv.Itoa(i/250) + "." + strconv.Itoa(i%250) + "/16", "fe80::1/64"}}}}}
		m.Nodes[src.ID] = src
		m.Jobs[src.JobID] = &Job{ID: src.JobID, Name: src.Name, SourceNode: src.ID, State: "synced", StandIns: []inventory.StandIn{{Kind: inventory.StandCluster, Name: "CL", With: []string{other}}}}
	}
	m.Jobs["j7"].State = "cutover"
	started, waits := time.Now(), []string{}
	done := m.keepPairs()
	for _, j := range m.Jobs {
		if m.pairWaits(j, true) != nil {
			waits = append(waits, j.Name)
		}
	}
	done()
	took := time.Since(started)
	if len(waits) != 1 || waits[0] != "srv6" || took > time.Second {
		t.Fatalf("%v wait, after %s", waits, took)
	}
}

// One order works out once who stands in for whom, however often it asks: the walk over all
// machines takes 31 ms with 5,000 of them, and it was made three times for one cutover, and
// for each of the machines that one setting was given to. The word of a source that comes
// with the order itself still counts.
func TestOneOrderWorksOutThePairsOnce(t *testing.T) {
	f, one, two := pairRig(t, "")
	three := f.add("srv3", "", 1, "shutdown", "linux", "")
	made := 0
	f.with(func(m *Manager) {
		pairSays(m, three, inventory.Machine{}, "192.0.2.13")
		// srv1 names srv3 as well, and nobody has taken that over yet.
		m.Nodes[one.SourceNode].Machine.StandIns = []inventory.StandIn{vrrpAddress, {Kind: inventory.StandCluster, Name: "CL", With: []string{"srv3"}}}
		made = m.pairsMade
	})
	if err := f.m.Action(one.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	f.with(func(m *Manager) {
		if one.State != "cutover" || !contains(one.PairJobs, two.ID) || !contains(one.PairJobs, three.ID) {
			t.Errorf("srv1 is %s, and takes turns with %v: wants srv2 and srv3", one.State, one.PairJobs)
		}
		if n := m.pairsMade - made; n > 2 || m.pairs != nil { // once more for what srv1 says now
			t.Errorf("worked out %d times for one order, and kept after it: %v", n, m.pairs != nil)
		}
		one.State, made = "synced", m.pairsMade
	})
	f.with(func(m *Manager) {
		// The lock is let go while a hook or a platform is asked.
		over := m.keepPairs()
		m.pairSets(one)
		m.platform(one, "asking the cutover hook", func() error {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.pairs != nil {
				t.Error("others go by what this order knows")
			}
			return nil
		})
		m.pairSets(one)
		m.pairSets(two)
		if over(); m.pairsMade-made != 2 || m.pairs != nil {
			t.Errorf("worked out %d times, once before and once after it was let go: kept %v", m.pairsMade-made, m.pairs != nil)
		}
		made = m.pairsMade
		for _, j := range []*Job{one, two, three} {
			j.Params = map[string]string{"pair_wait": "off"}
		}
	})
	if code, out := asked(t, f.m, "POST", "/api/machines/act", `{"action": "settings", "arg": {"pair_wait": true}, "ids": ["srv1", "srv2", "srv3"]}`); code != 200 {
		t.Fatalf("answered %d %v", code, out)
	}
	f.with(func(m *Manager) {
		if n := m.pairsMade - made; n != 1 || m.pairs != nil || m.many != nil || pairOff(one, two) || pairOff(one, three) {
			t.Errorf("one setting for three machines: worked out %d times, still off %v %v", n, pairOff(one, two), pairOff(one, three))
		}
	})
}

// Two servers of a control room say nothing of each other: their program looks after that
// itself. What shows them is the network between them, on which nobody else is, and their
// names.
func TestAPairWithANetworkOfItsOwn(t *testing.T) {
	for _, c := range []struct {
		what          string
		names         [3]string // the third one is on their main network only
		third, fourth string    // the third one's address on the other network; the network of the first two, as the platform calls it
		want          string
	}{
		{"their own network", [3]string{"scada-a", "scada-b", "historian"}, "", "", "scada-a, which has a network of its own with scada-b, is being cut over"},
		{"their own network, by the platform's name for it", [3]string{"scada-a", "scada-b", "historian"}, "", "PG-SYNC", "scada-a, which has a network of its own with scada-b, is being cut over"},
		{"names that say nothing", [3]string{"scada-a", "mail", "historian"}, "", "", ""},
		{"a network with others", [3]string{"scada-a", "scada-b", "historian"}, "203.0.113.9/24", "", ""},
		{"nobody else is known", [3]string{"scada-a", "scada-b", ""}, "", "", ""},
	} {
		m, _ := testManager(t)
		for i, name := range c.names {
			if name == "" {
				continue
			}
			n := strconv.Itoa(i + 1)
			nics := []inventory.NIC{{Addrs: []string{"192.0.2." + n + "/24"}}}
			switch {
			case i == 2 && c.third != "":
				nics = append(nics, inventory.NIC{Addrs: []string{c.third}})
			case i < 2 && c.fourth != "":
				nics = []inventory.NIC{{Network: "PG-LAN"}, {Network: c.fourth}}
			case i < 2:
				nics = append(nics, inventory.NIC{Addrs: []string{"203.0.113." + n + "/24"}})
			case c.fourth != "":
				nics = []inventory.NIC{{Network: "PG-LAN"}}
			}
			m.Nodes["s"+n] = &Node{ID: "s" + n, Name: name, Kind: "agent", JobID: "j" + n, Machine: &inventory.Machine{Hostname: name, NICs: nics}}
			m.Jobs["j"+n] = &Job{ID: "j" + n, Name: name, SourceNode: "s" + n, State: "synced"}
		}
		m.Jobs["j1"].State = "cutover"
		got := ""
		if w := m.pairWaits(m.Jobs["j2"], true); w != nil {
			got = w.why
		}
		if got != c.want {
			t.Errorf("%s: %q", c.what, got)
		}
	}
}

// What the dialogs and the answer to a wave's plan say of a pair.
func TestThePairInTheDialogAndInTheWave(t *testing.T) {
	f, one, two := pairRig(t, "")
	f.add("mail", "", 1, "keep", "linux", "")
	view := func() interface{} {
		t.Helper()
		_, out := asked(t, f.m, "GET", "/api/jobs/"+one.ID+"/cutover-check", "")
		return out["pair"]
	}
	if v := view(); v != nil {
		t.Errorf("nothing happens to srv2: %v", v)
	}
	f.with(func(m *Manager) {
		from, to := time.Now().Add(time.Hour), time.Now().Add(5*time.Hour)
		m.Waves = map[string]*Wave{"night": {Name: "night", WindowStart: &from, WindowEnd: &to}}
		for _, j := range m.Jobs {
			j.Wave = "night"
		}
	})
	code, out := asked(t, f.m, "POST", "/api/waves/night/plan-cutover", "{}")
	if code != 200 || !has(out["pairs"], "count:1", "names:[srv1]") {
		t.Errorf("the wave's answer: %d %v", code, out)
	}
	if v := view(); !has(v, "planned:[map[at:", "name:srv2") || has(v, "waits:") || has(v, "own_network") {
		t.Errorf("srv2 is planned: %v", v)
	}
	f.with(func(m *Manager) { two.State = "cutover" })
	if v := view(); !has(v, "job:srv2", "name:srv2", "waits:srv2, which stands in for srv1, is being cut over") || has(v, "off:") {
		t.Errorf("srv2 is on its way: %v", v)
	}
	f.with(func(m *Manager) { two.Params = map[string]string{"pair_wait": "off"} })
	if v := view(); !has(v, "waits:srv2", "off:true") {
		t.Errorf("a person switched it off, at srv2: %v", v)
	}
	// A third one that is away too: it was not switched off for that.
	three := f.add("srv3", "", 1, "shutdown", "linux", "")
	f.with(func(m *Manager) {
		pairSays(m, three, inventory.Machine{StandIns: []inventory.StandIn{vrrpAddress}}, "192.0.2.13")
		three.State = "cutover"
	})
	if v := view(); !has(v, "waits:srv3, which stands in for srv1, is being cut over") || v.(map[string]interface{})["off"] != nil {
		t.Errorf("srv2 is not waited for, srv3 is: %v", v)
	}
	f.with(func(m *Manager) { three.State = "synced" })
	if code, out := asked(t, f.m, "POST", "/api/jobs/"+one.ID+"/settings?arg="+url.QueryEscape(`{"pair_wait":true}`), ""); code != 200 {
		t.Fatalf("on again, at srv1: %d %v", code, out)
	}
	if v := view(); !has(v, "waits:srv2") || has(v, "off:") || two.Params["pair_wait"] != "" {
		t.Errorf("the two wait for each other again: %v, at srv2 %v", v, two.Params)
	}
}

type nodeDriver struct {
	*groupDriver
	mu    sync.Mutex
	at    map[string]string // the node of each new VM, by its name
	nodes int
	asked int
}

func (d *nodeDriver) RunningNode(vm *dest.VM) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked++
	return d.at[vm.Name], nil
}

func (d *nodeDriver) Cluster() (*dest.Cluster, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return &dest.Cluster{Nodes: d.nodes}, nil
}

// Both new VMs of a pair on one node: said once both are cut over, and gone by itself when
// somebody moved one of them.
func TestBothNewVMsOfAPairOnOneNode(t *testing.T) {
	f, one, two := pairRig(t, "")
	d := &nodeDriver{groupDriver: f.drv, at: map[string]string{"srv1": "node-2", "srv2": "node-2"}, nodes: 3}
	dest.Register(f.kind+"-nodes", func(map[string]string) (dest.Driver, error) { return d, nil })
	f.with(func(m *Manager) {
		m.Dests["g"].Driver = f.kind + "-nodes"
		one.PairJobs, two.PairJobs = []string{two.ID}, []string{one.ID}
		over(two, checkOK)
		two.Check.Since = time.Now().Add(-time.Hour)
	})
	round := func(at time.Time) (n *SameNode, asked int) {
		t.Helper()
		f.with(func(m *Manager) { m.now = func() time.Time { return at }; m.restTick(); m.sameNodeTick() })
		f.until("the answer of the platform", func(m *Manager) bool { return !m.nodesAsked })
		f.with(func(m *Manager) { n = one.SameNode })
		d.mu.Lock()
		defer d.mu.Unlock()
		asked, d.asked = d.asked, 0
		return n, asked
	}
	now := time.Now()
	if n, asked := round(now); n != nil || asked != 0 {
		t.Errorf("srv1 is not cut over yet: %+v, asked %d times", n, asked)
	}
	f.with(func(m *Manager) { over(one, checkOK); one.Check.Since = now })
	if n, _ := round(now); n == nil || n.Node != "node-2" || n.Name != "srv2" || two.SameNode != nil {
		t.Fatalf("both on one node: %+v, and at srv2 %+v", n, two.SameNode)
	}
	f.with(func(m *Manager) {
		if got := fmt.Sprint(m.reportFacts(one).follow(reportWords["en"])); !strings.Contains(got, "Move this VM or srv2 to another node: both run on node-2.") {
			t.Errorf("the report: %s", got)
		}
	})
	if _, asked := round(now.Add(time.Minute)); asked != 0 {
		t.Errorf("asked again after a minute, %d times", asked)
	}
	d.at["srv2"] = "node-1"
	if n, _ := round(now.Add(2 * time.Hour)); n != nil {
		t.Errorf("srv2 was moved: %+v", n)
	}
	if _, asked := round(now.Add(100 * time.Hour)); asked != 0 {
		t.Errorf("on two nodes, and still asked %d times", asked)
	}
	// Somebody sees srv1 and not srv2: it is not named, and said once, not every hour.
	d.at["srv2"] = "node-2"
	f.with(func(m *Manager) {
		m.Accounts = map[string]*Account{"a": {Name: "a", Role: RoleOperator, Scope: Scope{Connections: []string{"vc"}, Destinations: []string{"g"}, Waves: []string{"wa"}}}}
		one.Wave, two.Wave, one.nodeAsk, one.Log = "wa", "wb", time.Time{}, nil
		one.Origin, two.Origin = &Origin{Connection: "vc"}, &Origin{Connection: "vc"}
	})
	round(now)
	n, asked := round(now.Add(2 * time.Hour))
	f.with(func(m *Manager) {
		if n == nil || n.Name != "" || n.Job != "" || asked == 0 || strings.Count(logOf(one), "run on one node") != 1 {
			t.Errorf("one that is not to be named: %+v, asked %d times, the record:\n%s", n, asked, logOf(one))
		}
		m.Accounts = nil
	})
	// One node is all there is.
	d.nodes = 1
	f.with(func(m *Manager) { one.nodeAsk, one.SameNode = time.Time{}, nil })
	if n, _ := round(now); n != nil {
		t.Errorf("there is no other node: %+v", n)
	}
}

// The page of an application group is read again every few seconds. Who stands in for whom is
// worked out of all sources there are, which takes long at a large site: the pages that are
// open share that for a while. At a small one it is always of now.
func TestOpenGroupPagesShareThePairs(t *testing.T) {
	m, js := gateRig(t, 3)
	m.mu.Lock()
	defer m.mu.Unlock()
	g := &AppGroup{Name: "g"}
	m.AppGroups = map[string]*AppGroup{"g": g}
	for _, j := range js {
		j.AppGroup = "g"
	}
	page := func() *pairIdx { m.groupDetail(g, js); return m.pairsOld }
	if page() == page() {
		t.Error("a small site: the page does not look again")
	}
	for i := 0; i < 2*machineChunk; i++ {
		id := fmt.Sprintf("n-%d", i)
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: id, Machine: &inventory.Machine{Hostname: id}}
	}
	first := page()
	m.pairsTook = time.Minute // to make it
	if page() != first {
		t.Error("the next page worked it out again")
	}
	m.pairsTook = 0
	if page() == first {
		t.Error("it is kept for ever")
	}
}
