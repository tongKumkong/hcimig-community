package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// The hours are those of the clock on the wall: over midnight, in their own zone, and
// in the two nights in which that clock is changed.
func TestHoursWithoutCopiesByTheClock(t *testing.T) {
	for _, c := range []struct {
		from, to, zone string
		at             string // the moment
		since          string
		want           string // from when to when they last then; "": it is outside
	}{
		{"22:00", "04:00", "Asia/Bangkok", "2026-12-10T21:59:59+07:00", "", ""},
		{"22:00", "04:00", "Asia/Bangkok", "2026-12-10T22:00:00+07:00", "", "10 22:00 to 11 04:00"},
		{"22:00", "04:00", "Asia/Bangkok", "2026-12-10T20:30:00Z", "", "10 22:00 to 11 04:00"}, // 03:30 there
		{"22:00", "04:00", "Asia/Bangkok", "2026-12-11T04:00:00+07:00", "", ""},
		{"22:00", "04:00", "+07:00", "2026-12-31T23:30:00+07:00", "", "31 22:00 to 01 04:00"},
		{"08:00", "18:30", "Asia/Bangkok", "2026-12-10T18:29:00+07:00", "", "10 08:00 to 10 18:30"},
		{"08:00", "18:30", "Asia/Bangkok", "2026-12-10T18:30:00+07:00", "", ""},
		{"08:00", "18:30", "Asia/Bangkok", "2026-12-10T01:00:00+07:00", "", ""},
		{"00:00", "06:00", "UTC", "2026-12-10T00:00:00Z", "", "10 00:00 to 10 06:00"},
		{"18:00", "00:00", "UTC", "2026-12-10T23:59:00Z", "", "10 18:00 to 11 00:00"},
		{"06:00", "05:00", "UTC", "2026-12-10T04:59:00Z", "", "09 06:00 to 10 05:00"},
		// Set while they last: what ran before that ran before them.
		{"22:00", "04:00", "UTC", "2026-12-10T23:10:00Z", "2026-12-10T23:00:00Z", "10 23:00 to 11 04:00"},
		{"22:00", "04:00", "UTC", "2026-12-11T23:10:00Z", "2026-12-10T23:00:00Z", "11 22:00 to 12 04:00"},
		// Germany, 29 March: from 02:00 the clock goes on at 03:00. The night is an
		// hour shorter, and hours that lie in the one that is left out do not exist.
		{"22:00", "04:00", "Europe/Berlin", "2026-03-29T03:59:00+02:00", "", "28 22:00 to 29 04:00"},
		{"22:00", "04:00", "Europe/Berlin", "2026-03-29T04:00:00+02:00", "", ""},
		{"02:30", "03:00", "Europe/Berlin", "2026-03-29T12:00:00+02:00", "", ""},
		{"02:30", "03:00", "Europe/Berlin", "2026-03-30T02:45:00+02:00", "", "30 02:30 to 30 03:00"},
		// 25 October: from 03:00 it goes on at 02:00. What it shows twice belongs to
		// them both times.
		{"22:00", "02:30", "Europe/Berlin", "2026-10-25T02:15:00+01:00", "", "24 22:00 to 25 02:30"},
		{"22:00", "02:30", "Europe/Berlin", "2026-10-25T02:31:00+01:00", "", ""},
		{"02:30", "05:00", "Europe/Berlin", "2026-10-25T02:35:00+02:00", "", "25 02:30 to 25 05:00"},
		// New York, 1 November, west of Greenwich.
		{"22:00", "01:30", "America/New_York", "2026-11-01T01:10:00-05:00", "", "31 22:00 to 01 01:30"},
		{"01:30", "05:00", "America/New_York", "2026-11-01T01:40:00-04:00", "", "01 01:30 to 01 05:00"},
	} {
		at, err := time.Parse(time.RFC3339, c.at)
		if err != nil {
			t.Fatal(err)
		}
		set := at.AddDate(0, 0, -9)
		if c.since != "" {
			set, _ = time.Parse(time.RFC3339, c.since)
		}
		h, err := noCopiesFrom(c.from, c.to, c.zone).check(time.UTC, set)
		if err != nil {
			t.Fatal(err)
		}
		got, l := "", zoneOf(c.zone)
		if n := sayAt([]timesBy{{Kind: timesAll, t: h}}, false, at); len(n.none) > 0 {
			got = n.noneFrom.In(l).Format("02 15:04") + " to " + n.next.In(l).Format("02 15:04")
		}
		if got != c.want {
			t.Errorf("%s to %s (%s) at %s: %q, want %q", c.from, c.to, c.zone, c.at, got, c.want)
		}
	}
}

