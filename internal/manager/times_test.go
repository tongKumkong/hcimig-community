package manager

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// say makes a setting of a short text: "auto; mon-fri 08:00-18:00 limit 50; 22:00-04:00 none".
func say(text string) *Times {
	h := &Times{}
	for i, p := range strings.Split(text, ";") {
		f := strings.Fields(p)
		row := TimeRow{}
		if i > 0 {
			if !strings.Contains(f[0], ":") {
				for _, d := range strings.Split(f[0], ",") {
					a, b, several := strings.Cut(d, "-")
					row.Days = append(row.Days, a)
					for k := 0; several && a != b && k < 7; k++ {
						a = weekDays[(dayNo(a)+1)%7]
						row.Days = append(row.Days, a)
					}
				}
				f = f[1:]
			}
			row.From, row.To, _ = strings.Cut(f[0], "-")
			f = f[1:]
		}
		mbps := 0
		if len(f) > 1 {
			fmt.Sscan(f[1], &mbps)
		}
		if row.Do, row.Mbps = f[0], mbps; i == 0 {
			h.Rest, h.Mbps = f[0], mbps
		} else {
			h.Rows = append(h.Rows, row)
		}
	}
	return h
}

func dayNo(day string) int {
	for i, d := range weekDays {
		if d == day {
			return i
		}
	}
	return -1
}

// What is wrong with a setting is said, and what is right is kept in one form.
func TestTimesAreCheckedAndSaidBack(t *testing.T) {
	bkk := zoneOf("Asia/Bangkok")
	for _, c := range []struct {
		h    *Times
		want string // its words, or what is wrong with it
	}{
		{&Times{}, "automatic"},
		{say("full"), "full speed"},
		{say("limit 50"), "at most 50 Mbit/s"},
		{&Times{Rest: "limit", Mbps: 50, Zone: "Moon"}, "at most 50 Mbit/s"}, // no row: no clock
		{say("auto; mon-fri 8:00-18:00 limit 50"), "mon-fri 08:00-18:00 at most 50 Mbit/s, the rest of the time automatic (Asia/Bangkok)"},
		{say("none; 20:00-06:00 auto"), "every day 20:00-06:00 automatic, the rest of the time no copies (Asia/Bangkok)"},
		{say("none; sun,sat 00:00-24:00 full"), "sat, sun 00:00-24:00 full speed, the rest of the time no copies (Asia/Bangkok)"},
		{say("auto; mon-sun 22:00-04:00 none"), "every day 22:00-04:00 no copies, the rest of the time automatic (Asia/Bangkok)"},
		{say("auto; mon-wed,sat 22:00-22:00 none"), "mon-wed, sat 22:00-22:00 no copies, the rest of the time automatic (Asia/Bangkok)"},
		{&Times{Rows: []TimeRow{{Days: []string{"Monday", "FRI"}, From: "24:00", To: "6:30", Do: "none"}}, Zone: "+08:00"}, "mon, fri 00:00-06:30 no copies, the rest of the time automatic (+08:00)"},

		{say("none"), "this leaves no time for copies"},
		{say("none; 08:00-18:00 none"), "this leaves no time for copies"},
		{say("fast"), `rest: "fast": auto, full, limit or none`},
		{say("limit"), `rest: "limit" needs mbps`},
		{say("limit 100001"), `rest: "limit" needs mbps, the Mbit/s: a whole number from 1 to 100000`},
		{say("auto; 08:00-18:00 limit"), `row 1: "limit" needs mbps`},
		{say("auto; 08:00-18:00 none; 25:00-26:00 none"), `row 2: from: "25:00" is no time of the day: give it as 22:00`},
		{say("auto; 08:00- none"), `row 1: to: "" is no time of the day`},
		{say("auto; mo 08:00-18:00 none"), `row 1: days: "mo" is none of mon, tue`},
		{&Times{Rows: []TimeRow{{From: "08:00", To: "09:00", Do: "none"}}, Zone: "Moon"}, "zone: a zone name such as Asia/Bangkok"},
		{&Times{Rows: make([]TimeRow, 21)}, "rows: 21 of them; 20 are the most"},
		// Two rows for one minute.
		{say("auto; 08:00-18:00 none; mon 17:59-19:00 full"), "rows 1 and 2 both say something for mon 17:59"},
		{say("auto; mon 22:00-04:00 none; tue 03:00-05:00 full"), "rows 1 and 2 both say something for tue 03:00"},
		{say("auto; sat 22:00-04:00 none; sun 03:00-05:00 full"), "rows 1 and 2 both say something for sun 03:00"},
		{say("auto; mon 22:00-22:00 none; tue 12:00-13:00 full"), "rows 1 and 2 both say something for tue 12:00"},
		{say("auto; mon 22:00-04:00 none; mon 03:00-05:00 full"), "mon 22:00-04:00 no copies, mon 03:00-05:00 full speed, the rest of the time automatic (Asia/Bangkok)"},
		{say("auto; 08:00-18:00 none; 18:00-08:00 full"), "every day 08:00-18:00 no copies, every day 18:00-08:00 full speed, the rest of the time automatic (Asia/Bangkok)"},
	} {
		h, err := c.h.check(bkk, time.Now())
		got := fmt.Sprint(err)
		if err == nil {
			got = h.Words()
			again, err := h.check(time.UTC, time.Now())
			if err != nil || again.Words() != got || h.kept(again) != h {
				t.Errorf("%s is not taken as it is said back: %v", got, err)
			}
		}
		if err == nil && got != c.want || err != nil && !strings.HasPrefix(got, c.want) {
			t.Errorf("%+v:\n got %s\nwant %s", c.h, got, c.want)
		}
	}
}

