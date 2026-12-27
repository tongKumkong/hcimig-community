package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// breaksOff: the copy of j starts, and its line breaks off. m.mu held.
func (w *paceWorld) breaksOff(j *Job) {
	w.t.Helper()
	if j.RetryAt != nil {
		w.now = j.RetryAt.Add(time.Second)
		w.m.runRetry(j)
	} else if j.State != "syncing" {
		w.start(j)
	}
	if j.State != "syncing" {
		w.t.Fatalf("%s: no copy began: %s: %s", j.ID, j.State, j.Detail)
	}
	w.m.passDone(j, nil, "relay: i/o timeout")
}

// notThrough: so it does in all its tries. m.mu held.
func (w *paceWorld) notThrough(j *Job) {
	w.t.Helper()
	for i := 0; i <= w.m.retryMax(); i++ {
		w.breaksOff(j)
	}
	if !j.notThrough() {
		w.t.Fatalf("%s: after its tries: %d of %d, next at %v: %s", j.ID, j.RetryNo, j.RetryMax, j.RetryAt, j.Detail)
	}
}

// A line that is down for longer than the tries of a copy last: the copy is not given up. It is
// tried every hour, in its turn, until data gets through. A copy of a cutover is given up as
// before, and one that fails for another reason too.
func TestACopyThatDoesNotGetThroughIsTriedEveryHour(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 1
	j, other, last := w.job("j", "esx01"), w.job("other", "esx01"), w.job("last", "esx01")
	w.notThrough(j)
	for n := m.retryMax() + 1; n < m.retryMax()+4; n++ {
		says := fmt.Sprintf("connection lost — trying again at %s (try %d; it is not given up). relay: i/o timeout", clockAt(*j.RetryAt), n)
		if wait := j.RetryAt.Sub(w.now); j.RetryNo != n || wait < time.Hour || wait > 70*time.Minute || j.Detail != says {
			t.Fatalf("try %d in %s: %s", j.RetryNo, wait, j.Detail)
		}
		// Others wait for the same host by then: they go first.
		other.State, last.State = "synced", "synced"
		w.start(other)
		w.start(last)
		if other.State != "syncing" || last.QueuedAt == nil {
			t.Fatalf("not the case that is meant: %s, %s", other.State, last.State)
		}
		w.now = j.RetryAt.Add(time.Second)
		m.runRetry(j)
		if m.queueTick(); j.State != "failed" || j.QueuedAt == nil || j.RetryAt != nil || j.QueuePos != 2 || !strings.HasPrefix(j.Detail, "waits its turn: ") || !j.notThrough() {
			t.Fatalf("due, and its host is taken: %s, in the line %v, number %d, tried again at %v: %s", j.State, j.QueuedAt, j.QueuePos, j.RetryAt, j.Detail)
		}
		other.State = "synced"
		if m.queueTick(); last.State != "syncing" || j.State != "failed" {
			t.Fatalf("a place is free: %s, and the copy that does not get through %s", last.State, j.State)
		}
		last.State = "synced"
		if m.queueTick(); j.State != "syncing" || j.RetryNo != n {
			t.Fatalf("its turn: %s, try %d: %s", j.State, j.RetryNo, j.Detail)
		}
		m.passDone(j, nil, "relay: i/o timeout")
	}
	// Data gets through: the next break is the first one again.
	w.now = j.RetryAt.Add(time.Second)
	m.runRetry(j)
	m.dataSeen(j, w.now)
	if j.RetryNo != 0 || j.notThrough() {
		t.Fatalf("it gets through, and is still counted: %d", j.RetryNo)
	}
	if m.passDone(j, nil, "relay: i/o timeout"); j.RetryNo != 1 || j.RetryMax != m.retryMax() {
		t.Fatalf("broken off once more: try %d of %d", j.RetryNo, j.RetryMax)
	}
	// Its cutover is wanted by now: those tries are its own, and they end.
	j.RetryAt = nil
	w.notThrough(j)
	for i := 0; j.RetryAt != nil && i < 20; i++ {
		w.now = j.RetryAt.Add(time.Second)
		if m.runRetry(j); i == 0 {
			j.copyComesFirst(w.now, 0)
		}
		m.passDone(j, nil, "relay: i/o timeout")
		if j.RetryAt != nil && (j.RetryNo != i+1 || j.RetryMax != m.retryMax()) {
			t.Fatalf("the copy before a cutover: %d of %d after %d", j.RetryNo, j.RetryMax, i+1)
		}
	}
	if j.RetryAt != nil || !strings.Contains(j.Detail, "gave up after 5 automatic tries") {
		t.Fatalf("the copy before a cutover: next at %v: %s", j.RetryAt, j.Detail)
	}
	// Nothing gets better by waiting.
	j.ThenCutover = false
	w.notThrough(j)
	w.now = j.RetryAt.Add(time.Second)
	m.runRetry(j)
	if m.passDone(j, nil, "disk0: the new VM's disk is too small"); j.RetryAt != nil || j.RetryNo != 0 || !strings.HasPrefix(j.Detail, "disk0: the new VM's disk is too small") {
		t.Fatalf("a failure of another kind: next at %v, try %d: %s", j.RetryAt, j.RetryNo, j.Detail)
	}
}

