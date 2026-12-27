package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// heldCount: how often the record says that a planned cutover will not start.
func heldCount(j *Job) (n int) {
	for _, l := range j.Log {
		if strings.Contains(l, "will not start as this machine is now") {
			n++
		}
	}
	return n
}

func rowOf(t *testing.T, m *Manager, j *Job) *machineRow {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobRow(j, m.rowContext())
}

// A cutover is planned for the night while nothing is in its way. A copy hours
// before it reads a volume without a shadow copy: the plan would be refused at
// its time. That is said at once, in the record, in the list and to the people
// who are told: once, whatever copies follow, and until the word is given.
func TestPlanThatWouldBeRefusedNeedsAPersonAtOnce(t *testing.T) {
	h := newHookSrv(t)
	m, _, _ := notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	defer func() { notifyRetry = old }()
	at := time.Now().Add(8 * time.Hour)
	j := &Job{ID: "a", Name: "a", SourceNode: "s", State: "synced", Destination: "manual", Spec: &dest.VMSpec{Name: "a"},
		Passes: []Pass{{OK: true, Start: time.Now().Add(-time.Minute), Seconds: 5}}}
	tick := func(state string, live *ShadowLive) {
		m.mu.Lock()
		j.State, j.ShadowLive = state, live
		m.cutoverPlanTick()
		m.save()
		m.mu.Unlock()
		m.testRound()
	}
	m.mu.Lock()
	m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	m.Jobs["a"] = j
	m.mu.Unlock()
	if err := m.Action("a", "cutover-at", at.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	tick("synced", nil)
	if r := rowOf(t, m, j); r.Group != "moving" || r.Turn != "auto" || r.Plan != "planned" || r.Cause != "" || heldCount(j) != 0 {
		t.Fatalf("planned, nothing in the way: %+v", r)
	}

	live := func(ago time.Duration) *ShadowLive {
		return &ShadowLive{Volumes: []string{"D: (no shadow copy: no room)"}, At: time.Now().Add(-ago)}
	}
	for i, c := range []struct {
		state string
		ago   time.Duration
	}{{"synced", 2 * time.Hour}, {"syncing", 2 * time.Hour}, {"synced", time.Hour}, {"synced", 0}} { // the copies after it read it the same way
		tick(c.state, live(c.ago))
		r := rowOf(t, m, j)
		if r.Group != "problem" || r.Turn != "you" || r.Cause != "plan-held" || r.Plan != "held" || !strings.Contains(r.Why, "the last copy of this machine") || !strings.Contains(r.Detail, "D: (no shadow copy: no room)") {
			t.Fatalf("%d: the row: %+v", i, r)
		}
		if heldCount(j) != 1 || !strings.Contains(j.PlanHeld, "D: (no shadow copy: no room)") || j.CutoverPlan == nil || j.PlanWait != "" {
			t.Fatalf("%d: said %d times, held %q, wait %q", i, heldCount(j), j.PlanHeld, j.PlanWait)
		}
	}
	msgs := h.msgs(t)
	if len(msgs) != 1 || msgs[0].Kind != "machine.waiting" || msgs[0].Category != "problem" || msgs[0].Cause != "plan-held" ||
		!strings.Contains(msgs[0].Text, "a needs you. "+causeText("plan-held")+". Planned for "+j.CutoverPlan.Format("2006-01-02 15:04")) || !strings.Contains(msgs[0].Text, "D: (no shadow copy: no room)") {
		t.Fatalf("told: %+v", msgs)
	}

	// The word is given: at once nothing is asked any more, and the plan stands.
	if err := m.Action("a", "accept-live", "yes"); err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, m, j); r.Group != "moving" || r.Turn != "auto" || r.Cause != "" || j.PlanHeld != "" || j.CutoverPlan == nil || !loggedIn(j, "nothing keeps the cutover planned for") {
		t.Fatalf("after the word: %+v, held %q", r, j.PlanHeld)
	}
	// Taken back, it is said again; a plan that is cancelled holds nothing.
	if err := m.Action("a", "accept-live", "no"); err != nil || j.PlanHeld == "" || heldCount(j) != 2 {
		t.Fatalf("the word taken back: %v, held %q, said %d times", err, j.PlanHeld, heldCount(j))
	}
	n := len(j.Log)
	if err := m.Action("a", "cutover-at", "off"); err != nil || j.PlanHeld != "" || len(j.Log) != n+1 {
		t.Fatalf("cancelled: %v, held %q, %q", err, j.PlanHeld, j.Log[n:])
	}
}

