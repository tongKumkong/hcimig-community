package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// badSwitch is a destination that does not switch the new VM to its own disk
// while why is set.
type badSwitch struct {
	*lookDriver
	why error
}

func (d *badSwitch) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	if d.why != nil {
		return d.why
	}
	return d.lookDriver.BootDisk(vm, o)
}

// switchFails: from now on the platform does not switch the new VM to its own disk.
func (a *again) switchFails() *badSwitch {
	a.t.Helper()
	var d dest.Driver
	var err error
	a.with(func(m *Manager) { d, err = m.driverFor(a.j) })
	if err != nil {
		a.t.Fatal(err)
	}
	drv := &badSwitch{d.(*lookDriver), errors.New("not enough memory on any node")}
	dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
	return drv
}

// notSwitched: a cutover of a machine that its own agent copies, whose new VM the
// platform did not switch to its own disk after a good final copy. The platform is
// well again. set: the rest of the machine, before its cutover.
func notSwitched(t *testing.T, platform string, set func(*again)) (a *again, off *bool) {
	t.Helper()
	a = newAgain(t, platform)
	off = a.newVMOnlyAfterSource()
	drv := a.switchFails()
	a.with(func(*Manager) {
		a.src.VMRef, a.src.Knows = "", nil
		if set != nil {
			set(a)
		}
	})
	a.do("cutover", "")
	a.takes()
	a.says(Report{Done: true, Result: goodFinal()})
	if st, d := a.state(); st != "failed" || a.j.FailedStep != "boot.switch-to-disk" || !strings.Contains(d, "not enough memory") {
		t.Fatalf("not the case that is meant: %s %q", st, d)
	}
	a.takes()
	drv.why = nil
	return a, off
}

// The new VM could not be switched to its own disk, and a person has it tried again
// ("Boot from own disk"). The cutover goes on with all that was left of it: the
// source, which worked on, goes off as chosen before the new VM starts.
func TestASwitchThatIsTriedAgainTakesTheSourceOff(t *testing.T) {
	for _, after := range []string{"shutdown", "disconnect"} {
		t.Run(after, func(t *testing.T) {
			a, off := notSwitched(t, "linux", func(a *again) { a.j.setAfter(after) })
			go a.goesOffWhenTold(off)
			a.do("boot", "")
			if st, d := a.state(); st != "done" || !*off || len(a.drv.did("start")) != 1 {
				t.Fatalf("%s %q; the source went off: %v; started: %v", st, d, *off, a.drv.did("start"))
			}
		})
	}
	a, off := notSwitched(t, "linux", func(a *again) { a.j.setAfter("keep") })
	*off = true // it may work on beside the new VM
	a.do("boot", "")
	if st, d := a.state(); st != "done" || len(a.drv.did("start")) != 1 || strings.Contains(a.takes(), "source") {
		t.Fatalf("left alone: %s %q", st, d)
	}
}

// What the source has written since the final copy would be missing on the new VM:
// its services run again, its network was opened again, or it has worked on for long.
// A person hears that first, and the new VM starts from that copy when it is asked
// for once more.
func TestASwitchThatIsTriedAgainAfterTheSourceWentOn(t *testing.T) {
	for _, c := range []struct {
		name, platform, says string
		set, then            func(*again)
	}{
		{"it worked on for 40 minutes", "linux", "worked on for 40 min", nil, func(a *again) {
			p := &a.j.Passes[len(a.j.Passes)-1]
			p.Start, a.j.FinalMoment, a.j.FinalLetGo = p.Start.Add(-40*time.Minute), nil, nil
		}},
		{"its network was shut for the final copy", "windows", "its network", func(a *again) { a.src.Knows = []string{KnowsNetShut} }, nil},
		{"its services were stopped for the final copy", "linux", "run again on the source", func(a *again) { a.src.Knows = []string{KnowsServices} }, func(a *again) { a.j.SrcSvcAgain = "its agent said so" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, off := notSwitched(t, c.platform, c.set)
			if c.then != nil {
				a.with(func(*Manager) { c.then(a) })
			}
			// The page offers a new final copy first by the same rule (source_went_on, source_services_again).
			a.with(func(m *Manager) {
				if on := m.aheadViewOf(a.j).SourceWentOn; a.j.SrcSvcAgain == "" && !strings.Contains(on, c.says) {
					t.Errorf("the page hears %q", on)
				}
			})
			err := a.m.Action("db", "boot", "")
			if st, _ := a.state(); err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), "start it once more") || st != "failed" || len(a.drv.did("start")) != 0 {
				t.Fatalf("nobody was told: %v, %s, started: %v", err, st, a.drv.did("start"))
			}
			go a.goesOffWhenTold(off)
			a.do("boot", "")
			if st, d := a.state(); st != "done" || !*off || len(a.drv.did("start")) != 1 {
				t.Fatalf("%s %q; the source went off: %v; started: %v", st, d, *off, a.drv.did("start"))
			}
		})
	}
}

