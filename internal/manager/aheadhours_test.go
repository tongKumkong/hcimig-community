package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// hoursOf: when the copies of j began, as HH:MM.
func (w *aheadWorld) hoursOf(j *Job) string {
	var s []string
	for _, at := range w.begun[j] {
		s = append(s, at.Format("15:04"))
	}
	return strings.Join(s, " ")
}

// today is a time of the test's day.
func (w *aheadWorld) today(hhmm string) time.Time {
	at, _ := time.Parse("15:04", hhmm)
	return time.Date(w.now.Year(), w.now.Month(), w.now.Day(), at.Hour(), at.Minute(), 0, 0, time.UTC)
}

// Whoever has no copies from 08:00 to 18:00 means the day of a cutover too. Only the last copy
// before it runs in these hours, begun as late as its expected time allows (half as much again,
// and a quarter of an hour), and only where the time after them is too short for it.
func TestTheLastCopyBeforeAPlannedCutoverInTheHours(t *testing.T) {
	for _, c := range []struct {
		plan  string
		takes int    // minutes, by what its copies took so far
		every int    // minutes
		want  string // when its copies begin
	}{
		{"18:30", 21, 0, "17:40"},
		{"18:30", 8, 0, "18:00"},
		{"19:30", 21, 0, "18:40"},
		{"12:00", 21, 0, "11:10"}, // in the middle of them
		// It takes three hours. What was written meanwhile is copied after the hours; the cutover
		// brings what is over in minutes, and does not wait for more than that.
		{"18:30", 181, 0, "13:40 18:00"},
		{"21:00", 181, 0, "16:10 20:10"},
		{"17:00", 101, 0, "14:10"},
		{"17:00", 181, 0, "12:10 16:05"},
		// Copied every four hours, and every hour: none of those begins in these hours.
		{"18:30", 21, 240, "17:40"},
		{"18:30", 21, 60, "07:30 18:00"},
		{"12:00", 21, 60, "07:30 11:40"},
	} {
		w := newAheadWorld(t, 0)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			plan := w.today(c.plan)
			w.day = time.Duration(float64(c.takes) * float64(time.Minute) * 24 / plan.Sub(w.now.AddDate(0, 0, -1)).Hours())
			w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
			j := w.copied("db", "esx01", plan)
			switch j.IntervalMin = c.every; c.every {
			case 60:
				j.NextSync = w.today("07:30")
			case 240:
				j.NextSync = w.today("12:00")
			}
			w.play(plan)
			if got := w.hoursOf(j); got != c.want {
				t.Errorf("a cutover at %s, its last copy takes %d min, copied every %d min: they begin at %q, want %q", c.plan, c.takes, c.every, got, c.want)
			}
		}()
	}
}

// The first copy of a machine is its last one before a cutover too, for as long as it is not
// through. In these hours it is paused, and goes on in them only from when on it has to. With
// more than a day to go that is seen again each time they begin.
func TestAFirstCopyBeforeAPlannedCutoverInTheHours(t *testing.T) {
	for _, c := range []struct {
		name  string
		days  int
		plan  string
		takes time.Duration // in all; it begins at 07:00
		group bool          // the plan is that of its application group
		want  string        // when it begins and goes on
	}{
		{"through before them", 0, "18:30", 45 * time.Minute, false, "07:00"},
		{"three hours", 0, "18:30", 3 * time.Hour, false, "07:00 15:05"},
		{"three hours, a group", 0, "18:30", 3 * time.Hour, true, "07:00 15:05"},
		{"there is time for it after them", 0, "21:30", 3*time.Hour - 20*time.Minute, false, "07:00 18:00"},
		{"it needs all of the day", 0, "18:30", 9 * time.Hour, false, "07:00"},
		{"in the middle of them", 0, "12:00", 2 * time.Hour, false, "07:00 10:10"},
		// At 08:00 it needs a part of this day, and at 08:00 of the next one only half an hour.
		{"the day after", 1, "18:30", 19 * time.Hour, false, "07:00 14:20 17:40"},
	} {
		w := newAheadWorld(t, 10*time.Minute)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
			plan := w.today(c.plan).AddDate(0, 0, c.days)
			j := w.first("new", "esx01", plan, c.takes)
			if c.group {
				j.CutoverPlan, j.AppGroup = nil, "shop"
				m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop", Plan: &plan}}
			}
			w.start(j)
			for w.now.Before(plan) && lastCopy(j) == nil {
				w.play(w.now.Add(time.Minute))
			}
			if got := w.hoursOf(j); got != c.want || lastCopy(j) == nil {
				t.Errorf("%s: it goes on at %q, want %q; at %s it is %s %q", c.name, got, c.want, w.now.Format("02 15:04"), j.State, j.Detail)
			}
		}()
	}
}

