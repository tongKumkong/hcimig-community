package manager

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// visitor is somebody who uses a server: the chance to see it there in an hour.
type visitor struct {
	sockets.User
	steady bool
	at     func(day time.Weekday, hour int) float64
}

func anyTime(p float64) func(time.Weekday, int) float64 {
	return func(time.Weekday, int) float64 { return p }
}

func atWork(day time.Weekday, hour int) float64 {
	if day == time.Saturday || day == time.Sunday || hour < 8 || hour > 17 {
		return 0
	}
	return 1
}

// visitors: n machines of a network, "198.51.100" for one.
func visitors(net string, n, port int, at func(time.Weekday, int) float64) (l []visitor) {
	for i := 0; i < n; i++ {
		l = append(l, visitor{User: sockets.User{Port: port, Addr: netip.MustParseAddr(fmt.Sprintf("%s.%d", net, i+10))}, at: at})
	}
	return l
}

func steady(l []visitor) []visitor {
	for i := range l {
		l[i].steady = true
	}
	return l
}

// cutoverOf lets hcimig watch a server for so many hours, moves it at the moment, and goes
// on for four days: who can come does. It returns what the row of the check says, each
// time that it changes: "Tue 09:35 checked: ...".
type cutoverOf struct {
	who     []visitor
	watched int
	at      string // "2026-12-08 22:20", a Tuesday
	ports   []int
	reach   func(u visitor, now time.Time) bool                 // nil: all
	atWork  func(a netip.Addr, day time.Weekday, hour int) bool // other servers see it
	know    map[netip.Addr]partner
	opens   map[int]time.Duration // a port that opens so long after the start
	step    time.Duration
	seed    int64
}

func (c cutoverOf) run(t *testing.T) (said []string) {
	t.Helper()
	rnd := rand.New(rand.NewSource(c.seed + 1))
	start, err := time.Parse("2006-01-02 15:04", c.at)
	if err != nil {
		t.Fatal(err)
	}
	k := &talks{}
	for h := hourOf(start) - int64(c.watched); h < hourOf(start); h++ {
		at, in := time.Unix(h*3600, 0).UTC(), &sockets.Talks{}
		for _, v := range c.who {
			if rnd.Float64() < v.at(at.Weekday(), at.Hour()) {
				u := sockets.PortUsers{Port: v.Port, From: []netip.Addr{v.Addr}}
				if v.steady {
					u.Steady = 1
				}
				in.Users = append(in.Users, u)
			}
		}
		k.add(h, in, nil)
	}
	if c.step == 0 {
		c.step = 5 * time.Minute
	}
	k.New = &newTalks{From: start, Open: map[int]time.Time{}, Back: map[sockets.User]bool{}}
	last := ""
	for now := start; now.Sub(start) < usersFor+c.step; now = now.Add(c.step) {
		for _, p := range c.ports {
			if _, is := k.New.Open[p]; !is && now.Sub(start) >= c.opens[p] {
				k.New.Open[p] = now
			}
		}
		for _, v := range c.who {
			p := v.at(now.Weekday(), now.Hour())
			if p < 1 {
				p *= c.step.Hours()
			}
			_, open := k.New.Open[v.Port]
			if (open || v.Port == 0) && (c.reach == nil || c.reach(v, now)) && rnd.Float64() < p {
				k.New.Back[v.User] = true
			}
		}
		k.New.AsOf = now
		f := k.compare(c.know, func(a netip.Addr, h int64) bool {
			at := time.Unix(h*3600, 0).UTC()
			return c.atWork != nil && c.atWork(a, at.Weekday(), at.Hour())
		})
		over := f.settled || now.Sub(start) >= usersFor
		say := ""
		if f.of > 0 {
			state, text := f.words(c.know, over)
			say = state + ": " + text
		}
		if over {
			say += " (over)"
		}
		if say != last {
			said, last = append(said, now.Format("Mon 15:04 ")+say), say
		}
		if over {
			break
		}
	}
	return said
}

