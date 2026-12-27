package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// lateStopRig: a Linux machine whose agent stops the chosen services at the end
// of the final copy, which it was just ordered to make. What it returns last is
// the agent's record of that (still: stopped since an earlier try).
func lateStopRig(t *testing.T) (*Manager, *Job, *Node, func(ph string, at time.Time, still ...string)) {
	t.Helper()
	m, j, src := svcRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Knows = append(src.Knows, KnowsLateStop)
	m.passDone(j, nil, "the first try, of another agent")
	m.servicesBackSaid(j, &ServicesReport{Back: true, Started: []string{"db.service", "app.service"}, Why: "the final copy did not end well"})
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	return m, j, src, func(ph string, at time.Time, still ...string) {
		f := trace.F{"stop": []string{"db"}, "os": "linux"}
		if len(still) > 0 {
			f["still"] = still
		}
		if ph != trace.PhStart {
			f = trace.F{"stopped": []string{"app.service", "db.service"}}
		}
		m.sourceMoment(j, &trace.Event{T: at.UTC(), Role: "source", Pass: j.PassNo, Step: "source.services", Ph: ph, F: f})
	}
}

// An agent that stops the services when little is left to read: its silence
// is that of any copy until it says that it stops them, and is not taken for
// a dead copy from then until they are stopped.
func TestServicesThatAreStoppedLate(t *testing.T) {
	m, j, src, says := lateStopRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	c := ordersOf(src, "sync")
	if last := c[len(c)-1]; !last.Final || len(last.StopServices) != 1 || !loggedIn(j, "to stop these services when little of the final copy is left to read") {
		t.Fatalf("the order: %+v, %q", last, j.Log)
	}
	if s := finalCopyHold(j, src); s != "while the source keeps running" {
		t.Errorf("the hold: %q", s)
	}
	// The new VM's session ended and the source is silent.
	start := time.Now()
	j.Passes[len(j.Passes)-1].Start = start.Add(-time.Hour)
	rcvSays(m.Nodes[j.Receiver], "failed", "EOF")
	soon := start.Add(5 * time.Minute)
	if m.passDeadCause(j, soon) == "" {
		t.Fatal("a silent copy whose services run is not looked at")
	}
	m.passHeard(j, soon)
	if j.Heard == nil {
		t.Fatal("nothing is said of the silence")
	}
	says(trace.PhStart, start)
	if why := m.passDeadCause(j, soon); why != "" {
		t.Fatalf("ended while its services are being stopped: %s", why)
	}
	if m.passHeard(j, soon); j.Heard != nil {
		t.Errorf("while its services are being stopped: %+v", j.Heard)
	}
	m.servicesSaid(j, &ServicesReport{Stopped: []string{"app.service", "db.service"}})
	says(trace.PhOK, start.Add(time.Minute))
	if !strings.Contains(j.Detail, "the chosen services are stopped") || m.passDeadCause(j, soon) == "" {
		t.Errorf("after its word: %q, allowance until %v", j.Detail, j.srcShutUntil)
	}
	if j.SvcDownAt == nil || !j.SvcDownAt.Equal(start.UTC()) {
		t.Errorf("without its services since %v, want %v", j.SvcDownAt, start)
	}
	// An agent that stops them first is given the time from the order on,
	// also where this machine's writes are not recorded.
	src.Knows = []string{KnowsServices}
	m.passDone(j, nil, "again")
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	if j.srcShutUntil.Before(time.Now().Add(10*time.Minute)) || !strings.Contains(finalCopyHold(j, src), "chosen services stopped") {
		t.Errorf("an older agent: allowance until %v, %q", j.srcShutUntil, finalCopyHold(j, src))
	}
	src.Knows = append(src.Knows, KnowsLateStop)
	j.OneMoment = &MomentNote{Disks: []string{"sda (why)"}}
	if !strings.Contains(finalCopyHold(j, src), "chosen services stopped") {
		t.Errorf("writes that are not recorded: %q", finalCopyHold(j, src))
	}
}

// Since when the users are without the machine: from the first stop of this
// cutover on, over tries as long as the services stay stopped, and anew when
// they ran in between. The source's record can come after its word.
func TestSinceWhenTheServicesAreAway(t *testing.T) {
	m, j, _, says := lateStopRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	at := func(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }
	since := func(want int, what string) {
		t.Helper()
		if got := awaySince(j, &Pass{Final: true, Start: at(0)}); !got.Equal(at(want)) {
			t.Errorf("%s: away since minute %.0f, want %d", what, got.Sub(t0).Minutes(), want)
		}
		if got := awayFrom(j, &GroupMember{}); want > 0 && !got.Equal(at(want)) {
			t.Errorf("%s: in its group's report %v", what, got)
		}
	}
	again := func() {
		t.Helper()
		m.passDone(j, nil, "connection reset by peer")
		if err := m.startPass(j, true); err != nil {
			t.Fatal(err)
		}
	}
	stopped := &ServicesReport{Stopped: []string{"db.service"}}
	m.servicesSaid(j, stopped)
	since(0, "its record has not come yet")
	says(trace.PhStart, at(5))
	since(5, "the record came after the word")
	if !j.srcShutUntil.IsZero() {
		t.Error("the copy is given time to stop what is stopped")
	}
	again()
	says(trace.PhStart, at(9), "db.service")
	m.servicesSaid(j, stopped)
	since(5, "still stopped in the next try")
	again()
	says(trace.PhStart, at(12))
	m.servicesSaid(j, stopped)
	since(12, "they ran in between, and the word of that did not come")
	m.servicesBackSaid(j, &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "the final copy did not end well"})
	if got := awaySince(j, &Pass{Final: true, Start: at(0)}); !got.IsZero() {
		t.Errorf("they run again: away since %v", got)
	}
	again()
	m.servicesSaid(j, stopped)
	says(trace.PhStart, at(20))
	since(20, "stopped again")
	j.State = "done"
	m.srcServicesTick()
	since(20, "cut over")
	for shut, want := range map[int]int{25: 20, 15: 15} {
		j.RanOn = &RanOn{Kept: true, Net: true, From: at(shut), To: at(40)}
		since(want, "with its network shut until it was off")
	}
}
