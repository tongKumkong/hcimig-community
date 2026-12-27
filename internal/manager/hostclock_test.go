package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/vmware"
)

type clockRig struct {
	*paceWorld
	j *Job
}

// report is a word of the machine's reader.
func (r *clockRig) report(rep *Report) {
	r.t.Helper()
	src := r.m.Nodes[r.j.SourceNode]
	rep.Job = r.j.ID
	if err := r.m.report(src.ID, src.Secret, rep); err != nil {
		r.t.Fatal(err)
	}
}

// ordered takes the copy the reader was told to make last.
func (r *clockRig) ordered() *Command {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	src := r.m.Nodes[r.j.SourceNode]
	for i := len(src.queue) - 1; i >= 0; i-- {
		if c := src.queue[i]; c.Cmd == "sync" {
			src.queue = nil
			return &c
		}
	}
	return nil
}

// wrongClock is the reader's word that it did not begin.
func (r *clockRig) wrongClock() {
	r.t.Helper()
	own := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	said, says := own.Add(time.Minute), own.Add(140*time.Minute)
	r.report(&Report{Done: true, Pass: r.j.PassNo,
		Error:     (&vmware.ClockError{VM: "db01", Clock: vmware.HostClock{Host: "esx07.example", Says: says, Own: own}}).Error(),
		HostClock: &HostClock{Host: "esx07.example", HostTime: says, OurTime: own, AcceptedAt: &said, AcceptedBy: "nobody"}})
}

func (r *clockRig) row() *machineRow {
	r.t.Helper()
	for _, row := range r.m.machines().rows {
		if row.ID == r.j.ID {
			return row
		}
	}
	r.t.Fatal("no such machine in the list")
	return nil
}

func newClockRig(t *testing.T) *clockRig {
	w := newPaceWorld(t)
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	r := &clockRig{paceWorld: w, j: w.job("db01", "esx07.example")}
	w.m.Nodes[r.j.SourceNode].Secret = "node-secret"
	return r
}

// The first copy of a running VMware VM on a host whose clock is wrong waits
// for a person: nothing starts it again by itself, and it is not listed as a
// failure. Copy again looks again; one word lets it go on, and nobody is asked
// about this machine again.
func TestAWrongHostClockHoldsTheFirstCopyOnly(t *testing.T) {
	r := newClockRig(t)
	m, j := r.m, r.j
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if c := r.ordered(); c == nil || !c.AskClock {
		t.Fatalf("the first copy: %+v", c)
	}
	r.wrongClock()
	m.mu.Lock()
	if h := j.HostClock; j.State != "failed" || j.FailedStep != "source.clock" || j.RetryAt != nil || h == nil || h.Host != "esx07.example" || h.AcceptedAt != nil || h.AcceptedBy != "" {
		t.Errorf("%s at %s, again at %v, %+v", j.State, j.FailedStep, j.RetryAt, h)
	}
	m.mu.Unlock()
	row := r.row()
	if kind, _ := notifyKind(row); row.Cause != "failed:source.clock" || row.Turn != "you" || row.Why != "" || strings.Join(row.Actions, ",") != "accept-clock" || kind != "machine.waiting" {
		t.Errorf("in the list: %+v, notified as %s", row, kind)
	}
	if causeParts(row.Cause).Key != "cause.held.clock" || !strings.Contains(causeText(row.Cause), "first copy waits for a person: the clock of the VM's host differs") {
		t.Errorf("its cause: %+v, %q", causeParts(row.Cause), causeText(row.Cause))
	}

	// The clock is said to be right again: the next copy looks.
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if c := r.ordered(); c == nil || !c.AskClock || j.HostClock != nil {
		t.Fatalf("copy again: %+v, %+v", c, j.HostClock)
	}
	if err := m.Action(j.ID, "accept-clock", ""); err == nil {
		t.Error("a word on a clock that is not known to be wrong was taken")
	}
	r.wrongClock()

	// A machine that is copied on a schedule looks again by itself.
	m.mu.Lock()
	j.IntervalMin, j.NextSync = 60, time.Now().Add(-time.Minute)
	m.mu.Unlock()
	m.schedulerTick()
	if c := r.ordered(); c == nil || !c.AskClock {
		t.Fatalf("the next copy of its schedule: %+v (%s, %s)", c, j.State, j.Detail)
	}
	r.wrongClock()

	// The word is not taken when the copy cannot start.
	m.mu.Lock()
	j.Claimed = &ClaimNote{At: time.Now(), From: "198.51.100.7"}
	m.mu.Unlock()
	if err := m.Action(j.ID, "accept-clock", ""); err == nil || j.HostClock == nil || j.HostClock.AcceptedAt != nil {
		t.Errorf("another machine claims to be its new VM: %v, %+v", err, j.HostClock)
	}
	// It is while the new VM is silent: the copy starts when that is back.
	m.mu.Lock()
	rcv := m.Nodes[j.Receiver]
	j.Claimed, rcv.LastSeen = nil, time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if err := m.Action(j.ID, "accept-clock", ""); err != nil {
		t.Fatal(err)
	}
	m.noteCutoverBy(j.ID, "accept-clock", "", "alice")
	if c := r.ordered(); c != nil || j.SourceWait == nil {
		t.Fatalf("its new VM is silent: %+v, %s", c, j.Detail)
	}
	m.mu.Lock()
	rcv.LastSeen = time.Now()
	m.mu.Unlock()
	m.schedulerTick()
	c := r.ordered()
	if c == nil || c.AskClock || j.State != "syncing" || j.HostClock == nil || j.HostClock.AcceptedAt == nil || j.HostClock.AcceptedBy != "alice" {
		t.Fatalf("after the word: %+v, %s, %+v", c, j.State, j.HostClock)
	}
	if l := logOf(j); !strings.Contains(l, "esx07.example") || !strings.Contains(l, "2 h 20 min ahead") {
		t.Errorf("its record does not say what was accepted:\n%s", l)
	}

	// Lost on the way and begun again: not asked again.
	r.report(&Report{Done: true, Pass: j.PassNo, Error: "read tcp 192.0.2.4: connection reset by peer"})
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if c := r.ordered(); c == nil || c.AskClock || j.FailedStep != "" {
		t.Fatalf("the copy after a lost connection: %+v", c)
	}
}

