package manager

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// copies lets j be copied from one time to another, so long after each other. wrote: how many MiB
// an hour change on its source at a time; apart: whether this one is left out.
func copies(j *Job, from, to time.Time, every time.Duration, wrote func(time.Time) float64, apart func(time.Time) bool) {
	last := from
	for at := from; !at.After(to); at = at.Add(every) {
		if apart != nil && apart(at) {
			continue
		}
		mb := 0.0
		for t := last; t.Before(at); t = t.Add(time.Minute) {
			mb += wrote(t) / 60
		}
		hasFound(j, at, transfer.DiskStats{Named: int64(math.Round(mb)) << 20, NotRead: 1})
		last = at
	}
}

// found: a good copy of j began then and found that.
func hasFound(j *Job, at time.Time, disks ...transfer.DiskStats) {
	j.Passes = append(j.Passes, Pass{Start: at, OK: true})
	j.noteHours(&transfer.SendResult{Disks: disks})
}

// What a copy found is spread over the hours since the last good one, as far as it tells.
func TestWhatCopiesFindByTheHour(t *testing.T) {
	const mib = 1 << 20
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h*60+m) * time.Minute) }
	named := func(mb int64) transfer.DiskStats { return transfer.DiskStats{Named: mb * mib, NotRead: 5} }
	whole := func(mb int64) transfer.DiskStats { return transfer.DiskStats{SentBytes: mb * mib} }
	broke := func(j *Job, at time.Time, mb int64) {
		j.Passes = append(j.Passes, Pass{Start: at, Changed: mb * mib, Error: "the connection broke"})
	}
	is := func(what string, j *Job, from time.Time, want ...int) {
		t.Helper()
		if h := j.Hourly; !h.From.Equal(from) || fmt.Sprint(h.MB) != fmt.Sprint(want) {
			t.Errorf("%s: from %s %v, want from %s %v", what, h.From.Format("02 15:04"), h.MB, from.Format("02 15:04"), want)
		}
	}
	j := &Job{}
	hasFound(j, at(8, 30), whole(90000))
	is("the first copy tells nothing of an hour", j, at(8, 0), -1)
	hasFound(j, at(9, 30), named(60))
	hasFound(j, at(10, 30), named(100), whole(20))
	is("half of it in each of two hours", j, at(8, 0), -1, 90, 60)
	hasFound(j, at(13, 0), named(100))
	is("two and a half hours", j, at(8, 0), -1, 90, 80, 40, 40, 0)
	hasFound(j, at(13, 15), transfer.DiskStats{NotRead: 9})
	hasFound(j, at(13, 30), named(7))
	hasFound(j, at(14, 0), named(5))
	is("several in an hour, one of which found nothing", j, at(8, 0), -1, 90, 80, 40, 40, 12, 0)
	hasFound(j, at(19, 1), named(900))
	is("copies too far apart", j, at(8, 0), -1, 90, 80, 40, 40, 12, -1, -1, -1, -1, -1, -1)
	hasFound(j, at(20, 0), named(70))
	hasFound(j, at(21, 0), named(80))
	is("goes on in the next whole hour", j, at(8, 0), -1, 90, 80, 40, 40, 12, -1, -1, -1, -1, -1, -1, 80, 0)

	// A copy that broke off: the source's record still names all since the last good one. Without a
	// record what it sent is not sent again.
	j = &Job{}
	hasFound(j, at(1, 0), whole(1))
	broke(j, at(2, 0), 30)
	hasFound(j, at(3, 0), named(50))
	is("broke off, with a record", j, at(1, 0), -1, 25, 0)
	broke(j, at(3, 30), 30)
	hasFound(j, at(4, 0), named(1), whole(50))
	is("broke off, without one", j, at(1, 0), -1, 25, -1, -1)
	hasFound(j, at(5, 0), whole(50))
	hasFound(j, at(6, 0), whole(60))
	is("and the next ones", j, at(1, 0), -1, 25, -1, -1, 60, 0)

	// What is not a sign of work on the source.
	for what, odd := range map[string]Pass{"a verify": {Rehash: true}, "a wrong report": {ReportWrong: true}, "blocks its record missed": {RecordMissed: 2},
		"zeros it did not name": {UnnamedZeros: 3}, "a machine that is off": {SourceOff: true}} {
		j := &Job{}
		hasFound(j, at(0, 0), whole(1))
		hasFound(j, at(1, 0), whole(10))
		odd.Start, odd.OK = at(2, 0), true
		j.Passes = append(j.Passes, odd)
		j.noteHours(&transfer.SendResult{Disks: []transfer.DiskStats{named(5000)}})
		hasFound(j, at(3, 0), named(20))
		hasFound(j, at(4, 0), named(30))
		is(what, j, at(0, 0), -1, -1, -1, 30, 0)
	}
	// The new VM was started from the last copy: no copy was made then.
	j = &Job{}
	hasFound(j, at(0, 0), whole(1))
	j.Passes = append(j.Passes, Pass{Start: at(0, 30), OK: true, FromCopy: true})
	hasFound(j, at(1, 0), whole(10))
	is("after a start from the last copy", j, at(0, 0), -1, -1)
	// The clock was set back; or nothing was copied for longer than is kept.
	hasFound(j, at(0, 20), whole(10))
	is("the clock was set back", j, at(0, 0), -1)
	hasFound(j, at(400, 20), whole(10))
	is("weeks later", j, at(400, 0), -1)

	// Two weeks are kept.
	j = &Job{}
	copies(j, day, day.AddDate(0, 0, 20), time.Hour, func(time.Time) float64 { return 7 }, nil)
	if h := j.Hourly; len(h.MB) != hourlyKept || !h.From.Equal(day.AddDate(0, 0, 6).Add(time.Hour)) || h.MB[0] != 7 || h.MB[hourlyKept-1] != 0 {
		t.Errorf("after 20 days: %d from %s", len(h.MB), h.From)
	}
}

