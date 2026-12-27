package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// inZone runs the test that calls it in a program of its own for each of these zones: time.Local is
// read all the time, also by what other tests left running. here: this is one of these programs.
func inZone(t *testing.T, hours ...int) (zone int, here bool) {
	t.Helper()
	if z, err := strconv.Atoi(os.Getenv("HCIMIG_TEST_ZONE")); err == nil {
		time.Local = time.FixedZone("", z*3600)
		return z, true
	}
	for _, z := range hours {
		c := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		c.Env = append(os.Environ(), "HCIMIG_TEST_ZONE="+strconv.Itoa(z))
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("zone %+d: %v\n%s", z, err, out)
		}
	}
	return 0, false
}

// Whoever plans a cutover is told when that time is among the busiest hours, and the command for a
// quieter one; without a time ctl says what is planned and in which hours least changes. The order
// itself is sent all the same.
func TestCtlSaysWhatIsKnownOfTheTimeForACutover(t *testing.T) {
	if _, here := inZone(t, 7); !here {
		return
	}
	const quiet = `"days":6,"machines":%d,"least":{"from":"2026-12-26T20:00:00Z","to":"2026-12-26T22:00:00Z","bytes":41943040%s},"most":{"from":"2026-12-27T14:00:00Z","to":"2026-12-27T16:00:00Z","bytes":9663676416}`
	changes, planned := "", ""
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/cutover-time"):
			got = append(got, r.URL.Path+"?"+r.URL.Query().Get("at"))
			if changes == "none" { // a manager of before
				w.WriteHeader(404)
			}
			w.Write([]byte(`{"at":"2026-12-26T10:00:00Z"` + changes + `}`))
		case r.Method == "POST":
			b, _ := io.ReadAll(r.Body)
			got = append(got, r.URL.Path+" "+r.URL.Query().Get("arg")+strings.TrimSpace(string(b)))
			w.Write([]byte(`{}`))
		default:
			w.Write([]byte(`{"id":"j1","name":"web01"` + planned + `}`))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	said := func(args ...string) string {
		t.Helper()
		got = nil
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		was := os.Stderr
		os.Stderr = w
		out := stdoutOf(t, func() { ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...)) })
		os.Stderr = was
		w.Close()
		b, _ := io.ReadAll(r)
		return string(b) + out
	}
	is := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	sent := func() string { return strings.Join(got, " | ") }

	one, many := fmt.Sprintf(quiet, 1, ""), fmt.Sprintf(quiet, 12, `,"busy":["odd"]`)
	const take = `,"take":"2026-12-26T20:00:00Z"`
	changes = `,"changes":{` + one + `}` + take
	is("nothing planned", said("plan", "web01"), "no cutover of web01 is planned: hcimig ctl plan web01 \"YYYY-MM-DD HH:MM\"\n"+
		"least changes on it Sun 2026-12-27 03:00 to 05:00, about 40.0 MiB an hour; most changes Sun 2026-12-27 21:00 to 23:00, about 9.0 GiB an hour (seen by the copies of 6 day(s))\na better time: hcimig ctl plan web01 \"2026-12-27 03:00\"\n")
	is("asked for now", sent(), "/api/jobs/j1/cutover-time?")
	planned = `,"cutover_plan":"2026-12-27T15:00:00Z"`
	is("planned", strings.SplitN(said("plan", "web01"), "\n", 2)[0], "the cutover of web01 is planned for 2026-12-27 22:00")
	was := planned
	planned += `,"plan_needs":{"side":"source","until":"2026-12-27T16:00:00Z"}`
	is("planned, and its source is away", strings.Join(strings.SplitN(said("plan", "web01"), "\n", 3)[:2], "\n"),
		"the cutover of web01 is planned for 2026-12-27 22:00\nits source is not reporting in: it starts only when the source does, at the latest at 2026-12-27 23:00")
	for ends, says := range map[string]string{
		"2026-12-27T15:20:00Z": "it starts after the copy that runs, at about 2026-12-27 22:20",
		"2026-12-27T17:40:00Z": "the copy that runs takes until about 2026-12-28 00:40, and the cutover does not start by itself after 2026-12-27 23:00: plan another time",
	} {
		planned = was + `,"plan_needs":{"side":"copy","until":"2026-12-27T16:00:00Z","ends":"` + ends + `"}`
		is("a copy runs until "+ends, strings.Split(said("plan", "web01"), "\n")[1], says)
	}
	planned = was + `,"plan_needs":{"side":"good-copy","until":"2026-12-27T16:00:00Z"}`
	is("its last copy failed", strings.Split(said("plan", "web01"), "\n")[1], "its last copy failed: it starts only after one that ends well, at the latest at 2026-12-27 23:00")
	planned = was
	if out := said("--json", "plan", "web01"); !strings.Contains(out, `"planned": "2026-12-27T15:00:00Z"`) || !strings.Contains(out, `"least"`) {
		t.Errorf("as JSON: %s", out)
	}

	changes = `,"changes":{` + one + `,"busy":1,"names":["web01"],"bytes":9663676416}` + take
	const ordered = "cutover planned for 2026-12-27 21:30: it starts by itself when the machine is ready then, or gets ready within an hour of it\n"
	is("a busy hour", said("plan", "web01", "2026-12-27 21:30"),
		"note: around that time about 9.0 GiB an hour changes on it, close to its most (seen by the copies of 6 day(s)). The last copy takes longer then, and a backup or other work that runs ends half way on the new VM\n"+
			"note: least changes on it Sun 2026-12-27 03:00 to 05:00, about 40.0 MiB an hour\nnote: a better time: hcimig ctl plan web01 \"2026-12-27 03:00\"\n"+ordered)
	is("ordered all the same", sent(), "/api/jobs/j1/cutover-time?2026-12-27T21:30:00+07:00 | /api/jobs/j1/cutover-at 2026-12-27T21:30:00+07:00")
	changes = `,"changes":{` + one + `}`
	is("a quiet one", said("plan", "web01", "2026-12-27 04:00"), strings.Replace(ordered, "21:30", "04:00", 1))
	is("the plan is taken back", said("plan", "web01", "off")+sent(), "the planned cutover was cancelled\n/api/jobs/j1/cutover-at off")
	changes = "none"
	is("a manager of before", said("plan", "web01", "2026-12-27 21:30"), ordered)
	is("the same, nothing said", said("plan", "web01"), "the cutover of web01 is planned for 2026-12-27 22:00\n")

	changes = `,"changes":{` + many + `,"busy":5,"names":["app1","db1","db2"],"bytes":9663676416,"unseen":"weekend"}` + take
	out := said("app-group", "plan", "shop", "2026-12-27 21:30")
	is("a group", out[:strings.Index(out, "the cutover of application group")],
		"note: around that time 5 of the 12 machines are close to their busiest: app1, db1, db2 and 2 more (seen by the copies of 6 day(s), no weekend among them). The last copy takes longer then, and a backup or other work that runs ends half way on the new VM\n"+
			"note: these machines are quietest Sun 2026-12-27 03:00 to 05:00, when about 40.0 MiB an hour changes on them (busy then all the same: odd)\nnote: a better time: hcimig ctl app-group plan shop \"2026-12-27 03:00\"\n")
	is("its order", sent(), `/api/app-groups/shop/cutover-time?2026-12-27T21:30:00+07:00 | /api/app-groups/shop/plan {"at":"2026-12-27T21:30:00+07:00"}`)

	// Jobs that the machine starts by itself about then.
	const jobs, own = `,"due":{"jobs":[{"name":"day-end","at":"2026-12-27T15:00:00Z","took_s":2400},{"name":"send-gl","at":"2026-12-27T15:30:00Z"}]}`, `,"own_times":{"programs":["SQL Server Agent"]}`
	const cuts, elsewhere = ". One that the cutover cuts into is not finished on the new VM: start it there again, or ", "SQL Server Agent has jobs with times of its own. They are in its database, where hcimig does not look: check them there\n"
	changes = jobs + own + `,"take":"2026-12-27T16:30:00Z"`
	is("jobs are due", said("plan", "web01", "2026-12-27 21:30"),
		"note: its own scheduled jobs around then: day-end at 22:00 (took 40 min last time), send-gl at 22:30"+cuts+"take another time\nnote: "+elsewhere+"note: a better time: hcimig ctl plan web01 \"2026-12-27 23:30\"\n"+ordered)
	is("no time is chosen", said("plan", "web01"), "the cutover of web01 is planned for 2026-12-27 22:00\n"+elsewhere)
	changes = `,"changes":{` + one + `,"busy":1,"names":["web01"],"bytes":9663676416}` + jobs
	if out := said("plan", "web01", "2026-12-27 21:30"); strings.Contains(out, "half way") || strings.Count(out, "is not finished on the new VM") != 1 || strings.Contains(out, "a better time") {
		t.Errorf("a busy hour with jobs:\n%s", out)
	}
	changes = strings.Replace(jobs, `"name":"day-end"`, `"name":"day-end","machine":"erp"`, 1)
	changes = strings.Replace(changes, "}]}", "}],\"more\":4}", 1) + `,"own_times":{"programs":["SQL Server Agent"],"machines":{"names":["a","b","c"],"n":9}}`
	out = said("app-group", "cutover", "shop", "--yes")
	is("a group now", out[:strings.Index(out, "the cutover of application group")],
		"note: scheduled jobs of these machines around now: day-end on erp at 22:00 (took 40 min last time), send-gl at 22:30 and 4 more"+cuts+"wait until it is through\n"+
			"note: SQL Server Agent on a, b, c and 6 more has jobs with times of its own. They are in its database, where hcimig does not look: check them there\n")
	is("asked about now", strings.SplitN(sent(), " | ", 2)[0], "/api/app-groups/shop/cutover-time?")

	// When the group is finished: for a time that is planned, for an order for now, and on the group itself.
	const intime = `,"finish":{"at":"2026-12-27T15:05:00Z","seconds":2100,"window_end":"2026-12-27T21:00:00Z","wave":"night"}`
	const late, longest = `,"finish":{"at":"2026-12-27T21:35:00Z","seconds":7800,"window_end":"2026-12-27T21:00:00Z","wave":"night","late_s":2100`, `,"longest":[{"name":"db","seconds":7200},{"name":"app","seconds":4800}]`
	before := func(args ...string) string {
		return strings.SplitN(said(args...), "the cutover of application group", 2)[0]
	}
	changes = intime
	is("in time", before("app-group", "plan", "shop", "2026-12-27 21:30"), "note: expected to be finished at about 2026-12-27 22:05; the window of wave night ends at 2026-12-28 04:00\n")
	is("ordered for now", before("app-group", "cutover", "shop", "--yes"), "note: expected to be finished at about 2026-12-27 22:05; the window of wave night ends at 2026-12-28 04:00\n")
	changes = strings.SplitN(intime, `,"window_end"`, 2)[0] + `,"unknown":{"names":["a","b","c"],"n":5}}`
	is("no window, and some are not counted", before("app-group", "plan", "shop", "2026-12-27 21:30"),
		"note: expected to be finished at about 2026-12-27 22:05. Not counted, because how long it takes is not known yet: a, b, c and 2 more\n")
	const tooLate, these = "note: expected to be finished at about 2026-12-28 04:35, 35 min after the window of wave night ends. ", ". The longest: db (120 min), app (80 min)\n"
	changes = late + `,"begin_by":"2026-12-27T18:50:00Z"` + longest + `},"take":"2026-12-27T18:45:00Z"`
	is("too late", before("app-group", "plan", "shop", "2026-12-28 02:25"), tooLate+"To be finished in time, begin at 2026-12-28 01:50 at the latest"+these+"note: a better time: hcimig ctl app-group plan shop \"2026-12-28 01:45\"\n")
	changes = late + longest + `}`
	is("too long at any time", before("app-group", "plan", "shop", "2026-12-28 02:25"), tooLate+"That window is too short for them: make it longer"+these)
	changes, planned = "", late+`,"begun":true`+longest+`}`
	if out := said("app-group", "show", "shop"); !strings.Contains(out, "\n  "+tooLate[len("note: "):]+"A cutover that has begun goes on after the end of the window"+these) {
		t.Errorf("the group itself: %s", out)
	}
}

