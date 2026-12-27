package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// Three tiers of running Linux machines: their final copies run at the same
// time and only their moments follow each other, the database last. A machine
// whose copy broke off waits again, until its turn has come; an order its
// agent never answered is given again. A machine with services to stop is
// among them when its agent stops them at the end.
func TestGroupFinalCopiesRunAheadOfTheirTurn(t *testing.T) {
	f := newGroupFix(t)
	web := f.add("web", "shop", 3, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	db := f.add("db", "shop", 1, "keep", "linux", "")
	old := f.add("old", "shop", 1, "keep", "linux", "")   // an agent that does not know it
	bare := f.add("bare", "shop", 1, "keep", "linux", "") // its writes are not recorded: its moment is not at the end
	svc := f.add("svc", "shop", 1, "keep", "linux", "")   // its services would stand still while it waits
	late := f.add("late", "shop", 1, "keep", "linux", "") // its agent stops them when its turn has come
	f.with(func(m *Manager) {
		groupMomentWait = time.Hour
		for _, j := range []*Job{web, app, db, bare, svc} {
			m.Nodes[j.SourceNode].Knows = []string{KnowsMomentGo, KnowsServices}
		}
		m.Nodes[late.SourceNode].Knows = []string{KnowsMomentGo, KnowsServices, KnowsLateStop}
		svc.Params = map[string]string{"stop_services": "postgresql.service"}
		late.Params = map[string]string{"stop_services": "postgresql.service"}
		now := time.Now()
		bare.OneMoment = &MomentNote{Disks: []string{"sda (why)"}, Why: "why", AcceptedAt: &now}
	})
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	last := func(j *Job) (c Command) {
		f.with(func(*Manager) {
			for _, x := range f.cmds(j.ID, "sync") {
				if x.Final {
					c = x
				}
			}
		})
		return c
	}
	gos := func(j *Job) (n int) { f.with(func(*Manager) { n = len(f.cmds(j.ID, CmdMomentGo)) }); return n }
	say := func(j *Job, step, ph string, fl trace.F) {
		f.with(func(m *Manager) {
			m.sourceMoment(j, &trace.Event{T: time.Now().UTC(), Role: "source", Pass: j.PassNo, Step: step, Ph: ph, F: fl})
		})
	}
	moment := func(j *Job) {
		say(j, "source.moment", trace.PhOK, trace.F{"moment": map[string]interface{}{"at": time.Now().UTC().Format(time.RFC3339Nano), "exact": true}})
	}
	if f.finals("web") != 1 || f.finals("app") != 1 || f.finals("db") != 1 || f.finals("old") != 0 || f.finals("bare") != 0 || f.finals("svc") != 0 {
		t.Fatalf("final copies: web %d, app %d, db %d, old %d, bare %d, svc %d", f.finals("web"), f.finals("app"), f.finals("db"), f.finals("old"), f.finals("bare"), f.finals("svc"))
	}
	if !last(web).MomentWait || !last(app).MomentWait || !last(db).MomentWait || gos(web)+gos(app)+gos(db) != 0 {
		t.Fatal("a copy takes its moment before the others have sent their disks")
	}
	if f.finals("late") != 1 || !last(late).MomentWait || len(last(late).StopServices) != 1 || gos(late) != 0 {
		t.Fatalf("services stopped at the end: %d final copies, %+v, told %d times", f.finals("late"), last(late), gos(late))
	}
	waits := func(j *Job) { say(j, "source.turn", trace.PhStart, nil); say(j, "source.turn", "", nil) } // as the agent says it (cmd/hcimig/settling.go)
	if waits(app); app.Detail != turnWaits {
		t.Errorf("while it waits: %q", app.Detail)
	}

	breaks := func(j *Job) {
		f.with(func(m *Manager) {
			m.passDone(j, nil, "connection reset by peer")
			if j.RetryAt == nil {
				t.Errorf("not tried again: %s %q", j.State, j.Detail)
				return
			}
			at := time.Now().Add(-time.Second)
			j.RetryAt = &at
			m.runRetry(j)
		})
	}
	// db's copy breaks off before its turn: tried again, and it waits again.
	waits(db)
	say(db, "source.turn", trace.PhFail, nil)
	breaks(db)
	waits(db)
	if f.finals("db") != 2 || !last(db).MomentWait {
		t.Fatalf("db: %d final copies, waits %v", f.finals("db"), last(db).MomentWait)
	}

	waits(web)
	if gos(web) != 0 {
		t.Fatal("web's writes are paused while late still sends its disks")
	}
	if waits(late); gos(web) != 1 || gos(app)+gos(db)+gos(late) != 0 {
		t.Fatalf("all have sent their disks: web told %d times, app %d, db %d, late %d", gos(web), gos(app), gos(db), gos(late))
	}
	moment(web)
	if gos(app) != 1 || gos(db) != 0 || f.finals("old") != 0 {
		t.Fatalf("web has its moment: app told %d times, db %d", gos(app), gos(db))
	}
	f.tick()
	lost := func(sent time.Duration) { // the order was taken from the queue that long ago, and nothing came of it
		f.with(func(m *Manager) {
			src := m.Nodes[app.SourceNode]
			src.queue = f.cmds("app", "sync")
			m.AppGroups["shop"].Cut.Members["app"].turnSent = time.Now().Add(-sent)
		})
		f.tick()
	}
	if lost(time.Second); gos(app) != 0 {
		t.Error("told again after a second")
	}
	if lost(time.Minute); gos(app) != 1 {
		t.Error("an order that nobody answered is not given again")
	}
	say(app, "source.turn", trace.PhOK, nil)
	if lost(time.Minute); gos(app) != 0 || app.Detail != finalRunning {
		t.Errorf("answered: told %d times, %q", gos(app), app.Detail)
	}

	moment(app)
	if gos(db) != 1 || gos(late) != 1 || f.finals("old") != 1 || f.finals("bare") != 1 || f.finals("svc") != 1 || last(old).MomentWait || last(bare).MomentWait || last(svc).MomentWait {
		t.Fatalf("tier 1's turn: db told %d times, old %d, bare %d, svc %d final copies", gos(db), f.finals("old"), f.finals("bare"), f.finals("svc"))
	}
	// Its turn has come: another try of its copy does not wait.
	breaks(db)
	if f.finals("db") != 3 || last(db).MomentWait {
		t.Fatalf("db after its turn: %d final copies, waits %v", f.finals("db"), last(db).MomentWait)
	}
	moment(db)
	moment(old)
	moment(bare)
	moment(svc)
	moment(late)
	f.with(func(m *Manager) {
		if c := m.AppGroups["shop"].Cut; c.Phase != "waiting" || c.Hold != nil {
			t.Errorf("all moments are taken: %s, hold %+v", c.Phase, c.Hold)
		}
	})
}

// The database sends its disks for a while. Until it has, nothing is done to the others: a
// source read through its platform is not shut down, and no writes are paused. One that has
// moved nothing for the group's hold time is not waited for.
func TestGroupGivesNoTurnBeforeTheDisksAreSent(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		f := newGroupFix(t)
		f.add("web", "shop", 2, "shutdown", "vmware", "esx-a")
		app := f.add("app", "shop", 2, "keep", "linux", "")
		db := f.add("db", "shop", 1, "keep", "linux", "")
		f.staysOff("web")
		f.with(func(m *Manager) {
			groupMomentWait = time.Hour
			for _, j := range []*Job{app, db} {
				m.Nodes[j.SourceNode].Knows = []string{KnowsMomentGo}
			}
		})
		if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
			t.Fatalf("cutover: %d %v", code, out["_raw"])
		}
		waits := func(j *Job) {
			f.with(func(m *Manager) {
				m.sourceMoment(j, &trace.Event{T: time.Now().UTC(), Role: "source", Pass: j.PassNo, Step: "source.turn", Ph: trace.PhStart})
			})
		}
		const says = "db: its final copy still sends what was written since the last one"
		f.until("the final copies of both run", func(m *Manager) bool { return app.State == "cutover" && db.State == "cutover" })
		waits(app)
		f.tick()
		f.with(func(m *Manager) {
			c := m.AppGroups["shop"].Cut
			if c.Members["web"].FinalAsked != nil || len(f.cmds("web", "shutdown-source")) != 0 || c.Members["app"].Turn != nil || len(f.cmds("app", CmdMomentGo)) != 0 {
				t.Fatalf("db still sends: web %+v, app %+v", c.Members["web"], c.Members["app"])
			}
			if l := strings.Join(m.groupCutNotes(c), "\n"); !strings.Contains(l, says) || strings.Contains(l, "app: ") {
				t.Fatalf("the group's page: %q", l)
			}
			if stuck {
				moved := time.Now().Add(-holdAfter(m.AppGroups["shop"]) - time.Second)
				c.Members["db"].FinalAsked, db.MovedAt = &moved, &moved
			}
		})
		if stuck {
			f.tick()
		} else {
			waits(db)
		}
		f.with(func(m *Manager) {
			c := m.AppGroups["shop"].Cut
			if c.Members["web"].FinalAsked == nil || c.Members["web"].Ahead || c.Members["app"].Turn == nil || len(f.cmds("app", CmdMomentGo)) != 1 || c.Members["db"].Turn != nil {
				t.Fatalf("stuck %v: web %+v, app %+v, db %+v", stuck, c.Members["web"], c.Members["app"], c.Members["db"])
			}
			if l := strings.Join(m.groupCutNotes(c), "\n"); strings.Contains(l, says) {
				t.Fatalf("still on the group's page: %q", l)
			}
		})
	}
}

