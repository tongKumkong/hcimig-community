package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// A first copy with a start time waits for it, whoever orders it, and begins by itself then.
// Nothing of it is left after that: the next copies are as ever.
func TestAFirstCopyThatHasAStartTime(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.now = time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	m.Options.CopiesPerHost = 16
	at := func(hours int) *time.Time { a := w.now.Add(time.Duration(hours) * time.Hour); return &a }
	order := func(j *Job, arg string) {
		t.Helper()
		m.mu.Unlock()
		err := m.Action(j.ID, "sync", arg)
		m.mu.Lock()
		if err != nil {
			t.Fatal(err)
		}
	}
	const line = "waits: its first copy is to start at 20:00 UTC; this copy starts by itself then"
	tonight, now, moved, gone := w.job("tonight", "esx01"), w.job("now", "esx01"), w.job("moved", "esx01"), w.job("gone", "esx01")
	for _, j := range []*Job{tonight, now, moved, gone} {
		j.FirstCopyAt = at(5)
		order(j, "")
		if j.State != "ready" || j.QueueFor != timesWait || j.Detail != line || !strings.Contains(logOf(j), "this copy "+line) {
			t.Fatalf("%s: %s %q", j.ID, j.State, j.Detail)
		}
		if u := m.queueUntil(j); u == nil || !u.Equal(*at(5)) {
			t.Errorf("%s: until %v", j.ID, u)
		}
	}
	order(now, "now")
	if now.State != "syncing" || now.FirstCopyAt != nil {
		t.Errorf("a person has it start now: %s %v", now.State, now.FirstCopyAt)
	}
	set := func(j *Job, arg string) {
		t.Helper()
		if err := m.setSettings(j, settingsBy(arg, "anna", nil)); err != nil {
			t.Fatal(err)
		}
		m.queueTick()
	}
	set(moved, `{"first_copy_at":"2026-12-12T01:00:00+07:00"}`)
	if moved.Detail != "waits: its first copy is to start at 2026-12-11 18:00 UTC; this copy starts by itself then" ||
		!strings.Contains(logOf(moved), "settings changed, from the next copy: its first copy does not begin before 2026-12-11 18:00 UTC") {
		t.Errorf("another time: %q %v", moved.Detail, moved.Log)
	}
	set(gone, `{"first_copy_at":null}`)
	if gone.State != "syncing" || !strings.Contains(logOf(gone), "its first copy begins at once") {
		t.Errorf("no time any more: %s %q %v", gone.State, gone.Detail, gone.Log)
	}
	w.clockTo("19:59")
	m.queueTick()
	if tonight.State != "ready" {
		t.Error("a minute before")
	}
	w.clockTo("20:00")
	m.queueTick()
	if tonight.State != "syncing" || tonight.FirstCopyAt != nil || moved.State != "ready" || !strings.Contains(logOf(tonight), "the time has come: the copy starts") {
		t.Fatalf("at 20:00: %s %q, the other %s", tonight.State, tonight.Detail, moved.State)
	}

	// It fell into a time without copies: it begins when both let it.
	w.set(timesAll, "", noCopiesFrom("17:00", "23:00", ""))
	m.queueTick()
	if moved.Detail != "waits: no copies until 2026-12-11 23:00 UTC (Times and speed of all copies); this copy starts by itself then" {
		t.Errorf("both: %q", moved.Detail)
	}
	// A cutover that is planned for soon after it leaves it as it is: a person gave both. One that is
	// planned for before it needs its copy before.
	w.set(timesAll, "", nil)
	soon, before := w.job("soon", "esx01"), w.job("before", "esx01")
	for j, plan := range map[*Job]time.Duration{soon: 30 * time.Minute, before: -time.Hour} {
		j.FirstCopyAt = at(48)
		t := j.FirstCopyAt.Add(plan)
		j.CutoverPlan = &t
	}
	if n, in := m.noCopies(soon, w.now); !in || !n.until.Equal(*at(48)) || len(n.by) != 0 {
		t.Errorf("a cutover half an hour after the start time: %v until %v", in, n.until)
	}
	if _, in := m.noCopies(before, w.now); in {
		t.Error("a cutover an hour before the start time waits for its first copy")
	}
	// Only the start time gives way to it, not a time without copies that is over long before it.
	w.set(timesAll, "", noCopiesFrom("17:00", "23:00", ""))
	if n, in := m.noCopies(before, w.now); !in || !n.until.Equal(w.now.Add(3*time.Hour)) || len(n.by) != 1 {
		t.Errorf("at 20:00, in a time without copies, with the cutover two days later: %v until %v", in, n.until)
	}
	// A cutover does not wait for it.
	cut := w.job("cut", "esx01")
	cut.FirstCopyAt, cut.ThenCutover = at(5), true
	if _, in := m.noCopies(cut, w.now); in {
		t.Error("a cutover waits for the time of a first copy")
	}
}