// Before a cutover ctl names what starts by itself on the source now, and that it runs twice where the
// source stays on beside its new VM.
func TestCtlNamesTheScheduledJobsBeforeACutover(t *testing.T) {
	if _, here := inZone(t, 7); !here {
		return
	}
	local := time.Local
	time.Local = time.FixedZone("", 7*3600)
	defer func() { time.Local = local }()
	var check map[string]interface{}
	if err := json.Unmarshal([]byte(`{"due":{"jobs":[{"name":"day-end","at":"2026-12-27T15:00:00Z"}]},"scheduled":{"names":["day-end","send-gl","sync"],"n":5}}`), &check); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(checkNotes("web01", check), "\n"); got != "note: web01: its own scheduled jobs around now: day-end at 22:00. One that the cutover cuts into is not finished on the new VM: start it there again, or wait until it is through" {
		t.Error(got)
	}
	job := func(after string, start bool) map[string]interface{} {
		return map[string]interface{}{"name": "web01", "source_after": after, "start_destination": start}
	}
	const twice = "note: the scheduled jobs of web01 then run on both (day-end, send-gl, sync and 2 more): switch them off on one of the two"
	shut := job("", true)
	shut["shutdown_source"] = true
	for i, c := range []struct {
		j, check map[string]interface{}
		want     string
	}{
		{job("keep", true), check, twice}, {job("", true), check, twice}, {job("keep", false), check, ""}, {job("shutdown", true), check, ""}, {job("disconnect", true), check, ""},
		{shut, check, ""}, {job("keep", true), nil, ""}, {job("keep", true), map[string]interface{}{}, ""},
	} {
		if got := twiceNote(c.j, c.check); got != c.want {
			t.Errorf("%d: %q", i, got)
		}
	}
}