// noCopiesFrom: no copies between these times of each day.
func noCopiesFrom(from, to, zone string) *Times {
	return &Times{Rows: []TimeRow{{From: from, To: to, Do: doNone}}, Zone: zone}
}

// hoursWorld is a paceWorld at 21:00 with hours without copies from 22:00 to 04:00.
func hoursWorld(t *testing.T) *paceWorld {
	w := newPaceWorld(t)
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	w.now = time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)
	w.m.Options.CopiesPerHost = 16
	w.set(timesAll, "", noCopiesFrom("22:00", "4:00", ""))
	return w
}

// set is what a person does with POST /api/times. m.mu held.
func (w *paceWorld) set(kind, name string, t *Times) {
	w.t.Helper()
	if _, err := w.m.setTimes(kind, name, t, nil); err != nil {
		w.t.Fatal(err)
	}
}

// clockTo moves the clock to the next time at which it shows that.
func (w *paceWorld) clockTo(hhmm string) {
	at, _ := time.Parse("15:04", hhmm)
	to := time.Date(w.now.Year(), w.now.Month(), w.now.Day(), at.Hour(), at.Minute(), 0, 0, time.UTC)
	if !to.After(w.now) {
		to = to.AddDate(0, 0, 1)
	}
	w.now = to
}

// begun starts a copy of j now, by the clock of the test.
func (w *paceWorld) begun(j *Job) *Pass {
	w.t.Helper()
	w.start(j)
	if j.State != "syncing" {
		w.t.Fatalf("%s: %s %q", j.ID, j.State, j.Detail)
	}
	p := &j.Passes[len(j.Passes)-1]
	p.Start = w.now
	return p
}

const (
	noneUntil4  = "no copies until 04:00 UTC (Times and speed of all copies)"
	hoursUntil4 = "waits: " + noneUntil4 + "; this copy starts by itself then"
)

// In the hours without copies none begins by itself: a scheduled one is not even
// asked for, and one that a person or the manager asked for waits. After them each
// begins by itself.
func TestNoCopyBeginsInTheHoursWithoutCopies(t *testing.T) {
	w := hoursWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	early, due, asked, again := w.job("early", "esx01"), w.job("due", "esx01"), w.job("asked", "esx01"), w.job("again", "esx01")
	w.begun(early)
	m.passDone(early, &transfer.SendResult{}, "")

	w.clockTo("22:00")
	due.State, due.IntervalMin, due.NextSync = "synced", 60, w.now.Add(-time.Minute)
	round := func() {
		m.mu.Unlock()
		m.schedulerTick()
		m.mu.Lock()
	}
	round()
	if due.State != "synced" || due.QueuedAt != nil || due.Detail != "" || len(due.Log) != 0 {
		t.Errorf("a scheduled copy: %s %q %v", due.State, due.Detail, due.Log)
	}
	if at := m.nextSyncOf(due); at == nil || at.Format("02 15:04") != "11 04:00" {
		t.Errorf("its next copy: %v", at)
	}

	w.start(asked)
	again.State = "failed"
	at := w.now
	again.RetryNo, again.RetryMax, again.RetryAt = 1, 5, &at
	m.runRetry(again)
	for _, j := range []*Job{asked, again} {
		if j.State == "syncing" || j.QueuedAt == nil || j.QueueFor != timesWait || j.QueuePos != 0 || j.Detail != hoursUntil4 || strings.Count(logOf(j), "this copy "+hoursUntil4) != 1 {
			t.Errorf("%s: %s %q for %q, %v", j.ID, j.State, j.Detail, j.QueueFor, j.Log)
		}
		if at := m.queueUntil(j); at == nil || at.Format("02 15:04") != "11 04:00" {
			t.Errorf("%s: until %v", j.ID, at)
		}
		if got := copyWaitsFor(j); got != noneUntil4 {
			t.Errorf("%s waits for %q", j.ID, got)
		}
	}
	m.mu.Unlock()
	out := map[string]interface{}{}
	m.sayInLine("asked", out)
	m.mu.Lock()
	if out["queued"] != true || out["queue_for"] != timesWait || out["queue_pos"] != nil || out["queue_until"].(time.Time).Format("15:04") != "04:00" {
		t.Errorf("the answer to the order: %v", out)
	}

	// The source of one is silent for a while in the night: nothing is lost by it.
	silent := m.Nodes["s-asked"]
	silent.LastSeen = time.Now().Add(-time.Hour)
	w.clockTo("03:59")
	round()
	if asked.State == "syncing" || asked.QueuedAt == nil || asked.Detail != hoursUntil4 || len(asked.Log) != 1 {
		t.Errorf("at 03:59: %s %q %v", asked.State, asked.Detail, asked.Log)
	}
	w.clockTo("04:00")
	round()
	if due.State != "syncing" || again.State != "syncing" || !strings.Contains(logOf(again), "the time has come: the copy starts") {
		t.Errorf("at 04:00: %s, %s %v", due.State, again.State, again.Log)
	}
	if asked.State == "syncing" || !copyStands(asked) || asked.Detail != sourceInLine {
		t.Errorf("a source that is silent at their end: %s %q", asked.State, asked.Detail)
	}
	silent.LastSeen = time.Now()
	round()
	if asked.State != "syncing" {
		t.Errorf("it is back: %s %q", asked.State, asked.Detail)
	}
	// A copy that runs when they begin the next evening is paused.
	w.clockTo("21:00")
	asked.Passes[0].Start = w.now
	w.clockTo("22:00")
	round()
	if asked.Stopping == nil {
		t.Errorf("the next evening: %s %q %v", asked.State, asked.Detail, asked.Log)
	}
}

