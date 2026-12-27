package manager

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// answersServices answers the question whether the services are stopped still as
// the agent on this machine would, with word (nil: not at all).
func (f *groupFix) answersServices(name string, word func() *ServicesHeld) (asked *int32) {
	asked = new(int32)
	over, done := make(chan struct{}), make(chan struct{})
	f.t.Cleanup(func() { close(over); <-done })
	go func() {
		defer close(done)
		for {
			select {
			case <-over:
				return
			case <-time.After(time.Millisecond):
			}
			id, stay := "", false
			f.with(func(*Manager) {
				n := f.m.Nodes["s-"+name]
				for i, c := range n.queue {
					if c.Cmd == CmdServicesLook {
						id, stay = c.Options["id"], c.Options["stay"] != ""
						n.queue = append(n.queue[:i:i], n.queue[i+1:]...)
						break
					}
				}
			})
			if id == "" {
				continue
			}
			atomic.AddInt32(asked, 1)
			if w := word(); w != nil {
				if w.Look = id; stay && w.Again+w.StayError == "" {
					w.Stage = ServicesStay
				}
				if err := f.m.report("s-"+name, "ss-"+name, &Report{Job: name, ServicesHeld: w}); err != nil {
					f.t.Error(err)
				}
			}
		}
	}()
	return asked
}

// svcCutover: the final copy of a machine runs, and the service is stopped on its
// source.
func svcCutover(t *testing.T, stop string, knows ...string) (*groupFix, *Job, *Node) {
	t.Helper()
	f := newGroupFix(t)
	j := f.add("db", "", 0, "keep", "windows", "")
	src := f.m.Nodes["s-db"]
	f.with(func(*Manager) {
		src.Knows = append([]string{KnowsServices}, knows...)
		j.Params = map[string]string{"stop_services": stop}
	})
	if err := f.m.Action("db", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	f.with(func(m *Manager) { m.servicesSaid(j, &ServicesReport{Stopped: []string{stop}}) })
	return f, j, src
}

// The word of a poll can be a minute old: the source is asked right before the new
// VM is started. An agent that does not know that they are to stay stopped with this
// question gets that as an order of its own, and its next poll says that it took it.
func TestTheSourceIsAskedRightBeforeTheNewVMIsStarted(t *testing.T) {
	defer func(d time.Duration) { svcLookWait = d }(svcLookWait)
	svcLookWait = 5 * time.Second
	held := func(again, lookError string) *ServicesHeld {
		return &ServicesHeld{Stage: ServicesCopied, Services: []string{"db"}, Again: again, LookError: lookError}
	}
	now, older, oldest := []string{KnowsServicesLook, KnowsServicesStay}, []string{KnowsServicesLook}, []string(nil)
	for _, c := range []struct {
		name    string
		knows   []string
		word    *ServicesHeld
		asked   int32
		started int
		says    string
	}{
		{"stopped still", now, held("", ""), 1, 1, ""},
		{"somebody started it", now, held("something on this machine started them again: db", ""), 1, 0, "run again on the source (something on this machine started them again: db)"},
		{"it cannot see that", now, held("", "access denied"), 1, 1, "could not see whether the services stopped for the final copy are stopped still (access denied)"},
		{"an older agent", older, held("", ""), 1, 1, ""},
		{"an older agent, and somebody started it", older, held("something on this machine started them again: db", ""), 1, 0, "run again on the source"},
		{"an older agent cannot see that", older, held("", "access denied"), 1, 1, "could not see whether"},
		{"an agent that cannot be asked", oldest, held("not asked", ""), 0, 1, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, j, src := svcCutover(t, "db", c.knows...)
			asked := f.answersServices("db", func() *ServicesHeld { return c.word })
			stop := func() {}
			if len(c.knows) < 2 {
				stop = f.takesTheKeep("db")
			}
			f.finish("db", "")
			stop()
			f.with(func(m *Manager) {
				if n := len(f.drv.did("start")); n != c.started || atomic.LoadInt32(asked) != c.asked || !loggedIn(j, c.says) || (j.State == "done") != (c.started > 0) || j.SvcUnsure != nil {
					t.Fatalf("started %d time(s), asked %d; %s %q\n%s", n, atomic.LoadInt32(asked), j.State, j.Detail, strings.Join(j.Log, "\n"))
				}
				if c.started == 0 && (j.FailedStep != "source.services" || j.CutSrc != "" || len(ordersOf(src, "start-services")) != 1) {
					t.Fatalf("it is in use again, with all its services: step %q, source %q, orders %+v", j.FailedStep, j.CutSrc, src.queue)
				}
			})
		})
	}
}

