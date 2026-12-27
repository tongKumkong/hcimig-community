package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// firstCopy: another machine of the platform host, whose first copy, of hours,
// runs: the host takes one copy at once. m.mu held.
func firstCopy(t *testing.T, m *Manager, name, platform, host, destination string) *Job {
	t.Helper()
	m.Nodes["s-"+name] = &Node{ID: "s-" + name, Kind: "agent", Name: name, LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Platform: platform, Host: host, Hostname: name}}
	m.Nodes["r-"+name] = &Node{ID: "r-" + name, Kind: "receiver", Name: "vm-" + name, LastSeen: time.Now(), IPs: []string{"192.0.2.19"}, wake: make(chan struct{}, 1)}
	j := &Job{ID: name, Name: name, SourceNode: "s-" + name, Receiver: "r-" + name, State: "ready", Destination: destination, Path: "auto", Token: "t",
		VM: &dest.VM{ID: name, Name: name}, Spec: &dest.VMSpec{Name: name}}
	m.Jobs[name] = j
	if err := m.startPass(j, false); err != nil || j.State != "syncing" {
		t.Fatalf("%s does not copy: %v, %s", name, err, j.State)
	}
	return j
}

// lineIsFull: j's source is on the host that such a copy keeps busy; an ordinary
// copy of j would wait. m.mu held.
func lineIsFull(t *testing.T, m *Manager, j *Job, src *Node) *Job {
	t.Helper()
	src.Machine.Host = "h1"
	other := firstCopy(t, m, "other", src.Machine.Platform, "h1", "manual")
	if full, _ := m.fullGates(j, src); len(full) == 0 && !m.goesFirst(j) {
		t.Fatal("not the case that is meant: the host has room")
	}
	return other
}

// A person can have one copy of a machine start before those of others that wait;
// the next one takes its turn again. The lab, 2026-12-25: three people looked
// for that button.
func TestAPersonStartsOneCopyAheadOfTheLine(t *testing.T) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	j.CutoverPlan = nil
	other := lineIsFull(t, m, j, src)
	m.mu.Unlock()
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if j.QueuedAt == nil || j.State != "synced" {
		t.Fatalf("not the case that is meant: %s, waits %v", j.State, j.QueuedAt)
	}
	if err := m.Action(j.ID, "sync", "soon"); err == nil {
		t.Error("another word was taken")
	}
	if err := m.Action(j.ID, "sync", "now"); err != nil {
		t.Fatal(err)
	}
	if j.State != "syncing" || j.QueuedAt != nil || other.State != "syncing" || j.AheadOfLine {
		t.Fatalf("its copy: %s, waits %v, the other %s, the word stays %v", j.State, j.QueuedAt, other.State, j.AheadOfLine)
	}
	if !strings.Contains(fmt.Sprint(j.Log), "a person has this copy start before those of other machines") {
		t.Errorf("the record does not say why it did not wait: %v", j.Log)
	}
	m.mu.Lock()
	m.passDone(j, nil, "the operator stopped it")
	j.State, j.RetryAt = "synced", nil
	m.mu.Unlock()
	if err := m.Action(j.ID, "sync", ""); err != nil || j.QueuedAt == nil {
		t.Errorf("the next copy does not take its turn: %v, %s", err, j.State)
	}
	// Said of a copy that is refused: no copy, and the word is not kept.
	m.mu.Lock()
	j.QueuedAt, j.Claimed = nil, &ClaimNote{}
	m.mu.Unlock()
	if err := m.Action(j.ID, "sync", "now"); err == nil || j.AheadOfLine {
		t.Errorf("a copy that could not start: %v, the word stays %v", err, j.AheadOfLine)
	}
	// Of one whose source is not there: it waits for that, and does not stand in the line then.
	m.mu.Lock()
	src.VMRef = "" // read by the agent in it: this VM has no connection here
	j.Claimed, src.LastSeen = nil, time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if err := m.Action(j.ID, "sync", "now"); err != nil || j.SourceWait == nil || !j.AheadOfLine {
		t.Fatalf("its source is away: %v, waits since %v, the word stays %v", err, j.SourceWait, j.AheadOfLine)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	src.LastSeen = time.Now()
	if m.sourceWaitTick(); j.State != "syncing" || other.State != "syncing" || j.AheadOfLine {
		t.Errorf("it is back: %s: %s; the other %s, the word stays %v", j.State, j.Detail, other.State, j.AheadOfLine)
	}
}

