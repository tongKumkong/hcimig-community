package manager

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// newLost: a cutover whose final copy was given up, because its source was not
// heard for too long. The copy itself runs on there. platform "linux" and
// "windows": an agent on the machine; else a VM read through its platform and
// shut down for the copy. set: the rest of the machine, before its cutover.
func newLost(t *testing.T, platform string, set func(*again)) *again {
	t.Helper()
	a := newAgain(t, platform)
	inside := platform == "linux" || platform == "windows"
	a.with(func(*Manager) {
		if inside {
			a.src.VMRef, a.src.Knows = "", nil
			a.src.AgentFiles = &inventory.AgentFiles{OS: platform, InGuest: true, Program: "hcimig"}
		}
		if set != nil {
			set(a)
		}
	})
	a.do("cutover", "")
	if !inside {
		a.says(Report{SourceOff: true})
	}
	a.with(func(m *Manager) {
		a.src.queue = nil
		a.src.LastSeen = time.Now().Add(-m.silentAfter - time.Second)
	})
	a.m.schedulerTick()
	a.with(func(*Manager) {
		if a.j.State != "failed" || a.j.LostPass != a.j.PassNo || a.j.RetryAt == nil || !a.j.RetryFinal {
			t.Fatalf("the copy is not given up: %s %q, lost %d", a.j.State, a.j.Detail, a.j.LostPass)
		}
	})
	return a
}

// triesOver: nothing is tried again by itself any more.
func (a *again) triesOver() {
	a.with(func(*Manager) {
		a.j.RetryNo, a.j.RetryMax, a.j.RetryAt, a.j.RetryFinal = 0, 0, nil, false
		a.src.LastSeen = time.Now()
	})
}

// looksAre answers what the manager asks of the source's platform.
func (a *again) looksAre(on bool) (stop func()) {
	over, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-over:
				return
			case <-time.After(time.Millisecond):
			}
			id := ""
			a.with(func(*Manager) {
				for i, c := range a.src.queue {
					if c.Cmd == CmdSourceLook {
						id = c.Options["id"]
						a.src.queue = append(a.src.queue[:i:i], a.src.queue[i+1:]...)
						break
					}
				}
			})
			if id != "" {
				l := &SourceLook{ID: id, On: on, State: "poweredOff", Cards: true}
				if on {
					l.State, l.CardsOn = "poweredOn", []string{"4000"}
				}
				a.m.report("s-db", "ss-db", &Report{Job: "db", SourceLook: l})
			}
		}
	}()
	return func() { close(over); <-done }
}

func withServices(a *again) {
	a.src.Knows = []string{KnowsServices}
	a.j.Params = map[string]string{"stop_services": "db.service"}
}