// Soon after the final copy there is nothing to say, nor of a cutover that stopped elsewhere.
func TestThePageHearsNothingOfASourceSoonAfterTheFinalCopy(t *testing.T) {
	a, _ := notSwitched(t, "linux", nil)
	a.with(func(m *Manager) {
		if on := m.aheadViewOf(a.j).SourceWentOn; on != "" {
			t.Errorf("soon after the final copy: %q", on)
		}
		p := &a.j.Passes[len(a.j.Passes)-1]
		p.Start, a.j.FinalMoment, a.j.FinalLetGo = p.Start.Add(-40*time.Minute), nil, nil
		if m.aheadViewOf(a.j).SourceWentOn == "" {
			t.Error("40 minutes after it: nothing said")
		}
		p.Finalized = false
		if on := m.aheadViewOf(a.j).SourceWentOn; on != "" {
			t.Errorf("its final copy is not good: %q", on)
		}
	})
}

// unprepared: a cutover of a machine that its own agent copies. Its final copy is whole,
// and the copied system could not be prepared for the new VM.
func unprepared(t *testing.T, after string) (a *again, off *bool) {
	t.Helper()
	a = newAgain(t, "linux")
	off = a.newVMOnlyAfterSource()
	a.with(func(*Manager) {
		a.src.VMRef, a.src.Knows = "", nil
		a.j.setAfter(after)
	})
	a.do("cutover", "")
	a.takes()
	a.says(Report{Done: true, Result: &transfer.SendResult{FinalizeLog: "[finalize] initramfs FAILED: no space left on /boot"}})
	if st, d := a.state(); st != "failed" || a.j.FailedStep != "finalize" || !strings.Contains(d, "or start the new VM from its own disk as it is") {
		t.Fatalf("not the case that is meant: %s %q", st, d)
	}
	if told := a.takes(); told != "" {
		t.Fatalf("the source, which works on, is told %q", told)
	}
	return a, off
}

// A person starts a new VM whose system could not be prepared for it. It may start all
// the same, and then its source must not work on beside it: the cutover goes on with the
// source as chosen, and the record and the check after it say on whose word.
func TestASystemThatCouldNotBePreparedStartsAfterItsSourceIsOff(t *testing.T) {
	for _, after := range []string{"shutdown", "disconnect", "keep"} {
		t.Run(after, func(t *testing.T) {
			a, off := unprepared(t, after)
			if *off = after == "keep"; !*off { // else it may work on beside the new VM
				go a.goesOffWhenTold(off)
			}
			a.do("boot", "")
			if st, d := a.state(); st != "done" || !*off || len(a.drv.did("start")) != 1 {
				t.Fatalf("%s %q; the source went off: %v; started: %v", st, d, *off, a.drv.did("start"))
			}
			a.with(func(*Manager) {
				n := strings.Count(strings.Join(a.j.Log, "\n"), "started the new VM although the copied system could not be prepared")
				r := a.j.Check.row(rowUp)
				if n != 1 || r == nil || r.State != rowLook || !strings.Contains(r.Text, "could not be prepared for the new VM") {
					t.Fatalf("on whose word: %d lines in the record, the check says %+v", n, r)
				}
			})
		})
	}
	// It is told first what the source wrote meanwhile, as after any other stop.
	a, off := unprepared(t, "shutdown")
	a.with(func(*Manager) {
		p := &a.j.Passes[len(a.j.Passes)-1]
		p.Start = p.Start.Add(-40 * time.Minute)
	})
	if err := a.m.Action("db", "boot", ""); err == nil || !strings.Contains(err.Error(), "worked on for 40 min") || len(a.drv.did("start")) != 0 {
		t.Fatalf("nobody was told: %v, started: %v", err, a.drv.did("start"))
	}
	go a.goesOffWhenTold(off)
	a.do("boot", "")
	if st, d := a.state(); st != "done" || !*off {
		t.Fatalf("%s %q; the source went off: %v", st, d, *off)
	}
}