// calls: how often a person was called, and for how long.
func calls(said []string) (n int) {
	for i, s := range said {
		if strings.Contains(s, " look: ") && (i == 0 || !strings.Contains(said[i-1], " look: ")) {
			n++
		}
	}
	return n
}

func isSaid(t *testing.T, said []string, want ...string) {
	t.Helper()
	for i, w := range want {
		if i >= len(said) || said[i] != w && !(strings.HasSuffix(w, "...") && strings.HasPrefix(said[i], strings.TrimSuffix(w, "..."))) {
			t.Fatalf("line %d is not %q:\n%s", i+1, w, strings.Join(said, "\n"))
		}
	}
	if len(said) != len(want) {
		t.Fatalf("%d lines, want %d:\n%s", len(said), len(want), strings.Join(said, "\n"))
	}
}

const (
	tuesdayNight = "2026-12-08 22:20"
	theWay       = "at the route and the firewalls on the way, the new VM's own included"
	regularly    = "machines that used the source regularly have connected to the new VM (over)"
)

func never(visitor, time.Time) bool { return false }

// A shop's server is moved in the evening. Nobody uses it at night, so nothing is said
// until the shops open; then the tills come, and it is over.
func TestWhoUsedItComesBack(t *testing.T) {
	who := append(visitors("198.51.100", 80, 1433, atWork), visitors("203.0.113", 120, 1433, atWork)...)
	isSaid(t, cutoverOf{who: who, watched: 200, at: tuesdayNight, ports: []int{1433}}.run(t),
		"Wed 08:00 checked: all 200 machines that used the source regularly have connected to the new VM (over)")
}

// A firewall does not let one of two networks pass. That is said when its shops should
// have been open for an hour and a half, by the network and not machine by machine, and
// goes when they come.
func TestANetworkThatCannotReachIt(t *testing.T) {
	opened := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	c := cutoverOf{watched: 200, at: tuesdayNight, ports: []int{1433}, reach: func(v visitor, now time.Time) bool {
		return !strings.HasPrefix(v.Addr.String(), "198.51.100.") || now.After(opened)
	}}
	c.who = append(visitors("198.51.100", 80, 1433, atWork), visitors("203.0.113", 120, 1433, atWork)...)
	said := []string{"Wed 09:35 unknown: 120 of 200 machines that used the source at the same time of day have connected to the new VM. Not yet: 198.51.100.0/24 (80). If they are at work, look " + theWay,
		"Wed 11:05 checked: all 200 machines that used the source regularly have connected to the new VM (over)"}
	isSaid(t, c.run(t), said...)

	// It may be a day off there, so nobody is called for that alone: only when other
	// servers see a good part of them. That stands also when they have gone home.
	for _, n := range []int{20, 40} {
		c.atWork = func(a netip.Addr, day time.Weekday, hour int) bool {
			return strings.HasPrefix(a.String(), "198.51.100.") && int(a.As4()[3]) < 10+n && atWork(day, hour) > 0
		}
		if n == 40 {
			said[0] = "Wed 09:35 look: none of the 80 machines of 198.51.100.0/24 that used the source at the same time of day has connected to the new VM yet, and they are at work: other servers see them. Look " + theWay
		}
		isSaid(t, c.run(t), said...)
	}
	// It is never opened: after four days hcimig stops.
	opened = opened.AddDate(1, 0, 0)
	isSaid(t, c.run(t), said[0], "Sat 21:20 checked: 120 of 200 machines that used the source at the same time of day have connected to the new VM. Until hcimig stopped looking, these had not: 198.51.100.0/24 (80) (over)")
}

