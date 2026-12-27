package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// blankStatus: what a new VM says that has so much of its disks to read yet.
func blankStatus(b *transfer.Blank) json.RawMessage {
	st, _ := json.Marshal(transfer.Status{Phase: "idle", Blank: b})
	return st
}

// The boot image is told that its disks are new only when hcimig made them
// and nothing can have been written to them since.
func TestTheNewVMIsToldThatItsDisksAreNew(t *testing.T) {
	made := time.Now().Add(-time.Hour)
	for name, c := range map[string]struct {
		change func(m *Manager, j *Job, n *Node)
		want   bool
	}{
		"made by hcimig":                {func(*Manager, *Job, *Node) {}, true},
		"copied before it was made new": {func(_ *Manager, j *Job, _ *Node) { j.Passes = []Pass{{Start: made.Add(-time.Hour), OK: true}} }, true},
		"a copy was started":            {func(_ *Manager, j *Job, _ *Node) { j.Passes = []Pass{{Start: made.Add(time.Minute)}} }, false},
		"made by a person":              {func(m *Manager, j *Job, _ *Node) { m.Dests["h"].Driver = "manual" }, false},
		"of an older release":           {func(_ *Manager, j *Job, _ *Node) { j.Made = nil }, false},
		"another machine":               {func(_ *Manager, _ *Job, n *Node) { n.MACs = []string{"fe:fc:fe:00:00:02"} }, false},
		"something on a disk":           {func(_ *Manager, _ *Job, n *Node) { n.DiskData = []bool{false, true} }, false},
		"an older boot image":           {func(_ *Manager, _ *Job, n *Node) { n.DiskData = nil }, false},
	} {
		m, _ := testManager(t)
		m.mu.Lock()
		m.Dests["h"] = &Destination{Name: "h", Driver: "hci"}
		j := &Job{ID: "j1", Name: "db01", Destination: "h", Token: "t", State: "ready", Receiver: "r", VM: &dest.VM{ID: "7", MACs: []string{"FE:FC:FE:00:00:01"}}, Made: &MadeWith{At: made}}
		n := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", MACs: []string{"fe:fc:fe:00:00:01"}, DiskMB: []int64{1024, 2048}, DiskData: []bool{false, false}, wake: make(chan struct{}, 1)}
		m.Jobs["j1"], m.Nodes["r"] = j, n
		c.change(m, j, n)
		m.serve(j, n)
		m.mu.Unlock()
		if q := pollCmds(t, m, n, nil); len(q) != 1 || q[0].Cmd != "serve" || q[0].NewDisks != c.want {
			t.Errorf("%s: %+v, want new disks %v", name, q, c.want)
		}
	}
}

// A cutover asked for while the new VM still reads its new disks through:
// the final copy waited for them with the source paused. It now waits before
// anything is done to the source, longer than a planned time's hour when that
// takes longer, says it once, and starts by itself.
func TestCutoverWaitsForTheNewVMsDisks(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	rcv := w.m.Nodes["r"]
	says := func(b *transfer.Blank) {
		w.m.mu.Lock()
		rcv.Status = blankStatus(b)
		w.m.mu.Unlock()
	}
	tick := func(age time.Duration) {
		w.m.mu.Lock()
		defer w.m.mu.Unlock()
		if w.j.CutoverPlan != nil {
			at := w.j.CutoverPlan.Add(-age)
			w.j.CutoverPlan = &at
		}
		w.m.cutoverPlanTick()
	}
	plan := func() (at *time.Time, why string, missed *PlanMiss) {
		w.m.mu.Lock()
		defer w.m.mu.Unlock()
		return w.j.CutoverPlan, w.j.PlanWait, w.j.PlanMissed
	}
	says(&transfer.Blank{Left: 900 << 30, Total: 1 << 40, Speed: 150 << 20})
	if err := w.act("cutover", ""); err != nil {
		t.Fatal(err)
	}
	at, why, _ := plan()
	if at == nil || !strings.Contains(why, "still reads its new disks through") || !strings.Contains(why, "about 102 min") {
		t.Fatalf("the cutover does not wait for the new VM's disks: %v %q", at, why)
	}
	if c := w.polls(); len(c) != 0 {
		t.Fatalf("the source was asked for something: %v", c)
	}
	says(&transfer.Blank{Left: 200 << 30, Total: 1 << 40, Speed: 150 << 20})
	tick(2 * time.Hour)
	says(&transfer.Blank{Left: 100 << 30, Total: 1 << 40, Speed: 150 << 20})
	tick(0)
	if at, why, missed := plan(); at == nil || missed != nil || !strings.Contains(why, "about 11 min") {
		t.Fatalf("after two hours: %v %q %+v", at, why, missed)
	}
	if n := strings.Count(w.log(), "still reads its new disks"); n != 1 {
		t.Fatalf("the wait was said %d times:\n%s", n, w.log())
	}
	says(nil)
	tick(0)
	if c := w.polls(); len(c) != 1 || c[0] != "sync" {
		t.Fatalf("the disks are read through, and the source got %v", c)
	}
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	// The copy before the final one starts now: its hour counts from here.
	if w.j.CutoverPlan != nil || w.j.CutoverFor == nil || time.Since(*w.j.CutoverFor) > time.Minute || w.m.lateWhy(w.j, time.Now()) != "" {
		t.Fatalf("the cutover on its way: plan %v, for %v, late: %q", w.j.CutoverPlan, w.j.CutoverFor, w.m.lateWhy(w.j, time.Now()))
	}
}