// "ctl plan" gives the manager a time that it can read, east of Greenwich as well as west: the plus
// sign of a zone is a space when it is not escaped.
func TestCtlPlansACutoverInEveryTimeZone(t *testing.T) {
	zone, here := inZone(t, 7, 0, -5)
	if !here {
		return
	}
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sent := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/jobs/j1/cutover-at" {
			sent = r.URL.Query().Get("arg")
		}
		w.Write([]byte(`{"id":"j1","name":"web01"}`))
	}))
	stdoutOf(t, func() {
		ctlMain([]string{"--manager", srv.URL, "--token-file", tok, "plan", "web01", "2026-12-27 21:30"})
	})
	srv.Close()
	want := map[int]string{7: "2026-12-27T14:30:00Z", 0: "2026-12-27T21:30:00Z", -5: "2026-12-28T02:30:00Z"}[zone]
	if at, err := time.Parse(time.RFC3339, sent); err != nil || at.UTC().Format(time.RFC3339) != want {
		t.Errorf("the manager reads %q (%v)", sent, err)
	}
}

// Whoever plans by the clock is told that the manager's is another one than this computer's.
func TestCtlSaysThatTheManagersClockIsOff(t *testing.T) {
	var off time.Duration
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().Add(off).UTC().Format(http.TimeFormat))
		w.Write([]byte(`{"id":"j1","name":"web01"}`))
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const then = " this computer's, and one of the two is wrong. The manager goes by its own: correct it before you plan by the clock\n"
	for d, want := range map[time.Duration]string{0: "", 4 * time.Minute: "", 143 * time.Minute: "2 h 23 min ahead of", -10 * time.Minute: "10 min behind"} {
		off = d
		for _, args := range [][]string{{"plan", "web01", "2030-01-02 21:30"}, {"plan", "web01"}, {"times"}} {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			was := os.Stderr
			os.Stderr = w
			out := stdoutOf(t, func() { ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...)) })
			os.Stderr = was
			w.Close()
			b, _ := io.ReadAll(r)
			if out += string(b); want == "" && strings.Contains(out, "clock") || want != "" && strings.Count(out, "the manager's clock is "+want+then) != 1 {
				t.Errorf("%v, %v said:\n%s", d, args, out)
			}
		}
	}
}