// Only one port is shut to them.
func TestANetworkThatMissesOnePort(t *testing.T) {
	who := append(visitors("198.51.100", 40, 443, atWork), visitors("198.51.100", 40, 8443, atWork)...)
	c := cutoverOf{who: append(who, visitors("203.0.113", 40, 8443, atWork)...), watched: 200, at: tuesdayNight, ports: []int{443, 8443}, reach: func(v visitor, _ time.Time) bool {
		return v.Port == 443 || strings.HasPrefix(v.Addr.String(), "203.")
	}}
	isSaid(t, c.run(t), "Wed 09:35 unknown: 80 of 80 machines that used the source at the same time of day have connected to the new VM. Not yet: 198.51.100.0/24 (40, port 8443). If they are at work, look "+theWay,
		"Sat 21:20 checked: 80 of 80 machines that used the source at the same time of day have connected to the new VM. Until hcimig stopped looking, these had not: 198.51.100.0/24 (40, port 8443) (over)")
	c.atWork = func(_ netip.Addr, _ time.Weekday, hour int) bool { return hour == 9 }
	isSaid(t, c.run(t), "Wed 09:35 unknown: 80 of 80...", "Wed 10:35 look: none of the 40 machines of 198.51.100.0/24 that used port 8443 of the source at the same time of day has reached it on the new VM yet, and they are at work: other servers see them. Look "+theWay,
		"Sat 21:20 checked: 80 of 80...")
}

// Days on which nobody works.
func TestADayOffIsNoFinding(t *testing.T) {
	pcs := visitors("198.51.100", 80, 1433, atWork)
	all := append(visitors("198.51.100", 80, 1433, atWork), steady(visitors("192.0.2", 3, 1433, anyTime(1)))...)
	some := func(n, of int) string {
		return fmt.Sprintf("%d of %d machines that used the source at the same time of day have connected to the new VM", n, of)
	}
	// In the middle of a week.
	dayOff := func(v visitor, now time.Time) bool { return v.steady || now.Weekday() != time.Wednesday }
	isSaid(t, cutoverOf{who: pcs, watched: 200, at: tuesdayNight, ports: []int{1433}, reach: dayOff}.run(t),
		"Wed 09:35 unknown: "+some(0, 80)+". Not yet: 198.51.100.0/24 (80). If they are at work, look "+theWay, "Thu 08:00 checked: all 80 "+regularly)
	isSaid(t, cutoverOf{who: all, watched: 200, at: tuesdayNight, ports: []int{1433}, reach: dayOff}.run(t),
		"Wed 00:35 checked: "+some(3, 3), "Wed 09:35 unknown: "+some(3, 83)+". Not yet: 198.51.100.0/24 (80). If they are at work, look "+theWay, "Thu 08:00 checked: all 83 "+regularly)
	// A weekend that hcimig did not see before: nothing is said of who stays at home.
	c := cutoverOf{who: all, watched: 60, at: "2026-12-11 19:20", ports: []int{1433}}
	isSaid(t, c.run(t), "Fri 21:35 checked: "+some(3, 3), "Mon 08:00 checked: all 83 "+regularly)
	// But when nobody at all has come, that is said: it may be the way to it.
	c.who, c.reach = pcs, never
	if said := c.run(t); !strings.HasPrefix(said[0], "Sat 09:35 unknown: "+some(0, 80)+". Not yet: 198.51.100.0/24 (80). If they are at work, look at ") || calls(said) != 0 {
		t.Fatal(strings.Join(said, "\n"))
	}
	// One that has another address now.
	f := usersFound{of: 80, nets: []missingNet{{netPort{netOf(pcs[0].Addr), 0}, 80}}, moved: "192.0.2.80"}
	if _, text := f.words(nil, false); !strings.HasSuffix(text, "If they are at work, look there whether they use its new address, 192.0.2.80, and "+theWay) {
		t.Fatal(text)
	}
}

