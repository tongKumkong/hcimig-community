package manager

// Times and speed: how fast copies go, and when.
//
// Whoever sets nothing gets the best there is: a copy gives way by itself to the
// machine it reads, to its storage and to what else goes over a line to another site.
// Some sites know more than hcimig can see. The night belongs to the backups, the line
// to the branch belongs to its people by day, or a weekend is there for the copies and
// nothing else. So a person can say it, for everything, for one source, one
// destination, one wave or one machine: what holds, and rows of the week in which
// something else does.
//
// This file is one such setting and its clock. Who has one, and what all of them
// together say for a copy, is in timesfor.go; how copies share a limit in
// timeshare.go; what "no copies" does to a copy in copyhours.go.
//
// The rows are times of the clock on the wall, in a zone of their own: they stay where
// they are when that clock is changed.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// What can hold at a time.
const (
	doAuto  = "auto"  // the copies give way by themselves: what holds where nobody says anything
	doFull  = "full"  // they give way to nobody
	doLimit = "limit" // they send no more than that
	doNone  = "none"  // no copies
)

// Times is one setting. It is not changed once it is kept: another one takes its place.
type Times struct {
	Rest string    `json:"rest"`           // what holds in the time that no row names
	Mbps int       `json:"mbps,omitempty"` // of doLimit: Mbit/s
	Rows []TimeRow `json:"rows,omitempty"`
	Zone string    `json:"zone,omitempty"` // whose clock the rows go by
	// Set: when it was set. "No copies" is for a copy that ran before that as for one that
	// ran when its hours began.
	Set time.Time `json:"set"`

	// line: what holds, stretch by stretch without a gap, for the days around lineAt (at).
	line   []timeSpan
	lineAt time.Time
}

// TimeRow is one row of the week.
type TimeRow struct {
	Days []string `json:"days,omitempty"` // "mon" to "sun"; none: every day
	From string   `json:"from"`           // "22:00"
	To   string   `json:"to"`             // "04:00": of the next day, where it is not after From; "24:00"
	Do   string   `json:"do"`
	Mbps int      `json:"mbps,omitempty"`
}

// timeSpan is what holds from one moment to another; zero: since ever, for ever.
type timeSpan struct {
	do          string
	mbps        int
	from, until time.Time
}

var weekDays = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"} // as time.Weekday counts them

// timesRows: as many as somebody can still read.
const timesRows = 20

// The days that a line is made for, before and after the moment that is asked for. Looking
// ahead goes from now on as far as timesAhead; a week at each end is left over, since each
// row comes again within one.
const (
	lineBefore, lineAfter = 48, 16
	timesAhead            = 30
)

