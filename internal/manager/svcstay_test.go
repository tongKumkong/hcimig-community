package manager

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// polls: the agent on the source says with a poll how far its record is.
func (f *groupFix) polls(name, stage, again string) {
	f.t.Helper()
	f.with(func(m *Manager) {
		n, j := m.Nodes["s-"+name], m.Jobs[name]
		n.LastSeen = m.now()
		h := &ServicesHeld{Job: name, Services: []string{"db"}, Stage: stage, Again: again}
		if j != nil {
			h.Services = j.SrcSvcStopped
		}
		m.servicesHeldSaid(n, h)
	})
}

// waitsForServices: a cutover whose source was not heard any more from the end of its
// final copy on, with stop stopped there.
func waitsForServices(t *testing.T, stop string) (f *groupFix, j *Job, src *Node) {
	t.Helper()
	was := svcLookWait
	t.Cleanup(func() { svcLookWait = was })
	svcLookWait = 20 * time.Millisecond
	f, j, src = svcCutover(t, stop, KnowsServicesLook, KnowsServicesStay)
	f.finish("db", "")
	f.with(func(*Manager) {
		if h := j.SourceHold; j.State != "failed" || h == nil || h.Why != holdServices || h.ServicesBack == nil || len(f.drv.did("start")) != 0 || len(ordersOf(src, CmdKeepServices)) != 0 {
			t.Fatalf("the new VM has to wait: %s %q, %+v; started %v; orders %+v", j.State, j.Detail, h, f.drv.did("start"), src.queue)
		}
		at := src.LastSeen
		if end, _ := finalCopyEnd(j); end.After(at) {
			at = end
		}
		if back := *j.SourceHold.ServicesBack; !back.Equal(at.Add(servicesAlone).UTC()) || !strings.Contains(j.Detail, "Its agent starts them again at "+clockAt(back)+" unless it reaches this manager before") || !strings.Contains(j.Detail, stop) {
			t.Fatalf("the line does not say what happens, and when (%s): %q", back, j.Detail)
		}
	})
	return f, j, src
}

func (f *groupFix) ends(j *Job, state string) {
	f.t.Helper()
	f.until("the cutover is "+state, func(*Manager) bool { return j.State == state && j.busy == "" })
}

// The lab, 2026-12-25: the source lost its way to the manager one second after the
// final copy. The new VM was started all the same, and after 15 minutes the source would
// have started its databases beside it. The cutover waits for its word instead, and goes
// on by itself with that.
func TestTheNewVMWaitsUntilItsSourceKeepsTheServicesStopped(t *testing.T) {
	f, j, src := waitsForServices(t, "db")
	f.polls("db", ServicesCopied, "") // it is heard again: it is asked once more
	id := ""
	f.with(func(*Manager) {
		if o := ordersOf(src, CmdServicesLook); len(o) > 0 && o[len(o)-1].Options["stay"] == "1" && j.State == "failed" && len(f.drv.did("start")) == 0 {
			id = o[len(o)-1].Options["id"]
		}
	})
	if id == "" {
		t.Fatalf("not asked again: %+v", src.queue)
	}
	if err := f.m.report("s-db", "ss-db", &Report{Job: "db", ServicesHeld: &ServicesHeld{Services: []string{"db"}, Stage: ServicesCopied, Look: id, LookError: "the disk is full"}}); err != nil {
		t.Fatal(err)
	}
	f.with(func(*Manager) {
		if j.SourceHold == nil || !strings.Contains(j.Detail, "it says: the disk is full") || len(f.drv.did("start")) != 0 {
			t.Fatalf("what it said is no confirmation: %q", j.Detail)
		}
	})
	f.polls("db", ServicesStay, "")
	f.ends(j, "done")
	f.with(func(*Manager) {
		if len(f.drv.did("start")) != 1 || j.SourceHold != nil || j.SvcUnsure != nil || j.Check.row(rowServices) != nil || len(ordersOf(src, CmdKeepServices)) != 1 || !loggedIn(j, "The new VM that waited for this is started") {
			t.Fatalf("started %v, hold %+v, unsure %+v, orders %+v\n%s", f.drv.did("start"), j.SourceHold, j.SvcUnsure, src.queue, strings.Join(j.Log, "\n"))
		}
	})
}