// Two settings that are right by themselves can leave a machine no time together. It is said who
// they are, and nothing is promised.
func TestTwoSettingsThatLeaveNoTimeTogether(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.now = time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)
	m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere"}
	w.set(timesSource, "vc-a", say("none; 11:00-12:30 auto"))
	w.set(timesAll, "", say("auto; 10:00-13:00 none"))
	j := w.job("db", "esx01")
	j.Origin, j.NextSync = &Origin{Connection: "vc-a"}, w.now.Add(time.Hour)
	w.start(j)
	if want := "waits: no time is left for copies of this machine: Times and speed of vc-a and all copies leave it none together. Change one of them"; j.QueueFor != timesWait || j.Detail != want {
		t.Errorf("%s %q for %q", j.State, j.Detail, j.QueueFor)
	}
	if u, n, v := m.queueUntil(j), m.nextSyncOf(j), m.speedNow(j); u != nil || n != nil || v == nil || v.Do != doNone || v.Until != nil {
		t.Errorf("it waits until %v, its next copy is at %v, its page says %+v", u, n, v)
	}
	w.set(timesAll, "", nil)
	w.clockTo("11:00")
	m.queueTick()
	if j.State != "syncing" {
		t.Errorf("one of them is changed: %s %q", j.State, j.Detail)
	}
}

// What a copy waits for at their end is said as it is: a PC that is asleep keeps its
// place, and so does the copy of a source that still ends another one.
func TestWhatACopyWaitsForAfterTheHoursWithoutCopies(t *testing.T) {
	w := hoursWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	pc, busy := w.job("pc", "esx01"), w.job("busy", "esx02")
	asleep, ends := m.Nodes["s-pc"], m.Nodes["s-busy"]
	asleep.Machine = &inventory.Machine{Hostname: "pc", Platform: "windows", OS: "Windows 11 Pro"}
	w.clockTo("23:00")
	w.start(pc)
	w.start(busy)
	w.clockTo("04:00")
	asleep.LastSeen = time.Now().Add(-m.silentAfter - time.Minute)
	ends.ending = &srcEnding{job: "busy", since: w.now, asked: w.now, busy: true}
	m.queueTick()
	if pc.QueuedAt == nil || pc.Detail != awayInLine {
		t.Errorf("a PC that is asleep: %v %q", pc.QueuedAt, pc.Detail)
	}
	if busy.QueuedAt == nil || !strings.HasPrefix(busy.Detail, "waits: the source busy is still busy with an earlier copy") {
		t.Errorf("a source that is busy: %v %q", busy.QueuedAt, busy.Detail)
	}
	if m.queueUntil(pc) != nil || m.queueUntil(busy) != nil {
		t.Error("they are over")
	}
	asleep.LastSeen, ends.ending = time.Now(), nil
	m.queueTick()
	for _, j := range []*Job{pc, busy} {
		if j.State != "syncing" || j.QueuedAt != nil || strings.Count(logOf(j), "the time has come: the copy starts") != 1 {
			t.Errorf("%s: %s %q %v", j.ID, j.State, j.Detail, j.Log)
		}
	}
}