// A server that was always connected holds the old address: it is named after 25
// minutes, also at night. One that is off for its own cutover is not, and has its own 25
// minutes afterwards; it comes from another address then. What hcimig does not know, or
// is somebody's PC, may wait for that person: it is only counted, later.
func TestAServerThatWasAlwaysThere(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	start, _ := time.Parse("2006-01-02 15:04", tuesdayNight)
	who := steady(visitors("192.0.2", 4, 5432, anyTime(1)))
	k := &talks{Site: "/"}
	for h := hourOf(start) - 30; h < hourOf(start); h++ {
		in := &sockets.Talks{}
		for _, v := range who {
			in.Users = append(in.Users, sockets.PortUsers{Port: v.Port, From: []netip.Addr{v.Addr}, Steady: 1})
		}
		k.add(h, in, nil)
	}
	m.mu.Lock()
	app := r.source("src-app", "192.0.2.10", false, "Windows Server 2019 Standard")
	mon := r.source("src-mon", "192.0.2.11", false, "Debian GNU/Linux 12")
	pc := r.source("src-pc", "192.0.2.12", false, "Windows 10 Pro")
	app.Name, mon.Name, pc.Name, pc.Machine.Platform, app.Machine.Platform = "shop-app", "monitor", "desk-7", "windows", "windows"
	j := &Job{ID: "app", Name: "shop-app", State: "cutover", SourceNode: app.ID, SrcAddrsCut: [][]string{{"192.0.2.10/24"}}}
	m.Jobs["app"], app.JobID = j, "app"
	m.mu.Unlock()
	k.New = &newTalks{From: start, Open: map[int]time.Time{5432: start}, Back: map[sockets.User]bool{}}
	is := func(after time.Duration, want string) {
		t.Helper()
		k.New.AsOf = start.Add(after)
		f, know := m.usersMissing("db", k)
		state, text := f.words(know, false)
		if f.of == 0 {
			state, text = "", ""
		}
		if got := state + ": " + text; got != want {
			t.Fatalf("after %s: %s\nwant %s", after, got, want)
		}
	}
	const always = ": connected to the source day and night, not to the new VM yet. Look there at the address of the server, or start the program again"
	is(24*time.Minute, ": ")
	is(25*time.Minute, "unknown: 0 of 1 machines that used the source at the same time of day have connected to the new VM. monitor (192.0.2.11)"+always)
	is(2*time.Hour, "unknown: 0 of 1 machines that used the source at the same time of day have connected to the new VM. monitor (192.0.2.11)"+always)
	m.mu.Lock()
	j.State, j.Check, j.VMAddrs = "done", &AfterCheck{State: checkOK}, []VMAddr{{From: "guest", Addrs: []string{"192.0.2.200/24"}}}
	mon.LastSeen = time.Now().Add(-time.Hour) // somebody shut it down
	m.mu.Unlock()
	is(2*time.Hour+20*time.Minute, "unknown: 0 of 2 machines that used the source at the same time of day have connected to the new VM. Not yet: desk-7 (192.0.2.12), 192.0.2.13")
	is(2*time.Hour+45*time.Minute, "unknown: 0 of 3 machines that used the source at the same time of day have connected to the new VM. Not yet: desk-7 (192.0.2.12), 192.0.2.13. shop-app (192.0.2.10)"+always)
	for _, a := range []string{"192.0.2.200", "192.0.2.12", "192.0.2.13"} {
		k.New.Back[sockets.User{Port: 5432, Addr: netip.MustParseAddr(a)}] = true
	}
	is(3*time.Hour, "checked: 3 of 3 machines that used the source at the same time of day have connected to the new VM")
	// A known one that came, but not on the port that it had held all the time.
	k.New.Open[443] = start
	delete(k.New.Back, sockets.User{Port: 5432, Addr: netip.MustParseAddr("192.0.2.200")})
	k.New.Back[sockets.User{Port: 443, Addr: netip.MustParseAddr("192.0.2.200")}] = true
	is(3*time.Hour, "unknown: 3 of 3 machines that used the source at the same time of day have connected to the new VM. shop-app (192.0.2.10, port 5432)"+always)
}

