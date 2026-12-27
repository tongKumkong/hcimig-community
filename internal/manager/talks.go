package manager

// With whom a machine is connected: who uses what it serves, and whom it calls itself.
//
// The agent inside a source adds that up from its system's own table of connections, hour
// by hour, and says it with a poll (cmd/hcimig/talkwatch.go), as long as the manager
// asks for it: until the cutover. Of each partner is kept in which hours of the last week
// it was there. After the cutover the new system says who is connected to it
// (newlook.go), and users.go compares the two.
//
// These are addresses of a company's machines and nothing else: no packet is looked at. A
// VM that is read through its platform says nothing of the kind, and nothing is said of
// it. They stay in files of their own, state/talks/<id>.json: of a source by its node,
// of a migration by its job, as it was when the cutover began. They are in no list of
// machines, in no diagnostics and in no backup, and go with the node or the job
// (statefiles.go).

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/bits"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hcimig/internal/sockets"
)

// week is the hours of a week, by the hours since 1970 (UTC): a bit for each.
type week [21]byte

const weekHours = 7 * 24

func (w *week) set(h int, on bool) {
	if w[h/8] &^= 1 << (h % 8); on {
		w[h/8] |= 1 << (h % 8)
	}
}

func (w week) has(h int) bool { return w[h/8]>>(h%8)&1 == 1 }

func (w week) count() (n int) {
	for _, b := range w {
		n += bits.OnesCount8(b)
	}
	return n
}

func (w week) MarshalText() ([]byte, error) {
	return []byte(base64.RawStdEncoding.EncodeToString(w[:])), nil
}

func (w *week) UnmarshalText(b []byte) error {
	c, err := base64.RawStdEncoding.DecodeString(string(b))
	if err == nil && len(c) != len(w) {
		err = errors.New("not the hours of a week")
	}
	copy(w[:], c)
	return err
}

// talks is what is known of one machine's partners.
type talks struct {
	// Site: where it stands, and whose it is (siteOf).
	Site string `json:"site,omitempty"`
	// Watched: the hours in which its agent looked. Steady: those in which a user was
	// connected nearly all the time.
	Watched week                   `json:"watched"`
	Users   map[sockets.User]week  `json:"users,omitempty"`
	Steady  map[sockets.User]week  `json:"steady,omitempty"`
	Calls   map[netip.AddrPort]who `json:"calls,omitempty"`
	// New: of a migration, what the new VM's system said (users.go).
	New *newTalks `json:"new,omitempty"`
}

// who: a program that calls, and in which hours. Not: in these it got no answer.
type who struct {
	By    string `json:"by,omitempty"`
	Hours week   `json:"hours"`
	Not   *week  `json:"not,omitempty"`
}

// So many are kept of one machine, those that were there in the most hours.
const (
	talkUsersMost = 4000
	talkCallsMost = 1000
)

// add takes one hour (since 1970): who was there in it, and so who was not. own: the
// manager's addresses: its own looks do not count.
func (t *talks) add(hour int64, in *sockets.Talks, own map[netip.Addr]bool) {
	h := int(hour % weekHours)
	t.Watched.set(h, true)
	for _, l := range []map[sockets.User]week{t.Users, t.Steady} {
		for u, w := range l {
			if w.set(h, false); w == (week{}) {
				delete(l, u)
				continue
			}
			l[u] = w
		}
	}
	for to, c := range t.Calls {
		if c.Hours.set(h, false); c.Hours == (week{}) {
			delete(t.Calls, to)
			continue
		}
		if c.Not != nil {
			if c.Not.set(h, false); *c.Not == (week{}) {
				c.Not = nil
			}
		}
		t.Calls[to] = c
	}
	if t.Users == nil {
		t.Users = map[sockets.User]week{}
	}
	if t.Steady == nil {
		t.Steady = map[sockets.User]week{}
	}
	if t.Calls == nil {
		t.Calls = map[netip.AddrPort]who{}
	}
	for _, p := range in.Users {
		for i, a := range p.From {
			if own[a] {
				continue
			}
			u := sockets.User{Port: p.Port, Addr: a}
			w := t.Users[u]
			w.set(h, true)
			if t.Users[u] = w; i < p.Steady {
				w = t.Steady[u]
				w.set(h, true)
				t.Steady[u] = w
			}
		}
	}
	for _, c := range in.Calls {
		w, known := t.Calls[c.To]
		if own[c.To.Addr()] || c.Silent && !known {
			continue
		}
		if c.Silent {
			if w.Not == nil {
				w.Not = &week{}
			}
			w.Not.set(h, true)
			t.Calls[c.To] = w
			continue
		}
		if c.By != "" {
			w.By = clean(c.By, 60, false)
		}
		w.Hours.set(h, true)
		t.Calls[c.To] = w
	}
	busiest(t.Users, talkUsersMost, week.count)
	busiest(t.Steady, talkUsersMost, week.count)
	busiest(t.Calls, talkCallsMost, func(w who) int { return w.Hours.count() })
}

