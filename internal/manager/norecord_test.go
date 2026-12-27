package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// noRecRig: a Hyper-V VM of 4 TiB whose copies went by Hyper-V's record of
// writes. A compare of the whole disk takes 13 hours; it is shut down for
// the final copy. The last copy ended two minutes ago.
func noRecRig(t *testing.T) (*Manager, *Job, *Node) {
	t.Helper()
	m, _ := collectorManager(t, t.TempDir())
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s", Kind: "agent", Name: "erp", LastSeen: now, Secret: "a", VMRef: "vm-7",
		Machine: &inventory.Machine{Hostname: "erp", Platform: "hyperv", Tracking: &inventory.Tracking{Short: true, How: "Hyper-V resilient change tracking", Proven: true},
			Disks: []inventory.Disk{{Name: "erp.vhdx", Size: 4 << 40}}}, wake: make(chan struct{}, 1)}
	m.Nodes["s"] = src
	m.Nodes["r"] = &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: now, Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	return m, noRecJob(m), src
}

// noRecJob gives m that VM's job, as new. m.mu held.
func noRecJob(m *Manager) *Job {
	now := time.Now()
	j := &Job{ID: "j1", Name: "erp", SourceNode: "s", Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t",
		Spec: &dest.VMSpec{Name: "erp"}, Memo: leaves(true).Memo, PassNo: 2, Params: map[string]string{"change_record": RecordTrusted},
		Passes: []Pass{{OK: true, Start: now.Add(-40 * time.Hour), Seconds: 13 * 3600, Compared: 4 << 40},
			{OK: true, Start: now.Add(-3 * time.Minute), Seconds: 60, NotRead: 4 << 40, Compared: 4 << 40}}}
	j.setAfter("shutdown")
	m.Jobs["j1"] = j
	return j
}

// leaves: the end of a copy that left a record of what is written from then
// on, or none.
func leaves(record bool) *transfer.SendResult {
	mm := &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"rct:1"}, Sizes: []int64{4 << 40}, Changes: []string{"rct:1"}}
	d := transfer.DiskStats{Size: 4 << 40, Blocks: 4 << 20}
	if !record {
		mm.Tokens, mm.Changes = []string{""}, []string{""}
	}
	return &transfer.SendResult{Memo: mm, Disks: []transfer.DiskStats{d}}
}

// short: that copy itself still went by the record of the one before.
func short(res *transfer.SendResult) *transfer.SendResult {
	res.Disks[0].NotRead = 4<<20 - 10
	return res
}

// brought: that copy sent so much as changed.
func brought(res *transfer.SendResult, bytes int64) *transfer.SendResult {
	res.Disks[0].SentBytes = bytes
	return res
}

// copyEnds: a copy of j ran for d and ended with res. m.mu held.
func copyEnds(t *testing.T, m *Manager, j *Job, src *Node, d time.Duration, res *transfer.SendResult) {
	t.Helper()
	if j.State != "syncing" {
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
	}
	src.queue = nil
	src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
	later(m, j, d)
	m.passDone(j, res, "")
}

func lastSync(src *Node) string {
	for i := len(src.queue) - 1; i >= 0; i-- {
		if c := src.queue[i]; c.Cmd == "sync" {
			return map[bool]string{true: "final", false: "copy"}[c.Final]
		}
	}
	return "none"
}

// The last copy left no record: a cutover makes one more while the source
// serves, and says so before; with a record again the final copy follows,
// after a round when the source wrote much during that copy, and at once when
// it did not.
func TestACutoverAfterACopyWithoutARecordCopiesFirst(t *testing.T) {
	for _, wrote := range []int64{0, 40 << 30} {
		copiesFirst(t, wrote)
	}
}