// The machine was restarted while its cutover waits for a person. A domain
// controller is never started from that copy, however often it is asked for; for
// another machine a person decides who was told.
func TestAPersonsWordAndACopyThatTheServicesWentPast(t *testing.T) {
	for stop, never := range map[string]bool{"NTDS": true, "db": false} {
		f, j, src := svcCutover(t, stop, KnowsServicesLook, KnowsServicesStay)
		f.drv.startErr["db"], f.drv.power["db"] = errors.New("no memory on the host"), "stopped"
		f.answersServices("db", func() *ServicesHeld { return &ServicesHeld{Services: []string{stop}} })
		f.finish("db", "")
		f.with(func(m *Manager) {
			m.servicesHeldSaid(src, &ServicesHeld{Job: "db", Services: []string{stop}, Stage: ServicesStay, Again: "this machine was restarted after the final copy"})
			if strings.Contains(j.Detail, "are still stopped") || !strings.Contains(j.Detail, servicesRunWords) || len(ordersOf(src, "start-services")) != 1 {
				t.Fatalf("%s: %q, orders %+v", stop, j.Detail, src.queue)
			}
			// They are all started on that order.
			m.servicesBackSaid(j, &ServicesReport{Back: true, Started: []string{stop}, Why: "the manager said that the cutover did not happen"})
		})
		f.drv.mu.Lock()
		delete(f.drv.startErr, "db")
		f.drv.mu.Unlock()
		for i := 1; i <= 3; i++ {
			err := f.m.Action("db", "boot", "")
			if i == 1 || never {
				if err == nil || !strings.Contains(err.Error(), "run again on the source (this machine was restarted after the final copy)") || strings.Contains(err.Error(), "cannot be started from this copy") != never || strings.Contains(err.Error(), "start it once more") == never {
					t.Fatalf("%s, try %d: %v", stop, i, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s, try %d: %v", stop, i, err)
			}
			break
		}
		if n := len(f.drv.did("start")); (n == 0) != never {
			t.Fatalf("%s: started %d time(s)", stop, n)
		}
	}
}

// given: a person's order, given again while the machine is busy with another step.
func (a *again) given(action string) (err error) {
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if err = a.m.Action("db", action, ""); err == nil || !isBusy(err) {
			break
		}
	}
	return err
}

// A person restarts the source in the minutes in which it was told to go off. It
// says so with its first poll and then goes off as told: the new VM is not started
// from the copy its services went past in between.
func TestAWordThatComesWhileTheSourceGoesOffIsHeard(t *testing.T) {
	for stop, never := range map[string]bool{"NTDS": true, "db.service": false} {
		a := newAgain(t, "linux")
		withServices(a)
		off := a.newVMOnlyAfterSource()
		a.with(func(*Manager) { a.j.Params["stop_services"] = stop })
		a.do("cutover", "")
		a.says(Report{Services: &ServicesReport{Stopped: []string{stop}}})
		go func() {
			for told := false; !told; time.Sleep(time.Millisecond) {
				a.with(func(m *Manager) {
					if told = len(ordersOf(a.src, "shutdown-source")) > 0; told {
						m.servicesHeldSaid(a.src, &ServicesHeld{Job: "db", Services: []string{stop}, Stage: ServicesCopied, Again: "this machine was restarted after the final copy"})
					}
				})
			}
			a.goesOffWhenTold(off)
		}()
		a.says(Report{Done: true, Result: goodFinal()})
		step := ""
		a.with(func(*Manager) { step = a.j.FailedStep })
		if st, d := a.state(); st != "failed" || step != "source.services" || !strings.Contains(d, "restarted after the final copy") || len(a.drv.did("start")) != 0 {
			t.Fatalf("%s: %s at %s: %q, started %v", stop, st, step, d, a.drv.did("start"))
		}
		for i := 0; i < 2; i++ {
			if err := a.given("boot"); (err != nil) != never && i == 0 {
				t.Fatalf("%s, on a person's word: %v", stop, err)
			}
		}
	}
}

// What the manager answers to a poll that says so depends on what became of the
// cutover. The new VM took over: they stay as they are. A new final copy is on its
// way: that one stops them again, and nothing is started in the middle of it.
func TestServicesThatRunAgainAreAnswered(t *testing.T) {
	for _, c := range []struct {
		name, order, says string
		set               func(m *Manager, j *Job)
	}{
		{"it waits for its group", "start-services", servicesRunWords, func(_ *Manager, j *Job) { j.State, j.GroupWait = "cutover", &GroupWait{} }},
		{"given up", "start-services", "", func(_ *Manager, j *Job) { j.State = "failed"; j.Passes[len(j.Passes)-1].GivenUp = true }},
		{"the new VM took over", CmdKeepServices, "the source is at work beside the new VM: this machine was restarted", func(_ *Manager, j *Job) { j.State = "done" }},
		{"its next final copy is ordered", "", "", func(_ *Manager, j *Job) {
			j.State, j.Passes = "cutover", append(j.Passes, Pass{Final: true, Start: time.Now()})
		}},
	} {
		f, j, src := svcCutover(t, "db")
		f.with(func(m *Manager) {
			src.queue, j.Passes[len(j.Passes)-1].OK = nil, true
			c.set(m, j)
			for i := 0; i < 2; i++ {
				m.servicesHeldSaid(src, &ServicesHeld{Job: "db", Services: []string{"db"}, Stage: ServicesCopied, Again: "this machine was restarted after the final copy"})
			}
			got := ""
			for _, o := range m.takeOrders(src, 1<<60) {
				got += o.Cmd
			}
			if got != c.order || c.says != "" && strings.Count(strings.Join(j.Log, "\n"), c.says) != 1 || c.order == "" && j.SrcSvcAgain != "" {
				t.Errorf("%s: ordered %q, again %q\n%s", c.name, got, j.SrcSvcAgain, strings.Join(j.Log, "\n"))
			}
		})
	}
}

// The sources of an application group are asked when all of it is ready, before the
// first one is told to go off: from then on there is no way back for the whole group.
func TestAGroupAsksItsSourcesBeforeTheyGoOff(t *testing.T) {
	for again, phase := range map[string]string{"": "done", "something on this machine started them again: db.service": "waiting held:member-failed"} {
		f := newGroupFix(t)
		db := f.add("db", "shop", 1, "keep", "linux", "")
		app := f.add("app", "shop", 2, "keep", "linux", "")
		f.with(func(m *Manager) {
			m.Nodes["s-db"].Knows = []string{KnowsServices, KnowsServicesLook, KnowsServicesStay}
		})
		told := false
		asked := f.answersServices("db", func() *ServicesHeld {
			f.with(func(m *Manager) {
				if c := m.AppGroups["shop"].Cut; c.Phase == "waiting" {
					told = told || app.GroupWait == nil || app.GroupWait.ToldSet || db.GroupWait.ToldSet
				}
			})
			return &ServicesHeld{Stage: ServicesCopied, Services: []string{"db.service"}, Again: again}
		})
		f.post("/api/app-groups/shop/cutover", "")
		f.with(func(m *Manager) { m.servicesSaid(db, &ServicesReport{Stopped: []string{"db.service"}}) })
		f.finish("db", "")
		f.finish("app", "")
		f.until("the group: "+phase, func(m *Manager) bool {
			c := m.AppGroups["shop"].Cut
			return c.Phase == "done" || c.Hold != nil
		})
		early := false
		f.with(func(*Manager) { early = told })
		if got := f.phase("shop"); got != phase || early || atomic.LoadInt32(asked) == 0 {
			t.Errorf("%q: the group is %s; asked %d time(s), a source was told before: %v", again, got, atomic.LoadInt32(asked), early)
		}
		if n := len(f.drv.did("start")); (n == 0) != (again != "") {
			t.Errorf("%q: %d started", again, n)
		}
	}
}

// The services ran again while the machine waited for its turn in the group. The group
// says "cut over again", and its "Try again" is not that: it does not start the
// new VM from the copy that they have gone past. Who wants that start all the same has
// it on the machine's page, and the group goes on.
func TestAGroupDoesNotTryACopyThatTheServicesWentPast(t *testing.T) {
	defer func(d time.Duration) { svcLookWait = d }(svcLookWait)
	svcLookWait = 20 * time.Millisecond // nobody answers there
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	f.with(func(m *Manager) {
		m.Nodes["s-app"].Knows = []string{KnowsServices, KnowsServicesLook, KnowsServicesStay}
	})
	f.answersServices("app", func() *ServicesHeld {
		return &ServicesHeld{Stage: ServicesCopied, Services: []string{"app.service"}}
	})
	f.drv.startErr["db"], f.drv.power["db"] = errors.New("no memory on the host"), "stopped"
	f.post("/api/app-groups/shop/cutover", "")
	f.with(func(m *Manager) { m.servicesSaid(app, &ServicesReport{Stopped: []string{"app.service"}}) })
	f.finish("db", "")
	f.finish("app", "")
	held := func(name string) func(*Manager) bool {
		return func(m *Manager) bool {
			h := m.AppGroups["shop"].Cut.Hold
			return h != nil && h.Name == name && h.Why == "start-failed"
		}
	}
	f.until("the first tier waits for a person", held("db"))
	f.with(func(m *Manager) {
		m.servicesBackSaid(app, &ServicesReport{Back: true, Started: []string{"app.service"}, Why: "the manager was not heard for 15m0s"})
	})
	f.drv.mu.Lock()
	delete(f.drv.startErr, "db")
	f.drv.mu.Unlock()
	if code, out := f.post("/api/app-groups/shop/retry", ""); code != 200 {
		t.Fatalf("the first tier: %d %v", code, out["_raw"])
	}
	f.drv.mu.Lock()
	delete(f.drv.power, "db") // it runs
	f.drv.mu.Unlock()
	f.until("the second tier waits for a person", held("app"))
	for i := 0; i < 3; i++ {
		if code, out := f.post("/api/app-groups/shop/retry", ""); code == 200 || !strings.Contains(fmt.Sprint(out["_raw"]), "on the machine's page") {
			t.Fatalf("try again, %d: %d %v; started: %v", i, code, out["_raw"], f.drv.did("start"))
		}
	}
	f.with(func(m *Manager) {
		if h := m.AppGroups["shop"].Cut.Hold; strings.Join(h.Choices, ",") != "start-good,give-up" || !strings.Contains(h.Text, "run again on its source (the manager was not heard for 15m0s)") || !strings.Contains(h.Text, "on the machine's page") {
			t.Fatalf("the hold: %+v", h)
		}
	})
	if err := f.m.Action("app", "boot", ""); err != nil {
		t.Fatal(err)
	}
	f.until("through", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })
	if got := strings.Join(f.drv.did("start"), ","); got != "db,app" {
		t.Fatalf("started: %s", got)
	}
}