func busiest[K comparable, V any](m map[K]V, most int, hours func(V) int) {
	if len(m) <= most {
		return
	}
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, b int) bool { return hours(m[keys[a]]) > hours(m[keys[b]]) })
	for _, k := range keys[most:] {
		delete(m, k)
	}
}

// usedBy: how many machines use it.
func (t *talks) usedBy() int {
	is := map[netip.Addr]bool{}
	for u := range t.Users {
		is[u.Addr] = true
	}
	return len(is)
}

// The files. m.talkMu held, m.mu not: a file may take its time.

func (m *Manager) talksPath(id string) string {
	return filepath.Join(m.cfg.DataDir, stateDir, talksDir, id+".json")
}

const talksDir = "talks"

func (m *Manager) readTalks(id string) *talks {
	t := &talks{}
	if b, err := os.ReadFile(m.talksPath(id)); err != nil || json.Unmarshal(b, t) != nil {
		return &talks{} // nothing is known: it is learned anew
	}
	return t
}

func (m *Manager) writeTalks(id string, t *talks) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	p := m.talksPath(id)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// talksTidy removes, at the start, the files of what is not there any more: a node or a
// job that went while its file was being written.
func (m *Manager) talksTidy() {
	files, _ := filepath.Glob(filepath.Join(m.cfg.DataDir, stateDir, talksDir, "*"))
	for _, f := range files {
		id, ok := strings.CutSuffix(filepath.Base(f), ".json")
		if !ok || m.Nodes[id] == nil && m.Jobs[id] == nil {
			os.Remove(f)
		}
	}
}

// talksWanted: n's agent is to note with whom its machine is connected: until it is cut
// over (one that fetches also after that: oldworks.go), and not where the look after a
// cutover is switched off. m.mu held.
func (m *Manager) talksWanted(n *Node) bool {
	if n == nil || n.Kind != "agent" || !agentInside(n) {
		return false
	}
	if j := m.Jobs[n.JobID]; j != nil && j.SourceNode == n.ID {
		mode, _ := m.answerMode(j)
		return mode != "off" && (j.State != "done" || m.oldWorksAsked(j))
	}
	return !m.Options.NoAnswerLook
}

// asksTalks is talksWanted for the answer to a poll.
func (m *Manager) asksTalks(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.talksWanted(m.Nodes[id])
}

// siteOf: private addresses are another machine's at another site, and one manager may
// move the machines of several owners. What is known of one is held against machines of
// the same site and account alone. m.mu held.
func (m *Manager) siteOf(n *Node) string {
	account := n.Account
	if j := m.Jobs[n.JobID]; j != nil {
		account = j.Account
	}
	return wanSite(n) + "/" + account
}