// A wave from one host. In these hours each of its machines is copied once, one after the other,
// and once more after them. First copies are reckoned with as many at once as the host takes:
// one by one they would have run by day, where two nights are enough.
func TestAWaveBeforeItsCutoverInTheHours(t *testing.T) {
	w := newAheadWorld(t, 10*time.Minute)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
	plan := w.today("18:30")
	for i := 0; i < 24; i++ {
		w.copied(fmt.Sprintf("m%02d", i), "esx01", plan)
	}
	from, to := w.today("08:00"), w.today("18:00")
	within := func(j *Job) (n int) {
		for _, at := range w.begun[j] {
			if !at.Before(from) && at.Before(to) {
				n++
			}
		}
		return n
	}
	w.play(to)
	if w.most > 1 {
		t.Errorf("in the hours %d of them are copied at once", w.most)
	}
	w.play(plan.Add(time.Minute))
	for _, j := range w.js {
		if n := within(j); n > 1 {
			t.Errorf("%s was copied %d times in the hours: %s", j.ID, n, w.hoursOf(j))
		}
	}
	if w.age > time.Hour || w.most > 3 {
		t.Errorf("at its planned time the last copy of a machine is %s old; %d at once (%s)", w.age, w.most, w.oldest)
	}

	w = newAheadWorld(t, 0)
	m2 := w.m
	m2.mu.Lock()
	defer m2.mu.Unlock()
	w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
	plan = w.today("18:30").AddDate(0, 0, 1)
	for i := 0; i < 6; i++ {
		w.start(w.first(fmt.Sprintf("new%d", i), "esx01", plan, 6*time.Hour))
	}
	w.play(w.today("23:00"))
	w.play(w.today("23:00").Add(9 * time.Hour))
	for _, j := range w.js {
		if within(j) > 0 || lastCopy(j) == nil {
			t.Errorf("%s: its first copy began and went on at %q, and is %s %q", j.ID, w.hoursOf(j), j.State, j.Detail)
		}
	}
}