// Nor is a copy given up whose source or new VM is away when its time comes, for as long as that
// takes: a server that is restarted at the end of its maintenance, a site whose line is down that
// night. Nobody is there to start it, and before its first copy no schedule does.
func TestACopyWhoseMachineIsAwayWhenItsTimeComes(t *testing.T) {
	for away, says := range map[string]string{"s-": sourceInLine, "r-": vmInLine} {
		w := hoursWorld(t)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			set, night := w.job("set", "esx01"), w.job("night", "esx02")
			set.IntervalMin = 60
			if err := m.setSettings(set, settingsBy(`{"first_copy_at":"2026-12-11T04:00:00Z"}`, "anna", nil)); err != nil {
				t.Fatal(err)
			}
			w.clockTo("23:00")
			w.start(night)
			w.clockTo("04:00")
			gone := time.Now().Add(-m.silentAfter - time.Minute)
			for _, clock := range []string{"04:00", "04:01", "04:30", "09:00"} {
				w.clockTo(clock)
				m.Nodes[away+"set"].LastSeen, m.Nodes[away+"night"].LastSeen = gone, gone
				m.queueTick()
				m.sourceWaitTick()
				for _, j := range []*Job{set, night} {
					if j.State != "ready" || j.Detail != says || m.queueUntil(j) != nil {
						t.Errorf("%s%s is away at %s: %s %q", away, j.ID, clock, j.State, j.Detail)
					}
				}
			}
			m.Nodes[away+"set"].LastSeen, m.Nodes[away+"night"].LastSeen = time.Now(), time.Now()
			m.queueTick()
			m.sourceWaitTick()
			for _, j := range []*Job{set, night} {
				if j.State != "syncing" || copyStands(j) || strings.Count(logOf(j), "the time has come: the copy starts") != 1 {
					t.Errorf("%s%s is back: %s %q %v", away, j.ID, j.State, j.Detail, j.Log)
				}
			}
		}()
	}
}

// A copy that a person has start now begins in them as well, and goes on by itself
// when its connection was lost.
func TestAPersonStartsACopyInTheHoursWithoutCopies(t *testing.T) {
	w := hoursWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j, held := w.job("web", "esx01"), w.job("held", "esx01")
	w.clockTo("23:00")
	order := func(j *Job, arg string) {
		m.mu.Unlock()
		err := m.Action(j.ID, "sync", arg)
		m.mu.Lock()
		if err != nil {
			t.Fatal(err)
		}
	}
	order(j, "")
	if j.State == "syncing" || j.Detail != hoursUntil4 {
		t.Fatalf("Copy now: %s %q", j.State, j.Detail)
	}
	order(j, "now")
	if j.State != "syncing" || j.QueuedAt != nil || j.QueueFor != "" || !strings.Contains(logOf(j), "a person has this copy start now, before the time that is set for it") {
		t.Fatalf("Start now: %s %q %v", j.State, j.QueueFor, j.Log)
	}
	j.Passes[0].Start = w.now
	w.clockTo("23:30")
	m.hoursTick()
	if j.Stopping != nil {
		t.Error("it is not paused either")
	}
	m.passDone(j, nil, "read tcp 192.0.2.1:7443: connection reset by peer")
	if j.RetryAt == nil {
		t.Fatalf("no try: %q", j.Detail)
	}
	w.now = *j.RetryAt
	m.runRetry(j)
	if j.State != "syncing" {
		t.Errorf("its next try: %s %q", j.State, j.Detail)
	}
	// The next try of a copy that began before them waits.
	held.State, held.Passes = "failed", []Pass{{Start: w.now.Add(-3 * time.Hour), Error: "connection reset by peer"}}
	at := w.now
	held.RetryNo, held.RetryMax, held.RetryAt = 1, 5, &at
	m.runRetry(held)
	if held.State == "syncing" || held.QueueFor != timesWait {
		t.Errorf("%s %q", held.State, held.Detail)
	}
}

// report: the copy of j has done so many GiB, and that share of its work was
// sending.
func (w *paceWorld) report(j *Job, done, size int64, sending float64) {
	j.progPass = j.PassNo
	j.Progress = &transfer.Progress{Phase: "syncing", TotalDone: done << 30, TotalSize: size << 30, ReadMS: int64(1e6 * (1 - sending)), SendMS: int64(1e6 * sending)}
}

