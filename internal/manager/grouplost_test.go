package manager

import (
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// The manager is started again while the sources of a group are told to go off: what it had
// in its memory only is gone, the order among it.
func (f *groupFix) restart() {
	f.t.Helper()
	f.m.Close()
	drv := f.drv
	dest.Register(f.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
	f.m, f.srv = collectorManager(f.t, f.dir)
	f.with(func(m *Manager) { m.Conns["vc"] = &Connection{Name: "vc", Kind: "vsphere", password: "p"} })
}

// toldThenRestarted: a group of two, tier 2 of it just told to go off when its manager was
// started again. quick: the times to tell a source that is on from one that went off.
func toldThenRestarted(t *testing.T, cmd string, change func(m *Manager)) *groupFix {
	f := newGroupFix(t)
	a, b := offOrderTime, srcHeardWait
	offOrderTime, srcHeardWait = 20*time.Millisecond, 60*time.Millisecond
	t.Cleanup(func() { f.with(func(*Manager) { offOrderTime, srcHeardWait = a, b }) })
	f.add("db", "shop", 1, "shutdown", "linux", "")
	f.add("web", "shop", 2, "shutdown", "linux", "")
	if change != nil {
		f.with(change)
	}
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	f.finish("db", "")
	f.finish("web", "")
	f.until("the web server's source is told", func(*Manager) bool { return len(f.cmds("web", cmd)) == 1 })
	f.restart()
	if n := len(f.cmds("web", cmd)); n != 0 {
		t.Fatalf("the case: %d orders outlived the restart", n)
	}
	return f
}

// goesOff: the source of name takes its order to go off, says so and is silent from then on.
func (f *groupFix) goesOff(m *Manager, name string) {
	j := m.Jobs[name]
	m.Nodes["s-"+name].queue = nil
	m.sourceOffEvent(j, &trace.Event{Step: "power.source-off", Role: "source", Pass: j.PassNo, Ph: trace.PhOK})
}

// One that had not fetched its order runs on. It is told again by itself, and its new VM does
// not start before it said that it goes off (review, 27 December: the group started the new VM
// beside it, and what its users wrote from then on was not on it).
func TestASourceOfAGroupIsToldAgainAfterARestart(t *testing.T) {
	for cmd, change := range map[string]func(m *Manager){
		"shutdown-source": nil,
		"uninstall": func(m *Manager) { // installed: it removes itself, then goes off
			for _, n := range []string{"s-db", "s-web"} {
				m.Nodes[n].AgentFiles = &inventory.AgentFiles{Program: "/usr/local/bin/hcimig"}
			}
		},
	} {
		f := toldThenRestarted(t, cmd, change)
		off := map[string]bool{}
		told := 0
		f.until("the group is through", func(m *Manager) bool {
			for _, n := range []string{"db", "web"} {
				if src := m.Nodes["s-"+n]; !off[n] {
					src.LastSeen = time.Now() // it runs, and reports all the time
					if len(f.cmds(n, cmd)) == 1 {
						if n == "web" {
							told++
						}
						f.goesOff(m, n)
						off[n] = true
					}
				}
			}
			if s := f.drv.did("start"); len(s) > 0 && !(off["web"] && off["db"]) {
				t.Fatalf("%s: started %v, and off are %v", cmd, s, off)
			}
			return !m.AppGroups["shop"].Cut.active()
		})
		if told != 1 {
			t.Errorf("%s: told again %d times", cmd, told)
		}
		f.with(func(m *Manager) {
			for _, n := range []string{"db", "web"} {
				if j := m.Jobs[n]; j.State != "done" || j.SrcUnsure != nil {
					t.Errorf("%s: %s is %s, %q, %+v", cmd, n, j.State, j.Detail, j.SrcUnsure)
				}
			}
		})
	}
}

// One that went off is silent after the restart: nobody is told anything, and the group goes on.
func TestASourceThatWentOffBeforeTheRestart(t *testing.T) {
	f := toldThenRestarted(t, "shutdown-source", nil)
	t0 := time.Now()
	f.until("the group is through", func(m *Manager) bool {
		if len(f.cmds("web", "shutdown-source")) > 0 {
			t.Fatal("a source that is off is told again")
		}
		if len(f.cmds("db", "shutdown-source")) > 0 {
			f.goesOff(m, "db")
		}
		return !m.AppGroups["shop"].Cut.active() || m.AppGroups["shop"].Cut.Hold != nil
	})
	f.with(func(m *Manager) {
		if c := m.AppGroups["shop"].Cut; c.Hold != nil || c.Phase != "done" {
			t.Errorf("after %v: %s, held %+v", time.Since(t0), c.Phase, c.Hold)
		}
	})
}

// usedAgain: the service stopped for the final copy of name runs again on its source, by its own word.
func (f *groupFix) usedAgain(m *Manager, name string) {
	const s = "nginx.service"
	j, src := m.Jobs[name], m.Nodes["s-"+name]
	src.Knows = []string{KnowsServices, KnowsServicesLook, KnowsServicesStay}
	j.SrcServices, j.SrcSvcStopped = []string{s}, []string{s}
	m.servicesHeldSaid(src, &ServicesHeld{Job: name, Stage: ServicesStay, Services: []string{s}, Again: "something on this machine started them again: " + s})
	src.queue = nil
	if j.SrcSvcAgain == "" {
		f.t.Error("the case: the word was not taken")
	}
}

// left plays the group on until it waits for a person, for why: every source that is told to go
// off does so, all others report. That of name is told nothing, and its new VM is not started,
// also not by "Try again": that would start it from the copy that its source has gone past.
func (f *groupFix) left(name, why string) {
	off := map[string]bool{}
	f.until(why+": the group waits", func(m *Manager) bool {
		for _, n := range []string{"db", "web"} {
			if src := m.Nodes["s-"+n]; !off[n] {
				src.LastSeen = time.Now()
				if len(f.cmds(n, "shutdown-source")) > 0 {
					off[n] = true
					f.goesOff(m, n)
				}
			}
		}
		c := m.AppGroups["shop"].Cut
		if !c.active() {
			f.t.Fatalf("%s: the group is over: %s", why, c.Phase)
		}
		return c.Hold != nil && c.Hold.Job == m.Jobs[name].ID
	})
	f.with(func(m *Manager) {
		c := m.AppGroups["shop"].Cut
		if off[name] || c.Members[name].Started != nil || m.Jobs[name].State == "done" {
			f.t.Errorf("%s: told %v, its new VM started %v, %s", why, off[name], c.Members[name].Started, m.Jobs[name].Detail)
		}
		if h := c.Hold; h.Why != why || contains(h.Choices, "retry") {
			f.t.Errorf("the group waits for %q with %v: %s", h.Why, h.Choices, h.Text)
		}
	})
}

// One that is in use again is not told again: its new VM is not started from the copy that it has
// gone past, and both would be off.
func TestASourceOfAGroupInUseIsNotToldAgain(t *testing.T) {
	for why, change := range map[string]func(f *groupFix, m *Manager){
		"start-failed": func(f *groupFix, m *Manager) { f.usedAgain(m, "web") },
		"source-held":  func(_ *groupFix, m *Manager) { at := time.Now(); m.Nodes["s-web"].Booted = &at }, // somebody started it since its copy
	} {
		f := toldThenRestarted(t, "shutdown-source", nil)
		f.with(func(m *Manager) { change(f, m) })
		f.left("web", why)
	}
}

// Without a restart: the services of the first tier's source are started again while the group
// waits for the word of the second tier, which is told first.
func TestASourceOfAGroupInUseIsNotTold(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "shutdown", "linux", "")
	f.add("web", "shop", 2, "shutdown", "linux", "")
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	f.finish("db", "")
	f.finish("web", "")
	f.until("the web server's source is told", func(*Manager) bool { return len(f.cmds("web", "shutdown-source")) == 1 })
	f.with(func(m *Manager) { f.usedAgain(m, "db") })
	f.left("db", "start-failed")
}
