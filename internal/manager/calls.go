package manager

// Whom a machine calls itself, and whether its new VM reaches them.
//
// The other looks ask whether others reach the new VM. A server also calls: its database,
// another agency's register, a bank's gateway, thirty controllers in a factory. A firewall
// that knows only the old address, a second card on the wrong network, a setting that names
// an address of before the cutover: the machine's own page opens all the same, and the first
// to notice were its users.
//
// So the agent on the source notes whom the machine calls (talks.go), and after the
// cutover the new system says whom it calls, and who gives it no answer (newlook.go).
// hcimig itself never connects to any of them: a gateway may have room for one session, a
// controller for a few, and a caller that they do not know can raise an alarm.
//
// Compared are those that the source called by habit, and hour by hour, as in users.go. A
// person is called where the new system shows by itself that something is wrong:
//
//   - it calls an address that a migrated machine had before: its own, or that of another
//     machine whose new VM has a new one. Some setting names it. Where the old machine still
//     runs, the new VM works with it, and nobody sees that;
//   - it calls again and again, without an answer, one that always answered the source;
//   - nothing on the internet answers it;
//   - it has no connection to any machine of a network with three and more to which the
//     source was connected day and night.
//
// A program that has not called yet may have nothing to do: that is said in a quiet line.

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/sockets"
	"hcimig/internal/trace"
)

// rowCalls: the new VM reaches the machines that the source called.
const rowCalls = "calls"

const (
	// silentFor: without an answer for so long: not once, while the system started.
	silentFor = 10 * time.Minute
	// outsideFew: so many addresses on the internet say something of the way there.
	outsideFew = 3
	// silentFew: a server that calls hundreds of machines always finds some that are off. One
	// in so many without an answer says nothing of the way.
	silentFew = 20
	// handedOut: ports from here on are those that a system hands out (Linux from 32768,
	// Windows from 49152): a service there has another one after each start. They count as
	// one, port 0.
	handedOut = 32768
)

func fixedPort(p int) int {
	if p >= handedOut {
		return 0
	}
	return p
}

func callTo(a netip.AddrPort) sockets.User {
	return sockets.User{Port: fixedPort(int(a.Port())), Addr: a.Addr()}
}

// heard is somebody that the new VM calls: when it said so first and last (seconds since
// 1970), and the program.
type heard struct {
	From int64  `json:"from"`
	Last int64  `json:"last"`
	By   string `json:"by,omitempty"`
}

func (h heard) long() bool { return time.Duration(h.Last-h.From)*time.Second >= silentFor }

// habit: somebody with these hours comes by habit: in at least half of all hours, or at
// some hour of the day on two days and more, and on two thirds of those that were watched.
func (t *talks) habit(w week) bool {
	if n := w.count(); n >= 3 && 2*n >= t.Watched.count() {
		return true
	}
	for h := 0; h < 24; h++ {
		if on := w.days(h); on >= 2 && 3*on >= 2*t.Watched.days(h) {
			return true
		}
	}
	return false
}

// usual: they are there at this hour of the day. Of an hour that was never watched the
// others tell.
func (t *talks) usual(w week, hour int64) bool {
	h := int(hour % weekHours)
	if days := t.Watched.days(h); days > 0 {
		return w.days(h) > 0 && 2*w.days(h) >= days
	}
	return 10*w.count() >= 9*t.Watched.count()
}

// always: day and night. That takes a day of watching.
func (t *talks) always(w week) bool {
	round := 0
	for h := 0; h < 24; h++ {
		if t.Watched.days(h) > 0 {
			round++
		}
	}
	return round >= 20 && 10*w.count() >= 9*t.Watched.count()
}