// Every copy that a cutover makes for itself starts at once, with the host of
// its source busy with another machine's first copy: that copy takes days at a
// large site, and the cutover has three hours, one after its planned time, or
// until the window of its wave ends.
func TestNoCopyOfACutoverStandsInTheLine(t *testing.T) {
	planned := func(j *Job, in time.Duration) { at := time.Now().Add(in); j.CutoverPlan = &at }
	cut := func(t *testing.T, m *Manager, j *Job) {
		t.Helper()
		if err := m.startCutover(j); err != nil {
			t.Fatal(err)
		}
	}
	// brokeOff: j's final copy ended without a result and is due again.
	brokeOff := func(t *testing.T, m *Manager, j *Job, src *Node) {
		t.Helper()
		cut(t, m, j)
		if lastSync(src) != "final" {
			t.Fatal("not the case that is meant")
		}
		m.passDone(j, nil, "connection lost: EOF")
		due := m.now().Add(-time.Second)
		j.RetryAt, src.queue = &due, nil
	}
	for _, c := range []struct {
		name string
		rig  func(*testing.T) (*Manager, *Job, *Node)
		from func(t *testing.T, m *Manager, j *Job, src *Node)
	}{
		{"what was written since the last copy", lateRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			j.CutoverPlan = nil
			cut(t, m, j)
		}},
		{"the compare of everything", lateRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			j.CutoverPlan, j.Params["change_record"] = nil, RecordChecked
			if cut(t, m, j); !j.AuditNext && !j.Passes[len(j.Passes)-1].CompareAll {
				t.Error("it compares not everything")
			}
		}},
		{"at its planned time", lateRig, func(t *testing.T, m *Manager, j *Job, src *Node) { m.cutoverPlanTick() }},
		{"another round", noRecRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			j.Passes[1].Start = time.Now().Add(-time.Hour)
			cut(t, m, j)
			copyEnds(t, m, j, src, 30*time.Minute, brought(short(leaves(true)), 40<<30))
		}},
		{"once more, as that one left no record", noRecRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			j.Passes[1].Start = time.Now().Add(-time.Hour)
			cut(t, m, j)
			copyEnds(t, m, j, src, 5*time.Minute, short(leaves(false)))
		}},
		{"after a final copy that broke off and lost its record", noRecRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			j.setAfter("keep")
			brokeOff(t, m, j, src)
			j.Memo, j.RecordLost = nil, &RecordLost{At: time.Now(), Source: true}
			m.runRetry(j)
		}},
		{"after a final copy that waited for a backup", noRecRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			j.setAfter("keep")
			brokeOff(t, m, j, src)
			j.RetryWhy, j.Passes[1].Start = retryWhyHeld, time.Now().Add(-40*time.Minute)
			m.runRetry(j)
		}},
		{"a compare ahead of its planned time", lateRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			j.Params["change_record"] = RecordChecked
			planned(j, 10*time.Minute)
			m.compareTick()
		}},
		{"a copy ahead of its planned time", lateRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			planned(j, 10*time.Minute)
			m.compareTick()
		}},
		{"a copy ahead of its group's planned time", lateRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			planned(j, 10*time.Minute)
			j.AppGroup, m.AppGroups = "shop", map[string]*AppGroup{"shop": {Name: "shop", Plan: j.CutoverPlan}}
			j.CutoverPlan = nil
			m.compareTick()
		}},
		{"what could not be read, once more at its planned time", lateRig, func(t *testing.T, m *Manager, j *Job, src *Node) {
			j.Passes[0].Start, j.Unreadable = time.Now().Add(-3*time.Minute), &UnreadableNote{Bytes: 4096}
			m.cutoverPlanTick()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, j, src := c.rig(t)
			m.mu.Lock()
			defer m.mu.Unlock()
			other := lineIsFull(t, m, j, src)
			c.from(t, m, j, src)
			if j.State != "syncing" || lastSync(src) != "copy" || j.QueuedAt != nil || strings.Contains(logOf(j), "waits its turn") {
				t.Errorf("%s, in the line since %v for %q: %q", j.State, j.QueuedAt, j.QueueFor, j.Log)
			}
			if other.State != "syncing" || other.Stopping != nil {
				t.Errorf("the other machine's copy: %s, %v", other.State, other.Stopping)
			}
		})
	}
}