// It is known before the new VM is switched to its own disk (the cutover waited for a
// person because an address answered): the new VM stays in the boot image, where the
// next final copy finds it.
func TestTheNewVMIsNotSwitchedForACopyTheServicesWentPast(t *testing.T) {
	f, j, src := svcCutover(t, "NTDS")
	f.with(func(m *Manager) {
		p := &j.Passes[len(j.Passes)-1]
		p.OK, p.Finalized = true, true
		m.servicesHeldSaid(src, &ServicesHeld{Job: "db", Services: []string{"NTDS"}, Stage: ServicesCopied, Again: "this machine was restarted after the final copy"})
		m.cutoverRest(j, p, src, 0)
		if j.State != "failed" || j.FailedStep != "source.services" || !strings.Contains(j.Detail, "It is a domain controller") || len(f.drv.calls) != 0 {
			t.Fatalf("%s at %s: %q; %v", j.State, j.FailedStep, j.Detail, f.drv.calls)
		}
	})
}

// ranAgain: the source says with a poll that it was restarted since the final copy.
func (a *again) ranAgain(m *Manager, stop string) {
	m.servicesHeldSaid(a.src, &ServicesHeld{Job: "db", Services: []string{stop}, Stage: ServicesCopied, Again: "this machine was restarted after the final copy"})
}

