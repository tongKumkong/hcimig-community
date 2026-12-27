package manager

import (
	"io"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// A cutover planned for the night, in a wave whose window ends in the night.
// Its first step is a copy (the last one is 20 hours old). Found by the
// accuracy review, 2026-12-24: the copy ended in the morning, and the final
// copy started then and shut the source down.
func lateRig(t *testing.T) (m *Manager, j *Job, src *Node) {
	m, _ = collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src = &Node{ID: "s", Kind: "agent", Name: "erp", LastSeen: time.Now(), Secret: "a", VMRef: "vm-7",
		Machine: &inventory.Machine{Hostname: "erp", Platform: "vmware"}, wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	memo := &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}, Changes: []string{"52 aa/7"}}
	j = &Job{ID: "j1", Name: "erp", SourceNode: "s", Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t", Wave: "w",
		Spec: &dest.VMSpec{Name: "erp"}, Memo: memo, PassNo: 1, Params: map[string]string{"change_record": RecordTrusted},
		Passes: []Pass{{OK: true, Start: time.Now().Add(-20 * time.Hour), Seconds: 100, Compared: 1 << 30}}}
	j.setAfter("shutdown")
	m.Jobs["j1"] = j
	end := time.Now().Add(8 * time.Hour) // 22:00 now, the window ends at 06:00
	at := time.Now().Add(-time.Second)
	m.Waves = map[string]*Wave{"w": {Name: "w", WindowEnd: &end}}
	j.CutoverPlan = &at
	return m, j, src
}

// later: d passes; every time the manager has written down is that much older.
func later(m *Manager, j *Job, d time.Duration) {
	back := func(t *time.Time) {
		if t != nil && !t.IsZero() {
			*t = t.Add(-d)
		}
	}
	if w := m.Waves[j.Wave]; w != nil {
		back(w.WindowStart)
		back(w.WindowEnd)
	}
	back(j.CutoverAsked)
	back(j.CutoverFor)
	back(j.CutoverUntil)
	back(j.CutoverPlan)
	back(j.ShadowAt)
	back(j.ShadowAsked)
	for i := range j.Passes {
		back(&j.Passes[i].Start)
	}
}

func finalOrders(src *Node) (n int) {
	for _, c := range src.queue {
		if c.Cmd == "sync" && c.Final {
			n++
		}
	}
	return n
}

func TestCutoverOfTheNightDoesNotStartInTheMorning(t *testing.T) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cutoverPlanTick()
	if j.State != "syncing" || !j.ThenCutover || j.CutoverFor == nil {
		t.Fatalf("not the case that is meant: %s then %v for %v", j.State, j.ThenCutover, j.CutoverFor)
	}
	// It is told as soon as the time is over, not when the copy ends.
	later(m, j, 50*time.Minute)
	m.cutoverPlanTick()
	if !j.ThenCutover || j.PlanMissed != nil {
		t.Fatalf("dropped within the hour of grace: %+v", j.PlanMissed)
	}
	later(m, j, 20*time.Minute)
	m.cutoverPlanTick()
	pm := j.PlanMissed
	if j.State != "syncing" || j.ThenCutover || j.CutoverFor != nil || pm == nil || pm.Asked || !strings.Contains(pm.Why, "was not finished 1h0m0s after that time") {
		t.Fatalf("an hour after its time: %s then %v missed %+v", j.State, j.ThenCutover, pm)
	}
	if k, c := notifyKind(m.jobRow(j, m.rowContext())); k != "cutover.missed" || c != "problem" {
		t.Fatalf("nobody is told: %q %q", k, c)
	}
	if !strings.Contains(logOf(j), "does not go on to its final copy by itself") || !strings.Contains(logOf(j), "The source keeps running, nothing was done to it") {
		t.Fatalf("the record does not say it: %v", j.Log)
	}
	later(m, j, 10*time.Hour)
	m.passDone(j, &transfer.SendResult{Memo: j.Memo}, "")
	if j.State != "synced" || finalOrders(src) != 0 {
		t.Fatalf("the morning after: %s, %d final copies ordered", j.State, finalOrders(src))
	}
}

// The copy ends before a round of the scheduler has looked: the same.
func TestLateCopyEndsBetweenTwoLooks(t *testing.T) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	far := time.Now().Add(-time.Second)
	j.CutoverPlan = &far
	m.cutoverPlanTick()
	later(m, j, 11*time.Hour) // the window ended three hours ago
	m.passDone(j, &transfer.SendResult{Memo: j.Memo}, "")
	if j.State != "synced" || finalOrders(src) != 0 || j.PlanMissed == nil {
		t.Fatalf("%s, %d final copies ordered, %+v", j.State, finalOrders(src), j.PlanMissed)
	}
}