// Nobody waits for a machine that is alone in its group.
func TestGroupOfOneDoesNotWaitForItself(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	f.with(func(m *Manager) { m.Nodes[db.SourceNode].Knows = []string{KnowsMomentGo} })
	f.post("/api/app-groups/shop/cutover", "")
	f.with(func(m *Manager) {
		if l := f.cmds("db", "sync"); len(l) == 0 || l[len(l)-1].MomentWait || m.AppGroups["shop"].Cut.Members["db"].Ahead {
			t.Fatalf("its final copy: %+v", l)
		}
	})
}

// A machine that waits for its turn is not one that is behind: a decision to
// go on without the failed one leaves it in, and its turn comes.
func TestGroupGoesOnWithMachinesThatWaitForTheirTurn(t *testing.T) {
	f := newGroupFix(t)
	web := f.add("web", "shop", 2, "keep", "linux", "")
	web2 := f.add("web2", "shop", 2, "keep", "linux", "")
	db := f.add("db", "shop", 1, "keep", "linux", "")
	f.with(func(m *Manager) {
		groupMomentWait = time.Hour
		for _, j := range []*Job{web, web2, db} {
			m.Nodes[j.SourceNode].Knows = []string{KnowsMomentGo}
		}
	})
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	f.with(func(m *Manager) {
		for _, j := range []*Job{web, web2, db} {
			m.sourceMoment(j, &trace.Event{T: time.Now().UTC(), Role: "source", Pass: j.PassNo, Step: "source.turn", Ph: trace.PhStart})
		}
		m.sourceMoment(web2, &trace.Event{T: time.Now().UTC(), Role: "source", Pass: web2.PassNo, Step: "source.moment", Ph: trace.PhOK,
			F: trace.F{"moment": map[string]interface{}{"at": time.Now().UTC().Format(time.RFC3339Nano), "exact": true}}})
		web.State, web.FailedStep, web.Detail = "failed", "disk.open", "the disk is gone"
		m.groupStep(m.AppGroups["shop"])
		g := m.AppGroups["shop"]
		if g.Cut.Hold == nil || g.Cut.Hold.Job != "web" {
			t.Fatalf("hold %+v", g.Cut.Hold)
		}
		if err := m.groupStartGood(g, "alice"); err != nil {
			t.Fatal(err)
		}
		if c := g.Cut; c.Members["web"].Out == "" || c.Members["db"].Out != "" || c.Members["db"].Turn == nil || len(f.cmds("db", CmdMomentGo)) != 1 {
			t.Fatalf("web %+v, db %+v", c.Members["web"], c.Members["db"])
		}
	})
}