// What holds at a moment, since when and until when: over midnight, for some days of the week,
// in a zone of its own, in the nights in which the clock is changed, and for ever.
func TestWhatTimesSayAtAMoment(t *testing.T) {
	office := "auto; mon-fri 08:00-18:00 limit 50"
	for _, c := range []struct {
		say, zone, at, want string
	}{
		{"limit 50", "", "2026-12-10T12:00:00Z", "limit 50 ever to ever"},
		{office, "Asia/Bangkok", "2026-12-10T08:00:00+07:00", "limit 50 10 08:00 to 10 18:00"}, // a Thursday
		{office, "Asia/Bangkok", "2026-12-10T07:59:59+07:00", "auto 09 18:00 to 10 08:00"},
		{office, "Asia/Bangkok", "2026-12-11T18:00:00+07:00", "auto 11 18:00 to 14 08:00"}, // over the weekend
		{office, "Asia/Bangkok", "2026-12-13T12:00:00+07:00", "auto 11 18:00 to 14 08:00"},
		{office, "America/New_York", "2026-12-10T12:59:00Z", "auto 09 18:00 to 10 08:00"},
		{office, "America/New_York", "2026-12-10T13:00:00Z", "limit 50 10 08:00 to 10 18:00"},
		{"none; sat,sun 00:00-24:00 auto", "UTC", "2026-12-12T00:00:00Z", "auto 12 00:00 to 14 00:00"}, // two rows' days without a gap
		{"none; sat,sun 00:00-24:00 auto", "UTC", "2026-12-14T00:00:00Z", "none 14 00:00 to 19 00:00"},
		{"auto; fri 22:00-06:00 none", "UTC", "2026-12-12T05:59:00Z", "none 11 22:00 to 12 06:00"}, // of Friday
		{"auto; fri 22:00-06:00 none", "UTC", "2026-12-11T05:59:00Z", "auto 05 06:00 to 11 22:00"},
		{"auto; 08:00-18:00 limit 50; 18:00-20:00 limit 50", "UTC", "2026-12-11T09:00:00Z", "limit 50 11 08:00 to 11 20:00"}, // the same twice
		{"auto; 08:00-18:00 limit 50; 18:00-20:00 limit 60", "UTC", "2026-12-11T09:00:00Z", "limit 50 11 08:00 to 11 18:00"},
		{"none; mon 12:00-12:00 auto", "UTC", "2026-12-15T11:59:00Z", "auto 14 12:00 to 15 12:00"}, // a whole day
		// The hour that is left out in spring, and the one that comes twice in autumn.
		{"auto; 22:00-04:00 none; 04:00-05:00 full", "Europe/Berlin", "2026-03-29T03:59:00+02:00", "none 28 22:00 to 29 04:00"},
		{"none; 02:00-03:00 full", "Europe/Berlin", "2026-03-29T03:00:00+02:00", "none 28 03:00 to 30 02:00"},
		{"none; 02:00-03:00 full", "Europe/Berlin", "2026-10-25T02:59:00+02:00", "full 25 02:00 to 25 03:00"},
		{"none; 02:00-03:00 full", "Europe/Berlin", "2026-10-25T02:01:00+01:00", "full 25 02:00 to 25 03:00"},
		// A manager that does not know the zone goes by UTC rather than by nothing.
		{"auto; 08:00-18:00 none", "Mars/Olympus", "2026-12-10T08:00:00Z", "none 10 08:00 to 10 18:00"},
	} {
		h := say(c.say)
		h.Zone = c.zone
		at, err := time.Parse(time.RFC3339, c.at)
		if err != nil {
			t.Fatal(err)
		}
		l := zoneOf(c.zone)
		if l == nil {
			l = time.UTC
		}
		clock := func(t time.Time) string {
			if t.IsZero() {
				return "ever"
			}
			return t.In(l).Format("02 15:04")
		}
		s := h.at(at)
		got := s.do
		if s.mbps > 0 {
			got += fmt.Sprint(" ", s.mbps)
		}
		if got += " " + clock(s.from) + " to " + clock(s.until); got != c.want {
			t.Errorf("%q (%s) at %s: %s, want %s", c.say, c.zone, c.at, got, c.want)
		}
	}
}