// What a person sets for a machine that is copied holds for that copy, where its program can do
// it; the record says which.
func TestWhatIsSetWhileACopyRuns(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	a, old := w.copyFrom("vc-a", 900000, false), w.copyFrom("vc-a", 900000, true)
	for _, c := range []struct {
		arg         string
		newer, late string
	}{
		{`{"limit_mbps":40}`, "settings changed, also for the copy that runs: ", "settings changed, from the next copy (the one running goes on as it started): "},
		{`{"times":{"rest":"limit","mbps":30}}`, "settings changed, also for the copy that runs: times and speed: at most 30 Mbit/s", "settings changed, from the next copy (the one running goes on as it started): times and speed: at most 30 Mbit/s"},
		{`{"times":{"rest":"limit","mbps":20},"no_compress":true}`, "settings changed, from the next copy (the one running goes on as it started, but for its speed): ", "settings changed, from the next copy (the one running goes on as it started): "},
		{`{"no_compress":false}`, "settings changed, from the next copy (the one running goes on as it started): ", "settings changed, from the next copy (the one running goes on as it started): "},
	} {
		for _, f := range []*flow{a, old} {
			if err := m.setSettings(f.j, c.arg); err != nil {
				t.Fatal(err)
			}
			want := c.newer
			if f == old {
				want = c.late
			}
			if l := f.j.Log[len(f.j.Log)-1]; !strings.Contains(l, want) {
				t.Errorf("%s:\n got %s\nwant %s", c.arg, l, want)
			}
		}
	}
	w.pass(4, nil)
	if w.goes(a) != 20000 || w.goes(old) != 900000 {
		t.Errorf("%s", w.rates())
	}
	if v := m.speedNow(a.j); v == nil || v.Do != doLimit || v.Mbps != 20 || v.Kind != timesMachine || v.Later || v.With != 0 || v.Until != nil {
		t.Errorf("%+v", v)
	}
	if v := m.speedNow(old.j); v == nil || !v.Later || v.Mbps != 20 {
		t.Errorf("%+v", v)
	}
}

// What the machine's page says of the speed: of those that say something, the one that holds.
func TestWhatIsShownOfTheSpeedNow(t *testing.T) {
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Waves = map[string]*Wave{"W1": {Name: "W1"}}
	show := func(j *Job) string {
		v := m.speedNow(j)
		if v == nil {
			return "-"
		}
		s := strings.TrimSpace(fmt.Sprintf("%s %d %s %s", v.Do, v.Mbps, v.Kind, v.Name))
		if v.Until != nil {
			s += " until " + v.Until.Format("15:04")
		}
		if v.With > 0 {
			s += fmt.Sprintf(", %g of it, %d copies", v.Part, v.With)
		}
		if v.Stands {
			s += ", stands"
		}
		if v.By != nil {
			s += " by " + whoSays(v.By)
		}
		return s
	}
	f := w.copyFrom("vc-a", 900000, false)
	next := w.job("next", "esx09")
	next.Origin, next.Wave = f.j.Origin, "W1"
	is := func(step, runs, waits string) {
		t.Helper()
		w.pass(20, nil)
		if got := show(f.j); got != runs {
			t.Errorf("%s: %q, want %q", step, got, runs)
		}
		if got := show(next); got != waits {
			t.Errorf("%s, of the one that does not run: %q, want %q", step, got, waits)
		}
	}
	is("nobody says anything", "-", "-")
	w.set(timesAll, "", say("auto; 13:00-14:00 limit 100"))
	is("it holds later", "auto 0 all until 13:00", "auto 0 all until 13:00")
	w.set(timesSource, "vc-a", say("full; 12:00-15:00 limit 60"))
	is("of its source", "limit 60 source vc-a until 15:00, 60 of it, 1 copies", "limit 60 source vc-a until 15:00")
	w.set(timesWave, "W1", say("limit 20"))
	is("of its wave", "limit 60 source vc-a until 15:00, 60 of it, 1 copies", "limit 20 wave W1")
	w.copyFrom("vc-a", 900000, false)
	is("one of two", "limit 60 source vc-a until 15:00, 30 of it, 2 copies", "limit 20 wave W1")
	w.set(timesAll, "", say("auto; 12:00-14:00 none"))
	is("no copies", "none 0 all until 14:00, stands", "none 0 all until 14:00")
	w.set(timesSource, "vc-a", say("auto; 14:00-15:00 none"))
	is("nor at its source after that", "none 0 source vc-a until 15:00, stands by vc-a and all copies", "none 0 source vc-a until 15:00 by vc-a and all copies")
	w.set(timesAll, "", nil)
	w.set(timesSource, "vc-a", say("auto; 12:00-14:00 none"))
	is("only its source says something", "none 0 source vc-a until 14:00, stands", "none 0 source vc-a until 14:00")
	f.j.State = "done"
	if got := show(f.j); got != "-" {
		t.Errorf("a machine that is done: %q", got)
	}
}

