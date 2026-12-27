package manager

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// How far a node is the manager sees on the connection the node polls over: on both
// listeners, once for each connection, and only for whoever has the node's secret.
func TestHowFarANodeIs(t *testing.T) {
	w := newWANRig(t)
	ln := localListen(t)
	srv := w.m.adminServer()
	go srv.ServeTLS(ln, "", "")
	t.Cleanup(func() { srv.Close() })
	n := agentOf(t, w.m, "branch01", "00:11:22:33:44:21", "windows", false)
	for name, base := range map[string]string{"admin": "https://" + ln.Addr().String(), "public": "https://" + w.pub} {
		c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(w.m.fp)}}
		poll := func(secret string) float64 {
			w.m.mu.Lock()
			n.RoundMS, n.queue = 0, []Command{{Cmd: "nothing"}} // an order is there: no poll waits
			w.m.mu.Unlock()
			req, _ := http.NewRequest("POST", base+"/api/node/poll", strings.NewReader("{}"))
			req.Header.Set("X-Hcimig-Node", n.ID+":"+secret)
			r, err := c.Do(req)
			if err != nil {
				t.Fatal(name, err)
			}
			io.Copy(io.Discard, r.Body)
			r.Body.Close()
			w.m.mu.Lock()
			defer w.m.mu.Unlock()
			return n.RoundMS
		}
		if ms := poll("wrong"); ms != 0 {
			t.Errorf("%s: %g ms, by somebody who does not know the secret", name, ms)
		}
		c.CloseIdleConnections()
		if ms := poll(n.Secret); ms <= 0 || ms >= farRound {
			t.Errorf("%s: %g ms within one machine", name, ms)
		}
		if ms := poll(n.Secret); ms != 0 {
			t.Errorf("%s: %g ms, asked again on the same connection", name, ms)
		}
		c.CloseIdleConnections()
		if ms := poll(n.Secret); ms <= 0 {
			t.Errorf("%s: not asked on a new connection", name)
		}
		c.CloseIdleConnections()
	}
}

// The shortest round trip of a day counts: a busy moment does not make a machine far, not
// even the first time, and one that was carried away does not stay near.
func TestTheShortestRoundTripOfADay(t *testing.T) {
	at, n := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), &Node{}
	for i, c := range []struct {
		after time.Duration
		ms    float64
		want  float64
		again bool
	}{
		{0, 12, 0, true}, {0, 9, 0, true}, {0, 0.02, 0.1, false}, // it was only busy
		{time.Minute, 38, 0.1, false}, {23 * time.Hour, 38, 0.1, false},
		{2 * time.Hour, 38.04, 0.1, true}, {0, 41, 0.1, true}, {0, 39, 0.1, true}, {0, 60, 0.1, true}, {0, 40, 38, false},
		{time.Hour, 12, 12, false}, {time.Hour, 14, 12, false}, {time.Hour, 0.3, 0.3, false},
		{25 * time.Hour, 1.9, 1.9, false},
	} {
		at = at.Add(c.after)
		if again := n.roundIs(time.Duration(c.ms*float64(time.Millisecond)), at); n.RoundMS != c.want || again != c.again {
			t.Errorf("look %d, %g ms at %s: %g, once more: %v, want %g, %v", i, c.ms, at.Format("02 15:04"), n.RoundMS, again, c.want, c.again)
		}
	}
}

