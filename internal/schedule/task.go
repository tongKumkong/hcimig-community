package schedule

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"hcimig/internal/inventory"
)

// taskFile is the file of a scheduled task of Windows (Vista and later), below System32\Tasks.
type taskFile struct {
	Triggers struct {
		Time     []trigger `xml:"TimeTrigger"`
		Calendar []trigger `xml:"CalendarTrigger"`
	}
	Settings struct {
		Enabled, StartWhenAvailable string
	}
	Actions struct {
		Exec []struct{ Command string }
	}
}

type trigger struct {
	Enabled, StartBoundary, EndBoundary string
	Repetition                          struct{ Interval, Duration string }
	ScheduleByDay                       *struct{ DaysInterval int }
	ScheduleByWeek                      *struct {
		WeeksInterval int
		DaysOfWeek    names
	}
	ScheduleByMonth *struct {
		DaysOfMonth struct{ Day []string }
		Months      names
	}
	ScheduleByMonthDayOfWeek *struct {
		Weeks      struct{ Week []string }
		DaysOfWeek names
		Months     names
	}
}

// names: "<Monday /><Friday />".
type names struct {
	L []struct{ XMLName xml.Name } `xml:",any"`
}

func (n names) days() (out []string) {
	for _, x := range n.L {
		if d := inventory.Weekday(x.XMLName.Local); d != "" {
			out = append(out, d)
		}
	}
	if len(out) == 7 {
		return nil
	}
	return out
}

func (n names) months() (out []int) {
	for _, x := range n.L {
		if m, err := time.Parse("January", x.XMLName.Local); err == nil {
			out = append(out, int(m.Month()))
		}
	}
	if len(out) == 12 {
		return nil
	}
	return out
}

// textOf: a file of Windows as text, whichever way it is written.
func textOf(b []byte) string {
	if !bytes.HasPrefix(b, []byte{0xFF, 0xFE}) {
		return strings.TrimPrefix(string(b), "\ufeff")
	}
	u := make([]uint16, 0, len(b)/2)
	for i := 2; i+1 < len(b); i += 2 {
		u = append(u, binary.LittleEndian.Uint16(b[i:]))
	}
	return string(utf16.Decode(u))
}

