package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

func dayAt(at ...int) []inventory.JobTimes { return []inventory.JobTimes{{At: at}} }

func saidDue(d *DueJobs, l *time.Location) string {
	if d == nil {
		return "none"
	}
	var out []string
	for _, j := range d.Jobs {
		s := j.Name + " " + j.At.In(l).Format("Mon 15:04")
		if j.Machine != "" {
			s = j.Machine + ": " + s
		}
		if j.TookS > 0 {
			s += fmt.Sprintf(" (%d min)", j.TookS/60)
		}
		out = append(out, s)
	}
	if d.More > 0 {
		out = append(out, fmt.Sprint(d.More, " more"))
	}
	return strings.Join(out, ", ")
}

// Which jobs a cutover cuts into, and at which time none is due.
func TestTheJobsThatACutoverCutsInto(t *testing.T) {
	l := zoneOf("Asia/Bangkok")
	at := func(h, m int) time.Time { return time.Date(2026, 12, 22, h, m, 0, 0, l) } // a Tuesday
	shop := &dueOf{name: "shop", zone: l, long: 30 * time.Minute, jobs: []inventory.ScheduledJob{
		{Name: "day-end", Times: dayAt(22 * 60), TookS: 2400},
		{Name: "send-gl", Times: dayAt(23 * 60)},
		{Name: "sync", Times: []inventory.JobTimes{{Often: true}}},
		{Name: "stock", Times: dayAt(60, 180, 300, 420, 540, 660, 780, 900, 1020, 1140, 1260, 1380)}, // every two hours
		{Name: "SQL Server Agent", Elsewhere: true},
	}}
	bank := &dueOf{name: "bank", zone: time.UTC, long: 2 * time.Hour, jobs: []inventory.ScheduledJob{{Name: "swift", Times: dayAt(17 * 60)}, {Name: "a", Times: dayAt(16 * 60)}}} // midnight and eleven there
	for _, c := range []struct {
		ds   []*dueOf
		h, m int
		want string
	}{
		{[]*dueOf{shop}, 21, 29, "none"},
		{[]*dueOf{shop}, 21, 30, "none"}, // over just as it starts
		{[]*dueOf{shop}, 21, 31, "day-end Tue 22:00 (40 min)"},
		{[]*dueOf{shop}, 22, 0, "day-end Tue 22:00 (40 min)"},
		{[]*dueOf{shop}, 22, 35, "day-end Tue 22:00 (40 min), send-gl Tue 23:00"},
		{[]*dueOf{shop}, 22, 40, "send-gl Tue 23:00"},
		{[]*dueOf{shop}, 23, 59, "send-gl Tue 23:00"}, // nobody knows how long it takes
		{[]*dueOf{shop}, 24, 0, "none"},
		{[]*dueOf{{zone: l, long: 30 * time.Minute, jobs: []inventory.ScheduledJob{{Name: "evening", Times: dayAt(20*60, 22*60), TookS: 1200}}}}, 22, 10, "none"}, // the second of two that are near each other
		{[]*dueOf{{zone: l, long: 30 * time.Minute, jobs: []inventory.ScheduledJob{{Name: "evening", Times: dayAt(20*60, 22*60), TookS: 1200}}}}, 20, 10, "none"}, // the first
		{[]*dueOf{shop, bank}, 22, 35, "shop: day-end Tue 22:00 (40 min), bank: a Tue 23:00, shop: send-gl Tue 23:00, 1 more"},
	} {
		if got := saidDue(dueWithin(c.ds, at(c.h, c.m), at(c.h, c.m)).at(at(c.h, c.m)), l); got != c.want {
			t.Errorf("%02d:%02d: %s, want %s", c.h, c.m, got, c.want)
		}
	}

	least := func(a, b time.Time) *ChangeHours { return &ChangeHours{Least: &ChangeSpan{From: a, To: b}} }
	busy := func(c *ChangeHours) *ChangeHours { c.Busy = 1; return c }
	from, to := at(16, 7), at(16+24, 7)
	d := dueWithin([]*dueOf{shop}, from, to)
	for _, c := range []struct {
		what    string
		at      time.Time
		changes *ChangeHours
		to      time.Time
		want    string
	}{
		{"nothing is due and nothing known of the changes", at(20, 0), nil, to, ""},
		{"due: the next time without a job", at(22, 7), nil, to, "Wed 00:00"},
		{"among the quiet hours", at(20, 0), least(at(19, 0), at(23, 0)), to, ""},
		{"out of the quiet hours", at(18, 0), least(at(19, 0), at(23, 0)), to, "Tue 19:00"},
		{"out of them, and they begin with a job", at(18, 0), least(at(22, 0), at(27, 0)), to, "Wed 00:00"},
		{"among them, with a job", at(22, 7), least(at(20, 0), at(27, 0)), to, "Wed 00:00"},
		{"among them, with a job in all that is left of them", at(22, 7), least(at(20, 0), at(23, 0)), to, "Tue 21:30"},
		{"a job in all of them", at(22, 50), least(at(22, 0), at(23, 30)), to, "Wed 00:00"},
		{"a job in all of them, and none at the time itself", at(18, 0), least(at(22, 0), at(23, 30)), to, ""},
		{"a window that is over before: an earlier time", at(22, 7), nil, at(24, 15), "Tue 21:30"},
		{"a window that begins with a job and is over before", at(16, 7), least(at(22, 0), at(23, 30)), at(23, 30), ""},
		{"after the quiet hours", at(20, 0), least(at(16, 7), at(19, 7)), to, "Tue 18:00"},
		{"in the last of them", at(18, 50), least(at(16, 7), at(19, 7)), to, ""},
		{"in the last of them, and the next one is busy", at(18, 50), busy(least(at(16, 7), at(19, 7))), to, "Tue 18:00"},
		{"busy, but among them", at(18, 7), busy(least(at(16, 7), at(19, 7))), to, ""},
		{"a window that ends just late enough", at(22, 7), nil, at(24, 31), "Wed 00:00"},
	} {
		got := ""
		if x := takeTime(c.at, from, c.to, c.changes, d); x != nil {
			got = x.In(l).Format("Mon 15:04")
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
	if x := takeTime(at(22, 7), at(26, 7), to, nil, d); x == nil || !x.Equal(at(26, 15)) {
		t.Errorf("before the window: %v", x)
	}

	says := func(ds ...*dueOf) string {
		b, _ := json.Marshal(ownTimes(ds))
		return string(b)
	}
	inst := &dueOf{name: "crm", jobs: []inventory.ScheduledJob{{Name: "SQL Server Agent (CRM)", Elsewhere: true}, {Name: "SQL Server Agent (ERP)", Elsewhere: true}}}
	if a, b, c := says(shop), says(bank), says(bank, inst, shop); a != `{"programs":["SQL Server Agent"]}` || b != "null" || c != `{"programs":["SQL Server Agent"],"machines":{"names":["crm","shop"],"n":2}}` {
		t.Error(a, b, c)
	}
	if s := says(inst); s != `{"programs":["SQL Server Agent (CRM)","SQL Server Agent (ERP)"]}` {
		t.Error(s)
	}
}

// The jobs are told where a time is chosen and where a cutover is ordered, only of a source that runs
// and whose jobs are known.
func TestDueJobsAreToldWhereSomebodyDecides(t *testing.T) {
	w := newAuditWorld(t)
	m, l, admin := w.m, zoneOf("Asia/Bangkok"), w.m.adminToken()
	now := time.Date(2026, 12, 22, 22, 10, 0, 0, l)
	start, end := now.Add(-time.Hour), now.Add(8*time.Hour)
	m.mu.Lock()
	m.now = func() time.Time { return now }
	a, b := m.Jobs[w.jA], m.Jobs[w.jB]
	a.Name, b.Name = "alpha", "bravo"
	a.Wave, a.AppGroup, b.Wave, b.AppGroup = "wave-alpha", "shop", "wave-alpha", "shop"
	m.Waves["wave-alpha"].WindowStart, m.Waves["wave-alpha"].WindowEnd = &start, &end
	m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop"}}
	src := func(j *Job) *Node { return m.Nodes[j.SourceNode] }
	for _, j := range []*Job{a, b} {
		j.Receiver = "r-" + j.ID
		m.Nodes[j.Receiver] = &Node{ID: j.Receiver, Kind: "receiver", LastSeen: time.Now(), JobID: j.ID}
	}
	src(a).Machine.Platform = "linux" // with an agent; the other is a VM read through vSphere
	src(a).Machine.Scheduled = &inventory.Scheduled{Zone: "Asia/Bangkok", Jobs: []inventory.ScheduledJob{
		{Name: "day-end", Times: dayAt(22 * 60), TookS: 2400}, {Name: "send-gl", Times: dayAt(22*60 + 30)}, {Name: "sync", Times: []inventory.JobTimes{{Often: true}}}, {Name: "SQL Server Agent", Elsewhere: true}}}
	m.mu.Unlock()
	check := func(j *Job) string {
		t.Helper()
		code, body := w.call("GET", "/api/jobs/"+j.ID+"/cutover-check", admin, "")
		var c cutoverCheck
		if err := json.Unmarshal([]byte(body), &c); code != 200 || err != nil {
			t.Fatal(code, body)
		}
		rest, _ := json.Marshal([]interface{}{c.Scheduled, c.OwnTimes})
		return saidDue(c.Due, l) + " " + string(rest)
	}
	at := func(path string) string {
		t.Helper()
		code, body := w.call("GET", path+"/cutover-time?at=2026-12-22T22:20:00%2B07:00", admin, "")
		var c CutoverTime
		if err := json.Unmarshal([]byte(body), &c); code != 200 || err != nil {
			t.Fatal(code, body)
		}
		take, own := "none", "null"
		if c.Take != nil {
			take = c.Take.In(l).Format("Mon 15:04")
		}
		if c.OwnTimes != nil {
			b, _ := json.Marshal(c.OwnTimes)
			own = string(b)
		}
		return saidDue(c.Due, l) + "; take " + take + "; " + own
	}
	is := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	const nothing, none = "none [null,null]", "none; take none; null"
	is("now", check(a), `day-end Tue 22:00 (40 min), send-gl Tue 22:30 [{"names":["SQL Server Agent","day-end","send-gl"],"n":4},{"programs":["SQL Server Agent"]}]`)
	is("one of which nothing is known", check(b), nothing)
	is("planned", at("/api/jobs/"+a.ID), `day-end Tue 22:00 (40 min), send-gl Tue 22:30; take Tue 23:30; {"programs":["SQL Server Agent"]}`)
	is("planned, nothing known", at("/api/jobs/"+b.ID), none)
	const together = `day-end Tue 22:00 (40 min), send-gl Tue 22:30; take Tue 23:30; {"programs":["SQL Server Agent"]}`
	is("the only one of a wave that has any", at("/api/waves/wave-alpha"), together)

	// One read through its platform: its copied disks say it.
	set := func(f func()) { m.mu.Lock(); f(); m.mu.Unlock() }
	set(func() {
		g := func(jobs *inventory.Scheduled) *inventory.GuestLook {
			return &inventory.GuestLook{Platform: "windows", Facts: &inventory.GuestFacts{ProductType: "ServerNT", Scheduled: jobs}}
		}
		looked(m, b, now, g(&inventory.Scheduled{Zone: "+08:00", Jobs: []inventory.ScheduledJob{{Name: "swift", Times: dayAt(23*60 + 15)}}}))
		looked(m, b, now.Add(time.Second), &inventory.GuestLook{Facts: &inventory.GuestFacts{}}) // it recognised no system
		looked(m, a, now, g(&inventory.Scheduled{Zone: "UTC", Jobs: []inventory.ScheduledJob{{Name: "x", Elsewhere: true}}}))
		if src(a).SeenScheduled != nil {
			t.Error("one with an agent says it itself")
		}
	})
	is("from its copied disks", check(b), `swift Tue 22:15 [{"names":["swift"],"n":1},null]`)
	const both = `alpha: day-end Tue 22:00 (40 min), bravo: swift Tue 22:15, alpha: send-gl Tue 22:30; take Tue 23:30; {"programs":["SQL Server Agent"],"machines":{"names":["alpha"],"n":1}}`
	is("a wave", at("/api/waves/wave-alpha"), both)
	is("a group", at("/api/app-groups/shop"), both)
	set(func() { end = now.Add(90 * time.Minute) })
	is("a window that ends before", at("/api/waves/wave-alpha"), strings.Replace(both, "Tue 23:30", "none", 1))
	set(func() { start, end = now.Add(6*time.Hour), now.Add(9*time.Hour) })
	is("a time before the window", at("/api/waves/wave-alpha"), strings.Replace(both, "Tue 23:30", "Wed 04:15", 1))
	set(func() { start, end = now.Add(-9*time.Hour), now.Add(-6*time.Hour) })
	is("a time after the window", at("/api/waves/wave-alpha"), strings.Replace(both, "Tue 23:30", "none", 1))

	// How long the cutover will take counts twice: here 23 minutes, so a job that starts in 45 is due.
	set(func() {
		a.State, a.Passes = "synced", []Pass{{OK: true, Seconds: 1200}, {OK: true, Seconds: 1200}}
		m.upTook = map[string][]time.Duration{a.Destination: {2 * time.Minute, 2 * time.Minute, 2 * time.Minute}}
		src(a).Machine.Scheduled = &inventory.Scheduled{Zone: "Asia/Bangkok", Jobs: []inventory.ScheduledJob{{Name: "late", Times: dayAt(22*60 + 55)}, {Name: "later", Times: dayAt(22*60 + 57)}}}
	})
	is("a long cutover", strings.Split(check(a), " [")[0], "late Tue 22:55")
	m.mu.Lock()
	mc := *src(b).Machine
	mc.Scheduled = nil
	is("the platform's reader says nothing of it", fmt.Sprint(seenOS(src(b), &mc).Scheduled.Zone), "+08:00")
	m.mu.Unlock()

	// Nothing starts on a source that is off, and none of it is said once it is cut over.
	set(func() { src(b).Machine.BootImage = true })
	is("started from the image", check(b), nothing)
	set(func() { src(b).Machine.BootImage, a.State = false, "done" })
	is("done", at("/api/jobs/"+a.ID), none)
	set(func() { a.State = "cutover" })
	is("on its way", at("/api/jobs/"+a.ID), none)
}

// After the start of the new VM its record names what starts on it by itself; one that has nothing of
// its own has no such line.
func TestTheRecordNamesWhatStartsOnTheNewVM(t *testing.T) {
	jobs := func(names ...string) *inventory.Scheduled {
		s := &inventory.Scheduled{Zone: "+07:00"}
		for _, n := range names {
			s.Jobs = append(s.Jobs, inventory.ScheduledJob{Name: n, Times: dayAt(60)})
		}
		return s
	}
	for want, s := range map[string]*inventory.Scheduled{
		"what ran by itself on the source (scheduled tasks, timers, cron jobs) runs on the new VM too": nil,
		"": jobs(),
		"what the source starts by itself (a, b) starts on the new VM too":               jobs("a", "b"),
		"what the source starts by itself (a, b, c and 2 more) starts on the new VM too": jobs("a", "b", "c", "d", "e"),
	} {
		w := newAuditWorld(t)
		m := w.m
		m.mu.Lock()
		j := m.Jobs[w.jA]
		m.Nodes[j.SourceNode].Machine.Scheduled = s
		j.State = "cutover"
		m.checkBegin(j, nil, true)
		log := strings.Join(j.Log, "\n")
		m.mu.Unlock()
		if has := strings.Contains(log, "by itself on the source") || strings.Contains(log, "starts by itself"); has != (want != "") || !strings.Contains(log, want) {
			t.Errorf("want %q in\n%s", want, log)
		}
	}
}