// A machine that does not look near is looked at again at once, on a connection of its own
// each time. The programs of every release open one when the manager ends the last.
func TestAFarNodeIsLookedAtAgain(t *testing.T) {
	m, _ := testManager(t)
	srv := httptest.NewUnstartedServer(m.Handler())
	srv.Config = m.adminServer()
	srv.Start()
	t.Cleanup(srv.Close)
	n := agentOf(t, m, "branch01", "00:11:22:33:44:21", "linux", false)
	var looks []float64
	defer func(f func(net.Conn) time.Duration, w time.Duration) { roundTrip, roundWait = f, w }(roundTrip, roundWait)
	roundWait = time.Millisecond
	roundTrip = func(c net.Conn) time.Duration {
		ms := looks[0]
		looks = looks[1:]
		return time.Duration(ms * float64(time.Millisecond))
	}
	poll := func() (closed bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/api/node/poll", strings.NewReader("{}"))
		req.Header.Set("X-Hcimig-Node", n.ID+":"+n.Secret)
		r, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		return r.Close
	}
	order := func() {
		m.mu.Lock()
		n.queue = []Command{{Cmd: "nothing"}}
		m.mu.Unlock()
	}
	looks = []float64{31, 30, 44, 29, 33}
	for i := 1; i <= 5; i++ {
		if i == 5 {
			order() // that poll waits as long as any other
		}
		if closed := poll(); closed != (i < 5) || (n.RoundMS != 0) != (i == 5) {
			t.Fatalf("look %d: the connection ends: %v, %g ms", i, closed, n.RoundMS)
		}
	}
	order()
	if poll(); n.RoundMS != 29 || len(looks) != 0 {
		t.Errorf("%g ms, %v", n.RoundMS, looks)
	}
}

// A machine that is carried to another site is looked at anew there, whatever it was before.
func TestAMachineInAnotherNetworkIsLookedAtAnew(t *testing.T) {
	m, _ := testManager(t)
	n := agentOf(t, m, "branch01", "00:11:22:33:44:21", "linux", false)
	c, other := net.Pipe()
	defer c.Close()
	defer other.Close()
	defer func(f func(net.Conn) time.Duration) { roundTrip = f }(roundTrip)
	look := func(from string, ms int) (again bool) {
		roundTrip = func(net.Conn) time.Duration { return time.Duration(ms) * time.Millisecond }
		r := httptest.NewRequest("POST", "/api/node/poll", nil)
		r.RemoteAddr = from
		return m.roundSeen(n.ID, n.Secret, r.WithContext(context.WithValue(r.Context(), connKey{}, c)))
	}
	if again := look("192.0.2.10:1000", 1); again || n.RoundMS != 1 {
		t.Fatalf("near: %g ms, once more: %v", n.RoundMS, again)
	}
	if again := look("192.0.2.99:1000", 24); again || n.RoundMS != 1 {
		t.Fatalf("another address of its network, and a busy line: %g ms, once more: %v", n.RoundMS, again)
	}
	if again := look("203.0.113.5:1000", 9); !again || n.RoundMS != 0 {
		t.Fatalf("on its way: %g ms, once more: %v", n.RoundMS, again)
	}
	for i := 1; i <= roundLooks; i++ {
		if again := look(fmt.Sprintf("198.51.100.7:%d", 1000+i), 24+i); again != (i < roundLooks) || (n.RoundMS != 0) != (i == roundLooks) {
			t.Fatalf("look %d in another network: %g ms, once more: %v", i, n.RoundMS, again)
		}
	}
	if n.RoundMS != 25 {
		t.Errorf("%g ms", n.RoundMS)
	}
}

// A source is at another site when even the nearest machine of its place is far.
func TestWhichSourcesAreAtAnotherSite(t *testing.T) {
	for _, c := range []struct {
		n, by *Node
		want  string
	}{
		{nil, nil, ""},
		{&Node{Remote: "192.0.2.10:4711"}, nil, ""},               // not known: an old manager's word
		{&Node{Remote: "192.0.2.10:4711", RoundMS: 4.9}, nil, ""}, // another building of the town
		{&Node{Remote: "192.0.2.10:4711", RoundMS: 5}, nil, "@site:192.0.2.0"},
		{&Node{Remote: "192.0.2.77:4712", RoundMS: 31}, &Node{Remote: "192.0.2.78:4711"}, "@site:192.0.2.0"},
		{&Node{Remote: "192.0.2.77:4712", RoundMS: 12}, &Node{Remote: "192.0.2.78:4711", RoundMS: 0.4}, ""}, // its line was busy
		{&Node{Remote: "192.0.2.77:4712"}, &Node{Remote: "192.0.2.78:4711", RoundMS: 31}, "@site:192.0.2.0"},
		{&Node{Remote: "192.0.2.77:4712", RoundMS: 31}, &Node{Remote: "192.0.3.78:4711", RoundMS: 0.4}, "@site:192.0.2.0"},
		{&Node{Remote: "[2001:db8:7:1::5]:4711", RoundMS: 31}, nil, "@site:2001:db8:7:1::"},
		{&Node{Remote: "198.51.100.7:4711", WAN: true}, nil, "@site:198.51.100.7"},
		{&Node{Remote: "192.0.2.10:4711", Via: "esx-branch", RoundMS: 31}, nil, "@site:esx-branch"},
		{&Node{Remote: "192.0.2.10:4711", Via: "esx-here", RoundMS: 0.3}, nil, ""},
		{&Node{Remote: "", RoundMS: 31}, nil, ""},
	} {
		m := &Manager{Nodes: map[string]*Node{}}
		for id, n := range map[string]*Node{"a": c.n, "b": c.by} {
			if n != nil {
				m.Nodes[id] = n
			}
		}
		for i := 0; i < 10; i++ { // in whatever order the machines come
			if got := farSite(c.n, m.placeRounds()); got != c.want {
				t.Fatalf("%+v beside %+v: %q, want %q", c.n, c.by, got, c.want)
			}
		}
	}
}

