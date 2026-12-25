package manager

import (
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
	if last(web).MomentWait || !last(app).MomentWait || !last(db).MomentWait || gos(app)+gos(db) != 0 {
		t.Fatal("only the tier in front takes its moment at once")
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
