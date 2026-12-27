package manager

// Who used the source, and has not come back to the new VM.
//
// "It answers" says that a program listens, seen from where the manager stands. It does
// not say that a branch office has a way to the new VM, that the firewall between them
// knows it, or that a device holds another address of its server. Those who use it tell
// people about it the next morning.
//
// So the agent on the source notes who is connected to it, hour by hour of a week
// (talks.go), and after the cutover the new system says the same (newlook.go). Compared
// are like with like: somebody is missed when an hour is over in which they were there on
// the same day of the week before (or, where hcimig watched for less than a week, on other
// days). A server that hcimig knows and that was connected day and night is missed after
// 25 minutes.
//
// Many stay away for good reasons: a day off, another address, a machine that is switched
// off. So all this is said, and nobody is called for it. A person is called for one thing:
// from a whole network nobody comes in hours in which its machines are at work: other
// servers that hcimig watches see them, and they do not use those day and night.
//
// Where other servers do the same work (domain controllers, the nodes of a cluster), the
// users go to them during the cutover and stay there: nothing is said (workmoved.go).

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/sockets"
	"hcimig/internal/trace"
)

// rowUsers: the machines that used the source have connected to the new VM.
const rowUsers = "users"

// UsersBack is Job.Users: of the machines that used the source at the hours in which the
// new VM has been up, how many have connected to it. Who has not: GET
// /api/jobs/<id>/used-by.
type UsersBack struct {
	Of   int `json:"of"`
	Back int `json:"back"`
	// Over: it is not looked at any more.
	Over bool `json:"over,omitempty"`
	// Moves (Job.Calls): another server may do the work now (workmoved.go): whom the new VM
	// has not called is not missed.
	Moves bool `json:"moves,omitempty"`
}

const (
	usersLate = 30 * time.Minute // so long after an hour's end it is judged: nobody begins to the minute
	usersFor  = 95 * time.Hour   // the program in the new system stops after four days
	usersTold = 5                // so many are named in a sentence
	// usersNet: so many machines of a network say something of the way to it, once they
	// should have been there usersTimes: a till that connects for a second every few
	// minutes is not seen in each hour.
	usersNet   = 3
	usersTimes = 6
)

// newTalks is what the system of a new VM said.
type newTalks struct {
	Since time.Time `json:"since"` // the start of the new VM
	From  time.Time `json:"from"`  // from when on it could be used
	AsOf  time.Time `json:"as_of"` // its last word
	// Open: the TCP ports that it has open to others, and since when. Up: since when a
	// server that hcimig knows is at work itself, as far as hcimig can tell. Back: who
	// has connected. Called: the networks for which somebody was called: that stands
	// until one of their machines comes, also when they have gone home.
	Open   map[int]time.Time        `json:"open,omitempty"`
	Up     map[netip.Addr]time.Time `json:"up"`
	Back   map[sockets.User]bool    `json:"back,omitempty"`
	Called map[netPort]bool         `json:"called,omitempty"`
	// Reached: whom it has called itself with an answer; Silent: without one (calls.go).
	Reached map[sockets.User]heard `json:"reached,omitempty"`
	Silent  map[sockets.User]heard `json:"silent,omitempty"`
}

// partner is a machine that hcimig knows.
type partner struct {
	id   string // of its migration; of a machine without one, of its node
	name string
	now  []netip.Addr // the addresses it has now
	away bool         // it does not run, or nobody knows its address now
	pc   bool         // somebody's PC: its connections wait for that person
	// since: it is cut over, and has those addresses since then.
	since time.Time
}

// usedPort is one machine that used one port of the source.
type usedPort struct {
	sockets.User
	hours  week
	steady bool // it was connected day and night
	rests  bool // it comes and goes (talks.rests)
	server bool // hcimig knows it, and it is no PC
	from   time.Time
	away   bool
	back   bool
	due    bool // it should have been back
	times  int  // in so many hours, by what was seen on more than one day
	atWork int  // in so many of them other servers saw it
}

// netPort is a network and a port that its machines used; 0: whatever port.
type netPort struct {
	net  netip.Prefix
	port int
}

func (n netPort) MarshalText() ([]byte, error) {
	return []byte(n.net.String() + " " + strconv.Itoa(n.port)), nil
}