// at the bank: a backup from 21:00 to 23:00, the day's work from 8:00 to 18:00, little at night, and a
// weekend on which the backup runs in the early morning. MiB an hour, by the clock of l.
func branchDay(l *time.Location) func(time.Time) float64 {
	return func(t time.Time) float64 {
		t = t.In(l)
		h := t.Hour()
		switch {
		case weekend(t) == 1 && h >= 3 && h < 5:
			return 20000
		case weekend(t) == 1:
			return 30
		case h >= 21 && h < 23:
			return 9000
		case h >= 8 && h < 18:
			return 1500
		case h >= 3 && h < 5:
			return 40
		}
		return 200
	}
}

// said is a ChangeHours in one line, its times by the clock of l.
func saidHours(c *ChangeHours, l *time.Location) string {
	if c == nil {
		return ""
	}
	span := func(s *ChangeSpan) string {
		if s == nil {
			return "-"
		}
		out := s.From.In(l).Format("Mon 15:04") + "-" + s.To.In(l).Format("15:04") + " " + fmt.Sprint(s.Bytes>>20)
		if len(s.Busy) > 0 {
			out += " but " + strings.Join(s.Busy, ",")
		}
		return out
	}
	out := fmt.Sprintf("%d days: least %s, most %s", c.Days, span(c.Least), span(c.Most))
	if c.Machines != 1 {
		out = fmt.Sprintf("%d machines, ", c.Machines) + out
	}
	if c.Busy > 0 {
		out += fmt.Sprintf("; busy %d %v %d", c.Busy, c.Names, c.Bytes>>20)
	}
	if c.Unseen != "" {
		out += "; no " + c.Unseen + " yet"
	}
	return out
}

