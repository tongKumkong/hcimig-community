package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The words of a setting, and what is made of them.
func TestTheWordsForTimesAndSpeed(t *testing.T) {
	for _, c := range []struct{ said, want string }{
		{"auto", "automatic"},
		{"Limit 200", "at most 200 Mbit/s"},
		{"mon-fri 08:00-18:00 limit 50", "mon-fri 08:00-18:00 at most 50 Mbit/s, the rest of the time automatic ()"},
		{"20:00-06:00 auto rest none", "every day 20:00-06:00 automatic, the rest of the time no copies ()"},
		{"sat,sun full; rest none", "sat, sun 00:00-24:00 full speed, the rest of the time no copies ()"},
		{"none; fri-mon 9:00-12:00 limit 10", "fri-sun, mon 9:00-12:00 at most 10 Mbit/s, the rest of the time no copies ()"},
		{"mon-wed,sat full 22:00-23:00 none", "mon-wed, sat 00:00-24:00 full speed, every day 22:00-23:00 no copies, the rest of the time automatic ()"},
		{"off", "nothing of its own"},
	} {
		h, err := timesSaid(c.said)
		if err != nil {
			t.Errorf("%s: %v", c.said, err)
		} else if h != nil && h.Rest == "" {
			h.Rest = "auto" // the manager puts it there
		}
		if got := h.Words(); err == nil && got != c.want {
			t.Errorf("%s: %s", c.said, got)
		}
	}
	for _, said := range []string{"", "fast", "limit", "limit many", "off now", "mon-fri", "mon-fri 08:00-18:00", "full none", "full mon-fri 08:00-18:00", "monday full", "8-18 full", "rest"} {
		if h, err := timesSaid(said); err == nil {
			t.Errorf("%q was taken for %s", said, h.Words())
		}
	}
}