// Where the source went off before the final copy it is started again at once, and works
// on: the new VM is not started from that copy, so nobody is told to do it.
func TestASystemThatCouldNotBePreparedBringsItsSourceBack(t *testing.T) {
	a := newAgain(t, "vmware")
	a.with(func(*Manager) { a.j.setAfter("shutdown") })
	a.do("cutover", "")
	a.says(Report{SourceOff: true})
	a.says(Report{SourceOff: true, Done: true, Result: &transfer.SendResult{FinalizeLog: "[finalize] initramfs FAILED: no space left on /boot"}})
	if st, d := a.state(); st != "failed" || a.j.FailedStep != "finalize" || !strings.Contains(d, "Fix that and cut over again") || strings.Contains(d, "as it is") {
		t.Fatalf("%s %q", st, d)
	}
	if told := a.takes(); told != "start-source" {
		t.Fatalf("the source is told %q", told)
	}
	if err := a.m.Action("db", "boot", ""); err == nil || !strings.Contains(err.Error(), "the source has worked on since") {
		t.Fatalf("started from a copy that its source has gone past: %v", err)
	}
}

// On a destination that a person operates the source is told the same, and first: what
// is left to do with the new VM follows.
func TestADestinationThatAPersonOperatesTakesTheSourceOffToo(t *testing.T) {
	byHand := func(a *again) {
		a.with(func(m *Manager) { m.Dests[a.j.Destination] = &Destination{Name: a.j.Destination, Driver: "manual"} })
	}
	ends := func(t *testing.T, a *again) {
		t.Helper()
		a.do("boot", "")
		st, d := a.state()
		if told := a.takes(); st != "done" || told != "shutdown-source" || !strings.Contains(d, "switches itself off") {
			t.Fatalf("%s %q; the source is told %q", st, d, told)
		}
	}
	t.Run("its system could not be prepared", func(t *testing.T) {
		a, _ := unprepared(t, "shutdown")
		byHand(a)
		ends(t, a)
	})
	t.Run("the services on the source ran again", func(t *testing.T) {
		a := newAgain(t, "linux")
		a.with(func(*Manager) { a.src.VMRef, a.src.Knows = "", nil })
		byHand(a)
		a.do("cutover", "")
		a.takes()
		a.with(func(*Manager) { a.j.SrcSvcAgain = "its agent said so" })
		a.says(Report{Done: true, Result: goodFinal()})
		if st, d := a.state(); st != "failed" || !strings.Contains(d, "run again on the source") {
			t.Fatalf("not the case that is meant: %s %q", st, d)
		}
		a.takes()
		ends(t, a)
	})
}