func (n *netPort) UnmarshalText(b []byte) (err error) {
	net, port, _ := strings.Cut(string(b), " ")
	if n.net, err = netip.ParsePrefix(net); err == nil {
		n.port, err = strconv.Atoi(port)
	}
	return err
}

// missingNet: so many machines of a network used the source, and none has come.
type missingNet struct {
	netPort
	n int
}

// usersFound is what comes out of the comparison. A port of 0: at all.
type usersFound struct {
	of, back int
	moved    string         // the new VM's address, when it has none of the source's
	called   []missingNet   // a person has to look at these
	nets     []missingNet   // others from which nobody came
	servers  []sockets.User // connected day and night before
	rest     []sockets.User
	missing  []*usedPort // all of them, port by port
	settled  bool        // all have come who used it more than once
}

// days: on how many days somebody was there at this hour of the day.
func (w week) days(h int) (n int) {
	for h %= 24; h < weekHours; h += 24 {
		if w.has(h) {
			n++
		}
	}
	return n
}

// rests: a user with these hours is not there for at least six hours of a day. When it is
// there, somebody is at work, or has switched it on.
func (t *talks) rests(w week) bool {
	run := 0
	for h := 0; h < 48; h++ { // (over midnight, too)
		if run++; t.Watched.days(h) == 0 || w.days(h) > 0 {
			run = 0
		}
		if run == 6 {
			return true
		}
	}
	return false
}

// uses lists who used the ports that the new system has open (one that it has not is
// said already, answerports.go), and which machines have come, on whatever port.
func (t *talks) uses(know map[netip.Addr]partner) (list []*usedPort, here map[netip.Addr]bool) {
	here = map[netip.Addr]bool{}
	for u := range t.New.Back {
		here[u.Addr] = true
	}
	round, watched := 0, t.Watched.count()
	for h := 0; h < 24; h++ {
		if t.Watched.days(h) > 0 {
			round++
		}
	}
	for u, w := range t.Users {
		from, open := t.New.Open[u.Port]
		if u.Port == 0 { // one that the system hands out (sockets.User)
			from = t.New.From
		} else if !open {
			continue
		}
		p, known := know[u.Addr]
		x := &usedPort{User: u, hours: w, from: from, server: known && !p.pc, away: p.away, back: t.New.Back[u]}
		x.steady = round >= 20 && 10*t.Steady[u].count() >= 9*watched // that takes a day of watching
		x.rests = t.rests(w)
		if up := t.New.Up[u.Addr]; up.After(from) {
			x.from = up
		}
		for _, a := range p.now {
			x.back = x.back || t.New.Back[sockets.User{Port: u.Port, Addr: a}]
			here[u.Addr] = here[u.Addr] || here[a]
		}
		list = append(list, x)
	}
	sort.Slice(list, func(a, b int) bool {
		if x, y := list[a], list[b]; x.Addr != y.Addr {
			return x.Addr.Less(y.Addr)
		} else {
			return x.Port < y.Port
		}
	})
	return list, here
}

// markDue says who should be back by now: who was there on at least half of the days at
// an hour that has passed since, and on this day of the week. seen: who comes and goes only
// by days of the week that were watched before.
// atWork: other servers saw this machine in that hour.
func (t *talks) markDue(uses []*usedPort, seen bool, atWork func(netip.Addr, int64) bool) {
	for _, x := range uses {
		if x.due, x.times, x.atWork = false, 0, 0; x.away {
			continue
		}
		x.due = x.server && x.steady && t.New.AsOf.Sub(x.from) >= answerAt[len(answerAt)-1]
		for h := hourOf(x.from) + 1; time.Unix((h+1)*3600, 0).Add(usersLate).Before(t.New.AsOf); h++ {
			slot := int(h % weekHours)
			on, watched := x.hours.days(slot), t.Watched.has(slot)
			if on == 0 || 2*on < t.Watched.days(slot) || watched && !x.hours.has(slot) || seen && !watched && x.rests {
				continue
			}
			if x.due = true; on > 1 {
				if x.times++; atWork(x.Addr, h) {
					x.atWork++
				}
			}
		}
	}
}