// Which machine is at which address is kept for some minutes: a word of a new VM does not
// look through all machines. What a machine does is as it is now, one that is gone is not
// named, and a new one, or a new address, is known after these minutes.
func TestWhoIsAtAnAddressIsKept(t *testing.T) {
	r := newCheckRig(t)
	m, clock := r.m, time.Now()
	m.now = func() time.Time { return clock }
	k := &talks{Site: "/", Users: map[sockets.User]week{}, Calls: map[netip.AddrPort]who{}, New: &newTalks{}}
	for i := 1; i < 6; i++ {
		k.Users[sockets.User{Port: 443, Addr: netip.MustParseAddr(fmt.Sprint("192.0.2.", i))}] = week{}
	}
	k.Calls[netip.MustParseAddrPort("192.0.2.6:1433")] = who{}
	k.New.Reached = map[sockets.User]heard{{Port: 22, Addr: netip.MustParseAddr("192.0.2.7")}: {}}
	k.New.Silent = map[sockets.User]heard{{Port: 22, Addr: netip.MustParseAddr("192.0.2.8")}: {}}
	m.mu.Lock()
	defer m.mu.Unlock()
	job := func(id, addr string) *Job {
		j := &Job{ID: id, Name: id, State: "synced", SourceNode: r.source("src-"+id, addr, false, "Debian GNU/Linux 12").ID}
		m.Jobs[id], m.Nodes["src-"+id].JobID = j, id
		return j
	}
	is := func(when, want string) {
		t.Helper()
		var l []string
		for a, p := range m.partnersLately(k, "own") {
			l = append(l, a.String()[len("192.0.2."):]+" "+p.name+map[bool]string{true: " (away)"}[p.away])
		}
		sort.Strings(l)
		if got := strings.Join(l, ", "); got != want {
			t.Fatalf("%s: %s\nwant %s", when, got, want)
		}
	}
	a := r.source("a", "192.0.2.1", false, "Debian GNU/Linux 12")
	r.source("b", "192.0.2.2", false, "Debian GNU/Linux 12")
	db := job("db", "192.0.2.6")
	job("own", "192.0.2.5")
	r.source("nobody asks", "192.0.2.99", false, "Debian GNU/Linux 12")
	is("at first", "1 a, 2 b, 6 db")

	kept := m.whoAt["/"]
	a.LastSeen = time.Now().Add(-time.Hour)
	delete(m.Nodes, "b")
	is("one is off, one is deleted", "1 a (away), 6 db")
	db.State, db.Check = "done", &AfterCheck{State: checkOK}
	db.VMAddrs = []VMAddr{{From: "guest", Addrs: []string{"192.0.2.7/24"}}}
	job("web", "192.0.2.3")
	a.Machine.NICs[0].Addrs[0] = "192.0.2.4/24"
	is("one is cut over with a new address, one is new, one has another address", "6 db")
	clock = clock.Add(pairsKept)
	m.mu.Unlock()
	m.usersMissing("own", k)
	m.callsMissing("own", k)
	m.mu.Lock()
	if m.whoAt["/"] != kept {
		t.Error("it was made anew within its time")
	}
	is("until its time is over", "6 db")
	clock = clock.Add(time.Second)
	is("after its time", "3 web, 4 a (away), 6 db, 7 db")

	// Another machine has the same address as the one that asks: it is found, whichever of
	// the two was looked at first.
	job("twin", "192.0.2.5")
	for i := 0; i < 20; i++ {
		m.whoAt = nil
		is("two with one address", "3 web, 4 a (away), 5 twin, 6 db, 7 db")
	}
	now := m.partnersNow("/", "own")
	for a, p := range m.partnersLately(k, "own") {
		if !reflect.DeepEqual(now[a], p) {
			t.Errorf("%s: %+v, and by the look through all %+v", a, p, now[a])
		}
	}

	// A site from which nobody asks any more does not stay.
	clock = clock.Add(pairsKept + time.Second)
	m.partnersLately(&talks{Site: "198.51.100.1/"}, "")
	if len(m.whoAt) != 1 || m.whoAt["198.51.100.1/"] == nil {
		t.Errorf("kept: %d sites", len(m.whoAt))
	}
}

// A service that somebody starts hours later: its users have their time from then on.
func TestAPortThatOpensLate(t *testing.T) {
	who := append(visitors("198.51.100", 40, 1433, atWork), visitors("198.51.100", 40, 443, atWork)...)
	isSaid(t, cutoverOf{who: who, watched: 200, at: tuesdayNight, ports: []int{443, 1433}, opens: map[int]time.Duration{1433: 14 * time.Hour}}.run(t),
		"Wed 08:00 checked: all 40 machines that used the source regularly have connected to the new VM (over)")
}

