package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/transfer"
)

// stoodRig is a VM read through its vSphere, copied once and copied again every 30 minutes,
// at 10:00 in a manager that shows the time of Bangkok (UTC+7).
func stoodRig(t *testing.T) (m *Manager, j *Job, copied func(st *platform.Stood)) {
	t.Helper()
	m, j, src, clk := retryRig(t)
	m.mu.Lock()
	src.Machine.Platform = "vmware"
	m.Options.TimeZone = "+07:00"
	m.setShownZone()
	clk.t = time.Now()
	j.IntervalMin = 30
	m.mu.Unlock()
	t.Cleanup(func() { shownZone.Store(time.UTC) })
	// copied has a copy end that stopped the VM for so long.
	copied = func(st *platform.Stood) {
		t.Helper()
		startFor(t, m, j, false)
		if j.State != "syncing" {
			t.Fatalf("%s: %s", j.State, j.Detail)
		}
		if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Result: &transfer.SendResult{}, Stood: st}); err != nil {
			t.Fatal(err)
		}
		if p := lastCopy(j); j.State != "synced" || st != nil && (p == nil || p.Stood == nil || p.Stood.Longest() != st.Longest() || p.Stood.Busy != nil) {
			t.Fatalf("%s: %+v", j.State, p)
		}
	}
	copied(nil)
	return m, j, copied
}

// busyDay: a VM that does much in every hour of the day (UTC) but in this one.
func busyDay(quiet int) []int {
	l := make([]int, 24)
	for h := range l {
		l[h] = 5000
	}
	l[quiet] = 100
	return l
}

func (j *Job) nextIn() time.Duration { return time.Until(j.NextSync).Round(time.Minute) }

// A copy that stopped its VM for seconds is not made every half hour any more, but once a
// day, in the hour in which the VM does least. The record says so once. A person who wants
// them as they were has it so for good.
func TestAVMThatStandsStillForLongIsCopiedOnceADay(t *testing.T) {
	m, j, copied := stoodRig(t)
	if copied(&platform.Stood{Made: 300, Gone: 1900}); j.IntervalMin != 30 || j.Daily != nil || j.nextIn() != 30*time.Minute {
		t.Fatalf("after a short stop: every %d min, %+v, next in %s", j.IntervalMin, j.Daily, j.nextIn())
	}
	quiet := (time.Now().UTC().Hour() + 12) % 24
	copied(&platform.Stood{Made: 300, Gone: 4200, Busy: busyDay(quiet)})
	if j.IntervalMin != 24*60 || j.Daily == nil || j.Daily.Was != 30 || j.Daily.Stood.Gone != 4200 || j.NextSync.UTC().Hour() != quiet || j.nextIn() < 11*time.Hour || j.nextIn() > 13*time.Hour {
		t.Fatalf("after a long one: every %d min, %+v, next %s", j.IntervalMin, j.Daily, j.NextSync)
	}
	line := "its copies start by themselves once a day from now on, about " + clockAt(j.NextSync) + ", and not every 30 min"
	if !logHas(j, "and for 4.2 s when it was removed") || !logHas(j, line) {
		t.Fatalf("wants %q in %v", line, j.Log)
	}
	// The next ones: the day after, and nothing is said again.
	lines, at := strings.Count(logOf(j), "once a day"), j.Daily.At
	copied(&platform.Stood{Made: 300, Gone: 200})
	if j.IntervalMin != 24*60 || j.Daily.At != at || j.nextIn() < 11*time.Hour || strings.Count(logOf(j), "once a day") != lines {
		t.Fatalf("every %d min, next in %s, %v", j.IntervalMin, j.nextIn(), j.Log)
	}
	if err := m.Action(j.ID, "interval", "30"); err != nil {
		t.Fatal(err)
	}
	copied(&platform.Stood{Gone: 6000, Busy: busyDay(quiet)})
	if j.IntervalMin != 30 || j.nextIn() != 30*time.Minute {
		t.Fatalf("a person wanted them every 30 min: every %d min, next in %s", j.IntervalMin, j.nextIn())
	}
}