// What is said of such a copy, and what becomes of it when the plan changes.
func TestTheLastCopyWaitsInTheHoursForItsTime(t *testing.T) {
	w := newAheadWorld(t, 0)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.now = w.today("10:00")
	w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
	plan := w.today("18:30")
	j := w.copied("db", "esx01", plan)
	w.day = 21 * time.Minute * 24 / 33 // from 10:00 of the day before
	for i := range j.Passes[1:] {
		j.Passes[i+1].Seconds = w.day.Seconds()
	}
	const hours = "waits: no copies until 18:00 UTC (Times and speed of all copies); this copy starts by itself "
	is := func(what, line, until, ahead string) {
		t.Helper()
		m.cmpStarts = nil
		m.queueTick()
		v := m.speedNow(j)
		if u := m.queueUntil(j); j.Detail != line || u == nil || u.Format("15:04") != until || v == nil || v.Do != doNone || v.Until == nil || v.Until.Format("15:04") != "18:00" {
			t.Errorf("%s: %q until %v, %+v", what, j.Detail, u, v)
		} else if got := v.Ahead; (got == nil) != (ahead == "") || got != nil && got.Format("15:04") != ahead {
			t.Errorf("%s: ahead at %v, want %q", what, got, ahead)
		}
		if j.NextSync = w.today("12:00"); m.nextSyncOf(j) == nil || m.nextSyncOf(j).Format("15:04") != until {
			t.Errorf("%s: its next copy by the schedule: %v", what, m.nextSyncOf(j))
		}
	}
	w.start(j) // a person asks for a copy
	is("asked for", hours+"at 17:40 UTC, in time for its planned cutover", "17:40", "17:40")
	later := plan.Add(time.Hour)
	j.CutoverPlan = &later
	is("put off", hours+"then", "18:00", "")
	j.CutoverPlan = nil
	is("taken back", hours+"then", "18:00", "")
	j.CutoverPlan = &plan
	is("planned again", hours+"at 17:40 UTC, in time for its planned cutover", "17:40", "17:40")
	w.play(w.today("17:40"))
	if j.State != "synced" || len(w.begun[j]) > 0 {
		t.Errorf("at 17:39: %s %q", j.State, j.Detail)
	}
	w.play(w.today("17:42"))
	if j.State != "syncing" || w.hoursOf(j) != "17:40" || !strings.Contains(logOf(j), "the time has come: the copy starts") {
		t.Fatalf("at 17:41: %s %q %v", j.State, j.Detail, j.Log)
	}
	// It runs, and the cutover is put off: it waits for the end of the hours like any other, also
	// when its start was looked up just before that.
	m.compareStarts()
	j.CutoverPlan = &later
	w.play(w.today("17:43"))
	const paused = "waits: no copies until 18:00 UTC (Times and speed of all copies); this copy goes on by itself "
	if j.State != "synced" || j.Detail != paused+"then, and what it copied is kept" {
		t.Errorf("put off while it runs: %s %q", j.State, j.Detail)
	}
	j.CutoverPlan = &plan
	w.play(w.today("17:44"))
	if j.State != "syncing" || w.hoursOf(j) != "17:40 17:43" {
		t.Errorf("planned again: %s %q, %s", j.State, j.Detail, w.hoursOf(j))
	}
}

// What needs longer begins earlier, or does not stop: a copy that compares everything, as a person
// ordered it; one that would have to read again, after a pause, what it has read: it stands still
// until its time, and goes on at full speed then. A first copy that a person stopped and ordered
// again is still needed.
func TestLongCopiesBeforeAPlannedCutoverInTheHours(t *testing.T) {
	w := newAheadWorld(t, 10*time.Minute)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
	plan := w.today("18:30")
	verify, again := w.copied("verify", "esx01", plan), w.first("again", "esx02", plan, 4*time.Hour)
	w.now = w.today("04:59")
	near := w.first("near", "esx03", plan, 210*time.Minute)
	m.Nodes[near.SourceNode].Knows = []string{KnowsSpeed} // its reader keeps nothing
	w.start(near)
	w.play(w.today("10:00"))
	// Half an hour is left of it: with the half and the quarter, from 17:20 on.
	const none = "no copies until 18:00 UTC (Times and speed of all copies)"
	if v := m.speedNow(near); near.State != "syncing" || !strings.Contains(logOf(near), none+"; this copy stays, and all but stands still until 17:20 UTC, in time for its planned cutover: after a pause it would have to read again") ||
		v == nil || !v.Stands || v.Until.Format("15:04") != "18:00" || v.Ahead == nil || v.Ahead.Format("15:04") != "17:20" {
		t.Errorf("%s %+v %v", near.State, v, near.Log)
	}
	m.notByItself(again)
	verify.RehashNext, m.cmpStarts = true, nil
	w.start(again)
	w.start(verify)
	if again.State != "syncing" || verify.State != "syncing" {
		t.Errorf("ordered at 10:00: %q, %q", again.Detail, verify.Detail)
	}
	w.play(w.today("17:19"))
	if v := m.wayOf(near, w.now, false); !v.Stands {
		t.Errorf("at 17:19: %+v", v)
	}
	w.play(plan)
	for j, want := range map[*Job]string{near: "04:59 18:00", again: "10:00", verify: "10:00 18:05"} {
		if got := w.hoursOf(j); got != want || lastCopy(j) == nil {
			t.Errorf("%s: %q, want %q; %s %q", j.ID, got, want, j.State, j.Detail)
		}
	}
	if p := near.Passes[0]; p.Start.Add(time.Duration(p.Seconds)*time.Second).Format("15:04") != "17:49" {
		t.Errorf("the one that stood still took %.0f s", p.Seconds)
	}
}

