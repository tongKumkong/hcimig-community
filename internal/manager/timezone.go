package manager

// The time zone of names the manager makes (docs/api.md, "Time zone of
// job names"). The manager VM's clock runs in UTC, which is not the time
// the people see: a job made at 02:20 local time was called ..._1920.
// One rule: the manager names jobs, in the zone set in Settings
// (time_zone); without one, in the zone of whoever asks (the console and
// the CLI send theirs as X-Hcimig-TZ); without that, in UTC.

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	_ "time/tzdata" // the manager VM may have no zone database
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
	_, off := at.In(l).Zone()
	s := "UTC"
	if off != 0 {
		sign := '+'
		if off < 0 {
			sign, off = '-', -off
		}
		s = fmt.Sprintf("UTC%c%02d:%02d", sign, off/3600, off%3600/60)
	}
	if n := l.String(); n != "UTC" && n != "Local" && !strings.HasPrefix(n, "UTC") && n != "" {
		s = n + " (" + s + ")"
	}
	return s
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
