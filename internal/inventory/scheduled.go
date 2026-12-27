package inventory

import (
	"sort"
	"strings"
	"time"
)

// What a system starts by itself at certain times: the scheduled tasks of a Windows, the timers of
// systemd, cron tables. Only what somebody set up on this machine, not what belongs to the
// system itself (internal/schedule reads it). A cutover cuts into a job that runs just then.

// Scheduled is all of that, and the clock it goes by: its name ("Asia/Bangkok"), or how far it is
// from UTC now ("+07:00").
type Scheduled struct {
	Zone string         `json:"zone"`
	Jobs []ScheduledJob `json:"jobs,omitempty"`
}

// ScheduledJob is one of them. Of its command nothing is told but the name of its program: the rest
// can hold a password.
type ScheduledJob struct {
	Name  string     `json:"name"`
	Times []JobTimes `json:"times,omitempty"`
	// TookS: about how many seconds it took when it ran last; 0: the system does not say, or it
	// starts many times a day.
	TookS int64 `json:"took_s,omitempty"`
	// CatchesUp: when its time was missed, it starts later by itself.
	CatchesUp bool `json:"catches_up,omitempty"`
	// Elsewhere: this is a program that starts jobs of its own, at times that it keeps to itself.
	Elsewhere bool `json:"elsewhere,omitempty"`
}

// JobTimes: at these times of these days, by the clock of the machine.
type JobTimes struct {
	// At: minutes after midnight; from 1440 on they are of the next day. Often: it is started so
	// often that every time is one of its times; At is empty then.
	At    []int `json:"at,omitempty"`
	Often bool  `json:"often,omitempty"`
	// Days: "mon" to "sun"; Nth: only the first (1) to the fifth of them in a month, -1: the last.
	// Dates: days of the month, -1: the last one, -2: the one before it. Empty: all.
	Days   []string `json:"days,omitempty"`
	Nth    []int    `json:"nth,omitempty"`
	Dates  []int    `json:"dates,omitempty"`
	Either bool     `json:"either,omitempty"` // one of Days and Dates is enough (cron)
	Months []int    `json:"months,omitempty"`
	Years  []int    `json:"years,omitempty"`
	// EveryDays, EveryWeeks: only every so many, counted from From.
	EveryDays  int        `json:"every_days,omitempty"`
	EveryWeeks int        `json:"every_weeks,omitempty"`
	From       *time.Time `json:"from,omitempty"`
	Until      *time.Time `json:"until,omitempty"`
	Zone       string     `json:"zone,omitempty"` // the clock they go by, where it is not the machine's
}

const (
	// JobTimesMost: so many times a day; one that starts more often starts often.
	JobTimesMost  = 48
	scheduledMost = 60
)

var weekDays = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Weekday: "mon" for Monday, Mon or MON; "": it is none.
func Weekday(s string) string {
	if s = strings.ToLower(s); len(s) >= 3 {
		for i, d := range weekDays {
			if strings.HasPrefix(strings.ToLower(time.Weekday(i).String()), s) {
				return d
			}
		}
	}
	return ""
}

// Many puts the times of a day in order; of too many only that there are.
func (t *JobTimes) Many() {
	sort.Ints(t.At)
	n := 0
	for i, m := range t.At {
		if i == 0 || m != t.At[n-1] {
			t.At[n] = m
			n++
		}
	}
	if t.At = t.At[:n]; n > JobTimesMost {
		t.At, t.Often = nil, true
	}
}