// A final copy is given up because its source is not heard. When the source is
// heard again, that copy has ended well, but what was held still for the
// cutover is not any more. The new VM is not started from it: what was written
// since would be missing there.
func TestALateEndIsNotTakenOnceTheSourceWentOn(t *testing.T) {
	good := Report{Done: true, Result: goodFinal()}
	backSaid := &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "the manager was not heard for 15m0s"}
	for name, c := range map[string]struct {
		platform string
		set      func(*again)
		before   func(*again)
		end      Report
		again    bool // a new final copy is made by itself
	}{
		"the agent started the services, and says so first": {"linux", withServices, func(a *again) {
			if err := a.m.report("s-db", "ss-db", &Report{Job: "db", Services: backSaid}); err != nil {
				t.Fatal(err)
			}
		}, good, true},
		"the agent started the services, and says so with the end": {"linux", withServices, func(*again) {},
			Report{Done: true, Result: goodFinal(), Services: backSaid}, true},
		"the services were ordered back": {"linux", withServices, func(a *again) {
			a.triesOver()
			a.with(func(m *Manager) {
				if m.srcServicesTick(); len(ordersOf(a.src, "start-services")) != 1 {
					t.Fatalf("not ordered: %+v", a.src.queue)
				}
			})
		}, good, false},
		"the services were ordered back at its poll": {"linux", withServices, func(a *again) {
			a.triesOver()
			a.m.noteServicesHeld("s-db", "ss-db", &ServicesHeld{Job: "db", Services: []string{"db.service"}, Stage: ServicesCopied})
		}, good, false},
		"the source was started again": {"vmware", nil, func(a *again) {
			a.triesOver()
			a.with(func(*Manager) { a.src.runs = &NodeRuns{} }) // it has no copy any more
			if got := a.takes(); got != "start-source" {
				t.Fatalf("the source is not given back: %q", got)
			}
			a.with(func(m *Manager) {
				m.backSourceEvent(a.j, &trace.Event{T: time.Now(), Step: "power.source-on", Role: "source", Ph: trace.PhOK, Pass: a.j.PassNo})
			})
		}, good, false},
		"the kept pause ended": {"linux", func(a *again) {
			a.j.Freeze, a.j.Params = true, map[string]string{"pause_hold": "on"}
		}, func(*again) {}, good, true},
		"the network that was shut is open": {"windows", func(a *again) {
			a.src.Knows = []string{KnowsNetShut}
		}, func(*again) {}, good, true},
		"the source worked on for 40 minutes": {"linux", nil, func(a *again) {
			a.with(func(*Manager) { a.j.Passes[len(a.j.Passes)-1].Start = time.Now().Add(-45 * time.Minute) })
		}, Report{Done: true, Result: &transfer.SendResult{FinalizeOK: true, FinalizeLog: goodFinal().FinalizeLog, Duration: 300}}, true},
	} {
		a := newLost(t, c.platform, c.set)
		c.before(a)
		stop := a.looksAre(false)
		a.says(c.end)
		stop()
		a.with(func(m *Manager) {
			if len(a.drv.did("start"))+len(a.drv.did("switch")) != 0 || a.j.State != "failed" {
				t.Errorf("%s: the cutover goes on from that copy: %s %q, %v", name, a.j.State, a.j.Detail, a.drv.calls)
				return
			}
			if (a.j.RetryAt != nil) != c.again {
				t.Errorf("%s: tried again by itself %v, want %v: %q", name, a.j.RetryAt != nil, c.again, a.j.Detail)
			}
			if a.j.RetryAt == nil {
				return
			}
			past := time.Now().Add(-time.Second)
			a.src.LastSeen, a.j.RetryAt = time.Now(), &past
			m.runRetry(a.j)
			if l := ordersOf(a.src, "sync"); len(l) != 1 || !l[0].Final || l[0].Resume || a.j.State != "cutover" {
				t.Errorf("%s: no new final copy: %s %+v", name, a.j.State, a.src.queue)
			}
		})
	}
}

// Everything is held as it was: the cutover goes on from the copy, as it did.
func TestALateEndIsTakenWhileTheSourceIsHeld(t *testing.T) {
	good := Report{Done: true, Result: goodFinal()}
	for name, c := range map[string]struct {
		platform string
		set      func(*again)
		end      Report
	}{
		"it is to stay in use": {"linux", func(a *again) { a.j.setAfter("keep") }, good},
		"the services are stopped still": {"linux", func(a *again) {
			withServices(a)
			a.j.setAfter("keep")
			a.src.Knows = append(a.src.Knows, KnowsServicesLook, KnowsServicesStay)
		},
			Report{Done: true, Result: goodFinal(), Services: &ServicesReport{Stopped: []string{"db.service"}}}},
		"the source is off": {"vmware", nil, good},
	} {
		a := newLost(t, c.platform, c.set)
		a.answersServices("db", func() *ServicesHeld { return &ServicesHeld{Services: []string{"db.service"}} })
		stop := a.looksAre(false)
		a.says(c.end)
		stop()
		if st, d := a.state(); st != "done" || len(a.drv.did("start")) != 1 {
			t.Errorf("%s: %s %q", name, st, d)
		}
	}
	// Nothing held it, and it worked on for less than half an hour: as after a
	// final copy whose end is heard at once, the source is told to go off.
	a := newLost(t, "linux", nil)
	a.with(func(*Manager) { a.j.Passes[len(a.j.Passes)-1].Start = time.Now().Add(-20 * time.Minute) })
	a.says(good)
	if l := a.drv.did("switch"); len(l) != 1 {
		t.Errorf("a source that worked on for 20 minutes: %v", a.drv.calls)
	}
}

// away: the reader is not heard during the final copy, and not until every
// automatic try is spent.
func (a *again) away() {
	a.t.Helper()
	for i := 0; i < 10; i++ {
		a.with(func(*Manager) {
			a.src.LastSeen = time.Now().Add(-time.Hour)
			if a.j.RetryAt != nil {
				due := a.m.now().Add(-time.Second) // by the manager's clock, which a test may have stopped
				a.j.RetryAt = &due
			}
		})
		a.m.schedulerTick()
	}
	a.with(func(*Manager) {
		if a.j.State != "failed" || a.j.RetryAt != nil {
			a.t.Fatalf("the final copy is not given up: %s %q, a try at %v", a.j.State, a.j.Detail, a.j.RetryAt)
		}
	})
}