// The manager is started anew, for an update perhaps, while a planned cutover is
// held. That is not told once more; that the cutover then did not start is.
func TestHeldPlanFromBeforeTheStartStillTellsThatItWasMissed(t *testing.T) {
	h := newHookSrv(t)
	m, _, _ := notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	defer func() { notifyRetry = old }()
	look := func(at time.Time) []NotifyMessage {
		m.mu.Lock()
		m.Jobs["a"].CutoverPlan = &at
		m.cutoverPlanTick()
		m.cutoverPlanTick()
		m.mu.Unlock()
		m.testRound()
		return h.msgs(t)
	}
	m.mu.Lock()
	m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	m.Jobs["a"] = &Job{ID: "a", Name: "a", SourceNode: "s", State: "synced", Destination: "manual", Spec: &dest.VMSpec{Name: "a"},
		Passes: []Pass{{OK: true, Start: time.Now().Add(-time.Minute), Seconds: 5}}, ShadowLive: &ShadowLive{Volumes: []string{"D: (no shadow copy: no room)"}, At: time.Now()}}
	m.mu.Unlock()
	if msgs := look(time.Now().Add(time.Hour)); len(msgs) != 0 || rowOf(t, m, m.Jobs["a"]).Cause != causePlanHeld {
		t.Fatalf("at the first look: %+v", msgs)
	}
	if msgs := look(time.Now().Add(-cutoverPlanGrace - time.Minute)); len(msgs) != 1 || msgs[0].Kind != "cutover.missed" || !strings.HasPrefix(msgs[0].Text, "a: its cutover did not start: ") {
		t.Fatalf("not started: %+v", msgs)
	}
}

// What an application group's cutover would be refused for is said of the
// machine too: the group is not started for any of its machines then.
func TestGroupPlanThatWouldBeRefusedNeedsAPersonAtOnce(t *testing.T) {
	m, j, _ := winRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	at := time.Now().Add(8 * time.Hour)
	j.State, j.AppGroup = "synced", "shop"
	m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop", Plan: &at}}
	m.cutoverPlanTick()
	if j.PlanHeld != "" {
		t.Fatalf("held by %q", j.PlanHeld)
	}
	j.Unreadable = &UnreadableNote{Bytes: 4096}
	m.cutoverPlanTick()
	if r := m.jobRow(j, m.rowContext()); r.Group != "problem" || r.Turn != "you" || r.Cause != "plan-held" || !strings.HasPrefix(r.Why, "parts of its source could not be read") ||
		heldCount(j) != 1 || !loggedIn(j, "application group shop") {
		t.Fatalf("%+v, %q", r, j.Log)
	}
	// While the group cuts over, the group says what waits.
	m.AppGroups["shop"].Plan = nil
	m.cutoverPlanTick()
	if j.PlanHeld != "" {
		t.Fatalf("no plan, held by %q", j.PlanHeld)
	}
}

// Parts of the source that a copy could not read, with nobody's word for zeros
// in their place: the final copy would end in that, with the source off or its
// writes paused. A cutover planned for that machine is not started.
func TestPlannedCutoverWaitsForAWordAboutWhatWasNotRead(t *testing.T) {
	m, j, src := winRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	at := time.Now().Add(-time.Minute)
	j.State, j.CutoverPlan, j.Unreadable, src.LastSeen = "synced", &at, &UnreadableNote{Bytes: 4096}, time.Now()
	m.cutoverPlanTick()
	if j.State != "synced" || !strings.HasPrefix(j.PlanWait, "parts of its source could not be read") {
		t.Fatalf("%s, waits: %q", j.State, j.PlanWait)
	}
	j.Unreadable.Accepted = true
	m.cutoverPlanTick()
	if j.State != "cutover" && !j.ThenCutover {
		t.Fatalf("after the word: %s, waits: %q", j.State, j.PlanWait)
	}
}

