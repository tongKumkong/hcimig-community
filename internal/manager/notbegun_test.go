package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// provesOrders is a destination that takes orders and begins none while why is set.
type provesOrders struct {
	*groupDriver
	why     error
	refuses error  // what it says to ProveOrders instead
	during  func() // what happens while it is asked
	asked   chan bool
}

func (d *provesOrders) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	if d.why != nil {
		return d.why
	}
	return d.groupDriver.BootDisk(vm, o)
}

func (d *provesOrders) ProveOrders(vm *dest.VM) error {
	d.asked <- true
	if d.during != nil {
		d.during()
	}
	if d.refuses != nil {
		return d.refuses
	}
	return d.why
}

// SCP took every order for hours and began none. The first cutover finds it out with its
// source off; the others wait for the platform with nothing done to theirs, and go on by
// themselves.
func TestAPlatformThatTakesOrdersAndBeginsNone(t *testing.T) {
	was := ordersAgain
	ordersAgain = time.Minute
	defer func() { ordersAgain = was }()
	a := newAgain(t, "linux")
	web := a.add("web", "", 0, "shutdown", "linux", "esx-1")
	drv := &provesOrders{groupDriver: a.drv, asked: make(chan bool, 9)}
	dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
	drv.why = &dest.NotBegunError{Err: errors.New("SCP took this order twice and in 2m0s did not begin it.")}
	tick := func(at time.Time) (waits string) {
		a.with(func(m *Manager) {
			for _, id := range []string{"s-db", "r-db", "s-web", "r-web"} {
				m.Nodes[id].LastSeen = time.Now()
			}
			m.ordersTick(at)
			m.cutoverPlanTick()
			waits = web.PlanWait
		})
		return waits
	}
	// A cutover for now is ordered before anybody knows, and one is planned.
	a.with(func(*Manager) { a.src.VMRef, a.src.Knows, a.src.LastSeen = "", nil, time.Now() })
	a.do("cutover", "")
	a.takes()
	a.says(Report{Done: true, Result: goodFinal()})
	if st, d := a.state(); st != "failed" || a.j.FailedStep != "boot.switch-to-disk" || !strings.Contains(d, "did not begin it") || !strings.Contains(d, "Nothing was done to the source") {
		t.Fatalf("the first one: %s %q", st, d)
	}
	a.with(func(m *Manager) {
		if rs := m.ordersRole(web); len(rs) != 1 || !strings.Contains(rs[0].Note, "takes orders and does not begin them") || !strings.Contains(rs[0].Note, "nothing is done to the source before") {
			t.Errorf("the dialog of the other one: %+v", rs)
		}
		m.Nodes["s-web"].VMRef, m.Nodes["s-web"].Knows = "", nil
		yesterday := time.Now().Add(-24 * time.Hour)
		web.CutoverFor = &yesterday // of an earlier cutover, which failed
		m.Nodes["s-web"].LastSeen, m.Nodes["r-web"].LastSeen = time.Now(), time.Now()
	})
	// Ordered for now, the other one waits as a planned one does.
	if err := a.m.Action("web", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	a.with(func(m *Manager) {
		if web.State != "synced" || !web.orderedNow() || !strings.Contains(web.PlanWait, "does not begin them") || len(m.Nodes["s-web"].queue) != 0 {
			t.Fatalf("the other one: %s %q, plan %v, orders %v", web.State, web.PlanWait, web.CutoverPlan, m.Nodes["s-web"].queue)
		}
	})
	if w := tick(time.Now()); !strings.Contains(w, "does not begin them") || len(drv.asked) != 0 {
		t.Fatalf("at once: %q, asked %d times", w, len(drv.asked))
	}
	answered := func() {
		<-drv.asked
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			asking := false
			a.with(func(m *Manager) {
				for _, h := range m.OrdersStuck {
					asking = asking || h.asking
				}
			})
			if !asking {
				return
			}
		}
		t.Fatal("the platform was asked, and nothing came of it")
	}
	tick(time.Now().Add(2 * time.Minute))
	answered()
	if w := tick(time.Now()); !strings.Contains(w, "does not begin them") {
		t.Fatalf("it still does not, and the other one goes on: %q", w)
	}
	drv.why = nil
	tick(time.Now().Add(2 * time.Minute))
	answered()
	tick(time.Now())
	a.with(func(m *Manager) {
		if web.State != "syncing" && web.State != "cutover" || len(m.OrdersStuck) != 0 {
			t.Fatalf("it begins them again: %s %q %q", web.State, web.Detail, web.PlanWait)
		}
	})
}