// The link of a site is as fast as the fastest copy over it of the last month.
func TestHowFastCopiesFromASiteWere(t *testing.T) {
	m, _ := testManager(t)
	now := m.now()
	pass := func(ago time.Duration, sent int64, s float64) Pass {
		return Pass{Start: now.Add(-ago), Wire: sent, Seconds: s, OK: true}
	}
	const hour = time.Hour
	node := func(id, remote string, ms float64) {
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Remote: remote, RoundMS: ms}
	}
	node("a", "192.0.2.10:1", 30)
	node("b", "192.0.2.11:1", 30)
	node("c", "203.0.113.5:1", 30)
	node("here", "198.51.100.9:1", 0.3)
	m.Jobs["a"] = &Job{ID: "a", SourceNode: "a", Passes: []Pass{
		pass(40*24*hour, 9000<<20, 1), // the line of that time is not that of today
		pass(3*24*hour, 1000<<20, 500), pass(2*hour, 100<<20, 100), pass(hour, 20<<20, 1)}}
	m.Jobs["b"] = &Job{ID: "b", SourceNode: "b", State: "syncing", Passes: []Pass{pass(100*time.Second, 0, 0)}, Progress: &transfer.Progress{WireBytes: 150 << 20}}
	m.Jobs["here"] = &Job{ID: "here", SourceNode: "here", Passes: []Pass{pass(hour, 9000<<20, 1)}}
	m.Jobs["gone"] = &Job{ID: "gone", SourceNode: "gone", Passes: []Pass{pass(hour, 9000<<20, 1)}}
	if r := m.farSites().rates; len(r) != 1 || r["@site:192.0.2.0"] != 2<<20 {
		t.Errorf("%v", r)
	}
	m.Jobs["b"].Progress.WireBytes = 900 << 20 // a copy that runs is the newest word
	if r := m.farSites().of(m.Nodes["a"]); r == nil || r.Rate/(1<<20) != 8 && r.Rate/(1<<20) != 9 {
		t.Errorf("%+v", r)
	}
	if r := m.farSites().of(m.Nodes["c"]); r == nil || r.Rate != 0 {
		t.Errorf("a site without a copy: %+v", r)
	}
	if r := m.farOf(m.Nodes["a"]); r == nil || r.Rate == 0 {
		t.Errorf("a source at another site, asked for alone: %+v", r)
	}
	if r := m.farOf(m.Nodes["here"]); r != nil {
		t.Errorf("one that is near, asked for alone: %+v", r)
	}
	if r := m.farSites().of(m.Nodes["here"]); r != nil {
		t.Errorf("a source in this building: %+v", r)
	}
	if r := m.farSites().of(&Node{Kind: "receiver", WAN: true, Remote: "198.51.100.7:1"}); r != nil {
		t.Errorf("a new VM: %+v", r)
	}
}