// The hours in which least and most changes come from the copies alone.
func TestTheHoursInWhichLeastChanges(t *testing.T) {
	l := zoneOf("Asia/Bangkok")
	mon := time.Date(2026, 12, 7, 9, 20, 0, 0, l) // a Monday
	at := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, l) }
	ask := func(j *Job, now, at time.Time) string {
		from := at.Add(-changesBefore)
		if from.Before(now) {
			from = now
		}
		return saidHours(changeHours([]hoursOf{{name: "m", h: *j.Hourly}}, at, from, from.Add(24*time.Hour), l), l)
	}
	is := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	two := &Job{}
	copies(two, mon, at(18, 14, 20), 65*time.Minute, branchDay(l), func(t time.Time) bool { return t.In(l).Day() == 15 }) // a day without copies
	now := at(18, 14, 30)
	is("tonight, a Friday", ask(two, now, at(18, 20, 0)), "11 days: least Sat 00:00-02:00 36, most Sat 03:00-05:00 17887")
	is("in the week", ask(two, now, at(22, 20, 0)), "11 days: least Wed 03:00-05:00 77, most Tue 21:00-23:00 7533")
	is("while the backup runs", ask(two, now, at(22, 21, 0)), "11 days: least Wed 03:00-05:00 77, most Tue 21:00-23:00 7533; busy 1 [m] 7533")
	is("shortly before it", ask(two, now, at(22, 20, 10)), "11 days: least Wed 03:00-05:00 77, most Tue 21:00-23:00 7533; busy 1 [m] 7533")
	is("after it", ask(two, now, at(22, 23, 5)), "11 days: least Wed 03:00-05:00 77, most Tue 21:00-23:00 7533")
	is("on a Sunday night", ask(two, now, at(20, 3, 0)), "11 days: least Sat 21:00-02:00 37, most Sun 03:00-05:00 17887; busy 1 [m] 18464")

	// After a few days of work: of a weekend nothing is known, and that is said.
	few := &Job{}
	copies(few, mon, at(9, 16, 20), time.Hour, branchDay(l), nil)
	is("two nights", ask(few, at(9, 16, 30), at(9, 22, 0)), "3 days: least Thu 03:00-05:00 75, most Wed 21:00-23:00 7044; busy 1 [m] 7045")
	is("a Saturday after them", ask(few, at(9, 16, 30), at(12, 22, 0)), "3 days: least Sun 03:00-05:00 75, most Sat 21:00-23:00 7044; busy 1 [m] 7045; no weekend yet")
	one := &Job{}
	copies(one, mon, at(8, 8, 20), time.Hour, branchDay(l), nil)
	is("one night", ask(one, at(8, 8, 30), at(8, 22, 0)), "")

	// Copies in the night alone, as somebody set: of the day nothing is known.
	night := &Job{}
	copies(night, mon, at(11, 9, 20), time.Hour, branchDay(l), func(t time.Time) bool { h := t.In(l).Hour(); return h >= 6 && h < 19 })
	is("copied at night", ask(night, at(11, 9, 30), at(14, 21, 30)), "5 days: least Tue 03:00-05:00 75, most Mon 21:00-23:00 7044; busy 1 [m] 7045")
	// Every four hours they say it roughly, every six not at all.
	rare := &Job{}
	copies(rare, mon, at(18, 14, 20), 4*time.Hour+10*time.Minute, branchDay(l), nil)
	is("every four hours", ask(rare, now, at(22, 20, 0)), "12 days: least Wed 01:00-06:00 145, most Tue 19:00-00:00 3026; busy 1 [m] 2572")
	rarer := &Job{}
	copies(rarer, mon, at(18, 14, 20), 6*time.Hour, branchDay(l), nil)
	is("every six hours", ask(rarer, now, at(22, 20, 0)), "")

	// Where it makes no difference, nothing is said: about the same at all hours, or little at any.
	for what, wrote := range map[string]func(time.Time) float64{
		"the same all day":    func(time.Time) float64 { return 700 },
		"three times as much": func(t time.Time) float64 { return map[bool]float64{true: 900, false: 300}[t.In(l).Hour() < 6] },
		"next to nothing":     func(t time.Time) float64 { return map[bool]float64{true: 45, false: 1}[t.In(l).Hour() < 6] },
		"nothing":             func(time.Time) float64 { return 0 },
	} {
		j := &Job{}
		copies(j, mon, at(18, 14, 20), time.Hour, wrote, nil)
		is(what, ask(j, now, at(22, 3, 0)), "")
	}
	// The hour that still runs is not counted: it would look quieter than it is.
	h := Hourly{From: at(7, 9, 0), To: at(8, 9, 10), MB: append(append([]int{600}, make([]int, 23)...), 100)}
	if d := h.byDay(l); d.mb[0][9] != -1 {
		t.Errorf("an hour of which ten minutes are over: %d", d.mb[0][9])
	}
	// As quiet as the quietest is also what is next to nothing beside the busiest: the nearest is taken.
	if a, b := quietHours([]float64{100, 1, 1, 100, 100, 0, 0, 100}, 0); a != 1 || b != 3 {
		t.Errorf("the quiet hours: %d-%d", a, b)
	}
	// By the clock of who asks, also where that is half an hour beside.
	in := zoneOf("Asia/Kolkata")
	is("in India", saidHours(changeHours([]hoursOf{{name: "m", h: *two.Hourly}}, at(22, 20, 0), at(22, 14, 0), at(23, 14, 0), in), in),
		"12 days: least Wed 01:30-03:30 77, most Tue 19:30-21:30 7533")
}

