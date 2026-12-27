package manager

// Which machines belong to one service, as far as their connections tell.
//
// The machines of a service change sides together, and the one that is forgotten is the one
// whose name says nothing: the server that hands messages to the laboratory. The agents note
// with whom their machines are connected (talks.go). So where somebody fills an application
// group or a wave, hcimig names the machines that are connected to those in it and are in
// none yet, each with the connection that says so. It puts none in by itself.
//
// The monitoring, the backup, a jump host, the database of ten applications are connected to
// nearly everybody, and belong to no service. They are known by just that: they are connected
// to many others in the same way (at the same port, and called or calling) as to a machine of
// the group. They come last, and are not named unasked. A domain controller never is.

import (
	"net/http"
	"net/netip"
	"sort"
)

const (
	linksMost    = 128 // connections that are kept of one machine, those of the most hours
	togetherMost = 20  // machines that are named; more than that are no service
	fewOthers    = 5   // a machine of a service is connected to no more others in the same way
	kerberos     = 88
)

// way is how a machine is connected to another: at which port (0: one that a system hands
// out), and whether it is called or calls.
type way struct {
	port   int
	called bool
}

// link is a connection that a machine has by habit.
type link struct {
	peer netip.Addr
	way
}

// links: with whom its machine is connected by habit, and its domain controllers, however
// seldom it signs in.
func (t *talks) links() []link {
	hours := map[link]int{}
	for u, w := range t.Users {
		if u.Port != 53 && t.habit(w) {
			hours[link{u.Addr, way{fixedPort(u.Port), true}}] = w.count()
		}
	}
	for u, w := range t.habits() {
		hours[link{u.Addr, way{u.Port, false}}] = w.Hours.count()
	}
	busiest(hours, linksMost, func(n int) int { return n })
	for dc := range t.signsIn() {
		hours[link{dc, way{kerberos, false}}] = 1
	}
	l := make([]link, 0, len(hours))
	for k := range hours {
		l = append(l, k)
	}
	return l
}

// linksRead reads, the first time that somebody asks, what is known of every machine. From
// then on noteTalks keeps it. (Thousands of files: a few seconds, once after a start.)
func (m *Manager) linksRead() {
	m.linksOnce.Do(func() {
		m.mu.Lock()
		var ids []string
		for id, n := range m.Nodes {
			if agentInside(n) {
				ids = append(ids, id)
			}
		}
		m.mu.Unlock()
		m.talkMu.Lock()
		m.links = map[string][]link{}
		m.talkMu.Unlock()
		for _, id := range ids {
			m.talkMu.Lock() // for one file at a time: agents report meanwhile
			if m.links[id] == nil {
				m.links[id] = m.readTalks(id).links()
			}
			m.talkMu.Unlock()
		}
	})
}

// web: who is connected to whom, and how. A machine goes by the id of its migration, one
// without by that of its node.
type web map[string]map[way]map[string]bool

// join notes a connection from both sides; how is a's.
func (w web) join(a, b string, how way) {
	for _, x := range [][2]string{{a, b}, {b, a}} {
		if w[x[0]] == nil {
			w[x[0]] = map[way]map[string]bool{}
		}
		if w[x[0]][how] == nil {
			w[x[0]][how] = map[string]bool{}
		}
		w[x[0]][how][x[1]] = true
		how.called = !how.called
	}
}

// signsIn: machines sign in at this one.
func (w web) signsIn(id string) bool { return w[id][way{kerberos, true}] != nil }

// belongs is a machine that is connected to some of a group.
type belongs struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Peer      string `json:"peer"`             // one of the group,
	Port      int    `json:"port,omitempty"`   // connected at this port,
	Called    bool   `json:"called,omitempty"` // which the one of the group calls; otherwise it does
	With      int    `json:"with"`             // so many of the group it is connected to,
	Others    int    `json:"others"`           // and so many others in the same way
	Suggested bool   `json:"suggested"`        // named unasked
}