// compare says who is missing. atWork as for markDue.
func (t *talks) compare(know map[netip.Addr]partner, atWork func(netip.Addr, int64) bool) usersFound {
	uses, here := t.uses(know)
	t.markDue(uses, false, atWork)
	f := t.found(uses, here)
	if len(f.called) == 0 && f.back > 0 && 2*f.back < f.of {
		// Few came, on a day of the week that was not watched before, perhaps: most do
		// not work on it, as far as anybody knows.
		t.markDue(uses, true, atWork)
		f = t.found(uses, here)
	}
	return f
}

func (t *talks) found(uses []*usedPort, here map[netip.Addr]bool) (f usersFound) {
	// Which networks have come at all, with whatever machine, and which are missing.
	came := map[netPort]bool{}
	for u := range t.New.Back {
		came[netPort{netOf(u.Addr), 0}], came[netPort{netOf(u.Addr), u.Port}] = true, true
	}
	due, byPort := map[netPort]map[netip.Addr]*usedPort{}, map[netPort]int{}
	usual, absent := map[netip.Addr]bool{}, 0 // of those who used it on more than one day
	for _, x := range uses {
		for _, k := range []netPort{{netOf(x.Addr), 0}, {netOf(x.Addr), x.Port}} {
			if x.back || k.port == 0 && here[x.Addr] {
				came[k] = true
			}
			if !x.due {
				continue
			}
			if due[k] == nil {
				due[k] = map[netip.Addr]*usedPort{}
			}
			if o := due[k][x.Addr]; o == nil || x.times > o.times {
				due[k][x.Addr] = x
			}
		}
		if x.hours.count() > 1 || t.Watched.count() <= 24 {
			if usual[x.Addr] = true; !here[x.Addr] {
				absent++
			}
			if x.Port != 0 {
				byPort[netPort{netOf(x.Addr), x.Port}]++
			}
		}
	}
	for k, n := range byPort {
		if !came[k] && n >= usersNet {
			absent += n
		}
	}
	gone := map[netPort]bool{}
	for k, l := range due {
		times, sure := 0, 0
		for a, x := range l {
			if times += x.times; x.times > 0 {
				sure++
			}
			if k.port == 0 {
				if f.of++; here[a] {
					f.back++
				}
			}
		}
		gone[k] = !came[k] && sure >= usersNet && times >= usersTimes
	}
	called := map[netPort]bool{}
	for k, is := range gone {
		if !is || k.port != 0 && gone[netPort{k.net, 0}] {
			continue
		}
		seen, times := 0, 0
		for _, x := range due[k] {
			if times += x.atWork; x.atWork > 0 {
				seen++
			}
		}
		if g := (missingNet{k, len(due[k])}); t.New.Called[k] || seen >= usersNet && 3*seen >= g.n && times >= usersTimes {
			called[k] = true
			f.called = append(f.called, g)
		} else {
			f.nets = append(f.nets, g)
		}
	}
	t.New.Called = called
	for _, l := range [][]missingNet{f.called, f.nets} {
		sort.Slice(l, func(a, b int) bool {
			if l[a].n != l[b].n {
				return l[a].n > l[b].n
			} else if l[a].net != l[b].net {
				return l[a].net.Addr().Less(l[b].net.Addr())
			}
			return l[a].port < l[b].port
		})
	}
	named := map[netip.Addr]bool{}
	for _, x := range uses {
		net := netOf(x.Addr)
		all, always := gone[netPort{net, 0}] || gone[netPort{net, x.Port}], x.server && x.steady
		if !x.due || x.back || here[x.Addr] && !all && (!always || x.Port == 0) {
			continue
		}
		f.missing = append(f.missing, x)
		u := sockets.User{Addr: x.Addr}
		if here[x.Addr] {
			u.Port = x.Port
		}
		switch {
		case named[x.Addr] || all && !always:
			continue
		case always:
			f.servers = append(f.servers, u)
		default:
			f.rest = append(f.rest, u)
		}
		named[x.Addr] = true
	}
	if absent == 0 && len(usual) > 0 {
		f.settled, f.of, f.back = true, len(usual), len(usual)
	}
	return f
}

// known names a machine that hcimig knows: its migration, or its agent where it has none.
type known struct {
	id  string
	job bool
}