// A copy that has begun for its planned cutover goes on, also when it could have begun later: the
// cutover of another machine of its host is taken back just then.
func TestTheLastCopyIsNotPausedAsSoonAsItBegins(t *testing.T) {
	w := newAheadWorld(t, 20*time.Minute)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
	plan := w.today("18:30")
	w.copied("a", "esx01", plan)
	w.copied("b", "esx01", plan)
	for w.play(w.today("10:00")); w.now.Before(plan); w.now = w.now.Add(time.Minute) {
		m.idx, m.cmpStarts = nil, nil
		m.compareTick()
		for i, j := range w.js {
			if j.State != "syncing" {
				continue
			}
			w.js[1-i].CutoverPlan, m.idx, m.cmpStarts = nil, nil, nil
			m.hoursTick()
			if at := m.compareStartsNow()[j.ID]; !at.After(w.now) || j.Stopping != nil || j.State != "syncing" {
				t.Errorf("at %s: it would do from %s on; %s %q %+v", w.now.Format("15:04"), at.Format("15:04"), j.State, j.Detail, j.Stopping)
			}
			return
		}
	}
	t.Error("none began")
}

// About how long a first copy still takes: by how far it came, else by a usual speed.
func TestHowLongAFirstCopyStillTakes(t *testing.T) {
	const tb = 1000 << 30
	pass := func(hours float64, percent int64) Pass {
		return Pass{Seconds: hours * 3600, Compared: tb / 100 * percent}
	}
	for _, c := range []struct {
		name   string
		passes []Pass
		goesOn bool
		limit  int // Mbit/s
		far    *FarSource
		want   float64 // hours
	}{
		{"it has not begun", nil, true, 0, nil, 5.97},
		{"a limit is lower than that", nil, true, 100, nil, 23.86},
		{"another site, nothing is known", nil, true, 0, &FarSource{}, 119.3},
		{"another site, as fast as others", nil, true, 0, &FarSource{Rate: 25 << 20}, 11.38},
		{"half is done", []Pass{pass(2, 50)}, true, 0, nil, 2},
		{"half is done, in two", []Pass{pass(1, 25), pass(1, 50)}, true, 0, nil, 2},
		{"a try that came no further", []Pass{pass(2, 50), pass(3, 0), pass(1, 50)}, true, 0, nil, 2},
		{"it begins anew each time", []Pass{pass(2, 50)}, false, 0, nil, 4},
		{"it began anew, and came further", []Pass{pass(1, 20), pass(2, 50), pass(1, 10)}, false, 0, nil, 4},
		{"the limit is lower than it was", []Pass{pass(2, 50)}, true, 100, nil, 11.93},
	} {
		w := newAheadWorld(t, 0)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			j := w.first("new", "esx01", w.now.AddDate(0, 0, 9), time.Hour)
			if j.Passes = c.passes; !c.goesOn {
				m.Nodes[j.SourceNode].Knows = nil
			}
			if c.limit > 0 {
				w.set(timesAll, "", &Times{Rest: doLimit, Mbps: c.limit})
			}
			got := m.firstTime(j, func(*Node) *FarSource { return c.far }).Hours()
			if got < c.want*0.99 || got > c.want*1.01 {
				t.Errorf("%s: %.2f hours, want %.2f", c.name, got, c.want)
			}
		}()
	}
}