// How long a copy still takes counts the times in which it stands and the limits that come.
func TestHowLongACopyStillTakesWithItsTimes(t *testing.T) {
	const hour = 3600
	for _, c := range []struct {
		name  string
		times string  // of its source
		all   string  // of everything
		kbps  float64 // how fast it goes, 0: not known
		free  float64 // how fast it was before
		left  int64   // seconds at the speed of now
		want  int64
	}{
		{"nothing is set", "", "", 100000, 100000, 10 * hour, 10 * hour},
		{"it ends before", "auto; 22:00-04:00 none", "", 100000, 100000, 9 * hour, 9 * hour},
		{"a night in between", "auto; 22:00-04:00 none", "", 100000, 100000, 12 * hour, 18 * hour},
		{"two of them", "auto; 22:00-04:00 none", "", 100000, 100000, 30 * hour, 42 * hour},
		{"nothing is known of its speed", "auto; 22:00-04:00 none", "", 0, 0, 12 * hour, 18 * hour},
		{"slower later", "auto; 18:00-24:00 limit 50", "", 100000, 100000, 8 * hour, 10 * hour},
		{"faster later, as it was before", "auto; 12:00-14:00 limit 50", "", 50000, 100000, 10 * hour, 6 * hour},
		{"faster later, that is not known", "auto; 12:00-14:00 limit 50", "", 50000, 0, 10 * hour, 10 * hour},
		{"it is over in the slow time", "auto; 12:00-14:00 limit 50", "", 50000, 100000, hour, hour},
		{"two say something", "auto; 14:00-16:00 none", "auto; 17:00-18:00 none", 100000, 100000, 4 * hour, 7 * hour},
		{"no time is left", "none; 11:00-12:30 auto", "auto; 10:00-13:00 none", 100000, 100000, 2 * hour, 0},
		{"it is nearly over by then", "auto; 21:55-04:00 none", "", 100000, 100000, 10 * hour, 10 * hour},
		{"it is nearly over, and that time has come", "auto; 12:00-14:00 none", "", 100000, 100000, 600, 600},
		{"a limit begins shortly before its end", "auto; 21:55-23:30 limit 10", "", 100000, 100000, 10 * hour, 9*hour + 3300 + 3000},
		{"it is not, and stands", "auto; 12:00-14:00 none", "", 100000, 100000, 900, 2*hour + 900},
	} {
		w := newSpeedWorld(t)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if c.times != "" {
				w.set(timesSource, "vc-a", say(c.times))
			}
			if c.all != "" {
				w.set(timesAll, "", say(c.all))
			}
			j := w.copyFrom("vc-a", 900000, false).j
			j.Passes[0].Start = w.now.Add(-time.Hour)
			s := m.speedOf(j)
			s.kbps, s.free = c.kbps, c.free
			const size = int64(100 << 30)
			j.Progress = &transfer.Progress{Phase: "syncing", TotalDone: size / 2, TotalSize: size}
			j.leftPass, j.progPass = j.PassNo, j.PassNo
			j.leftAt = []leftSample{{at: w.now.Add(-time.Minute), done: size/2 - (size/2)*60/c.left}, {at: w.now, done: size / 2}}
			is, got := j.leftS(w.now), m.leftFor(j, w.now)
			if d := got - c.want; is == 0 || d < -c.want/50 || d > c.want/50 {
				t.Errorf("%s: %d s (%d s at the speed of now), want %d", c.name, got, is, c.want)
			}
		}()
	}
}

