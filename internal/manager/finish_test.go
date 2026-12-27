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

// finishSays: the answer in one line, by the clock of UTC.
func finishSays(f *Finish) string {
	if f == nil {
		return "nothing"
	}
	s := f.At.Format("15:04")
	if f.WindowEnd != nil {
		s += " of " + f.WindowEnd.Format("15:04")
		if f.Wave != "night" {
			s += " (" + f.Wave + ")"
		}
	}
	if f.LateS > 0 {
		s += fmt.Sprintf(", %d min late", f.LateS/60)
	}
	if f.Begun {
		s += ", begun"
	}
	if f.BeginBy != nil {
		s += ", begin by " + f.BeginBy.Format("15:04")
	}
	if len(f.Longest) > 0 {
		var l []string
		for _, x := range f.Longest {
			l = append(l, fmt.Sprintf("%s %d", x.Name, x.Seconds/60))
		}
		s += ", longest " + strings.Join(l, " ")
	}
	if f.Unknown != nil {
		s += fmt.Sprintf(", without %s", strings.Join(f.Unknown.Names, " "))
		if n := f.Unknown.N - len(f.Unknown.Names); n > 0 {
			s += fmt.Sprintf(" +%d", n)
		}
	}
	return s
}

type finishRig struct {
	*groupFix
	at time.Time // the clock of the manager
}

