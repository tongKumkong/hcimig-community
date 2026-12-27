package manager

// The time zone of names the manager makes (docs/api-reference.md, "Time zone of
// job names"). The manager VM's clock runs in UTC, which is not the time
// the people see: a job made at 02:20 local time was called ..._1920.
// One rule: the manager names jobs, in the zone set in Settings
// (time_zone); without one, in the zone of whoever asks (the console and
// the CLI send theirs as X-Hcimig-TZ); without that, in UTC.

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	_ "time/tzdata" // the manager VM may have no zone database
	"unicode/utf8"
)

// zoneOf reads an IANA name ("Asia/Bangkok") or an offset ("+07:00",
// "-0330"); nil when it is neither.
func zoneOf(s string) *time.Location {
	s = strings.TrimSpace(s)
	if s == "" || s == "Local" {
		return nil
	}
	if s[0] == '+' || s[0] == '-' {
		d := strings.ReplaceAll(s[1:], ":", "")
		for _, c := range d {
			if c < '0' || c > '9' {
				return nil
			}
		}
		var h, mm int
		switch len(d) {
		case 1, 2:
			h, _ = strconv.Atoi(d)
		case 4:
			h, _ = strconv.Atoi(d[:2])
			mm, _ = strconv.Atoi(d[2:])
		default:
			return nil
		}
		if h > 14 || mm > 59 {
			return nil
		}
		off := h*3600 + mm*60
		if s[0] == '-' {
			off = -off
		}
		return time.FixedZone("UTC"+s, off)
	}
	l, err := time.LoadLocation(s)
	if err != nil {
		return nil
	}
	return l
}

// reqZone: the zone the request says (X-Hcimig-TZ).
func reqZone(r *http.Request) *time.Location {
	if r == nil {
		return nil
	}
	return zoneOf(r.Header.Get("X-Hcimig-TZ"))
}

// nameZone: the zone names are made in. m.mu held.
func (m *Manager) nameZone(asked *time.Location) *time.Location {
	if l := zoneOf(m.Options.TimeZone); l != nil {
		return l
	}
	if asked != nil {
		return asked
	}
	return time.UTC
}

// The zone of the times people read in what the manager writes (job logs,
// details such as "trying again at 15:04", trail.txt and steps.txt): the
// zone set in Settings, otherwise UTC, and always said next to the time.
// The console shows times in the browser's zone and says so; the CLI in its
// computer's zone. (A package value: the manager writes these lines in many
// places that do not hold the Manager.)
var shownZone atomic.Value // *time.Location

// showZone: the zone of written times.
func showZone() *time.Location {
	if l, ok := shownZone.Load().(*time.Location); ok && l != nil {
		return l
	}
	return time.UTC
}

// setShownZone follows Settings (time_zone). m.mu held.
func (m *Manager) setShownZone() {
	l := zoneOf(m.Options.TimeZone)
	if l == nil {
		l = time.UTC
	}
	shownZone.Store(l)
}

// ZoneLabel names a zone for people: "UTC", "UTC+07:00", "Asia/Bangkok
// (UTC+07:00)".
func ZoneLabel(l *time.Location, at time.Time) string {
	s := zoneOffset(l, at)
	if n := l.String(); n != "UTC" && n != "Local" && !strings.HasPrefix(n, "UTC") && n != "" {
		s = n + " (" + s + ")"
	}
	return s
}

// zoneOffset: "UTC", "UTC+07:00".
func zoneOffset(l *time.Location, at time.Time) string {
	_, off := at.In(l).Zone()
	if off == 0 {
		return "UTC"
	}
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	return fmt.Sprintf("UTC%c%02d:%02d", sign, off/3600, off%3600/60)
}

// clockAt: "15:04 UTC+07:00", for details that name a time today.
func clockAt(t time.Time) string {
	l := showZone()
	return t.In(l).Format("15:04") + " " + ZoneLabel(l, t)
}

// stamp: the time of a job log line, with the date and the offset.
func stamp(t time.Time) string {
	return t.In(showZone()).Format("2006-01-02 15:04:05 -07:00")
}