// A copy that runs when the hours begin is paused at a block, and goes on by itself
// after them. It goes on at once when it is as good as over, or when it would have to
// read too much again.
func TestARunningCopyWhenTheHoursWithoutCopiesBegin(t *testing.T) {
	const paused, goes = "paused", "goes on"
	const whole, wasWhole, opens = -1, -2, -3 // it has compared everything, and the new VM still writes; the copy before it had; it knows no sizes yet
	for _, c := range []struct {
		name    string
		began   string
		sending float64 // the share of its work that is sending
		left    int64   // seconds; 0: not known; whole, wasWhole, opens
		tracked string  // RecordTrusted, ...: the source says what was written, and its reader keeps what was compared
		audit   bool
		want    string
	}{
		{"began an hour ago", "21:00", 0.1, 0, "", false, paused},
		{"has a quarter of an hour left", "21:00", 0.1, 900, "", false, paused},
		{"has ten minutes left", "21:00", 0.1, 600, "", false, goes},
		{"has read for 8 hours in one building", "14:00", 0.1, 0, "", false, paused},
		{"has read for 14 hours in one building", "08:00", 0.1, 0, "", false, goes},
		{"has sent for 14 hours over a slow line", "08:00", 0.9, 0, "", false, paused},
		{"goes on where it was", "08:00", 0.1, 0, RecordTrusted, false, paused},
		{"has a record that is not proven yet", "08:00", 0.1, 0, RecordChecked, false, goes},
		{"tests the record itself", "08:00", 0.1, 0, RecordTrusted, true, goes},
		{"was begun in these hours", "22:00", 0.1, 0, "", false, goes},
		{"has compared everything", "21:00", 0.1, whole, "", false, goes},
		{"has said nothing yet, and the one before it was whole", "21:00", 0.1, wasWhole, "", false, paused},
		{"still opens its disks", "21:00", 0.1, opens, "", false, paused},
	} {
		w := hoursWorld(t)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			j := w.job("db", "esx01")
			if c.tracked != "" {
				src := m.Nodes[j.SourceNode]
				src.Machine.Tracking, src.Knows = &inventory.Tracking{Short: true, How: "changed-block tracking"}, []string{KnowsGoOn}
				if m.Options.ChangeRecord = map[string]string{"vmware": c.tracked}; !m.shortCutover(src, j).Short || m.shortCutover(src, j).Record != c.tracked {
					t.Fatalf("%+v", m.shortCutover(src, j))
				}
			}
			w.now = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
			w.clockTo(c.began)
			if c.began == "22:00" {
				j.AheadOfLine = true
			}
			p := w.begun(j)
			p.Audit = c.audit
			w.now = time.Date(2026, 12, 10, 21, 59, 0, 0, time.UTC)
			if c.began != "22:00" {
				m.hoursTick()
			}
			if j.Stopping != nil {
				t.Errorf("%s: paused before they began", c.name)
			}
			w.clockTo("22:00")
			w.report(j, 400, 1000, c.sending)
			switch c.left {
			case whole:
				w.report(j, 1000, 1000, c.sending)
			case wasWhole:
				w.report(j, 1000, 1000, c.sending)
				j.progPass--
			case opens:
				w.report(j, 0, 0, c.sending)
			}
			if c.left > 0 {
				j.leftAt = []leftSample{{at: w.now.Add(-time.Minute), done: (400 << 30) - (600<<30)*60/c.left}, {at: w.now, done: 400 << 30}}
				if j.leftPass = j.PassNo; j.leftS(w.now) != c.left {
					t.Fatalf("%s: %d s left", c.name, j.leftS(w.now))
				}
			}
			m.hoursTick()
			m.hoursTick()
			got := goes
			if j.Stopping != nil {
				got = paused
			}
			if got != c.want {
				t.Errorf("%s: %s, want %s (%v)", c.name, got, c.want, j.Log)
			}
			said := strings.Count(logOf(j), noneUntil4+"; this copy goes on to its end all the same: after a pause it would have to read again")
			if want := map[bool]int{true: 1}[c.want == goes && c.left == 0 && c.began != "22:00"]; said != want {
				t.Errorf("%s: said %d times, want %d: %v", c.name, said, want, j.Log)
			}
			if got == goes {
				return
			}
			began := p.Start
			m.passStopped(j, true, "") // the source confirms
			p = &j.Passes[0]
			const line = "waits: " + noneUntil4 + "; this copy goes on by itself then, and what it copied is kept"
			if j.State != "ready" || !p.Paused || p.Error != PausedByManager || j.QueuedAt == nil || !j.QueuedAt.Equal(began) || j.QueueFor != timesWait || j.Detail != line ||
				!strings.Contains(logOf(j), "this copy was paused at a block boundary: "+noneUntil4+" (the source confirmed") {
				t.Errorf("%s: %s, %q for %q since %v, %v", c.name, j.State, j.Detail, j.QueueFor, j.QueuedAt, j.Log)
			}
			m.queueTick()
			w.clockTo("03:59")
			m.queueTick()
			if j.State != "ready" || j.Detail != line {
				t.Errorf("%s: at 03:59 %s %q", c.name, j.State, j.Detail)
			}
			w.clockTo("04:00")
			m.queueTick()
			if j.State != "syncing" || j.PassNo != 2 || !strings.Contains(logOf(j), "the time has come: the copy starts") {
				t.Errorf("%s: at 04:00 %s %q %v", c.name, j.State, j.Detail, j.Log)
			}
		}()
	}
}