// The manager is not signed in to the new VM's platform when the final copy ends (it was
// restarted meanwhile, and keeps no password). It can neither switch nor start the new VM:
// nothing is done to the source, and the cutover goes on when somebody has signed in.
func TestAFinalCopyThatEndsWithoutTheSignIn(t *testing.T) {
	for _, how := range []string{"told after the copy", "off before the copy"} {
		t.Run(how, func(t *testing.T) {
			first := how == "off before the copy"
			a := newAgain(t, map[bool]string{true: "vmware", false: "linux"}[first])
			off := a.newVMOnlyAfterSource()
			var was *Destination
			a.with(func(m *Manager) {
				if !first {
					a.src.VMRef, a.src.Knows = "", nil
				}
				a.j.setAfter("shutdown")
				was = m.Dests[a.j.Destination]
			})
			a.do("cutover", "")
			if first {
				a.says(Report{SourceOff: true})
			} else {
				a.takes()
			}
			a.with(func(m *Manager) {
				m.Dests[a.j.Destination] = &Destination{Name: was.Name, Driver: was.Driver, Params: map[string]string{"connection": "hci1"}}
				m.Conns["hci1"] = &Connection{Name: "hci1", Kind: "hci"}
			})
			a.says(Report{SourceOff: first, Done: true, Result: goodFinal()})
			if st, d := a.state(); st != "failed" || a.j.FailedStep != "boot.switch-to-disk" || !strings.Contains(d, "sign in to hci1 again") {
				t.Fatalf("%s at %q: %q", st, a.j.FailedStep, d)
			}
			if told, want := a.takes(), map[bool]string{true: "start-source"}[first]; told != want {
				t.Fatalf("the source is told %q while nobody can start the new VM, not %q", told, want)
			}
			if first {
				return
			}
			a.with(func(m *Manager) { m.Dests[a.j.Destination] = was })
			go a.goesOffWhenTold(off)
			a.do("boot", "")
			if st, d := a.state(); st != "done" || !*off || len(a.drv.did("start")) != 1 {
				t.Fatalf("%s %q; the source went off: %v; started: %v", st, d, *off, a.drv.did("start"))
			}
		})
	}
}

// The services stopped for the final copy are started again when the new VM could
// not be switched. From the order on, the copy counts as one that the source has gone
// past: a person who starts the new VM from it is told so first, and only once.
func TestASwitchThatIsTriedAgainAfterTheServicesWereToldToRun(t *testing.T) {
	for _, c := range []struct {
		name       string
		said, late bool
	}{
		{name: "the order is on its way"},
		{name: "the source said that they run", said: true},
		{name: "the source goes off late", said: true, late: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, off := notSwitched(t, "linux", func(a *again) {
				a.src.Knows, a.j.Params = []string{KnowsServices}, map[string]string{"stop_services": "db"}
			})
			a.with(func(m *Manager) {
				m.servicesSaid(a.j, &ServicesReport{Stopped: []string{"db.service"}})
				m.srcServicesTick()
				if len(ordersOf(a.src, "start-services")) == 0 {
					t.Fatal("not the case that is meant: they are not started again")
				}
				if c.said {
					m.servicesBackSaid(a.j, &ServicesReport{Back: true, Started: []string{"db.service"}})
				}
			})
			err := a.m.Action("db", "boot", "")
			if st, _ := a.state(); err == nil || !strings.Contains(err.Error(), "run again on the source") || !strings.Contains(err.Error(), "start it once more") || st != "failed" || len(a.drv.did("start")) != 0 {
				t.Fatalf("nobody was told: %v, %s, started: %v", err, st, a.drv.did("start"))
			}
			if !c.late {
				go a.goesOffWhenTold(off)
				a.do("boot", "")
			} else {
				err := a.m.Action("db", "boot", "")
				a.with(func(m *Manager) {
					if err == nil || !heldForSource(a.j) {
						t.Fatalf("it does not wait for its source: %v", err)
					}
					*off = true
					m.heldSourceGone(a.j, time.Now(), time.Now(), "its address has gone quiet", 0)
				})
				for i := 0; i < 5000; i++ {
					if st, _ := a.state(); st == "done" {
						break
					}
					time.Sleep(time.Millisecond)
				}
			}
			if st, d := a.state(); st != "done" || !*off || len(a.drv.did("start")) != 1 {
				t.Fatalf("%s %q; the source went off: %v; started: %v", st, d, *off, a.drv.did("start"))
			}
		})
	}
}