// hcimig ctl times shows, sets and removes how fast copies go, for everything, for one of
// several kinds, and for one machine; machines are set up with the same words; and an order
// to copy at a time without copies says when the copy starts and how to start it at once.
func TestCtlTimesAndSpeed(t *testing.T) {
	if _, here := inZone(t, 7); !here {
		return
	}
	var got []string
	const none = `{"times":[],"machines":0,"places":[],"zone":"Asia/Bangkok","seen":[]}`
	answer := `{"times":[],"machines":0,"places":[{"name":"203.0.113.0","machines":4}],"zone":"Asia/Bangkok","seen":[{"connection":"vcenter-1","machines":3,"days":2,"from":"22:00","to":"02:30"}]}`
	job := `{"id":"j1","name":"db01","state":"synced"}`
	ask := `{"first_copy":null,"holds":[]}`
	// Before the server starts and until it is closed: it reads the zone too.
	local := time.Local
	time.Local = time.FixedZone("", 7*3600)
	defer func() { time.Local = local }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		note := func() {
			got = append(got, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+r.URL.Query().Get("arg")+string(b)))
		}
		switch r.URL.Path {
		case "/api/times":
			if note(); r.Header.Get("X-Hcimig-TZ") != "Asia/Bangkok" {
				t.Error("the manager is not told whose clock it is")
			}
			w.Write([]byte(answer))
		case "/api/times/ask":
			note()
			w.Write([]byte(ask))
		case "/api/jobs", "/api/jobs/batch", "/api/jobs/j1/settings", "/api/machines/act":
			note()
			w.Write([]byte(`{"id":"j9","name":"db02","ok":true}`))
		case "/api/plans/l1/apply":
			note()
			w.Write([]byte(`{"list":"l1","connection":"vcenter-1","counts":{}}`))
		case "/api/nodes":
			w.Write([]byte(`{"nodes":[{"id":"n1","name":"db02","kind":"agent","online":true}]}`))
		case "/api/jobs/j1/sync":
			if r.URL.Query().Get("arg") == "now" {
				w.Write([]byte(`{"ok":true}`))
				return
			}
			w.Write([]byte(`{"ok":true,"queued":true,"queue_for":"a time for its copies","queue_until":"2026-01-01T21:00:00Z"}`))
		default:
			w.Write([]byte(job))
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TZ", "Asia/Bangkok")
	said := func(args ...string) string {
		t.Helper()
		got = nil
		stdout := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		ctlMain(append([]string{"--manager", srv.URL, "--token-file", tok}, args...))
		os.Stdout = stdout
		w.Close()
		b, _ := io.ReadAll(r)
		return string(b)
	}
	is := func(what, want string) {
		t.Helper()
		if what != want {
			t.Errorf("got  %s\nwant %s", what, want)
		}
	}
	sent := func() string { return strings.Join(got, " | ") }

	is(said("times"), "nothing is set: copies run at any time, and give way by themselves to the programs of their source, to its storage and to what else goes over a line to another site\n"+
		"4 machine(s) with an agent report from another site: for them alone add --site 203.0.113.0\n"+
		"On 3 machine(s) of vcenter-1 another program, such as a backup, was at work between 22:00 and 02:30, on 2 different days. To keep copies out of these hours: hcimig ctl times 22:00-02:30 none --connection vcenter-1\n")
	is(sent(), "GET /api/times")

	answer = `{"times":[{"for":"all","now":"auto","until":"2026-01-01T15:00:00Z","copies":3,"uses_mbps":412.5,"times":{"rest":"auto","rows":[{"from":"22:00","to":"04:00","do":"none"}],"zone":"Asia/Bangkok"}},
		{"for":"source","name":"vcenter-1","now":"limit","now_mbps":50,"copies":1,"uses_mbps":48.7,"times":{"rest":"limit","mbps":50}},
		{"for":"wave","name":"w1","now":"full","copies":0,"uses_mbps":0,"times":{"rest":"full"}}],"machines":2,"places":[],"zone":"Asia/Bangkok","seen":[]}`
	is(said("times"), "all copies: every day 22:00-04:00 no copies, the rest of the time automatic (Asia/Bangkok). Now: automatic until 2026-01-01 22:00; 3 copies run, together 412.5 Mbit/s\n"+
		"source vcenter-1: at most 50 Mbit/s. Now: at most 50 Mbit/s; one copy runs, at 48.7 Mbit/s\n"+
		"wave w1: full speed. Now: full speed\n"+
		"2 machine(s) with a setting of their own: hcimig ctl times --job <job> shows it\n")
	answer = none
	row := `{"rest":"","rows":[{"days":["mon","tue","wed","thu","fri"],"from":"08:00","to":"18:00","do":"limit","mbps":50}],"set":"0001-01-01T00:00:00Z"}`
	for _, c := range []struct{ args, want string }{
		{"times mon-fri 08:00-18:00 limit 50 --connection vcenter-1", `POST /api/times {"for":"source","name":"vcenter-1","times":` + row + `}`},
		{"times --site 203.0.113.0 full", `POST /api/times {"for":"site","name":"203.0.113.0","times":{"rest":"full","set":"0001-01-01T00:00:00Z"}}`},
		{"times off --destination hci", `POST /api/times {"for":"destination","name":"hci","times":null}`},
		{"times off --wave w1", `POST /api/times {"for":"wave","name":"w1","times":null}`},
		{"times off", `POST /api/times {"for":"all","name":"","times":null}`},
		{"times off --job j1", `POST /api/jobs/j1/settings {"times":null} | POST /api/times/ask {"first_copy_at":null,"job":"j1","times":null}`},
		{"act settings --ids j1 --start-at now --yes", `POST /api/machines/act {"action":"settings","arg":"{\"first_copy_at\":null}","ids":["j1"]}`},
	} {
		said(strings.Fields(c.args)...)
		is(sent(), c.want)
	}

	// What is said of one machine: its own, what holds now, what others say, and the first copy.
	job = `{"id":"j1","name":"db01","state":"syncing","first_copy_at":"2026-01-03T13:00:00Z","times":` + row + `,
		"speed_now":{"do":"limit","mbps":40,"for":"source","name":"vcenter-1","until":"2026-01-02T11:00:00Z","with":2,"later":true}}`
	ask = `{"first_copy":{"bytes":1073741824000,"by":"limit","start_at":"2026-01-03T13:00:00Z","at":[{"mbps":100,"at":"2026-01-05T18:07:00Z","spells":3,"nights":true}]},
		"holds":[{"for":"source","name":"vcenter-1","now":"limit","now_mbps":40,"times":{"rest":"limit","mbps":40}}]}`
	is(said("times", "--job", "j1"), "times and speed of this machine: mon-fri 08:00-18:00 at most 50 Mbit/s, the rest of the time automatic ()\n"+
		"its first copy does not begin before 2026-01-03 20:00 (at once: hcimig ctl sync db01 now)\n"+
		"speed now: at most 40 Mbit/s until 2026-01-02 18:00, set for source vcenter-1, shared by 2 copies. The copy that runs goes on as it began, because its program is older than the manager: this holds from the next copy on\n"+
		"also for it, source vcenter-1: at most 40 Mbit/s\n"+
		"its first copy sends at most about 1000.0 GiB, about 3 nights at 100 Mbit/s (ready about 2026-01-06 01:07 UTC+07:00), held by the limit; it begins at 2026-01-03 20:00 UTC+07:00\n")
	if s := said("job", "j1"); !strings.Contains(s, "   times and speed of this machine: mon-fri") || !strings.Contains(s, "   speed now: at most 40 Mbit/s") {
		t.Error(s)
	}

	job = `{"id":"j1","name":"db01","state":"syncing","speed_now":{"do":"limit","mbps":40,"for":"all","with":3,"part_mbps":13.3}}`
	ask = `{"holds":[]}`
	is(said("times", "--job", "j1"), "speed now: at most 40 Mbit/s, set for all copies, shared by 3 copies: 13.3 Mbit/s for this one\n")

	job = `{"id":"j1","name":"db01","state":"syncing","speed_now":{"do":"none","for":"all","until":"2026-01-01T21:00:00Z","stands":true}}`
	ask = `{"first_copy":{"bytes":1073741824,"never":true},"holds":[]}`
	is(said("times", "--job", "j1"), "speed now: no copies until 2026-01-02 04:00, set for all copies. The copy all but stands still until then: after a pause it would have to read too much again\n"+
		"these leave no time for its copies together: change one of them\n")
	// Its planned cutover needs the last copy before these hours are over.
	for stands, want := range map[string]string{
		"false": "The last copy before the planned cutover starts at 2026-01-02 03:40",
		"true":  "The copy all but stands still, because after a pause it would have to read too much again. It goes on at 2026-01-02 03:40, in time for the planned cutover",
	} {
		job = `{"id":"j1","name":"db01","speed_now":{"do":"none","for":"all","until":"2026-01-01T21:00:00Z","ahead":"2026-01-01T20:40:00Z","stands":` + stands + `}}`
		ask = `{"holds":[]}`
		is(said("times", "--job", "j1"), "speed now: no copies until 2026-01-02 04:00, set for all copies. "+want+"\n")
	}

	// Machines are set up with the same words, one and many; a limit alone is sent as before.
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"create", "--source", "db02", "--times", "limit 200", "--start-at", "2026-01-31 20:00"}, `limit_mbps=0 times={"rest":"limit","mbps":200,"set":"0001-01-01T00:00:00Z"} first_copy_at="2026-01-31T20:00:00+07:00" auto_start=true`},
		{[]string{"batch", "vcenter-1", "--refs", "vm-1", "--no-wait", "--limit-mbps", "20"}, `limit_mbps=20 times= first_copy_at= auto_start=false`},
		{[]string{"batch", "vcenter-1", "--refs", "vm-1", "--no-wait", "--times", "full"}, `limit_mbps=0 times={"rest":"full","set":"0001-01-01T00:00:00Z"} first_copy_at= auto_start=false`},
		{[]string{"list", "apply", "l1", "vcenter-1", "--no-wait", "--yes", "--times", "full"}, `limit_mbps=0 times={"rest":"full","set":"0001-01-01T00:00:00Z"} first_copy_at= auto_start=false`},
	} {
		said(append(c.args, "--json")...)
		if len(got) == 0 {
			t.Errorf("%v: nothing was sent", c.args)
			continue
		}
		var b struct {
			Setup map[string]json.RawMessage `json:"setup"`
		}
		_, body, _ := strings.Cut(strings.SplitN(got[0], " ", 2)[1], " ")
		json.Unmarshal([]byte(body), &b)
		if b.Setup == nil {
			json.Unmarshal([]byte(body), &b.Setup)
		}
		is("limit_mbps="+string(b.Setup["limit_mbps"])+" times="+string(b.Setup["times"])+" first_copy_at="+string(b.Setup["first_copy_at"])+" auto_start="+string(b.Setup["auto_start"]), c.want)
	}

	is(said("sync", "j1"), "the copy starts by itself at 2026-01-02 04:00: what is set for its times keeps it back until then (hcimig ctl times --job j1). To start it now: hcimig ctl sync j1 now\n")
	if s := said("sync", "j1", "now"); !strings.Contains(s, "the copy is ordered: it starts now, or when its turn comes") {
		t.Error(s)
	}
}