// One look at a time goes for all others: what is remembered of it is the same as a new look,
// also when the clock is set back, and years later.
func TestTimesAreRememberedAsTheyAre(t *testing.T) {
	h := say("limit 100; mon-fri 08:00-18:00 limit 50; 22:00-04:00 none; sat 10:00-12:00 full")
	h.Zone = "Europe/Berlin"
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 3000; i++ {
		if i == 1500 {
			at = at.AddDate(-3, 0, 0)
		}
		at = at.Add(7*time.Hour + 13*time.Minute)
		fresh := *h
		fresh.line = nil
		if a, b := h.at(at), fresh.at(at); a != b {
			t.Fatalf("%s: %v, want %v", at, a, b)
		}
		if s := h.at(at); s.from.After(at) || !s.until.After(at) {
			t.Fatalf("%s is not in %v", at, s)
		}
	}
}

// Who says what for a copy: nobody may say "no copies", the lower limit of a machine and its
// wave, all limits of its source, its destination and of everything, and whether it gives
// way as the nearest one says that says it.
func TestWhatAllTogetherSayForACopy(t *testing.T) {
	const full, auto, none, l10, l50, l80 = "full", "auto", "none; 23:00-24:00 auto", "limit 10", "limit 50", "limit 80"
	const noneL10 = "none; 23:00-24:00 limit 10"
	for _, c := range []struct {
		machine, wave, source, dest, all string
		want                             string
	}{
		{"", "", "", "", "", "auto"},
		{"", "", "", "", full, "full (all copies)"},
		{"", "", auto, "", full, "auto (vc-a)"},
		{"", "", auto, full, "", "auto (vc-a)"},
		{full, "", auto, "", "", "full (this machine)"},
		{auto, full, "", "", "", "auto (this machine)"},
		{"", full, auto, "", "", "full (wave W1)"},
		{l50, "", "", "", "", "auto, 50 (this machine)"},
		{l50, l10, "", "", "", "auto, 10 (wave W1)"},
		{l10, l50, "", "", "", "auto, 10 (this machine)"},
		{l50, "", full, "", "", "full (vc-a), 50 (this machine)"},
		{"", "", l50, l80, l10, "auto, of vc-a 50, of destination d1 80, of all copies 10"},
		{l10, "", "", "", l80, "auto, 10 (this machine), of all copies 80"},
		{full, "", l50, "", "", "full (this machine), of vc-a 50"},
		// What runs at a time without copies all the same: by who says so, the limit from before.
		{none, "", "", "", "", "auto (this machine), none (this machine)"},
		{none, "", "", "", full, "auto (this machine), none (this machine)"},
		{full, "", "", "", none, "full (this machine), none (all copies)"},
		{"", "", none, l50, none, "auto (vc-a), none (vc-a and all copies), of destination d1 50"},
		{"", "", noneL10, l50, "", "auto, none (vc-a), of vc-a 10, of destination d1 50"},
		{noneL10, "", l50, "", "", "auto, none (this machine), 10 (this machine), of vc-a 50"},
	} {
		w := newPaceWorld(t)
		m := w.m
		m.mu.Lock()
		w.now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		j := w.job("db", "esx01")
		j.Wave, j.Destination, j.Origin = "W1", "d1", &Origin{Connection: "vc-a"}
		m.Waves = map[string]*Wave{"W1": {Name: "W1"}}
		m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere"}
		m.Dests["d1"] = &Destination{Name: "d1", Driver: "manual"}
		parsed := func(s string) *Times {
			if s == "" {
				return nil
			}
			return say(s)
		}
		if h := parsed(c.machine); h != nil {
			h, err := h.check(time.UTC, w.now)
			if err != nil {
				t.Fatal(err)
			}
			j.setTimes(h)
		}
		w.set(timesWave, "W1", parsed(c.wave))
		w.set(timesSource, "vc-a", parsed(c.source))
		w.set(timesDest, "d1", parsed(c.dest))
		w.set(timesAll, "", parsed(c.all))
		ct := m.timesAt(j, w.now)
		got := map[bool]string{true: "full", false: "auto"}[ct.full]
		if ct.fullBy.Kind != "" {
			got += " (" + ct.fullBy.whose() + ")"
		}
		if len(ct.none) > 0 {
			got += ", none (" + whoSays(ct.none) + ")"
		}
		if ct.mbps > 0 {
			got += fmt.Sprintf(", %d (%s)", ct.mbps, ct.mbpsBy.whose())
		}
		for _, x := range ct.totals {
			got += fmt.Sprintf(", of %s %d", x.whose(), x.mbps)
		}
		if got != c.want {
			t.Errorf("machine %q, wave %q, source %q, destination %q, all %q:\n got %s\nwant %s", c.machine, c.wave, c.source, c.dest, c.all, got, c.want)
		}
		m.mu.Unlock()
	}
}