// dayMinute reads "22:00" as minutes since midnight.
func dayMinute(s string) (int, error) {
	if strings.TrimSpace(s) == "24:00" {
		return 24 * 60, nil
	}
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%q is no time of the day: give it as 22:00", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

func clockText(minute int) string { return fmt.Sprintf("%02d:%02d", minute/60, minute%60) }

// clockShows is when the clock on the wall shows that minute on day d. In the
// night in which it is set back it shows some minutes twice: the first one for
// the beginning of a row, the second for its end.
func clockShows(y int, mo time.Month, d, minute int, l *time.Location, end bool) time.Time {
	t := time.Date(y, mo, d, 0, minute, 0, 0, l)
	twin := t.Add(-time.Hour)
	if end {
		twin = t.Add(time.Hour)
	}
	if twin.Format("15:04") == t.Format("15:04") {
		return twin
	}
	return t
}

// checkSpeed: what holds, and its limit, as a person may give them.
func checkSpeed(do string, mbps int) (string, int, error) {
	switch do {
	case "", doAuto:
		return doAuto, 0, nil
	case doFull, doNone:
		return do, 0, nil
	case doLimit:
		if mbps < 1 || mbps > maxLimitMbps {
			return "", 0, fmt.Errorf("%q needs mbps, the Mbit/s: a whole number from 1 to %d", doLimit, maxLimitMbps)
		}
		return do, mbps, nil
	}
	return "", 0, fmt.Errorf("%q: %s, %s, %s or %s", do, doAuto, doFull, doLimit, doNone)
}

// check brings a setting into the form in which it is kept, or says what is wrong with it.
// asked: the zone of whoever sets it.
func (h *Times) check(asked *time.Location, now time.Time) (*Times, error) {
	rest, mbps, err := checkSpeed(h.Rest, h.Mbps)
	if err != nil {
		return nil, fmt.Errorf("rest: %w", err)
	}
	out := &Times{Rest: rest, Mbps: mbps, Set: now.UTC()}
	if len(h.Rows) > timesRows {
		return nil, fmt.Errorf("rows: %d of them; %d are the most", len(h.Rows), timesRows)
	}
	left := rest != doNone // some time in which it may copy
	for i, r := range h.Rows {
		bad := func(err error) (*Times, error) { return nil, fmt.Errorf("row %d: %w", i+1, err) }
		n := TimeRow{}
		if n.Do, n.Mbps, err = checkSpeed(r.Do, r.Mbps); err != nil {
			return bad(err)
		}
		a, err := dayMinute(r.From)
		if err != nil {
			return bad(fmt.Errorf("from: %w", err))
		}
		b, err := dayMinute(r.To)
		if err != nil {
			return bad(fmt.Errorf("to: %w", err))
		}
		n.From, n.To = clockText(a%(24*60)), clockText(b)
		on := map[string]bool{}
		for _, d := range r.Days {
			d = strings.ToLower(strings.TrimSpace(d))
			if len(d) > 3 {
				d = d[:3]
			}
			if !contains(weekDays[:], d) {
				return bad(fmt.Errorf("days: %q is none of mon, tue, wed, thu, fri, sat, sun", d))
			}
			on[d] = true
		}
		if len(on) > 0 && len(on) < 7 {
			for k := 1; k <= 7; k++ {
				if on[weekDays[k%7]] {
					n.Days = append(n.Days, weekDays[k%7])
				}
			}
		}
		left = left || n.Do != doNone
		out.Rows = append(out.Rows, n)
	}
	if !left {
		return nil, errors.New("this leaves no time for copies. To keep copies back until you want them, pause the machines")
	}
	if len(out.Rows) == 0 {
		return out, nil // there is nothing to read a clock for
	}
	if err := out.overlap(); err != nil {
		return nil, err
	}
	if out.Zone = strings.TrimSpace(h.Zone); out.Zone == "" {
		out.Zone = zoneSaid(asked)
	} else if zoneOf(out.Zone) == nil {
		return nil, fmt.Errorf("zone: a zone name such as Asia/Bangkok, an offset such as +07:00, or nothing for your own (not %q)", out.Zone)
	}
	return out, nil
}

// overlap: two rows that name the same minute of the week. Which of the two holds would be a
// guess.
func (h *Times) overlap() error {
	const day, week = 24 * 60, 7 * 24 * 60
	of := make([]int, week) // the row of each minute, counted from 1
	for i := range h.Rows {
		r := &h.Rows[i]
		a, long := r.minutes()
		for d, name := range weekDays {
			if !r.on(name) {
				continue
			}
			for k := 0; k < long; k++ {
				at := (d*day + a + k) % week
				if of[at] > 0 {
					return fmt.Errorf("rows %d and %d both say something for %s %s: end one of them where the other begins", of[at], i+1, weekDays[at/day], clockText(at%day))
				}
				of[at] = i + 1
			}
		}
	}
	return nil
}

// on: the row begins on that day.
func (r *TimeRow) on(day string) bool { return len(r.Days) == 0 || contains(r.Days, day) }

// minutes: when the row begins, and how many minutes it lasts.
func (r *TimeRow) minutes() (from, long int) {
	const day = 24 * 60
	a, _ := dayMinute(r.From)
	b, _ := dayMinute(r.To)
	if long = (b - a + day) % day; long == 0 {
		long = day // to the same time of the next day
	}
	return a, long
}

// lineAround: what holds in the days around t, stretch by stretch. The first one has no
// beginning and the last one no end: with rows both are a week away from what is asked for.
func (h *Times) lineAround(t time.Time) (out []timeSpan) {
	l := zoneOf(h.Zone)
	if l == nil {
		l = time.UTC // this manager does not know that zone (any more)
	}
	var rows []timeSpan
	y, mo, d := t.In(l).Date()
	for n := -lineBefore; n <= lineAfter && len(h.Rows) > 0; n++ {
		day := weekDays[time.Date(y, mo, d+n, 12, 0, 0, 0, l).Weekday()]
		for i := range h.Rows {
			r := &h.Rows[i]
			if !r.on(day) {
				continue
			}
			a, long := r.minutes()
			end, b := d+n, a+long
			if b >= 24*60 {
				end, b = end+1, b-24*60
			}
			rows = append(rows, timeSpan{r.Do, r.Mbps, clockShows(y, mo, d+n, a, l, false).UTC(), clockShows(y, mo, end, b, l, true).UTC()})
		}
	}
	sort.SliceStable(rows, func(a, b int) bool { return rows[a].from.Before(rows[b].from) })
	add := func(s timeSpan) {
		if n := len(out); n > 0 && out[n-1].do == s.do && out[n-1].mbps == s.mbps {
			out[n-1].until = s.until
		} else {
			out = append(out, s)
		}
	}
	var at time.Time
	for _, r := range rows {
		if r.from.After(at) {
			add(timeSpan{h.Rest, h.Mbps, at, r.from})
			at = r.from
		}
		if r.until.After(at) { // not one that a night without such an hour leaves out, or that the row before it still covers
			add(timeSpan{r.do, r.mbps, at, r.until})
			at = r.until
		}
	}
	add(timeSpan{do: h.Rest, mbps: h.Mbps, from: at})
	return out
}

// at says what holds at t, and since when and until when nothing else does. m.mu held.
func (h *Times) at(t time.Time) timeSpan {
	const day = 24 * time.Hour
	if h.line == nil || t.Before(h.lineAt.Add(-(lineBefore-8)*day)) || t.After(h.lineAt.Add((lineAfter-8)*day)) {
		h.line, h.lineAt = h.lineAround(t), t
	}
	return h.line[sort.Search(len(h.line)-1, func(i int) bool { return t.Before(h.line[i].until) })]
}

// kept is t, or h where t says the same: it was set when h was.
func (h *Times) kept(t *Times) *Times {
	if h != nil && t != nil && h.Words() == t.Words() {
		return h
	}
	return t
}

// simple: it is one word for all times.
func (h *Times) simple() bool { return h == nil || len(h.Rows) == 0 }

// speedWords says what holds, for the record.
func speedWords(do string, mbps int) string {
	switch do {
	case doFull:
		return "full speed"
	case doLimit:
		return fmt.Sprintf("at most %d Mbit/s", mbps)
	case doNone:
		return "no copies"
	}
	return "automatic"
}

// Words is the whole setting in one line, for the record and the command line.
func (h *Times) Words() string {
	if h == nil {
		return "nothing of its own"
	}
	if len(h.Rows) == 0 {
		return speedWords(h.Rest, h.Mbps)
	}
	var s []string
	for i := range h.Rows {
		r := &h.Rows[i]
		s = append(s, fmt.Sprintf("%s %s-%s %s", daysWords(r.Days), r.From, r.To, speedWords(r.Do, r.Mbps)))
	}
	return strings.Join(s, ", ") + ", the rest of the time " + speedWords(h.Rest, h.Mbps) + " (" + h.Zone + ")"
}

// daysWords: "every day", "mon-fri", "mon-wed, sat". days: in the order of the week.
func daysWords(days []string) string {
	if len(days) == 0 {
		return "every day"
	}
	no := func(day string) int {
		for i, d := range weekDays {
			if d == day {
				return (i + 6) % 7 // monday first
			}
		}
		return 0
	}
	var s []string
	for i := 0; i < len(days); {
		k := i
		for k+1 < len(days) && no(days[k+1]) == no(days[k])+1 {
			k++
		}
		switch {
		case k == i:
			s = append(s, days[i])
		case k == i+1:
			s = append(s, days[i], days[k])
		default:
			s = append(s, days[i]+"-"+days[k])
		}
		i = k + 1
	}
	return strings.Join(s, ", ")
}