// What takes a copy that is tried again within minutes for one that runs soon does not take one
// for it that is tried every hour: its agent can be updated, its services are given back, the
// new VM can be started from the last copy, "start the copies" of its wave starts it at once,
// and a planned cutover has it tried sooner.
func TestWhatDoesNotWaitForAnHourlyTry(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("j", "esx01")
	src := m.Nodes["s-j"]
	src.wasOn, src.backAt = true, w.now.Add(-time.Hour)
	at := w.now.Add(time.Minute)
	for _, hourly := range []bool{false, true} {
		j.State, j.PassNo, j.Passes, j.LostPass = "failed", 1, []Pass{{No: 1, Start: w.now, Error: "relay: i/o timeout"}}, 1
		j.RetryAt, j.RetryNo, j.RetryMax = &at, 1, m.retryMax()
		if hourly {
			j.RetryNo, j.RetryMax = 6, 0
		}
		if got := m.agentPassBusy(src); got == hourly {
			t.Errorf("every hour %v: its agent is busy: %v", hourly, got)
		}
		if got := svcUndecided(j); got == hourly {
			t.Errorf("every hour %v: its services stay stopped: %v", hourly, got)
		}
		if got := unreadableNow(j); got != hourly {
			t.Errorf("every hour %v: the start from the last copy is offered: %v", hourly, got)
		}
		if got := waveStarts(j, false); got != hourly {
			t.Errorf("every hour %v: the start of its wave is for it: %v", hourly, got)
		}
	}
	// The next try is an hour away when the time of its cutover comes.
	due := w.now.Add(time.Hour)
	j.RetryAt, j.Detail = &due, "connection lost"+againAt+clockAt(due)+" (try 6; it is not given up)"
	if m.trySooner(j); !j.RetryAt.Equal(w.now) || j.RetryNo != 6 || j.Detail != "connection lost"+againAt+clockAt(w.now)+" (try 6; it is not given up)" {
		t.Errorf("tried at %v, not at %v, try %d: %s", j.RetryAt, w.now, j.RetryNo, j.Detail)
	}
	due = w.now.Add(time.Hour)
	j.RetryAt = &due
	if m.trySooner(j); !j.RetryAt.Equal(w.now.Add(soonerEvery)) {
		t.Errorf("tried again at %v, %s after the one before", j.RetryAt, j.RetryAt.Sub(w.now))
	}
}

