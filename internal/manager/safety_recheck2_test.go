package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// Going back starts an old domain controller only on a word of its own.
func TestGoBackOfADomainController(t *testing.T) {
	f := newGroupFix(t)
	dc := f.add("dc01", "", 0, "shutdown", "vmware", "esx-1")
	f.with(func(m *Manager) {
		dc.State, dc.GuestRoles = "done", &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC}}}
	})
	err := f.m.Action("dc01", "go-back", "dc01")
	if err == nil || !strings.Contains(err.Error(), "USN rollback") || dc.State != "done" {
		t.Fatalf("went back without a word on it: %v, %s", err, dc.State)
	}
	if err := f.m.Action("dc01", "go-back", "other domain-controller"); err == nil {
		t.Fatal("another machine's name was taken")
	}
	if err := f.m.Action("dc01", "go-back", "dc01 domain-controller"); err != nil && strings.Contains(err.Error(), "USN") {
		t.Fatalf("with the word: %v", err)
	}
}

// The interval of a machine does not start a copy while its group cuts over.
func TestNoIntervalCopyDuringAGroupCutover(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	lone := f.add("lone", "", 0, "keep", "linux", "")
	f.with(func(m *Manager) {
		if m.groupKeepsCopies(app) {
			t.Fatal("no cutover runs")
		}
	})
	f.post("/api/app-groups/shop/cutover", "")
	f.with(func(m *Manager) {
		if !m.groupKeepsCopies(app) || m.groupKeepsCopies(lone) {
			t.Fatal("the group's machine, and only it, is left to the group")
		}
	})
}

// A planned cutover does not start after its hour of grace, nor after the
// window it was planned in; one planned outside the window by a person is
// not touched by that window.
func TestPlannedCutoverNeverStartsLate(t *testing.T) {
	f := newGroupFix(t)
	late := f.add("late", "", 0, "keep", "linux", "")
	over := f.add("over", "", 0, "keep", "linux", "")
	own := f.add("own", "", 0, "keep", "linux", "")
	f.with(func(m *Manager) {
		now := time.Now()
		end := now.Add(-time.Minute)
		m.Waves = map[string]*Wave{"w": {Name: "w", WindowEnd: &end}}
		a, b, c := now.Add(-cutoverPlanGrace-time.Minute), now.Add(-10*time.Minute), now.Add(-10*time.Second)
		late.CutoverPlan = &a
		over.Wave, over.CutoverPlan = "w", &b
		own.Wave, own.CutoverPlan = "w", &c
		m.cutoverPlanTick()
		for _, j := range []*Job{late, over} {
			if j.CutoverPlan != nil || j.PlanMissed == nil || j.State != "synced" || j.ThenCutover {
				t.Fatalf("%s: plan %v missed %v state %s", j.Name, j.CutoverPlan, j.PlanMissed, j.State)
			}
		}
		if own.PlanMissed != nil {
			t.Fatalf("own: %+v", own.PlanMissed)
		}
	})
	if f.finals("late")+f.finals("over") != 0 {
		t.Fatal("a final copy was ordered")
	}
}

// Each machine of a wave is counted once, "ready" means a whole copy, and a
// wave in which nothing moves by itself does not read "copying".
func TestWaveWords(t *testing.T) {
	now := time.Now()
	bad := func() *Job { return &Job{State: "failed", Passes: []Pass{{OK: true}, {}}} }
	first := func() *Job { return &Job{State: "ready", Paused: true, Passes: []Pass{{}}} }
	for _, c := range []struct {
		what  string
		jobs  []*Job
		state string
	}{
		{"all failed", []*Job{bad(), bad()}, "stopped"},
		{"paused in the first copies", []*Job{first(), first()}, "stopped"},
		{"one copies on", []*Job{bad(), {State: "syncing"}}, "copying"},
		{"failed, asked for again, waits its turn", []*Job{{State: "failed", QueuedAt: &now, Passes: []Pass{{}}}}, "copying"},
		{"failed, tries again by itself", []*Job{{State: "failed", RetryAt: &now, Passes: []Pass{{}}}}, "copying"},
		{"copied", []*Job{{State: "synced"}, {State: "done"}}, "ready"},
		{"ready beside a problem", []*Job{{State: "synced"}, bad()}, "stopped"},
		{"not started", []*Job{{State: "new"}}, "planned"},
	} {
		var n waveCounts
		for _, j := range c.jobs {
			n.add(j, false, nil, "")
		}
		if got := waveStateOf(n); got != c.state {
			t.Errorf("%s: %s, want %s (%+v)", c.what, got, c.state, n)
		}
		if n.New+n.Copying+n.Ready+n.CuttingOver+n.Done+n.Problems != n.Machines {
			t.Errorf("%s: a machine is counted twice or not at all: %+v", c.what, n)
		}
	}
	if copyWaits(&Job{State: "failed", QueuedAt: &now, HookHold: &HookHold{}}) {
		t.Error("a held cutover is a person's turn, whatever is queued")
	}
}