// Where all is well, hcimig does not call a whole network missing: not for tills that
// connect for a second every few minutes, not for people who come and go, whatever day it
// is.
func TestUsersThatComeRarely(t *testing.T) {
	bad := 0
	for seed := int64(0); seed < 60; seed++ {
		rnd := rand.New(rand.NewSource(seed))
		var who []visitor
		for n := 1; n < 6; n++ {
			p, office := rnd.Float64(), rnd.Intn(2) == 0
			who = append(who, visitors(fmt.Sprintf("10.20.%d", n), 1+rnd.Intn(12), []int{443, 1433, 0}[rnd.Intn(3)], func(d time.Weekday, h int) float64 {
				if office && atWork(d, h) == 0 {
					return 0
				}
				return p
			})...)
		}
		said := cutoverOf{who: who, watched: 24 + rnd.Intn(200), at: tuesdayNight, ports: []int{443, 1433}, seed: seed, step: 15 * time.Minute,
			atWork: func(_ netip.Addr, day time.Weekday, hour int) bool { return atWork(day, hour) > 0 }}.run(t)
		if calls(said) > 0 {
			bad++
			t.Logf("seed %d\n%s", seed, strings.Join(said, "\n"))
		}
	}
	if bad > 0 {
		t.Fatalf("%d of 60 called somebody", bad)
	}
}

// Who is seen by another server at hours at which it does not use that one day and night
// is at work. A PC that was left on is not.
func TestWhoIsAtWork(t *testing.T) {
	m := &Manager{}
	k := &talks{Site: "/"}
	on, up := netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("192.0.2.8")
	start := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for h := 0; h < 58; h++ {
		at, in := start.Add(time.Duration(h)*time.Hour), &sockets.Talks{}
		in.Users = []sockets.PortUsers{{Port: 445, From: []netip.Addr{on}}}
		if atWork(at.Weekday(), at.Hour()) > 0 {
			in.Users[0].From = append(in.Users[0].From, up)
		}
		k.add(hourOf(at), in, nil)
		m.seenAt(k, in, hourOf(at))
	}
	last := hourOf(start.Add(57 * time.Hour)) // Wednesday, 9:00
	w := m.usersAt[siteAddr{"/", up}]
	if len(m.usersAt) != 1 || !w.has(last) || !w.has(last-1) || w.has(last-2) || !w.has(last-16) || w.has(last+1) || w.has(last-64) {
		t.Fatalf("%v, at %d", m.usersAt, last)
	}
	m.seenAt(k, &sockets.Talks{}, last+63)
	if len(m.usersAt) != 1 {
		t.Fatal("forgotten too early")
	}
	if m.seenAt(k, &sockets.Talks{}, last+64); len(m.usersAt) != 0 {
		t.Fatalf("still known: %v", m.usersAt)
	}
}