// newFinishRig: noon, and a night from 22:00 to 04:00 as the window of the wave "night".
func newFinishRig(t *testing.T) *finishRig {
	f := &finishRig{newGroupFix(t), time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	groupTierWait = 2 * time.Minute
	f.with(func(m *Manager) {
		m.now = func() time.Time { return f.at }
		m.Waves = map[string]*Wave{"night": {Name: "night"}}
		f.window("22:00", "04:00")
	})
	return f
}

// clock: that time of the day, in the morning the next one's.
func (f *finishRig) clock(s string) time.Time {
	c, err := time.Parse("15:04", s)
	if err != nil {
		f.t.Fatal(err)
	}
	day := 22
	if c.Hour() < 12 {
		day++
	}
	return time.Date(2026, 12, day, c.Hour(), c.Minute(), 0, 0, time.UTC)
}

func (f *finishRig) window(from, to string) {
	a, b := f.clock(from), f.clock(to)
	f.m.Waves["night"].WindowStart, f.m.Waves["night"].WindowEnd = &a, &b
}

// machine: one of the wave whose copies compare everything and take so many minutes (0: there was
// only one), read from that host; what it is besides is set by the caller.
func (f *finishRig) machine(name, host string, minutes int) *Job {
	platform := "vmware"
	if host == "" {
		platform = "linux"
	}
	j := f.add(name, "", 0, "keep", platform, host)
	f.with(func(m *Manager) {
		j.Wave, j.Passes = "night", []Pass{{OK: true, Start: f.at.Add(-9 * time.Hour), Seconds: 20000, Compared: 1 << 40}}
		if minutes > 0 {
			j.Passes = append(j.Passes, Pass{OK: true, Start: f.at.Add(-3 * time.Hour), Seconds: float64(60 * minutes), Compared: 1 << 40})
		}
		j.PassNo = len(j.Passes)
		m.paceOf(m.storeKey(j)).Limit = 16
	})
	return j
}

// written: its platform names what was written, and in two minutes the changes of an hour are copied.
func (f *finishRig) written(j *Job) {
	j.Memo = &transfer.PassMemo{Tokens: []string{"t"}, Changes: []string{"c"}}
	for _, ago := range []time.Duration{2 * time.Hour, time.Hour} {
		j.Passes = append(j.Passes, Pass{OK: true, Start: f.at.Add(-ago), Seconds: 120, NotRead: 1 << 40, Written: 1 << 30, Compared: 1 << 30})
	}
}

func (f *finishRig) inGroup(j *Job, group string, tier int) *Job {
	f.t.Helper()
	f.with(func(m *Manager) {
		if err := m.assignAppGroup(j, group, tier, true); err != nil {
			f.t.Fatal(err)
		}
	})
	return j
}

// is asks for these machines, at "" as they are planned, else as if they were planned for then.
func (f *finishRig) is(what, at string, js []*Job, want string) {
	f.t.Helper()
	var t time.Time
	if at != "" {
		t = f.clock(at)
	}
	f.with(func(m *Manager) {
		if got := finishSays(m.finishOf(js, t)); got != want {
			f.t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	})
}

// A wave that does not fit into its window was found out in the night. Now it is said while it is
// planned: when all are finished, how much that is after the end, by when to begin, and which
// machines take longest.
func TestWhenAWaveIsFinished(t *testing.T) {
	f := newFinishRig(t)
	a, b, c := f.machine("alpha", "esx-a", 30), f.machine("bravo", "esx-b", 120), f.machine("charlie", "esx-c", 90)
	all := []*Job{a, b, c}
	f.is("nothing is planned", "", all, "nothing")
	// The longest copy, a minute to adapt and switch, two until the system is up.
	f.is("each from its own host", "22:00", all, "00:05 of 04:00")
	f.is("as many minutes as the clock shows", "22:02", all, "00:05 of 04:00")
	f.with(func(m *Manager) { m.Waves["night"].MaxCopies = 1 })
	f.is("a final copy waits for none of its wave", "22:00", all, "00:05 of 04:00")
	f.with(func(m *Manager) { m.Waves["night"].MaxCopies = 0 })
	f.is("a time that is over: from now on", "03:00", nil, "nothing")

	// All from one host, which takes one copy at a time: until 23:30 there are three, until 01:30 two.
	host := func(name string, js ...*Job) {
		f.with(func(m *Manager) {
			for _, j := range js {
				m.Nodes[j.SourceNode].Machine.Host = name
			}
		})
	}
	host("esx-a", all...)
	f.is("they share their host", "22:00", all, "02:05 of 04:00")
	f.with(func(m *Manager) { m.paceOf(turnKey(m.Nodes[a.SourceNode])).Limit = 2 })
	f.is("which takes two at once", "22:00", all, "00:20 of 04:00") // 45 min for three, then an hour and a half more
	f.with(func(m *Manager) { m.paceOf(turnKey(m.Nodes[a.SourceNode])).Limit = 3 })
	f.is("and three", "22:00", all, "00:05 of 04:00")
	f.with(func(m *Manager) { m.paceOf(m.storeKey(a)).Limit = 1 })
	host("esx-b", b)
	host("esx-c", c)
	f.is("they share their datastore", "22:00", all, "02:05 of 04:00")

	// Too late, and by when it must begin; then a window that is too short for them.
	f.with(func(m *Manager) { f.window("20:00", "02:00") })
	f.is("begun too late", "22:00", all, "02:05 of 02:00, 5 min late, begin by 21:55, longest bravo 255 charlie 225")
	f.is("a person takes a time after the window", "03:00", all, "07:05")
	f.is("and in time", "21:55", all, "02:00 of 02:00")
	f.with(func(m *Manager) { f.window("22:00", "02:00") })
	f.is("at no time in the window", "22:00", all, "02:05 of 02:00, 5 min late, longest bravo 255 charlie 225")
	f.with(func(m *Manager) {
		end := f.clock("14:30")
		m.Waves["night"].WindowStart, m.Waves["night"].WindowEnd = nil, &end
	})
	f.is("the time for it is over", "13:00", all, "17:05 of 14:30, 155 min late, longest bravo 255 charlie 225")
	f.with(func(m *Manager) { f.window("22:00", "02:03") })
	f.is("not later than its end, but for the rounding", "22:00", all, "02:03 of 02:03")
	f.is("outside of its window, as a person chose", "21:00", all, "01:05")

	// What besides the copy takes its time.
	one := []*Job{a}
	f.with(func(m *Manager) { a.SourceAfter = "shutdown" })
	f.is("its source is shut down", "22:01", one, "22:35 of 02:03") // 30 + 1 + 1 + 2
	f.with(func(m *Manager) {
		m.upTook = map[string][]time.Duration{"g": {6 * time.Minute, 6 * time.Minute, 6 * time.Minute}}
	})
	f.is("new VMs there take six minutes to come up", "22:01", one, "22:40 of 02:03")
	f.with(func(m *Manager) { a.StartDest = false })
	f.is("its new VM is not started", "22:02", one, "22:35 of 02:03")
	f.with(func(m *Manager) { a.StartDest, a.SourceAfter, m.upTook = true, "keep", nil })

	var many []*Job
	for i := 1; i < 6; i++ {
		many = append(many, f.machine(fmt.Sprint("m", i), fmt.Sprint("esx-m", i), 300))
	}
	f.is("three are named", "22:00", many, "03:05 of 02:03, 62 min late, longest m1 315 m2 315 m3 315")

	// One that was copied once, and one that is not copied yet, are named and not counted.
	d, e := f.machine("delta", "esx-d", 0), f.machine("echo", "esx-e", 0)
	f.with(func(m *Manager) { e.Passes, e.State = nil, "new" })
	f.is("not known of two", "22:00", []*Job{a, d, e}, "22:35 of 02:03, without delta echo")
	f.is("not known of any", "22:00", []*Job{d, e}, "nothing")

	// As they are planned, each for its time; what is cut over is through.
	plan := func(j *Job, at string) { x := f.clock(at); j.CutoverPlan = &x }
	f.with(func(m *Manager) {
		m.pace = map[string]*hostPace{}
		plan(a, "22:00")
		plan(b, "23:30")
		c.State = "done"
	})
	f.is("two are planned", "", all, "01:35 of 02:03")
	f.is("asked for another time", "22:00", all, "00:05 of 02:03")
	host("esx-a", a, b)
	f.is("from one host, one after the other", "", all, "01:35 of 02:03")
	host("esx-b", b)
	f.with(func(m *Manager) { f.window("22:00", "23:00") })
	f.is("the window in which the first of them begins", "", []*Job{b, a}, "01:35 of 23:00, 155 min late, longest bravo 135")
	f.with(func(m *Manager) { f.window("22:00", "01:00") })
	f.is("not at one time", "", all, "01:35 of 01:00, 35 min late, longest bravo 135")
	f.with(func(m *Manager) {
		if got := m.finishOf(all, time.Time{}); got.Seconds != 3*3600+45*60 {
			t.Errorf("from the first of them on: %d s", got.Seconds)
		}
		f.window("20:00", "01:00")
	})
	f.is("a time to begin is said only for one that all have", "", all, "01:35 of 01:00, 35 min late, longest bravo 135")
	f.is("one of them", "", one, "22:35 of 01:00")
	f.with(func(m *Manager) { f.at = f.clock("23:40"); b.PlanHeld = "its first disk cannot be read" })
	f.is("at its time it waits for a person", "", all, "00:15 of 01:00, without bravo")
}

// A copy that a cutover needs first is made ahead of a planned time, and before one that is ordered now.
func TestTheCopiesBeforeACutoverAreCounted(t *testing.T) {
	f := newFinishRig(t)
	a := f.machine("alpha", "esx-a", 60)
	one := []*Job{a}
	f.with(func(m *Manager) {
		f.written(a)
		if fc := m.forecastWith(a, copiesForecast(a)); fc == nil || fc.Reads != "written" {
			t.Fatalf("forecast: %+v", fc)
		}
	})
	f.is("planned", "22:00", one, "22:10 of 04:00")
	f.is("ordered now, an hour after its last copy", "12:00", one, "12:10")
	f.with(func(m *Manager) { a.Params = map[string]string{"catch_up": "off"} })
	f.is("without a copy first", "22:00", one, "22:05 of 04:00")
	f.with(func(m *Manager) { a.Params, a.RecordLost = nil, &RecordLost{} })
	f.is("everything is compared first, now", "12:00", one, "13:05")
	f.is("the same ahead of its time", "22:00", one, "22:05 of 04:00")
	f.is("with half an hour for it", "12:30", one, "13:05")
	b := f.machine("bravo", "esx-a", 60)
	f.with(func(m *Manager) { f.written(b); b.RecordLost = &RecordLost{} })
	f.is("two are compared on one host", "12:00", []*Job{a, b}, "14:10") // 120, 2 + 2 for the final copies, 1 + 2

	// What a cutover that was tried wrote is compared as well.
	f.with(func(m *Manager) {
		a.RecordLost = nil
		a.Passes = append(a.Passes, Pass{Final: true, Start: f.at.Add(-10 * time.Minute), Seconds: 5})
	})
	f.is("after a cutover that was tried", "12:00", one, "13:05")
	f.is("after that, in half an hour", "12:30", one, "13:05")

	// Disks that no copy has yet.
	c := f.machine("charlie", "esx-c", 60)
	f.with(func(m *Manager) {
		c.SrcDisks, c.DisksToCome = []transfer.DiskRef{{Name: "sda", Size: 1 << 40}, {Name: "sdb", Size: 1 << 39}}, []string{"sdb"}
	})
	f.is("half a terabyte comes first", "12:00", []*Job{c}, "13:35") // 30 + 60 + 1 + 2
	f.is("with a quarter of an hour for it", "12:15", []*Job{c}, "13:35")

	// A copy that runs, and one that is over so lately that no other comes between.
	d := f.machine("delta", "esx-d", 60)
	f.with(func(m *Manager) {
		d.State, d.Progress = "syncing", &transfer.Progress{Phase: "syncing", TotalSize: 1000 + 60*50, TotalDone: 1000}
		d.Passes = append(d.Passes, Pass{Start: f.at.Add(-10 * time.Minute)})
		d.leftAt = []leftSample{{at: f.at.Add(-time.Minute), done: 940}, {at: f.at, done: 1000}}
	})
	f.is("it runs for fifty minutes yet", "12:30", []*Job{d}, "13:55") // 20 of them, 60 + 1 + 2
	f.with(func(m *Manager) {
		a.Passes = append(a.Passes, Pass{OK: true, Start: f.at.Add(-time.Minute), Seconds: 30, NotRead: 1 << 40, Written: 1 << 30, Compared: 1 << 30})
		for span, want := range map[time.Duration]bool{4 * time.Minute: false, 40 * time.Minute: true} {
			if l := m.cutAhead(a, f.at.Add(span), f.at, 0); l.before > 0 != want {
				t.Errorf("planned in %v: a copy first takes %v", span, l.before)
			}
		}
	})
}

// In an hour in which much changes on a machine its last copies have more to bring over than the ones
// before them: beside the sentence that says so the expected end was that of a quiet hour.
func TestABusyHourIsCounted(t *testing.T) {
	f := newFinishRig(t)
	a := f.machine("alpha", "esx-a", 60)
	f.with(func(m *Manager) {
		f.written(a) // a GiB before its last copy
		a.FastestMbps = 100
		a.Hourly = &Hourly{From: f.at.Add(-10 * 24 * time.Hour), To: f.at}
		for i := 0; i < 10*24; i++ {
			mb := 1 << 10
			if h := a.Hourly.From.Add(time.Duration(i) * time.Hour).Hour(); h == 21 || h == 22 {
				mb = 5 << 10
			}
			a.Hourly.MB = append(a.Hourly.MB, mb)
		}
		for i, h := range a.Hourly.byDay(time.UTC).mb[0] {
			if got := a.Hourly.usual(f.clock(fmt.Sprintf("%02d:30", i)), time.UTC); got != h {
				t.Errorf("%d o'clock: %d, by day %d", i, got, h)
			}
		}
	})
	f.is("two hours later", "00:00", []*Job{a}, "00:10 of 04:00")
	f.is("in the busy hour", "22:00", []*Job{a}, "22:15 of 04:00") // 4 GiB more at 100 Mbit/s are 6 minutes, and what is written meanwhile
	f.with(func(m *Manager) { a.FastestMbps, a.Passes[0].Wire = 0, 0 })
	f.is("how fast its line is is not known", "22:00", []*Job{a}, "22:10 of 04:00")
}

// A group ends its copies together and then starts its new VMs tier by tier; of machines that stand in
// for each other the second part begins when the first is up.
func TestWhenAGroupIsFinished(t *testing.T) {
	f := newFinishRig(t)
	db := f.inGroup(f.machine("db", "esx-a", 60), "shop", 1)
	app := f.inGroup(f.machine("app", "esx-b", 30), "shop", 2)
	web := f.inGroup(f.machine("web", "esx-c", 10), "shop", 3)
	shop := []*Job{db, app, web}
	var g *AppGroup
	f.with(func(m *Manager) { g = m.AppGroups["shop"] })
	f.is("nothing is planned", "", shop, "nothing")
	f.is("the longest copy, then three tiers", "22:00", shop, "23:10 of 04:00") // 60 + 1 + 3 x 2
	f.with(func(m *Manager) { db.OpenMS, app.OpenMS, web.OpenMS = 60000, 180000, 120000 })
	f.is("the moments of the copies are taken tier by tier", "22:00", shop, "23:15 of 04:00") // 59 + 1 + 3 + 2 + 1 + 3 x 2
	f.with(func(m *Manager) { db.OpenMS, app.OpenMS, web.OpenMS = 0, 0, 0; g.TierWaitSec = 600 })
	f.is("ten minutes for a tier", "22:00", shop, "23:35 of 04:00")
	f.with(func(m *Manager) {
		g.TierWaitSec = 0
		m.upTook = map[string][]time.Duration{"g": {5 * time.Minute, 5 * time.Minute, 5 * time.Minute}}
	})
	f.is("new VMs there take five minutes", "22:01", shop, "23:20 of 04:00")
	f.with(func(m *Manager) {
		m.upTook = nil
		db.SourceAfter, app.SourceAfter, web.SourceAfter = "shutdown", "shutdown", "shutdown"
	})
	f.is("three tiers are shut down", "22:01", shop, "23:15 of 04:00")

	f.with(func(m *Manager) { x := f.clock("21:00"); f.at, g.Plan = f.clock("21:10"), &x })
	f.is("its time has come, and it waits", "", shop, "22:20") // from now on
	f.with(func(m *Manager) { f.at, g.Plan = f.clock("12:00"), nil })

	// In a wave, beside a machine of its own that is cut over sooner, or later.
	one := f.machine("one", "esx-d", 90)
	all := append([]*Job{one}, shop...)
	f.is("with another machine", "22:01", all, "23:35 of 04:00")
	f.is("that machine alone", "22:01", all[:1], "23:35 of 04:00")
	f.with(func(m *Manager) { x := f.clock("22:30"); g.Plan = &x })
	f.is("only the group is planned", "", all, "23:40 of 04:00")
	f.with(func(m *Manager) { web.Passes = web.Passes[:1] })
	f.is("the group waits for one that nobody knows", "22:01", all, "23:35 of 04:00, without app db web")
	f.is("the group alone", "22:01", shop, "nothing")
	f.with(func(m *Manager) { web.Passes = append(web.Passes, Pass{OK: true, Start: f.at, Seconds: 600}) })
	f.with(func(m *Manager) {
		f.at, app.State, app.Passes = f.clock("21:00"), "cutover", append(app.Passes, Pass{Start: f.clock("21:00"), Final: true})
	})
	f.is("one of it is cut over by itself before", "", []*Job{app}, "21:35, begun")
	f.is("the group is the others", "", []*Job{db, web}, "23:40 of 04:00") // from 22:30 on: 60 + 1, and two tiers are shut down and started
	f.is("both", "", shop, "23:40, begun")                                 // it began before the window
	f.with(func(m *Manager) {
		f.at, app.State, app.Passes = f.clock("12:00"), "synced", app.Passes[:len(app.Passes)-1]
	})

	// One of its machines is in another wave: this wave does not order its cutover, and whoever asks for
	// the wave is not told of that machine.
	f.with(func(m *Manager) {
		from, to := f.clock("22:00"), f.clock("23:00")
		m.Waves["other"] = &Wave{Name: "other", WindowStart: &from, WindowEnd: &to}
		db.Wave = "other"
		f.window("22:00", "23:30")
	})
	here := []*Job{one, app, web}
	f.with(func(m *Manager) {
		g.Plan = nil
		x := f.clock("23:00")
		web.CutoverPlan = &x
	})
	f.is("one of its machines is planned by itself", "", here, "23:15 of 23:30")
	f.with(func(m *Manager) { web.CutoverPlan = nil })
	f.is("not planned with this wave", "22:01", here, "23:35 of 23:30, 5 min late, longest one 95")
	f.with(func(m *Manager) { x := f.clock("22:30"); g.Plan = &x })
	f.is("planned for itself", "22:01", here, "23:40 of 23:30, 10 min late, longest one 95")
	f.is("the group itself, in two waves", "", shop, "23:40 of 23:00 (other), 40 min late, longest db 65 app 35")
	f.with(func(m *Manager) { db.Wave, db.Passes = "night", db.Passes[:1] })
	f.is("one that is not named", "22:01", here, "23:35 of 23:30, 5 min late, longest one 95, without app web")
}

func TestWhenAPairIsFinished(t *testing.T) {
	f, one, two := pairRig(t, "")
	r := &finishRig{f, time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	groupTierWait = 2 * time.Minute
	f.with(func(m *Manager) {
		m.now = func() time.Time { return r.at }
		m.Waves = map[string]*Wave{"night": {Name: "night"}}
		r.window("22:00", "04:00")
		for j, s := range map[*Job]float64{one: 1800, two: 3600} {
			j.Wave, j.Passes = "night", []Pass{{OK: true, Start: r.at.Add(-9 * time.Hour), Seconds: s, Compared: 1 << 40}, {OK: true, Start: r.at.Add(-3 * time.Hour), Seconds: s, Compared: 1 << 40}}
		}
	})
	// srv2 takes 60 + 1 + 1 + 2 minutes, then srv1 its 30 + 1 + 1 + 2.
	both := []*Job{one, two}
	r.is("one after the other", "22:00", both, "23:40 of 04:00")
	r.is("one alone", "22:01", both[:1], "22:35 of 04:00")
	r.inGroup(one, "web", 1)
	r.inGroup(two, "web", 1)
	r.is("in a group", "22:00", both, "23:40 of 04:00")
	f.with(func(m *Manager) {
		for _, j := range both {
			m.Nodes[j.SourceNode].Machine.Host = "esx-a"
		}
		m.paceOf(turnKey(m.Nodes[one.SourceNode])).Limit = 1
		m.paceOf(m.storeKey(one)).Limit = 1
	})
	r.is("their copies do not share what they read from", "22:00", both, "23:40 of 04:00")
	f.with(func(m *Manager) { one.AppGroup, two.AppGroup = "", "" })
	r.is("nor without a group", "22:00", both, "23:40 of 04:00")
	f.with(func(m *Manager) { two.Params = map[string]string{"pair_wait": "off"} })
	r.is("at once, as a person chose", "22:00", both, "23:35 of 04:00") // 90 + 1 + 1 + 2 for both together
}

// Of more than two one follows when one of those before it has made room.
func TestWhenServersThatShareTheWorkAreFinished(t *testing.T) {
	f := newFinishRig(t)
	of := func(s inventory.StandIn, minutes ...int) (js []*Job) {
		for i, min := range minutes {
			j := f.machine(fmt.Sprint(s.Name, i+1), "", min)
			f.with(func(m *Manager) {
				pairSays(m, j, inventory.Machine{StandIns: []inventory.StandIn{s}}, fmt.Sprint("192.0.2.", 10+len(m.Jobs)))
			})
			js = append(js, j)
		}
		return js
	}
	f.is("two of four at a time", "22:00", of(inventory.StandIn{Kind: inventory.StandBalance, Name: "web", Addrs: []string{"192.0.2.80"}}, 60, 60, 60, 60), "00:10 of 04:00")
	f.is("one at a time", "22:00", of(inventory.StandIn{Kind: inventory.StandCluster, Name: "db", With: []string{"db1", "db2", "db3"}}, 60, 30, 10), "23:50 of 04:00")
}

// While it runs, what is over does not count any more.
func TestWhenACutoverThatRunsIsFinished(t *testing.T) {
	f := newFinishRig(t)
	a, b := f.machine("alpha", "esx-a", 60), f.machine("bravo", "esx-b", 10)
	all := []*Job{a, b}
	final := func(j *Job, ago time.Duration, took float64) {
		j.State = "cutover"
		j.Passes = append(j.Passes[:2:2], Pass{Final: true, Start: f.at.Add(-ago), Seconds: took, OK: took > 0})
	}
	left := func(j *Job, minutes int64) { // a copy that is measured: so much is left of it
		j.Progress = &transfer.Progress{Phase: "syncing", TotalSize: 1000 + 60*minutes, TotalDone: 1000}
		j.leftAt = []leftSample{{at: f.at.Add(-time.Minute), done: 940}, {at: f.at, done: 1000}}
	}
	f.with(func(m *Manager) {
		f.at = f.clock("23:00")
		f.window("22:00", "00:00")
		final(a, 20*time.Minute, 0)
		final(b, 0, 0)
	})
	f.is("copied for twenty minutes", "", all, "23:45 of 00:00, begun") // 40 + 1 + 2
	f.with(func(m *Manager) { left(a, 20) })
	f.is("faster than thought", "", all, "23:25 of 00:00, begun")
	f.with(func(m *Manager) {
		m.Nodes[b.SourceNode].Machine.Host = "esx-a"
		final(b, 20*time.Minute, 0)
		left(b, 20)
	})
	f.is("two that run beside each other are as fast as they are", "", all, "23:25 of 00:00, begun")
	f.with(func(m *Manager) {
		m.Nodes[b.SourceNode].Machine.Host, b.Progress = "esx-b", nil
		final(b, 0, 0)
	})
	f.with(func(m *Manager) { left(a, 75) })
	f.is("slower", "", all, "00:20 of 00:00, 20 min late, begun, longest alpha 80")
	f.with(func(m *Manager) {
		a.Progress = nil
		final(a, 50*time.Minute, 2990)
		b.State = "done"
		b.Check = &AfterCheck{State: checkOK}
	})
	f.is("copied, and adapted now", "", all, "23:05 of 00:00, begun")
	f.with(func(m *Manager) {
		a.State = "done"
		a.Check = &AfterCheck{State: checkPending, Since: f.at.Add(-time.Minute)}
		f.at = f.at.Add(-time.Second)
	})
	f.is("started a minute ago", "", all, "23:05 of 00:00, begun")
	f.with(func(m *Manager) { f.at = f.at.Add(2 * time.Minute) })
	f.is("its system has had its time", "", all, "nothing")
	f.with(func(m *Manager) {
		final(a, 0, 0)
		a.SrcShutting = &SrcShutting{Said: true}
		final(b, 0, 0)
	})
	f.is("a source that takes long to shut down", "", all, "23:15 of 00:00, begun, without alpha")
	f.with(func(m *Manager) { a.SrcShutting, a.State, a.SourceHold = nil, "failed", &SourceHold{} })
	f.is("a person is waited for", "", all, "23:15 of 00:00, begun, without alpha")
	f.with(func(m *Manager) {
		at := f.at.Add(time.Minute)
		a.SourceHold, a.RetryAt, a.RetryFinal = nil, &at, true
	})
	f.is("it is tried again", "", all, "23:15 of 00:00, begun, without alpha")

	// The copy before it runs, by itself or measured.
	f.with(func(m *Manager) {
		a.RetryAt, a.RetryFinal, a.State, a.ThenCutover, a.RecordLost = nil, false, "syncing", true, &RecordLost{}
		a.Passes = a.Passes[:2:2]
		f.written(a)
		a.Passes = append(a.Passes, Pass{Start: f.at.Add(-30 * time.Minute)})
	})
	f.is("compared for half an hour", "", all[:1], "23:40 of 00:00, begun")
	f.with(func(m *Manager) { left(a, 5) })
	f.is("nearly compared", "", all[:1], "23:15 of 00:00, begun")
	f.with(func(m *Manager) {
		m.Nodes[b.SourceNode].Machine.Host = "esx-a"
		b.State, b.ThenCutover, b.RecordLost = "syncing", true, &RecordLost{}
		b.Passes = b.Passes[:2:2]
		f.written(b)
		b.Passes = append(b.Passes, Pass{Start: f.at})
		left(b, 5)
	})
	f.is("two of these", "", all, "23:15 of 00:00, begun")
	f.with(func(m *Manager) {
		at := f.at.Add(-20 * time.Minute)
		a.ThenCutover, a.CutoverPlan, a.RecordLost = false, &at, nil
	})
	f.is("a planned one waits for a copy", "", all[:1], "23:15 of 00:00")
}

func TestWhenAGroupThatRunsIsFinished(t *testing.T) {
	f := newFinishRig(t)
	db := f.inGroup(f.machine("db", "esx-a", 60), "shop", 1)
	app := f.inGroup(f.machine("app", "esx-b", 30), "shop", 2)
	web := f.inGroup(f.machine("web", "esx-c", 10), "shop", 3)
	shop := []*Job{db, app, web}
	var c *GroupCut
	f.with(func(m *Manager) {
		f.at = f.clock("23:00")
		f.window("22:00", "23:30")
		c = &GroupCut{Asked: f.at.Add(-10 * time.Minute), Phase: "copies-before", Tiers: 3, Members: map[string]*GroupMember{}}
		for i, j := range shop {
			j.SourceAfter = "shutdown"
			c.Members[j.ID] = &GroupMember{Name: j.Name, Tier: i + 1}
		}
		m.AppGroups["shop"].Cut = c
		f.written(db)
		db.State, db.RecordLost = "syncing", &RecordLost{}
		db.Passes = append(db.Passes, Pass{Start: f.at.Add(-10 * time.Minute)})
	})
	// 50 of the copy before, 30 + 1 of the final copies, three tiers off and up: 3 + 6.
	f.is("a copy before it", "", shop, "00:30 of 23:30, 60 min late, begun, longest db 55 app 35")
	f.with(func(m *Manager) {
		db.State = "synced"
		c.Phase, c.Members["db"].CaughtUp, c.Members["app"].CaughtUp, c.Members["web"].CaughtUp = "final-copies", true, true, true
	})
	f.is("its final copies", "", shop, "23:40 of 23:30, 10 min late, begun, longest app 35")
	f.with(func(m *Manager) { f.window("22:00", "22:55") })
	f.is("begun in the window, which is over", "", shop, "23:40 of 22:55, 45 min late, begun, longest app 35")
	f.with(func(m *Manager) { f.window("22:00", "23:30") })
	f.with(func(m *Manager) {
		for _, j := range shop {
			j.State, j.GroupWait = "cutover", &GroupWait{}
			j.Passes = append(j.Passes[:2:2], Pass{Final: true, OK: true, Seconds: 60, Start: f.at.Add(-time.Hour)})
		}
	})
	f.is("all are ready", "", shop, "23:10 of 23:30, begun")
	now := f.at
	f.with(func(m *Manager) {
		c.Members["web"].OffAsked, c.Members["app"].OffAsked, c.Members["db"].OffAsked = &now, &now, &now
	})
	f.is("the sources are off", "", shop, "23:10 of 23:30, begun") // 3 x 2
	f.with(func(m *Manager) {
		db.State, db.GroupWait, db.Check = "done", nil, &AfterCheck{State: checkOK}
		c.Members["db"].Up = &now
	})
	f.is("the first tier is up", "", shop, "23:05 of 23:30, begun")
	f.with(func(m *Manager) { db.Check = &AfterCheck{State: checkPending, Since: f.at.Add(-10 * time.Second)} })
	f.is("and counts as up before its check is over", "", shop, "23:05 of 23:30, begun")
	f.is("asked for a later time", "23:20", shop, "23:05 of 23:30, begun")
	f.with(func(m *Manager) { m.AppGroups["shop"].TierWaitSec = 600 })
	f.is("ten minutes for a tier", "", shop, "23:20 of 23:30, begun")
	f.with(func(m *Manager) {
		m.AppGroups["shop"].TierWaitSec, db.Check = 0, &AfterCheck{State: checkOK}
		app.Passes = append(app.Passes[:1:1], Pass{Final: true, Start: f.at.Add(-time.Minute)})
		app.GroupWait = nil
	})
	one := f.machine("one", "esx-d", 10)
	f.with(func(m *Manager) { x := f.at; one.CutoverPlan = &x })
	f.is("nobody knows how long the copy of one takes", "", append([]*Job{one}, shop...), "23:15 of 23:30, without app web")
	f.with(func(m *Manager) {
		app.Passes = append(app.Passes[:1:1], Pass{OK: true, Start: f.at.Add(-3 * time.Hour), Seconds: 1800, Compared: 1 << 40}, Pass{Final: true, OK: true, Seconds: 60, Start: f.at.Add(-time.Hour)})
		app.GroupWait = &GroupWait{}
	})
	f.with(func(m *Manager) { c.Members["web"].Skip = true; f.at = f.at.Add(2 * time.Minute) })
	f.is("the last one is not waited for", "", shop, "23:05 of 23:30, begun")
	f.with(func(m *Manager) { c.Hold = &GroupHold{} })
	f.is("held for a person", "", shop, "nothing")
	f.is("beside another machine", "", append([]*Job{one}, shop...), "23:15 of 23:30, without app web")
	f.with(func(m *Manager) { c.Hold, app.SourceHold, app.GroupWait, app.State = nil, &SourceHold{}, nil, "failed" })
	f.is("a source that is not off", "", shop, "nothing")
	f.with(func(m *Manager) { c.Phase, app.SourceHold = "giving-up", nil })
	f.is("given up", "", append([]*Job{one}, shop...), "23:15 of 23:30")
	f.with(func(m *Manager) { c.Phase = "going-back" })
	f.is("it goes back", "", append([]*Job{one}, shop...), "23:15 of 23:30")

	// A machine that was left out does not count, and one that is not in it follows in the next part.
	f.with(func(m *Manager) {
		c.Phase, app.State, app.GroupWait = "starting", "cutover", &GroupWait{}
		c.Members["app"].Out = "it stays"
	})
	f.is("left out", "", shop, "nothing")
	f.with(func(m *Manager) {
		delete(c.Members, "web")
		c.Members["app"].Out, c.Later = "", []string{"web"}
		web.State, web.GroupWait, web.Passes = "synced", nil, web.Passes[:2]
	})
	f.is("the next part", "", shop, "23:20 of 23:30, begun") // 2 for app, then 10 + 1 + 1 + 2
}

// The page of a wave and that of a group say it, and whoever plans a time is told for that time. What is
// offered instead leaves room until the end of the window.
func TestTheAnswersSayWhenItIsFinished(t *testing.T) {
	f := newFinishRig(t)
	a, b := f.machine("alpha", "esx-a", 120), f.machine("bravo", "esx-b", 30)
	f.inGroup(a, "shop", 1)
	f.inGroup(b, "shop", 2)
	ask := func(path string) string {
		t.Helper()
		code, body := apiGet(t, f.m, f.srv.URL+path)
		var out struct {
			Finish *Finish    `json:"finish"`
			Take   *time.Time `json:"take"`
		}
		if err := json.Unmarshal(body, &out); err != nil || code != 200 {
			t.Fatal(path, code, err, string(body))
		}
		said := finishSays(out.Finish)
		if out.Take != nil {
			said += "; take " + out.Take.Format("15:04")
		}
		return said
	}
	is := func(what, path, want string) {
		t.Helper()
		if got := ask(path); got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	const night, late = "/cutover-time?at=2026-12-22T22:00:00Z", "/cutover-time?at=2026-12-23T02:30:00Z"
	is("nothing is planned", "/api/waves/night", "nothing")
	is("a machine alone", "/api/jobs/alpha"+night, "nothing")
	for _, of := range []string{"/api/waves/night", "/api/app-groups/shop"} {
		is("asked for a time", of+night, "00:05 of 04:00") // 120 + 1 + 2 x 2
		is("too late", of+late, "04:35 of 04:00, 35 min late, begin by 01:55, longest alpha 135; take 01:45")
	}
	f.with(func(m *Manager) {
		at := f.clock("22:00")
		m.AppGroups["shop"].Plan = &at
	})
	is("the page of the wave", "/api/waves/night", "00:05 of 04:00")
	is("the page of the group", "/api/app-groups/shop", "00:05 of 04:00")

	// The hours in which least changes are offered where that leaves them time to finish.
	const soLate = "04:35 of 04:00, 35 min late, begin by 01:55, longest alpha 135; take "
	for _, c := range []struct {
		from, to    int
		night, late string
	}{{1, 7, "; take 01:00", "01:45"}, {2, 7, "", "01:45"}, {23, 1, "; take 23:00", "00:00"}} {
		f.with(func(m *Manager) {
			ps := a.Passes
			a.Hourly = nil
			copies(a, f.at.Add(-9*24*time.Hour), f.at, time.Hour, func(t time.Time) float64 {
				h := t.UTC().Hour()
				return map[bool]float64{true: 20, false: 4000}[h >= c.from && h < c.to || c.to < c.from && (h >= c.from || h < c.to)]
			}, nil)
			a.Passes = ps
		})
		for _, of := range []string{"/api/waves/night", "/api/app-groups/shop"} {
			is(fmt.Sprint("quiet from ", c.from), of+night, "00:05 of 04:00"+c.night)
			is(fmt.Sprint("too late, quiet from ", c.from), of+late, soLate+c.late)
		}
	}
	f.with(func(m *Manager) { a.Passes[1].Seconds = 7 * 3600 })
	is("nothing is offered that makes it later still", "/api/waves/night"+night, "05:05 of 04:00, 65 min late, longest alpha 435")

	// Of a plan for those that are ready now.
	f.with(func(m *Manager) { a.AppGroup, b.AppGroup, a.State = "", "", "failed" })
	is("only bravo is ready", "/api/waves/night"+night+"&only_ready=1", "22:35 of 04:00")
	f.with(func(m *Manager) { m.Nodes[b.Receiver].LastSeen = time.Now().Add(-time.Hour) })
	is("and its new VM is silent", "/api/waves/night"+night+"&only_ready=1", "nothing")
}