// A person starts it on their word, with one click. That nobody knows what the source
// does stays on the machine until the source has said it.
func TestAPersonStartsTheNewVMWithoutTheSourcesWord(t *testing.T) {
	for _, c := range []struct{ name, stage, again, state, text string }{
		{"it keeps them stopped after all", ServicesKept, "", rowChecked, "it confirmed that at"},
		{"it had started them", ServicesCopied, "the manager was not heard for 15m0s", rowLook, "at work beside the new VM: the manager was not heard for 15m0s"},
	} {
		f, j, _ := waitsForServices(t, "db")
		if err := f.m.Action("db", "boot", ""); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		f.with(func(m *Manager) {
			r := j.Check.row(rowServices)
			if j.State != "done" || len(f.drv.did("start")) != 1 || r == nil || r.State != rowLook || !strings.Contains(r.Text, "beside the new VM, unless it hears this manager before") || j.Check.State != checkLook || !loggedIn(j, "a person started the new VM although the source had not confirmed") {
				t.Fatalf("%s: %s, %+v, %+v\n%s", c.name, j.State, j.Check, r, strings.Join(j.Log, "\n"))
			}
		})
		f.polls("db", ServicesCopied, "") // it is heard again, and does not know yet
		f.with(func(*Manager) {
			if r := j.Check.row(rowServices); r.State != rowLook {
				t.Fatalf("%s: the warning is gone before the source knows: %+v", c.name, r)
			}
		})
		f.polls("db", c.stage, c.again)
		f.with(func(*Manager) {
			if r := j.Check.row(rowServices); r.State != c.state || !strings.Contains(r.Text, c.text) {
				t.Fatalf("%s: %+v", c.name, r)
			}
		})
	}
}

// A domain controller is not started on a person's word, but it is no dead end: it
// starts with the source's word, and one that a person started on the platform is taken.
func TestADomainControllerWaitsForItsSourcesWord(t *testing.T) {
	for _, onPlatform := range []bool{false, true} {
		f, j, _ := waitsForServices(t, "NTDS")
		for i := 0; i < 3; i++ {
			if err := f.m.Action("db", "boot", ""); err == nil || !strings.Contains(err.Error(), "cannot be started by hand here") || len(f.drv.did("start")) != 0 {
				t.Fatalf("try %d: %v; started %v", i, err, f.drv.did("start"))
			}
		}
		if onPlatform {
			f.drv.mu.Lock()
			f.drv.power["db"] = "running"
			f.drv.mu.Unlock()
			if err := f.m.Action("db", "boot", ""); err != nil {
				t.Fatal(err)
			}
		} else {
			f.polls("db", ServicesStay, "")
		}
		f.ends(j, "done")
		if n := len(f.drv.did("start")); (n == 0) != onPlatform {
			t.Fatalf("on the platform %v: started %d time(s)", onPlatform, n)
		}
	}
}

// While it waits the source starts them (it was alone for too long, or was restarted).
// That ends the wait: the source is the machine in use, and the new VM is put back for
// the next copy.
func TestTheWaitEndsWhenTheServicesRunAgain(t *testing.T) {
	for name, say := range map[string]func(*groupFix, *Job){
		"with a poll": func(f *groupFix, _ *Job) {
			f.polls("db", ServicesCopied, "this machine was restarted after the final copy")
		},
		"it started them": func(f *groupFix, j *Job) {
			f.with(func(m *Manager) {
				m.servicesBackSaid(j, &ServicesReport{Back: true, Started: []string{"db"}, Why: "the manager was not heard for 15m0s"})
			})
		},
		"it was started anew before it could say so, and its polls say nothing of them": func(f *groupFix, j *Job) {
			f.answersServices("db", func() *ServicesHeld {
				return &ServicesHeld{Stage: ServicesCopied, Again: "hcimig there has no record any more that they are stopped"}
			})
			f.until("the source is asked", func(m *Manager) bool {
				m.Nodes["s-db"].LastSeen = m.now()
				m.srcServicesTick()
				return j.SourceHold == nil
			})
		},
	} {
		f, j, _ := waitsForServices(t, "db")
		say(f, j)
		f.with(func(*Manager) {
			if j.State != "failed" || j.SourceHold != nil || j.FailedStep != "source.services" || !strings.Contains(j.Detail, "run again on the source") || len(f.drv.did("start")) != 0 {
				t.Fatalf("%s: %s at %s, %+v: %q", name, j.State, j.FailedStep, j.SourceHold, j.Detail)
			}
		})
		f.until(name+": the new VM is back on the boot image", func(m *Manager) bool {
			m.imageAgainTick()
			return len(f.drv.did("reimage")) == 1 && !j.VM.OwnDisk && !j.GivenUpSwitched && j.busy == ""
		})
	}
}