// Machines with an agent have no connection: the place that they report from stands for their
// source. One that is read through a connection or by a collector is not one of them.
func TestTheTimesOfThePlaceThatAgentsReportFrom(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere"}
	w.set(timesSite, "203.0.113.0", say("limit 20"))
	for i, c := range []struct {
		name string
		n    Node
		conn string
		want bool
	}{
		{"an agent there", Node{Remote: "203.0.113.9:5000"}, "", true},
		{"an agent elsewhere", Node{Remote: "198.51.100.9:5000"}, "", false},
		{"through a connection", Node{Remote: "203.0.113.9:5000", Conn: "vc-a"}, "vc-a", false},
		{"by a collector there", Node{Remote: "203.0.113.9:5000", Via: "branch"}, "", false},
	} {
		j := w.job(fmt.Sprint("m", i), "esx01")
		n := m.Nodes[j.SourceNode]
		n.Remote, n.Conn, n.Via, j.Origin = c.n.Remote, c.n.Conn, c.n.Via, &Origin{Connection: c.conn}
		ct := m.timesAt(j, w.now)
		if got := len(ct.totals) == 1 && ct.totals[0].mbps == 20; got != c.want || m.isOf(j, timesBy{Kind: timesSite, Name: "203.0.113.0"}) != got {
			t.Errorf("%s: %+v", c.name, ct)
		}
	}
}

// A final copy keeps to what is said for its machine or its wave for all times, to the lower of
// the two. No time of the day slows it, and no limit that others share.
func TestTheLimitOfAFinalCopy(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere"}
	m.Waves = map[string]*Wave{"W1": {Name: "W1"}}
	j := w.job("db", "esx01")
	j.Origin, j.Wave = &Origin{Connection: "vc-a"}, "W1"
	for _, c := range []struct {
		machine, wave, source string
		want                  int
	}{
		{"auto", "auto", "limit 40", 0},
		{"limit 40", "auto", "auto", 40},
		{"limit 40", "limit 30", "auto", 30},
		{"limit 30", "limit 40", "limit 5", 30},
		{"limit 40; 08:00-18:00 limit 10", "auto", "auto", 0},
		{"limit 40; 08:00-18:00 limit 10", "limit 60", "auto", 60},
		{"full", "limit 40; 22:00-04:00 none", "auto", 0},
	} {
		j.setTimes(say(c.machine))
		w.set(timesWave, "W1", say(c.wave))
		w.set(timesSource, "vc-a", say(c.source))
		if got := m.limitFor(j); got != c.want {
			t.Errorf("machine %q, wave %q, source %q: %d", c.machine, c.wave, c.source, got)
		}
	}
}