// takesIn: the first orders the reader finds while it polls for so long.
func (a *again) takesIn(clk *fakeClock, long time.Duration) (cmds string) {
	for ; long > 0 && cmds == ""; long -= 15 * time.Second {
		cmds = a.takes()
		clk.add(15 * time.Second)
	}
	return cmds
}

// The line to a source's reader is down for so long that every automatic try is spent
// and a person was told to start the source by hand if it is needed. The final copy
// ended well there meanwhile. Its reader says so within a minute after the line is
// back, and until that is heard it does not put the source back (endCopyStillRunning in
// cmd/hcimig). The cutover goes through with that copy when the platform says that the
// source is as the copy left it; else both machines would stay off.
func TestALateEndIsTakenAfterTheLastTry(t *testing.T) {
	for _, c := range []struct {
		after, back string
		said        Report
	}{
		{"shutdown", "start-source", Report{SourceOff: true, SourceDone: "off"}},
		{"disconnect", "reconnect-source", Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}, SourceDone: "net-off"}},
	} {
		for _, w := range []struct {
			when string
			on   bool   // what its platform answers
			want string // the state the machine is in then
			say  string
		}{
			{"at once", false, "done", ""},
			{"a minute later", false, "done", ""},
			{"a minute later, a reader of the release before", false, "done", ""},
			{"at once, and with it the first word on the source", false, "done", ""},
			{"after a person started the source", true, "failed", "the source was started after the final copy, not by hcimig"},
			{"after a person started the source, and with it the first word on it", true, "failed", "the source was started after the final copy, not by hcimig"},
			{"after a person cut over again, which the reader refuses", false, "done", ""},
			{"after the reader was told to put the source back, which it does not while it has this copy", false, "done", ""},
			{"after the reader refused that, and a person started the source, a reader of the release before", true, "failed", "the source was started after the final copy, not by hcimig"},
			{"after the reader put the source back", true, "failed", "again at"},
		} {
			t.Run(c.after+", "+w.when, func(t *testing.T) {
				a, old := newAgain(t, "vmware"), strings.Contains(w.when, "release before")
				clk := &fakeClock{t: time.Now()}
				a.with(func(m *Manager) {
					a.j.setAfter(c.after)
					m.now = clk.now
				})
				a.do("cutover", "")
				first := c.said
				if first.SourceDone = ""; !strings.Contains(w.when, "with it the first word") {
					a.says(first)
				}
				a.away()
				a.with(func(*Manager) {
					a.src.LastSeen = time.Now()
					if a.src.runs = (&NodeRuns{Job: "db", Pass: a.j.PassNo}); old {
						a.src.runs = nil
					}
				})
				if strings.HasPrefix(w.when, "a minute later") {
					if got := a.takesIn(clk, time.Minute); got != "" {
						t.Fatalf("its reader is told %q before it said how the copy ended", got)
					}
				} else if strings.HasPrefix(w.when, "after the reader") {
					if got := a.takesIn(clk, 20*time.Minute); got != c.back {
						t.Fatalf("the reader is told %q, want %q", got, c.back)
					}
					if w.on {
						said := &trace.Event{T: time.Now(), Step: "power.source-on", Role: "source", Ph: trace.PhOK, Pass: a.j.PassNo}
						if old {
							said.Ph, said.Err = trace.PhFail, "a final copy of it is still running here"
						}
						a.with(func(m *Manager) { m.backSourceEvent(a.j, said) })
					}
				} else if strings.HasPrefix(w.when, "after a person cut over") {
					a.do("cutover", "")
					a.says(Report{Done: true, Error: SourceBusy})
				}
				end := c.said
				if old {
					end = Report{} // it says that once
				}
				end.Done, end.Result = true, goodFinal()
				stop := a.looksAre(w.on)
				a.says(end)
				stop()
				st, d := a.state()
				if started := len(a.drv.did("start")) > 0; st != w.want || started != (w.want == "done") || !strings.Contains(d, w.say) || started && a.j.srcLooked == nil {
					t.Fatalf("%s %q; the new VM was started: %v, the source's platform was asked: %v", st, d, started, a.j.srcLooked != nil)
				}
			})
		}
	}
}

// The new VM of a copy that was given up and taken up again is not started
// before the source's platform was asked: a person who saw the copy as failed,
// and the source off, may have started it.
func TestTheSourceIsLookedAtBeforeALateEndGoesOn(t *testing.T) {
	a := newLost(t, "vmware", nil)
	stop := a.looksAre(true)
	a.says(Report{Done: true, Result: goodFinal()})
	stop()
	a.with(func(*Manager) {
		if h := a.j.SourceHold; len(a.drv.did("start")) != 0 || h == nil || h.Why != "ran" || !strings.Contains(a.j.Detail, "the source was started after the final copy, not by hcimig") {
			t.Fatalf("%s %q, hold %+v, %v", a.j.State, a.j.Detail, a.j.SourceHold, a.drv.calls)
		}
	})
}