// A source that is restarted right after its final copy finds the order to go off
// when it is back, in the answer to the poll that says so. The new VM is not started
// from that copy: off as well, nobody would be served. The order is taken back.
func TestASourceThatIsInUseAgainIsNotSentOff(t *testing.T) {
	for _, stop := range []string{"NTDS", "db.service"} {
		a := newAgain(t, "linux")
		withServices(a)
		a.newVMOnlyAfterSource()
		AgentWordWait = 20 * time.Second // (newGroupFix puts it back)
		a.with(func(*Manager) {
			a.j.Params["stop_services"] = stop
			a.src.queue = nil
		})
		a.do("cutover", "")
		a.says(Report{Services: &ServicesReport{Stopped: []string{stop}}})
		orders := make(chan string)
		go func() {
			for told := false; !told; time.Sleep(time.Millisecond) {
				a.with(func(m *Manager) {
					if told = len(ordersOf(a.src, "shutdown-source")) > 0; told {
						at := time.Now().Add(-time.Minute)
						a.j.SrcNetShut, a.j.SrcNetKeep = &at, true     // it was to stay shut until then
						a.j.srcToldAt, a.src.LastSeen = at, time.Now() // its agent goes on reporting
						a.ranAgain(m, stop)
					}
				})
			}
			orders <- a.takes()
		}()
		began := time.Now()
		a.says(Report{Done: true, Result: goodFinal()})
		if got := <-orders; strings.Contains(got, "shutdown-source") {
			t.Errorf("%s: it is in use, and is told to go off: %s", stop, got)
		}
		a.until("the new VM is back in the boot image", func(*Manager) bool { return len(a.drv.did("reimage")) == 1 && a.j.busy == "" })
		a.with(func(m *Manager) {
			if a.j.State != "failed" || a.j.FailedStep != "source.services" || a.j.CutSrc != "" || cutoverHeld(a.j) || len(a.drv.did("start")) != 0 {
				t.Errorf("%s: %s at %s, source %q, waits %v, started %v", stop, a.j.State, a.j.FailedStep, a.j.CutSrc, cutoverHeld(a.j), a.drv.did("start"))
			}
			if stop != "NTDS" && !strings.Contains(a.j.Detail, "The source is the machine in use: cut over again") {
				t.Errorf("%s: %q", stop, a.j.Detail)
			}
			if m.netShutTick(); a.j.SrcNetShut != nil || len(ordersOf(a.src, "release-source")) != 1 {
				t.Errorf("%s: its network stays shut: %+v", stop, a.src.queue)
			}
		})
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("%s: a word that cannot come any more was waited for, %s", stop, took)
		}
	}
}