// What is left as it is: the first copy says little of the later ones; one that a person
// starts, and one that comes once a day or less often, comes when it was said.
func TestWhereALongStopChangesNothing(t *testing.T) {
	long := func() *platform.Stood { return &platform.Stood{Gone: 9000, Busy: busyDay(3)} }
	m, j, copied := stoodRig(t)
	j.Passes = nil
	if copied(long()); j.IntervalMin != 30 || j.Daily != nil {
		t.Errorf("the first copy: every %d min, %+v", j.IntervalMin, j.Daily)
	}
	for _, min := range []int{0, 24 * 60, 7 * 24 * 60} {
		m.mu.Lock()
		j.IntervalMin, j.NextSync = min, time.Time{}
		m.mu.Unlock()
		if copied(long()); j.IntervalMin != min || j.Daily != nil || min > 0 && j.nextIn() != time.Duration(min)*time.Minute || min == 0 && !j.NextSync.IsZero() {
			t.Errorf("every %d min: now %d, %+v, next %s", min, j.IntervalMin, j.Daily, j.NextSync)
		}
	}
}

// Another server that watches this one takes a second for its end: there it counts sooner.
func TestAWatchedServerCountsSooner(t *testing.T) {
	for _, c := range []struct {
		kind string
		want int
	}{{inventory.StandAddress, 24 * 60}, {inventory.StandCluster, 24 * 60}, {inventory.StandDomain, 30}} {
		m, j, copied := stoodRig(t)
		m.mu.Lock()
		pairSays(m, j, inventory.Machine{StandIns: []inventory.StandIn{{Kind: c.kind, Name: "x", Addrs: []string{"192.0.2.10"}}}})
		m.mu.Unlock()
		if copied(&platform.Stood{Gone: 1100}); j.IntervalMin != c.want {
			t.Errorf("%s: every %d min", c.kind, j.IntervalMin)
		}
	}
}

// The hour: at night where the VM does the same all day or nobody counts it, and never in
// the times without copies.
func TestTheQuietHourOfAVM(t *testing.T) {
	m, j, _ := stoodRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	flat := busyDay(9)
	flat[9] = 4900
	gaps := busyDay(9)
	gaps[9] = -1
	for _, c := range []struct {
		what  string
		busy  []int
		times *Times
		want  int // UTC
	}{
		{"nobody counts it", nil, nil, 20}, // 03:00 in Bangkok
		{"a list that is none", []int{1, 2, 3}, nil, 20},
		{"the same all day", flat, nil, 20},
		{"one hour is not known", gaps, nil, 20},
		{"by day", busyDay(5), nil, 5},
		{"by day, and no copies then", busyDay(5), noCopiesFrom("11:00", "14:00", "+07:00"), 20},
		{"nobody counts it, and no copies then", nil, noCopiesFrom("22:00", "05:00", "+07:00"), 22},
	} {
		m.Options.Times = c.times
		if h := m.quietHour(j, c.busy); h != c.want {
			t.Errorf("%s: %d o'clock, wants %d", c.what, h, c.want)
		}
	}
}

// Many machines have the same quiet hour: they are spread over it.
func TestTheQuietHourIsShared(t *testing.T) {
	at := map[int]bool{}
	for _, id := range []string{"j1", "j2", "j3", "j4", "j5", "j6", "j7", "j8"} {
		at[(&Job{ID: id}).minuteOf(20)] = true
	}
	for m := range at {
		if m < 20*60 || m >= 21*60 {
			t.Errorf("%d is not in the hour", m)
		}
	}
	if len(at) < 5 {
		t.Errorf("8 machines begin at %d times", len(at))
	}
}