// What an agent says goes into a file of its own and out of it with the machine; a
// manager's own looks are nobody's use; an agent is asked until its machine is cut over.
func TestTalksAreKept(t *testing.T) {
	quickPolls(t)
	r := newCheckRig(t)
	m := r.m
	now := time.Date(2026, 12, 8, 10, 4, 0, 0, time.UTC)
	m.mu.Lock()
	m.now = func() time.Time { return now }
	n := r.source("src-a", "192.0.2.60", false, "Debian GNU/Linux 12")
	const secret = "s3"
	n.Secret = secret
	m.mu.Unlock()
	h := m.Handler()
	poll := func(secret, body string) (code int, asked bool) {
		q := httptest.NewRequest("POST", "https://192.0.2.1/api/node/poll", strings.NewReader(`{"order":"","talks":`+body+`}`))
		q.Header.Set("X-Hcimig-Node", "src-a:"+secret)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, q)
		var out struct{ Talks bool }
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out.Talks
	}
	own := ""
	for a := range m.ownIPs() {
		own = a.String()
	}
	say := func(body string, still bool) {
		t.Helper()
		if code, asked := poll(secret, body); code != 200 || asked != still {
			t.Fatalf("%d, asked for more %v", code, asked)
		}
	}
	users := `{"ago_s":3700,"users":[{"port":1433,"from":["198.51.100.7","198.51.100.8"` + map[bool]string{true: `,"` + own + `"`}[own != ""] + `],"steady":1}],"calls":[{"to":"192.0.2.9:25","by":"mailer"},{"to":"192.0.2.9:26","silent":true}]}`
	if code, asked := poll("wrong", users); code == 200 || asked || m.readTalks("src-a").Watched.count() != 0 {
		t.Fatal("taken from anybody", code)
	}
	say(`null`, true)
	say(users, true)
	k := m.readTalks("src-a")
	seven := sockets.User{Port: 1433, Addr: netip.MustParseAddr("198.51.100.7")}
	if h := int(hourOf(now)-1) % weekHours; !k.Watched.has(h) || len(k.Users) != 2 || !k.Users[seven].has(h) || len(k.Steady) != 1 || !k.Steady[seven].has(h) || len(k.Calls) != 1 || n.UsedBy != 2 {
		t.Fatalf("%+v, used by %d", k, n.UsedBy)
	}
	now = now.Add(time.Hour)
	say(`{"ago_s":3700,"users":[{"port":1433,"from":["198.51.100.8"]}],"calls":[{"to":"192.0.2.9:25","silent":true}]}`, true)
	mail := netip.MustParseAddrPort("192.0.2.9:25") // it gave no answer in this hour
	if c, h := m.readTalks("src-a").Calls[mail], int(hourOf(now)-1)%weekHours; c.By != "mailer" || c.Hours.count() != 1 || c.Hours.has(h) || c.Not == nil || c.Not.count() != 1 || !c.Not.has(h) {
		t.Fatalf("%+v", c)
	}
	now = now.Add(6*24*time.Hour + 23*time.Hour) // the same hour, a week later: one of them does not come any more
	say(`{"ago_s":3700}`, true)
	if k = m.readTalks("src-a"); len(k.Users) != 1 || k.usedBy() != 1 || len(k.Steady)+len(k.Calls) != 0 {
		t.Fatalf("%+v", k)
	}

	m.mu.Lock()
	j := &Job{ID: "a", Name: "a", Destination: "d", State: "synced", SourceNode: "src-a"}
	m.Jobs["a"], n.JobID = j, "a"
	m.lookBefore(j)
	m.save()
	m.mu.Unlock()
	m.Flush()
	copied := func() bool { _, err := os.Stat(m.talksPath("a")); return err == nil }
	for i := 0; i < 200 && !copied(); i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if j.Users == nil || j.NewLook == nil || len(m.readTalks("a").Users) != 1 {
		t.Fatalf("%+v %+v", j.Users, j.NewLook)
	}
	say(`null`, true)
	m.mu.Lock()
	j.State = "done"
	m.mu.Unlock()
	say(`{"ago_s":3700}`, false) // it is cut over
	m.mu.Lock()
	delete(m.Jobs, "a")
	delete(m.Nodes, "src-a")
	m.save()
	m.mu.Unlock()
	m.Flush()
	if l, _ := filepath.Glob(filepath.Join(m.cfg.DataDir, stateDir, talksDir, "*")); len(l) != 0 {
		t.Fatalf("left behind: %v", l)
	}
}

// A crowd that is not the same twice does not push out the few that are always there.
func TestTalksOfACrowd(t *testing.T) {
	k := &talks{}
	always := netip.MustParseAddr("192.0.2.7")
	for h := int64(0); h < 30; h++ {
		p := sockets.PortUsers{Port: 443, From: []netip.Addr{always}, Steady: 1}
		for i := 0; i < 3000; i++ {
			p.From = append(p.From, netip.AddrFrom4([4]byte{10, byte(h), byte(i / 250), byte(i % 250)}))
		}
		k.add(h, &sockets.Talks{Users: []sockets.PortUsers{p}}, nil)
	}
	if len(k.Users) != talkUsersMost || k.Users[sockets.User{Port: 443, Addr: always}].count() != 30 {
		t.Fatalf("%d kept, the one that matters %d times", len(k.Users), k.Users[sockets.User{Port: 443, Addr: always}].count())
	}
}