// Of several machines each counts by its own busiest hour, and the ones that are busy all the same
// are named.
func TestTheHoursOfSeveralMachines(t *testing.T) {
	l := zoneOf("Asia/Bangkok")
	at := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, l) }
	made := func(name string, wrote func(h int) float64) hoursOf {
		j := &Job{}
		copies(j, at(7, 9, 0), at(18, 9, 0), time.Hour, func(t time.Time) float64 { return wrote(t.In(l).Hour()) }, nil)
		return hoursOf{name: name, h: *j.Hourly}
	}
	in := func(from, to int, mb, else_ float64) func(int) float64 {
		return func(h int) float64 {
			if h >= from && h < to {
				return mb
			}
			return else_
		}
	}
	ask := func(at, from, to time.Time, ms ...hoursOf) string {
		return saidHours(changeHours(ms, at, from, to, l), l)
	}
	is := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	big, small, even := made("big", in(21, 23, 90000, 900)), made("small", in(3, 5, 600, 2)), made("even", in(0, 24, 100, 100))
	never := hoursOf{name: "never copied twice", h: Hourly{From: at(18, 8, 0), To: at(18, 8, 10), MB: []int{-1}}}
	day := func(d int) (time.Time, time.Time) { return at(d, 15, 0), at(d+1, 15, 0) }
	from, to := day(22)
	is("one backs up in the evening, one in the early morning", ask(at(22, 21, 0), from, to, big, even, never, small),
		"3 machines, 12 days: least Tue 15:00-21:00 1002, most Tue 21:00-23:00 90102; busy 1 [big] 90000")
	is("at the hour of the small one", ask(at(23, 3, 0), at(22, 21, 0), at(23, 21, 0), big, even, small),
		"3 machines, 12 days: least Tue 23:00-03:00 1002, most Tue 21:00-23:00 90102; busy 1 [small] 600")
	// The window of a wave: the quietest hours are those in it.
	is("in a window", ask(at(22, 21, 0), at(22, 21, 0), at(23, 2, 0), big, even, small), "3 machines, 12 days: least Tue 23:00-02:00 1002, most Tue 21:00-23:00 90102; busy 1 [big] 90000")
	is("in one that is busy all along", ask(at(22, 21, 0), at(22, 21, 0), at(22, 23, 0), big, even, small), "3 machines, 12 days: least -, most -; busy 1 [big] 90000")
	is("in one without a whole hour", ask(at(22, 14, 10), at(22, 14, 10), at(22, 14, 50), big), "")
	// Each at another time: there are no hours that are quiet on all of them.
	var many []hoursOf
	for i := 0; i < 12; i++ {
		many = append(many, made(fmt.Sprintf("m%02d", i), in(2*i, 2*i+2, 5000, 10)))
	}
	is("one after the other all day", ask(at(22, 6, 0), at(22, 0, 0), at(23, 0, 0), many...), "12 machines, 12 days: least -, most -; busy 1 [m03] 5000")
	// What only a few tell of is not taken for the quietest hours of all.
	most := []hoursOf{made("all day", in(21, 23, 5000, 10))}
	for _, name := range []string{"night 1", "night 2", "night 3"} {
		j := &Job{}
		copies(j, at(7, 9, 0), at(18, 9, 0), time.Hour, func(t time.Time) float64 { return in(21, 23, 5000, 400)(t.In(l).Hour()) },
			func(t time.Time) bool { h := t.In(l).Hour(); return h >= 9 && h < 20 })
		most = append(most, hoursOf{name: name, h: *j.Hourly})
	}
	is("three are copied at night alone", ask(at(22, 21, 0), at(22, 15, 0), at(23, 15, 0), most...),
		"4 machines, 12 days: least Tue 23:00-08:00 1210, most Tue 21:00-23:00 20000; busy 4 [all day night 1 night 2] 20000")
	// Nearly all are busy in the same hours, one of them just when the others are not.
	many = nil
	for i := 0; i < 9; i++ {
		many = append(many, made(fmt.Sprintf("m%02d", i), in(5, 24, 5000, 10)))
	}
	many = append(many, made("odd", in(0, 5, 3000, 10)))
	is("nearly all", ask(at(22, 20, 0), at(22, 14, 0), at(23, 14, 0), many...),
		"10 machines, 12 days: least Wed 00:00-05:00 3090 but odd, most Tue 14:00-00:00 45010; busy 9 [m00 m01 m02] 45000")
}