// When a first copy begins and when it is ready goes by its planned cutover too: what is said
// before is what happens then. Where no time is left for copies at all, that one is.
func TestWhatIsSaidOfAFirstCopyBeforeAPlannedCutover(t *testing.T) {
	w := newAheadWorld(t, 0)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
	plan := w.today("18:30")
	runs, waits := w.first("runs", "esx01", plan, 3*time.Hour), w.first("waits", "esx02", plan, 6*time.Hour)
	ready := func(what, want string) {
		t.Helper()
		at, _ := time.Parse("15:04", want)
		got := w.now.Add(time.Duration(m.leftFor(runs, w.now)) * time.Second)
		if off := got.Sub(w.today("00:00").Add(time.Duration(at.Hour()*60+at.Minute()) * time.Minute)); off < -20*time.Minute || off > 20*time.Minute { // (left_s is said in round figures)
			t.Errorf("%s: ready at %s, want about %s", what, got.Format("15:04"), want)
		}
	}
	w.start(runs)
	w.play(w.today("07:31"))
	ready("two hours are left at 08:00", "17:15")
	runs.CutoverPlan = nil
	ready("no cutover is planned", "20:00")
	runs.CutoverPlan = &plan

	begins := func(what, want string) {
		t.Helper()
		n := m.Nodes[waits.SourceNode]
		f := m.firstCopyOf(waits, n, n.Machine.Disks, time.UTC)
		no, in := m.noCopies(waits, w.now)
		if f == nil || f.Never || f.StartAt == nil || f.StartAt.Format("15:04") != want || !in || !no.ends().Equal(*f.StartAt) {
			t.Errorf("%s: said %+v, and it waits until %v", what, f, no.ends())
		}
	}
	w.now, m.cmpStarts = w.today("08:30"), nil
	begins("a day with hours", "09:15")
	waits.Times = &Times{Rest: doNone, Rows: []TimeRow{{From: "08:00", To: "18:00", Do: doAuto}}}
	begins("no time is left", "09:15")
	w.start(waits)
	if want := "waits: no time is left for copies of this machine: Times and speed of this machine and all copies leave it none together. Change one of them; this copy starts by itself at 09:15 UTC, in time for its planned cutover"; waits.Detail != want {
		t.Errorf("%q, want %q", waits.Detail, want)
	}
}

// A copy that runs is told how the clock changes its way: it does not stand still in hours in
// which its planned cutover needs it.
func TestTheStepsOfACopyBeforeAPlannedCutover(t *testing.T) {
	for _, c := range []struct {
		plan  string
		takes time.Duration
		want  bool // it stands from 08:00 on
	}{{"18:30", 3 * time.Hour, true}, {"12:00", 6 * time.Hour, false}} {
		w := newAheadWorld(t, 0)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
			j := w.first("new", "esx01", w.today(c.plan), c.takes)
			w.start(j)
			w.play(w.today("07:31"))
			if s := m.stepsOf(j, w.now, SpeedWay{}); len(s) == 0 || s[0].InS != 29*60 || s[0].Stands != c.want {
				t.Errorf("a cutover at %s: %+v", c.plan, s)
			}
		}()
	}
}