func copiesFirst(t *testing.T, wrote int64) {
	m, j, src := noRecRig(t)
	m.mu.Lock()
	copyEnds(t, m, j, src, 2*time.Minute, short(leaves(false)))
	f := m.forecastFor(j)
	s := m.shortCutover(src, j)
	m.mu.Unlock()
	if f.Reads != "all" || !f.CompareFirst || f.CompareSeconds != 13*3600 || !strings.Contains(f.Why, "left no record") {
		t.Errorf("the dialog says %+v", f)
	}
	if !strings.Contains(s.Why, "compares the whole disks once") {
		t.Errorf("the page says %q", s.Why)
	}
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if got := lastSync(src); got != "copy" || !j.ThenCutover {
		t.Fatalf("the cutover began with the %s copy, 13 hours with the source shut down", got)
	}
	copyEnds(t, m, j, src, time.Hour, brought(leaves(true), wrote))
	if wrote > 0 {
		if got := lastSync(src); got != "copy" || !j.ThenCutover || j.AuditNext {
			t.Fatalf("%d GiB written in that hour are not brought over first: the %s copy, compares everything: %v", wrote>>30, got, j.AuditNext)
		}
		copyEnds(t, m, j, src, time.Minute, brought(short(leaves(true)), wrote/60))
	}
	if got := lastSync(src); got != "final" || j.State != "cutover" {
		t.Errorf("%d GiB written, and with a record again the final copy did not follow: %s, %s", wrote>>30, got, j.State)
	}
}

// A VM that was switched off at its last copy and was started since: that copy noted that
// nothing is written on it, and its final copy went over the whole disks with the source
// off again. They are compared before that, while it runs, and the dialog says so; while it
// is still off, nothing is read; and where no record can be kept, the time is said as it is.
func TestAMachineThatWasOffAtItsLastCopyAndRunsNow(t *testing.T) {
	for _, c := range []struct {
		power  string
		record bool
		steps  string
		reads  string
	}{
		{"on", true, "compare,final", "all"},
		{"off", true, "final", "unchanged"},
		{"", true, "final", "unchanged"}, // nothing is known of it
		{"on", false, "final", "all"},
	} {
		m, j, src := noRecRig(t)
		m.mu.Lock()
		if !c.record {
			src.Machine.Tracking = &inventory.Tracking{How: "none"}
		}
		j.Memo = &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"off:1"}, Sizes: []int64{4 << 40}, Changes: []string{""}}
		last := &j.Passes[len(j.Passes)-1]
		last.Unchanged, last.NotRead, last.SourceOff, last.Seconds = true, 0, true, 5
		src.Power, src.PowerAt = c.power, time.Now()
		k, f, s := m.cutoverCheckOf(j), m.forecastFor(j), m.shortCutover(src, j)
		m.mu.Unlock()
		what := fmt.Sprintf("power %q, record %v", c.power, c.record)
		if got := strings.Join(k.Steps, ","); got != c.steps || s.Reads != c.reads || s.Short != (c.reads == "unchanged" || c.record) {
			t.Errorf("%s: the steps %s, the page says it reads %q, short %v: %s", what, got, s.Reads, s.Short, s.Why)
		}
		first := c.steps != "final"
		if f.CompareFirst != first || first && (f.CompareSeconds != 13*3600 || f.Seconds > 600 || !strings.Contains(f.Why, "switched off at the last copy and runs now")) || !c.record && (f.Reads != "all" || f.Seconds < 13*3600) {
			t.Errorf("%s: the dialog says %+v", what, f)
		}
		if !first {
			continue
		}
		if err := m.Action("j1", "cutover", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if got := lastSync(src); got != "copy" || !j.ThenCutover {
			t.Fatalf("the cutover began with the %s copy, 13 hours with the source shut down", got)
		}
		copyEnds(t, m, j, src, 13*time.Hour, leaves(true))
		for i := 0; i < 5 && lastSync(src) == "copy"; i++ { // rounds, for what was written in those hours
			copyEnds(t, m, j, src, time.Minute, short(leaves(true)))
		}
		if got := lastSync(src); got != "final" || j.State != "cutover" {
			t.Errorf("with a record again the final copy did not follow: %s, %s", got, j.State)
		}
		m.mu.Unlock()
	}
}

// That copy left none either: 13 hours with the source shut down begin only
// on a person's word, who then sees them.
func TestALongFinalCopyWaitsForAPerson(t *testing.T) {
	m, j, src := noRecRig(t)
	m.mu.Lock()
	copyEnds(t, m, j, src, 2*time.Minute, short(leaves(false)))
	m.mu.Unlock()
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	copyEnds(t, m, j, src, 2*time.Hour, leaves(false))
	if got := lastSync(src); got != "none" || j.State != "synced" || j.ThenCutover {
		t.Fatalf("the %s copy started by itself, %s", got, j.State)
	}
	if pm := j.PlanMissed; pm == nil || !pm.Asked || !strings.Contains(pm.Why, "with the source shut down, about 2 h") {
		t.Errorf("the page says %+v", pm)
	}
	if f := m.forecastFor(j); f.CompareFirst || f.Reads != "all" || f.Seconds < 7200 {
		t.Errorf("the dialog does not say what the final copy takes: %+v", f)
	}
	m.mu.Unlock()
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if got := lastSync(src); got != "final" || j.PlanMissed != nil {
		t.Errorf("a person chose to go ahead and got the %s copy", got)
	}
}