// partnerOf: what is known of k now, and the addresses that it has or had; none when it is
// not, or no longer, a machine of this site. m.mu held.
func (m *Manager) partnerOf(k known, site string) (p partner, at []netip.Addr) {
	if !k.job {
		n := m.Nodes[k.id]
		if n == nil || n.Kind != "agent" || n.JobID != "" || m.siteOf(n) != site {
			return p, nil
		}
		p = partner{id: n.ID, name: n.Name, now: addrsOf(nodeIPs(n)), away: !n.online(), pc: aPC(n)}
		return p, p.now
	}
	j := m.Jobs[k.id]
	if j == nil {
		return p, nil
	}
	src := m.Nodes[j.SourceNode]
	if wanSite(src)+"/"+j.Account != site {
		return p, nil
	}
	was := addrsOf(m.cutIPs(j))
	p = partner{id: k.id, name: j.Name, now: was, away: j.State == "cutover" || m.srcKnownOff(j) || agentInside(src) && !src.online(), pc: aPC(src)}
	if j.State == "done" {
		p.now = addrsOf(guestAddrs(j))
		if p.away = len(p.now) == 0 || j.Check == nil || j.Check.State != checkOK; !p.away {
			p.since = j.Check.Since
		}
	}
	return p, append(was, p.now...)
}

// eachPartner calls f for every machine of a site, those with a migration last. m.mu held.
func (m *Manager) eachPartner(site string, f func(k known, p partner, at []netip.Addr)) {
	for id := range m.Nodes {
		k := known{id: id}
		if p, at := m.partnerOf(k, site); len(at) > 0 {
			f(k, p, at)
		}
	}
	for id := range m.Jobs {
		k := known{id, true}
		if p, at := m.partnerOf(k, site); len(at) > 0 {
			f(k, p, at)
		}
	}
}

// partnersNow: what hcimig knows of the machines at a site, by their addresses; of all
// but one. m.mu held.
func (m *Manager) partnersNow(site, but string) map[netip.Addr]partner {
	know := map[netip.Addr]partner{}
	m.eachPartner(site, func(k known, p partner, at []netip.Addr) {
		if k == (known{but, true}) {
			return
		}
		for _, a := range at {
			know[a] = p
		}
	})
	return know
}

// whoIsAt: which machines of a site had an address when that was looked up. Two of them,
// the last one first: one may be the machine that asks.
type whoIsAt struct {
	at  time.Time
	who map[netip.Addr][2]known
}

// partnersLately is partnersNow for the machines with which t talked. Each new VM asks it
// at each of its words, and to look through thousands of machines holds up everything else:
// which machine is at which address is therefore kept for some minutes. A new machine, or a
// new address of one, is known after that time. What a machine does is looked up now, and one
// that is gone is not named. m.mu held.
func (m *Manager) partnersLately(t *talks, but string) map[netip.Addr]partner {
	now := m.now()
	for site, x := range m.whoAt {
		if now.Sub(x.at) > pairsKept {
			delete(m.whoAt, site)
		}
	}
	x := m.whoAt[t.Site]
	if x == nil {
		x = &whoIsAt{now, map[netip.Addr][2]known{}}
		m.eachPartner(t.Site, func(k known, _ partner, at []netip.Addr) {
			for _, a := range at {
				if l := x.who[a]; l[0] != k {
					x.who[a] = [2]known{k, l[0]}
				}
			}
		})
		if m.whoAt == nil {
			m.whoAt = map[string]*whoIsAt{}
		}
		m.whoAt[t.Site] = x
	}
	know := map[netip.Addr]partner{}
	for a := range t.addrs() {
		for _, k := range x.who[a] {
			if k == (known{but, true}) {
				continue
			}
			if p, at := m.partnerOf(k, t.Site); hasAddr(at, a) {
				know[a] = p
				break
			}
		}
	}
	return know
}

// addrs: of all that the source talked with, and that its new VM called.
func (t *talks) addrs() map[netip.Addr]bool {
	all := map[netip.Addr]bool{}
	for u := range t.Users {
		all[u.Addr] = true
	}
	for to := range t.Calls {
		all[to.Addr()] = true
	}
	if t.New != nil {
		for _, l := range []map[sockets.User]heard{t.New.Reached, t.New.Silent} {
			for u := range l {
				all[u.Addr] = true
			}
		}
	}
	return all
}