// The source has confirmed, and then the new VM does not start: a source that does not
// start them by itself any more is told to when the cutover is given up, until it did.
func TestServicesThatStayStoppedComeBackWhenTheCutoverIsGivenUp(t *testing.T) {
	for _, stage := range []string{ServicesStay, ServicesKept} { // Kept: an agent that does not know the question
		f, j, src := svcCutover(t, "db", map[bool][]string{true: {KnowsServicesLook, KnowsServicesStay}}[stage == ServicesStay]...)
		f.drv.startErr["db"] = errors.New("no memory on the host")
		stop := f.keepsServices("db", stage)
		f.finish("db", "")
		stop()
		f.with(func(m *Manager) {
			if j.State != "failed" || j.StartRefused == "" || j.SrcSvcStay != svcStaySaid {
				t.Fatalf("%s: %s %q, %q", stage, j.State, j.Detail, j.SrcSvcStay)
			}
			src.queue = nil
		})
		f.polls("db", stage, "")
		f.with(func(*Manager) {
			if len(src.queue) != 0 {
				t.Fatalf("%s: ordered while the cutover waits: %+v", stage, src.queue)
			}
		})
		if err := f.m.Action("db", "stop", ""); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			f.until(stage+": it is told to start them", func(m *Manager) bool {
				m.servicesHeldSaid(src, &ServicesHeld{Job: "db", Services: []string{"db"}, Stage: stage})
				return len(ordersOf(src, "start-services")) > 0
			})
			f.with(func(m *Manager) {
				src.queue, src.given = nil, nil // the order is lost
				src.svcOrder.at, j.srcSvcAsked.at = m.now().Add(-time.Hour), m.now().Add(-time.Hour)
			})
		}
	}
}

// keepsServices is the agent on the source from the question on: it says stage, with
// its answer or, when it does not know the question, with its next poll.
func (f *groupFix) keepsServices(name, stage string) (stop func()) {
	if stage == ServicesKept {
		return f.takesTheKeep(name)
	}
	f.answersServices(name, func() *ServicesHeld { return &ServicesHeld{Services: []string{"db"}} })
	return func() {}
}

// takesTheKeep is an older agent on the source: it carries out the order to keep them
// stopped, and says so with its next poll.
func (f *groupFix) takesTheKeep(name string) (stop func()) {
	over, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-over:
				return
			case <-time.After(time.Millisecond):
			}
			told := false
			f.with(func(*Manager) {
				n := f.m.Nodes["s-"+name]
				for i, c := range n.queue {
					if told = c.Cmd == CmdKeepServices; told {
						n.queue = append(n.queue[:i:i], n.queue[i+1:]...)
						break
					}
				}
			})
			if told {
				f.polls(name, ServicesKept, "")
			}
		}
	}()
	return func() { close(over); <-done }
}

