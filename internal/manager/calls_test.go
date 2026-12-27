package manager

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
)

// partnerOf is somebody that a server calls: the program, the chance that it does so in an
// hour, and when nobody there answers.
type partnerOf struct {
	to  netip.AddrPort
	by  string
	at  func(day time.Weekday, hour int) float64
	off func(at time.Time) bool
}

// (These are private addresses, as such servers have them; 203.0.113.0/24 is on the internet.)
func calling(by string, at func(time.Weekday, int) float64, to ...string) (l []partnerOf) {
	for _, a := range to {
		l = append(l, partnerOf{to: netip.MustParseAddrPort(a), by: by, at: at})
	}
	return l
}

func atHour(hour int) func(time.Weekday, int) float64 {
	return func(_ time.Weekday, h int) float64 {
		if h == hour {
			return 1
		}
		return 0
	}
}

// What the new VM sees of a call.
const (
	itAnswers = iota
	isSilent
	isNotSeen // refused at once, or not made
)

// callsAfter lets hcimig watch whom a server calls for so many hours, moves it at the
// moment, and goes on for four days. It returns what the row of the check says, each time
// that it changes.
type callsAfter struct {
	whom    []partnerOf
	more    []partnerOf // only the new VM calls these
	watched int
	at      string
	new     func(p partnerOf, now time.Time) int // nil: as the source
	know    map[netip.Addr]partner
	was     []string // its own addresses of before
	step    time.Duration
	seed    int64
}