// The manager was away for the night: its host failed at 22:10 and was
// repaired at 09:00. It takes the copy up again, and not the cutover.
func TestCutoverOfTheNightAfterTheManagerComesBack(t *testing.T) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	m.cutoverPlanTick()
	if j.State != "syncing" || !j.ThenCutover {
		t.Fatal("not the case that is meant")
	}
	later(m, j, 11*time.Hour)
	src.LastSeen = time.Now().Add(-11 * time.Hour)
	m.save()
	m.mu.Unlock()
	m.Close()
	old := restartResumeAfter
	restartResumeAfter = time.Millisecond
	defer func() { restartResumeAfter = old }()
	m2, err := New(Config{DataDir: m.cfg.DataDir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	m2.mu.Lock()
	j2, src2, rcv2 := m2.Jobs["j1"], m2.Nodes["s"], m2.Nodes["r"]
	src2.LastSeen, rcv2.LastSeen = time.Now(), time.Now()
	m2.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	m2.schedulerTick()
	m2.mu.Lock()
	defer m2.mu.Unlock()
	if j2.State != "syncing" || j2.ThenCutover || j2.PlanMissed == nil {
		t.Fatalf("after the restart: %s (%s) then %v missed %+v", j2.State, j2.Detail, j2.ThenCutover, j2.PlanMissed)
	}
	m2.passDone(j2, &transfer.SendResult{Memo: j2.Memo}, "")
	if j2.State != "synced" || finalOrders(src2) != 0 {
		t.Fatalf("%s, %d final copies ordered", j2.State, finalOrders(src2))
	}
}

// One a person started: its final copy follows within three hours, or within
// what was said and half as much again; and not after the wave's window.
func TestCutoverAPersonStartedWaitsOnlySoLong(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(m *Manager, j *Job)
		after time.Duration
		goes  bool
		why   string
	}{
		{"two hours", nil, 2 * time.Hour, true, ""},
		{"four hours, when minutes were said", nil, 4 * time.Hour, false, "was not finished after 3 h"},
		{"after the window it was started in", func(m *Manager, j *Job) { e := time.Now().Add(time.Hour); m.Waves["w"].WindowEnd = &e }, 2 * time.Hour, false, "the cutover window of wave w is over"},
		{"a compare that was said to take 20 hours", func(m *Manager, j *Job) {
			j.Params["change_record"], j.Passes[0].Seconds = RecordChecked, 20*3600
			delete(m.Waves, "w")
		}, 28 * time.Hour, true, ""},
		{"the same after two days", func(m *Manager, j *Job) {
			j.Params["change_record"], j.Passes[0].Seconds = RecordChecked, 20*3600
			delete(m.Waves, "w")
		}, 48 * time.Hour, false, "was not finished after 31 h"},
	} {
		m, j, src := lateRig(t)
		m.mu.Lock()
		j.CutoverPlan = nil
		if c.setup != nil {
			c.setup(m, j)
		}
		m.mu.Unlock()
		if err := m.Action("j1", "cutover", ""); err != nil {
			t.Fatal(c.name, err)
		}
		m.mu.Lock()
		if j.State != "syncing" || !j.ThenCutover || j.CutoverUntil == nil {
			t.Fatalf("%s: not the case that is meant: %s then %v until %v", c.name, j.State, j.ThenCutover, j.CutoverUntil)
		}
		later(m, j, c.after)
		m.passDone(j, &transfer.SendResult{Memo: j.Memo, Disks: []transfer.DiskStats{{Size: 1 << 30}}}, "")
		if c.goes != (j.State == "cutover") || c.goes != (finalOrders(src) == 1) {
			t.Errorf("%s: %s, %d final copies ordered; %+v", c.name, j.State, finalOrders(src), j.PlanMissed)
		}
		if pm := j.PlanMissed; !c.goes && (pm == nil || !pm.Asked || !strings.Contains(pm.Why, c.why)) {
			t.Errorf("%s: %+v", c.name, pm)
		}
		if c.goes && j.CutoverUntil != nil {
			t.Errorf("%s: a limit is left behind", c.name)
		}
		m.mu.Unlock()
	}
}