// on: whether they are of the day that begins with d.
func (t *JobTimes) on(d time.Time) bool {
	y, m, date := d.Date()
	if len(t.Years) > 0 && !intIn(t.Years, y) || len(t.Months) > 0 && !intIn(t.Months, int(m)) {
		return false
	}
	left := time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day() - date // days of the month after this one
	dates := len(t.Dates) == 0 || intIn(t.Dates, date) || intIn(t.Dates, -1-left)
	days := len(t.Days) == 0
	for _, w := range t.Days {
		if w == weekDays[d.Weekday()] {
			days = len(t.Nth) == 0 || intIn(t.Nth, (date+6)/7) || left < 7 && intIn(t.Nth, -1)
		}
	}
	if t.Either && len(t.Days) > 0 && len(t.Dates) > 0 {
		if !days && !dates {
			return false
		}
	} else if !days || !dates {
		return false
	}
	if t.From == nil || t.EveryDays < 2 && t.EveryWeeks < 2 {
		return true
	}
	first := t.From.In(d.Location())
	fy, fm, fd := first.Date()
	n := int(time.Date(y, m, date, 0, 0, 0, 0, time.UTC).Sub(time.Date(fy, fm, fd, 0, 0, 0, 0, time.UTC)) / (24 * time.Hour))
	if t.EveryDays > 1 {
		return n%t.EveryDays == 0
	}
	return (n+int(first.Weekday()))/7%t.EveryWeeks == 0
}

// Between: when it starts from from on and before to, by the clock l, in order. One that starts often
// has no such times.
func (s *ScheduledJob) Between(from, to time.Time, l *time.Location) (out []time.Time) {
	for i := range s.Times {
		t, l := &s.Times[i], l
		if t.Zone != "" {
			var err error
			if l, err = time.LoadLocation(t.Zone); err != nil {
				continue
			}
		}
		y, m, d := from.In(l).Date()
		for k := -2; len(t.At) > 0; k++ { // (a time can be of the day after)
			day := time.Date(y, m, d+k, 0, 0, 0, 0, l)
			if !day.Before(to) {
				break
			}
			if !t.on(day) {
				continue
			}
			for _, min := range t.At {
				at := time.Date(y, m, d+k, 0, min, 0, 0, l)
				if !at.Before(from) && at.Before(to) && (t.From == nil || !at.Before(*t.From)) && (t.Until == nil || at.Before(*t.Until)) {
					out = append(out, at)
				}
			}
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Before(out[b]) })
	n := 0
	for i := range out {
		if i == 0 || !out[i].Equal(out[n-1]) {
			out[n] = out[i]
			n++
		}
	}
	return out[:n]
}

func intIn(l []int, n int) bool {
	for _, x := range l {
		if x == n {
			return true
		}
	}
	return false
}

// CleanScheduled: what a source or the look at its disks says of them, within bounds and in order.
// nil: nothing that can be used.
func CleanScheduled(in *Scheduled) *Scheduled {
	if in == nil || cleanName(in.Zone) == "" {
		return nil
	}
	out := &Scheduled{Zone: cleanName(in.Zone)}
	for _, s := range in.Jobs {
		if s.Name = trimName(s.Name); s.Name == "" || len(out.Jobs) >= scheduledMost {
			continue
		}
		var ts []JobTimes
		starts := 0 // on a day on which all of them are due
		for _, t := range s.Times {
			var at []int
			for _, m := range t.At {
				if m >= 0 && m < 2*24*60 {
					at = append(at, m)
				}
			}
			t.At = at
			if t.Many(); (t.Often || len(t.At) > 0) && len(ts) < 24 {
				ts, starts = append(ts, t), starts+len(t.At)
				if t.Often {
					starts += JobTimesMost + 1
				}
			}
		}
		if starts > JobTimesMost {
			ts = []JobTimes{{Often: true}}
		}
		if s.Times = ts; len(ts) == 0 && !s.Elsewhere {
			continue
		}
		s.TookS = roughly(s.TookS)
		if starts > 6 { // else it would be another number at each look
			s.TookS = 0
		}
		out.Jobs = append(out.Jobs, s)
	}
	sort.SliceStable(out.Jobs, func(a, b int) bool { return out.Jobs[a].Name < out.Jobs[b].Name })
	return out
}

// roughly: so many seconds, as somebody would say it.
func roughly(s int64) int64 {
	step := int64(60)
	switch {
	case s <= 0 || s > 7*24*3600:
		return 0
	case s > 2*3600:
		step = 1800
	case s > 1200:
		step = 300
	}
	return (s + step - 1) / step * step
}