// The catch-up of a cutover is the copy that loses the record: one more copy
// comes before the final one.
func TestTheCatchUpLosesTheRecord(t *testing.T) {
	m, j, src := noRecRig(t)
	j.Passes[1].Start = time.Now().Add(-time.Hour)
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if lastSync(src) != "copy" || !j.ThenCutover || j.CutoverUntil == nil {
		t.Fatal("not the case that is meant")
	}
	until := *j.CutoverUntil
	copyEnds(t, m, j, src, 5*time.Minute, short(leaves(false)))
	until = until.Add(-5 * time.Minute) // (copyEnds puts the clock forward)
	if got := lastSync(src); got != "copy" || !j.ThenCutover || !j.CutoverUntil.Equal(until) {
		t.Fatalf("after a catch-up that left no record: the %s copy, a cutover follows: %v, until %v", got, j.ThenCutover, j.CutoverUntil)
	}
	copyEnds(t, m, j, src, 5*time.Minute, leaves(true))
	if got := lastSync(src); got != "final" {
		t.Errorf("then the %s copy", got)
	}
}

// A cutover planned while cutovers were short is not a night of 13 hours.
func TestAPlannedCutoverThatBecameLongWaits(t *testing.T) {
	m, j, src := noRecRig(t)
	at := time.Now().Add(30 * time.Hour).UTC().Format(time.RFC3339)
	if err := m.Action("j1", "cutover-at", at); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	copyEnds(t, m, j, src, 13*time.Hour, leaves(false))
	if starts := m.compareStartsNow(); starts["j1"].IsZero() {
		t.Error("the copy that brings the record back is not made ahead of the plan")
	}
	copyEnds(t, m, j, src, 13*time.Hour, leaves(false))
	if last := j.Log[len(j.Log)-1]; !strings.Contains(last, "will not start by itself") {
		t.Errorf("nobody is told before the night: %s", last)
	}
	past := time.Now().Add(-time.Second)
	j.CutoverPlan = &past
	src.queue = nil
	m.cutoverPlanTick()
	if got := lastSync(src); got != "none" || j.PlanMissed == nil || j.PlanMissed.Asked || j.CutoverPlan != nil {
		t.Errorf("at the planned time: the %s copy, %+v", got, j.PlanMissed)
	}
	const held = " does not go on to its final copy by itself"
	if !logHas(j, "the cutover planned for "+past.Format("2006-01-02 15:04 MST")+held) {
		t.Errorf("the record: %s", j.Log[len(j.Log)-1])
	}
	// One that was ordered for now, and waited until then, was never planned.
	j.CutoverPlan, j.CutoverOrdered, j.PlanMissed, j.CutoverSaid = &past, &past, nil, saidShort
	m.cutoverPlanTick()
	if j.PlanMissed == nil || !logHas(j, "the cutover ordered at "+clockAt(past)+held) {
		t.Errorf("ordered: %+v, %s", j.PlanMissed, j.Log[len(j.Log)-1])
	}
}