// A machine whose copies read everything, for three hours. Its cutover reads everything itself, so that
// none of them runs in these hours, and none begins that would still run at the planned time: the
// cutover would wait for it, and be given up after an hour.
func TestACopyThatReadsEverythingBeforeAPlannedCutover(t *testing.T) {
	for _, c := range []struct {
		name  string
		hours string // when they end; "": none
		plan  string
		every int // minutes; the next is due at 07:00. 0: a person orders one at 11:00
		want  string
	}{
		{"every four hours", "18:00", "18:30", 240, "07:00"}, // it is paused at 08:00
		{"every four hours, there is time after them", "18:00", "23:00", 240, "07:00 18:00"},
		{"ordered", "18:00", "18:30", 0, ""},
		{"ordered, there is time after them", "18:00", "23:00", 0, "18:00"},
		{"no hours", "", "18:25", 240, "07:00"}, // the next is due at 14:00
		{"no hours, there is time for one more", "", "18:30", 240, "07:00 14:00"},
	} {
		w := newAheadWorld(t, 0)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if c.hours != "" {
				w.set(timesAll, "", noCopiesFrom("8:00", c.hours, ""))
			}
			plan := w.today(c.plan)
			j := w.copied("db", "esx01", plan)
			for i := range j.Passes {
				j.Passes[i].Seconds, j.Passes[i].Compared, j.Passes[i].NotRead = 3*3600, 1<<38, 0
			}
			if j.NoMemo, j.IntervalMin = true, c.every; c.every > 0 {
				j.NextSync = w.today("07:00")
			}
			w.play(w.today("11:00"))
			if c.every == 0 {
				w.start(j)
			}
			w.play(w.today("12:00"))
			said := ""
			if at := m.queueUntil(j); at != nil {
				said = at.UTC().Format("15:04")
			}
			w.play(plan.Add(time.Minute))
			got := w.hoursOf(j)
			if got != c.want || w.late > 0 {
				t.Errorf("%s: copies began at %q, want %q; %d ran at the planned time", c.name, got, c.want, w.late)
			}
			if said != "" && !strings.HasSuffix(got, said) {
				t.Errorf("%s: at noon one was said for %s, they began at %q", c.name, said, got)
			}
		}()
	}
}

// The same by the scheduler's own clock, and for a copy that waited for the end of these hours: it says
// what it waits for, and starts when the plan is taken back, or when a person says so.
func TestNoCopyStartsThatWouldKeepAPlannedCutoverWaiting(t *testing.T) {
	w := newAheadWorld(t, 0)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.now = time.Now().UTC()
	plan := w.now.Add(4 * time.Hour)
	due, waits := w.copied("due", "esx01", plan), w.copied("waits", "esx02", plan)
	for _, j := range w.js {
		j.NoMemo = true
		for i := range j.Passes {
			j.Passes[i].Seconds, j.Passes[i].Compared, j.Passes[i].NotRead = 3*3600, 1<<38, 0
		}
	}
	due.IntervalMin, due.NextSync = 240, w.now.Add(-time.Minute)
	tick := func() {
		m.idx = nil
		m.mu.Unlock()
		defer m.mu.Lock()
		m.schedulerTick()
	}
	tick()
	if at := m.nextSyncOf(due); due.State != "synced" || due.QueuedAt != nil || at != nil {
		t.Errorf("due by its schedule: %s %q, next at %v", due.State, due.Detail, at)
	}
	late := w.now.Add(5 * time.Hour)
	if due.CutoverPlan = &late; m.nextSyncOf(due) == nil {
		t.Error("there is time for it: no next copy is said")
	}
	tick()
	if due.State != "syncing" {
		t.Errorf("there is time for it: %s %q", due.State, due.Detail)
	}

	// Ordered in the hours, an hour before they end and two before the planned time.
	from, to := w.now.Add(-time.Hour), w.now.Add(time.Hour)
	w.set(timesAll, "", noCopiesFrom(from.Format("15:04"), to.Format("15:04"), ""))
	soon := w.now.Add(2 * time.Hour)
	waits.CutoverPlan, m.cmpStarts = &soon, nil
	w.start(waits)
	const then = "; this copy starts by itself then"
	first := "waits: its cutover is planned for " + dayClock(soon, w.now) + ", and this copy would not be over by then; the cutover copies what is missing"
	look := func(when, want string, until *time.Time) {
		t.Helper()
		if at := m.queueUntil(waits); waits.State != "synced" || !strings.HasSuffix(waits.Detail, want) || (at == nil) != (until == nil) {
			t.Errorf("%s: %s %q, starts at %v, want %q", when, waits.State, waits.Detail, at, want)
		}
	}
	look("ordered in the hours", first, nil)
	waits.CutoverPlan = nil
	m.queueTick()
	look("the plan is taken back", then, &to)
	waits.CutoverPlan = &soon
	m.queueTick()
	look("and made again", first, nil)
	w.now = to.Add(time.Minute)
	m.queueTick()
	look("after them", first, nil)
	waits.CutoverPlan = nil
	m.queueTick()
	if waits.State != "syncing" {
		t.Errorf("the plan is taken back after them: %s %q", waits.State, waits.Detail)
	}
}