// habits: whom the source called by habit, port by port. (Names are asked for at port 53,
// by every system and of whatever server.)
func (t *talks) habits() map[sockets.User]who {
	sum := map[sockets.User]who{}
	for to, c := range t.Calls {
		u := callTo(to)
		if u.Port == 53 {
			continue
		}
		w, more := sum[u]
		if !more {
			sum[u] = c
			continue
		}
		for i := range w.Hours {
			w.Hours[i] |= c.Hours[i]
		}
		if c.Not != nil {
			not := *c.Not
			if w.Not != nil {
				for i := range not {
					not[i] |= w.Not[i]
				}
			}
			w.Not = &not
		}
		if w.By == "" || c.By != "" && c.By < w.By {
			w.By = c.By
		}
		sum[u] = w
	}
	for u, w := range sum {
		if !t.habit(w.Hours) {
			delete(sum, u)
		}
	}
	return sum
}

// callsOut: how many machines it calls by habit.
func (t *talks) callsOut() int {
	is := map[netip.Addr]bool{}
	for u := range t.habits() {
		is[u.Addr] = true
	}
	return len(is)
}

// public: an address on the internet. (carriers: what a provider hands out behind its own.)
func public(a netip.Addr) bool { return !a.IsPrivate() && !carriers.Contains(a) }

var carriers = netip.MustParsePrefix("100.64.0.0/10")

// passing: a web address on the internet stands for a service that has another one the
// next day.
func passing(u sockets.User) bool { return public(u.Addr) && (u.Port == 80 || u.Port == 443) }

// bySystem: the system itself calls its maker for updates and certificates.
func bySystem(program string) bool {
	return program == "svchost" || program == "lsass" || program == "System"
}

// byHand: ports with which an administrator works on a machine, also from its new VM.
func byHand(port int) bool {
	switch port {
	case 22, 135, 139, 445, 3389, 5985, 5986:
		return true
	}
	return false
}

// oldCall is a call to an address that a migrated machine had before its cutover.
type oldCall struct {
	sockets.User
	by, name, now string
	answers       bool
}

// callsFound is what comes out of the comparison.
type callsFound struct {
	of, back int
	reached  int // of all that the source called by habit
	old      []oldCall
	outside  int            // so many addresses on the internet were called, and none answers
	nets     []missingNet   // it has no connection to any machine of these
	silent   []sockets.User // called again and again without an answer
	always   []sockets.User // the source was connected to these day and night
	rest     []sockets.User
	by       map[sockets.User]string
	settled  bool // it has reached all that the source called by habit
	// elsewhere: some it has not called, and another server may do that work.
	elsewhere bool
}