// A cutover is planned and the machine's copies did not get through: the copy that is due before
// it does not wait for the next hourly try, so that the final copy has little left to read.
func TestTheCopyBeforeAPlannedCutoverDoesNotWaitForTheHourlyTry(t *testing.T) {
	w := newAheadWorld(t, 48*time.Minute)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	plan := w.today("20:00")
	j := w.copied("db", "esx01", plan)
	w.now = w.today("16:00")
	j.State, j.LostPass, j.RetryNo, j.RetryMax = "failed", 3, 7, 0
	hourly := func() {
		due := w.now.Add(time.Hour)
		j.RetryAt, j.Detail = &due, "connection lost"+againAt+clockAt(due)+" (try 7; it is not given up)"
	}
	hourly()
	begins, ok := m.compareStarts()[j.ID]
	if !ok || !begins.After(w.now.Add(time.Hour)) || !begins.Before(plan) {
		t.Fatalf("the copy before the cutover at %v begins at %v (%v)", plan, begins, ok)
	}
	if m.compareTick(); !j.RetryAt.Equal(w.now.Add(time.Hour)) {
		t.Errorf("hours before it is due it is tried at %v: %s", j.RetryAt, j.Detail)
	}
	w.now = begins.Add(-10 * time.Minute)
	hourly()
	if m.compareTick(); !j.RetryAt.Equal(begins) || !strings.Contains(j.Detail, againAt+clockAt(begins)) {
		t.Errorf("due at %v, its line names a later try, %v: %s", begins, j.RetryAt, j.Detail)
	}
	w.now = begins.Add(time.Minute)
	hourly()
	if m.compareTick(); !j.RetryAt.Equal(w.now) || !strings.Contains(j.Detail, againAt+clockAt(w.now)) {
		t.Errorf("due since %v, it is tried at %v, not now (%v): %s", begins, j.RetryAt, w.now, j.Detail)
	}
	m.Nodes[j.SourceNode].LastSeen = time.Now().Add(-time.Hour)
	w.now = w.now.Add(soonerEvery)
	hourly()
	if m.compareTick(); !j.RetryAt.Equal(w.now.Add(time.Hour)) {
		t.Errorf("a machine that is away is tried at %v: %s", j.RetryAt, j.Detail)
	}
}

// A person hears of it once, when the first tries are over, and not every hour.
func TestACopyThatDoesNotGetThroughIsToldOnce(t *testing.T) {
	h := newHookSrv(t)
	m, _, _ := notifyTestManager(t, h, nil)
	w := &paceWorld{t: t, m: m, now: time.Now()}
	do := func(f func()) {
		m.mu.Lock()
		f()
		m.save()
		m.mu.Unlock()
		m.testRound()
	}
	var j *Job
	do(func() {
		m.now = func() time.Time { return w.now }
		j = w.job("db01", "esx01")
	})
	for i := 0; i < m.retryMax(); i++ {
		do(func() { w.breaksOff(j) })
	}
	if n := len(h.calls()); n != 0 {
		t.Fatalf("%d messages in the first tries", n)
	}
	for i := 0; i < 3; i++ {
		do(func() { w.breaksOff(j) })
		do(func() { w.now = j.RetryAt.Add(time.Second); m.runRetry(j) }) // it runs
		do(func() {
			if j.State != "syncing" {
				t.Errorf("%s: %s", j.State, j.Detail)
			}
		})
	}
	msgs := h.msgs(t)
	if len(msgs) != 1 || msgs[0].Kind != "machine.failed" || msgs[0].Cause != causeNotThrough || !strings.HasPrefix(msgs[0].Text, "db01: The copy breaks off in every try") || !strings.Contains(msgs[0].Text, "relay: i/o timeout") {
		t.Fatalf("%d messages: %+v", len(msgs), msgs)
	}
	// It gets through, and one day it does not again.
	do(func() { m.dataSeen(j, w.now) })
	do(func() { m.passDone(j, nil, "relay: i/o timeout") })
	if n := len(h.calls()); n != 1 {
		t.Fatalf("%d messages after one break", n)
	}
	for i := 0; i < m.retryMax(); i++ {
		do(func() { w.breaksOff(j) })
	}
	if n := len(h.calls()); n != 2 {
		t.Fatalf("%d messages after the second time", n)
	}
}