// Who planned it was told that the final copy compares everything: it starts.
func TestAPlannedLongCutoverThatWasSaidStarts(t *testing.T) {
	m, j, src := noRecRig(t)
	m.mu.Lock()
	copyEnds(t, m, j, src, 13*time.Hour, leaves(false))
	copyEnds(t, m, j, src, 13*time.Hour, leaves(false))
	m.mu.Unlock()
	if err := m.Action("j1", "cutover-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	past := time.Now().Add(-time.Second)
	j.CutoverPlan = &past
	src.queue = nil
	m.cutoverPlanTick()
	if got := lastSync(src); got != "final" {
		t.Errorf("at the planned time: the %s copy, %+v", got, j.PlanMissed)
	}
}

// Two minutes are no reason to ask, and a source that keeps no record is cut
// over as before.
func TestAShortCompareAndASourceWithoutARecordGoOn(t *testing.T) {
	m, j, src := noRecRig(t)
	m.mu.Lock()
	for i := range j.Passes {
		j.Passes[i].Seconds = 60
	}
	copyEnds(t, m, j, src, time.Minute, leaves(false))
	m.mu.Unlock()
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	copyEnds(t, m, j, src, time.Minute, leaves(false))
	if got := lastSync(src); got != "final" {
		t.Errorf("a compare of a minute: the %s copy, %+v", got, j.PlanMissed)
	}
	m.mu.Unlock()

	m, j, src = noRecRig(t)
	src.Machine.Tracking = &inventory.Tracking{Why: "its version keeps no record"}
	m.mu.Lock()
	copyEnds(t, m, j, src, 13*time.Hour, leaves(false))
	m.mu.Unlock()
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if got := lastSync(src); got != "final" || j.NoRecord != 0 {
		t.Errorf("a source without a record: the %s copy, %d", got, j.NoRecord)
	}
}

// Only VMware's tracking can be reset: nobody else is told to.
func TestOnlyVMwareIsToldToReset(t *testing.T) {
	m, j, src := noRecRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	j.TrackingFail = &TrackingFail{Count: 2, Dead: true, Error: "no answer"}
	for platform, told := range map[string]bool{"hyperv": false, "nutanix": false, "vmware": true} {
		src.Machine.Platform = platform
		if s := m.shortCutover(src, j); s.Short || strings.Contains(s.Why, "Reset change tracking") != told {
			t.Errorf("%s: %q", platform, s.Why)
		}
	}
}

// A final copy broke off, and the agent was started anew meanwhile: tried
// again as it was, it would read for 13 hours with the source paused.
func TestAFinalCopyTriedAgainWithoutItsRecord(t *testing.T) {
	for _, adapted := range []bool{false, true} {
		m, j, src := noRecRig(t)
		j.setAfter("keep")
		if err := m.Action("j1", "cutover", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if lastSync(src) != "final" {
			t.Fatal("not the case that is meant")
		}
		m.passDone(j, nil, "connection lost: EOF")
		if j.RetryAt == nil || !j.RetryFinal {
			t.Fatalf("not tried again: %s", j.Detail)
		}
		j.Memo, j.RecordLost = nil, &RecordLost{At: time.Now(), Source: true}
		m.mu.Unlock()
		if adapted {
			newVMSays(m, j, "finalized", time.Now())
		}
		m.mu.Lock()
		due := m.now().Add(-time.Second)
		j.RetryAt = &due
		src.queue = nil
		m.runRetry(j)
		want := map[bool]string{false: "copy", true: "final"}[adapted]
		if got := lastSync(src); got != want {
			t.Errorf("the new VM has the final copy: %v; the try is the %s copy", adapted, got)
		}
		if !adapted {
			copyEnds(t, m, j, src, 5*time.Minute, leaves(true))
			if got := lastSync(src); got != "final" {
				t.Errorf("after the copy with a record: the %s copy, %+v", got, j.PlanMissed)
			}
		}
		m.mu.Unlock()
	}
}

// Its source was told to shut down first. It ran on after that failed: it
// serves, so that copy comes first here too. Without a word on it, it may be
// off, and only the final copy is tried again.
func TestAFinalCopyTriedAgainAfterAFailedShutdown(t *testing.T) {
	for word, want := range map[string]string{"unsure": "copy", "": "final"} {
		m, j, src := noRecRig(t)
		j.setAfter("keep")
		if err := m.Action("j1", "cutover", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		j.SrcOffOrder = &SrcOffOrder{At: m.now(), Ran: true}
		m.sourceOffSaid(j, &Report{Job: j.ID, Pass: j.PassNo, Done: true, SourceDone: word})
		m.passDone(j, nil, "connection lost: EOF")
		j.Memo, j.RecordLost = nil, &RecordLost{At: time.Now(), Source: true}
		due := m.now().Add(-time.Second)
		j.RetryAt = &due
		src.queue = nil
		m.runRetry(j)
		if got := lastSync(src); got != want {
			t.Errorf("the reader's word %q: the try is the %s copy, want %s", word, got, want)
		}
		m.mu.Unlock()
	}
}

// The services that were stopped for the final copy that broke off start again
// when the source runs the copy that comes before the next one, not with the
// order for it: a source that still runs the final copy refuses that order,
// and its final copy counts again.
func TestServicesComeBackOnlyWithTheCopyBeforeTheNextFinalOne(t *testing.T) {
	for _, busy := range []bool{true, false} {
		m, j, src := svcRig(t)
		final := j.PassNo
		m.mu.Lock()
		j.Passes = append([]Pass{{OK: true, Start: time.Now().Add(-time.Hour), Seconds: 60, Compared: 1 << 30}}, j.Passes...)
		m.passDone(j, nil, "connection lost: EOF")
		j.LostPass, j.RecordLost = final, &RecordLost{At: time.Now(), Reimage: true}
		due := m.now().Add(-time.Second)
		j.RetryAt = &due
		src.queue = nil
		m.runRetry(j)
		if lastSync(src) != "copy" || !j.ThenCutover || j.PassNo != final+1 {
			t.Fatalf("not the case that is meant: the %s copy, %s %s", lastSync(src), j.State, j.Detail)
		}
		m.mu.Unlock()
		reportAs(t, m, src, &Report{Job: j.ID, Pass: final, Progress: &transfer.Progress{TotalDone: 1 << 20}})
		told := func() int {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.srcServicesTick()
			return len(ordersOf(src, "start-services"))
		}
		if told() != 0 {
			t.Error("the services start while the source may still run the final copy")
		}
		if busy {
			reportAs(t, m, src, &Report{Job: j.ID, Pass: final + 1, Done: true, Error: SourceBusy})
			if n := told(); n != 0 || j.State != "cutover" || j.PassNo != final || j.ThenCutover || j.CutoverUntil != nil || len(j.SrcServices) == 0 {
				t.Errorf("the final copy counts again: %d orders, %s, copy %d, a copy before the final one: %v until %v, services %v", n, j.State, j.PassNo, j.ThenCutover, j.CutoverUntil, j.SrcServices)
			}
			continue
		}
		reportAs(t, m, src, &Report{Job: j.ID, Pass: final + 1, Progress: &transfer.Progress{TotalDone: 1 << 20}})
		if n := told(); n != 1 || !loggedIn(j, "the final copy broke off, and an ordinary one runs before the next: the source is told to start again the services") {
			t.Errorf("%d orders while the copy runs:\n%s", n, logOf(j))
		}
	}
}

// The agent is gone after each final copy, and each time a copy brings its
// record back: the tries are counted over those copies, or a source would have
// one final copy after the other for hours.
func TestTheTriesOfAFinalCopyAreCountedOverTheCopiesBetween(t *testing.T) {
	m, j, src := noRecRig(t)
	j.setAfter("keep")
	if err := m.Action("j1", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	finals := 0
	for j.State == "cutover" && finals < 20 {
		finals++
		m.passDone(j, nil, "connection lost: EOF")
		if j.RetryAt == nil {
			break
		}
		if finals > m.retryMax() {
			t.Fatalf("a try %d of %d: %s", finals, m.retryMax(), j.Detail)
		}
		if wait, want := j.RetryAt.Sub(m.now()), m.retryBackoff[finals-1]; (wait - want).Abs() > time.Minute/2 {
			t.Errorf("try %d waits %s, not %s", finals, wait, want)
		}
		j.Memo, j.RecordLost = nil, &RecordLost{At: time.Now(), Source: true}
		due := m.now().Add(-time.Second)
		j.RetryAt = &due
		src.queue = nil
		m.runRetry(j)
		if got := lastSync(src); got != "copy" {
			t.Fatalf("try %d is the %s copy", finals, got)
		}
		copyEnds(t, m, j, src, 2*time.Minute, leaves(true))
	}
	if finals != 1+m.retryMax() || j.State != "failed" || !strings.Contains(j.Detail, "gave up after 5 automatic tries") {
		t.Errorf("%d final copies, then %s: %s", finals, j.State, j.Detail)
	}
}

// Whichever of its copies leave a record and whichever lose it, a cutover
// comes to its end: the final copy, or a person's decision when the last two
// left none. Also one that was on its way when the manager was updated.
func TestNoCutoverGoesRoundForEver(t *testing.T) {
	m, _, src := noRecRig(t)
	most := 0
	for pattern := 0; pattern < 1<<8; pattern++ {
		m.mu.Lock()
		j := noRecJob(m)
		j.Passes[1].Start = time.Now().Add(-time.Hour)
		m.mu.Unlock()
		if err := m.Action("j1", "cutover", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if pattern%2 == 1 {
			j.CutoverAsked = nil // a release before this one did not note it
		}
		took, copies, none := 30*time.Minute, 0, 0
		for ; j.State == "syncing" && copies < 20; copies++ {
			j.CutoverUntil = nil // the time it has ends it too, and has its own test
			took = took * 6 / 10 // each round is shorter than the one before
			res := short(leaves(pattern>>uint(copies%8)&1 == 1))
			if j.Passes[len(j.Passes)-1].CompareAll {
				took, res.Disks[0].NotRead = 30*time.Minute, 0
			}
			if none++; pattern>>uint(copies%8)&1 == 1 {
				none = 0
			}
			copyEnds(t, m, j, src, took, brought(res, int64(took.Seconds())*95<<20))
		}
		switch {
		case copies > roundsMax+1:
			t.Errorf("%08b: %d copies, then %s", pattern, copies, j.State)
		case j.State != "cutover" && (j.PlanMissed == nil || none < 2):
			t.Errorf("%08b: %d copies, the last %d without a record, then %s %+v", pattern, copies, none, j.State, j.PlanMissed)
		}
		if most < copies {
			most = copies
		}
		m.mu.Unlock()
	}
	if most != roundsMax+1 {
		t.Errorf("the longest had %d copies: the two rules never met", most)
	}
}

// In a group whose final copies have begun the application is down: the copy
// before the final one that is tried again is followed by no further round.
func TestAGroupMakesNoRoundWhileItsApplicationIsDown(t *testing.T) {
	f := newGroupFix(t)
	db, _, _ := groupOf(f, "linux", "keep", 2*time.Minute)
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	f.tick()
	if got := f.orders("db"); got != "F" {
		t.Fatalf("orders of the database: %s", got)
	}
	f.with(func(m *Manager) {
		m.passDone(db, nil, "connection lost: EOF")
		db.Memo, db.RecordLost = nil, &RecordLost{At: time.Now(), Source: true}
		due := time.Now().Add(-time.Second)
		db.RetryAt = &due
		m.runRetry(db)
	})
	if got := f.orders("db"); got != "Fc" {
		t.Fatalf("orders of the database: %s: %s", got, db.Detail)
	}
	f.with(func(m *Manager) {
		copyEnds(t, m, db, m.Nodes[db.SourceNode], time.Hour, brought(leaves(true), 40<<30)) // forgets the orders so far
	})
	if got := f.orders("db"); got != "F" || db.State != "cutover" {
		t.Errorf("orders of the database after that copy: %s, then %s: %s", got, db.State, db.Detail)
	}
}

// A VM that moved to another Hyper-V host left its record on the old one. The
// copy before the cutover compares its disks, not the final copy, also when
// that one met the move; unless its source is off for it already.
func TestAVMThatMovedIsComparedBeforeItsCutover(t *testing.T) {
	for _, off := range []bool{false, true} {
		m, _ := collectorManager(t, t.TempDir())
		vm := collector.HostVM{ID: movedVM, Name: "erp-hv", State: "Running"}
		hv1 := hostWith(t, m, "HV01", "192.0.2.5", vm)
		hostWith(t, m, "HV02", "192.0.2.6")
		j, src := movedJob(t, m)
		saysVMs(t, m, hv1, "")
		hostWith(t, m, "HV02", "", vm)
		m.mu.Lock()
		src.Machine.Tracking = &inventory.Tracking{Short: true, How: "Hyper-V resilient change tracking", Proven: true}
		j.Memo, j.Params, j.Destination, j.PassNo = leaves(true).Memo, map[string]string{"change_record": RecordTrusted}, "manual", 1
		j.Passes = []Pass{{OK: true, Start: time.Now().Add(-time.Minute), Seconds: 13 * 3600, Compared: 4 << 40}}
		j.setAfter("shutdown")
		j.State, j.SrcOffFirst = "failed", off
		m.scheduleRetry(j, true, "opening the source: hyperv: the VM is not on this host any more: its cluster runs it on HV02 now")
		try := func() {
			due := m.now().Add(-time.Second)
			j.RetryAt, src.queue = &due, nil
			m.runRetry(j)
		}
		try() // finds it: its reader starts on the new host
		if src.Via != "HV02" || j.RecordLost == nil || !j.RecordLost.Moved || j.Memo != nil {
			t.Fatalf("read through %s, record lost: %+v", src.Via, j.RecordLost)
		}
		if f := m.forecastFor(j); f == nil || !f.CompareFirst {
			t.Errorf("the forecast does not say that a copy comes first: %+v", f)
		}
		src.LastSeen, src.offAt = time.Now(), time.Time{} // and reports in
		try()
		if got, want := lastSync(src), map[bool]string{false: "copy", true: "final"}[off]; got != want {
			t.Errorf("the source is off already: %v; the try is the %s copy (%s)", off, got, j.Detail)
		}
		m.mu.Unlock()
	}
}

// The same for an application group: no source of it is shut down for the
// hours one machine's final copy would take, unless a person says so.
func TestAGroupIsNotHeldUpByALongFinalCopy(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "shutdown", "hyperv", "h1")
	f.add("web", "shop", 2, "shutdown", "hyperv", "h1")
	src := f.m.Nodes["s-db"]
	f.with(func(m *Manager) {
		src.Machine.Tracking = &inventory.Tracking{Short: true, How: "Hyper-V resilient change tracking", Proven: true}
		db.Params = map[string]string{"change_record": RecordTrusted}
		db.Memo = leaves(true).Memo
		db.Passes = []Pass{{OK: true, Start: time.Now().Add(-9 * time.Hour), Seconds: 7200, Compared: 4 << 40}}
		copyEnds(t, m, db, src, time.Minute, short(leaves(false)))
	})
	copies := func() (n int) {
		f.with(func(m *Manager) {
			for _, c := range f.cmds("db", "sync") {
				if !c.Final {
					n++
				}
			}
		})
		return n
	}
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	f.tick()
	if copies() != 1 || f.finals("db")+f.finals("web") != 0 {
		t.Fatalf("not the copy first: %d copies, %d final", copies(), f.finals("db")+f.finals("web"))
	}
	f.with(func(m *Manager) {
		asked := time.Now().Add(-3 * time.Hour)
		m.AppGroups["shop"].Cut.Members["db"].CopyAsked = &asked
		copyEnds(t, m, db, src, 2*time.Hour, leaves(false))
	})
	f.tick()
	if got := f.phase("shop"); got != "not-started" || f.finals("db")+f.finals("web") != 0 {
		t.Fatalf("the group is %s, %d final copies", got, f.finals("db")+f.finals("web"))
	}
	f.with(func(m *Manager) {
		if why := m.AppGroups["shop"].Cut.Why; !strings.Contains(why, "on db: its final copy would compare the whole disks with the source shut down, about 2 h") {
			t.Errorf("the group's page says %q", why)
		}
	})
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	f.until("the final copies start on a person's word", func(m *Manager) bool { return f.m.Jobs["web"].State == "cutover" })
}

// A record that was lost, and the compare before the group's final copies left
// none either: one more copy comes first here too, although everything was
// compared since the cutover was asked for.
func TestAGroupCopiesOnceMoreWhenItsCompareLeftNoRecord(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "shutdown", "hyperv", "h1")
	f.add("web", "shop", 2, "shutdown", "hyperv", "h1")
	src := f.m.Nodes["s-db"]
	f.with(func(m *Manager) {
		src.Machine.Tracking = &inventory.Tracking{Short: true, How: "Hyper-V resilient change tracking", Proven: true}
		db.Params = map[string]string{"change_record": RecordTrusted}
		db.Memo, db.RecordLost = nil, &RecordLost{At: time.Now()}
	})
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	for _, record := range []bool{false, true} {
		f.until("a copy of db before the final ones", func(m *Manager) bool { return db.State == "syncing" })
		f.with(func(m *Manager) {
			c, asked := m.AppGroups["shop"].Cut, time.Now().Add(-time.Hour)
			c.Asked, c.Members["db"].CopyAsked = asked, &asked
			copyEnds(t, m, db, src, 50*time.Minute, leaves(record))
		})
	}
	f.until("the final copies", func(m *Manager) bool { return m.Jobs["web"].State == "cutover" })
}