// sayUser names a machine: "shop-app (192.0.2.21, port 1433)".
func sayUser(know map[netip.Addr]partner, u sockets.User) string {
	a, in := u.Addr.String(), []string{}
	if name := know[u.Addr].name; name != "" {
		a, in = name, append(in, a)
	}
	if u.Port != 0 {
		in = append(in, "port "+strconv.Itoa(u.Port))
	}
	if len(in) > 0 {
		a += " (" + strings.Join(in, ", ") + ")"
	}
	return a
}

// inNets puts three and more machines of a network into one item: "198.51.100.0/24 (23)".
// single: the others.
func inNets(l []sockets.User) (nets []string, single []sockets.User) {
	of, first := map[netip.Prefix]int{}, map[netip.Prefix]bool{}
	for _, u := range l {
		of[netOf(u.Addr)]++
	}
	for _, u := range l {
		switch net := netOf(u.Addr); {
		case of[net] < usersNet:
			single = append(single, u)
		case !first[net]:
			first[net] = true
			nets = append(nets, net.String()+" ("+strconv.Itoa(of[net])+")")
		}
	}
	return nets, single
}

// some names the first of a list: "a, b, c, d, e +12".
func some(list []string) string {
	if n := len(list) - usersTold; n > 0 {
		return strings.Join(list[:usersTold], ", ") + " +" + strconv.Itoa(n)
	}
	return strings.Join(list, ", ")
}

// words says what was found, for the row of the check. over: it is not looked at any
// more.
func (f *usersFound) words(know map[netip.Addr]partner, over bool) (state, text string) {
	look := "Look at the route and the firewalls on the way, the new VM's own included"
	atWork := "If they are at work, look at the route and the firewalls on the way, the new VM's own included"
	if f.moved != "" {
		look = fmt.Sprintf("Look there whether they use its new address, %s, and at the route and the firewalls on the way, the new VM's own included", f.moved)
		atWork = fmt.Sprintf("If they are at work, look there whether they use its new address, %s, and at the route and the firewalls on the way, the new VM's own included", f.moved)
	}
	if len(f.called) > 0 && !over {
		// The networks from which nobody came at all, or else those that miss one port:
		// the others are in the list.
		port := f.called[0].port
		for _, g := range f.called {
			if g.port == 0 {
				port = 0
			}
		}
		var nets []string
		n := 0
		for _, g := range f.called {
			if g.port == port {
				nets, n = append(nets, g.net.String()), n+g.n
			}
		}
		if port != 0 {
			return rowLook, fmt.Sprintf("none of the %d machines of %s that used port %d of the source at the same time of day has reached it on the new VM yet, and they are at work: other servers see them. %s", n, some(nets), port, look)
		}
		return rowLook, fmt.Sprintf("none of the %d machines of %s that used the source at the same time of day has connected to the new VM yet, and they are at work: other servers see them. %s", n, some(nets), look)
	}
	if f.settled {
		if f.of == 1 {
			return rowChecked, "the one machine that used the source regularly has connected to the new VM"
		}
		return rowChecked, fmt.Sprintf("all %d machines that used the source regularly have connected to the new VM", f.of)
	}
	var l, servers []string
	for _, g := range append(append([]missingNet{}, f.called...), f.nets...) {
		in := strconv.Itoa(g.n)
		if g.port != 0 {
			in += ", port " + strconv.Itoa(g.port)
		}
		l = append(l, g.net.String()+" ("+in+")")
	}
	nets := len(l) > 0
	more, single := inNets(f.rest)
	l = append(l, more...)
	for _, u := range single {
		l = append(l, sayUser(know, u))
	}
	for _, u := range f.servers {
		servers = append(servers, sayUser(know, u))
	}
	if over {
		l, servers = append(servers, l...), nil
	}
	if state = rowChecked; 2*f.back < f.of || nets && !over || len(servers) > 0 {
		state = rowUnknown
	}
	say := []string{fmt.Sprintf("%d of %d machines that used the source at the same time of day have connected to the new VM", f.back, f.of)}
	switch {
	case len(l) == 0:
	case over:
		say = append(say, "Until hcimig stopped looking, these had not: "+some(l))
	default:
		if say = append(say, "Not yet: "+some(l)); nets {
			say = append(say, atWork)
		}
	}
	if len(servers) > 0 {
		say = append(say, some(servers)+": connected to the source day and night, not to the new VM yet. Look there at the address of the server, or start the program again")
	}
	return state, strings.Join(say, ". ")
}