// The manager was restarted while a group's cutover waited for a person, keeps no password,
// and nobody has signed in to the platform of its new VMs. No source of the group goes off
// before somebody has: the group's page says so, and the cutover goes on by itself then.
func TestGroupTakesNoSourceOffWhileNobodyIsSignedIn(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "shutdown", "linux", "")
	f.add("web", "shop", 2, "shutdown", "linux", "")
	f.add("app", "shop", 2, "shutdown", "linux", "")
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	for _, n := range []string{"web", "app", "db"} {
		f.until("the final copy of "+n, func(m *Manager) bool { return m.Jobs[n].State == "cutover" })
		f.finish(n, map[string]string{"app": "no space left on the new VM"}[n])
	}
	f.until("the group waits for a person", func(m *Manager) bool {
		h := m.AppGroups["shop"].Cut.Hold
		return h != nil && h.Why == "member-failed" && m.Jobs["db"].GroupWait != nil && m.Jobs["web"].GroupWait != nil
	})
	var was *Destination
	f.with(func(m *Manager) {
		was = m.Dests[db.Destination]
		m.Dests[db.Destination] = &Destination{Name: was.Name, Driver: was.Driver, Params: map[string]string{"connection": "hci1"}}
		m.Conns["hci1"] = &Connection{Name: "hci1", Kind: "hci"}
	})
	told := func() (n int) {
		f.with(func(*Manager) { n = len(f.cmds("web", "shutdown-source")) + len(f.cmds("db", "shutdown-source")) })
		return n
	}
	if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
		t.Fatalf("go on without app: %d %v", code, out["_raw"])
	}
	f.until("it waits for the sign-in", func(m *Manager) bool { h := m.AppGroups["shop"].Cut.Hold; return h != nil && h.Why == "sign-in" })
	for i := 0; i < 5; i++ {
		f.tick()
	}
	f.with(func(m *Manager) {
		h, said := m.AppGroups["shop"].Cut.Hold, strings.Join(m.Jobs["web"].Log, "\n")
		if h == nil || !strings.Contains(h.Text, "no sign-in that hci1 takes") || h.Card != "hci1" || strings.Join(h.Choices, " ") != "give-up" || !strings.Contains(said, "no sign-in that hci1 takes") {
			t.Fatalf("what is missing: %+v\n%s", h, said)
		}
	})
	if n := told(); n != 0 {
		t.Fatalf("%d sources are told to go off while nobody can start a new VM", n)
	}
	f.with(func(m *Manager) { m.Dests[db.Destination] = was })
	f.until("it goes on when somebody has signed in", func(m *Manager) bool {
		return m.AppGroups["shop"].Cut.Hold == nil && len(f.cmds("web", "shutdown-source")) == 1
	})
}