// The limit and the priority that a machine and a wave had before are the same thing as the time
// that no row names, whoever changes it.
func TestTimesAndTheSettingsThatWereThereBefore(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("db", "esx01")
	is := func(step, times string, limit int, prio string) {
		t.Helper()
		if got := j.times().Words(); got != times || j.LimitMbps != limit || copyPriority(j) != prio {
			t.Errorf("%s: %s, %d, %s; want %s, %d, %s", step, got, j.LimitMbps, copyPriority(j), times, limit, prio)
		}
	}
	set := func(arg string) {
		t.Helper()
		if err := m.setSettings(j, settingsBy(arg, "anna", zoneOf("Asia/Bangkok"))); err != nil {
			t.Fatal(arg, err)
		}
	}
	is("at first", "nothing of its own", 0, "low")
	set(`{"limit_mbps": 200}`)
	is("a limit", "at most 200 Mbit/s", 200, "low")
	set(`{"times": {"rest": "auto", "rows": [{"from": "8:00", "to": "18:00", "do": "limit", "mbps": 50}]}}`)
	const day = "every day 08:00-18:00 at most 50 Mbit/s, the rest of the time "
	is("by time", day+"automatic (Asia/Bangkok)", 0, "low")
	set(`{"limit_mbps": 100}`)
	is("a limit from an older client", day+"at most 100 Mbit/s (Asia/Bangkok)", 100, "low")
	set(`{"limit_mbps": 0}`)
	is("no limit from there", day+"automatic (Asia/Bangkok)", 0, "low")
	set(`{"copy_priority": "normal"}`)
	is("a priority from there", day+"full speed (Asia/Bangkok)", 0, "normal")
	set(`{"copy_priority": "low"}`)
	is("and back", day+"automatic (Asia/Bangkok)", 0, "low")
	set(`{"times": {"rest": "full"}}`)
	is("full speed", "full speed", 0, "normal")
	set(`{"limit_mbps": 30}`) // both, as it could be before
	if ct := m.timesAt(j, w.now); !ct.full || ct.mbps != 30 {
		t.Errorf("a limit and normal priority: %+v", ct)
	}
	set(`{"times": {"rest": "auto"}}`)
	is("automatic, and nothing of others", "automatic", 0, "low")
	set(`{"times": null}`)
	is("nothing", "nothing of its own", 0, "low")
	if j.Times != nil || len(j.Params) != 0 {
		t.Errorf("%+v %v", j.Times, j.Params)
	}
	n := len(j.Log)
	set(`{"times": null}`)
	set(`{"limit_mbps": 0}`)
	if len(j.Log) != n {
		t.Errorf("nothing changed: %v", j.Log[n:])
	}
	for arg, want := range map[string]string{
		`{"times": {"rest": "auto"}, "limit_mbps": 5}`:          "times: it says the limit and the priority too",
		`{"times": {"rest": "auto"}, "copy_priority": "low"}`:   "times: it says the limit and the priority too",
		`{"times": {"rest": "none"}}`:                           "times: this leaves no time for copies",
		`{"times": 5}`:                                          "times: json",
		`{"first_copy_at": "tonight"}`:                          "first_copy_at: a time such as",
		`{"times": {"rest": "auto"}, "no_such": 1}`:             `settings: "no_such" cannot be changed here`,
		`{"times": {"rest": "limit", "mbps": 5}, "path": "up"}`: "path: auto, direct or relay",
	} {
		if err := m.setSettings(j, arg); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v", arg, err)
		}
	}
	is("after what was refused", "nothing of its own", 0, "low")
	j.Passes = []Pass{{}}
	if err := m.setSettings(j, `{"first_copy_at": "2030-01-01T00:00:00Z"}`); err == nil || err.Error() != "first_copy_at: its first copy has begun already" {
		t.Error(err)
	}
}

// timesPost is a call of /api/... with a body, by somebody whose clock is that of tz.
func timesPost(t *testing.T, m *Manager, url, method, body, tz string) (int, map[string]interface{}) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	req.Header.Set("X-Hcimig", "1")
	if tz != "" {
		req.Header.Set("X-Hcimig-TZ", tz)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	out := map[string]interface{}{}
	json.NewDecoder(r.Body).Decode(&out)
	return r.StatusCode, out
}