// The list of a machine's copies holds the last ones, and a try that broke off leaves it before
// one that ended well: "was it ever copied" is asked of that list. The last two always stay.
func TestTheListOfCopiesKeepsThoseThatEndedWell(t *testing.T) {
	list := func(n int, ok func(no int) bool, numbered bool) *Job {
		j := &Job{}
		for k := 1; k <= n; k++ {
			p := Pass{OK: ok(k)}
			if numbered {
				p.No = k
			}
			j.PassNo, j.Passes = k, append(j.Passes, p)
			if numbered || k == n {
				j.dropOldest()
			}
		}
		return j
	}
	numbers := func(j *Job) (out []int) {
		for _, p := range j.Passes {
			out = append(out, p.No)
		}
		return out
	}
	want := func(name string, j *Job, from ...[2]int) {
		t.Helper()
		var l []int
		for _, r := range from {
			for k := r[0]; k <= r[1]; k++ {
				l = append(l, k)
			}
		}
		if got := numbers(j); len(j.Passes) != passesKept || fmt.Sprint(got) != fmt.Sprint(l) {
			t.Errorf("%s: %v, want %v", name, got, l)
		}
	}
	want("all ended well", list(200, func(int) bool { return true }, true), [2]int{151, 200})
	want("40, and then the line was down for a week", list(208, func(n int) bool { return n <= 40 }, true), [2]int{1, 40}, [2]int{199, 208})
	want("the last one before this copy was lost", list(51, func(n int) bool { return n < 50 }, true), [2]int{2, 51})
	want("from an earlier version", list(53, func(n int) bool { return n != 7 && n != 9 }, false), [2]int{2, 6}, [2]int{8, 8}, [2]int{10, 53})
}

// A machine falls silent in the middle of its copy, for two minutes or for days: no try is
// spent on it. Its copy goes back to the place in the line that it had, and goes on when the
// machine is back: the same one, when its program says that it is still at it.
func TestALostCopyGoesBackToItsPlace(t *testing.T) {
	for _, stillRuns := range []bool{true, false} {
		w := newPaceWorld(t)
		m := w.m
		m.mu.Lock()
		m.Options.CopiesPerHost = 1
		j, other := w.job("j", "esx01"), w.job("other", "esx01")
		w.start(j)
		w.now = w.now.Add(time.Minute)
		w.start(other)
		src := m.Nodes["s-j"]
		tick := func(d time.Duration) {
			w.now = w.now.Add(d)
			for _, id := range []string{"r-j", "s-other", "r-other"} {
				m.Nodes[id].LastSeen = time.Now()
			}
			m.mu.Unlock()
			m.schedulerTick()
			m.mu.Lock()
		}
		tick(0)
		src.queue, src.LastSeen = nil, time.Now().Add(-m.silentAfter-time.Second)
		if tick(0); j.State != "failed" || j.LostPass != 1 || j.RetryNo != 1 || j.RetryAt == nil {
			t.Fatalf("silent: %s, lost %d, try %d at %v: %s", j.State, j.LostPass, j.RetryNo, j.RetryAt, j.Detail)
		}
		other.State, other.QueuedAt = "synced", nil
		tick(2 * time.Minute)
		if j.QueuedAt == nil || j.RetryAt != nil || j.RetryNo != 1 || j.Detail != sourceInLine || !j.QueuedAt.Equal(j.Passes[0].Start) {
			t.Fatalf("its try is due: in the line since %v, try %d at %v: %s", j.QueuedAt, j.RetryNo, j.RetryAt, j.Detail)
		}
		lines := len(j.Log)
		for i := 0; i < 5; i++ {
			tick(20 * time.Hour)
		}
		if j.QueuedAt == nil || j.RetryNo != 1 || j.Detail != sourceInLine || len(j.Log) != lines || j.PassNo != 1 {
			t.Fatalf("days later: %v, try %d, pass %d: %s\n%s", j.QueuedAt, j.RetryNo, j.PassNo, j.Detail, logOf(j))
		}
		src.LastSeen = time.Now()
		if tick(0); j.State != "failed" || j.PassNo != 1 || strings.Contains(j.Detail, "not reporting in") {
			t.Fatalf("back: %s, pass %d: %s", j.State, j.PassNo, j.Detail)
		}
		if stillRuns {
			if !m.resumeLost(j, &Report{Job: "j", Pass: 1, Progress: &transfer.Progress{TotalDone: 1 << 20}}) || j.State != "syncing" || j.QueuedAt != nil || j.PassNo != 1 {
				t.Fatalf("its program is still at it: %s, in the line %v, pass %d", j.State, j.QueuedAt, j.PassNo)
			}
			if tick(awayGrace + time.Second); j.PassNo != 1 || j.State != "syncing" {
				t.Fatalf("a second copy beside it: pass %d, %s", j.PassNo, j.State)
			}
		} else {
			src.LastSeen = time.Now()
			if tick(awayGrace + time.Second); j.State != "syncing" || j.PassNo != 2 || j.QueuedAt != nil {
				t.Fatalf("nothing runs there: %s, pass %d: %s", j.State, j.PassNo, j.Detail)
			}
		}
		m.mu.Unlock()
	}
}