// The same of a copy that was ordered while its machine was away, and could begin when it is back.
func TestACopyThatWaitedForItsMachineDoesNotKeepAPlannedCutoverWaiting(t *testing.T) {
	for _, for3h := range []bool{true, false} {
		w := newAheadWorld(t, 0)
		m := w.m
		m.mu.Lock()
		plan := w.today("18:30")
		j := w.copied("db", "esx01", plan)
		j.NoMemo = true
		for i := range j.Passes {
			j.Passes[i].Seconds, j.Passes[i].Compared, j.Passes[i].NotRead = 180, 1<<38, 0
			if for3h {
				j.Passes[i].Seconds = 3 * 3600
			}
		}
		src := m.Nodes[j.SourceNode]
		w.now = w.today("09:00")
		src.LastSeen = time.Now().Add(-time.Hour)
		m.mu.Unlock()
		if err := m.Action("db", "sync", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		w.now = w.today("17:55")
		src.LastSeen = time.Now()
		m.sourceWaitTick()
		if for3h && (j.State != "synced" || j.QueuedAt == nil || j.SourceWait != nil || !strings.HasPrefix(j.Detail, "waits: its cutover is planned for ")) {
			t.Errorf("a copy of 3 hours, 35 minutes before the cutover: %s %v %q", j.State, j.SourceWait, j.Detail)
		} else if !for3h && j.State != "syncing" {
			t.Errorf("a copy of 3 minutes, 35 minutes before the cutover: %s %q", j.State, j.Detail)
		}
		m.mu.Unlock()
	}
}

// One that the cutover needs is not held back for it: the first copy of a machine, the next one after a
// copy that failed, and one that may put right what keeps the cutover from starting: a copy left no
// record, or a part of the source could not be read. The planned time may be over already, the cutover
// waits an hour for them.
func TestTheCopyThatAPlannedCutoverNeedsIsNotHeldBack(t *testing.T) {
	for _, c := range []struct {
		name string
		plan time.Duration // from the end of these hours
	}{{"just before the planned time", time.Minute}, {"just after it", -time.Minute}} {
		w := newAheadWorld(t, 0)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			plan := w.today("18:00").Add(c.plan)
			first, failed, good := w.job("first", "esx01"), w.copied("failed", "esx02", plan), w.copied("good", "esx03", plan)
			first.CutoverPlan, failed.State = &plan, "failed"
			unread, noRecord := w.copied("unread", "esx04", plan), w.copied("no-record", "esx05", plan)
			unread.Unreadable = &UnreadableNote{}
			w.now = w.today("18:00")
			all := []*Job{first, failed, good, unread, noRecord}
			for _, j := range all {
				j.NoMemo, j.IntervalMin, j.NextSync = j != noRecord, 240, w.today("17:00")
				for i := range j.Passes {
					j.Passes[i].Seconds, j.Passes[i].Compared, j.Passes[i].NotRead = 1200, 1<<38, 0
				}
			}
			noRecord.Memo, noRecord.NoRecord, noRecord.CutoverSaid = &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Sizes: []int64{1 << 30}}, 2, saidShort
			m.planHeldLook(unread)
			for _, j := range all {
				if at, held := m.nextSyncOf(j), m.copyTooLate(j, w.now); (at == nil) != (j == good) || (held != nil) != (j == good) {
					t.Errorf("%s, %s: held back for the cutover at %v, next copy said for %v", c.name, j.ID, held, at)
				}
			}
		}()
	}
}