// stuck: a platform that takes orders and begins none. The cutover of db has found it out,
// and those of three others are due.
type stuck struct {
	*again
	drv *provesOrders
	web []*Job
}

func newStuck(t *testing.T) *stuck {
	t.Helper()
	a := newAgain(t, "linux")
	s := &stuck{again: a, drv: &provesOrders{groupDriver: a.drv, asked: make(chan bool, 99), why: &dest.NotBegunError{Err: errors.New("not begun")}}}
	dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return s.drv, nil })
	for _, n := range []string{"web-1", "web-2", "web-3"} {
		s.web = append(s.web, a.add(n, "", 0, "shutdown", "linux", "esx-1"))
	}
	a.with(func(m *Manager) {
		at := time.Now().Add(-time.Second)
		for _, j := range s.web {
			j.CutoverPlan = &at
		}
		a.j.State, a.j.FailedStep = "failed", "boot.switch-to-disk"
		m.ordersDone(a.j, s.drv.why)
	})
	return s
}

// behind: j's last copy was long ago, so a cutover makes one more before the final copy.
func (s *stuck) behind(j *Job) {
	s.with(func(*Manager) {
		j.Memo = &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}, Changes: []string{"52 aa/7"}}
		j.Params = map[string]string{"change_record": RecordTrusted}
		j.Passes = []Pass{{OK: true, Start: time.Now().Add(-100 * time.Minute), Seconds: 1000, Changed: 95000 << 20, Compared: 2 << 40}}
	})
}

// round is what a round of the scheduler does about it, so much later. It returns the others
// whose cutover is on its way after it.
func (s *stuck) round(later time.Duration) (cut []*Job) {
	s.t.Helper()
	asking := true
	s.with(func(m *Manager) {
		for _, n := range m.Nodes {
			n.LastSeen = time.Now()
		}
		m.ordersTick(time.Now().Add(later))
	})
	for end := time.Now().Add(5 * time.Second); asking && time.Now().Before(end); time.Sleep(time.Millisecond) {
		s.with(func(m *Manager) {
			asking = false
			for _, h := range m.OrdersStuck {
				asking = asking || h.asking
			}
		})
	}
	s.with(func(m *Manager) {
		m.cutoverPlanTick()
		for _, j := range s.web {
			if j.State == "cutover" || j.ThenCutover {
				cut = append(cut, j)
			}
		}
	})
	return cut
}

// through ends the copies of j's cutover, up to the order for its new VM.
func (s *stuck) through(j *Job) {
	s.t.Helper()
	s.with(func(m *Manager) {
		if j.State == "syncing" {
			m.passDone(j, &transfer.SendResult{}, "")
		}
	})
	s.finish(j.ID, "")
}