// What is whole on the new VM already is not paused while the source is being
// released, and a pause that comes too late leaves nothing behind.
func TestTheHoursWithoutCopiesAndACopyThatEnds(t *testing.T) {
	w := hoursWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	whole, late := w.job("whole", "esx01"), w.job("late", "esx01")
	w.begun(whole)
	w.begun(late)
	w.clockTo("22:00")
	whole.Progress, whole.progPass, whole.progAt = &transfer.Progress{Phase: "done"}, whole.PassNo, w.now
	st, _ := json.Marshal(transfer.Status{Phase: "idle", Updated: w.now})
	m.Nodes[whole.Receiver].Status = st
	if !m.freesSource(whole, w.now) {
		t.Fatal("the test does not show what it should")
	}
	m.hoursTick()
	if whole.Stopping != nil || late.Stopping == nil {
		t.Fatalf("%v, %v", whole.Stopping, late.Stopping)
	}
	m.passDone(late, &transfer.SendResult{}, "")
	if late.State != "synced" || late.QueuedAt != nil || late.pacePaused != "" || late.hoursTo {
		t.Fatalf("%s %v %q", late.State, late.QueuedAt, late.pacePaused)
	}
	late.AheadOfLine = true
	w.begun(late)
	if err := m.stopPass(late); err != nil {
		t.Fatal(err)
	}
	if l := logOf(late); !strings.Contains(l, "stop asked by the operator") || late.Stopping.Paced {
		t.Errorf("a person's stop of the next copy: %v", late.Log)
	}
}

// A person's stop or pause takes a copy out of its wait for the end of the hours.
func TestStopAndPauseInTheHoursWithoutCopies(t *testing.T) {
	w := hoursWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	stop, pause := w.job("stop", "esx01"), w.job("pause", "esx01")
	w.clockTo("23:00")
	w.start(stop)
	w.start(pause)
	act := func(j *Job, what string) {
		m.mu.Unlock()
		err := m.Action(j.ID, what, "")
		m.mu.Lock()
		if err != nil {
			t.Fatal(what, err)
		}
	}
	act(stop, "stop")
	if stop.QueuedAt != nil || stop.QueueFor != "" || strings.HasPrefix(stop.Detail, "waits") || !strings.Contains(logOf(stop), noneUntil4) {
		t.Errorf("%q for %q, %v", stop.Detail, stop.QueueFor, stop.Log)
	}
	act(pause, "pause")
	if pause.QueuedAt != nil || !strings.HasPrefix(pause.Detail, "paused: nothing starts") {
		t.Errorf("%q", pause.Detail)
	}
	act(pause, "resume")
	if pause.State != "ready" || pause.Detail != hoursUntil4 {
		t.Errorf("resumed: %s %q", pause.State, pause.Detail)
	}
	w.clockTo("04:00")
	m.queueTick()
	if stop.State != "ready" || pause.State != "syncing" {
		t.Errorf("%s, %s", stop.State, pause.State)
	}
}

// No cutover waits for the end of the hours, nor does a copy that it needs.
func TestACutoverInTheHoursWithoutCopies(t *testing.T) {
	w := hoursWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	cut, before, copies := w.job("cut", "esx01"), w.job("before", "esx02"), w.job("copies", "esx03")
	cut.State = "synced"
	w.begun(before)
	w.clockTo("22:30")
	if err := m.startPass(cut, true); err != nil || cut.State != "cutover" {
		t.Fatalf("a final copy: %s %v", cut.State, err)
	}
	before.ThenCutover = true
	m.hoursTick()
	if before.Stopping != nil {
		t.Error("the copy before a cutover is paused")
	}
	copies.ThenCutover = true
	w.start(copies)
	if copies.State != "syncing" {
		t.Errorf("the copy before a cutover waits: %q", copies.Detail)
	}
}