// The same where the cutover began with a copy: the first one of this machine, or one that
// hcimig made before. The final copy came right after it, and stood at "100 %, 0 B/s" with the
// source paused or shut down until the new VM had read its disks through.
func TestTheFinalCopyAfterAnotherWaitsForTheNewVMsDisks(t *testing.T) {
	for _, c := range []struct {
		name    string
		planned bool
		off     bool // its source serves nobody
	}{{name: "ordered now"}, {name: "at its planned time", planned: true}, {name: "of a source that is off", off: true}} {
		t.Run(c.name, func(t *testing.T) {
			w := newWaitWorld(t, "2026.12.24.0900")
			reads := func(b *transfer.Blank) {
				w.m.mu.Lock()
				defer w.m.mu.Unlock()
				w.m.Nodes["r"].Status, w.m.Nodes["r"].LastSeen, w.src.LastSeen = blankStatus(b), time.Now(), time.Now()
			}
			w.m.mu.Lock()
			w.j.Passes, w.j.PassNo, w.j.State = nil, 0, "ready"
			w.m.mu.Unlock()
			reads(&transfer.Blank{Left: 900 << 30, Total: 1 << 40, Speed: 150 << 20})
			if err := w.act("cutover", ""); err != nil {
				t.Fatal(err)
			}
			if q := w.polls(); len(q) != 1 || !w.j.ThenCutover || w.j.final {
				t.Fatalf("not the case that is meant: %v, the final copy follows: %v", q, w.j.ThenCutover)
			}
			w.m.mu.Lock()
			w.src.Machine.BootImage = c.off
			if c.planned {
				at := time.Now().Add(-10 * time.Minute)
				w.j.CutoverFor, w.j.CutoverUntil = &at, nil
			}
			w.m.mu.Unlock()
			w.says(Report{Pass: 1, Done: true, Result: &transfer.SendResult{Memo: &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 40}, Changes: []string{"52 aa/7"}},
				Disks: []transfer.DiskStats{{Size: 1 << 40}}}})
			if c.off { // nobody is served meanwhile, and the new VM reads faster in the final copy
				if q := w.polls(); len(q) != 1 || w.j.State != "cutover" || !w.j.final {
					t.Fatalf("the source got %v; %s, waits for %q", q, w.j.State, w.j.PlanWait)
				}
				return
			}
			if q := w.polls(); len(q) != 0 || w.j.State != "synced" || w.j.CutoverPlan == nil || !strings.Contains(w.j.PlanWait, "still reads its new disks through") {
				t.Fatalf("the source got %v; %s, waits for %q", q, w.j.State, w.j.PlanWait)
			}
			// Ordered for now it has the time that this takes, half as much again and an hour; a
			// planned one its own hour.
			if left := time.Until(w.j.planUntil(*w.j.CutoverPlan)); !c.planned && left < 210*time.Minute || c.planned && left > cutoverPlanGrace {
				t.Errorf("it may start for %s", left)
			}
			reads(nil)
			w.m.mu.Lock()
			w.m.cutoverPlanTick()
			w.m.mu.Unlock()
			if q := w.polls(); len(q) != 1 || q[0] != "sync" || w.j.CutoverPlan != nil {
				t.Fatalf("the disks are read through, and the source got %v", q)
			}
		})
	}
}