// The machine that found it out goes on: its new VM is restarted from the boot image and
// copied to again, somebody removes it, or SCP does not take the order for it. Nothing of
// that says that SCP begins orders again. Until 2026-12-26 all the others then started at
// once, and each found the same out with its source off.
func TestOneCutoverFindsItOutForTheOthers(t *testing.T) {
	for what, c := range map[string]struct {
		does       func(s *stuck)
		cut, asked int
	}{
		"its new VM is just restarted": {func(s *stuck) { s.j.busy = "restarting the new VM from the current boot image" }, 0, 0},
		"it is cut over again":         {func(s *stuck) { s.j.State = "cutover" }, 0, 0},
		"it is copied again":           {func(s *stuck) { s.j.State = "syncing" }, 0, 1},
		"it was copied again":          {func(s *stuck) { s.j.State = "synced" }, 0, 1},
		"it was removed":               {func(s *stuck) { delete(s.m.Jobs, "db") }, 1, 0},
		"it goes to another platform": {func(s *stuck) {
			s.m.Dests["other"] = &Destination{Name: "other", Driver: s.kind}
			s.j.Destination = "other"
		}, 1, 0},
		"the order for it is not taken": {func(s *stuck) { s.drv.refuses = errors.New("HTTP 400: not now") }, 1, 1},
		"another order is begun while it is asked": {func(s *stuck) {
			s.drv.during = func() { s.with(func(m *Manager) { m.ordersDone(s.web[0], nil); s.drv.why = nil }) }
		}, 3, 1},
	} {
		s := newStuck(t)
		s.with(func(*Manager) { c.does(s) })
		cut := s.round(time.Hour)
		if len(cut) != c.cut || len(s.drv.asked) != c.asked {
			t.Errorf("%s: %d of the others are cutting over, want %d; asked %d times, want %d", what, len(cut), c.cut, len(s.drv.asked), c.asked)
			continue
		}
		if c.cut != 1 {
			continue
		}
		// It finds the same out, and is the one that is asked from then on.
		s.drv.refuses = nil
		first := cut[0]
		s.through(first)
		if first.State != "failed" || len(s.round(0)) != 0 || len(s.round(2*time.Hour)) != 0 {
			t.Fatalf("%s: %s is %s (%s), and the others did not wait for it", what, first.ID, first.State, first.Detail)
		}
		s.drv.why = nil
		if cut = s.round(3 * time.Hour); len(cut) != 2 {
			t.Errorf("%s: it begins orders again, and %d of the 2 others go on", what, len(cut))
		}
	}
}

// They wait for this error only, and not for good: an order that was carried out ends it, and
// so does a day on which nobody could be asked and no cutover came.
func TestOrdersAreNotHeldForGood(t *testing.T) {
	s := newStuck(t)
	s.with(func(m *Manager) {
		held := func(what string, want bool) {
			t.Helper()
			if got := len(m.OrdersStuck) != 0; got != want {
				t.Errorf("%s: held: %v, want %v", what, got, want)
			}
		}
		m.ordersDone(s.web[0], errors.New("another error"))
		held("another error of another machine", true)
		m.ordersDone(s.web[0], nil)
		held("an order was carried out", false)
		m.ordersDone(s.j, errors.New("another error"))
		held("another error", false)
		m.ordersDone(s.j, s.drv.why)
		delete(m.Jobs, "db")
		for _, after := range []time.Duration{time.Hour, 2 * time.Hour, 23 * time.Hour} {
			m.ordersTick(time.Now().Add(after))
			held("nobody to ask after "+after.String(), true)
		}
		m.ordersTick(time.Now().Add(26 * time.Hour))
		held("nobody to ask for a day", false)
	})
}

// Where the manager is restarted meanwhile, it still knows it.
func TestARestartDoesNotForgetWhoBeginsNoOrders(t *testing.T) {
	s := newStuck(t)
	s.with(func(m *Manager) { m.save() })
	s.m.Close()
	s.m, _ = collectorManager(t, s.dir)
	s.with(func(m *Manager) {
		for i, j := range s.web {
			s.web[i] = m.Jobs[j.ID]
		}
	})
	if cut := s.round(0); len(cut) != 0 {
		t.Fatalf("%d cutovers started with the manager", len(cut))
	}
	if s.drv.why = nil; len(s.round(time.Hour)) != 3 {
		t.Fatal("it begins orders again, and they do not go on")
	}
}