// An answer to another order is no word that the copy runs on: nobody runs it,
// and the cutover would begin anew by itself.
func TestAnAnswerDoesNotTakeAGivenUpCopyUp(t *testing.T) {
	for name, r := range map[string]Report{
		"the services run again":          {Services: &ServicesReport{Back: true}},
		"what the source's platform says": {SourceLook: &SourceLook{ID: "x", On: true, State: "poweredOn"}},
	} {
		a := newLost(t, "linux", withServices)
		a.says(r)
		if st, d := a.state(); st != "failed" {
			t.Errorf("%s: %s %q", name, st, d)
		}
	}
}

// A person stops or pauses a cutover while its source is not heard. The final copy
// that ends there later does not start the new VM, and the source is told to end it
// when it is heard again. The same with a copy that is asked for: it waits for the source.
func TestACutoverThatWasStoppedWhileItsSourceWasAwayStaysStopped(t *testing.T) {
	for _, over := range []bool{false, true} { // the automatic tries are over
		for _, do := range []string{"stop", "stop-retry", "pause", "sync"} {
			a := newLost(t, "linux", func(a *again) { a.j.setAfter("keep") })
			if over {
				a.triesOver()
			}
			a.with(func(*Manager) { a.src.LastSeen = time.Now().Add(-time.Hour) })
			if err := a.m.Action("db", do, ""); err != nil { // a copy: it waits for the source
				t.Errorf("%s, tries over %v: %v", do, over, err)
			}
			a.with(func(*Manager) {
				a.src.LastSeen = time.Now()
				if l := ordersOf(a.src, "abort"); len(l) != 1 || l[0].Pass != a.j.PassNo {
					t.Errorf("%s, tries over %v: what the source is told of the copy: %+v", do, over, a.src.queue)
				}
			})
			a.says(Report{Done: true, Result: goodFinal()})
			if st, d := a.state(); st != "failed" || len(a.drv.did("start")) != 0 {
				t.Errorf("%s, tries over %v: the cutover goes on: %s %q", do, over, st, d)
			}
		}
	}
}

// A copy that a person asked for after the cutover's final copy was given up is
// refused, because the source is still at that one: the copy waits, and the
// cutover is not taken up in its place.
func TestACopyAfterAGivenUpFinalCopyIsNotTurnedIntoTheCutover(t *testing.T) {
	a := newLost(t, "linux", func(a *again) { a.j.setAfter("keep") })
	a.with(func(*Manager) { a.src.LastSeen = time.Now() })
	a.do("sync", "")
	a.says(Report{Done: true, Error: SourceBusy + ": that copy runs since 02:14:15 UTC (2m19s)"})
	a.with(func(*Manager) {
		if a.j.State == "cutover" || a.j.SourceWait == nil {
			t.Fatalf("%s %q", a.j.State, a.j.Detail)
		}
	})
}

// Another time is planned for a cutover whose final copy broke off or was given
// up: it is not tried again before that time, and the copy that ends late does
// not start the new VM.
func TestACutoverThatIsPutOffDoesNotGoOnBefore(t *testing.T) {
	plan := time.Now().Add(6 * time.Hour).Format(time.RFC3339)
	for _, lost := range []bool{true, false} {
		a := newAgain(t, "linux")
		if lost {
			a = newLost(t, "linux", func(a *again) { a.j.setAfter("keep") })
		} else {
			a.do("cutover", "")
			a.finish("db", "write tcp 192.0.2.4:51000->192.0.2.9:7443: broken pipe")
		}
		a.with(func(*Manager) {
			if a.j.RetryAt == nil || !a.j.RetryFinal {
				t.Fatalf("lost %v: not tried again: %q", lost, a.j.Detail)
			}
			a.src.LastSeen = time.Now()
		})
		// No plan to take back: the cutover is not put off, and that is said.
		if err := a.m.Action("db", "cutover-at", "off"); err == nil || !has(err, "the cutover has begun") {
			t.Errorf("lost %v: off: %v", lost, err)
		}
		a.with(func(*Manager) {
			if a.j.RetryAt == nil || lost && a.j.LostPass == 0 {
				t.Errorf("lost %v: \"no plan\" ended the cutover that runs", lost)
			}
		})
		a.do("cutover-at", plan)
		if lost {
			a.says(Report{Done: true, Result: goodFinal()})
		}
		a.with(func(*Manager) {
			if a.j.RetryAt != nil || a.j.State != "failed" || a.j.CutoverPlan == nil || len(a.drv.calls) != 0 {
				t.Errorf("lost %v: the cutover goes on before its time: retry %v, %s %q, %v", lost, a.j.RetryAt, a.j.State, a.j.Detail, a.drv.calls)
			}
		})
	}
}

