package manager

// The sheet of the report's Excel file for whoever keeps the firewall rules
// (reportxlsx.go).
//
// The new VM of a machine gets another address than the source. A rule that names the old
// one lets nobody through any more, and those who can change it want it in writing, days
// ahead: from, to, port. With forty such machines in a wave somebody had to open forty
// pages and copy it. The agents note with whom their machines are connected (talks.go), so
// the file says it, one line for each connection. A machine that keeps its address has no
// line, and without lines there is no sheet.

import (
	"net/netip"
	"sort"

	"hcimig/internal/sockets"
)

// hostsMost: so many servers of a network stand there one by one; of more only the network.
const hostsMost = 10

// internet stands for all addresses there.
var internet = netip.PrefixFrom(netip.IPv4Unspecified(), 0)

// reportRule is a connection of a machine whose new VM has, or gets, another address.
type reportRule struct {
	Peer  netip.Prefix // a machine, a network, or internet; not valid: UDP
	Calls bool         // the machine connects there; otherwise it is connected to from there
	Ports []int
	By    []string // the programs on the machine
	Many  int      // of a network: so many machines
	UDP   bool     // the ports that the machine has open; who sends there nobody told
	// Name of the peer. Now: the addresses that its own new VM has, or gets as well. Left:
	// it has only those.
	Name string
	Now  []netip.Addr
	Left bool
	// New: the machine's addresses for it, and Was: those that they are in place of.
	New, Was []netip.Addr
}

// readdressed: the addresses of j's machine that its new VM does not have, or will not
// have, each with what it has instead: what the new system reported of that card, or what
// was chosen for it. m.mu held.
func (m *Manager) readdressed(j *Job) map[netip.Addr][]netip.Addr {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil {
		return nil
	}
	ips := func(l []string) (out []netip.Addr) {
		for _, a := range l {
			out = append(out, addrsOf([]string{ipOf(a)})...)
		}
		return out
	}
	out := map[netip.Addr][]netip.Addr{}
	cards, _ := m.srcCardAddrs(j, src.Machine)
	macs := j.cardMACs()
	for i, l := range cards {
		var now []netip.Addr
		if j.State == "done" && i < len(macs) {
			for _, a := range j.VMAddrs {
				if a.MAC == macs[i] {
					now = append(now, ips(a.Addrs)...)
				}
			}
		}
		if len(now) == 0 {
			now = ips([]string{chosenIP(j, i)})
		}
		had := ips(l)
		var fresh []netip.Addr // (a second address may have come along)
		for _, a := range now {
			if !hasAddr(had, a) {
				fresh = append(fresh, a)
			}
		}
		for _, a := range had {
			if len(fresh) > 0 && !hasAddr(now, a) {
				out[a] = fresh
			}
		}
	}
	return out
}

// stays: the networks in which j's machine keeps an address (now: readdressed). Who is there
// goes on reaching it, and being reached, by that. m.mu held.
func (m *Manager) stays(j *Job, now map[netip.Addr][]netip.Addr) map[netip.Prefix]bool {
	out := map[netip.Prefix]bool{}
	for _, a := range addrsOf(m.cutIPs(j)) {
		if now[a] == nil {
			out[netOf(a)] = true
		}
	}
	return out
}