// Most cutovers of a wave have copies before the final one. One of the others finds it out
// meanwhile: the final copy, for which the source goes off, waits.
func TestTheFinalCopyWaitsForOrdersToo(t *testing.T) {
	for _, planned := range []bool{false, true} {
		s := newStuck(t)
		j := s.web[0]
		at := *j.CutoverPlan
		s.behind(j)
		s.with(func(m *Manager) {
			stuck := m.OrdersStuck
			m.OrdersStuck = nil // not known yet
			if !planned {
				j.CutoverPlan = nil
			}
			s.web[1].CutoverPlan, s.web[2].CutoverPlan = nil, nil
			if planned {
				m.cutoverPlanTick()
			} else if err := m.startCutover(j); err != nil {
				t.Fatal(err)
			}
			if j.State != "syncing" || !j.ThenCutover {
				t.Fatalf("no copy comes first: %s %q", j.State, j.Detail)
			}
			m.OrdersStuck = stuck
			if !planned {
				at = time.Now().Add(-30 * time.Minute)
				j.CutoverAsked = &at
			}
		})
		s.copied(j.ID, 0)
		s.with(func(m *Manager) {
			if j.State != "synced" || j.CutoverPlan == nil || !strings.Contains(j.PlanWait, "does not begin them") {
				t.Fatalf("planned %v: %s %q, plan %v, waits for %q", planned, j.State, j.Detail, j.CutoverPlan, j.PlanWait)
			}
			if !j.CutoverPlan.Equal(at) || planned == j.orderedNow() {
				t.Errorf("planned %v: its time is %v, was %v", planned, j.CutoverPlan, at)
			}
			// A person's cutover was to have its final copy within three hours.
			if left := time.Until(j.planUntil(*j.CutoverPlan)).Round(time.Hour); left != map[bool]time.Duration{true: time.Hour, false: 3 * time.Hour}[planned] {
				t.Errorf("planned %v: it waits for up to %s", planned, left)
			}
		})
		if len(s.round(0)) != 0 {
			t.Fatal("it did not wait")
		}
		if s.drv.why = nil; len(s.round(time.Hour)) != 1 {
			t.Fatalf("planned %v: it begins orders again, and the cutover does not go on: %s %q", planned, j.State, j.PlanWait)
		}
	}
}

// An application group: found out while its copies run, none of its sources goes off.
func TestAGroupWaitsForOrdersBeforeItsFirstSource(t *testing.T) {
	s := newStuck(t)
	names := []string{"shop-db", "shop-web"}
	for i, n := range names {
		s.behind(s.add(n, "shop", i+1, "shutdown", "linux", "host-"+n))
	}
	s.with(func(m *Manager) {
		stuck := m.OrdersStuck
		m.OrdersStuck = nil // not known yet
		if _, err := m.startGroupCutover(m.AppGroups["shop"], "test", false); err != nil {
			t.Fatal(err)
		}
		m.OrdersStuck = stuck
	})
	if s.orders(names[0])+s.orders(names[1]) != "cc" {
		t.Fatalf("no copies come first: %q %q", s.orders(names[0]), s.orders(names[1]))
	}
	for _, n := range names {
		s.copied(n, 5)
	}
	for i := 0; i < 3; i++ {
		s.tick()
	}
	s.with(func(m *Manager) {
		c := m.AppGroups["shop"].Cut
		if c.Phase != "copies-before" {
			t.Fatalf("its final copies begin: %s", c.Phase)
		}
		if w := m.memberWaits(c, c.Members[names[0]], m.Jobs[names[0]]); !strings.Contains(w, "does not begin them") {
			t.Errorf("the group does not say what it waits for: %q (%s)", w, c.Phase)
		}
	})
	s.drv.why = nil
	s.round(time.Hour)
	s.until("it begins orders again, and the group goes on", func(m *Manager) bool { return m.Jobs["shop-web"].State == "cutover" })
}