// noteTalks takes an hour from an agent.
func (m *Manager) noteTalks(id, secret string, in *sockets.Talks) {
	m.mu.Lock()
	n, site, done := m.Nodes[id], "", ""
	ok := in != nil && n != nil && m.secretOK(n, secret) && m.talksWanted(n) && in.AgoS >= 0 && in.AgoS < weekHours*3600
	if ok {
		site = m.siteOf(n)
		if j := m.Jobs[n.JobID]; j != nil && j.State == "done" {
			done = j.ID
		}
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	hour := (m.now().Unix() - in.AgoS + 1800) / 3600 // by the manager's clock; the agent's may be wrong
	if done != "" {
		m.oldWorks(done, in, hour)
		return
	}
	own := m.ownIPs()
	m.talkMu.Lock()
	defer m.talkMu.Unlock()
	t := m.readTalks(id)
	t.Site = site
	t.add(hour, in, own)
	m.seenAt(t, in, hour)
	if err := m.writeTalks(id, t); err != nil {
		return
	}
	if m.links != nil {
		m.links[id] = t.links()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n = m.Nodes[id]
	if n == nil { // it went meanwhile
		os.Remove(m.talksPath(id))
		return
	}
	was, called := n.UsedBy, n.CallsOut
	if n.UsedBy, n.CallsOut = t.usedBy(), t.callsOut(); (was == 0) != (n.UsedBy == 0) || (called == 0) != (n.CallsOut == 0) {
		m.save() // the numbers themselves can wait for the next change of something else
	}
	m.callsAheadSay(m.Jobs[n.JobID], t)
}

// ownIPs: the addresses that this manager's own connections come from and go to.
func (m *Manager) ownIPs() map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	add := func(s string) {
		if a, err := netip.ParseAddr(s); err == nil {
			out[a.Unmap()] = true
		}
	}
	for _, s := range m.lookAddrs() {
		add(s)
	}
	m.mu.Lock()
	a := m.addresses()
	m.mu.Unlock()
	for _, s := range []string{a.Own, a.IP, a.Public} {
		if u, err := url.Parse(s); err == nil {
			add(u.Hostname())
		}
	}
	return out
}

// talksFor keeps what is known of a source for its migration: the cutover begins.
func (m *Manager) talksFor(node, job string) {
	m.talkMu.Lock()
	defer m.talkMu.Unlock()
	t := m.readTalks(node)
	t.New = nil
	m.writeTalks(job, t)
	l, _ := t.worksWith(func(to netip.AddrPort) bool { return fetches[to.Port()] })
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.Jobs[job]; j != nil {
		j.OldFetches = len(l) > 0
	} else {
		os.Remove(m.talksPath(job))
	}
}

// siteAddr is an address at one site.
type siteAddr struct {
	site string
	addr netip.Addr
}

// workHours: in which hours somebody was at work: bit n is n hours before last.
type workHours struct {
	last int64
	bits uint64
}

func (w workHours) has(hour int64) bool {
	n := w.last - hour
	return n >= 0 && n < 64 && w.bits>>uint(n)&1 == 1
}

func (w *workHours) set(hour int64) {
	if n := hour - w.last; n > 0 {
		w.last, w.bits = hour, w.bits<<uint(n) // (of 64 and more nothing is left)
	}
	if n := w.last - hour; n < 64 {
		w.bits |= 1 << uint(n)
	}
}

// seenAt notes who is at work: a machine that is connected to one that hcimig watches,
// and is not so day and night. m.talkMu held.
func (m *Manager) seenAt(t *talks, in *sockets.Talks, hour int64) {
	if m.usersAt == nil || hour > m.usersHour {
		kept := map[siteAddr]workHours{}
		for a, w := range m.usersAt {
			if hour-w.last < 64 {
				kept[a] = w
			}
		}
		m.usersAt, m.usersHour = kept, hour
	}
	for _, p := range in.Users {
		for _, a := range p.From {
			if t.rests(t.Users[sockets.User{Port: p.Port, Addr: a}]) {
				k := siteAddr{t.Site, a}
				w := m.usersAt[k]
				w.set(hour)
				m.usersAt[k] = w
			}
		}
	}
}

// netOf: the network that a machine is in, as far as an address says: its /24, of IPv6
// its /64.
func netOf(a netip.Addr) netip.Prefix {
	n := 24
	if a.Is6() {
		n = 64
	}
	p, _ := a.Prefix(n)
	return p
}

func addrsOf(list []string) (out []netip.Addr) {
	for _, s := range list {
		if a, err := netip.ParseAddr(s); err == nil {
			if ip := net.IP(a.AsSlice()); ip.IsGlobalUnicast() {
				out = append(out, a.Unmap())
			}
		}
	}
	return out
}

func hourOf(t time.Time) int64 { return t.Unix() / 3600 }