// How long such a cutover may wait belongs to it alone. A person who plans
// another time, or takes the cutover back and plans it on another day, gets
// that time and its hour: a cutover meant for the night did not start the next
// morning, but one planned after such a wait could.
func TestAPlanMadeAfterSuchAWaitHasItsOwnHour(t *testing.T) {
	for _, first := range []string{"", "off"} {
		w := newWaitWorld(t, "2026.12.24.0900")
		w.m.mu.Lock()
		w.m.Nodes["r"].Status = blankStatus(&transfer.Blank{Left: 9 << 40, Total: 16 << 40, Speed: 150 << 20})
		w.m.mu.Unlock()
		if err := w.act("cutover", ""); err != nil {
			t.Fatal(err)
		}
		if first != "" {
			if err := w.act("cutover-at", first); err != nil {
				t.Fatal(err)
			}
		}
		at := time.Now().Add(2 * time.Hour).Truncate(time.Second)
		if err := w.act("cutover-at", at.Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
		w.m.mu.Lock()
		if until := w.j.planUntil(at); !until.Equal(at.Add(cutoverPlanGrace)) {
			t.Errorf("planned for %v after %q: it may start until %v", at, first, until)
		}
		w.m.mu.Unlock()
	}
}

// The disks are read through, and the start is refused for a while (the new
// VM does not report): the cutover keeps its time, its hook is not asked at
// every look, and the record does not say every time that it starts.
func TestAWaitedCutoverThatIsRefusedKeepsItsTime(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	rcv := w.m.Nodes["r"]
	w.m.mu.Lock()
	rcv.Status = blankStatus(&transfer.Blank{Left: 9 << 40, Total: 16 << 40, Speed: 150 << 20})
	w.m.mu.Unlock()
	if err := w.act("cutover", ""); err != nil {
		t.Fatal(err)
	}
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	at := w.j.CutoverPlan.Add(-3 * time.Hour)
	until := *w.j.CutoverUntil
	w.j.CutoverPlan, w.j.hookOKFor = &at, at
	rcv.Status, rcv.LastSeen = nil, time.Now().Add(-time.Hour)
	for i := 0; i < 3; i++ {
		w.m.cutoverPlanTick()
	}
	switch {
	case w.j.CutoverPlan == nil || w.j.PlanMissed != nil:
		t.Fatalf("dropped at the first refusal: %+v", w.j.PlanMissed)
	case !w.j.CutoverPlan.Equal(at) || !w.j.hookOKFor.Equal(at) || w.j.CutoverUntil == nil || !w.j.CutoverUntil.Equal(until):
		t.Fatalf("planned for %v (its hook agreed for %v) until %v, want %v until %v", w.j.CutoverPlan, w.j.hookOKFor, w.j.CutoverUntil, at, until)
	}
	if n := strings.Count(strings.Join(w.j.Log, "\n"), "starts now"); n != 1 {
		t.Fatalf("said %d times that it starts:\n%s", n, strings.Join(w.j.Log, "\n"))
	}
	rcv.LastSeen = time.Now()
	w.m.cutoverPlanTick()
	if w.j.CutoverPlan != nil || w.j.State != "syncing" && w.j.State != "cutover" || w.m.lateWhy(w.j, time.Now()) != "" {
		t.Fatalf("the new VM reports again: %s, plan %v, late %q", w.j.State, w.j.CutoverPlan, w.m.lateWhy(w.j, time.Now()))
	}
}

func TestCutoverThatCannotWaitForTheDisks(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	w.m.Nodes["r"].Status = blankStatus(&transfer.Blank{Left: 1 << 30, Total: 1 << 40, Error: "/dev/vda at 4096: it cannot be read"})
	w.j.State = "failed"
	if err := w.m.startCutover(w.j); err == nil || !strings.Contains(err.Error(), "nothing was changed") || !strings.Contains(err.Error(), "/dev/vda at 4096") {
		t.Fatalf("after a copy that failed: %v", err)
	}
	// It does not come to an end: dropped after the time that was given.
	w.j.State = "synced"
	if err := w.m.startCutover(w.j); err != nil {
		t.Fatal(err)
	}
	at, until := w.j.CutoverPlan.Add(-4*time.Hour), w.j.CutoverUntil.Add(-4*time.Hour)
	w.j.CutoverPlan, w.j.CutoverUntil = &at, &until
	w.m.cutoverPlanTick()
	if w.j.CutoverPlan != nil || w.j.PlanMissed == nil || !strings.Contains(w.j.PlanMissed.Why, "cannot be read through") {
		t.Fatalf("a wait without an end: %v %+v", w.j.CutoverPlan, w.j.PlanMissed)
	}
	// No copy ended well yet, and none is to come first: the final copy
	// brings everything over, and the disks are read through meanwhile.
	w.j.PlanMissed, w.j.Passes = nil, nil
	if w.j.Params == nil {
		w.j.Params = map[string]string{}
	}
	w.j.Params["catch_up"] = "off"
	if err := w.m.startCutover(w.j); err != nil || w.j.State != "cutover" {
		t.Fatalf("a first copy as the final one: %v, %s", err, w.j.State)
	}
}

// In a group the sources of the others would stand still.
func TestAGroupWaitsForTheDisksOfItsNewVMs(t *testing.T) {
	f := newGroupFix(t)
	f.add("a", "shop", 1, "keep", "linux", "")
	b := f.add("b", "shop", 1, "keep", "linux", "")
	f.with(func(m *Manager) {
		now := time.Now()
		m.Nodes[b.Receiver].Status = blankStatus(&transfer.Blank{Left: 1 << 30, Total: 1 << 40})
		g := m.AppGroups["shop"]
		g.Cut = &GroupCut{Phase: "copies-before", Asked: now, By: "anna", Tiers: 1, Members: map[string]*GroupMember{
			"a": {Tier: 1, CopyAsked: &now, CaughtUp: true}, "b": {Tier: 1, CopyAsked: &now, CaughtUp: true}}}
		m.groupCopiesBefore(g)
		if g.Cut.Phase != "copies-before" {
			t.Fatalf("phase %s while the new VM of b still reads its disks", g.Cut.Phase)
		}
		m.Nodes[b.Receiver].Status = blankStatus(nil)
		m.groupCopiesBefore(g)
		if g.Cut.Phase != "final-copies" {
			t.Fatalf("phase %s when it is through", g.Cut.Phase)
		}
	})
}
