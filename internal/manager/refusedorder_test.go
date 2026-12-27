package manager

import (
	"errors"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// lostCopy: a machine whose copy (the final one of its cutover: final) was given
// up because its source fell silent, and is tried again by itself in a minute.
func lostCopy(t *testing.T, final bool) (*Manager, *Job, *Node) {
	t.Helper()
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t", Spec: &dest.VMSpec{Name: "j1"}}
	m.Jobs["j1"] = j
	if err := m.startPass(j, final); err != nil {
		t.Fatal(err)
	}
	src.queue = nil
	src.LastSeen = time.Now().Add(-m.silentAfter - time.Second)
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "failed" || j.LostPass != 1 || j.RetryAt == nil || j.RetryNo != 1 {
		t.Fatalf("after the silence: state %q, lost pass %d, retry planned %v (%d)", j.State, j.LostPass, j.RetryAt != nil, j.RetryNo)
	}
	return m, j, src
}

// An order that hcimig refuses changes nothing. Until 2026-12-26 "Try again" on a
// machine whose source did not report yet was refused, and the machine was not tried
// again by itself any more either: it stood still when the source was back.
func TestRefusedOrderLeavesTheRetry(t *testing.T) {
	for _, order := range []string{"sync", "verify", "start", "cutover", "provision", "bind", "interval", "claim-take", "tidy-source", "connect-cards", "delete"} {
		m, j, src := lostCopy(t, order == "cutover")
		arg := map[string]string{"bind": "nobody", "interval": "nonsense", "delete": "nonsense"}[order]
		m.mu.Lock()
		at, detail := *j.RetryAt, j.Detail
		switch order { // the reason why it is refused
		case "provision":
			j.HalfMadeVM = "vm-1"
		case "sync", "verify", "start":
			j.Claimed = &ClaimNote{At: time.Now(), From: "198.51.100.7"}
		}
		m.mu.Unlock()
		err := m.Action("j1", order, arg)
		if err == nil {
			t.Fatalf("%s: not refused", order)
		}
		m.mu.Lock()
		j.Claimed = nil
		if j.RetryAt == nil || !j.RetryAt.Equal(at) || j.RetryNo != 1 || j.RetryMax != m.retryMax() || j.RetryFinal != (order == "cutover") || j.Detail != detail || j.LostPass != 1 {
			t.Errorf("%s, refused (%v): retry at %v (was %v), number %d of %d, final %v, lost copy %d, detail %q (was %q)", order, err, j.RetryAt, at, j.RetryNo, j.RetryMax, j.RetryFinal, j.LostPass, j.Detail, detail)
		}
		if order == "sync" && recordHas(j, "as before, at "+clockAt(at)) != 1 {
			t.Errorf("%s: its record does not say that it is tried again as before:\n%s", order, logOf(j))
		}
		// The source is back before the try is due: the try starts by itself.
		src.LastSeen = time.Now()
		due := time.Now().Add(-time.Second)
		j.RetryAt = &due
		m.mu.Unlock()
		m.schedulerTick()
		m.mu.Lock()
		if j.State != "syncing" && j.State != "cutover" {
			t.Errorf("%s: the machine stands still when its source is back: %s (%s)", order, j.State, j.Detail)
		}
		m.mu.Unlock()
	}
}

// What is chosen for a machine while it waits for its line leaves the retry as it is;
// what starts something else, or stops it, ends it. A change of the copy schedule, or
// the word that it is the same new VM, used to end it too: the machine stood still.
func TestOrdersThatLeaveTheRetry(t *testing.T) {
	for _, c := range []struct {
		order, arg string
		stays      bool
	}{
		{"interval", "30", true}, {"claim-take", "", true}, {"claim-keep", "", true}, {"rename", "other", true}, {"virtio", "off", true},
		{"reimage", "", true},
		{"stop", "", false}, {"stop-retry", "", false}, {"pause", "", false}, {"sync", "", false},
	} {
		m, j, src := lostCopy(t, false)
		m.mu.Lock()
		at := *j.RetryAt
		switch c.order {
		case "reimage":
			restartable(m, j)
		case "claim-take":
			j.Claimed = &ClaimNote{At: time.Now(), From: "198.51.100.7"}
			m.Nodes["r"].LastSeen = time.Now().Add(-time.Hour)
		case "claim-keep":
			j.Claimed = &ClaimNote{At: time.Now(), From: "198.51.100.7"}
		case "sync":
			src.LastSeen = time.Now()
		}
		m.mu.Unlock()
		if err := m.Action("j1", c.order, c.arg); err != nil {
			t.Fatalf("%s: %v", c.order, err)
		}
		m.mu.Lock()
		if stays := j.RetryAt != nil && j.RetryAt.Equal(at) && j.RetryNo == 1; stays != c.stays {
			t.Errorf("%s: the retry stays: %v, want %v (retry at %v, %d; %s: %s)", c.order, stays, c.stays, j.RetryAt, j.RetryNo, j.State, j.Detail)
		}
		if n := recordHas(j, "that order was refused"); n != 0 {
			t.Errorf("%s: its record says that the order was refused:\n%s", c.order, logOf(j))
		}
		m.mu.Unlock()
	}
}

// A paused machine stays paused when an order is refused, and its copies do not start
// by themselves again.
func TestRefusedOrderLeavesThePause(t *testing.T) {
	m, j, src := lostCopy(t, false)
	if err := m.Action("j1", "pause", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.Detail = pausedDetail // as of one that was paused without a retry
	j.Claimed = &ClaimNote{At: time.Now(), From: "198.51.100.7"}
	m.mu.Unlock()
	for _, order := range []string{"sync", "verify", "cutover", "start"} {
		if err := m.Action("j1", order, ""); err == nil {
			t.Fatalf("%s: not refused", order)
		}
		m.mu.Lock()
		if !j.Paused || j.Detail != pausedDetail || j.RetryAt != nil {
			t.Errorf("%s, refused: paused %v, %q, retry %v", order, j.Paused, j.Detail, j.RetryAt)
		}
		m.mu.Unlock()
	}
	m.mu.Lock()
	if n := recordHas(j, "the machine stays paused"); n != 4 {
		t.Errorf("its record says %d times that it stays paused, want 4:\n%s", n, logOf(j))
	}
	src.LastSeen, j.Claimed = time.Now(), nil
	m.mu.Unlock()
	if err := m.Action("j1", "sync", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Paused || j.State != "syncing" {
		t.Errorf("an order that is taken resumes it: paused %v, %s", j.Paused, j.State)
	}
}

// An order that was begun and failed is no refused one: what became of it is said, and
// nothing is tried again beside it.
func TestAFailedOrderIsNoRefusedOne(t *testing.T) {
	for _, step := range []string{"", "provision.create"} { // another state, or another step that failed
		m, j, _ := lostCopy(t, false)
		m.mu.Lock()
		back := m.beforeOrder(j)
		m.cancelRetry(j, "provision")
		if j.FailedStep = step; step == "" {
			j.State = "provisioned"
		}
		back("provision", errors.New("the platform refused it"))
		if j.RetryAt != nil || j.RetryNo != 0 || recordHas(j, "that order was refused") != 0 {
			t.Errorf("%s %s: the retry is back at %v:\n%s", j.State, step, j.RetryAt, logOf(j))
		}
		m.mu.Unlock()
	}
}

// The number of a try that runs stays when an order is refused meanwhile: the next one
// is not "1 of 5" again.
func TestRefusedOrderKeepsTheCount(t *testing.T) {
	m, j, src := lostCopy(t, false)
	m.mu.Lock()
	due := time.Now().Add(-time.Second)
	src.LastSeen, j.RetryAt = time.Now(), &due
	m.mu.Unlock()
	m.schedulerTick()
	if err := m.Action("j1", "sync", ""); err == nil {
		t.Fatal("a second copy was started beside the one that runs")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "syncing" || j.RetryNo != 1 || j.RetryAt != nil || recordHas(j, "that order was refused") != 0 {
		t.Errorf("%s, try number %d, retry at %v:\n%s", j.State, j.RetryNo, j.RetryAt, logOf(j))
	}
}

// The final copy of a cutover whose source fell silent is taken up again when it ends
// well there. An order that is refused meanwhile does not end it.
func TestRefusedOrderLeavesTheLostFinalCopy(t *testing.T) {
	for _, order := range []string{"sync", "verify", "start", "reimage", "provision"} {
		m, j, src := lostCopy(t, true)
		m.mu.Lock()
		j.VM = &dest.VM{ID: "vm-7", Name: "j1"}
		m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
		j.Destination, j.Claimed = "d", &ClaimNote{At: time.Now(), From: "198.51.100.7"}
		m.mu.Unlock()
		err := m.Action("j1", order, "")
		if err == nil {
			t.Fatalf("%s: not refused", order)
		}
		m.mu.Lock()
		if j.LostPass != 1 || len(src.queue) != 0 || !j.RetryFinal {
			t.Errorf("%s, refused (%v): the final copy that may still run is given up (lost copy %d, %d order(s) to the source)", order, err, j.LostPass, len(src.queue))
		}
		if order == "provision" && (j.VM == nil || j.VM.ID != "vm-7") {
			t.Errorf("another VM was made beside the first: %+v", j.VM)
		}
		m.mu.Unlock()
	}
}

// The new VM is started from the boot image again: its final copy that may still run at
// the source is given up then, and only then.
func TestARestartedNewVMGivesTheLostFinalCopyUp(t *testing.T) {
	m, j, src := lostCopy(t, true)
	m.mu.Lock()
	restartable(m, j)
	at := *j.RetryAt
	m.mu.Unlock()
	if err := m.Action("j1", "reimage", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if l := ordersOf(src, "abort"); j.LostPass != 0 || len(l) != 1 {
		t.Errorf("the source is not told to end the copy (lost copy %d): %+v", j.LostPass, src.queue)
	}
	if !j.RetryFinal || j.RetryAt == nil || !j.RetryAt.Equal(at) {
		t.Errorf("the cutover is not tried again by itself: at %v, final %v", j.RetryAt, j.RetryFinal)
	}
}

// A copy that is to be followed by the cutover stays one when an order is refused
// while it waits for its next try.
func TestRefusedOrderKeepsTheCutoverThatFollows(t *testing.T) {
	m, j, _ := lostCopy(t, false)
	m.mu.Lock()
	until := time.Now().Add(2 * time.Hour)
	j.ThenCutover, j.CutoverFor, j.CutoverUntil = true, &until, &until
	j.Claimed = &ClaimNote{At: time.Now(), From: "198.51.100.7"}
	m.mu.Unlock()
	if err := m.Action("j1", "sync", ""); err == nil {
		t.Fatal("not refused")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !j.ThenCutover || j.CutoverFor == nil || j.CutoverUntil == nil || !j.CutoverUntil.Equal(until) {
		t.Errorf("the cutover that was to follow is gone: %v, for %v, until %v", j.ThenCutover, j.CutoverFor, j.CutoverUntil)
	}
}

// "Cut over now" that is refused leaves the time the cutover was planned for: it was
// dropped first and asked afterwards, so nothing cut over that night. So it leaves a
// cutover that was ordered before and waits.
func TestRefusedCutoverLeavesThePlan(t *testing.T) {
	for _, c := range []string{"planned", "ordered", "it waits"} {
		m, j, src := lateRig(t)
		m.mu.Lock()
		at := time.Now().Add(3 * time.Hour)
		if j.CutoverPlan = &at; c == "ordered" {
			j.waitsToCutOver(time.Now().Add(-time.Minute), "the collector updates itself")
		}
		plan, wait, rcv := *j.CutoverPlan, j.PlanWait, m.Nodes["r"]
		if c == "it waits" { // the source still ends an earlier copy
			src.ending = &srcEnding{job: "j1", pass: 1, since: m.now(), asked: m.now()}
		} else {
			rcv.LastSeen = time.Now().Add(-2 * time.Minute)
		}
		m.mu.Unlock()
		err := m.Action("j1", "cutover", "")
		m.mu.Lock()
		if c == "it waits" { // which takes the place of the plan
			if err != nil || !j.orderedNow() || j.CutoverPlan.Equal(plan) || recordHas(j, "that order was refused") != 0 {
				t.Errorf("%s: %v, planned for %v:\n%s", c, err, j.CutoverPlan, logOf(j))
			}
			m.mu.Unlock()
			continue
		}
		if err == nil || j.CutoverPlan == nil || !j.CutoverPlan.Equal(plan) || j.PlanWait != wait || j.orderedNow() != (c == "ordered") || j.CutoverAsked != nil {
			t.Errorf("%s: refused (%v), planned for %v, waits %q", c, err, j.CutoverPlan, j.PlanWait)
		}
		if recordHas(j, "that order was refused") != 1 || recordHas(j, "stands") != 1 {
			t.Errorf("%s: its record does not say that the plan stands:\n%s", c, logOf(j))
		}
		// Its time comes, and the new VM reports.
		rcv.LastSeen, src.LastSeen = time.Now(), time.Now()
		if now := time.Now().Add(-time.Second); c == "planned" {
			j.CutoverPlan = &now
		}
		if m.cutoverPlanTick(); j.CutoverAsked == nil || j.State != "syncing" && j.State != "cutover" {
			t.Errorf("%s: it does not cut over at its time: %s, planned for %v", c, j.State, j.CutoverPlan)
		}
		m.mu.Unlock()
	}
}

// restartable gives j a new VM on a destination that can start it from the boot image
// again. m.mu held.
func restartable(m *Manager, j *Job) {
	dest.Register("refused-reimage", func(map[string]string) (dest.Driver, error) { return reimageDriver{n: new(int32)}, nil })
	m.Dests["again"] = &Destination{Name: "again", Driver: "refused-reimage"}
	j.Destination, j.VM = "again", &dest.VM{ID: "vm-7", Name: "j1"}
}

// Every name in endsRetry is an order.
func TestEndsRetryNamesOrders(t *testing.T) {
	for a := range endsRetry {
		if !listHas(jobActions, a) {
			t.Errorf("%s is no order", a)
		}
	}
}