// A copy that stands in the line when its cutover comes near begins in time for
// it, also that of a machine that is copied every half hour as long as the line
// moves. A first copy is no copy ahead of a cutover, and to another machine's
// final copy, with that source off, it gives way.
func TestACopyInTheLineBeginsInTimeForThePlannedCutover(t *testing.T) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	other := lineIsFull(t, m, j, src)
	look := func() { m.cmpStarts = nil; m.compareTick(); m.queueTick() }
	plan := time.Now().Add(3 * time.Hour)
	j.CutoverPlan, j.IntervalMin, m.cmpStarts = &plan, 30, nil
	j.Detail = "the cutover was stopped before anything was switched"
	if err := m.startPass(j, false); err != nil || j.QueuedAt == nil {
		t.Fatalf("an ordinary copy does not wait: %v, %s", err, j.State)
	}
	look()
	if j.State != "synced" || !strings.HasPrefix(j.Detail, "waits its turn: host h1 takes 1 at once; place 1 of 1") {
		t.Fatalf("%s: the list says %q", j.State, j.Detail)
	}
	later(m, j, 170*time.Minute)
	look()
	if j.State != "syncing" || j.QueuedAt != nil {
		t.Fatalf("ten minutes before its cutover: %s, %q", j.State, j.Detail)
	}
	m.passStopped(j, true, "")

	// Another machine's final copy reads that host.
	last := firstCopy(t, m, "last", "vmware", "h2", "manual")
	m.passStopped(last, true, "")
	m.Nodes["s-last"].Machine.Host = "h1"
	for _, o := range []*Job{last, j} {
		if err := m.startPass(o, o == last); err != nil {
			t.Fatal(err)
		}
	}
	look()
	if j.State != "synced" || j.yieldTo != "last" {
		t.Fatalf("beside a final copy: %s, gives way to %q", j.State, j.yieldTo)
	}
	last.Progress = &transfer.Progress{Phase: "finalizing"}
	look()
	if j.State != "syncing" || other.State != "syncing" {
		t.Fatalf("after it: %s, %q", j.State, j.Detail)
	}

	// The same plan, and nothing was copied so far.
	m.passStopped(j, true, "")
	j.State, j.Passes = "ready", nil
	if err := m.startPass(j, false); err != nil || j.State != "ready" || j.QueuedAt == nil {
		t.Fatalf("a first copy: %v, %s", err, j.State)
	}
}

// busyGroup: a database, its application server and its web server, each on a
// host that another machine's first copy keeps busy, and four such copies on
// the datastore that takes four.
func busyGroup(t *testing.T, ago time.Duration) (f *groupFix, js []*Job) {
	t.Helper()
	f = newGroupFix(t)
	db, app, web := groupOf(f, "vmware", "keep", ago)
	js = []*Job{db, app, web}
	f.with(func(m *Manager) {
		for _, h := range []string{"host-db", "host-app", "host-web", "host-4"} {
			firstCopy(t, m, "first-"+h, "vmware", h, "g")
		}
		for _, j := range js {
			if full, _ := m.fullGates(j, m.Nodes[j.SourceNode]); len(full) != 2 {
				t.Fatalf("not the case that is meant: %s has %v full", j.Name, full)
			}
		}
	})
	return f, js
}

func (f *groupFix) cutOver() {
	f.t.Helper()
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		f.t.Fatalf("%d %v", code, out["_raw"])
	}
}

// partOf: what the group's page says of a machine's part.
func (f *groupFix) partOf(name string) (s string) {
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		for _, v := range m.groupDetail(g, m.groupJobs("shop"))["members"].([]groupMemberView) {
			if v.Name == name {
				s = v.Status + ": " + v.Note
			}
		}
	})
	return s
}

