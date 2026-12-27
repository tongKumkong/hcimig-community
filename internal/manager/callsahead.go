package manager

// What a cutover changes for those that a machine calls (calls.go), said while something can
// still be done about it.
//
// The new VM comes to them from another address: one was chosen for it, or it is at another
// site and reaches the internet from there. Whoever lets this machine in by its address, a
// firewall, a bank, another agency, does not know the new one, and a partner takes days to
// add it.
//
// Or the source is left on beside the new VM. Then two machines fetch the same orders and
// the same mail, and each gets a part; two work through the same database by the clock, and
// every bill is sent twice.
//
// Both are said in the Cut over and Plan dialogs, the first also among what was checked
// before starting, once a day has been watched. Nothing is asked, and no cutover waits.

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"hcimig/internal/sockets"
	"hcimig/internal/trace"
)

// shares: ports at which a program works in a shared folder or a database. With fetches
// (oldworks.go) they are those at which two machines that do the same work are in each
// other's way. They are protocols. A program at another port is not known for it, and
// nothing is said of it.
var shares = map[uint16]bool{445: true, 2049: true, 1433: true, 1521: true, 3306: true, 5432: true, 27017: true, 50000: true}

// signsIn: its domain controllers, by the port at which it signs in (Kerberos). They know a
// machine by its account.
func (t *talks) signsIn() map[netip.Addr]bool {
	dc := map[netip.Addr]bool{}
	for to := range t.Calls {
		if to.Port() == 88 {
			dc[to.Addr()] = true
		}
	}
	return dc
}

// worksWith: whom it calls by habit at such a port (at).
func (t *talks) worksWith(at func(netip.AddrPort) bool) (l []sockets.User, by map[sockets.User]string) {
	dc := t.signsIn()
	by = map[sockets.User]string{}
	for to, c := range t.Calls {
		if at(to) && !dc[to.Addr()] && t.habit(c.Hours) {
			u := sockets.User{Port: int(to.Port()), Addr: to.Addr()}
			l, by[u] = append(l, u), c.By
		}
	}
	sort.Slice(l, func(a, b int) bool { return userLess(l[a], l[b]) })
	return l, by
}

// letsIn: whom it calls by habit and who may let it in by its address, those outside its own
// networks first. outside: only those on the internet.
func (t *talks) letsIn(own []netip.Addr, outside bool) (l []sockets.User, by map[sockets.User]string) {
	dc, near := t.signsIn(), map[netip.Prefix]bool{}
	for _, a := range own {
		near[netOf(a)] = true
	}
	by = map[sockets.User]string{}
	for u, w := range t.habits() {
		if dc[u.Addr] || public(u.Addr) && bySystem(w.By) || outside && !public(u.Addr) {
			continue
		}
		l, by[u] = append(l, u), w.By
	}
	sort.Slice(l, func(a, b int) bool {
		if x, y := near[netOf(l[a].Addr)], near[netOf(l[b].Addr)]; x != y {
			return y
		}
		return userLess(l[a], l[b])
	})
	return l, by
}

// chosenNew: the addresses that were chosen for the new VM's cards and that the source does
// not have. m.mu held.
func (m *Manager) chosenNew(j *Job, own []netip.Addr) (out []string) {
	for i := 0; i < m.newCards(j); i++ {
		if a, err := netip.ParseAddr(chosenIP(j, i)); err == nil && !hasAddr(own, a.Unmap()) {
			out = append(out, a.Unmap().String())
		}
	}
	return out
}

// Kinds of cutoverRole that say it.
const (
	aheadAddr  = "new-address"
	aheadSite  = "new-site"
	aheadBoth  = "works-with"
	aheadHours = 24 // so many hours tell enough to say it unasked: a night is among them
)

// callsAhead is what those that j's machine calls mean for its cutover. t: what is known of
// them (talksOf). m.mu held.
func (m *Manager) callsAhead(j *Job, t *talks) (out []cutoverRole) {
	src := m.Nodes[j.SourceNode]
	if src == nil || len(t.Calls) == 0 {
		return nil
	}
	know, own := m.partnersNow(t.Site, j.ID), addrsOf(nodeIPs(src))
	add := func(kind, name, note string, l []sockets.User, by map[sockets.User]string) {
		if len(l) == 0 {
			return
		}
		items := sayCalls(know, l, by)
		r := cutoverRole{Kind: kind, Name: name, Label: some(items), Note: fmt.Sprintf(note, some(items))}
		if len(items) > usersTold {
			r.All = items
		}
		out = append(out, r)
	}
	if to := strings.Join(m.chosenNew(j, own), ", "); to != "" {
		l, by := t.letsIn(own, false)
		stay, n := m.stays(j, m.readdressed(j)), 0
		for _, u := range l {
			if !stay[netOf(u.Addr)] {
				l[n], n = u, n+1
			}
		}
		l = l[:n]
		add(aheadAddr, to, "the new VM gets another IP address: "+to+". The machines it connects to, or a firewall on the way, may have to allow it before the cutover: %s", l, by)
	} else if rcv := m.Nodes[j.Receiver]; rcv != nil && wanSite(rcv) != wanSite(src) {
		l, by := t.letsIn(own, true)
		add(aheadSite, "", "the new VM is at another site and reaches the internet from another address. The machines it connects to there may have to allow it before the cutover: %s", l, by)
	}
	l, by := t.worksWith(func(to netip.AddrPort) bool { return fetches[to.Port()] || shares[to.Port()] })
	add(aheadBoth, "", "left running, the source works on with %s beside the new VM: what one fetches, the other never gets, and scheduled jobs run twice. Shut it down, disconnect it, or stop those programs on it", l, by)
	return out
}

// talksOf is what is known of the machine that j moves, before its cutover.
func (m *Manager) talksOf(job string) *talks {
	m.mu.Lock()
	node := ""
	if j := m.Jobs[job]; j != nil {
		node = j.SourceNode
	}
	m.mu.Unlock()
	m.talkMu.Lock()
	defer m.talkMu.Unlock()
	return m.readTalks(node)
}

// callsAheadSay says the first of them once, for each address. m.mu held.
func (m *Manager) callsAheadSay(j *Job, t *talks) {
	if j == nil || j.State == "cutover" || j.State == "done" || t.Watched.count() < aheadHours {
		return
	}
	for _, r := range m.callsAhead(j, t) {
		if k := r.Kind + " " + r.Name; r.Kind != aheadBoth && j.CallsSaid != k {
			j.CallsSaid = k
			l := "preflight: " + r.Note
			m.logEvent(j, l, trace.Event{Level: trace.Warn, Step: "preflight", Msg: l, F: trace.F{"calls": r.Label}})
		}
	}
}