// calls compares whom the new VM calls with what the source did. was: the machine's own
// addresses of before that the new VM does not have; now: what it has instead. moves:
// another server may do the work now.
func (t *talks) calls(know map[netip.Addr]partner, was map[netip.Addr]bool, now string, moves bool) (f callsFound) {
	n, before := t.New, t.habits()
	late := n.AsOf.Sub(n.From) >= answerAt[len(answerAt)-1]
	f.by = map[sockets.User]string{}
	here, silent := map[netip.Addr]bool{}, map[netip.Addr]bool{} // whom it has reached, at whatever port; who gives no answer
	for u := range n.Reached {
		here[u.Addr] = true
	}
	// moved: this machine is cut over and has another address now.
	moved := func(u sockets.User) bool {
		p := know[u.Addr]
		return !p.away && !p.since.IsZero() && !hasAddr(p.now, u.Addr)
	}
	toOld := func(u sockets.User, h heard, answers bool) bool {
		if was[u.Addr] && !byHand(u.Port) {
			f.old = append(f.old, oldCall{u, h.By, "", now, answers})
			return true
		}
		if _, known := before[u]; known && moved(u) {
			if p := know[u.Addr]; time.Unix(h.From, 0).After(p.since) {
				f.old = append(f.old, oldCall{u, h.By, p.name, p.now[0].String(), answers})
			}
			return true
		}
		return false
	}
	for u, h := range n.Reached {
		toOld(u, h, true)
	}
	outside, tries, outWeek := map[netip.Addr]bool{}, heard{}, week{}
	for u, h := range n.Silent {
		if public(u.Addr) && !was[u.Addr] {
			if outside[u.Addr] = true; tries.From == 0 || h.From < tries.From {
				tries.From = h.From
			}
			if h.Last > tries.Last {
				tries.Last = h.Last
			}
		}
		if !h.long() || toOld(u, h, false) {
			continue
		}
		w, known := before[u]
		sure := w.Not == nil || 20*w.Not.count() <= w.Hours.count() // it always answered the source
		if known && late && sure && !know[u.Addr].away && t.usual(w.Hours, h.Last/3600) && !(public(u.Addr) && bySystem(w.By)) {
			f.silent, silent[u.Addr] = append(f.silent, u), true
		}
	}

	// The internet as a whole.
	for to, c := range t.Calls {
		if public(to.Addr()) {
			for i := range outWeek {
				outWeek[i] |= c.Hours[i]
			}
		}
	}
	for a := range here {
		if public(a) {
			outside = nil
		}
	}
	if late && len(outside) >= outsideFew && tries.long() && t.usual(outWeek, tries.Last/3600) {
		f.outside = len(outside)
	}

	// Who should have been reached by now. A machine that is off for its own cutover, or has
	// another address, is not waited for, and neither is one that does the work of another:
	// a domain controller, for one, is chosen anew when a system starts.
	others := map[int][]netip.Addr{} // by port: called at an hour at which the source did not
	for v, h := range n.Reached {
		if !t.usual(before[v].Hours, h.From/3600) {
			others[v.Port] = append(others[v.Port], v.Addr)
		}
	}
	replaced := map[netip.Addr]bool{}
	for u := range before {
		for _, a := range others[u.Port] {
			replaced[u.Addr] = replaced[u.Addr] || a != u.Addr && public(a) == public(u.Addr)
		}
	}
	due, all := map[netip.Addr]bool{}, map[netip.Addr]bool{}
	nets, came := map[netip.Prefix]map[netip.Addr]bool{}, map[netip.Prefix]bool{}
	for a := range here {
		came[netOf(a)] = true
	}
	var always, rest []sockets.User
	for u, w := range before {
		f.by[u] = w.By
		if know[u.Addr].away || moved(u) || passing(u) && !silent[u.Addr] || replaced[u.Addr] && !here[u.Addr] && !silent[u.Addr] {
			continue
		}
		if moves && !here[u.Addr] && !silent[u.Addr] {
			f.elsewhere = true
			continue
		}
		all[u.Addr] = true
		_, back := n.Reached[u]
		if steady := t.always(w.Hours) && !public(u.Addr); steady && late {
			if due[u.Addr] = true; !back && !silent[u.Addr] && !replaced[u.Addr] {
				always = append(always, u)
			}
			if at := netOf(u.Addr); !came[at] {
				if nets[at] == nil {
					nets[at] = map[netip.Addr]bool{}
				}
				nets[at][u.Addr] = true
			}
		} else if t.wasDue(w.Hours) {
			if due[u.Addr] = true; !here[u.Addr] && !silent[u.Addr] {
				rest = append(rest, u)
			}
		}
		due[u.Addr] = due[u.Addr] || silent[u.Addr]
	}
	// No answer says something of the way when many give none, or nobody of a network, or a
	// machine that hcimig knows to run.
	called, quiet := len(silent), map[netip.Prefix]int{}
	for a := range all {
		if here[a] && !silent[a] {
			called++
		}
	}
	for a := range silent {
		quiet[netOf(a)]++
	}
	if silentFew*len(silent) < called {
		var sure []sockets.User
		for _, u := range f.silent {
			if at := netOf(u.Addr); know[u.Addr].name != "" || quiet[at] >= usersNet && !came[at] {
				sure = append(sure, u)
			} else {
				rest = append(rest, u)
			}
		}
		f.silent = sure
	}
	for at, l := range nets {
		if len(l) >= usersNet {
			f.nets = append(f.nets, missingNet{netPort{at, 0}, len(l)})
			continue
		}
		delete(nets, at)
	}
	for _, u := range always {
		if nets[netOf(u.Addr)] == nil {
			f.always = append(f.always, u)
		}
	}
	for _, u := range rest {
		if nets[netOf(u.Addr)] == nil {
			f.rest = append(f.rest, u)
		}
	}
	missing := 0
	for a := range all {
		if here[a] {
			f.reached++
		} else {
			missing++
		}
		if due[a] {
			if f.of++; here[a] {
				f.back++
			}
		}
	}
	if f.settled = late && missing+len(f.old)+f.outside+len(f.silent)+len(f.always) == 0 && !f.elsewhere; f.settled {
		f.of, f.back = len(all), len(all)
	}
	sort.Slice(f.old, func(a, b int) bool { return userLess(f.old[a].User, f.old[b].User) })
	sort.Slice(f.nets, func(a, b int) bool { return f.nets[a].net.Addr().Less(f.nets[b].net.Addr()) })
	for _, l := range [][]sockets.User{f.silent, f.always, f.rest} {
		sort.Slice(l, func(a, b int) bool { return userLess(l[a], l[b]) })
	}
	return f
}