// The cutover of an application group is given up while the source of one
// machine is not heard: the final copy that ends there later starts nothing.
func TestALateEndAfterItsGroupGaveUp(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	f.add("web", "shop", 1, "keep", "linux", "")
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	f.until("the final copies", func(m *Manager) bool { return db.State == "cutover" && m.Jobs["web"].State == "cutover" })
	f.finish("web", "")
	f.with(func(m *Manager) { m.Nodes["s-db"].LastSeen = time.Now().Add(-m.silentAfter - time.Second) })
	f.m.schedulerTick()
	f.with(func(*Manager) {
		if db.State != "failed" || db.LostPass != db.PassNo {
			t.Fatalf("the copy is not given up: %s %q", db.State, db.Detail)
		}
	})
	if code, out := f.post("/api/app-groups/shop/give-up", ""); code != 200 {
		t.Fatalf("give-up: %d %v", code, out["_raw"])
	}
	f.until("given up", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
	if err := f.m.report("s-db", "ss-db", &Report{Job: "db", Pass: db.PassNo, Done: true, Result: goodFinal()}); err != nil {
		t.Fatal(err)
	}
	f.with(func(*Manager) {
		if db.State != "failed" || len(f.drv.did("start")) != 0 {
			t.Fatalf("the cutover goes on: %s %q, %v", db.State, db.Detail, f.drv.calls)
		}
	})
}

// A cutover that waits needs a new final copy, because hcimig itself had put the
// source back, and that copy cannot start: the new VM is on its own disk. The
// machine goes on saying that it waits, and why nothing starts.
func TestARefusedNewFinalCopyKeepsTheHold(t *testing.T) {
	c := newGiveUpCase(t)
	j, _, _ := c.held("db", "shutdown", func(j *Job) { j.SrcOffFinal = "off" })
	err := c.m.Action("db", "boot", "")
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "the source was started again after the final copy") || !strings.Contains(err.Error(), restartFirst) {
		t.Errorf("the answer: %v", err)
	}
	if !cutoverHeld(j) || j.HookHold == nil {
		t.Errorf("nobody is asked any more: %s %q", j.State, j.Detail)
	}
}

// startedAnew: the manager stops, and is started again with what it had written down.
func (a *again) startedAnew() {
	a.t.Helper()
	a.m.Flush()
	a.m.Close()
	data := filepath.Join(a.dir, "data")
	liveManagers.Delete(data)
	m, err := New(Config{DataDir: data, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(a.dir, "dist"), LogOut: io.Discard})
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(m.Close)
	a.m = m
	a.with(func(m *Manager) {
		a.j, a.src, a.rcv = m.Jobs["db"], m.Nodes["s-db"], m.Nodes["r-db"]
		a.src.LastSeen, a.rcv.LastSeen, m.upSince = time.Now(), time.Now(), time.Now().Add(-time.Hour)
	})
}

// The source could not be shut down before the final copy, which read it at work, and
// the line to its reader is down until every try is spent: the manager takes it as off.
// Then the end of that copy is heard, by the same manager or by one that was started
// anew meanwhile. Whether the reader says that nobody knows of the source, or is of the
// release before and says nothing, the source goes off before the new VM starts.
func TestALateEndOfACopyThatReadASourceAtWork(t *testing.T) {
	for _, anew := range []bool{false, true} {
		for _, done := range []string{"unsure", ""} {
			a := newAgain(t, "vmware")
			off := a.newVMOnlyAfterSource()
			a.do("cutover", "")
			a.away()
			if st, d := a.state(); !strings.Contains(d, srcBackMayWait) {
				t.Fatalf("not the case that is meant: %s %q", st, d)
			}
			if anew {
				a.startedAnew()
			}
			go a.goesOffWhenTold(off)
			a.says(Report{Done: true, Result: goodFinal(), SourceDone: done})
			if st, d := a.state(); st != "done" || !*off || len(a.drv.did("start")) != 1 {
				t.Errorf("a manager started anew: %v, the reader's word %q: %s %q; the source was told to go off: %v", anew, done, st, d, *off)
			}
		}
	}
}