// Its machine was away when that copy was to begin: it begins as soon as it is back, although it may be
// over a little late. Else the cutover would have to make it, and begin later still.
func TestTheLastCopyBeginsLateWhenItsMachineWasAway(t *testing.T) {
	w := newAheadWorld(t, 14*time.Minute)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
	plan := w.today("18:30")
	j := w.copied("db", "esx01", plan)
	w.play(w.today("09:00"))
	w.start(j) // a person orders one: it waits
	w.play(w.today("17:30"))
	m.Nodes[j.SourceNode].LastSeen = time.Now().Add(-time.Hour)
	w.play(w.today("18:05"))
	m.Nodes[j.SourceNode].LastSeen = time.Now()
	w.play(plan.Add(time.Minute))
	if got := w.hoursOf(j); got != "18:05" || w.late > 0 {
		t.Errorf("it began at %q, want 18:05; %d ran at the planned time; %s %q", got, w.late, j.State, j.Detail)
	}
}

// The same where its turn at the host comes too late, and where a long one runs when these hours begin:
// it would all but stand still until they are over, so as not to read everything again, and be in the
// way then. It is paused.
func TestACopyThatReadsEverythingIsNotInTheWayLater(t *testing.T) {
	whole := func(j *Job, hours int) {
		j.NoMemo = true
		for i := range j.Passes {
			j.Passes[i].Seconds, j.Passes[i].Compared, j.Passes[i].NotRead = float64(hours)*3600, 1<<38, 0
		}
	}
	said := func(w *aheadWorld, plan time.Time) string {
		return "waits: its cutover is planned for " + dayClock(plan, w.now) + ", and this copy would not be over by then; the cutover copies what is missing"
	}

	w := newAheadWorld(t, 0)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 1
	plan := w.today("18:30")
	long, j := w.first("long", "esx01", plan.AddDate(0, 0, 1), 9*time.Hour), w.copied("db", "esx01", plan)
	whole(j, 3)
	w.start(long)
	j.IntervalMin, j.NextSync = 1440, w.today("10:00")
	w.play(w.today("13:59"))
	if j.QueuedAt == nil || j.QueuePos != 1 {
		t.Fatalf("behind the long one: %s %q, place %d", j.State, j.Detail, j.QueuePos)
	}
	w.play(w.today("17:00"))
	told := 0
	for _, l := range j.Log {
		if strings.Contains(l, said(w, plan)) {
			told++
		}
	}
	if long.State != "synced" || j.State != "synced" || j.Detail != said(w, plan) || j.QueuePos != 0 || told != 1 {
		t.Errorf("its turn would have come at 16:00: %s, %s %q, place %d, %d times in the log", long.State, j.State, j.Detail, j.QueuePos, told)
	}
	j.CutoverPlan = nil
	w.play(w.today("17:02"))
	if got := w.hoursOf(j); got != "17:00" {
		t.Errorf("the plan is taken back: it began at %q, %q", got, j.Detail)
	}

	w = newAheadWorld(t, 0)
	m2 := w.m
	m2.mu.Lock()
	defer m2.mu.Unlock()
	w.set(timesAll, "", noCopiesFrom("8:00", "18:00", ""))
	j = w.copied("db", "esx01", plan)
	whole(j, 11)
	w.start(j)
	w.play(w.today("07:01"))
	j.Passes[len(j.Passes)-1].Start, w.left[j] = w.today("00:10"), 4*time.Hour
	w.play(plan.Add(time.Minute))
	if w.late > 0 || j.Passes[len(j.Passes)-1].OK {
		t.Errorf("one that ran since 00:10: %s %q, %d ran at the planned time", j.State, j.Detail, w.late)
	}
}
