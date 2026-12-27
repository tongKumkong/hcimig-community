package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// A cutover can be planned for a time (a maintenance window). At that time
// it starts by itself when the machine is copied and its source is online.
// When it is not, the manager waits, and after an hour drops the plan: a
// cutover meant for the night must not start the next morning.
func TestPlannedCutover(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t",
		Spec: &dest.VMSpec{Name: "j1"}, PassNo: 1, Passes: []Pass{{OK: true, Start: time.Now().Add(-200 * time.Second), Seconds: 100}}}
	m.Jobs["j1"] = j
	m.mu.Unlock()
	finals := func() (n int) {
		for _, c := range src.queue {
			if c.Cmd == "sync" && c.Final {
				n++
			}
		}
		return
	}
	said := func(s string) bool {
		for _, l := range j.Log {
			if strings.Contains(l, s) {
				return true
			}
		}
		return false
	}

	// Refused: the past, nonsense, too far away.
	for _, bad := range []string{time.Now().Add(-time.Minute).Format(time.RFC3339), "tonight", time.Now().Add(90 * 24 * time.Hour).Format(time.RFC3339)} {
		if err := m.Action("j1", "cutover-at", bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	// Planned for later: nothing happens before its time.
	at := time.Now().Add(2 * time.Hour)
	if err := m.Action("j1", "cutover-at", at.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.cutoverPlanTick()
	if j.CutoverPlan == nil || j.State != "synced" || finals() != 0 {
		t.Fatalf("started before its time: plan %v state %s", j.CutoverPlan, j.State)
	}
	// Cancelled.
	m.mu.Unlock()
	if err := m.Action("j1", "cutover-at", "off"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.CutoverPlan != nil {
		t.Fatal("not cancelled")
	}

	// Its time has come, but the source is offline: waits, says so once.
	past := time.Now().Add(-10 * time.Minute)
	j.CutoverPlan = &past
	src.LastSeen = time.Now().Add(-10 * time.Minute)
	m.cutoverPlanTick()
	m.cutoverPlanTick()
	if j.CutoverPlan == nil || j.State != "synced" || !said("the planned cutover waits: the source is not reporting in") {
		t.Fatalf("did not wait for the source: plan %v state %s log %q", j.CutoverPlan, j.State, j.Log)
	}
	if j.PlanWait != "the source is not reporting in" {
		t.Fatalf("why it waits is not on the job: %q", j.PlanWait)
	}
	waits := 0
	for _, l := range j.Log {
		if strings.Contains(l, "the planned cutover waits") {
			waits++
		}
	}
	if waits != 1 {
		t.Fatalf("said %d times that it waits, want once", waits)
	}
	// The source is back: the cutover starts by itself, the plan is used up.
	src.LastSeen = time.Now()
	m.cutoverPlanTick()
	if j.CutoverPlan != nil || j.State != "cutover" || finals() != 1 {
		t.Fatalf("did not start when the source came back: plan %v state %s finals %d", j.CutoverPlan, j.State, finals())
	}

	// Another machine is still not ready an hour after its time: dropped,
	// nothing started, and the record says so.
	j.State, src.queue = "failed", nil
	late := time.Now().Add(-cutoverPlanGrace - time.Minute)
	j.CutoverPlan = &late
	m.cutoverPlanTick()
	if j.CutoverPlan != nil || j.State != "failed" || finals() != 0 || !said("was not started within") {
		t.Fatalf("a late plan was not dropped: plan %v state %s log %q", j.CutoverPlan, j.State, j.Log)
	}
	// The page is told too, not only the record: what it waited for, and
	// for when it was planned; a new plan clears it.
	if pm := j.PlanMissed; pm == nil || !pm.At.Equal(late) || !strings.Contains(pm.Why, "not copied and ready") || j.PlanWait != "" {
		t.Fatalf("the missed plan is not kept: %+v wait %q", j.PlanMissed, j.PlanWait)
	}
	j.State = "synced"
	m.mu.Unlock()
	if err := m.Action("j1", "cutover-at", time.Now().Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.PlanMissed != nil {
		t.Fatal("a new plan must clear the missed one")
	}
	j.CutoverPlan = nil
	m.mu.Unlock()

	// Cutting over by hand drops a plan.
	m.mu.Lock()
	j.State = "synced"
	later := time.Now().Add(time.Hour)
	j.CutoverPlan = &later
	m.mu.Unlock()
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	if j.CutoverPlan != nil {
		t.Fatal("cutting over by hand left the plan in place")
	}
}

// Where planned cutovers stand is counted for Today and for the wave, and
// the list filters by it; a person clears the note of one that did not
// start by cancelling the plan.
func TestPlannedCutoversAreCounted(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	if m.Waves == nil {
		m.Waves = map[string]*Wave{}
	}
	m.Waves["w1"] = &Wave{Name: "w1"}
	for _, id := range []string{"p1", "p2", "p3", "p4", "p5"} {
		mapNode(m, id, "plan-"+id, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	ids := map[string]string{}
	for _, id := range []string{"p1", "p2", "p3", "p4", "p5"} {
		j, err := m.CreateJob(&Job{SourceNode: id, Destination: "hci-a", Wave: "w1"})
		if err != nil {
			t.Fatal(err)
		}
		ids[id] = j.ID
	}
	soon, past := time.Now().Add(2*time.Hour), time.Now().Add(-10*time.Minute)
	m.mu.Lock()
	for _, id := range ids {
		m.Jobs[id].State = "synced"
	}
	m.Jobs[ids["p1"]].CutoverPlan = &soon                                                                 // planned
	m.Jobs[ids["p2"]].CutoverPlan, m.Jobs[ids["p2"]].PlanWait = &past, "a copy is still running"          // waiting
	m.Jobs[ids["p3"]].PlanMissed = &PlanMiss{At: past, Why: "the source is not reporting in", When: past} // missed
	m.Jobs[ids["p5"]].CutoverPlan, m.Jobs[ids["p5"]].PlanHeld = &soon, "one of its disks is not copied"
	_, wc := m.waveState("w1")
	m.mu.Unlock()
	if wc.PlanHeld != 1 || wc.PlanWaiting != 1 || wc.PlanMissed != 1 || wc.Planned != 3 {
		t.Fatalf("the wave's counts: %+v", wc)
	}
	code, b := apiDo(t, m, "GET", srv.URL+"/api/summary", "")
	if code != 200 || !strings.Contains(string(b), `"plans":{"held":1,"missed":1,"planned":1,"waiting":1}`) {
		t.Fatalf("summary: %d %s", code, b)
	}
	code, b = apiDo(t, m, "GET", srv.URL+"/api/machines?plan=missed", "")
	if code != 200 || !strings.Contains(string(b), `"total":1`) || !strings.Contains(string(b), `"plan":"missed"`) || !strings.Contains(string(b), "plan-p3") {
		t.Fatalf("filter by plan: %d %s", code, b)
	}
	// Cancelling the plan clears the note; the record says a person did.
	if err := m.Action(ids["p3"], "cutover-at", "off"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j := m.Jobs[ids["p3"]]
	cleared := j.PlanMissed == nil && strings.Contains(strings.Join(j.Log, "\n"), "did not start was cleared by a person")
	m.mu.Unlock()
	if !cleared {
		t.Fatal("the note of a missed plan was not cleared")
	}
}

// The planned cutover of a machine that is paused does not start: its page and the messages say
// why, it starts when the machine is resumed in time, and when not it is dropped with that reason
// (before, its time went by and nobody was told).
func TestThePlannedCutoverOfAPausedMachine(t *testing.T) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.LastSeen = time.Now()
	past := time.Now().Add(-10 * time.Minute)
	j.CutoverPlan, j.Paused = &past, true
	m.cutoverPlanTick()
	m.cutoverPlanTick()
	if j.CutoverPlan == nil || j.State != "synced" || j.PlanWait != "it is paused: nothing starts by itself until it is resumed" ||
		strings.Count(strings.Join(j.Log, "\n"), "the planned cutover waits: it is paused") != 1 {
		t.Fatalf("plan %v, %s, waits %q\n%s", j.CutoverPlan, j.State, j.PlanWait, strings.Join(j.Log, "\n"))
	}
	gone := time.Now().Add(-cutoverPlanGrace - time.Minute)
	j.CutoverPlan = &gone
	m.cutoverPlanTick()
	if j.CutoverPlan != nil || j.State != "synced" || j.PlanMissed == nil || !strings.Contains(j.PlanMissed.Why, "it is paused") {
		t.Fatalf("an hour later: plan %v, %s, missed %+v", j.CutoverPlan, j.State, j.PlanMissed)
	}
	j.CutoverPlan, j.PlanMissed, j.Paused = &past, nil, false
	m.cutoverPlanTick()
	if j.State != "cutover" && !j.ThenCutover {
		t.Errorf("resumed in time: %s, waits %q", j.State, j.PlanWait)
	}
}