// The answer is for the machines of a job, a wave or a group that are still to be cut over, and an
// account is told of its own.
func TestTheTimeForACutoverIsAskedFor(t *testing.T) {
	w := newAuditWorld(t)
	m, l, admin := w.m, zoneOf("Asia/Bangkok"), w.m.adminToken()
	at := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, l) }
	start, end := at(22, 22, 0), at(23, 6, 0)
	m.mu.Lock()
	m.now = func() time.Time { return at(18, 9, 30) }
	m.Options.TimeZone = "Asia/Bangkok"
	for name, busy := range map[string]int{"alpha": 22, "bravo": 5} {
		j, busy := m.Jobs[map[string]string{"alpha": w.jA, "bravo": w.jB}[name]], busy
		copies(j, at(7, 9, 0), at(18, 9, 0), time.Hour, func(t time.Time) float64 { return map[bool]float64{true: 8000, false: 20}[t.In(l).Hour() == busy] }, nil)
		j.Name, j.Wave, j.AppGroup = name, "wave-alpha", "shop"
	}
	m.Waves["wave-alpha"].WindowStart, m.Waves["wave-alpha"].WindowEnd = &start, &end
	m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop"}}
	m.mu.Unlock()
	ask := func(path, tok string) string {
		t.Helper()
		code, body := w.call("GET", path, tok, "")
		if code != 200 {
			return fmt.Sprint(code, " ", body)
		}
		var out CutoverTime
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err, body)
		}
		said := out.At.In(l).Format("Mon 15:04") + " " + saidHours(out.Changes, l)
		if out.Take != nil {
			said += "; take " + out.Take.In(l).Format("Mon 15:04")
		}
		return said
	}
	is := func(path, tok, want string) {
		t.Helper()
		if got := ask(path, tok); got != want {
			t.Errorf("%s:\n got %s\nwant %s", path, got, want)
		}
	}
	const night, now = "?at=2026-12-22T22:00:00%2B07:00", "?at=2026-12-01T00:00:00Z"
	is("/api/jobs/"+w.jA+"/cutover-time"+night, admin, "Tue 22:00 12 days: least Tue 23:00-16:00 20, most Tue 22:00-23:00 8000; busy 1 [alpha] 8000; take Tue 23:00")
	is("/api/jobs/"+w.jA+"/cutover-time?at=2026-12-22T21:30:00%2B07:00", admin, "Tue 21:30 12 days: least Tue 16:00-22:00 20, most Tue 22:00-23:00 8000; busy 1 [alpha] 8000; take Tue 21:00") // the busy hour begins half an hour later
	const soon = "Fri 09:30 12 days: least Fri 10:00-22:00 20, most Fri 22:00-23:00 8000; take Fri 10:00"
	is("/api/jobs/"+w.jA+"/cutover-time"+now, admin, soon) // a time that is over: from now on
	is("/api/jobs/"+w.jA+"/cutover-time", admin, soon)
	// By the clock of who asks: there the copies began at eleven in the night, one day is less.
	req, _ := http.NewRequest("GET", w.url+"/api/jobs/"+w.jA+"/cutover-time"+night, nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	req.Header.Set("X-Hcimig-TZ", "America/Sao_Paulo")
	var far CutoverTime
	if resp, err := auditClient.Do(req); err != nil {
		t.Error(err)
	} else {
		err = json.NewDecoder(resp.Body).Decode(&far)
		resp.Body.Close()
		if err != nil || far.Changes == nil || far.Changes.Days != 11 {
			t.Errorf("asked from far away: %+v (%v)", far.Changes, err)
		}
	}
	is("/api/waves/wave-alpha/cutover-time"+night, admin, "Tue 22:00 2 machines, 12 days: least Tue 23:00-05:00 40, most Tue 22:00-23:00 8020; busy 1 [alpha] 8000; take Tue 23:00")
	alone := "Tue 22:00 12 days: least Tue 23:00-06:00 20, most Tue 22:00-23:00 8000; busy 1 [alpha] 8000; take Tue 23:00"
	is("/api/waves/wave-alpha/cutover-time"+night, w.opA, alone)
	is("/api/app-groups/shop/cutover-time"+night, admin, "Tue 22:00 2 machines, 12 days: least Tue 23:00-05:00 40, most Tue 22:00-23:00 8020; busy 1 [alpha] 8000; take Tue 23:00")
	no := func(path, tok, want string) {
		t.Helper()
		if got := ask(path, tok); !strings.Contains(got, want) || !strings.HasPrefix(got, "40") {
			t.Errorf("%s: %s", path, got)
		}
	}
	no("/api/app-groups/shop/cutover-time"+night, w.opA, "no such application group")
	no("/api/jobs/"+w.jB+"/cutover-time"+night, w.opA, "not found")
	no("/api/jobs/none/cutover-time", admin, "no such job")
	no("/api/waves/none/cutover-time", admin, "no such wave")
	no("/api/app-groups/none/cutover-time", admin, "no such application group")
	no("/api/waves/wave-alpha/cutover-time?at=tonight", admin, "is not a time such as")
	m.mu.Lock()
	m.Jobs[w.jB].State = "done"
	m.mu.Unlock()
	is("/api/waves/wave-alpha/cutover-time"+night, admin, alone)
	for _, path := range []string{"/api/jobs/" + w.jA, "/api/waves/wave-alpha", "/api/app-groups/shop"} {
		if code, body := w.call("PUT", path+"/cutover-time", admin, "{}"); code != 405 {
			t.Error(path, code, body)
		}
	}
	// What it comes from is long and is not in the answers for a machine.
	for _, path := range []string{"/api/state", "/api/jobs/" + w.jA} {
		if _, body := w.call("GET", path, admin, ""); strings.Contains(body, `"hourly"`) || !strings.Contains(body, w.jA) {
			t.Errorf("%s carries the hours", path)
		}
	}
}

// The hours are noted by a copy that ends well, whoever ended it, and are there after a start of the
// manager. A copy that failed adds nothing; the next good one tells of both.
func TestACopyThatEndsNotesItsHours(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	const mib = 1 << 20
	at := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", State: "synced", Destination: "manual", Spec: &dest.VMSpec{Name: "j1"}, Params: map[string]string{}}
	m.Jobs["j1"] = j
	for i, c := range []struct {
		mb   int64
		fail string
	}{{900, ""}, {30, "the connection broke"}, {120, ""}} {
		j.State, j.PassNo = "syncing", i+1
		j.Passes = append(j.Passes, Pass{Start: at.Add(time.Duration(i) * time.Hour)})
		m.passDone(j, &transfer.SendResult{Disks: []transfer.DiskStats{{Named: c.mb * mib, NotRead: 7}}}, c.fail)
	}
	b, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	var after Job
	if err := json.Unmarshal(b, &after); err != nil {
		t.Fatal(err)
	}
	if h := after.Hourly; h == nil || !h.From.Equal(at) || fmt.Sprint(h.MB) != "[-1 60 0]" {
		t.Errorf("noted: %+v", h)
	}
}