// wasDue: they come at an hour that is over since the new VM could be used, on this day of
// the week as well.
func (t *talks) wasDue(w week) bool {
	for h := hourOf(t.New.From) + 1; time.Unix((h+1)*3600, 0).Add(usersLate).Before(t.New.AsOf); h++ {
		slot := int(h % weekHours)
		if on := w.days(slot); on > 0 && 2*on >= t.Watched.days(slot) && (!t.Watched.has(slot) || w.has(slot)) {
			return true
		}
	}
	return false
}

func userLess(a, b sockets.User) bool {
	if a.Addr != b.Addr {
		return a.Addr.Less(b.Addr)
	}
	return a.Port < b.Port
}

func hasAddr(l []netip.Addr, a netip.Addr) bool {
	for _, b := range l {
		if a == b {
			return true
		}
	}
	return false
}

// sayCalls names machines that are called, each once, with its ports and one program (by):
// "shop-db (192.0.2.21, port 3306, php-fpm)". Three and more of a network are one item.
func sayCalls(know map[netip.Addr]partner, l []sockets.User, by map[sockets.User]string) []string {
	ports, program := map[netip.Addr]string{}, map[netip.Addr]string{}
	var one []sockets.User
	for _, u := range l {
		if ports[u.Addr] == "" {
			one, ports[u.Addr] = append(one, sockets.User{Addr: u.Addr}), "port "+sayPort(u.Port)
		} else {
			ports[u.Addr] += "/" + sayPort(u.Port)
		}
		program[u.Addr] = firstOf(program[u.Addr], by[u])
	}
	items, single := inNets(one)
	for _, u := range single {
		a, in := u.Addr.String(), []string{ports[u.Addr]}
		if name := know[u.Addr].name; name != "" {
			a, in = name, append([]string{a}, in...)
		}
		if by := program[u.Addr]; by != "" {
			in = append(in, by)
		}
		items = append(items, a+" ("+strings.Join(in, ", ")+")")
	}
	return items
}

func sayPort(p int) string {
	if p == 0 {
		return strconv.Itoa(handedOut) + "+"
	}
	return strconv.Itoa(p)
}

