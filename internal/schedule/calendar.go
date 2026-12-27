package schedule

import (
	"strconv"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

var calendarWords = map[string]string{"minutely": "*:*", "hourly": "*:00", "daily": "*-*-*", "weekly": "Mon", "monthly": "*-*-01", "quarterly": "*-01,04,07,10-01",
	"semiannually": "*-01,07-01", "semi-annually": "*-01,07-01", "yearly": "*-01-01", "annually": "*-01-01"}

// Calendar reads an OnCalendar= of a systemd timer: "Mon..Fri *-*-* 22:00:00".
func Calendar(s string) (t inventory.JobTimes, ok bool) {
	if w := calendarWords[strings.ToLower(strings.TrimSpace(s))]; w != "" {
		s = w
	}
	f := strings.Fields(s)
	if n := len(f); n > 1 && (strings.EqualFold(f[n-1], "UTC") || strings.Contains(f[n-1], "/") && f[n-1][0] >= 'A') {
		if _, err := time.LoadLocation(f[n-1]); err != nil {
			return t, false
		}
		t.Zone, f = f[n-1], f[:n-1]
	}
	if len(f) > 0 && f[0][0] >= 'A' {
		if t.Days = calendarDays(strings.TrimSuffix(f[0], ",")); t.Days == nil {
			return t, false
		}
		f = f[1:]
	}
	if len(f) > 0 && !strings.Contains(f[0], ":") {
		if !calendarDate(&t, f[0]) {
			return t, false
		}
		f = f[1:]
	}
	hours, mins := []int{0}, []int{0}
	if len(f) > 1 {
		return t, false
	}
	if len(f) == 1 {
		p := strings.Split(f[0], ":")
		var ok1, ok2 bool
		if len(p) < 2 || len(p) > 3 {
			return t, false
		}
		hours, ok1 = calendarField(p[0], 0, 23)
		if mins, ok2 = calendarField(p[1], 0, 59); !ok1 || !ok2 {
			return t, false
		}
	}
	for _, h := range hours {
		for _, m := range mins {
			t.At = append(t.At, h*60+m)
		}
	}
	t.Many()
	return t, true
}

func calendarDays(s string) (out []string) {
	for _, p := range strings.Split(s, ",") {
		from, to, isSpan := strings.Cut(strings.Replace(p, "-", "..", 1), "..")
		if !isSpan {
			to = from
		}
		a, b := indexOf(days, inventory.Weekday(from)), indexOf(days, inventory.Weekday(to))
		if a < 0 || b < 0 {
			return nil
		}
		for i := a; ; i = (i + 1) % 7 {
			out = append(out, days[i])
			if i == b {
				break
			}
		}
	}
	return out
}

func indexOf(l []string, s string) int {
	for i, x := range l {
		if x == s {
			return i
		}
	}
	return -1
}

// calendarDate: "2026-*-01", "*-01,07-01", "10-05"; "*-*~02": the last day but one.
func calendarDate(t *inventory.JobTimes, s string) bool {
	i := strings.LastIndexAny(s, "-~")
	if i < 1 {
		return false
	}
	year, month, isBoth := strings.Cut(s[:i], "-")
	if !isBoth {
		year, month = "*", year
	}
	var ok1, ok2, ok3 bool
	if t.Years, ok1 = calendarField(year, 1970, 0); !ok1 {
		return false
	}
	if t.Months, ok2 = calendarField(month, 1, 12); !ok2 {
		return false
	}
	if t.Dates, ok3 = calendarField(s[i+1:], 1, 31); !ok3 {
		return false
	}
	if len(t.Months) == 12 {
		t.Months = nil
	}
	if s[i] == '~' {
		for k, d := range t.Dates {
			t.Dates[k] = -d
		}
		if strings.Contains(s[i:], "/") { // "~07/1": from the seventh last on to the last
			from, step := 0, 1
			a, b, _ := strings.Cut(s[i+1:], "/")
			from, _ = strconv.Atoi(a)
			step, _ = strconv.Atoi(b)
			t.Dates = nil
			for d := from; d > 0; d -= step {
				t.Dates = append(t.Dates, -d)
			}
		}
	} else if len(t.Dates) == 31 {
		t.Dates = nil
	}
	return true
}

// calendarField: the values that a part names, from lo to hi; hi 0: a year, of which "*" names none.
func calendarField(s string, lo, hi int) (out []int, ok bool) {
	value := func(s string) (int, bool) {
		n, err := strconv.Atoi(s)
		if hi == 0 && n >= 0 && n < 100 { // "26"
			n += 2000
		}
		return n, err == nil && n >= lo && (hi == 0 || n <= hi)
	}
	for _, p := range strings.Split(s, ",") {
		span, by, stepped := strings.Cut(p, "/")
		if span == "*" {
			if hi == 0 {
				return nil, true
			}
			span = strconv.Itoa(lo)
			if !stepped {
				by, stepped = "1", true
			}
		}
		a, b, isSpan := strings.Cut(span, "..")
		from, ok := value(a)
		if !ok {
			return nil, false
		}
		to, step := from, 1
		if stepped {
			if to = hi; hi == 0 {
				to = from + 100
			}
			if step, ok = positive(by); !ok {
				return nil, false
			}
		}
		if isSpan {
			if to, ok = value(b); !ok || to < from {
				return nil, false
			}
		}
		for v := from; v <= to; v += step {
			out = append(out, v)
		}
	}
	return out, true
}

func positive(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSuffix(s, ".0"))
	return n, err == nil && n > 0
}

// Timer reads the text of a timer's unit file, and of the files that change it, one after the other.
// unit: what it starts, "" where it says nothing of that.
func Timer(text string) (ts []inventory.JobTimes, catchesUp bool, unit string) {
	in := false
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			in = l == "[Timer]"
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if k, v = strings.TrimSpace(k), strings.TrimSpace(v); !in || !ok || strings.HasPrefix(k, "#") || strings.HasPrefix(k, ";") {
			continue
		}
		switch k {
		case "OnCalendar":
			if v == "" { // what stood before does not count any more
				ts = nil
			} else if t, ok := Calendar(v); ok {
				ts = append(ts, t)
			}
		case "Persistent":
			catchesUp = strings.EqualFold(v, "true") || strings.EqualFold(v, "yes") || strings.EqualFold(v, "on") || v == "1"
		case "Unit":
			unit = v
		}
	}
	return ts, catchesUp, unit
}