// rules: the connections that have to be let through: those that the machine makes (calls),
// or those that are made to it. serves: the program at each port. A server stands there by
// its own address, and so does whom the machine calls on the internet by habit. PCs, and
// what hcimig does not know, stand there by their network once there are a few.
func (t *talks) rules(calls bool, know map[netip.Addr]partner, serves map[int]string) (l []*reportRule) {
	conns := map[sockets.User]who{}
	if calls {
		conns = t.habits()
		for to, w := range t.Calls { // and the services that have another address each day
			if u := callTo(to); passing(u) && conns[u].Hours == (week{}) {
				conns[u] = w
			}
		}
	} else {
		for u, w := range t.Users {
			conns[u] = who{By: serves[u.Port], Hours: w}
		}
	}
	at := func(u sockets.User) netPort {
		if public(u.Addr) {
			return netPort{internet, u.Port}
		}
		return netPort{netOf(u.Addr), u.Port}
	}
	server := func(a netip.Addr) bool { return know[a].name != "" && !know[a].pc }
	one := func(u sockets.User, w who) bool { return server(u.Addr) || calls && public(u.Addr) && !bySystem(w.By) }
	ones, others := map[netPort]int{}, map[netPort]int{}
	for u, w := range conns {
		switch by := t.habit(w.Hours); {
		case by && one(u, w):
			ones[at(u)]++
		case server(u.Addr):
			delete(conns, u) // it came by, once
		default:
			others[at(u)]++
		}
	}
	is, seen, many := map[netip.Prefix]*reportRule{}, map[netPort]bool{}, map[netip.Prefix]map[netip.Addr]bool{}
	for u, w := range conns {
		k, by := at(u), t.habit(w.Hours)
		alone := others[k] < usersNet
		if by && one(u, w) {
			alone = ones[k] <= hostsMost
		}
		if alone && !by {
			continue
		}
		if alone {
			k.net = netip.PrefixFrom(u.Addr, u.Addr.BitLen())
		}
		r := is[k.net]
		if r == nil {
			r = &reportRule{Peer: k.net, Calls: calls}
			is[k.net], many[k.net] = r, map[netip.Addr]bool{}
			l = append(l, r)
		}
		if many[k.net][u.Addr] = true; !seen[k] {
			seen[k], r.Ports = true, append(r.Ports, u.Port)
		}
		if w.By != "" && !contains(r.By, w.By) {
			r.By = append(r.By, w.By)
		}
	}
	for _, r := range l {
		if r.Peer.IsSingleIP() {
			r.Name = know[r.Peer.Addr()].name
		} else {
			r.Many = len(many[r.Peer])
		}
		sort.Strings(r.By)
		sort.Slice(r.Ports, func(a, b int) bool { return r.Ports[a] != 0 && (r.Ports[b] == 0 || r.Ports[a] < r.Ports[b]) })
	}
	sort.Slice(l, func(a, b int) bool {
		if x, y := l[a].Peer == internet, l[b].Peer == internet; x != y {
			return y
		}
		return l[a].Peer.Addr().Less(l[b].Peer.Addr())
	})
	return l
}

// reportRules adds them to the machines of a report.
func (m *Manager) reportRules(ms []*reportMachine) {
	type mover struct {
		now  []netip.Addr
		left bool
	}
	moves := map[string]map[netip.Addr]mover{} // by site
	type look struct {
		r          *reportMachine
		site, file string
		now        map[netip.Addr][]netip.Addr
		stay       map[netip.Prefix]bool
		serves     map[int]string
		udp        *reportRule
	}
	var l []look
	know := map[string]map[netip.Addr]partner{}
	m.mu.Lock()
	for _, j := range m.Jobs {
		now := m.readdressed(j)
		if len(now) == 0 {
			continue
		}
		site := m.siteOf(m.Nodes[j.SourceNode])
		if moves[site] == nil {
			moves[site] = map[netip.Addr]mover{}
		}
		for a, to := range now {
			moves[site][a] = mover{to, j.State == "done"}
		}
	}
	for _, r := range ms {
		j := m.Jobs[r.ID]
		if j == nil {
			continue
		}
		now := m.readdressed(j)
		if len(now) == 0 {
			continue
		}
		src := m.Nodes[j.SourceNode]
		x := look{r, m.siteOf(src), j.SourceNode, now, m.stays(j, now), map[int]string{}, &reportRule{UDP: true}}
		if j.State == "done" {
			x.file = j.ID
		}
		for _, s := range src.Machine.Listens {
			x.serves[s.Port] = s.By
		}
		for _, s := range src.Machine.ListensUDP {
			if x.udp.Ports = append(x.udp.Ports, s.Port); s.By != "" && !contains(x.udp.By, s.By) {
				x.udp.By = append(x.udp.By, s.By)
			}
		}
		if l = append(l, x); know[x.site] == nil {
			know[x.site] = m.partnersNow(x.site, "")
		}
	}
	m.mu.Unlock()
	for _, x := range l {
		m.talkMu.Lock()
		t := m.readTalks(x.file)
		m.talkMu.Unlock()
		rules := append(t.rules(true, know[x.site], nil), t.rules(false, know[x.site], x.serves)...)
		if len(x.udp.Ports) > 0 {
			rules = append(rules, x.udp)
		}
		for _, r := range rules {
			net := r.Peer
			if r.Peer.IsSingleIP() {
				to := moves[x.site][r.Peer.Addr()]
				if net, r.Now, r.Left = netOf(r.Peer.Addr()), to.now, to.left; r.Left {
					net = netOf(r.Now[0])
				}
			}
			if x.stay[net] {
				continue
			}
			near := false // it has a card in the peer's own network
			for was := range x.now {
				near = near || netOf(was) == net
			}
			for was, now := range x.now {
				if near && netOf(was) != net {
					continue
				}
				r.Was = append(r.Was, was)
				for _, a := range now {
					if !hasAddr(r.New, a) {
						r.New = append(r.New, a)
					}
				}
			}
			for _, l := range [][]netip.Addr{r.New, r.Was} {
				sort.Slice(l, func(a, b int) bool { return l[a].Less(l[b]) })
			}
			x.r.Rules = append(x.r.Rules, r)
		}
	}
}