// recordTime: a time hcimig wrote into a line (one rule: what is stored
// keeps UTC, a record; every view writes it in its viewer's zone with
// LocalTimes). The forms the code writes:
//
//	clockAt               "21:07 UTC", "04:07 UTC+07:00"
//	clockAtMS             "21:07:22.4 UTC"
//	"15:04:05 MST" (UTC)  "21:07:22 UTC"
//	"2006-01-02 15:04 MST", checkTime (UTC)
//	                      "2026-12-10 21:09 UTC", "2026-12-10 21:09:05 UTC"
//	decisions, choices    "2026-12-10 21:09:05Z", "2026-12-10 21:15Z"
//	RFC 3339              "2026-12-10T21:09:05Z", "2026-12-11T04:09:05+07:00"
//	"... MST" not in UTC  "2026-12-11 04:09 +07", "2026-12-11 04:09 +0530"
//
// A zone written by its name (Settings: "Asia/Bangkok (UTC+07:00)") is left
// as it is; so is a time with fractions of a second other than tenths (a
// platform's or a guest's own time stamp).
var recordTime = regexp.MustCompile(`\b(?:(\d{4}-\d{2}-\d{2} )?(\d{2}):(\d{2})(:\d{2}(?:\.\d)?)? UTC(?:([+-])(\d{2}):(\d{2}))?|(\d{4}-\d{2}-\d{2})[ T](\d{2}):(\d{2})(:\d{2})?(?:Z| ?([+-])(\d{2}):?(\d{2})?))\b`)

// LocalTimes writes the times in a line hcimig wrote (in UTC, or as an
// offset from it) in zone z instead: the zone of the view that shows the
// line (the lab, releases 141 and 142: "paused since 21:07 UTC", "decided:
// 2026-12-11 00:32:22Z" in views whose every other time was local). A time
// without a date is taken as the one nearest to ref. Each keeps its
// precision and says its zone. Text in quotes ("…", “…”) is a message
// quoted from a guest or a platform and is left as it is.
func LocalTimes(s string, z *time.Location, ref time.Time) string {
	if z == nil || !strings.ContainsAny(s, ":") {
		return s
	}
	var b strings.Builder
	out := 0 // s[out:] not written yet
	quote := rune(0)
	for i, r := range s {
		switch {
		case quote == 0 && (r == '"' || r == '“'):
			b.WriteString(localTimesIn(s[out:i], z, ref))
			out, quote = i, r
		case quote == '"' && r == '"', quote == '“' && r == '”':
			b.WriteString(s[out : i+utf8.RuneLen(r)])
			out, quote = i+utf8.RuneLen(r), 0
		}
	}
	if quote != 0 {
		b.WriteString(s[out:]) // an open quote runs to the end
	} else {
		b.WriteString(localTimesIn(s[out:], z, ref))
	}
	return b.String()
}

func localTimesIn(s string, z *time.Location, ref time.Time) string {
	if s == "" {
		return s
	}
	return recordTime.ReplaceAllStringFunc(s, func(m string) string {
		p := recordTime.FindStringSubmatch(m)
		date, hh, mm, secs, sign, oh, om := p[1], p[2], p[3], p[4], p[5], p[6], p[7]
		if p[8] != "" {
			date, hh, mm, secs, sign, oh, om = p[8], p[9], p[10], p[11], p[12], p[13], p[14]
		}
		off := 0
		if sign != "" {
			h, _ := strconv.Atoi(oh)
			mi, _ := strconv.Atoi(om)
			off = h*3600 + mi*60
			if sign == "-" {
				off = -off
			}
		}
		from := time.FixedZone("", off)
		h, _ := strconv.Atoi(hh)
		mi, _ := strconv.Atoi(mm)
		sec, tenth := 0, -1
		if secs != "" {
			sec, _ = strconv.Atoi(secs[1:3])
			if len(secs) > 3 {
				tenth, _ = strconv.Atoi(secs[4:])
			}
		}
		var t time.Time
		if date != "" {
			d, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(date), from)
			if err != nil {
				return m
			}
			t = d.Add(time.Duration(h)*time.Hour + time.Duration(mi)*time.Minute + time.Duration(sec)*time.Second)
		} else {
			r := ref.In(from)
			t = time.Date(r.Year(), r.Month(), r.Day(), h, mi, sec, 0, from)
			switch {
			case t.Sub(ref) > 12*time.Hour:
				t = t.AddDate(0, 0, -1)
			case ref.Sub(t) > 12*time.Hour:
				t = t.AddDate(0, 0, 1)
			}
		}
		lt := t.In(z)
		form := "15:04"
		if date != "" {
			form = "2006-01-02 15:04"
		}
		out := lt.Format(form)
		if secs != "" {
			out += lt.Format(":05")
			if tenth >= 0 {
				out += fmt.Sprintf(".%d", tenth)
			}
		}
		return out + " " + ZoneLabel(z, lt)
	})
}