// Task reads the file of a scheduled task: when it is started by the clock, and whether a time that
// was missed is made up for. No times: it is switched off, over, or waits for something else (the
// start, a sign-in). l: the clock of that Windows. updates: it keeps a program up to date.
func Task(name string, file []byte, now time.Time, l *time.Location) (ts []inventory.JobTimes, catchesUp, updates bool) {
	var f taskFile
	d := xml.NewDecoder(strings.NewReader(textOf(file)))
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil } // (it is UTF-8 by now)
	if d.Decode(&f) != nil || strings.EqualFold(f.Settings.Enabled, "false") {
		return nil, false, false
	}
	for _, t := range f.Triggers.Time {
		ts = append(ts, t.times(now, l)...)
	}
	for _, t := range f.Triggers.Calendar {
		ts = append(ts, t.times(now, l)...)
	}
	updates = isUpdate(name)
	for _, e := range f.Actions.Exec {
		updates = updates || isUpdate(path.Base(strings.ReplaceAll(strings.Trim(e.Command, `"`), `\`, "/")))
	}
	return ts, strings.EqualFold(f.Settings.StartWhenAvailable, "true"), updates
}

func isUpdate(s string) bool { return strings.Contains(strings.ToLower(s), "update") }

// moment reads a boundary: "2026-12-01T22:00:00", of the clock of that Windows unless it says otherwise.
func moment(s string, l *time.Location) (t time.Time, absolute, ok bool) {
	if i := strings.IndexByte(s, '.'); i > 0 { // parts of a second
		k := i + 1
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
		}
		s = s[:i] + s[k:]
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true, true
	}
	t, err := time.ParseInLocation("2006-01-02T15:04:05", s, l)
	return t, false, err == nil
}

var span = regexp.MustCompile(`^P(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:\d+S)?)?$`)

// minutesOf: "PT10M", "P1D"; 0: none, or less than a minute.
func minutesOf(s string) int {
	m := span.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n := 0
	for i, k := range []int{24 * 60, 60, 1} {
		v, _ := strconv.Atoi(m[i+1])
		n += v * k
	}
	return n
}

// times: when this trigger starts the task.
func (t *trigger) times(now time.Time, l *time.Location) []inventory.JobTimes {
	begin, absolute, ok := moment(t.StartBoundary, l)
	if !ok || strings.EqualFold(t.Enabled, "false") {
		return nil
	}
	var out inventory.JobTimes
	if absolute {
		begin, out.Zone = begin.UTC(), "UTC"
	}
	if begin.After(now) {
		out.From = &begin
	}
	if end, _, ok := moment(t.EndBoundary, l); ok {
		if !end.After(now) {
			return nil
		}
		out.Until = &end
	}
	const day = 24 * 60
	at := begin.Hour()*60 + begin.Minute()
	every, long := minutesOf(t.Repetition.Interval), minutesOf(t.Repetition.Duration)
	onDays := true // it comes again on other days by itself
	switch {
	case t.ScheduleByDay != nil:
		if out.EveryDays = t.ScheduleByDay.DaysInterval; out.EveryDays > 1 {
			out.From = &begin
		}
	case t.ScheduleByWeek != nil:
		out.Days = t.ScheduleByWeek.DaysOfWeek.days()
		if out.EveryWeeks = t.ScheduleByWeek.WeeksInterval; out.EveryWeeks > 1 {
			out.From = &begin
		}
	case t.ScheduleByMonth != nil:
		out.Months = t.ScheduleByMonth.Months.months()
		for _, d := range t.ScheduleByMonth.DaysOfMonth.Day {
			if n, err := strconv.Atoi(d); err == nil {
				out.Dates = append(out.Dates, n)
			} else if strings.EqualFold(d, "last") {
				out.Dates = append(out.Dates, -1)
			}
		}
	case t.ScheduleByMonthDayOfWeek != nil:
		out.Months, out.Days = t.ScheduleByMonthDayOfWeek.Months.months(), t.ScheduleByMonthDayOfWeek.DaysOfWeek.days()
		for _, w := range t.ScheduleByMonthDayOfWeek.Weeks.Week {
			if n, err := strconv.Atoi(w); err == nil {
				out.Nth = append(out.Nth, n)
			} else if strings.EqualFold(w, "last") {
				out.Nth = append(out.Nth, -1)
			}
		}
	default:
		onDays = false
	}
	if out.EveryDays < 2 {
		out.EveryDays = 0
	}
	if out.EveryWeeks < 2 {
		out.EveryWeeks = 0
	}
	switch {
	case every > 0 && long == 0:
		// Without an end, once it has begun: every day at the same times, where they come out even.
		if every < day/inventory.JobTimesMost {
			return []inventory.JobTimes{{Often: true, From: out.From, Until: out.Until}}
		}
		if day%every != 0 {
			return nil
		}
		out = inventory.JobTimes{From: out.From, Until: out.Until, Zone: out.Zone}
		for m := at % every; m < day; m += every {
			out.At = append(out.At, m)
		}
	case every > 0 && onDays:
		if long > day {
			long = day
		}
		for m := at; m < at+long; m += every {
			out.At = append(out.At, m)
		}
	default:
		out.At = []int{at}
	}
	if !onDays && (every == 0 || long > 0) {
		// Once, or again and again for a while after that.
		if over := begin.Add(time.Duration(long) * time.Minute); long > 0 && over.After(now) {
			out.At, out.From, out.Until = nil, &begin, &over
			for m := at % every; every <= day && m < day; m += every {
				out.At = append(out.At, m)
			}
		} else if begin.Before(now.AddDate(0, 0, -2)) {
			return nil
		} else {
			out.Years, out.Months, out.Dates = []int{begin.Year()}, []int{int(begin.Month())}, []int{begin.Day()}
		}
	}
	out.Many()
	return []inventory.JobTimes{out}
}

// Took: how many seconds a task took when it ran last, out of what Windows notes of it (DynamicInfo:
// when it began, when it ended). 0: not known; the end is noted from Windows 10 and Server 2016 on.
func Took(b []byte) int64 {
	if len(b) < 36 {
		return 0
	}
	began, ended := binary.LittleEndian.Uint64(b[12:]), binary.LittleEndian.Uint64(b[28:]) // in 100 ns
	if began == 0 || ended <= began {
		return 0
	}
	return int64((ended - began + 9999999) / 1e7)
}