// From the reports of the new system to the row, the list, and the end.
func TestTheNewSystemSaysWhoIsConnected(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	src := r.source("src-db", "192.0.2.60", false, "Debian GNU/Linux 12")
	src.UsedBy = 3
	start := time.Now()
	k := &talks{Site: m.siteOf(src)}
	var ports []sockets.PortUsers
	for _, a := range []string{"192.0.2.10", "192.0.2.11", "192.0.2.12"} {
		ports = append(ports, sockets.PortUsers{Port: 5432, From: []netip.Addr{netip.MustParseAddr(a)}, Steady: 1})
	}
	for h := hourOf(start) - 48; h < hourOf(start); h++ {
		k.add(h, &sockets.Talks{Users: ports}, nil)
	}
	m.mu.Unlock()
	if err := m.writeTalks("src-db", k); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	app := r.source("src-app", "192.0.2.10", false, "Debian GNU/Linux 12")
	app.Name = "shop-app"
	j := r.cut(t, "db", lookPlaced, func(j *Job) {
		j.SourceNode, j.SourceAfter, j.Tools, j.ToolsKey = "src-db", "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		m.lookBefore(j)
	})
	if j.Users == nil || !j.lookOpen() {
		t.Fatalf("%+v %+v", j.Users, j.NewLook)
	}
	m.mu.Unlock()
	for i := 0; i < 200 && len(m.readTalks("db").Users) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	say := func(after time.Duration, from ...string) (time.Duration, bool) {
		in := &toolsReportIn{Open: &inventory.OpenPorts{TCP: []inventory.Listen{{Port: 5432, By: "postgres"}}}}
		if len(from) > 0 {
			in.Talks = &sockets.Talks{Users: []sockets.PortUsers{{Port: 5432, From: addrsOf(from)}}}
		}
		return m.lookSaid("db", in, start.Add(after))
	}
	if again, who := say(time.Second); again != openAgainLate || !who {
		t.Fatalf("again after %s, who %v", again, who)
	}
	if again, _ := say(10*time.Minute, "192.0.2.10"); again != openAgainLate || j.Check.State != checkOK || j.Check.row(rowUsers) != nil {
		t.Fatalf("again after %s: %+v", again, j.Check)
	}
	say(26 * time.Minute)
	m.mu.Lock()
	rowIs(t, j, rowUsers, rowChecked, "1 of 1 machines that used")
	m.mu.Unlock()
	say(3 * time.Hour)
	m.mu.Lock()
	rowIs(t, j, rowUsers, rowUnknown, "1 of 3 machines that used the source at the same time of day have connected to the new VM. Not yet: 192.0.2.11, 192.0.2.12")
	if j.Check.State != checkOK || *j.Users != (UsersBack{Of: 3, Back: 1}) {
		t.Fatalf("%+v %+v", j.Check, j.Users)
	}
	m.mu.Unlock()
	var list struct {
		Of, Back int
		Missing  []struct {
			Addr, Name, Network string
			Ports               []int
			Always              bool
		}
	}
	w := httptest.NewRecorder()
	m.hJobUsers(w, "db")
	if code, b := w.Code, w.Body.String(); code != 200 || json.Unmarshal([]byte(b), &list) != nil || list.Of != 3 || len(list.Missing) != 2 || list.Missing[0].Addr != "192.0.2.11" || list.Missing[0].Network != "192.0.2.0/24" || len(list.Missing[0].Ports) != 1 || !list.Missing[0].Always {
		t.Fatalf("%d %s", code, b)
	}
	j.Tools, j.ToolsReport = "running", &ToolsReport{Event: "ok"}
	if again, _ := say(4*time.Hour, "192.0.2.11", "192.0.2.12", "198.51.100.77"); again != 0 || j.lookOpen() || j.ToolsKey != nil {
		t.Fatalf("again after %s, %+v", again, j.NewLook)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rowIs(t, j, rowUsers, rowChecked, "all 3 machines that used the source regularly have connected to the new VM")
	if j.Check.State != checkOK || !j.Users.Over {
		t.Fatalf("%+v %+v", j.Check, j.Users)
	}
}