// The lab, 2026-12-25: "this copy waits its turn: datastore ... takes 4 copies
// at once, and 5 run there now" was the first step of a group's cutover.
func TestAGroupsCutoverDoesNotStandInTheLine(t *testing.T) {
	copying := func(t *testing.T, f *groupFix, js []*Job, when string) {
		t.Helper()
		f.with(func(m *Manager) {
			for _, j := range js {
				if j.State != "syncing" || strings.Contains(logOf(j), "waits its turn") {
					t.Fatalf("%s: %s is %s, %q: %q", when, j.Name, j.State, j.Detail, j.Log)
				}
			}
		})
	}
	t.Run("copies before, and once more", func(t *testing.T) {
		f, js := busyGroup(t, 100*time.Minute)
		f.cutOver()
		copying(t, f, js, "ordered")
		f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 2*time.Minute) })
		f.copied("web", 5)
		f.copied("app", 5)
		f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 40*time.Minute) })
		f.copied("db", 5)
		copying(t, f, js, "once more, all together")
	})
	t.Run("a copy that failed", func(t *testing.T) {
		f, js := busyGroup(t, 100*time.Minute)
		f.cutOver()
		f.with(func(m *Manager) {
			m.passDone(js[0], nil, "connection lost: EOF")
			due := m.now().Add(-time.Second)
			js[0].RetryAt = &due
			m.runRetry(js[0])
		})
		copying(t, f, js, "tried again")
	})
	t.Run("one that stood there before", func(t *testing.T) {
		f, js := busyGroup(t, 100*time.Second) // fresh: nothing to copy first
		f.with(func(m *Manager) {
			if err := m.startPass(js[0], false); err != nil || js[0].QueuedAt == nil {
				t.Fatalf("not the case that is meant: %v, %s", err, js[0].State)
			}
			js[0].Log = nil
		})
		f.cutOver()
		copying(t, f, js[:1], "ordered")
		if got := f.phase("shop"); got != "copies-before" || f.finals("web") != 0 {
			t.Fatalf("its copy runs, and the group is at %s", got)
		}
		f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], time.Minute) })
		f.copied("db", 0)
		if f.finals("web") != 1 {
			t.Fatalf("then: %s, %s", f.phase("shop"), f.orders("web"))
		}
	})
	t.Run("beside another machine's final copy", func(t *testing.T) {
		f, js := busyGroup(t, 100*time.Minute)
		var last *Job
		f.with(func(m *Manager) {
			last = firstCopy(t, m, "last", "vmware", "host-5", "manual")
			m.passStopped(last, true, "")
			m.Nodes["s-last"].Machine.Host = "host-db"
			if err := m.startPass(last, true); err != nil {
				t.Fatal(err)
			}
		})
		f.cutOver()
		copying(t, f, js, "ordered")
		f.with(func(m *Manager) {
			m.cutoverFirstTick()
			if js[0].Stopping != nil || m.Jobs["first-host-db"].Stopping == nil {
				t.Fatalf("paused for it: the group's copy %v, the other machine's %v", js[0].Stopping != nil, m.Jobs["first-host-db"].Stopping != nil)
			}
		})
	})
	t.Run("one whose collector is updated", func(t *testing.T) {
		f, js := busyGroup(t, 100*time.Minute)
		col := &Collector{Name: "col1", Update: &CollectorUpdate{State: "running", Step: "upload"}}
		f.with(func(m *Manager) {
			m.Conns["vc"] = &Connection{Name: "vc", Kind: "vsphere", Collector: col}
			m.Nodes["s-db"].Via = "col1"
		})
		f.cutOver()
		copying(t, f, js[1:], "ordered")
		f.with(func(m *Manager) { groupLater(m, m.AppGroups["shop"], 2*groupReask); js[0].Log = nil })
		f.tick()
		f.with(func(*Manager) {
			if len(js[0].Log) != 0 { // it waits, and is not asked for again and again
				t.Fatalf("while it waits: %q", js[0].Log)
			}
		})
		if got := f.partOf("db"); !strings.HasPrefix(got, "copy-before: waits: the collector col1 of vc is being updated") || f.phase("shop") != "copies-before" {
			t.Fatalf("the group is at %s, its page says %q", f.phase("shop"), got)
		}
		f.with(func(m *Manager) { col.Update = nil; m.collectorWaitTick() })
		copying(t, f, js, "the collector is back")
		if got := f.partOf("db"); got != "copy-before: " {
			t.Fatalf("its page says %q", got)
		}
	})
}

// The machines of one group take turns among themselves, as many at once as the
// host takes, and say so on the group's page. They stand before the other
// machines that wait for that host.
func TestTheMachinesOfAGroupTakeTurnsAmongThemselves(t *testing.T) {
	f := newGroupFix(t)
	db, app, _ := groupOf(f, "vmware", "keep", 100*time.Minute)
	var waits *Job
	f.with(func(m *Manager) {
		m.Nodes["s-db"].Machine.Host, m.Nodes["s-app"].Machine.Host = "h1", "h1"
		firstCopy(t, m, "first", "vmware", "h1", "g")
		waits = f.addTo(m, "waits", "h1")
		if err := m.startPass(waits, false); err != nil || waits.QueuedAt == nil {
			t.Fatalf("not the case that is meant: %v, %s", err, waits.State)
		}
	})
	f.cutOver()
	f.with(func(m *Manager) {
		m.queueTick()
		if db.State != "syncing" || app.State != "synced" || app.QueuedBehind != "db" {
			t.Fatalf("db %s, app %s behind %q", db.State, app.State, app.QueuedBehind)
		}
	})
	if got := f.partOf("app"); got != "copy-before: waits its turn: host h1 takes 1 at once; place 1 of 2 in its line" {
		t.Fatalf("the group's page says %q", got)
	}
	f.copied("db", 5)
	f.with(func(m *Manager) {
		m.queueTick()
		if app.State != "syncing" || waits.State != "ready" || m.Jobs["first"].State != "syncing" {
			t.Fatalf("db is through: app %s, the others %s and %s", app.State, m.Jobs["first"].State, waits.State)
		}
	})
}