// The source went off before the final copy, and when the switch failed its reader was
// away: the source was not put back, and the record says that it can be started by hand.
// Whoever has the switch tried again then was not asked about the source. The new VM
// waits, as in every cutover whose source cannot be confirmed off: until the platform
// says that it is still off, or for a person's word on that.
func TestASwitchThatIsTriedAgainWaitsForASourceThatIsNotSeen(t *testing.T) {
	for _, c := range []struct{ after, then string }{
		{"shutdown", "it is still off"}, {"disconnect", "it is still off"}, {"shutdown", "somebody started it"}, {"disconnect", "a person's word"},
	} {
		t.Run(c.after+", "+c.then, func(t *testing.T) {
			a := newAgain(t, "vmware")
			off := a.newVMOnlyAfterSource()
			drv := a.switchFails()
			a.with(func(*Manager) { a.j.setAfter(c.after) })
			a.do("cutover", "")
			went := Report{SourceOff: true}
			if c.after == "disconnect" {
				went = Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}}
			}
			a.says(went)
			went.Done, went.Result = true, goodFinal()
			a.says(went)
			a.with(func(m *Manager) {
				a.src.queue, a.src.LastSeen = nil, time.Now().Add(-time.Hour)
				m.srcBackOnTick()
			})
			if st, d := a.state(); st != "failed" || a.j.FailedStep != "boot.switch-to-disk" || a.j.SrcDown == nil {
				t.Fatalf("not the case that is meant: %s %q, %+v", st, d, a.j.SrcDown)
			}
			drv.why = nil
			err := a.m.Action("db", "boot", "")
			if h := a.j.SourceHold; err == nil || !strings.Contains(err.Error(), "could not be confirmed off") || h == nil || h.Why != "silent" || len(a.drv.did("start")) != 0 {
				t.Fatalf("it does not wait: %v, %+v, started: %v", err, h, a.drv.did("start"))
			}
			switch *off = c.then != "somebody started it"; c.then {
			case "a person's word":
				a.do("boot", "")
			default:
				defer a.looksAre(!*off)()
				for i, over := 0, false; i < 3000 && !over; i++ {
					a.with(func(m *Manager) {
						a.src.LastSeen = time.Now()
						m.srcWatchTick()
						over = a.j.State == "done" || a.j.SrcStarted != nil
					})
					time.Sleep(time.Millisecond)
				}
			}
			st, d := a.state()
			if !*off {
				if err := a.m.Action("db", "boot", ""); err == nil || st != "failed" || !strings.Contains(d, "started, not by hcimig") || len(a.drv.did("start")) != 0 {
					t.Fatalf("beside a source that runs: %v, %s %q, started: %v", err, st, d, a.drv.did("start"))
				}
			} else if st != "done" || len(a.drv.did("start")) != 1 {
				t.Fatalf("%s %q, started: %v", st, d, a.drv.did("start"))
			}
		})
	}
}

// A person had let the cutover go on before the switch although nobody could see whether
// its source was off. That word was for then: when the switch fails, the source may be
// started by hand, and who has the switch tried again is asked anew.
func TestAWordOnTheSourceEndsWithAFailedSwitch(t *testing.T) {
	a := newAgain(t, "vmware")
	a.newVMOnlyAfterSource() // (it is never off for the start)
	drv := a.switchFails()
	a.with(func(*Manager) { a.j.setAfter("shutdown") })
	a.do("cutover", "")
	a.says(Report{SourceOff: true})
	r := goodFinal()
	r.FinalizeLog += "\n[finalize] RESULT starts=no|no driver of the new VM's disk"
	a.says(Report{SourceOff: true, Done: true, Result: r})
	a.with(func(*Manager) {
		if a.j.SourceHold == nil || a.j.SourceHold.Why != "adapt" {
			t.Fatalf("not the case that is meant: %s %q", a.j.State, a.j.Detail)
		}
		a.src.queue, a.src.LastSeen = nil, time.Now().Add(-time.Hour)
	})
	if err := a.m.Action("db", "boot", ""); err == nil || a.j.FailedStep != "boot.switch-to-disk" || !loggedIn(a.j, "a person let the cutover go on although") {
		t.Fatalf("not the case that is meant: %v, %s", err, a.j.FailedStep)
	}
	a.with(func(m *Manager) { m.srcBackOnTick() })
	drv.why = nil
	err := a.m.Action("db", "boot", "")
	if h := a.j.SourceHold; err == nil || h == nil || h.Why != "silent" || len(a.drv.did("start")) != 0 {
		t.Fatalf("it does not wait: %v, %+v, started: %v", err, h, a.drv.did("start"))
	}
}