// It had taken the order already, and goes off. Then neither machine is at work: the
// cutover waits for a person, is told so, and gives the source back.
func TestASourceThatWentOffAfterItsServicesRanAgain(t *testing.T) {
	for _, stop := range []string{"NTDS", "db.service"} {
		for _, then := range []string{"stop", "boot"} {
			a := newAgain(t, "linux")
			withServices(a)
			off := a.newVMOnlyAfterSource()
			a.with(func(*Manager) { a.j.Params["stop_services"] = stop })
			a.do("cutover", "")
			a.says(Report{Services: &ServicesReport{Stopped: []string{stop}}})
			go func() {
				for told := false; !told; time.Sleep(time.Millisecond) {
					a.with(func(m *Manager) {
						if told = len(ordersOf(a.src, "shutdown-source")) > 0; told {
							a.src.queue, a.src.tookAt = nil, time.Now()
							a.ranAgain(m, stop)
							*off = true
							m.sourceOffEvent(a.j, &trace.Event{T: time.Now(), Step: "power.source-off", Role: "source", Ph: trace.PhOK, Pass: a.j.PassNo})
						}
					})
				}
			}()
			a.says(Report{Done: true, Result: goodFinal()})
			a.with(func(*Manager) {
				d := a.j.Detail
				if a.j.State != "failed" || a.j.FailedStep != "source.services" || !cutoverHeld(a.j) || len(a.drv.did("start")) != 0 {
					t.Errorf("%s: %s at %s, waits %v, started %v", stop, a.j.State, a.j.FailedStep, cutoverHeld(a.j), a.drv.did("start"))
				}
				if strings.Contains(d, "the machine in use") || !strings.Contains(d, "stays off while the cutover waits") || !strings.Contains(d, "restarted after the final copy") {
					t.Errorf("%s: both are off, and a person is told: %q", stop, d)
				}
			})
			err := a.m.Action("db", then, "")
			switch {
			case then == "stop":
				if err != nil {
					t.Errorf("%s: %v", stop, err)
				}
				a.until("the new VM is back in the boot image", func(*Manager) bool { return len(a.drv.did("reimage")) == 1 && a.j.busy == "" })
				if got := a.takes(); !strings.Contains(got, "start-source") {
					t.Errorf("%s: the source stays off: %q", stop, got)
				}
			case stop == "NTDS":
				if err == nil || len(a.drv.did("start")) != 0 {
					t.Errorf("a domain controller was started from that copy: %v", err)
				}
			case err != nil || len(a.drv.did("start")) != 1:
				t.Errorf("%s: a person had the new VM started all the same: %v", stop, err)
			}
		}
	}
}