func TestWhatAFirstCopySendsAtTheMost(t *testing.T) {
	m, _ := testManager(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) // a Thursday
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = func() time.Time { return now }
	const head = "this source is at another site: its first copy sends at most about 1.0 TiB over the link from there, "
	for _, c := range []struct {
		rate  int64
		limit int
		want  string
	}{
		{0, 0, "5 days at 20 Mbit/s or 25 hours at 100 Mbit/s"},
		{5e6, 0, "3 days at 40 Mbit/s, as fast as copies from there have been"},
		{5e6, 10, "11 days at 10 Mbit/s, held by the limit"},
		{5e6, 100, "3 days at 40 Mbit/s, as fast as copies from there have been"}, // the limit is not what holds it
		{0, 200, "13 hours at 200 Mbit/s, held by the limit"},
		{1e9, 0, "20 minutes at 8000 Mbit/s, as fast as copies from there have been"},
	} {
		var by []timesBy
		if c.limit > 0 {
			by = []timesBy{{Kind: timesMachine, t: &Times{Rest: doLimit, Mbps: c.limit}}}
		}
		f := m.firstCopy(by, false, nil, nil, 1064<<30, c.rate, true, func(speedTotal) int { return 1 }, time.UTC)
		if got := f.Words(true, now); got != head+c.want {
			t.Errorf("%d B/s, limit %d:\n got %s\nwant %s", c.rate, c.limit, got, head+c.want)
		}
	}
}

// Where a first copy may run at some times only, or goes slowly at some, it is said for how
// long it goes on like that, and when it is ready.
func TestWhenAFirstCopyIsReady(t *testing.T) {
	m, _ := testManager(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) // a Thursday
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = func() time.Time { return now }
	night := &Times{Rest: doNone, Rows: []TimeRow{{From: "20:00", To: "06:00", Do: doAuto}}}
	slowNight := &Times{Rest: doNone, Rows: []TimeRow{{From: "20:00", To: "06:00", Do: doLimit, Mbps: 100}}}
	office := &Times{Rest: doAuto, Rows: []TimeRow{{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "08:00", To: "18:00", Do: doLimit, Mbps: 10}}}
	weekends := &Times{Rest: doNone, Rows: []TimeRow{{Days: []string{"sat", "sun"}, From: "00:00", To: "24:00", Do: doAuto}}}
	at := func(s string) *time.Time { x, _ := time.Parse("2006-01-02 15:04", s); return &x }
	const gb = 1 << 30
	for _, c := range []struct {
		name  string
		of    []*Times // of the machine, the source and everything; nil: nothing
		start *time.Time
		bytes int64
		seen  int64 // bytes a second
		far   bool
		share int
		want  string
	}{
		{"near, only at night", []*Times{night}, nil, 500 * gb, 0, false, 1, "it begins at 20:00 UTC"},
		{"near, a start time", nil, at("2026-12-12 22:00"), 500 * gb, 0, false, 1, "it begins at 2026-12-12 22:00 UTC"},
		{"a start time that is over", nil, at("2026-12-09 22:00"), 500 * gb, 0, false, 1, ""},
		{"near, a limit", []*Times{{Rest: doLimit, Mbps: 100}}, nil, 100 * gb, 0, false, 1, "its first copy sends at most about 100.0 GiB, 3 hours at 100 Mbit/s, held by the limit"},
		{"three nights at a limit", []*Times{nil, slowNight}, nil, 1000 * gb, 0, false, 1, "its first copy sends at most about 1000.0 GiB, about 3 nights at 100 Mbit/s (ready about 2026-12-13 01:07 UTC), held by the limit; it begins at 20:00 UTC"},
		{"as fast as before, at night", []*Times{night}, nil, 1000 * gb, 12500000, true, 1, "this source is at another site: its first copy sends at most about 1000.0 GiB over the link from there, about 3 nights at 100 Mbit/s (ready about 2026-12-12 23:51 UTC), as fast as copies from there have been; it begins at 20:00 UTC"},
		{"nothing known, at night", []*Times{night}, nil, 200 * gb, 0, true, 1, "this source is at another site: its first copy sends at most about 200.0 GiB over the link from there, about 3 nights at 20 Mbit/s (ready about 2026-12-12 23:51 UTC) or 5 hours at 100 Mbit/s (ready about 00:46 UTC); it begins at 20:00 UTC"},
		{"slow by day, and nothing known of the night", []*Times{office}, nil, 30 * gb, 0, false, 1, "its first copy sends at most about 30.0 GiB, 8 hours at 10 Mbit/s, held by the limit"},
		{"slow by day, and it takes longer", []*Times{office}, nil, 300 * gb, 0, false, 1, ""},
		{"slow by day, 20 Mbit/s else", []*Times{office}, nil, 100 * gb, 2500000, true, 1, "this source is at another site: its first copy sends at most about 100.0 GiB over the link from there, 17 hours at 10 to 20 Mbit/s, as fast as copies from there have been and no faster than the limits that hold"},
		{"slow by day, two usual speeds else", []*Times{office}, nil, 100 * gb, 0, true, 1, "this source is at another site: its first copy sends at most about 100.0 GiB over the link from there, 17 hours at 10 to 20 Mbit/s or 11 hours at 10 to 100 Mbit/s"},
		{"two weekends", []*Times{nil, nil, weekends}, nil, 1200 * gb, 5000000, true, 1, "this source is at another site: its first copy sends at most about 1.2 TiB over the link from there, about 2 stretches of time in which it may run at 40 Mbit/s (ready about 2026-12-19 23:34 UTC), as fast as copies from there have been; it begins at 2026-12-12 00:00 UTC"},
		{"four share the limit", []*Times{nil, {Rest: doLimit, Mbps: 100}}, nil, 100 * gb, 0, false, 4, "its first copy sends at most about 100.0 GiB, 10 hours at 25 Mbit/s, held by the limit"},
		{"no time is left", []*Times{night, {Rest: doNone, Rows: []TimeRow{{From: "08:00", To: "18:00", Do: doAuto}}}}, nil, gb, 0, false, 1, ""},
	} {
		var by []timesBy
		for i, h := range c.of {
			if h != nil {
				h, err := h.check(time.UTC, now)
				if err != nil {
					t.Fatal(err)
				}
				by = append(by, timesBy{Kind: []string{timesMachine, timesSource, timesAll}[i], t: h})
			}
		}
		f := m.firstCopy(by, false, c.start, nil, c.bytes, c.seen, c.far, func(speedTotal) int { return c.share }, time.UTC)
		if got := f.Words(c.far, now); got != c.want || f.Never != (c.name == "no time is left") {
			t.Errorf("%s (never: %v):\n got %s\nwant %s", c.name, f.Never, got, c.want)
		}
	}
}