// words says what was found, for the row of the check. to: the new VM's address, when it
// is another one (newAddr). over: it is not looked at any more.
func (f *callsFound) words(know map[netip.Addr]partner, to string, over bool) (state, text string) {
	say := func(l []sockets.User) []string { return sayCalls(know, l, f.by) }
	switch {
	case len(f.old) > 0:
		var l []string
		answers := false
		for _, o := range f.old {
			in := []string{"port " + sayPort(o.Port)}
			if o.name != "" {
				in = append([]string{o.name}, in...)
			}
			if o.by != "" {
				in = append(in, o.by)
			}
			l, answers = append(l, fmt.Sprintf("%s → %s (%s)", o.Addr, o.now, strings.Join(in, ", "))), answers || o.answers
		}
		text = "the new VM still connects to addresses of before a cutover: " + some(l) + ". Put the new address into the settings of these programs"
		if answers {
			text += ". An old machine answers there: what they write goes to it"
		}
		return rowLook, text
	case f.outside > 0:
		return rowLook, fmt.Sprintf("the new VM does not reach the internet: it has tried %d addresses there, and none answers. The source reached some at this time of day. Look at its gateway, and whether the firewall lets it out", f.outside)
	case len(f.nets) > 0:
		n, nets := 0, []string{}
		for _, g := range f.nets {
			n, nets = n+g.n, append(nets, g.net.String())
		}
		return rowLook, fmt.Sprintf("the new VM has no connection to any of the %d machines of %s that the source was connected to day and night. Look at its network card and the route for that network, and whether the program runs that connects to them", n, some(nets))
	case len(f.silent) > 0:
		text = "the new VM gets no answer from " + some(say(f.silent)) + ". The source got one at this time of day. "
		if to != "" {
			return rowLook, text + fmt.Sprintf("Look at the route and the firewalls on the way, and whether they let its new address, %s, through", to)
		}
		return rowLook, text + "Look at the route and the firewalls on the way"
	case f.settled && f.of == 1:
		return rowChecked, "the new VM has reached the one machine that the source connected to regularly"
	case f.settled:
		return rowChecked, fmt.Sprintf("the new VM has reached all %d machines that the source connected to regularly", f.of)
	case (f.elsewhere || f.of == 0) && f.reached == 1:
		return rowChecked, "the new VM has reached one of the machines that the source connected to regularly"
	case f.elsewhere || f.of == 0:
		return rowChecked, fmt.Sprintf("the new VM has reached %d machines that the source connected to regularly", f.reached)
	}
	state, said := rowChecked, []string{fmt.Sprintf("the new VM has reached %d of %d machines that the source connected to at the same time of day", f.back, f.of)}
	if l := append(say(f.always), say(f.rest)...); over && len(l) > 0 {
		return rowUnknown, strings.Join(append(said, "Until hcimig stopped looking, it had not reached these: "+some(l)), ". ")
	}
	if len(f.rest) > 0 {
		state, said = rowUnknown, append(said, "Not reached yet: "+some(say(f.rest)))
	}
	if len(f.always) > 0 {
		state, said = rowUnknown, append(said, some(say(f.always))+": connected to the source day and night, not to the new VM yet. See whether the program that connects there runs on the new VM")
	}
	return state, strings.Join(said, ". ")
}

// calls takes whom the new VM has called since its last word. Of those that the source did
// not call some are kept as well: an address of before, one that does the work of another.
func (n *newTalks) calls(t *talks, l []sockets.Called) {
	if n.Reached == nil {
		n.Reached = map[sockets.User]heard{}
	}
	if n.Silent == nil {
		n.Silent = map[sockets.User]heard{}
	}
	before := map[sockets.User]bool{}
	for to := range t.Calls {
		before[callTo(to)] = true
	}
	for _, c := range l {
		u, to := callTo(c.To), n.Reached
		if c.Silent {
			to = n.Silent
		}
		h, was := to[u]
		if _, answers := n.Reached[u]; c.Silent && answers || !was && !before[u] && len(to) >= talkCallsMost {
			continue
		}
		if h.Last = n.AsOf.Unix(); !was {
			h.From, h.By = h.Last, clean(c.By, 60, false)
		}
		if to[u] = h; !c.Silent {
			delete(n.Silent, u)
		}
	}
}

// callsMissing compares, with what is known of the machines behind the addresses; to is the
// new VM's address, when it is another one (newAddr). m.talkMu held, m.mu not.
func (m *Manager) callsMissing(job string, t *talks) (f callsFound, know map[netip.Addr]partner, to string) {
	was, moves := map[netip.Addr]bool{}, false
	m.mu.Lock()
	know = m.partnersLately(t, job)
	if j := m.Jobs[job]; j != nil {
		moves = j.Calls != nil && j.Calls.Moves
		if to = m.newAddr(j); to != "" {
			has := addrsOf(guestAddrs(j))
			for _, a := range addrsOf(m.cutIPs(j)) {
				was[a] = !hasAddr(has, a)
			}
		}
	}
	m.mu.Unlock()
	f = t.calls(know, was, to, moves)
	return f, know, to
}