// Found out while a group is at its final copies, its next source does not go off. A person
// is told at once, because the application may be down already.
func TestAGroupIsToldAtOnceThatOrdersAreNotBegun(t *testing.T) {
	s := newStuck(t)
	for i, n := range []string{"shop-db", "shop-web"} {
		s.add(n, "shop", i+1, "shutdown", "vmware", "host-"+n)
	}
	s.with(func(m *Manager) {
		stuck := m.OrdersStuck
		m.OrdersStuck = nil // not known yet
		if _, err := m.startGroupCutover(m.AppGroups["shop"], "test", false); err != nil {
			t.Fatal(err)
		}
		m.OrdersStuck = stuck
	})
	if s.finals("shop-web") != 1 || s.finals("shop-db") != 0 {
		t.Fatalf("final copies: %d of shop-web, %d of shop-db (%s)", s.finals("shop-web"), s.finals("shop-db"), s.phase("shop"))
	}
	s.offSaid("shop-web")
	s.until("the group is held", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil })
	s.with(func(m *Manager) {
		h, db := m.AppGroups["shop"].Cut.Hold, m.Jobs["shop-db"]
		if h.Job != "shop-db" || !strings.Contains(h.Text, "does not begin them") || db.State != "synced" || db.CutoverPlan != nil {
			t.Errorf("held for %s: %q; shop-db is %s, plan %v", h.Job, h.Text, db.State, db.CutoverPlan)
		}
	})
	if s.finals("shop-db") != 0 {
		t.Error("the final copy of shop-db was ordered")
	}
}

// Where a group is the one that goes first, all its machines go. The others wait for it, and
// are let go as soon as the platform begins the order that it gets meanwhile.
func TestAGroupGoesFirstAsOne(t *testing.T) {
	s := newStuck(t)
	names := []string{"shop-db", "shop-web"}
	for i, n := range names {
		s.add(n, "shop", i+1, "keep", "linux", "host-"+n)
	}
	s.with(func(m *Manager) {
		delete(m.Jobs, "db")
		for _, j := range s.web {
			j.CutoverPlan = nil
		}
		m.ordersTick(time.Now().Add(time.Hour)) // nobody to ask
		if _, err := m.startGroupCutover(m.AppGroups["shop"], "test", false); err != nil {
			t.Fatal(err)
		}
	})
	s.until("all its machines go", func(m *Manager) bool {
		return m.AppGroups["shop"].Cut.Hold == nil && m.Jobs[names[0]].State == "cutover" && m.Jobs[names[1]].State == "cutover"
	})
	if err := s.m.Action("web-1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	s.with(func(m *Manager) {
		if j := s.web[0]; j.State != "synced" || !strings.Contains(j.PlanWait, "Another cutover goes first") {
			t.Errorf("the other one: %s, waits for %q", j.State, j.PlanWait)
		}
	})
}

// The one that goes first has copies before its final one. The order that changes nothing is
// for its new VM then, so the others need not wait for its end. Not in its final copy: its
// own order comes after that.
func TestTheFirstOneIsAskedWhileItIsCopied(t *testing.T) {
	for _, meanwhile := range []bool{true, false} {
		s := newStuck(t)
		s.with(func(m *Manager) {
			delete(m.Jobs, "db")
			m.ordersTick(time.Now().Add(time.Hour)) // nobody to ask
		})
		for _, j := range s.web {
			s.behind(j)
		}
		cut := s.round(0)
		if len(cut) != 1 || cut[0].State != "syncing" {
			t.Fatalf("%d started", len(cut))
		}
		first := cut[0]
		if cut = s.round(time.Hour); len(cut) != 1 {
			t.Fatalf("it still begins none, and %d are on their way", len(cut))
		}
		s.drv.refuses = errors.New("HTTP 400: the VM runs")
		if cut = s.round(2 * time.Hour); len(cut) != 1 {
			t.Fatalf("this says nothing, and %d are on their way", len(cut))
		}
		s.drv.refuses, s.drv.why = nil, nil
		if !meanwhile {
			if s.copied(first.ID, 0); first.State != "cutover" {
				t.Fatalf("it does not go on to its final copy: %s %q", first.State, first.PlanWait)
			}
			if cut = s.round(3 * time.Hour); len(cut) != 1 {
				t.Fatalf("it was asked in the middle of a final copy: %d are on their way", len(cut))
			}
			s.finish(first.ID, "")
		}
		if s.round(4 * time.Hour); s.web[0].CutoverPlan != nil || s.web[1].CutoverPlan != nil || s.web[2].CutoverPlan != nil {
			t.Fatalf("meanwhile %v: it begins orders again, and not all of the others go on", meanwhile)
		}
	}
}