// The services ran again before the source was told anything, and the new VM was
// switched to its own disk already. "Run the cutover again" works then: the new VM
// goes back to the boot image by itself, unless somebody works on it.
func TestTheNewVMGoesBackToTheImageWhenTheServicesRanAgain(t *testing.T) {
	for power, back := range map[string]int{"stopped": 1, "running": 0} {
		f, j, _ := svcCutover(t, "db", KnowsServicesLook)
		f.drv.power["db"] = power
		f.answersServices("db", func() *ServicesHeld {
			return &ServicesHeld{Stage: ServicesCopied, Services: []string{"db"}, Again: "something on this machine started them again: db"}
		})
		f.finish("db", "")
		f.until("it ended", func(*Manager) bool { return j.busy == "" && len(f.drv.did("reimage")) == back })
		f.with(func(*Manager) {
			if j.State != "failed" || j.FailedStep != "source.services" || len(f.drv.did("start")) != 0 {
				t.Fatalf("%s at %s, started %v", j.State, j.FailedStep, f.drv.did("start"))
			}
			if to := strings.Contains(j.Detail, "started from the boot image again"); to != (back > 0) || j.VM.OwnDisk == (back > 0) || j.GivenUpSwitched {
				t.Fatalf("%s: own disk %v: %q", power, j.VM.OwnDisk, j.Detail)
			}
		})
	}
}

// In an application group a source is told long before its own new VM starts. One that
// is in use again before it has fetched that order stays on, and the others do not wait
// for its word.
func TestAGroupKeepsASourceOnThatIsInUseAgain(t *testing.T) {
	f := newGroupFix(t)
	AgentWordWait = 20 * time.Second // (newGroupFix puts it back)
	db := f.add("db", "shop", 2, "shutdown", "linux", "")
	f.add("app", "shop", 1, "keep", "linux", "")
	f.drv.power["db"] = "stopped"
	f.with(func(m *Manager) { m.Nodes["s-db"].Knows = []string{KnowsServices} })
	f.post("/api/app-groups/shop/cutover", "")
	f.with(func(m *Manager) { m.servicesSaid(db, &ServicesReport{Stopped: []string{"db.service"}}) })
	f.finish("db", "")
	f.finish("app", "")
	f.until("the source of db is told", func(m *Manager) bool {
		src := m.Nodes["s-db"]
		if len(ordersOf(src, "shutdown-source")) == 0 {
			return false
		}
		m.servicesHeldSaid(src, &ServicesHeld{Job: "db", Services: []string{"db.service"}, Stage: ServicesCopied, Again: "this machine was restarted after the final copy"})
		return true
	})
	f.until("the group asks a person", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil && db.busy == "" })
	f.with(func(m *Manager) {
		h := m.AppGroups["shop"].Cut.Hold
		if h.Job != "db" || !strings.Contains(h.Text, "restarted after the final copy") || len(ordersOf(m.Nodes["s-db"], "shutdown-source")) != 0 || db.CutSrc != "" {
			t.Errorf("held for %q: %q; source %q, orders %+v", h.Job, h.Text, db.CutSrc, m.Nodes["s-db"].queue)
		}
	})
	if got := strings.Join(f.drv.did("start"), " "); got != "app" {
		t.Errorf("started: %q", got)
	}
}