// newAddr: the new VM's address, when it does not have the one at which the source
// answered, or none of those that the source had. m.mu held.
func (m *Manager) newAddr(j *Job) string {
	src := m.cutIPs(j)
	was, has := addrsOf(src), addrsOf(guestAddrs(j))
	if b := j.AnswerBefore; b != nil && b.How != "none" && contains(src, b.Addr) && len(has) > 0 {
		was = addrsOf([]string{b.Addr})
	}
	for _, a := range has {
		for _, b := range was {
			if a == b {
				return ""
			}
		}
	}
	if len(was) == 0 {
		return ""
	}
	return newAddrOf(guestAddrs(j), src)
}

// usersMissing compares, with what is known of the machines behind the addresses.
// m.talkMu held, m.mu not.
func (m *Manager) usersMissing(job string, t *talks) (usersFound, map[netip.Addr]partner) {
	m.mu.Lock()
	know := m.partnersLately(t, job)
	m.mu.Unlock()
	n, up := t.New, map[netip.Addr]time.Time{}
	for u := range t.Users {
		if p, known := know[u.Addr]; known && !p.away {
			if up[u.Addr] = n.Up[u.Addr]; up[u.Addr].IsZero() && n.Up == nil {
				up[u.Addr] = n.From
			} else if up[u.Addr].IsZero() {
				up[u.Addr] = n.AsOf
			}
		}
	}
	n.Up = up
	return t.compare(know, func(a netip.Addr, hour int64) bool { return m.usersAt[siteAddr{t.Site, a}].has(hour) }), know
}

// talksSaid takes with whom the new VM was connected since its last word, and returns after
// how long the next one is wanted; 0: no more.
func (m *Manager) talksSaid(id string, in *toolsReportIn, since, from, now time.Time) time.Duration {
	m.talkMu.Lock()
	defer m.talkMu.Unlock()
	t := m.readTalks(id)
	if len(t.Users)+len(t.Calls) == 0 {
		return 0
	}
	if t.New == nil || !t.New.Since.Equal(since) {
		t.New = &newTalks{Since: since}
	}
	n := t.New
	if n.From, n.AsOf = from.UTC(), now.UTC(); n.Back == nil {
		n.Back = map[sockets.User]bool{}
	}
	if in.Open != nil {
		was := n.Open
		n.Open = map[int]time.Time{}
		for _, l := range in.Open.TCP {
			at, known := was[l.Port]
			switch {
			case was == nil:
				at = n.From
			case !known:
				at = n.AsOf // its users have their time from now on
			}
			n.Open[l.Port] = at
		}
	}
	if in.Talks != nil {
		for _, p := range in.Talks.Users {
			for _, a := range p.From {
				u := sockets.User{Port: p.Port, Addr: a}
				if _, was := t.Users[u]; was || len(n.Back) < 2*talkUsersMost { // of the others some may be known ones with another address
					n.Back[u] = true
				}
			}
		}
		m.seenAt(t, in.Talks, hourOf(now))
		n.calls(t, in.Talks.Calls)
	}
	f, know := m.usersMissing(id, t)
	calls, callKnow, to := m.callsMissing(id, t)
	m.writeTalks(id, t)
	late := now.Sub(from) >= usersFor
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil { // it went meanwhile
		os.Remove(m.talksPath(id))
		return 0
	}
	if j.Check == nil || !j.Check.Since.Equal(since) {
		return 0
	}
	over := true
	if u := j.Users; u != nil && !u.Over {
		if *u = (UsersBack{Of: f.of, Back: f.back, Over: f.settled || late}); f.of > 0 {
			f.moved = to
			m.usersRow(j, &f, know, u.Over)
		}
		over = u.Over
	}
	if c := j.Calls; c != nil && !c.Over {
		*c = UsersBack{Of: calls.of, Back: calls.back, Over: calls.settled || late, Moves: c.Moves}
		m.callsRow(j, &calls, callKnow, to, c.Over)
		over = over && c.Over
	}
	if over {
		return 0
	}
	return openAgainLate
}