// When a planned cutover is off, the copy that it needed waits for the end of the hours like
// any other: the one that runs, and the next try of one that lost its connection. One that a
// person had start in them goes on.
func TestTheHoursHoldACopyWhoseCutoverIsOff(t *testing.T) {
	for off, held := range map[string]bool{
		"taken back": true, "put off": true, "taken back, and its connection was lost": true,
		"taken back, but a person had it start": false, "taken back, but a person had it start, and its connection was lost": false,
		"taken back, a person had it start before them, and its connection was lost": true,
	} {
		w := hoursWorld(t)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			j := w.job("db", "esx01")
			if !strings.Contains(off, "before them") {
				w.clockTo("23:00")
			}
			plan := time.Date(2026, 12, 11, 0, 30, 0, 0, time.UTC)
			j.CutoverPlan, j.AheadOfLine = &plan, strings.Contains(off, "a person")
			w.begun(j)
			w.clockTo("23:30")
			if m.hoursTick(); j.Stopping != nil {
				t.Errorf("%s: paused before its cutover", off)
			}
			if strings.Contains(off, "lost") { // once more, while the cutover is still planned
				m.passDone(j, nil, "read tcp 192.0.2.1:7443: connection reset by peer")
				if j.RetryAt == nil {
					t.Errorf("no try: %q", j.Detail)
					return
				}
				w.now = *j.RetryAt
				if m.runRetry(j); j.State != "syncing" {
					t.Errorf("%s: %s %q", off, j.State, j.Detail)
					return
				}
				j.Passes[1].Start = w.now
			}
			at := w.now.AddDate(0, 0, 3)
			if j.CutoverPlan = nil; off == "put off" {
				j.CutoverPlan = &at
			}
			m.hoursTick()
			if is := j.Stopping != nil; is != held {
				t.Errorf("%s: it is held: %v (%s %q)", off, is, j.State, j.Detail)
			}
			// Its next try when it breaks off now.
			j.Stopping, j.pacePaused, j.hoursTo = nil, "", false
			m.passDone(j, nil, "read tcp 192.0.2.1:7443: connection reset by peer")
			w.now = w.now.Add(10 * time.Minute)
			if m.runRetry(j); (j.State != "syncing" && j.QueueFor == timesWait) != held {
				t.Errorf("%s: its next try: %s %q", off, j.State, j.Detail)
			}
		}()
	}
}