// A copy that all but stands still for a time without copies goes on as fast as it was before:
// how slowly it goes now says nothing of when it is ready. One that copies all the same in such a
// time takes no longer because of it.
func TestHowLongACopyThatStandsStillTakes(t *testing.T) {
	const kbps, hour = 100000, 3600
	const size = int64(kbps * wirePart * 1000 / 8 * 12 * hour) // twelve hours at that speed
	for _, c := range []struct {
		name, times string
		at          string // it began at 12:50, and is asked then
		want        int64
	}{
		{"it stands", "auto; 13:00-20:00 none", "13:30", 6*hour + 1800 + 12*hour - 600},
		{"it goes on after that", "auto; 13:00-13:30 none", "13:40", 12*hour - 1200},
		{"it stands, and a limit comes after that", "auto; 13:00-20:00 none; 20:00-24:00 limit 50", "13:30", 6*hour + 1800 + 14*hour - 600},
		{"a limit held it before", "limit 50; 13:00-20:00 none", "13:30", 6*hour + 1800 + 17*hour + 7*hour + 7*hour - 600}, // and the next day
		{"a person had it start in such a time", "auto; 12:00-20:00 none", "13:30", 12*hour - 2400},
	} {
		w := newSpeedWorld(t)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			w.set(timesAll, "", say(c.times))
			w.clockTo(c.at)
			until := w.now
			w.now = time.Date(2026, 12, 10, 12, 50, 0, 0, time.UTC)
			f := w.copyFrom("vc-a", kbps, false)
			f.quiet = true // it reports here
			n := m.Nodes[f.j.SourceNode]
			n.Secret = "s"
			w.pass(int(until.Sub(w.now).Seconds()), func(s int) {
				if s%3 > 0 {
					return
				}
				is, done := f.told.At(w.now.Sub(f.at)), int64(f.sent*wirePart*1000/8)
				r := &Report{Job: f.j.ID, Pass: f.j.PassNo, Speed: &is, Progress: &transfer.Progress{Phase: "syncing", TotalDone: done, TotalSize: size, WireBytes: done, Link: &transfer.LinkUse{}}}
				if f.held {
					r.Progress.Link.Limited, f.held = 100, false
				}
				m.mu.Unlock()
				err := m.report(n.ID, "s", r)
				m.mu.Lock()
				if err != nil {
					t.Error(err)
				}
				if a := m.speedSays(f.j); a != nil {
					f.told, f.at = *a, w.now
				}
			})
			if got := m.leftFor(f.j, w.now); got < c.want*97/100 || got > c.want*103/100 {
				t.Errorf("%s: %d s are left, want %d", c.name, got, c.want)
			}
		}()
	}
}