// A wave that gets another interval gives it to its machines, this one too; the next long
// stop counts again.
func TestAWavesIntervalAfterALongStop(t *testing.T) {
	m, j, copied := stoodRig(t)
	m.mu.Lock()
	old := &Wave{Name: "w1", IntervalMin: 30}
	m.Waves = map[string]*Wave{"w1": old}
	j.Wave = "w1"
	j.setGave("interval", true)
	m.mu.Unlock()
	copied(&platform.Stood{Gone: 4200})
	m.mu.Lock()
	m.waveReapply(old, &Wave{Name: "w1", IntervalMin: 60})
	m.mu.Unlock()
	if j.IntervalMin != 60 || j.Daily != nil || j.nextIn() != time.Hour {
		t.Fatalf("every %d min, %+v, next in %s", j.IntervalMin, j.Daily, j.nextIn())
	}
	if copied(&platform.Stood{Gone: 4200}); j.IntervalMin != 24*60 || j.Daily.Was != 60 {
		t.Fatalf("every %d min, %+v", j.IntervalMin, j.Daily)
	}
}

// Of two servers that stand in for each other one is not copied while the other one is, and
// not in the minutes after it: each copy stops its server for a moment.
func TestTwoThatStandInAreNotCopiedTogether(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 16
	one, two, other := w.job("srv1", "esx01"), w.job("srv2", "esx02"), w.job("db9", "esx03")
	for _, j := range []*Job{one, two} {
		pairSays(m, j, inventory.Machine{StandIns: []inventory.StandIn{vrrpAddress}})
	}
	all := []*Job{one, two, other}
	due := func() (running string) {
		for _, j := range all {
			if j.State != "syncing" {
				j.IntervalMin, j.NextSync = 30, time.Now().Add(-time.Second)
			}
		}
		m.mu.Unlock()
		m.schedulerTick()
		m.mu.Lock()
		for _, j := range all {
			if j.State == "syncing" {
				running += j.Name + " "
			}
		}
		return running
	}
	for _, j := range all {
		j.State = "synced"
		j.Passes = []Pass{{Start: w.now.Add(-time.Hour), OK: true, Seconds: 60}}
	}
	got := due()
	first, second := one, two
	if got == "srv2 db9 " {
		first, second = two, one
	} else if got != "srv1 db9 " {
		t.Fatalf("all three are due: %q run", got)
	}
	if d := second.nextIn(); d != time.Minute {
		t.Errorf("the other one is looked at again in %s", d)
	}
	// It reads for hours: the other one is not kept waiting for that.
	p := &first.Passes[len(first.Passes)-1]
	p.CompareAll, p.Start = true, w.now.Add(-3*time.Minute)
	if got = due(); !strings.Contains(got, second.Name) {
		t.Errorf("beside a copy of everything: %q run", got)
	}
	// One that has just ended counts as well.
	second.State, second.Passes = "synced", second.Passes[:1]
	first.State, first.NextSync, *p = "synced", time.Now().Add(time.Hour), Pass{Start: w.now.Add(-2 * time.Minute), Seconds: 90, OK: true}
	all = []*Job{second}
	if got = due(); got != "" {
		t.Errorf("30 seconds after the end of the other one: %q run", got)
	}
	p.Start = w.now.Add(-5 * time.Minute)
	if got = due(); got != second.Name+" " {
		t.Errorf("minutes after it: %q run", got)
	}
	// That one is copied every 2 minutes: it is due again before those minutes are over, each
	// time, and the other one never had its turn.
	first.IntervalMin = 2
	for _, x := range []struct {
		ended time.Duration
		want  string
	}{{50 * time.Second, ""}, {70 * time.Second, second.Name + " "}} {
		second.State, second.Passes = "synced", second.Passes[:1]
		p.Start = w.now.Add(-x.ended - 90*time.Second)
		if got = due(); got != x.want {
			t.Errorf("%s after a copy of one that is copied every 2 minutes: %q run", x.ended, got)
		}
	}
	first.IntervalMin = 30
	// An agent reads its machine without a snapshot of the VM.
	second.State, second.Passes = "synced", second.Passes[:1]
	p.Start = w.now.Add(-time.Minute)
	m.Nodes[second.SourceNode].Machine.Platform = "linux"
	if got = due(); got != second.Name+" " {
		t.Errorf("a machine with an agent: %q run", got)
	}
}