// A manager that is started again keeps the hours, and the copies that wait for their
// end wait on.
func TestHoursWithoutCopiesSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	m, _ := collectorManager(t, dir)
	w := &paceWorld{t: t, m: m, now: time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)}
	m.mu.Lock()
	m.now = func() time.Time { return w.now }
	w.set(timesAll, "", noCopiesFrom("22:00", "04:00", ""))
	w.start(w.job("db", "esx01"))
	m.save()
	m.mu.Unlock()
	m.Close()
	m, srv := collectorManager(t, dir)
	m.mu.Lock()
	m.now = func() time.Time { return w.now }
	j := m.Jobs["db"]
	for _, n := range m.Nodes {
		n.LastSeen = time.Now()
	}
	m.queueTick()
	if j.State != "ready" || j.Detail != hoursUntil4 || len(j.Log) != 1 {
		t.Errorf("%s %q %v", j.State, j.Detail, j.Log)
	}
	m.mu.Unlock()
	// Every answer about the machine says until when.
	for _, path := range []string{"/api/state", "/api/machines", "/api/jobs/db"} {
		if _, b := apiDo(t, m, "GET", srv.URL+path, ""); strings.Count(string(b), `"queue_until":"2026-12-11T04:00:00Z"`) != 1 {
			t.Errorf("%s: %s", path, b)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	w.clockTo("04:00")
	m.queueTick()
	if j.State != "syncing" {
		t.Errorf("after them: %s %q", j.State, j.Detail)
	}
}

// The hours that would do follow from what the copies met on their sources, night
// after night, and from nothing else.
func TestTheHoursThatWouldDo(t *testing.T) {
	bkk := zoneOf("Asia/Bangkok")
	held := "opening the source: " + transfer.HeldText + `: VM "db01" has a snapshot that is not hcimig's`
	type try struct {
		day  int
		at   string
		text string
	}
	stays := []try{{8, "10:00", held}, {8, "14:00", held}, {8, "18:00", held}, {8, "22:00", held}, {9, "02:00", held}, {9, "06:00", ""},
		{9, "10:00", held}, {9, "14:00", held}, {9, "18:00", held}, {9, "22:00", held}, {10, "02:00", held}}
	day := func(d int, hhmm string) time.Time {
		at, _ := time.Parse("15:04", hhmm)
		return time.Date(2026, 12, d, at.Hour(), at.Minute(), 0, 0, bkk)
	}
	for _, c := range []struct {
		name  string
		tries map[string][]try  // per machine; "conn/name"
		set   map[string]*Times // by connection
		want  string
	}{
		{"nothing met", map[string][]try{"vc/a": {{8, "22:05", ""}, {9, "22:05", "connection reset by peer"}}}, nil, "[]"},
		{"one night is none", map[string][]try{"vc/a": {{8, "22:05", held}, {8, "23:05", held}}, "vc/b": {{8, "22:35", held}}}, nil, "[]"},
		{"every night, over midnight", map[string][]try{"vc/a": {{8, "22:05", held}, {8, "23:20", held}, {9, "01:40", held}, {9, "05:00", ""}, {9, "22:10", held}, {10, "01:15", held}},
			"vc/b": {{8, "22:40", held}, {9, "22:40", held}, {10, "03:40", held}}}, nil, "[every: 2 machines, 2 days, 22:00 to 02:00]"},
		{"a snapshot that somebody made once at noon", map[string][]try{"vc/a": {{8, "22:05", held}, {9, "22:05", held}, {9, "23:50", held}}, "vc/b": {{8, "22:35", held}, {9, "23:55", held}, {10, "12:00", held}}},
			nil, "[every: 2 machines, 2 days, 22:00 to 23:00]"},
		{"a snapshot that stays", map[string][]try{"vc/a": stays}, nil, "[]"},
		{"one that stays, beside a backup", map[string][]try{"vc/a": stays, "vc/b": {{8, "22:05", held}, {9, "22:05", held}}}, nil, "[every: 1 machines, 2 days, 22:00 to 22:30]"},
		{"Hyper-V itself merges", map[string][]try{"vc/a": {{8, "22:05", held + ": " + transfer.MergeText}, {9, "22:05", held + ": " + transfer.MergeText}}}, nil, "[]"},
		{"a day that is half free", map[string][]try{"vc/a": {{8, "02:00", held}, {8, "14:30", held}, {9, "02:00", held}, {9, "14:30", held}}}, nil, "[every: 1 machines, 2 days, 14:30 to 02:30]"},
		{"a day that is not", map[string][]try{"vc/a": {{8, "02:00", held}, {8, "14:00", held}, {9, "02:00", held}, {9, "14:00", held}}}, nil, "[]"},
		{"two connections", map[string][]try{"vc/a": {{8, "22:05", held}, {9, "22:05", held}}, "hv/b": {{8, "01:05", held}, {9, "01:05", held}}, "/c": nil},
			nil, "[hv: 1 machines, 2 days, 01:00 to 01:30; vc: 1 machines, 2 days, 22:00 to 22:30]"},
		{"one of them has its hours", map[string][]try{"vc/a": {{8, "22:05", held}, {9, "22:05", held}}, "hv/b": {{8, "01:05", held}, {9, "01:05", held}}},
			map[string]*Times{"hv": noCopiesFrom("01:00", "02:00", "UTC")}, "[vc: 1 machines, 2 days, 22:00 to 22:30]"},
		{"every source has them", map[string][]try{"vc/a": {{8, "22:05", held}, {9, "22:05", held}}}, map[string]*Times{"": noCopiesFrom("01:00", "02:00", "UTC")}, "[]"},
		{"every source has another speed by day only", map[string][]try{"vc/a": {{8, "22:05", held}, {9, "22:05", held}}},
			map[string]*Times{"": {Rows: []TimeRow{{From: "08:00", To: "18:00", Do: doLimit, Mbps: 50}}}}, "[every: 1 machines, 2 days, 22:00 to 22:30]"},
	} {
		m, _ := testManager(t)
		m.mu.Lock()
		m.Options.Times = c.set[""]
		if h := c.set["hv"]; h != nil {
			m.Conns["hv"] = &Connection{Name: "hv", Kind: "hyperv", Times: h}
		}
		for id, tries := range c.tries {
			conn, name, _ := strings.Cut(id, "/")
			j := &Job{ID: name, Name: name, Origin: &Origin{Connection: conn}}
			for _, y := range tries {
				j.Passes = append(j.Passes, Pass{Start: day(y.day, y.at), Error: y.text, OK: y.text == "", Seconds: 20})
			}
			m.Jobs[name] = j
		}
		var got []string
		for _, s := range m.hoursSeen(bkk) {
			got = append(got, fmt.Sprintf("%s: %d machines, %d days, %s to %s", orText(s.Connection, "every"), s.Machines, s.Days, s.From, s.To))
		}
		m.mu.Unlock()
		if g := "[" + strings.Join(got, "; ") + "]"; g != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, g, c.want)
		}
	}
}