// timesView is GET /api/times in one line.
func timesView(t *testing.T, m *Manager, srv *httptest.Server) string {
	t.Helper()
	_, b := apiDo(t, m, "GET", srv.URL+"/api/times", "")
	var out struct {
		Times []TimesOf
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, v := range out.Times {
		s = append(s, strings.TrimSpace(v.For+" "+v.Name)+": "+v.Times.Words())
	}
	return strings.Join(s, " | ")
}

// The settings of everything, a source, a place, a destination and a wave are set, shown and
// taken away with /api/times, stay when what they are for is changed, and go with it.
func TestTimesOfThoseWhoCanSayThem(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	m.mu.Lock()
	m.now = func() time.Time { return now }
	m.Conns["branch"] = &Connection{Name: "branch", Kind: "vsphere"}
	m.mu.Unlock()
	post := func(body, tz string) (int, map[string]interface{}) {
		t.Helper()
		return timesPost(t, m, srv.URL+"/api/times", "POST", body, tz)
	}
	for body, want := range map[string]string{
		`{"times":{"rest":"auto"}}`:                                                   "400 for: all, source, site, destination or wave",
		`{"for":"machine","name":"x","times":null}`:                                   "400 for: all, source, site, destination or wave (a machine has its own in its settings)",
		`{"for":"all","name":"x","times":null}`:                                       `400 name: nothing with "all"`,
		`{"for":"site","times":{"rest":"auto"}}`:                                      "400 name: the place that agents report from",
		`{"for":"source","name":"nobody","times":null}`:                               `404 there is no connection named "nobody"`,
		`{"for":"destination","name":"nobody","times":null}`:                          `404 there is no destination named "nobody"`,
		`{"for":"wave","name":"nobody","times":null}`:                                 `404 there is no wave named "nobody"`,
		`{"for":"all","times":{"rest":"none"}}`:                                       "400 this leaves no time for copies. To keep copies back until you want them, pause the machines",
		`{"for":"all","times":{"rest":"auto","rows":[{"from":"8","to":"9:00"}]}}`:     `400 row 1: from: "8" is no time of the day`,
		`{"for":"all","times":{"rest":"auto","rows":[{"from":"22:00","to":"04:00","x`: "400 unexpected EOF",
	} {
		code, out := post(body, "")
		if got := fmt.Sprint(code, " ", out["error"]); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %s", body, got)
		}
	}
	if v := timesView(t, m, srv); v != "" {
		t.Errorf("none are set by default: %s", v)
	}
	if code, _ := apiDo(t, m, "POST", srv.URL+"/api/waves", `{"name":"W1","limit_mbps":80}`); code != 200 {
		t.Fatal(code)
	}
	if code, _ := apiDo(t, m, "POST", srv.URL+"/api/destinations", `{"name":"site-b","driver":"manual","times":{"rest":"full"}}`); code != 200 {
		t.Fatal(code)
	}
	const night, office = `{"rest":"auto","rows":[{"from":"22:00","to":"4:00","do":"none"}]}`, `{"rest":"auto","rows":[{"days":["mon","tue","wed","thu","fri"],"from":"08:00","to":"18:00","do":"limit","mbps":50}],"zone":"+08:00"}`
	post(`{"for":"all","times":`+night+`}`, "Asia/Bangkok")
	post(`{"for":"site","name":"203.0.113.0","times":{"rest":"limit","mbps":20}}`, "")
	post(`{"for":"destination","name":"site-b","times":{"rest":"limit","mbps":500}}`, "")
	code, out := post(`{"for":"source","name":"branch","times":`+office+`}`, "Asia/Bangkok")
	if code != 200 || out["zone"] != "Asia/Bangkok" || len(out["times"].([]interface{})) != 5 {
		t.Errorf("%d %v", code, out)
	}
	const all = "all: every day 22:00-04:00 no copies, the rest of the time automatic (Asia/Bangkok) | source branch: mon-fri 08:00-18:00 at most 50 Mbit/s, the rest of the time automatic (+08:00) | " +
		"site 203.0.113.0: at most 20 Mbit/s | destination site-b: at most 500 Mbit/s | wave W1: at most 80 Mbit/s"
	if v := timesView(t, m, srv); v != all {
		t.Errorf("\n got %s\nwant %s", v, all)
	}
	row := out["times"].([]interface{})[0].(map[string]interface{})
	if row["now"] != "auto" || row["until"] != "2026-12-10T15:00:00Z" { // 22:00 in Bangkok
		t.Errorf("what holds now: %v", row)
	}

	// Changed in another way, each keeps its times: a destination that is saved again, a connection
	// that is signed in again, a wave by a client that knows only its limit.
	m.mu.Lock()
	set := m.Options.Times.Set
	m.mu.Unlock()
	now = now.Add(time.Hour)
	post(`{"for":"all","times":`+strings.Replace(night, "4:00", "04:00", 1)+`}`, "Asia/Bangkok") // the same
	apiDo(t, m, "POST", srv.URL+"/api/destinations", `{"name":"site-b","driver":"manual","params":{"note":"x"}}`)
	m.addConnection(&Connection{Name: "branch", Kind: "vsphere", URL: "https://192.0.2.7"})
	post(`{"for":"wave","name":"W1","times":`+office+`}`, "")
	of := now
	now = now.Add(time.Hour)
	post(`{"for":"wave","name":"W1","times":`+office+`}`, "")
	m.mu.Lock()
	if set := m.Waves["W1"].Times.Set; !set.Equal(of) {
		t.Errorf("the same for the wave again: set at %s, was %s", set, of)
	}
	m.mu.Unlock()
	if code, _ := apiDo(t, m, "PUT", srv.URL+"/api/waves/W1", `{"interval_min":60,"limit_mbps":70}`); code != 200 {
		t.Error(code)
	}
	after := strings.Replace(all, "wave W1: at most 80 Mbit/s", "wave W1: mon-fri 08:00-18:00 at most 50 Mbit/s, the rest of the time at most 70 Mbit/s (+08:00)", 1)
	if v := timesView(t, m, srv); v != after {
		t.Errorf("\n got %s\nwant %s", v, after)
	}
	m.mu.Lock()
	if m.Options.Times.Set != set || m.Conns["branch"].URL == "" || m.Dests["site-b"].Params["note"] != "x" {
		t.Errorf("set at %s, was %s", m.Options.Times.Set, set)
	}
	m.mu.Unlock()
	// A client that knows them.
	for body, want := range map[string]string{
		`{"limit_mbps":70,"times":{"rest":"limit","mbps":60}}`: "limit_mbps (70) and times (at most 60 Mbit/s) do not say the same",
		`{"times":{"rest":"none"}}`:                            "times: this leaves no time for copies",
	} {
		if code, b := apiDo(t, m, "PUT", srv.URL+"/api/waves/W1", body); code != 400 || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %s", body, code, b)
		}
	}
	_, b := apiDo(t, m, "GET", srv.URL+"/api/waves/W1", "")
	var got struct{ Wave json.RawMessage }
	json.Unmarshal(b, &got)
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/waves/W1", string(got.Wave)); code != 200 || timesView(t, m, srv) != after {
		t.Errorf("sent back as it was shown: %d %s", code, b)
	}
	apiDo(t, m, "PUT", srv.URL+"/api/waves/W1", `{"times":null}`)
	apiDo(t, m, "POST", srv.URL+"/api/destinations/site-b/rename", `{"to":"site-c"}`)
	after = strings.Replace(all[:strings.Index(all, " | wave")], "site-b", "site-c", 1)
	if v := timesView(t, m, srv); v != after {
		t.Errorf("\n got %s\nwant %s", v, after)
	}

	// Taken away, and gone with what they were for.
	post(`{"for":"all","times":null}`, "")
	post(`{"for":"site","name":"203.0.113.0","times":null}`, "")
	apiDo(t, m, "DELETE", srv.URL+"/api/connections/branch", "")
	apiDo(t, m, "DELETE", srv.URL+"/api/destinations/site-c", "")
	m.mu.Lock()
	left := len(m.Options.SiteTimes)
	m.mu.Unlock()
	if v := timesView(t, m, srv); v != "" || left != 0 {
		t.Errorf("all are gone: %s, %d places", v, left)
	}
	_, b = apiDo(t, m, "GET", srv.URL+"/api/audit", "")
	if n := strings.Count(string(b), `"times.set"`); n < 7 || !strings.Contains(string(b), "source:branch") {
		t.Errorf("%d lines in the audit record: %s", n, b)
	}
	if code, _ := apiDo(t, m, "DELETE", srv.URL+"/api/times", ""); code != 405 {
		t.Error(code)
	}
}