func (c callsAfter) run(t *testing.T) (said []string) {
	t.Helper()
	rnd := rand.New(rand.NewSource(c.seed + 1))
	start, err := time.Parse("2006-01-02 15:04", c.at)
	if err != nil {
		t.Fatal(err)
	}
	k := &talks{}
	for h := hourOf(start) - int64(c.watched); h < hourOf(start); h++ {
		at, in := time.Unix(h*3600, 0).UTC(), &sockets.Talks{}
		for _, p := range c.whom {
			if rnd.Float64() < p.at(at.Weekday(), at.Hour()) {
				in.Calls = append(in.Calls, sockets.Called{To: p.to, By: p.by, Silent: p.off != nil && p.off(at)})
			}
		}
		k.add(h, in, nil)
	}
	if c.step == 0 {
		c.step = 5 * time.Minute
	}
	was, to := map[netip.Addr]bool{}, ""
	for _, a := range c.was {
		was[netip.MustParseAddr(a)], to = true, "10.30.2.200"
	}
	k.New = &newTalks{From: start}
	last := ""
	for now := start; now.Sub(start) < usersFor+c.step; now = now.Add(c.step) {
		k.New.AsOf = now
		var in []sockets.Called
		for _, p := range append(append([]partnerOf{}, c.whom...), c.more...) {
			chance := p.at(now.Weekday(), now.Hour())
			if chance < 1 {
				chance *= c.step.Hours()
			}
			if rnd.Float64() >= chance {
				continue
			}
			is := itAnswers
			if c.new != nil {
				is = c.new(p, now)
			}
			if p.off != nil && p.off(now) && is == itAnswers {
				is = isSilent
			}
			if is != isNotSeen {
				in = append(in, sockets.Called{To: p.to, By: p.by, Silent: is == isSilent})
			}
		}
		k.New.calls(k, in)
		f := k.calls(c.know, was, to, false)
		over := f.settled || now.Sub(start) >= usersFor
		say := ""
		if f.of+len(f.old)+f.outside > 0 {
			state, text := f.words(c.know, to, over)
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

const reachedOf = "%s: the new VM has reached %d of %d machines that the source connected to at the same time of day"

// A shop's application server: its database, the bank at night, the domain.
func shop() []partnerOf {
	return append(append(append(calling("php-fpm", anyTime(1), "10.30.2.21:3306"), calling("winscp", atHour(2), "203.0.113.9:22")...),
		calling("lsass", anyTime(1), "10.30.2.5:389", "10.30.2.5:49670")...), calling("svchost", anyTime(0.3), "10.30.2.5:445", "10.30.2.5:88")...)
}

// All is well: after 25 minutes the ones that are always there are counted, and it is over
// when the last one was called again.
func TestWhomItCallsIsReached(t *testing.T) {
	isSaid(t, callsAfter{whom: shop(), watched: 200, at: tuesdayNight}.run(t),
		"Tue 22:45 "+fmt.Sprintf(reachedOf, "checked", 2, 2), "Wed 02:00 checked: the new VM has reached all 3 machines that the source connected to regularly (over)")
	// One partner, and a server that calls nobody by habit.
	isSaid(t, callsAfter{whom: shop()[:1], watched: 200, at: tuesdayNight}.run(t), "Tue 22:45 checked: the new VM has reached the one machine that the source connected to regularly (over)")
	isSaid(t, callsAfter{whom: calling("curl", anyTime(0.01), "10.30.2.21:80"), watched: 200, at: tuesdayNight, seed: 3}.run(t), "Tue 22:45  (over)")
}

// The firewall does not know the new address of the server, or the partner does not.
func TestAPartnerThatGivesNoAnswer(t *testing.T) {
	added := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	c := callsAfter{whom: shop(), watched: 200, at: tuesdayNight, new: func(p partnerOf, now time.Time) int {
		if p.to.Port() == 3306 && now.Before(added) {
			return isSilent
		}
		return itAnswers
	}}
	const db = "look: the new VM gets no answer from 10.30.2.21 (port 3306, php-fpm). The source got one at this time of day. Look at the route and the firewalls on the way"
	isSaid(t, c.run(t), "Tue 22:45 "+db, "Wed 10:00 checked: the new VM has reached all 3 machines that the source connected to regularly (over)")
	c.was = []string{"10.30.2.10"}
	isSaid(t, c.run(t), "Tue 22:45 "+db+", and whether they let its new address, 10.30.2.200, through", "Wed 10:00 checked: ...")
	// It never answers: that stands when hcimig stops looking.
	added = added.AddDate(1, 0, 0)
	c.was = nil
	isSaid(t, c.run(t), "Tue 22:45 "+db, "Sat 21:20 "+db+" (over)")
	// Refused at once: the new system does not see that it called. The bank at night, too.
	c.new = func(p partnerOf, _ time.Time) int {
		if p.to.Port() == 3306 || p.to.Port() == 22 {
			return isNotSeen
		}
		return itAnswers
	}
	const always = ". 10.30.2.21 (port 3306, php-fpm): connected to the source day and night, not to the new VM yet. See whether the program that connects there runs on the new VM"
	isSaid(t, c.run(t), "Tue 22:45 "+fmt.Sprintf(reachedOf, "unknown", 1, 2)+always, "Wed 03:35 "+fmt.Sprintf(reachedOf, "unknown", 1, 3)+". Not reached yet: 203.0.113.9 (port 22, winscp)"+always,
		"Sat 21:20 "+fmt.Sprintf(reachedOf, "unknown", 1, 3)+". Until hcimig stopped looking, it had not reached these: 10.30.2.21 (port 3306, php-fpm), 203.0.113.9 (port 22, winscp) (over)")
	// hcimig knows that it is off, or being moved itself.
	c.know = map[netip.Addr]partner{netip.MustParseAddr("10.30.2.21"): {name: "shop-db", away: true}}
	c.whom = c.whom[:1]
	isSaid(t, c.run(t), "Tue 22:45  (over)")
	c.new = func(partnerOf, time.Time) int { return isSilent }
	isSaid(t, c.run(t), "Tue 22:45  (over)")
	// At an hour at which the source never asked it: nobody knows whether it answers then.
	c = callsAfter{whom: append(shop()[:1:1], calling("orders", atHour(2), "203.0.113.9:22")...), more: calling("orders", anyTime(1), "203.0.113.9:22"), watched: 200, at: tuesdayNight, new: func(p partnerOf, now time.Time) int {
		if p.to.Port() == 22 && now.Hour() != 2 {
			return isSilent
		}
		return itAnswers
	}}
	isSaid(t, c.run(t), "Tue 22:45 "+fmt.Sprintf(reachedOf, "checked", 1, 1), "Wed 02:00 checked: the new VM has reached all 2 machines that the source connected to regularly (over)")
}

// Somebody's PC is off at night, a printer is switched off, one of three hundred devices
// has no electricity: no answer from these says nothing of the way.
func TestMachinesThatAreOff(t *testing.T) {
	night := func(at time.Time) bool { return at.Hour() < 7 || at.Hour() > 18 }
	office := calling("agent", anyTime(1), "10.30.2.21:5432", "10.30.9.7:445")
	office[1].off = night
	isSaid(t, callsAfter{whom: office, watched: 200, at: tuesdayNight}.run(t), "Tue 22:45 "+fmt.Sprintf(reachedOf, "checked", 1, 1), "Wed 07:00 checked: the new VM has reached all 2 machines that the source connected to regularly (over)")
	// It was off in every third hour, whatever the time: today it is, for the whole day.
	office[1].off = func(at time.Time) bool {
		return hourOf(at)%3 == 0 || at.After(time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC))
	}
	if said := (callsAfter{whom: office, watched: 200, at: tuesdayNight}).run(t); calls(said) != 0 {
		t.Fatal(strings.Join(said, "\n"))
	}
	var devices []partnerOf
	for i := 0; i < 300; i++ {
		devices = append(devices, calling("poller", anyTime(1), fmt.Sprintf("10.20.%d.%d:102", i/10, 10+i%10))...)
	}
	broken := 14 // each in a network of its own
	c := callsAfter{whom: devices, watched: 200, at: tuesdayNight, step: 15 * time.Minute, new: func(p partnerOf, _ time.Time) int {
		if b := p.to.Addr().As4(); int(b[2]) < broken && b[3] == 10 {
			return isSilent
		}
		return itAnswers
	}}
	c.know = map[netip.Addr]partner{}
	said := c.run(t)
	if !strings.HasPrefix(said[0], "Tue 22:50 "+fmt.Sprintf(reachedOf, "unknown", 286, 300)+". Not reached yet: 10.20.0.10 (port 102, poller), 10.20.1.10") || calls(said) != 0 {
		t.Fatal(strings.Join(said, "\n"))
	}
	// A twentieth of all; or one that hcimig knows to run.
	broken = 15
	if said = c.run(t); calls(said) != 1 || !strings.Contains(said[0], "the new VM gets no answer from ") || !strings.Contains(said[0], " +10. The source got one") {
		t.Fatal(strings.Join(said, "\n"))
	}
	broken = 14
	c.know[netip.MustParseAddr("10.20.3.10")] = partner{name: "press-3"}
	if said = c.run(t); calls(said) != 1 || !strings.Contains(said[0], "look: the new VM gets no answer from press-3 (10.20.3.10, port 102, poller). ") {
		t.Fatal(strings.Join(said, "\n"))
	}
	// A network of which nobody answers: that is the way there.
	c.know, c.new = nil, func(p partnerOf, _ time.Time) int {
		if p.to.Addr().As4()[2] == 7 {
			return isSilent
		}
		return itAnswers
	}
	if said = c.run(t); calls(said) != 1 || !strings.Contains(said[0], "look: the new VM has no connection to any of the 10 machines of 10.20.7.0/24 that") {
		t.Fatal(strings.Join(said, "\n"))
	}
}

// The second card of a server that collects values is on the wrong network, or nobody
// started its program.
func TestANetworkThatItDoesNotReach(t *testing.T) {
	var whom []partnerOf
	for i := 0; i < 30; i++ {
		whom = append(whom, calling("collect", anyTime(1), fmt.Sprintf("10.30.9.%d:44818", 10+i))...)
	}
	c := callsAfter{whom: append(whom, shop()[0]), watched: 40, at: tuesdayNight, new: func(p partnerOf, _ time.Time) int {
		if p.by == "collect" {
			return isNotSeen
		}
		return itAnswers
	}}
	const text = "look: the new VM has no connection to any of the %d machines of 10.30.9.0/24 that the source was connected to day and night. Look at its network card and the route for that network, and whether the program runs that connects to them"
	isSaid(t, c.run(t), "Tue 22:45 "+fmt.Sprintf(text, 30), "Sat 21:20 "+fmt.Sprintf(text, 30)+" (over)")
	c.new = nil
	isSaid(t, c.run(t), "Tue 22:45 checked: the new VM has reached all 31 machines that the source connected to regularly (over)")
}

// A domain controller, or a node of a database, is chosen anew when a system starts. The
// one that it had before is not missed.
func TestAnotherOneDoesTheSameWork(t *testing.T) {
	c := callsAfter{whom: shop(), more: calling("lsass", anyTime(1), "10.30.2.6:389", "10.30.2.6:49671"), watched: 200, at: tuesdayNight, new: func(p partnerOf, _ time.Time) int {
		if p.to.Addr().String() == "10.30.2.5" {
			return isNotSeen
		}
		return itAnswers
	}}
	isSaid(t, c.run(t), "Tue 22:45 "+fmt.Sprintf(reachedOf, "checked", 1, 1), "Wed 02:00 checked: the new VM has reached all 2 machines that the source connected to regularly (over)")
	// One that was called at its own time takes nobody's place: two partners' files.
	c = callsAfter{whom: append(calling("orders", anyTime(1), "203.0.113.9:22"), calling("orders", atHour(23), "203.0.113.77:22")...), watched: 200, at: tuesdayNight, new: func(p partnerOf, _ time.Time) int {
		if p.to.Addr().String() == "203.0.113.9" {
			return isNotSeen
		}
		return itAnswers
	}}
	if said := c.run(t); !strings.HasPrefix(said[0], "Wed 00:35 "+fmt.Sprintf(reachedOf, "unknown", 1, 2)+". Not reached yet: 203.0.113.9 (port 22, orders)") {
		t.Fatal(strings.Join(said, "\n"))
	}
}

// A setting names an address of before the cutover: that is certain, and said at once where
// an old machine answers. What the new one writes goes there.
func TestAnAddressOfBefore(t *testing.T) {
	db := netip.MustParseAddr("10.30.2.21")
	c := callsAfter{whom: shop()[:1], more: calling("php-fpm", anyTime(1), "10.30.2.10:3306", "10.30.2.10:445"), watched: 200, at: tuesdayNight, was: []string{"10.30.2.10"}}
	const text = "look: the new VM still connects to addresses of before a cutover: %s. Put the new address into the settings of these programs"
	const there = ". An old machine answers there: what they write goes to it"
	if said := c.run(t); said[0] != "Tue 22:20 "+fmt.Sprintf(text, "10.30.2.10 → 10.30.2.200 (port 3306, php-fpm)")+there {
		t.Fatal(strings.Join(said, "\n"))
	}
	silent := func(p partnerOf, _ time.Time) int {
		if p.to.Addr() != db || p.to.Port() == 445 {
			return isSilent
		}
		return itAnswers
	}
	c.new = silent
	if said := c.run(t); said[0] != "Tue 22:30 "+fmt.Sprintf(text, "10.30.2.10 → 10.30.2.200 (port 3306, php-fpm)") {
		t.Fatal(strings.Join(said, "\n"))
	}
	// Its database was cut over before, to another address.
	start, _ := time.Parse("2006-01-02 15:04", tuesdayNight)
	c.more, c.new = nil, nil
	moved := partner{name: "shop-db", now: addrsOf([]string{"10.30.2.121"}), since: start.Add(-time.Hour)}
	c.know = map[netip.Addr]partner{db: moved, moved.now[0]: moved}
	if said := c.run(t); said[0] != "Tue 22:20 "+fmt.Sprintf(text, "10.30.2.21 → 10.30.2.121 (shop-db, port 3306, php-fpm)")+there {
		t.Fatal(strings.Join(said, "\n"))
	}
	// Nobody calls it there any more: it is not waited for at the address of before.
	c.new = func(partnerOf, time.Time) int { return isNotSeen }
	isSaid(t, c.run(t), "Tue 22:45  (over)")
	c.new = nil
	// It was moved later: that it was called there before says nothing.
	moved.since = start.Add(10 * time.Minute)
	c.know[db] = moved
	if said := c.run(t); calls(said) != 0 {
		t.Fatal(strings.Join(said, "\n"))
	}
	// It has its old address: nothing to say.
	moved.now = append(moved.now, db)
	c.know[db] = moved
	isSaid(t, c.run(t), "Tue 22:45 checked: the new VM has reached the one machine that the source connected to regularly (over)")
}

// Nothing on the internet answers. The addresses there are others every day, so none of
// them has to be known; one that answers is enough.
func TestNoWayToTheInternet(t *testing.T) {
	c := callsAfter{watched: 200, at: tuesdayNight, more: calling("java", anyTime(1), "203.0.113.50:443", "203.0.113.51:443", "203.0.113.52:443")}
	for i := 0; i < 40; i++ {
		c.whom = append(c.whom, calling("java", anyTime(0.2), fmt.Sprintf("203.0.113.%d:443", 100+i))...)
	}
	c.whom = append(c.whom, shop()[0])
	quiet := func(p partnerOf, _ time.Time) int {
		if p.to.Port() == 443 {
			return isSilent
		}
		return itAnswers
	}
	c.new = quiet
	const text = "look: the new VM does not reach the internet: it has tried "
	if said := c.run(t); !strings.HasPrefix(said[0], "Tue 22:45 "+text) || !strings.HasSuffix(said[0], " addresses there, and none answers. The source reached some at this time of day. Look at its gateway, and whether the firewall lets it out") {
		t.Fatal(strings.Join(said, "\n"))
	}
	c.new = func(p partnerOf, now time.Time) int {
		if p.to.Addr().String() == "203.0.113.51" {
			return itAnswers
		}
		return quiet(p, now)
	}
	if said := c.run(t); calls(said) != 0 {
		t.Fatal(strings.Join(said, "\n"))
	}
	// Windows asks its maker for updates by itself: nobody works with that.
	c.new, c.whom = quiet, append(shop()[:1:1], calling("svchost", anyTime(1), "203.0.113.80:443")...)
	c.more = nil
	isSaid(t, c.run(t), "Tue 22:45 checked: the new VM has reached the one machine that the source connected to regularly (over)")
	// The source did not reach the internet either.
	c.more, c.whom = calling("java", anyTime(1), "203.0.113.50:443", "203.0.113.51:443", "203.0.113.52:443"), []partnerOf{shop()[0]}
	isSaid(t, c.run(t), "Tue 22:45 checked: the new VM has reached the one machine that the source connected to regularly (over)")
}

// Where all is well nobody is called, whatever a server does, and however long it was
// watched.
func TestHealthyCallsCallNobody(t *testing.T) {
	bad := 0
	for seed := int64(0); seed < 60; seed++ {
		rnd := rand.New(rand.NewSource(seed))
		var whom []partnerOf
		for i, n := 0, 1+rnd.Intn(40); i < n; i++ {
			p, hours := rnd.Float64(), rnd.Intn(4)
			if rnd.Intn(3) == 0 {
				p = 1
			}
			x := calling("job", func(d time.Weekday, h int) float64 {
				if hours == 1 && atWork(d, h) == 0 || hours == 2 && h != 3 {
					return 0
				}
				return p
			}, fmt.Sprintf("%s.%d:%d", []string{"192.0.2", "10.20.1", "10.20.2", "203.0.113"}[rnd.Intn(4)], 10+rnd.Intn(40), []int{443, 1433, 22, 445, 49670}[rnd.Intn(5)]))
			if rnd.Intn(4) == 0 { // a machine that was off now and then before
				off := rnd.Int63n(200)
				x[0].off = func(at time.Time) bool {
					return at.Before(time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)) && (hourOf(at)*7919+off)%11 < 2
				}
			}
			whom = append(whom, x...)
		}
		said := callsAfter{whom: whom, watched: 5 + rnd.Intn(200), at: tuesdayNight, seed: seed, step: 15 * time.Minute}.run(t)
		if calls(said) > 0 {
			bad++
			t.Logf("seed %d\n%s", seed, strings.Join(said, "\n"))
		}
	}
	if bad > 0 {
		t.Fatalf("%d of 60 called somebody", bad)
	}
}

// The list for one machine: of the source before its cutover, with what its new VM does
// after it.
func TestTheListOfWhomItCalls(t *testing.T) {
	r := newCallsRig(t)
	ask := func(id string, code int) (l struct {
		Watched int
		Over    bool
		Calls   []struct {
			Addr, Name, By, Now      string
			Port, Hours              int
			Reached, Missing, Silent bool
		}
	}) {
		t.Helper()
		w := httptest.NewRecorder()
		if r.m.hJobCalls(w, id); w.Code != code || json.Unmarshal(w.Body.Bytes(), &l) != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return l
	}
	ask("nobody", 404)
	if l := ask("a", 200); l.Calls == nil || len(l.Calls) != 0 {
		t.Fatalf("%+v", l)
	}
	r.hours(5, "php-fpm 10.30.2.21:3306", "app 10.30.2.30:50123", "app 10.30.2.4:53")
	l := ask("a", 200)
	if len(l.Calls) != 2 || l.Watched != 5 || l.Calls[0].Name != "shop-db" || l.Calls[0].Port != 3306 || l.Calls[0].By != "php-fpm" || l.Calls[0].Hours != 5 || l.Calls[0].Missing || l.Calls[1].Port != 0 {
		t.Fatalf("%+v", l)
	}
	// After it: a setting that names the address of before, which the new VM does not have.
	k := r.m.readTalks("src-a")
	from := r.now.Add(-time.Hour)
	k.New = &newTalks{Since: from, From: from, AsOf: r.now}
	k.New.calls(k, []sockets.Called{{To: netip.MustParseAddrPort("10.30.2.10:3306"), By: "php-fpm", Silent: true}, {To: netip.MustParseAddrPort("10.30.2.21:3306"), By: "php-fpm"}})
	k.New.Silent[sockets.User{Port: 3306, Addr: netip.MustParseAddr("10.30.2.10")}] = heard{From: from.Unix(), Last: r.now.Unix(), By: "php-fpm"}
	if err := r.m.writeTalks("a", k); err != nil {
		t.Fatal(err)
	}
	r.m.mu.Lock()
	r.j.State, r.j.Calls, r.j.VMAddrs = "done", &UsersBack{Of: 2, Back: 1, Over: true}, parseGuestAddrs("fe:fc:fe:00:00:01=10.30.7.10/24", time.Now())
	r.m.mu.Unlock()
	l = ask("a", 200)
	if len(l.Calls) != 3 || !l.Over || l.Calls[0].Addr != "10.30.2.10" || l.Calls[0].Now != "10.30.7.10" || l.Calls[0].By != "php-fpm" || !l.Calls[0].Missing || !l.Calls[0].Silent || !l.Calls[1].Reached || l.Calls[1].Missing || l.Calls[2].Reached {
		t.Fatalf("%+v", l)
	}
}

// From the reports of the new system to the row, the list, and the end.
func TestTheNewSystemSaysWhomItCalls(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	src := r.source("src-app", "10.30.2.10", false, "Debian GNU/Linux 12")
	src.CallsOut = 2
	start := time.Now()
	k := &talks{Site: m.siteOf(src)}
	for h := hourOf(start) - 48; h < hourOf(start); h++ {
		k.add(h, &sockets.Talks{Calls: []sockets.Called{{To: netip.MustParseAddrPort("10.30.2.21:3306"), By: "php-fpm"}, {To: netip.MustParseAddrPort("10.30.9.9:22"), By: "sftp"}}}, nil)
	}
	db := r.source("src-db", "10.30.2.21", false, "Debian GNU/Linux 12")
	db.Name = "shop-db"
	m.mu.Unlock()
	if err := m.writeTalks("src-app", k); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j := r.cut(t, "app", lookPlaced, func(j *Job) {
		j.SourceNode, j.SourceAfter, j.Tools, j.ToolsKey = "src-app", "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		m.lookBefore(j)
	})
	if j.Users != nil || j.Calls == nil || !j.lookOpen() {
		t.Fatalf("%+v %+v %+v", j.Users, j.Calls, j.NewLook)
	}
	m.mu.Unlock()
	for i := 0; i < 200 && len(m.readTalks("app").Calls) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	say := func(after time.Duration, calls ...sockets.Called) (time.Duration, bool) {
		return m.lookSaid("app", &toolsReportIn{Open: &inventory.OpenPorts{}, Talks: &sockets.Talks{Calls: calls}}, start.Add(after))
	}
	ask := func() (out struct {
		Of, Back, Watched int
		Calls             []struct {
			Addr, Name, Network, By  string
			Port, Hours              int
			Reached, Missing, Silent bool
		}
	}) {
		w := httptest.NewRecorder()
		m.hJobCalls(w, "app")
		if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != 200 || err != nil || len(out.Calls) != 2 {
			t.Fatalf("%d %v %s", w.Code, err, w.Body)
		}
		return out
	}
	sftp, mysql := sockets.Called{To: netip.MustParseAddrPort("10.30.9.9:22"), By: "sftp"}, sockets.Called{To: netip.MustParseAddrPort("10.30.2.21:3306"), By: "php-fpm", Silent: true}
	if again, who := say(time.Second, sftp, mysql); again != openAgainLate || !who || j.Check.row(rowCalls) != nil {
		t.Fatalf("again after %s, who %v, %+v", again, who, j.Check)
	}
	say(26*time.Minute, mysql)
	m.mu.Lock()
	rowIs(t, j, rowCalls, rowLook, "the new VM gets no answer from shop-db (10.30.2.21, port 3306, php-fpm)")
	if j.Check.State != checkLook || !j.Check.wayOnly() {
		t.Fatalf("%+v", j.Check)
	}
	m.mu.Unlock()
	if l := ask(); l.Of != 2 || l.Back != 1 || l.Watched != 48 || l.Calls[0].Name != "shop-db" || !l.Calls[0].Silent || !l.Calls[0].Missing || l.Calls[0].Hours != 48 || !l.Calls[1].Reached || l.Calls[1].Missing || l.Calls[1].Port != 22 || l.Calls[1].By != "sftp" {
		t.Fatalf("%+v", l)
	}
	j.Tools, j.ToolsReport = "running", &ToolsReport{Event: "ok"}
	mysql.Silent = false
	if again, _ := say(40*time.Minute, mysql); again != 0 || j.lookOpen() || j.ToolsKey != nil {
		t.Fatalf("again after %s, %+v", again, j.NewLook)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rowIs(t, j, rowCalls, rowChecked, "the new VM has reached all 2 machines that the source connected to regularly")
	if j.Check.State != checkOK || !j.Calls.Over {
		t.Fatalf("%+v %+v", j.Check, j.Calls)
	}
}

// The new VM has another address, and a second one that came along: what connects to the
// first is wrong, what connects to the second is not.
func TestAnAddressThatCameAlong(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	j := r.cut(t, "app", lookPlaced, func(*Job) {})
	j.SrcAddrsCut, j.AnswerBefore = [][]string{{"10.30.2.10/24", "10.30.2.61/24"}}, &AnswerLook{Addr: "10.30.2.10", How: "accepted"}
	j.VMAddrs = []VMAddr{{Addrs: []string{"10.30.7.10/24", "10.30.2.61/24"}, From: "guest"}}
	m.mu.Unlock()
	k := &talks{New: &newTalks{From: time.Now(), AsOf: time.Now()}}
	k.New.calls(k, []sockets.Called{{To: netip.MustParseAddrPort("10.30.2.10:3306")}, {To: netip.MustParseAddrPort("10.30.2.61:3306")}})
	if f, _, to := m.callsMissing("app", k); to != "10.30.7.10" || len(f.old) != 1 || f.old[0].Addr.String() != "10.30.2.10" {
		t.Fatalf("%s %+v", to, f)
	}
}

// One machine that the source connected to at this time of day gave no answer. When it gives
// one, a person has nothing to look at any more, and that is said at once.
func TestAnAnswerEndsTheFinding(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	src := r.source("src-app", "10.30.2.10", false, "Debian GNU/Linux 12")
	src.CallsOut = 1
	start := time.Now()
	k, bank := &talks{Site: m.siteOf(src)}, sockets.Called{To: netip.MustParseAddrPort("10.30.9.9:22"), By: "sftp"}
	r.source("src-bank", "10.30.9.9", false, "Debian GNU/Linux 12").Name = "sftp1"
	for h := hourOf(start) - 48; h < hourOf(start); h++ {
		in := &sockets.Talks{}
		if at := (h - hourOf(start) + 48) % 24; at < 2 { // this hour of the day and the next one
			in.Calls = []sockets.Called{bank}
		} else if at == 12 { // and another machine, which nobody waits for yet
			in.Calls = []sockets.Called{{To: netip.MustParseAddrPort("10.30.9.10:22"), By: "sftp"}}
		}
		k.add(h, in, nil)
	}
	m.mu.Unlock()
	if err := m.writeTalks("src-app", k); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j := r.cut(t, "app", lookPlaced, func(j *Job) {
		j.SourceNode, j.SourceAfter, j.Tools, j.ToolsKey = "src-app", "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		m.lookBefore(j)
	})
	m.mu.Unlock()
	for i := 0; i < 200 && len(m.readTalks("app").Calls) == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	say := func(after time.Duration, silent bool) {
		bank.Silent = silent
		m.lookSaid("app", &toolsReportIn{Open: &inventory.OpenPorts{}, Talks: &sockets.Talks{Calls: []sockets.Called{bank}}}, start.Add(after))
	}
	say(time.Second, true)
	say(26*time.Minute, true)
	m.mu.Lock()
	rowIs(t, j, rowCalls, rowLook, "the new VM gets no answer from sftp1 (10.30.9.9, port 22, sftp)")
	m.mu.Unlock()
	say(28*time.Minute, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	rowIs(t, j, rowCalls, rowChecked, "the new VM has reached one of the machines that the source connected to regularly")
	if j.Check.State != checkOK {
		t.Fatalf("%+v", j.Check)
	}
}