// The same before the final copies: who starts it is told at once, a person is asked as soon
// as the sign-in is lost and not after the final copies, and a sign-in long afterwards starts no cutover that nobody expects any more.
func TestGroupSaysAtItsStartThatASignInIsMissing(t *testing.T) {
	for _, late := range []bool{false, true} {
		f := newGroupFix(t)
		db := f.add("db", "shop", 1, "shutdown", "linux", "")
		f.add("web", "shop", 2, "shutdown", "linux", "")
		var was *Destination
		lose := func(m *Manager) {
			was = m.Dests[db.Destination]
			m.Dests[db.Destination] = &Destination{Name: was.Name, Driver: was.Driver, Params: map[string]string{"connection": "hci1"}}
			m.Conns["hci1"] = &Connection{Name: "hci1", Kind: "hci"}
		}
		f.with(lose)
		if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 409 || !strings.Contains(out["_raw"].(string), "no sign-in that hci1 takes") {
			t.Fatalf("a start that cannot work: %d %v", code, out["_raw"])
		}
		f.with(func(m *Manager) { // it began when all was well: a copy of db still runs
			m.Dests[db.Destination] = was
			now := time.Now()
			m.AppGroups["shop"].Cut = &GroupCut{Phase: "copies-before", Asked: now, By: "anna", Tiers: 2, Members: map[string]*GroupMember{
				"db": {Name: "db", Tier: 1, CopyAsked: &now}, "web": {Name: "web", Tier: 2, CopyAsked: &now, CaughtUp: true}}}
			m.Jobs["db"].State = "syncing"
		})
		f.with(lose) // the manager was started again
		f.until("a person is asked", func(m *Manager) bool {
			h := m.AppGroups["shop"].Cut.Hold
			return h != nil && h.Why == "sign-in" && h.Card == "hci1" && m.AppGroups["shop"].Cut.Phase == "copies-before"
		})
		f.with(func(m *Manager) {
			if m.Jobs["web"].State == "cutover" || m.Jobs["db"].State == "cutover" {
				t.Fatal("a final copy began that nothing can follow")
			}
			if late {
				m.AppGroups["shop"].Cut.Asked = m.now().Add(-groupCopiesBeforeMax - time.Minute)
			} else {
				m.Dests[db.Destination] = was
			}
		})
		if !late {
			f.with(func(m *Manager) { // its copy ends well
				j := m.Jobs["db"]
				p := j.Passes[len(j.Passes)-1]
				p.Start = time.Now()
				j.State, j.Passes = "synced", append(j.Passes, p)
			})
		}
		if late {
			f.until("it is given up", func(m *Manager) bool { c := m.AppGroups["shop"].Cut; return c.Phase == "not-started" && c.Hold == nil })
			f.with(func(m *Manager) {
				if why := m.AppGroups["shop"].Cut.Why; !strings.Contains(why, "wait for a sign-in") || !strings.Contains(why, "hci1") {
					t.Fatalf("why it did not start: %q", why)
				}
			})
			continue
		}
		f.until("it goes on by itself", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold == nil && m.Jobs["web"].State == "cutover" })
	}
}