// What the last copy could not read may be there again at the planned time: one
// more copy tries, while the source runs. Read, the cutover goes on by itself,
// the machine's own or its group's; if not, it waits for a person, and no copy
// after copy is started.
func TestWhatWasNotReadIsTriedOnceMoreAtThePlannedTime(t *testing.T) {
	for _, c := range []struct {
		name  string
		group bool
		errs  int64
	}{{"there again", false, 0}, {"still not", false, 1}, {"in a group, there again", true, 0}, {"in a group, still not", true, 1}} {
		m, j, src := lateRig(t)
		m.mu.Lock()
		orders := func() (copies, finals int) {
			for _, o := range src.queue {
				if o.Cmd == "sync" && o.Final {
					finals++
				} else if o.Cmd == "sync" {
					copies++
				}
			}
			return copies, finals
		}
		waits, tick := func() string { return j.PlanWait }, m.cutoverPlanTick
		if c.group {
			g := &AppGroup{Name: "shop", Plan: j.CutoverPlan}
			j.AppGroup, j.CutoverPlan, m.AppGroups = "shop", nil, map[string]*AppGroup{"shop": g}
			waits, tick = func() string { return g.PlanWait }, m.appGroupTick
		}
		j.Passes[0].Start, j.Unreadable = time.Now().Add(-3*time.Minute), &UnreadableNote{Bytes: 4096}
		tick()
		if n, f := orders(); n != 1 || f != 0 || j.State != "syncing" || j.ThenCutover || waits() == "" {
			t.Fatalf("%s: %d copies, %d final ones, %s, waits: %q", c.name, n, f, j.State, waits())
		}
		m.passDone(j, &transfer.SendResult{Memo: j.Memo, Disks: []transfer.DiskStats{{Size: 1 << 30, NotRead: 1, ReadErrors: c.errs}}}, "")
		for i := 0; i < 3; i++ {
			tick()
		}
		n, f := orders()
		if n != 1 || c.errs == 0 && (f != 1 || waits() != "") || c.errs != 0 && (f != 0 || j.State != "synced" || !strings.Contains(waits(), "parts of its source could not be read")) {
			t.Errorf("%s: %d copies, %d final ones, %s, waits: %q", c.name, n, f, j.State, waits())
		}
		m.mu.Unlock()
	}
}

// A machine that is copied is called ready. Where a cutover of it would be refused
// until a person has decided something, the list says that beside it before anybody
// orders one: on the row, as a filter, and as a count in its wave. Not when a planned
// cutover says it already, not after the word, and not for a machine that nothing
// holds.
func TestTheListSaysWhichReadyMachinesWaitForADecision(t *testing.T) {
	m, j, src := winRig(t)
	at := time.Now().Add(8 * time.Hour)
	for _, x := range []struct {
		what  string
		do    func()
		held  bool
		cause string
	}{
		{"nothing in the way", func() { j.State = "synced" }, false, ""},
		{"parts not read", func() { j.Unreadable = &UnreadableNote{Bytes: 4096} }, true, ""},
		{"a cutover is planned: that says it", func() { j.CutoverPlan = &at }, false, "plan-held"},
		{"not planned any more", func() { j.CutoverPlan = nil }, true, ""},
		{"copying: known again when it has ended", func() { j.State = "syncing" }, false, ""},
		{"copied, and the word is given", func() { j.State, j.Unreadable.Accepted = "synced", true }, false, ""},
		{"a volume read while it was in use", func() { j.ShadowLive = &ShadowLive{Volumes: []string{"D:"}} }, true, ""},
	} {
		m.mu.Lock()
		src.LastSeen, j.Wave = time.Now(), "w1"
		x.do()
		m.planHeldLook(j)
		r := m.jobRow(j, m.rowContext())
		_, one := m.waveState("w1")
		all := m.waveCountsAll()["w1"]
		m.mu.Unlock()
		n, says := 0, "no"
		if x.held {
			n, says = 1, "yes"
		}
		if r.ToDecide != x.held || r.dim("to_decide") != says || r.Cause != x.cause || one.ToDecide != n || all.ToDecide != n {
			t.Errorf("%s: %v (%s), cause %q, in the wave %d and %d", x.what, r.ToDecide, r.Group, r.Cause, one.ToDecide, all.ToDecide)
		}
	}
}