// What a first copy comes to is asked before anything is set: for one machine with all that
// holds for it, and for all of a source; an operator only within what they may use.
func TestTimesAreAskedBeforeTheyAreSet(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	m, srv := testManager(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) // a Thursday
	m.mu.Lock()
	m.now = func() time.Time { return now }
	for _, c := range []string{"vc-a", "vc-b"} {
		m.Conns[c] = &Connection{Name: c, Kind: "vsphere", URL: "https://" + c + ".example"}
	}
	for _, d := range []string{"hci-a", "hci-b"} {
		m.Dests[d] = &Destination{Name: d, Driver: "auto-test"}
	}
	for i, c := range []string{"vc-a", "vc-a", "vc-b"} {
		n := mapNode(m, fmt.Sprint("n", i+1), fmt.Sprint("app-", i+1), &Origin{Site: "local", Connection: c})
		n.Machine.Disks = []inventory.Disk{{Name: "sda", Size: 300 << 30, Free: 100 << 30, Boot: true}, {Name: "sdb", Size: 800 << 30}}
	}
	m.Jobs["j2"] = &Job{ID: "j2", Name: "app-2", SourceNode: "n2", Origin: m.Nodes["n2"].Origin, State: "ready", Destination: "hci-a", LimitMbps: 10}
	m.Nodes["n2"].JobID = "j2"
	m.mu.Unlock()
	apiPost(t, m, srv.URL+"/api/waves", `{"name":"w-a","limit_mbps":80}`)
	apiPost(t, m, srv.URL+"/api/waves", `{"name":"w-b","limit_mbps":5}`)
	for _, body := range []string{
		`{"for":"source","name":"vc-a","times":{"rest":"none","rows":[{"from":"20:00","to":"06:00","do":"limit","mbps":100}]}}`,
		`{"for":"destination","name":"hci-b","times":{"rest":"limit","mbps":7}}`,
	} {
		if code, b := apiPost(t, m, srv.URL+"/api/times", body); code != 200 {
			t.Fatal(code, string(b))
		}
	}
	const pw = "a long enough secret"
	apiPost(t, m, srv.URL+"/api/accounts", `{"name":"noi","role":"operator","password":"`+pw+`","scope":{"connections":["vc-a"],"destinations":["hci-a"],"waves":["w-a"]}}`)
	apiPost(t, m, srv.URL+"/api/accounts", `{"name":"vera","role":"read-only","password":"`+pw+`"}`)
	who := map[string]string{"admin": m.Admin, "noi": login(t, srv.URL, "noi", pw), "vera": login(t, srv.URL, "vera", pw)}
	type question struct {
		who, body string
		want      string // the code, what it says of the copy, and who holds
	}
	ask := func(c question) {
		t.Helper()
		code, b := asTok(t, "POST", srv.URL+"/api/times/ask", who[c.who], c.body)
		got := fmt.Sprint(code, " ")
		var out struct {
			Error string
			TimesAnswer
		}
		if err := json.Unmarshal([]byte(b), &out); err != nil {
			t.Fatal(c.body, err)
		}
		if got += out.Error; code == 200 {
			f := out.FirstCopy
			switch {
			case f == nil:
				got += "nothing"
			case f.Never:
				got += transfer.Human(f.Bytes) + " never"
			default:
				got += strings.TrimSpace(transfer.Human(f.Bytes) + " " + f.By)
				if f.StartAt != nil {
					got += " from " + f.StartAt.Format("15:04")
				}
				for _, r := range f.At {
					got += r.At.Format(", Mon 15:04")
					if r.Spells > 1 {
						got += fmt.Sprintf(" %d %s", r.Spells, map[bool]string{true: "nights", false: "times"}[r.Nights])
					}
				}
			}
			if out.Machines > 0 {
				got += fmt.Sprintf(" %d machines", out.Machines)
			}
			var by []string
			for _, h := range out.Holds {
				by = append(by, h.For+" "+h.Name)
			}
			got += " | " + strings.Join(by, ", ")
		}
		if strings.TrimSpace(got) != c.want && !(code != 200 && strings.HasPrefix(got, c.want)) {
			t.Errorf("%s, %s:\n got %s\nwant %s", c.who, c.body, got, c.want)
		}
	}
	for _, c := range []question{
		{"admin", `{"node":"n1"}`, "200 1000.0 GiB limit from 20:00, Sun 01:07 3 nights | source vc-a"},
		{"admin", `{"node":"n1","disks":["sda"]}`, "200 200.0 GiB limit from 20:00, Fri 01:01 | source vc-a"},
		{"admin", `{"node":"n1","disks":["sda"],"wave":"w-a"}`, "200 200.0 GiB limit from 20:00, Fri 02:16 | wave w-a, source vc-a"},
		{"admin", `{"node":"n1","empty_disks":["sdb"],"times":{"rest":"limit","mbps":50}}`, "200 200.0 GiB limit from 20:00, Fri 06:02 | source vc-a"},
		{"admin", `{"node":"n1","disks":["sda"],"times":{"rest":"limit","mbps":50}}`, "200 200.0 GiB limit from 20:00, Fri 06:02 | source vc-a"},
		{"admin", `{"node":"n1","disks":["sda"],"first_copy_at":"2026-12-11T22:00:00Z"}`, "200 200.0 GiB limit from 22:00, Sat 03:01 | source vc-a"},
		{"admin", `{"node":"n1","times":{"rest":"none","rows":[{"from":"08:00","to":"18:00"}]}}`, "200 1000.0 GiB never | source vc-a"},
		{"admin", `{"node":"n1","disks":["sda"],"destination":"hci-b"}`, "200 200.0 GiB limit from 20:00, Thu 21:45 8 nights | source vc-a, destination hci-b"},
		{"admin", `{"node":"n3","destination":"hci-a"}`, "200 nothing |"},
		{"admin", `{"node":"n3","destination":"hci-a","times":{"rest":"auto"}}`, "200 1000.0 GiB |"},
		{"admin", `{"node":"n3","disks":["sda"],"times":{"rest":"none","rows":[{"from":"08:00","to":"12:00","do":"limit","mbps":50}]}}`, "200 200.0 GiB limit, Sat 11:02 3 times |"}, // by day
		{"admin", `{"job":"j2","times":{"rest":"limit","mbps":10}}`, "200 1000.0 GiB limit from 20:00, Mon 21:10 26 nights | source vc-a"},
		{"admin", `{"for":"source","name":"vc-a","times":{"rest":"limit","mbps":1000}}`, "200 1000.0 GiB limit, Thu 11:30 1 machines |"}, // the one that is set up
		{"admin", `{"for":"source","name":"vc-b","times":{"rest":"limit","mbps":1000}}`, "200 nothing |"},
		{"admin", `{"for":"destination","name":"hci-b","times":{"rest":"limit","mbps":1000}}`, "200 nothing |"},
		{"admin", `{"for":"all"}`, "200 nothing 1 machines |"},
		{"admin", `{"node":"n9"}`, "404 no such machine"},
		{"admin", `{"job":"j9"}`, "404 no such job"},
		{"admin", `{"node":"n1","times":{"rest":"none"}}`, "400 this leaves no time for copies"},
		{"noi", `{"node":"n1","disks":["sda"],"wave":"w-a","destination":"hci-a"}`, "200 200.0 GiB limit from 20:00, Fri 02:16 | wave w-a, source vc-a"},
		{"noi", `{"node":"n1","disks":["sda"],"wave":"w-b","destination":"hci-b"}`, "200 200.0 GiB limit from 20:00, Fri 01:01 | source vc-a"}, // not theirs: nothing is said of them
		{"noi", `{"job":"j2"}`, "200 1000.0 GiB limit from 20:00, Sun 01:07 3 nights | source vc-a"},
		{"noi", `{"node":"n3"}`, "404 no such machine"},
		{"noi", `{"for":"source","name":"vc-a"}`, "403 your account noi may ask for one machine only"},
		{"vera", `{"node":"n1"}`, "403 "},
	} {
		ask(c)
	}
	m.mu.Lock()
	if j := m.Jobs["j2"]; j.LimitMbps != 10 || j.Times != nil || len(m.Jobs) != 1 {
		t.Errorf("asking changed something: %+v", j)
	}
	// One that is copied now takes its part of a limit. It is of a source that noi may not see.
	m.Jobs["j3"] = &Job{ID: "j3", Name: "app-3", SourceNode: "n3", Origin: m.Nodes["n3"].Origin, State: "syncing", PassNo: 1, Passes: []Pass{{Start: now}}, Destination: "hci-b",
		Progress: &transfer.Progress{TotalSize: 1000 << 30, TotalDone: 750 << 30}}
	m.Nodes["n3"].JobID = "j3"
	m.speedAnew()
	n := mapNode(m, "n4", "app-4", m.Nodes["n3"].Origin)
	n.Machine.Disks = m.Nodes["n1"].Machine.Disks
	m.mu.Unlock()
	ask(question{"admin", `{"node":"n4","disks":["sda"],"destination":"hci-b"}`, "200 200.0 GiB limit, Wed 08:31 | destination hci-b"}) // 3.5 of 7 Mbit/s
	ask(question{"admin", `{"job":"j3"}`, "200 1000.0 GiB limit, Mon 02:42 | destination hci-b"})                                       // the rest, at 7
	ask(question{"noi", `{"job":"j3"}`, "404 no such job"})
	ask(question{"admin", `{"for":"all","times":{"rest":"limit","mbps":1000}}`, "200 1.2 TiB limit, Thu 12:08 2 machines |"})
	// A machine that was copied once, and one that is done, have no first copy before them.
	m.mu.Lock()
	m.Jobs["j2"].Passes, m.Jobs["j3"].State = []Pass{{OK: true}}, "done"
	m.mu.Unlock()
	ask(question{"admin", `{"job":"j2"}`, "200 nothing | source vc-a"})
	ask(question{"admin", `{"for":"all","times":{"rest":"limit","mbps":1000}}`, "200 nothing |"})
}

