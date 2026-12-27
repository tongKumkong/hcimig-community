package manager

// What another server has taken over from the source, and keeps.
//
// While a server is off for its cutover, the one that stands in for it goes on with its
// work (standin.go). The Cut over dialog says that this is normal, and it is so after the
// cutover too: the new VM is the one in waiting now. Nobody is called for a service that runs
// on the other server, for those who use it there, or for what it connects to from there.
//
// Which services these are is seen, not assumed: the source had the port open and the
// other server had not, and now that one has it (openThere). A port that both had open is that of
// a service which each has for itself: on the new VM it has to come up again.
//
// The other server is in service all the time, and a gateway may end its talk with a control
// room for a new caller. So what it had open is taken from its agent or from its own check,
// and where neither says it, it is asked for the usual ports. Later it is asked only for what
// is missing on the new VM, until that was found there.

import (
	"strings"
	"sync"

	"hcimig/internal/inventory"
)

const (
	// takersMost: so many servers of a cluster are asked for a port.
	takersMost = 8
	// unnamedTaker: not everybody who sees the one machine sees the other.
	unnamedTaker = "another server"
)

// taker is a server that stands in for another one: where it is asked, and its name, for
// those who see it.
type taker struct {
	addr, name string
	tcp, udp   []AnswerPort // the ports that it has open; nil: not known
}

// movesWork: what runs on src runs on another server while it is off, and stays there. Not
// so where all of them do the work at the same time: domain controllers, servers with a
// balanced load. m.mu held.
func (m *Manager) movesWork(src *Node) bool {
	for _, s := range m.standInsOf(src) {
		if s.Kind == inventory.StandCluster || s.Kind == inventory.StandAddress {
			return true
		}
	}
	return inventory.HasRole(m.rolesAt(src), inventory.RoleCluster) || len(m.pairsNow().lined[src.ID]) > 0
}

// servedByOthers: others do the work of src while it is moved, and its users stay with
// them. m.mu held.
func (m *Manager) servedByOthers(src *Node) bool {
	if m.movesWork(src) || len(m.standInsOf(src)) > 0 {
		return true
	}
	for _, r := range m.rolesAt(src) {
		switch r.Kind {
		case inventory.RoleDHCP, inventory.RoleCA: // its partners are those that it serves
		case inventory.RoleDC:
			return true
		default:
			if r.Partners != "" {
				return true
			}
		}
	}
	return false
}