// wayRows: the rows of the check that no other machine waits for. They are about the way
// between the new VM and others, those who use it or whom it calls (calls.go), the old
// machine (oldworks.go), the time or a service in the new one (newclock.go,
// ownservices.go), a program that waits there for a person (deskprograms.go), the licence
// of its Windows (activation.go), a kernel that it does not start by itself (otherkernels.go)
// or a disk that only the old machine has (disksleft.go).
var wayRows = map[string]bool{rowAdded: true, rowUsers: true, rowCalls: true, rowOldWorks: true, rowClock: true, rowOwn: true, rowDesk: true, rowActivation: true, rowKernels: true}

// wayOnly: such a row needs a look, and no other one does (worst).
func (c *AfterCheck) wayOnly() bool {
	for k := range wayRows {
		if r := c.row(k); r != nil && r.State == rowLook && r.Text == c.Why {
			return true
		}
	}
	return false
}

// isUp: something, or a person, said that its system is up, nothing of it is waited for, and
// no finding is left that others wait for (wayRows).
func (c *AfterCheck) isUp() bool {
	switch {
	case c.State == checkOK:
		return true
	case c.State != checkLook || !c.wayOnly() || c.waits() != "":
		return false
	}
	up := c.row(rowUp)
	return c.Person != nil || up != nil && up.State == rowChecked
}

// usersRow sets the row of the check. m.mu held.
func (m *Manager) usersRow(j *Job, f *usersFound, know map[netip.Addr]partner, over bool) {
	state, text := f.words(know, over)
	m.wayRow(j, rowUsers, state, text, over, trace.F{"of": f.of, "back": f.back})
}

// wayRow is for this row, and for those of calls.go, oldworks.go, newclock.go,
// ownservices.go, newdrives.go, deskprograms.go, activation.go and otherkernels.go. m.mu held.
func (m *Manager) wayRow(j *Job, key, state, text string, over bool, f trace.F) {
	c := j.Check
	was := c.row(key)
	looked := was != nil && was.State == rowLook
	switch {
	case key == rowOldWorks && state == rowLook && !looked && c.wayOnly():
		c.Told = "" // what was told of this machine does not press as this does
	case state != rowLook && (looked || over):
		j.logStep(trace.Info, "check."+key, trace.PhOK, text, f)
	}
	m.checkRow(j, key, state, text)
}

// hJobUsers: GET /api/jobs/<id>/used-by: who used the source and has not come back to
// the new VM, all of them.
func (m *Manager) hJobUsers(w http.ResponseWriter, id string) {
	type missing struct {
		Addr    string `json:"addr"`
		Name    string `json:"name,omitempty"`
		Network string `json:"network"`
		Ports   []int  `json:"ports,omitempty"`
		Always  bool   `json:"always,omitempty"`
	}
	out := struct {
		*UsersBack
		Missing []missing `json:"missing"`
	}{&UsersBack{}, []missing{}}
	m.mu.Lock()
	j := m.Jobs[id]
	if j != nil && j.Users != nil {
		*out.UsersBack = *j.Users
	}
	m.mu.Unlock()
	if j == nil {
		fail(w, 404, errors.New("no such job"))
		return
	}
	m.talkMu.Lock()
	if t := m.readTalks(id); t.New != nil && out.Of > 0 {
		f, know := m.usersMissing(id, t)
		at := map[netip.Addr]int{}
		for _, x := range f.missing {
			i, was := at[x.Addr]
			if !was {
				i = len(out.Missing)
				at[x.Addr] = i
				out.Missing = append(out.Missing, missing{Addr: x.Addr.String(), Name: know[x.Addr].name, Network: netOf(x.Addr).String(), Always: x.steady})
			}
			if x.Port != 0 {
				out.Missing[i].Ports = append(out.Missing[i].Ports, x.Port)
			}
		}
	}
	m.talkMu.Unlock()
	writeJSON(w, 200, out)
}