// callsRow sets the row of the check. One that is there is kept up to date also when nobody
// is due: a machine that gave no answer has given one. m.mu held.
func (m *Manager) callsRow(j *Job, f *callsFound, know map[netip.Addr]partner, to string, over bool) {
	if f.of+len(f.old)+f.outside > 0 || f.reached > 0 && j.Check.row(rowCalls) != nil {
		state, text := f.words(know, to, over)
		m.wayRow(j, rowCalls, state, text, over, trace.F{"of": f.of, "back": f.back})
	}
}

// hJobCalls: GET /api/jobs/<id>/calls: whom the source called by habit, and who of them the
// new VM has not reached.
func (m *Manager) hJobCalls(w http.ResponseWriter, id string) {
	type call struct {
		Addr    string `json:"addr"`
		Name    string `json:"name,omitempty"`
		Network string `json:"network"`
		Port    int    `json:"port,omitempty"`
		By      string `json:"by,omitempty"`
		Hours   int    `json:"hours"`
		Reached bool   `json:"reached,omitempty"`
		Missing bool   `json:"missing,omitempty"`
		Silent  bool   `json:"silent,omitempty"`
		Now     string `json:"now,omitempty"`
	}
	out := struct {
		*UsersBack
		Watched int    `json:"watched"`
		Calls   []call `json:"calls"`
	}{&UsersBack{}, 0, []call{}}
	m.mu.Lock()
	j, from := m.Jobs[id], id
	if j != nil && j.Calls != nil {
		*out.UsersBack = *j.Calls
	}
	if j != nil && j.State != "done" {
		from = j.SourceNode
	}
	m.mu.Unlock()
	if j == nil {
		fail(w, 404, errors.New("no such job"))
		return
	}
	m.talkMu.Lock()
	t := m.readTalks(from)
	before := t.habits()
	var f callsFound
	var know map[netip.Addr]partner
	if t.New != nil {
		f, know, _ = m.callsMissing(id, t)
	} else {
		m.mu.Lock()
		know = m.partnersNow(t.Site, id)
		m.mu.Unlock()
	}
	m.talkMu.Unlock()
	out.Watched = t.Watched.count()
	at := map[sockets.User]*call{}
	for u, c := range before {
		at[u] = &call{Name: know[u.Addr].name, By: c.By, Hours: c.Hours.count()}
		if t.New != nil {
			_, at[u].Reached = t.New.Reached[u]
		}
	}
	missing := func(l []sockets.User, silent bool) {
		for _, u := range l {
			if at[u] == nil {
				at[u] = &call{Name: know[u.Addr].name, By: f.by[u]}
			}
			at[u].Missing, at[u].Silent = true, silent
		}
	}
	missing(f.silent, true)
	missing(f.always, false)
	missing(f.rest, false)
	for u := range before {
		for _, g := range f.nets {
			if g.net.Contains(u.Addr) {
				at[u].Missing = true
			}
		}
	}
	for _, o := range f.old {
		missing([]sockets.User{o.User}, !o.answers)
		at[o.User].Now, at[o.User].By = o.now, o.by
	}
	keys := make([]sockets.User, 0, len(at))
	for u := range at {
		keys = append(keys, u)
	}
	sort.Slice(keys, func(a, b int) bool { return userLess(keys[a], keys[b]) })
	for _, u := range keys {
		c := at[u]
		c.Addr, c.Network, c.Port = u.Addr.String(), netOf(u.Addr).String(), u.Port
		out.Calls = append(out.Calls, *c)
	}
	writeJSON(w, 200, out)
}