// thenSwitch does something when it has switched the new VM to its own disk.
type thenSwitch struct {
	*groupDriver
	then func()
}

func (d *thenSwitch) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	defer d.then()
	return d.groupDriver.BootDisk(vm, o)
}

// noImage is a platform that cannot restart a new VM from the image (err).
type noImage struct {
	*thenSwitch
	err error
}

func (d *noImage) Reimage(vm *dest.VM) error {
	d.note("reimage " + vm.Name)
	return d.err
}

// ranAfterSwitch: the new VM was switched to its own disk, and then the services on the
// source ran again. The restart of the new VM from the image, which follows by itself,
// worked or failed with err; there is none when somebody started that VM on its platform.
func ranAfterSwitch(t *testing.T, a *again, err error) {
	t.Helper()
	runs := a.drv.power["db"] == "running"
	a.with(func(*Manager) { a.src.VMRef, a.src.Knows = "", nil })
	dest.Register(a.kind, func(map[string]string) (dest.Driver, error) {
		return &noImage{&thenSwitch{a.drv, func() { a.with(func(*Manager) { a.j.SrcSvcAgain = "its agent said so" }) }}, err}, nil
	})
	a.do("cutover", "")
	a.takes()
	a.says(Report{Done: true, Result: goodFinal()})
	a.until("the restart from the image was tried", func(*Manager) bool { return a.j.busy == "" && (runs || len(a.drv.did("reimage")) == 1) })
	if st, d := a.state(); st != "failed" || a.j.VM.OwnDisk != runs || a.j.GivenUpSwitched != (err != nil) || !strings.Contains(d, "run again on the source") {
		t.Fatalf("not the case that is meant: %s %q, switched: %v", st, d, a.j.VM.OwnDisk)
	}
}

// The same for a new VM that hcimig is not to start ("Start the new VM" is off): a
// person who goes on from that copy all the same has the source told, and the cutover
// ends, wherever the new VM is by then.
func TestASwitchedNewVMThatHcimigDoesNotStartEndsItsCutover(t *testing.T) {
	for name, c := range map[string]struct {
		power string
		err   error
	}{
		"it is back on the image":             {},
		"it could not be restarted from it":   {err: errors.New("the platform is busy")},
		"somebody started it on its platform": {power: "running"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAgain(t, "linux")
			a.with(func(*Manager) { a.j.StartDest, a.drv.power["db"] = false, c.power })
			ranAfterSwitch(t, a, c.err)
			a.do("boot", "")
			st, d := a.state()
			if told := a.takes(); st != "done" || told != "shutdown-source" || len(a.drv.did("start")) != 0 || !a.j.VM.OwnDisk || a.j.GivenUpSwitched {
				t.Fatalf("%s %q; the source is told %q; started: %v; switched: %v", st, d, told, a.drv.did("start"), a.j.VM.OwnDisk)
			}
		})
	}
}

// That restart is tried again for a day. Not any more when a person had the cutover go
// on: the new VM waits for its start from its own disk then, or is being started.
func TestANewVMThatWentOnIsNotRestartedFromTheImage(t *testing.T) {
	a := newAgain(t, "linux")
	ranAfterSwitch(t, a, errors.New("the platform is busy"))
	if err := a.m.Action("db", "boot", ""); err == nil || !cutoverHeld(a.j) {
		t.Fatalf("not the case that is meant, it waits for its source: %v", err)
	}
	a.with(func(m *Manager) {
		if a.j.ImageAgain != nil {
			a.j.ImageAgain = &time.Time{} // its time has come
		}
		m.imageAgainTick()
	})
	time.Sleep(50 * time.Millisecond)
	a.until("nothing is asked of the platform", func(*Manager) bool { return a.j.busy == "" })
	if n := len(a.drv.did("reimage")); n != 1 || !a.j.VM.OwnDisk {
		t.Fatalf("restarted from the image %d times, switched to its own disk: %v", n, a.j.VM.OwnDisk)
	}
}