// takers: those that this manager knows to take over from src. (Another server with a copy
// of its data, for a disaster, has the same port open all the time.) m.mu held.
func (m *Manager) takers(src *Node) (out []taker) {
	defer m.pairsLately()()
	if src == nil || src.Machine == nil || !m.movesWork(src) {
		return nil
	}
	x, seen := m.pairsNow(), map[string]bool{src.ID: true}
	ids := append([]string(nil), x.lined[src.ID]...)
	for _, s := range m.standInsOf(src) {
		if s.Kind != inventory.StandCluster && s.Kind != inventory.StandAddress {
			continue
		}
		for _, w := range s.With {
			if n := m.nodeCalled(x, src, w); n != nil {
				ids = append(ids, n.ID)
			}
		}
		for _, k := range alikeKeys(s) {
			ids = append(ids, x.alike[wanSite(src)+"|"+k]...)
		}
	}
	for _, id := range x.knows[src.ID] { // those that name it
		if n := m.Nodes[id]; n != nil && n.Machine != nil && m.movesWork(n) {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		n := m.Nodes[id]
		if n == nil || n.Machine == nil || seen[id] || m.strangers(src, n) || len(out) == takersMost {
			continue
		}
		seen[id] = true
		t := taker{name: n.Name}
		if m.unseen(src, n) {
			t.name = unnamedTaker
		}
		if j := m.jobAt(n); j != nil && j.State == "done" {
			t.addr, _ = m.answerTarget(j)
			if b := j.AnswerBefore; b != nil && (b.How == "accepted" || b.How == "refused") {
				t.tcp = []AnswerPort{}
				for _, p := range b.Open {
					if p.At == "" {
						t.tcp = append(t.tcp, p)
					}
				}
			}
			if s := j.ServesUDP; s == nil {
				t.udp = portsOf(n.Machine.ListensUDP, true) // it had none
			} else if j.NewLook != nil && j.NewLook.SaidAt != nil {
				t.udp = append([]AnswerPort{}, s.Back...)
			} else {
				t.udp = s.Before
			}
		} else if n.online() {
			// (At another site the address can be another machine's here.)
			if l := lookAddrs(&Job{StandIns: m.standInsOf(n)}, n); len(l) > 0 && !n.Machine.BootImage && wanSite(n) == "" {
				t.addr = l[0]
			}
			t.tcp, t.udp = portsOf(n.Machine.Listens, false), portsOf(n.Machine.ListensUDP, true)
		}
		out = append(out, t)
	}
	return out
}

// portsOf: the ports that an agent says are open; nil: it does not say.
func portsOf(l []inventory.Listen, udp bool) (out []AnswerPort) {
	if l != nil {
		out = make([]AnswerPort, len(l))
	}
	for i, p := range l {
		out[i] = AnswerPort{Port: p.Port, UDP: udp, By: p.By}
	}
	return out
}

// takerNames: those that may do the work of j's source now. m.mu held.
func (m *Manager) takerNames(j *Job) string {
	var l []string
	for _, t := range m.takers(m.Nodes[j.SourceNode]) {
		if !contains(l, t.name) {
			l = append(l, t.name)
		}
	}
	return orText(andList(l), unnamedTaker)
}

// askThem looks which of these ports each of them has open.
func askThem(l []taker, ports []AnswerPort) []AnswerLook {
	res := make([]AnswerLook, len(l))
	var wg sync.WaitGroup
	for i := range l {
		if l[i].addr == "" {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res[i] = answerLook(l[i].addr, ports, true)
		}(i)
	}
	wg.Wait()
	return res
}

// openThere asks them for these ports: by port the name of one that has it open.
func openThere(l []taker, ports []AnswerPort) map[int]string {
	at := map[int]string{}
	for i, r := range askThem(l, ports) {
		for _, p := range r.Open {
			if at[p.Port] == "" {
				at[p.Port] = l[i].name
			}
		}
	}
	return at
}

// openBefore: the same servers, with what each has open when the cutover starts. One of
// which nothing is known is asked for the first of these ports, the usual ones; the others
// count as open there, so nothing is said of them.
func openBefore(l []taker, ports []AnswerPort, usual int) []taker {
	var ask []taker
	var at []int
	for i, t := range l {
		if t.tcp == nil {
			ask, at = append(ask, t), append(at, i)
		}
	}
	for i, r := range askThem(ask, ports[:usual]) {
		if r.How == "accepted" || r.How == "refused" {
			l[at[i]].tcp = append(append([]AnswerPort{}, r.Open...), ports[usual:]...)
		}
	}
	return l
}

// alone marks those of ports that none of the others has open, where one of them says.
func alone(ports []AnswerPort, others []taker) {
	for i := range ports {
		known, open := false, false
		for _, t := range others {
			l := t.tcp
			if ports[i].UDP {
				l = t.udp
			}
			if l != nil {
				known, open = true, open || len(portsLess(ports[i:i+1], l)) == 0
			}
		}
		ports[i].Alone = known && !open
	}
}

// alone: the ports that only the source had open, and that no other server has taken over
// yet.
func (a *AnswerLook) alone() (out []AnswerPort) {
	if a != nil {
		for _, p := range a.Open {
			if p.Alone && p.At == "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// runsAt notes who has them now.
func (a *AnswerLook) runsAt(at map[int]string) {
	for port, name := range at {
		for i := range a.Open {
			if a.Open[i].Port == port {
				a.Open[i].At = name
			}
		}
	}
}

// movedWords: what runs elsewhere now: "The server that stands in for this one (db2) has port
// 5432 (postgres) open now".
func movedWords(ports []AnswerPort) string {
	var names, say []string
	by := map[string][]AnswerPort{}
	for _, p := range ports {
		if p.At == "" {
			continue
		}
		if by[p.At] == nil {
			names = append(names, p.At)
		}
		by[p.At] = append(by[p.At], p)
	}
	for _, n := range names {
		has := "The server that stands in for this one (" + n + ") has "
		if n == unnamedTaker {
			has = "A server that stands in for this one has "
		}
		say = append(say, has+portWords(by[n])+" open now")
	}
	return strings.Join(say, ". ")
}