// Machines are set up with their times, one by one and many at once. What is wrong with them is
// said once, before anything is made.
func TestMachinesAreSetUpWithTimes(t *testing.T) {
	m, srv := testManager(t)
	now := time.Now()
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	n := mapNode(m, "n1", "app-1", &Origin{Site: "local"})
	n.Machine.Disks = []inventory.Disk{{Name: "sda", Size: 10 << 30, Boot: true}}
	m.mu.Unlock()
	at := now.Add(5 * time.Hour).UTC().Truncate(time.Second)
	const rows = `"times":{"rest":"auto","rows":[{"from":"8:00","to":"18:00","do":"limit","mbps":50}]}`
	for body, want := range map[string]string{
		`{"source_node":"n1","destination":"hci-a","limit_mbps":5,` + rows + `}`:                        "times: it says the limit and the priority too",
		`{"source_node":"n1","destination":"hci-a","params":{"copy_priority":"normal"},` + rows + `}`:   "times: it says the limit and the priority too",
		`{"source_node":"n1","destination":"hci-a","times":{"rest":"auto","rows":[{"from":"8:00"}]}}`:   "times: row 1: to: ",
		`{"source_node":"n1","destination":"hci-a","times":{"rest":"none"}}`:                            "times: this leaves no time for copies",
		`{"source_node":"n1","destination":"hci-a","times":{"rest":"auto"},"first_copy_at":"at eight"}`: "parsing time",
	} {
		if code, b := apiPost(t, m, srv.URL+"/api/jobs", body); code != 400 || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %s", body, code, b)
		}
	}
	code, out := timesPost(t, m, srv.URL+"/api/jobs", "POST", fmt.Sprintf(`{"source_node":"n1","destination":"hci-a","first_copy_at":%q,%s}`, at.Format(time.RFC3339), rows), "Asia/Bangkok")
	if code != 200 {
		t.Fatal(code, out)
	}
	id, _ := out["id"].(string)
	m.mu.Lock()
	j := m.Jobs[id]
	m.mu.Unlock()
	if j == nil {
		t.Fatal(out)
	}
	m.mu.Lock()
	if w := j.times().Words(); w != "every day 08:00-18:00 at most 50 Mbit/s, the rest of the time automatic (Asia/Bangkok)" || j.FirstCopyAt == nil || !j.FirstCopyAt.Equal(at) ||
		!strings.Contains(logOf(j), "times and speed of its copies: "+w) || !strings.Contains(logOf(j), "it begins at ") {
		t.Errorf("%s, %v: %v", w, j.FirstCopyAt, j.Log)
	}
	m.mu.Unlock()
	_, b := apiDo(t, m, "GET", srv.URL+"/api/jobs/"+j.ID, "")
	if s := string(b); !strings.Contains(s, `"times":{"rest":"auto","rows":[{"from":"08:00","to":"18:00","do":"limit","mbps":50}],"zone":"Asia/Bangkok"`) || !strings.Contains(s, `"first_copy_at":"`+at.Format(time.RFC3339)) || !strings.Contains(s, `"speed_now":{`) {
		t.Errorf("the job as it is shown: %s", s)
	}

	var calls int32
	var vms []vmRow
	for _, ref := range []string{"vm-1", "vm-2", "vm-3"} {
		vms = append(vms, vmRow{Ref: ref, Name: "web-" + ref, Power: "poweredOn", Origin: &Origin{Cluster: "A"}})
	}
	connKinds["times-test"] = listKind{rows: &vms, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "times-test") })
	m.mu.Lock()
	m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "times-test", URL: "https://vc.example/sdk", password: "x"}
	m.mu.Unlock()
	m.attachFn = func(c *Connection, ref, name string) error {
		go m.register(&RegisterReq{Kind: "agent", Name: name, SourceURL: c.URL, VMRef: ref, Machine: &inventory.Machine{Platform: "vmware", OS: "Debian",
			Firmware: "bios", CPUs: 1, MemoryMB: 512, Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}, "127.0.0.1")
		return nil
	}
	const many = `{"connection":"vc-a","select":{"cluster":"A"},"setup":{"destination":"hci-a",`
	if code, b := apiPost(t, m, srv.URL+"/api/jobs/batch", many+`"times":{"rest":"none"}}}`); code != 400 || !strings.Contains(string(b), "times: this leaves no time for copies") {
		t.Errorf("many with a setting that is wrong: %d %s", code, b)
	}
	if code, out = timesPost(t, m, srv.URL+"/api/jobs/batch", "POST", fmt.Sprintf(`%s"first_copy_at":%q,%s}}`, many, at.Format(time.RFC3339), rows), "Asia/Bangkok"); code != 202 {
		t.Fatal(code, out)
	}
	set := func() (n int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, j := range m.Jobs {
			if connOf(j) == "vc-a" && j.FirstCopyAt != nil && j.FirstCopyAt.Equal(at) && strings.HasPrefix(j.times().Words(), "every day 08:00-18:00 at most 50 Mbit/s") && j.times().Zone == "Asia/Bangkok" {
				n++
			}
		}
		return n
	}
	for end := time.Now().Add(10 * time.Second); set() < len(vms) && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	if n := set(); n != len(vms) {
		t.Errorf("%d of %d machines have the times that they were added with", n, len(vms))
	}
}