// The console has the numbers of a source at another site before it is set up, and its
// record says them then. Of one in this building nobody says anything.
func TestAFarSourceIsToldBeforeItsFirstCopy(t *testing.T) {
	for _, c := range []struct {
		name  string
		round float64
		limit int
		want  string
	}{
		{"far", 31, 0, "sends at most about 40.0 GiB over the link from there, 5 hours at 20 Mbit/s or 58 minutes at 100 Mbit/s"},
		{"far and held", 31, 10, "sends at most about 40.0 GiB over the link from there, 10 hours at 10 Mbit/s, held by the limit"},
		{"near", 0.4, 0, ""},
	} {
		m, srv := testManager(t)
		n, err := m.register(&RegisterReq{Kind: "agent", Name: "app1", Machine: &inventory.Machine{Hostname: "app1", Platform: "windows",
			OS: "Windows Server 2019 Standard", Firmware: "bios", NICs: []inventory.NIC{{Name: "Ethernet0", MAC: "00:50:56:00:00:01"}},
			Disks: []inventory.Disk{{Name: "PhysicalDrive0", Size: 100 << 30, Free: 60 << 30, Boot: true, Bootable: true}}}}, "192.0.2.10")
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		n.RoundMS = c.round
		m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
		m.mu.Unlock()
		for _, path := range []string{"/api/nodes/" + n.ID, "/api/state"} {
			_, body := get(t, srv.URL+path, map[string]string{"Authorization": "Bearer " + m.Admin})
			if got := strings.Contains(body, `"far":{}`); got != (c.want != "") {
				t.Errorf("%s, %s: %v\n%s", c.name, path, got, body)
			}
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: "d", Name: "app1", LimitMbps: c.limit})
		if err != nil {
			t.Fatal(err)
		}
		if l := strings.Join(j.Log, "\n"); c.want == "" && strings.Contains(l, "another site") || !strings.Contains(l, c.want) {
			t.Errorf("%s: %s", c.name, l)
		}
	}
}