// "Stop retrying" also ends a try that is due and stands in its line, its machine away.
func TestStopRetryingEndsATryInItsLine(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	j := w.job("j", "esx01")
	src := m.Nodes[j.SourceNode]
	w.breaksOff(j)
	src.LastSeen = time.Now().Add(-time.Hour)
	w.now = j.RetryAt.Add(time.Second)
	if m.runRetry(j); j.QueuedAt == nil || j.RetryAt != nil || j.RetryNo != 1 {
		t.Fatalf("not the case that is meant: in the line since %v, try %d at %v: %s", j.QueuedAt, j.RetryNo, j.RetryAt, j.Detail)
	}
	m.mu.Unlock()
	if err := m.Action("j", "stop-retry", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if copyStands(j) || j.RetryNo != 0 || j.Detail != retryEnded {
		t.Errorf("in the line since %v, try %d: %s", j.QueuedAt, j.RetryNo, j.Detail)
	}
	src.LastSeen = time.Now()
	if m.queueTick(); j.State != "failed" {
		t.Errorf("a copy started after Stop retrying: %s", j.State)
	}
}

// The hourly try of a PC that is asleep stands in its line. A cutover ordered then is refused, and
// nothing else has changed: the line does not say that it is not tried again by itself.
func TestARefusedOrderLeavesATryInItsLine(t *testing.T) {
	w := hoursWorld(t)
	m := w.m
	m.mu.Lock()
	j := w.job("j", "esx01")
	src := m.Nodes["s-j"]
	src.Machine = &inventory.Machine{Hostname: "pc", Platform: "windows", OS: "Windows 11 Pro"}
	w.clockTo("20:00")
	w.notThrough(j)
	for j.QueuedAt == nil && w.now.Hour() != 3 {
		w.now = j.RetryAt.Add(time.Second)
		if m.runRetry(j); j.State == "syncing" {
			m.passDone(j, nil, "relay: i/o timeout")
		}
	}
	src.LastSeen = time.Now().Add(-time.Hour)
	w.clockTo("04:00")
	m.queueTick()
	was, n, no := j.Detail, j.RetryNo, j.QueuedAt
	if no == nil || j.RetryAt != nil || n == 0 || !strings.HasPrefix(was, "waits: ") {
		t.Fatalf("the try is in no line: %v %v %d %q", no, j.RetryAt, n, was)
	}
	m.mu.Unlock()
	if err := m.Action("j", "cutover", ""); err == nil {
		t.Fatal("the cutover of a machine that is away was taken")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Detail != was || j.RetryNo != n || j.QueuedAt != no {
		t.Errorf("after the refused order: try %d (%d), in the line %v: %q", j.RetryNo, n, j.QueuedAt != nil, j.Detail)
	}
	if !loggedIn(j, "the machine is tried again by itself as before, in its turn") {
		t.Errorf("not in the record: %q", j.Log)
	}
	src.LastSeen = time.Now()
	if m.queueTick(); j.State != "syncing" {
		t.Errorf("back: %s %q", j.State, j.Detail)
	}
}

// A manager that is started anew goes on with these tries where they were: one that was due is
// made at its time, and one that ran is made again, with its number.
func TestARestartKeepsTheHourlyTries(t *testing.T) {
	w := newPauseWorld(t)
	w.act("sync")
	try := func() {
		at := w.m.now().Add(-time.Second)
		w.j.RetryAt = &at
		if w.m.runRetry(w.j); w.j.State != "syncing" {
			t.Fatalf("try %d did not start: %s: %s", w.j.RetryNo, w.j.State, w.j.Detail)
		}
	}
	w.m.mu.Lock()
	w.m.passDone(w.j, nil, "relay: i/o timeout")
	for i := 0; i < w.m.retryMax(); i++ {
		try()
		w.m.passDone(w.j, nil, "relay: i/o timeout")
	}
	n, at := w.j.RetryNo, w.j.RetryAt
	if !w.j.notThrough() || at == nil {
		t.Fatalf("not the case that is meant: try %d of %d at %v", n, w.j.RetryMax, at)
	}
	w.m.save()
	w.m.mu.Unlock()

	w.restart(false)
	w.m.mu.Lock()
	if !w.j.notThrough() || w.j.RetryNo != n || w.j.RetryAt == nil || !w.j.RetryAt.Equal(*at) {
		t.Fatalf("after the restart: try %d of %d at %v, was %d at %v: %s", w.j.RetryNo, w.j.RetryMax, w.j.RetryAt, n, at, w.j.Detail)
	}
	try()
	if p := w.j.Passes[len(w.j.Passes)-1]; p.Retry != n {
		t.Errorf("its copy is try %d, want %d", p.Retry, n)
	}
	w.m.save()
	w.m.mu.Unlock()

	w.restart(false)
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	if !w.j.notThrough() || w.j.RetryNo != n || w.j.RetryAt == nil || time.Until(*w.j.RetryAt) > restartResumeAfter {
		t.Fatalf("after a restart during a try: try %d of %d at %v, was %d: %s", w.j.RetryNo, w.j.RetryMax, w.j.RetryAt, n, w.j.Detail)
	}
}

// A machine set to "Direct only": its line breaks in the middle of a copy, and is still down when the
// next try begins. That try ends at once and otherwise than a broken line does ("no relay is allowed").
// It is a try like any other: in all, then every hour. Where nothing ever went that way, a person is
// told at once what to open, and nothing is tried.
func TestADirectLineThatIsDownIsTriedAgain(t *testing.T) {
	const old = "cannot reach the destination VM at 192.0.2.7:7443 and no relay is allowed for this job"
	for _, said := range []string{old, old + ": open that port from the source to the new VM, or set its data path to auto (then the copy may go through the manager)"} {
		w := newPaceWorld(t)
		m := w.m
		m.mu.Lock()
		never := w.job("never", "")
		never.Path = "direct"
		w.start(never)
		if m.passDone(never, nil, said); never.State != "failed" || never.RetryNo != 0 || never.RetryAt != nil || never.Detail != said {
			t.Errorf("nothing ever went that way: try %d at %v: %s", never.RetryNo, never.RetryAt, never.Detail)
		}
		j := w.job("j", "")
		j.Path = "direct"
		w.start(j)
		m.dataSeen(j, w.now)
		m.passDone(j, nil, "giving up after 21 attempts (the first and 20 retries) in a row that brought nothing new: dial tcp 192.0.2.7:7443: i/o timeout")
		for n := 2; n <= m.retryMax()+2; n++ {
			if j.RetryAt == nil {
				t.Errorf("try %d is the last one: %s", n-1, j.Detail)
				break
			}
			w.now = j.RetryAt.Add(time.Second)
			m.runRetry(j)
			if m.passDone(j, nil, said); j.RetryNo != n || j.RetryAt == nil {
				t.Errorf("its line is still down at try %d: try %d at %v: %s", n-1, j.RetryNo, j.RetryAt, j.Detail)
				break
			}
		}
		if !j.notThrough() || !strings.HasSuffix(j.Detail, "it is not given up). "+said) {
			t.Errorf("after all of its tries: %d of %d: %s", j.RetryNo, j.RetryMax, j.Detail)
		}
		// Its cutover: that one is given up after its tries, because a person waits for it.
		j.RetryNo, j.RetryMax, j.RetryAt = 0, 0, nil
		for n := 0; n <= m.retryMax(); n++ {
			m.scheduleRetry(j, true, said)
		}
		if j.RetryNo != 0 || j.RetryAt != nil || !strings.Contains(j.Detail, "gave up after 5 automatic tries") {
			t.Errorf("its cutover: try %d at %v: %s", j.RetryNo, j.RetryAt, j.Detail)
		}
		m.mu.Unlock()
	}
}