// The way through the manager is that of the copy: when nobody comes before it any more, the
// manager's end of it does not give way either, and back.
func TestTheRelayGoesTheWayOfItsCopy(t *testing.T) {
	for _, c := range []struct {
		full  bool
		hello string
		want  proto.Manner
	}{
		{false, `{}`, proto.GiveWay},
		{true, `{}`, proto.TakeAll},
		{false, `{"final":true}`, proto.GiveHalf},
		{true, `{"final":true}`, proto.TakeAll},
		{false, `not json`, proto.GiveWay},
	} {
		if got := relayShares(c.full, []byte(c.hello)); got != c.want {
			t.Errorf("full %v, %s: %v, want %v", c.full, c.hello, got, c.want)
		}
	}
	w := newSpeedWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("db", "esx01")
	j.Origin = &Origin{Connection: "vc-a"}
	if m.takesAll(j) || m.takesAll(nil) {
		t.Error("nobody has said so")
	}
	w.set(timesSource, "vc-a", say("auto; 13:00-14:00 full"))
	if m.takesAll(j) {
		t.Error("not yet")
	}
	w.clockTo("13:00")
	if !m.takesAll(j) {
		t.Error("full speed of its source")
	}
	j.Times = say("auto")
	if m.takesAll(j) {
		t.Error("its own comes first")
	}
}