// The manager is stopped between the source's word and the order to start the new VM.
// The next one goes on with nothing by itself: a person cuts over again, and the source,
// which would wait for ever, is told to start them.
func TestARestartBetweenTheWordAndTheStart(t *testing.T) {
	f, j, _ := svcCutover(t, "db", KnowsServicesLook, KnowsServicesStay)
	data := filepath.Join(t.TempDir(), "data")
	f.with(func(m *Manager) {
		p := &j.Passes[len(j.Passes)-1]
		p.OK, p.Finalized, j.SrcSvcStay = true, true, svcStaySaid
	})
	if err := f.m.Flush(); err != nil {
		t.Fatal(err)
	}
	copyTree(t, f.m.cfg.DataDir, data)
	m, err := New(Config{DataDir: data, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(f.dir, "dist"), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.mu.Lock()
	defer m.mu.Unlock()
	j, src := m.Jobs["db"], m.Nodes["s-db"]
	src.LastSeen = time.Now()
	m.servicesHeldSaid(src, &ServicesHeld{Job: "db", Services: []string{"db"}, Stage: ServicesStay})
	if j.State != "failed" || !strings.Contains(j.Detail, "the manager restarted during the final copy") || len(ordersOf(src, "start-services")) != 1 || len(f.drv.did("start")) != 0 {
		t.Fatalf("%s %q; orders %+v; started %v", j.State, j.Detail, src.queue, f.drv.did("start"))
	}
	// One that has forgotten the migration cannot know whether its new VM took over.
	src.queue, src.svcOrder = nil, svcOrder{}
	delete(m.Jobs, "db")
	m.servicesHeldSaid(src, &ServicesHeld{Job: "db", Services: []string{"db"}, Stage: ServicesStay})
	if len(src.queue) != 0 {
		t.Fatalf("ordered for a migration that is not known: %+v", src.queue)
	}
}

// The manager is stopped while the cutover waits. The next one waits on, says the same,
// and goes on by itself with the source's word.
func TestTheWaitForTheServicesOutlivesTheManager(t *testing.T) {
	f, j, _ := waitsForServices(t, "db")
	line := ""
	f.with(func(m *Manager) {
		if line = j.Detail; jobCause(j, m.Nodes["s-db"], m.Dests["g"], "failed", m.rowContext()) != "failed:"+stepSvcStay || !strings.Contains(causeText("failed:"+stepSvcStay), "has not confirmed") {
			t.Fatal("the list does not say what it waits for")
		}
	})
	if err := f.m.Flush(); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(t.TempDir(), "data")
	copyTree(t, f.m.cfg.DataDir, data)
	m, err := New(Config{DataDir: data, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(f.dir, "dist"), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	f.m = m
	f.with(func(*Manager) {
		if j = m.Jobs["db"]; j.State != "failed" || j.SourceHold == nil || j.Detail != line {
			t.Fatalf("%s %q, %+v", j.State, j.Detail, j.SourceHold)
		}
	})
	f.answersServices("db", func() *ServicesHeld { return &ServicesHeld{Services: []string{"db"}} })
	f.polls("db", ServicesCopied, "")
	f.ends(j, "done")
	if n := len(f.drv.did("start")); n != 1 {
		t.Fatalf("started %d time(s)", n)
	}
}

// In an application group the machines after it wait too, and the group goes on by
// itself with the source's word.
func TestAGroupWaitsForAMemberWhoseServicesMayStartAgain(t *testing.T) {
	defer func(d time.Duration) { svcLookWait = d }(svcLookWait)
	svcLookWait = 20 * time.Millisecond
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	f.add("app", "shop", 2, "keep", "linux", "")
	f.with(func(m *Manager) {
		m.Nodes["s-db"].Knows = []string{KnowsServices, KnowsServicesLook, KnowsServicesStay}
	})
	f.post("/api/app-groups/shop/cutover", "")
	f.with(func(m *Manager) { m.servicesSaid(db, &ServicesReport{Stopped: []string{"db"}}) })
	f.finish("db", "")
	f.finish("app", "")
	f.until("the group waits", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil })
	f.with(func(m *Manager) {
		if h := m.AppGroups["shop"].Cut.Hold; db.SourceHold == nil || db.SourceHold.Why != holdServices || !strings.Contains(h.Text, "has not confirmed that the services stopped on it stay stopped") || len(f.drv.did("start")) != 0 {
			t.Fatalf("%+v; db: %s %q", h, db.State, db.Detail)
		}
	})
	if code, out := f.post("/api/app-groups/shop/retry", ""); code != 400 || !strings.Contains(out["_raw"].(string), "when its source has confirmed that the services stopped on it stay stopped") {
		t.Fatalf("try again: %d %v", code, out["_raw"])
	}
	f.polls("db", ServicesStay, "")
	f.until("the group is over", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })
	if n := len(f.drv.did("start")); n != 2 {
		t.Fatalf("started %d", n)
	}
}

// The services run again while the group waits for that word: nothing starts by itself
// any more, and the group says so.
func TestAGroupThatWaitedForTheWordSaysThatTheServicesRunAgain(t *testing.T) {
	defer func(d time.Duration) { svcLookWait = d }(svcLookWait)
	svcLookWait = 20 * time.Millisecond
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	f.add("app", "shop", 2, "keep", "linux", "")
	f.with(func(m *Manager) {
		m.Nodes["s-db"].Knows = []string{KnowsServices, KnowsServicesLook, KnowsServicesStay}
	})
	f.post("/api/app-groups/shop/cutover", "")
	f.with(func(m *Manager) { m.servicesSaid(db, &ServicesReport{Stopped: []string{"db"}}) })
	f.finish("db", "")
	f.finish("app", "")
	f.until("the group waits", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil })
	f.with(func(m *Manager) {
		m.servicesBackSaid(db, &ServicesReport{Back: true, Started: []string{"db"}, Why: "the manager was not heard for 15m0s"})
	})
	f.until("the group says it", func(m *Manager) bool {
		h := m.AppGroups["shop"].Cut.Hold
		return h != nil && h.Why == "start-failed" && strings.Contains(h.Text, "run again on its source (the manager was not heard for 15m0s)") && strings.Join(h.Choices, ",") == "start-good,give-up"
	})
	f.with(func(*Manager) {
		if len(f.drv.did("start")) != 0 || db.SourceHold != nil {
			t.Fatalf("db: %s %q; started %v", db.State, db.Detail, f.drv.did("start"))
		}
	})
}

// The source was to be shut down, and the order never reached it. Its new VM goes to a
// network that does not meet the source's, where nothing is held back: the source would
// have started its services again beside it.
func TestASourceThatNeverFetchedTheOrderToGoOffKeepsTheNewVMWaiting(t *testing.T) {
	for _, c := range []struct {
		name, stopped, stay string
		held                bool
	}{
		{"its services were stopped", "db.service", "", true},
		{"it has confirmed that they stay stopped", "db.service", svcStaySaid, false},
		{"no service was stopped", "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			setDial(t, answering("accepted"))
			r := newGoneRig(t, "linux", func(j *Job, src *Node) {
				src.Knows, j.SrcSvcStay = []string{KnowsServices}, c.stay
				if c.stopped != "" {
					j.SrcServices, j.SrcSvcStopped, j.SrcSvcHeard = []string{c.stopped}, []string{c.stopped}, true
				}
			})
			r.cut("clear")
			if !c.held {
				r.ended()
				r.want("done", "switch; start", "do not meet")
				return
			}
			r.held("silent")
			r.see(func() {
				if h := r.j.SourceHold; !h.Untaken || h.ServicesBack == nil || !strings.Contains(r.j.Detail, "the two must not be in use at once: it starts the services again that were stopped for the final copy (db.service) at ") ||
					!strings.Contains(r.j.Detail, " unless it reaches this manager before. Check the source") || strings.Contains(strings.Join(r.j.Log, "\n"), "on the network with one address") {
					t.Fatalf("%+v %q\n%s", h, r.j.Detail, strings.Join(r.j.Log, "\n"))
				}
			})
		})
	}
}