// Ahead of a planned cutover, what was written since the last copy is copied
// once, so that the cutover itself has minutes to bring over.
func TestCopyAheadOfAPlannedCutover(t *testing.T) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	copies := func() (n int) {
		for _, c := range src.queue {
			if c.Cmd == "sync" && !c.Final {
				n++
			}
		}
		return n
	}
	look := func() { m.cmpStarts = nil; m.compareTick() }
	// Three short copies so far: a day's writes take ten minutes.
	day := 24 * time.Hour
	j.Passes = []Pass{
		{OK: true, Start: time.Now().Add(-4 * day), Seconds: 7200, Compared: 1 << 40},
		{OK: true, Start: time.Now().Add(-3 * day), Seconds: 600, NotRead: 1},
		{OK: true, Start: time.Now().Add(-2 * day), Seconds: 600, NotRead: 1},
	}
	plan := time.Now().Add(2 * time.Hour)
	j.CutoverPlan = &plan
	// Two days and two hours since the last one: about 21 minutes, half again
	// and a quarter of an hour to spare: 47 minutes before the time.
	at := m.compareStartsNow()["j1"]
	if d := plan.Sub(at); d < 44*time.Minute || d > 50*time.Minute+startsEvery {
		t.Fatalf("it starts %s before the cutover", d)
	}
	if f := m.forecastFor(j); f == nil || f.CopyAt == nil || f.CompareAt != nil {
		t.Fatalf("the page is not told: %+v", f)
	}
	if v := m.planComparesLocked([]string{"j1"}); v.Count != 0 {
		t.Fatalf("counted as a compare of the whole disk: %+v", v)
	}
	look()
	if copies() != 0 {
		t.Fatal("too early")
	}
	later(m, j, 80*time.Minute)
	look()
	if copies() != 1 || j.State != "syncing" || j.ThenCutover || j.AuditNext || !strings.Contains(logOf(j), "ahead of the cutover planned for") {
		t.Fatalf("%d copies, %s, then %v: %v", copies(), j.State, j.ThenCutover, j.Log)
	}
	j.Passes[len(j.Passes)-1].NotRead = 1
	m.passDone(j, &transfer.SendResult{Memo: j.Memo, Disks: []transfer.DiskStats{{Size: 1 << 40, NotRead: 1}}}, "")
	later(m, j, 20*time.Minute)
	look()
	if copies() != 1 || j.State != "synced" || j.CutoverPlan == nil {
		t.Fatalf("a second copy ahead: %d, %s", copies(), j.State)
	}
	// Its time: the last minutes, then the final copy.
	later(m, j, 21*time.Minute)
	m.cutoverPlanTick()
	if copies() != 2 || !j.ThenCutover {
		t.Fatalf("at its time: %d copies, then %v, %s", copies(), j.ThenCutover, j.State)
	}
	m.passDone(j, &transfer.SendResult{Memo: j.Memo}, "")
	if j.State != "cutover" || finalOrders(src) != 1 {
		t.Fatalf("the cutover: %s, %d final copies", j.State, finalOrders(src))
	}
}

// Not for a machine whose copies repeat by themselves more often than that,
// nor for one that was copied a moment before; for an application group its
// own time counts.
func TestCopyAheadOnlyWhereItHelps(t *testing.T) {
	m, j, _ := lateRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	plan := time.Now().Add(3 * time.Hour)
	j.CutoverPlan = &plan
	need := func() bool { n, _ := m.catchUpAhead(j); return n }
	if !need() {
		t.Fatal("a last copy of 20 hours ago")
	}
	j.IntervalMin = 30
	if need() {
		t.Fatal("copied every half hour anyway")
	}
	j.IntervalMin = 1440
	if !need() {
		t.Fatal("copied once a day")
	}
	j.IntervalMin = 0
	j.Passes[0].Start = time.Now().Add(130 * time.Minute)
	if need() {
		t.Fatal("copied within the last hour")
	}
	j.Passes[0].Start = time.Now().Add(-20 * time.Hour)
	j.CutoverPlan = nil
	if need() {
		t.Fatal("no cutover is planned")
	}
	j.AppGroup = "shop"
	m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop", Plan: &plan}}
	if !need() || m.compareStartsNow()["j1"].IsZero() {
		t.Fatal("its application group's cutover is planned")
	}
	j.Params["catch_up"] = "off"
	if need() {
		t.Fatal("switched off for this machine")
	}
}

// The copy ahead of a planned cutover has just ended, and nothing more is needed for
// hours. The times that were worked out a moment before (for a page that is open) still
// said that it is due: one more copy began at once, also in hours without copies.
func TestNoSecondCopyAheadOfAPlannedCutover(t *testing.T) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	at := time.Now().Add(6 * time.Hour)
	j.CutoverPlan, j.Passes[0].Start = &at, time.Now().Add(-20*time.Hour)
	j.Passes = append(j.Passes, Pass{OK: true, Start: time.Now().Add(-2 * time.Minute), Seconds: 119, Compared: 1 << 30})
	m.cmpStarts, m.cmpStartsAt = map[string]time.Time{"j1": time.Now().Add(-2 * time.Minute)}, time.Now()
	if m.compareTick(); j.State != "synced" || len(ordersOf(src, "sync")) != 0 {
		t.Errorf("one more copy, 6 h before the cutover: %s\n%s", j.State, logOf(j))
	}
}