// Only the reader of a VMware VM is told to ask, only before the first good
// copy, and never for a final copy.
func TestWhoIsAskedAboutTheHostsClock(t *testing.T) {
	for name, tc := range map[string]struct {
		platform string
		copied   bool
		final    bool
		asks     bool
	}{
		"first copy":         {platform: "vmware", asks: true},
		"later copy":         {platform: "vmware", copied: true},
		"cutover":            {platform: "vmware", copied: true, final: true},
		"first copy, final":  {platform: "vmware", final: true},
		"a Hyper-V VM":       {platform: "hyperv"},
		"an agent's machine": {platform: "linux"},
	} {
		r := newClockRig(t)
		r.m.mu.Lock()
		r.m.Nodes[r.j.SourceNode].Machine.Platform = tc.platform
		if tc.copied {
			r.j.State, r.j.Passes = "synced", []Pass{{Start: time.Now().Add(-time.Hour), Seconds: 60, OK: true}}
		}
		err := r.m.startPass(r.j, tc.final)
		r.m.mu.Unlock()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c := r.ordered(); c == nil || c.AskClock != tc.asks {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

// One wrong clock concerns every VM on that host: one order lets all of them
// go on, those that wait for their turn too.
func TestTheWordOnAClockWaitsItsTurnToo(t *testing.T) {
	r := newClockRig(t)
	m, j := r.m, r.j
	m.mu.Lock()
	other := r.job("app01", "esx07.example")
	m.mu.Unlock()
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	r.ordered()
	r.wrongClock()
	if err := m.Action(other.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if err := m.Action(j.ID, "accept-clock", ""); err != nil {
		t.Fatal(err)
	}
	if j.QueuedAt == nil || r.ordered() != nil {
		t.Fatalf("it does not wait for its turn: %s", j.State)
	}
	if row := r.row(); row.Status != "queued" || len(row.Actions) != 0 {
		t.Errorf("in the list: %+v", row)
	}
	m.mu.Lock()
	other.State = "synced"
	m.queueTick()
	m.mu.Unlock()
	if c := r.ordered(); c == nil || c.AskClock {
		t.Fatalf("its turn: %+v (%s, %s)", c, j.State, j.Detail)
	}
}