// One that took the order to go off has removed hcimig first, and its record of them
// with it: nobody starts them by itself there any more, and nothing says that somebody
// will. A person hears that the source is not known to be off.
func TestASourceThatTookTheOrderToGoOffDoesNotStartItsServicesAgain(t *testing.T) {
	setDial(t, answering("accepted"))
	stopped := func(j *Job, src *Node) {
		src.Knows = []string{KnowsServices}
		j.SrcServices, j.SrcSvcStopped, j.SrcSvcHeard = []string{"db.service"}, []string{"db.service"}, true
	}
	r := newGoneRig(t, "linux", stopped)
	r.cut("source")
	r.fetches()
	r.says(false, 0)
	h := r.held("failed", "!starts the services again")
	r.see(func() {
		if h.ServicesBack != nil || strings.Contains(r.j.Detail, "starts the services again") {
			t.Fatalf("%+v %q", h, r.j.Detail)
		}
	})
	// Where the two networks do not meet its new VM is started.
	r = newGoneRig(t, "linux", stopped)
	r.cut("clear")
	r.fetches()
	r.ended()
	r.want("done", "switch; start", "did not say that it is off. The new VM was started all the same", "!its agent starts them again")
	if row := r.row(rowServices); row.State != "" {
		t.Fatalf("%+v", row)
	}
	// On a person's word before the source has fetched the order it is at work somewhere.
	r = newGoneRig(t, "linux", stopped)
	r.cut("clear")
	r.held("silent")
	if err := r.m.Action("j", "boot", ""); err != nil {
		t.Fatal(err)
	}
	r.wait("started", func() bool { return r.j.State == "done" })
	if row := r.row(rowServices); row.State != rowLook {
		t.Fatalf("%+v", row)
	}
}