// around: who of the free machines is connected to those of the group. Both are names by id.
func (w web) around(group, free map[string]string) []belongs {
	rest := -1 // machines outside the group, but for the one that is looked at
	for id := range w {
		if _, in := group[id]; !in {
			rest++
		}
	}
	out, suggested := []belongs{}, 0
	for id, name := range free {
		if w.signsIn(id) {
			continue
		}
		b, best := belongs{ID: id, Name: name}, [2]int{}
		with, others := map[string]bool{}, map[string]bool{}
		for how, peers := range w[id] {
			peer, far := "", 0
			for p := range peers {
				if n, in := group[p]; !in {
					far++
				} else if !w.signsIn(p) {
					if with[p] = true; peer == "" || n < peer {
						peer = n
					}
				}
			}
			if peer == "" {
				continue
			}
			for p := range peers {
				if _, in := group[p]; !in {
					others[p] = true
				}
			}
			// The port that says most: at which it is connected to the fewest others.
			rank := [2]int{far, how.port}
			if how.port == 0 {
				rank[1] = handedOut
			}
			if b.Peer == "" || rank[0] < best[0] || rank[0] == best[0] && (rank[1] < best[1] || rank[1] == best[1] && how.called) {
				b.Peer, b.Port, b.Called, best = peer, how.port, how.called, rank
			}
		}
		if b.Peer == "" {
			continue
		}
		b.With, b.Others = len(with), len(others)
		if b.Suggested = (b.Others <= b.With || b.Others <= fewOthers) && (rest < 2 || 2*b.Others <= rest); b.Suggested {
			suggested++
		}
		out = append(out, b)
	}
	if suggested > togetherMost {
		for i := range out {
			out[i].Suggested = false
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Suggested != b.Suggested {
			return a.Suggested
		}
		if x, y := a.With*(b.With+b.Others), b.With*(a.With+a.Others); x != y {
			return x > y
		}
		if a.With != b.With {
			return a.With > b.With
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID < b.ID
	})
	if len(out) > togetherMost {
		out = out[:togetherMost]
	}
	return out
}

// hTogether: GET /api/app-groups/<group>/together and /api/waves/<wave>/together. of: the
// group, or the wave, of a machine. An account is told of the machines in its scope.
func (m *Manager) hTogether(w http.ResponseWriter, r *http.Request, name string, of func(*Job) string) {
	m.linksRead()
	a := acctOf(r)
	group, free := map[string]string{}, map[string]string{}
	know := map[string]map[netip.Addr]partner{} // by site
	type machine struct {
		id    string
		links []link
		know  map[netip.Addr]partner
	}
	var all []machine
	m.talkMu.Lock()
	m.mu.Lock()
	for id, j := range m.Jobs {
		src := m.Nodes[j.SourceNode]
		if src == nil || !m.seesJob(a, j) {
			continue
		}
		switch {
		case of(j) == name:
			group[id] = j.Name
			if site := m.siteOf(src); know[site] == nil {
				know[site] = m.partnersNow(site, "")
			}
		case of(j) == "" && j.State != "done" && j.State != "cutover" && !aPC(src):
			free[id] = j.Name
		}
	}
	for id := range m.links {
		n := m.Nodes[id]
		if n == nil {
			delete(m.links, id)
			continue
		}
		if k := know[m.siteOf(n)]; k != nil {
			if m.Jobs[n.JobID] != nil {
				id = n.JobID
			}
			all = append(all, machine{id, m.links[n.ID], k})
		}
	}
	m.mu.Unlock()
	m.talkMu.Unlock()
	mesh := web{}
	for _, x := range all {
		for _, l := range x.links {
			if p := x.know[l.peer]; p.id != "" && p.id != x.id {
				mesh.join(x.id, p.id, l.way)
			}
		}
	}
	writeJSON(w, 200, map[string]interface{}{"machines": mesh.around(group, free)})
}