// addTo: a machine of no group that has no copy yet. m.mu held.
func (f *groupFix) addTo(m *Manager, name, host string) *Job {
	j := firstCopy(f.t, m, name, "vmware", "", "manual")
	m.passStopped(j, true, "")
	m.Nodes["s-"+name].Machine.Host = host
	return j
}

// Once the group's first sources are off, a machine whose final copy broke off
// copies once more without waiting for anything, not for the machines of its
// group either.
func TestTheCopyBeforeTheFinalOneWaitsForNoMachineOfItsGroup(t *testing.T) {
	f := newGroupFix(t)
	db, app, _ := groupOf(f, "vmware", "keep", 100*time.Second)
	f.with(func(m *Manager) {
		m.Nodes["s-db"].Machine.Host, m.Nodes["s-app"].Machine.Host = "h1", "h1"
	})
	f.cutOver()
	f.with(func(m *Manager) {
		if app.State != "cutover" || db.State != "cutover" {
			t.Fatalf("not the case that is meant: app %s, db %s", app.State, db.State)
		}
		m.passDone(db, nil, "connection lost: EOF")
		db.RetryAt, db.ThenCutover = nil, true // retryFromTheCopy, and the copy waited for its source
		if err := m.startPass(db, false); err != nil || db.State != "syncing" {
			t.Fatalf("%v, %s: %q", err, db.State, db.Detail)
		}
	})
}

// A collector, or a Hyper-V host service, is not updated between the copies of
// a group's cutover: its machine that waits for its tier would find it away,
// with the sources of the other tiers off.
func TestNoUpdateOfACollectorInTheMiddleOfAGroupsCutover(t *testing.T) {
	f := newGroupFix(t)
	_, app, web := groupOf(f, "hyperv", "shutdown", 100*time.Second)
	col := &Collector{Name: "col1"}
	keeps := func() (s string) {
		f.with(func(m *Manager) {
			m.Nodes["s-app"].Via = "col1"
			m.Conns["hv"] = &Connection{Name: "hv", Kind: "hyperv", Collector: col}
			s = m.collectorKeep(col, true) + "|" + m.hostKeep(&Node{ID: "x", Name: "col1"})
		})
		return s
	}
	if got := keeps(); got != "|" {
		t.Fatalf("nothing runs: %q", got)
	}
	f.cutOver()
	f.with(func(m *Manager) {
		if web.State != "cutover" || app.State != "synced" {
			t.Fatalf("not the case that is meant: web %s, app %s", web.State, app.State)
		}
	})
	if got := keeps(); got != "the cutover of app runs|the cutover of app runs" {
		t.Fatalf("app waits for its tier: %q", got)
	}
}

// A machine of the group whose new VM still reads its new disks says so: the
// group's final copies wait for it.
func TestAGroupsPageSaysWhichNewDisksItWaitsFor(t *testing.T) {
	f := newGroupFix(t)
	groupOf(f, "vmware", "keep", 100*time.Second)
	f.with(func(m *Manager) {
		m.Nodes["r-app"].Status = blankStatus(&transfer.Blank{Left: 9 << 30, Total: 1 << 40})
	})
	f.cutOver()
	if got := f.partOf("app"); got != "waiting: "+disksUnread+" (9.0 GiB left)" || f.partOf("db") != "waiting: " {
		t.Fatalf("app %q, db %q", got, f.partOf("db"))
	}
}

// No ordinary copy is tried as one more at once beside a group's copy, as
// beside the copy before any cutover.
func TestNoTryBesideAGroupsCopy(t *testing.T) {
	for _, group := range []bool{false, true} {
		w := newPaceWorld(t)
		m := w.m
		m.mu.Lock()
		a, b := w.job("a", "esx01"), w.job("b", "esx01")
		w.start(a)
		if group {
			a.AppGroup, m.AppGroups = "shop", map[string]*AppGroup{"shop": {Name: "shop", Cut: &GroupCut{Phase: "copies-before", Members: map[string]*GroupMember{"a": {Name: "a"}}}}}
		}
		w.start(b)
		w.measure("vmware/esx01", 50, 10)
		m.queueTick()
		if got := b.State == "syncing"; got == group {
			t.Errorf("beside a group's copy %v: tried %v", group, got)
		}
		m.mu.Unlock()
	}
}