// A first copy that was given a start time starts then: also on a machine for which none had been
// ordered, and when the source is not there at the moment in which its new VM reports in. One that
// a person took back does not.
func TestAFirstCopyStartsAtItsStartTime(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.now = time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	m.Options.CopiesPerHost = 16
	tonight := w.now.Add(5 * time.Hour)
	set, late, hand, back, over := w.job("set", "esx01"), w.job("late", "esx01"), w.job("hand", "esx01"), w.job("back", "esx01"), w.job("over", "esx01")
	const arg = `{"first_copy_at":"2026-12-10T20:00:00Z"}`
	if err := m.setSettings(set, settingsBy(arg, "anna", nil)); err != nil {
		t.Fatal(err)
	}
	// Three whose new VM reports in: one of "Save and start" whose source is away at the moment, two
	// whose VM a person has made. The time of one is over by then.
	past := w.now.Add(-time.Hour)
	late.AutoStart, late.FirstCopyAt, hand.FirstCopyAt, over.FirstCopyAt = true, &tonight, &tonight, &past
	m.Nodes["s-late"].LastSeen = time.Now().Add(-time.Hour)
	for _, j := range []*Job{late, hand, over} {
		j.State = "provisioned"
		m.bind(j, m.Nodes[j.Receiver])
	}
	m.Nodes["s-late"].LastSeen = time.Now()
	if err := m.setSettings(back, settingsBy(arg, "anna", nil)); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	err := m.Action("back", "stop", "")
	m.mu.Lock()
	if err != nil || back.QueuedAt != nil || back.FirstCopyAt != nil {
		t.Errorf("taken back: %v, waits since %v for %v", err, back.QueuedAt, back.FirstCopyAt)
	}
	m.bind(back, m.Nodes[back.Receiver]) // its new VM was started again
	for _, c := range []struct {
		at   string
		want string
	}{{"19:59", ""}, {"20:00", "hand late set"}} {
		w.clockTo(c.at)
		m.queueTick()
		var run []string
		for _, j := range []*Job{back, hand, late, over, set} {
			if j.State == "syncing" {
				run = append(run, j.ID)
			}
		}
		if got := strings.Join(run, " "); got != c.want {
			t.Errorf("at %s these are copied: %q, want %q", c.at, got, c.want)
		}
	}
}

// What keeps a copy from starting when its time has come stands on the machine, not that it starts
// by itself.
func TestACopyThatCannotStartWhenItsTimeHasCome(t *testing.T) {
	w := hoursWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("web", "esx01")
	w.clockTo("23:00")
	w.start(j)
	if j.Detail != hoursUntil4 {
		t.Fatal(j.Detail)
	}
	j.EmptyDisks = []string{"sdb"} // its programs are too old for that
	w.clockTo("04:00")
	m.queueTick()
	if j.QueuedAt != nil || j.State != "ready" || !strings.HasPrefix(j.Detail, "the copy that waited could not be started: ") {
		t.Errorf("%s %v %q %v", j.State, j.QueuedAt, j.Detail, j.Log)
	}
}
