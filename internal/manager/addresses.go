package manager

// The manager's addresses, as its nodes know them.
//
// A node is started with one address of its manager. When that address changes, a node
// that knows no other has lost it: at another site after the head office got another
// internet line, in the house after the manager moved to another network. So every node
// is told all of them with the answers to its polls, the manager's own (its name, where a
// person gave it one, and its IP) and its public one, and again when one changes. It goes
// on at another when the one it uses is silent, and moves to the changed one as soon as
// that answers (cmd/hcimig/mgraddr.go). Who answers must hold the manager's key: a node
// takes no address from anybody else.
//
// A change that a person makes in hcimig is told first and made then (tell). What is left
// are the nodes that did not hear of it: an older program, a machine that was off, an
// address that DHCP changed. The page names them (movedView, ownLost), and a new VM on a
// platform that hcimig operates is restarted from an image with the present address
// (lostVMTick).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// Addresses are the manager's, each "https://host:port", without its key: a node has that
// from its install command and holds every address to it.
type Addresses struct {
	Own    string `json:"own"`              // by its name, where it has one, else by its IP
	IP     string `json:"ip,omitempty"`     // by its IP, where Own is a name
	Public string `json:"public,omitempty"` // as other sites reach it
}

// AddrChange: an address of the manager was another one before (WANSettings.Moved,
// Manager.OwnMoved).
type AddrChange struct {
	Was string    `json:"was"` // host:port, or the IP
	At  time.Time `json:"at"`
	// Last: when the last machine had called at the one of before (OwnMoved only).
	Last time.Time `json:"last,omitempty"`
}

// ownSet is what a person set in Settings about the manager's own address.
type ownSet struct {
	Name string `json:"name,omitempty"` // machines call it by this name
	Card string `json:"card,omitempty"` // MAC of the card whose IP they call ("": the first that has one)
}

// ownWord: how nodes are to call this manager, as a person set it.
func (m *Manager) ownWord() ownSet {
	w, _ := m.ownSaid.Load().(ownSet)
	return w
}

// setOwn takes over Options.Own after it was read or changed. m.mu held.
func (m *Manager) setOwn() {
	w := ownSet{}
	if m.Options.Own != nil {
		w = *m.Options.Own
	}
	m.ownSaid.Store(w)
}

// named is the name (or address) that a person gave this manager, in Settings or with
// --advertise; "" when it is called by the IP that it has.
func (m *Manager) named() string {
	switch w := m.ownWord(); {
	case w.Name != "":
		return w.Name
	case w.Card != "" || m.cfg.Advertise == "auto":
		return ""
	}
	return m.cfg.Advertise
}

func isName(s string) bool { return s != "" && net.ParseIP(s) == nil }

// liveIP is the IP of this machine that nodes call, "" when it has none.
func (m *Manager) liveIP() string { return m.pickIP(m.ownAddrs()) }

// ownLive: liveAddrs as they were at the time at.
type ownLive struct {
	mu    sync.Mutex
	at    time.Time
	addrs []addrView
}

// ownAddrs is liveAddrs for what every poll of every machine asks, twice and with m.mu
// held: the system is asked once a second. Its answer takes 0.2 ms with two network cards,
// and longer with more: with 10,000 programs that poll it kept the manager's lock for a
// fifth of the time.
func (m *Manager) ownAddrs() []addrView {
	l := &m.live
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.at.IsZero() || time.Since(l.at) >= time.Second {
		l.addrs, l.at = askAddrs(), time.Now()
	}
	return l.addrs
}

var askAddrs = liveAddrs // tests count it

func (m *Manager) pickIP(live []addrView) string {
	first, card := "", m.ownWord().Card
	for _, a := range live {
		ip := net.ParseIP(strings.SplitN(a.Addr, "/", 2)[0])
		if ip == nil || !ip.IsGlobalUnicast() {
			continue
		}
		if card != "" && strings.EqualFold(a.MAC, card) {
			return ip.String()
		}
		if first == "" {
			first = ip.String()
		}
	}
	return first
}

// ownURL: this manager at host, "" for "".
func (m *Manager) ownURL(host string) string {
	if host == "" {
		return ""
	}
	return fmt.Sprintf("https://%s:%d", host, m.cfg.HTTPPort)
}

// ipURL is the second way in the house for a machine that is told a name (an image, a
// script): the manager by its IP, with its key; "" when it is told the IP already.
func (m *Manager) ipURL() string {
	ip := m.liveIP()
	if ip == "" || !isName(m.named()) {
		return ""
	}
	return m.ownURL(ip) + "#sha256=" + m.fp
}

// localURL is this manager for a program on its own machine: it needs no name for it.
func (m *Manager) localURL() string {
	ip := m.liveIP()
	if ip == "" {
		ip = "127.0.0.1"
	}
	return m.ownURL(ip) + "#sha256=" + m.fp
}

// addresses the nodes are told now. Own is "" while the manager has none. m.mu held.
func (m *Manager) addresses() (a Addresses) {
	ip, name := m.ownNext, m.named()
	if ip == "" || !time.Now().Before(m.ownNextTo) {
		ip = m.liveIP()
	}
	if a.Own = m.ownURL(ip); isName(name) {
		a.Own, a.IP = m.ownURL(name), a.Own
	} else if name != "" {
		a.Own = m.ownURL(name) // a fixed address
	}
	if m.publicReady() {
		a.Public = m.publicBase()
	}
	return a
}

// addrNews is what a node is told with the answer to its poll: nil when it knows (said),
// or is an older program that does not listen. m.mu not held.
func (m *Manager) addrNews(said *Addresses) *Addresses {
	if said == nil {
		return nil
	}
	m.mu.Lock()
	a := m.addresses()
	m.mu.Unlock()
	if a.Own == "" || *said == a {
		return nil
	}
	return &a
}

// addrSaid keeps what the node n knows of the addresses (nil: it goes by the one of its
// install command for ever). m.mu held.
func (m *Manager) addrSaid(n *Node, said *Addresses) {
	if (said == nil) != (n.Addrs == nil) || said != nil && *said != *n.Addrs {
		n.Addrs = said
		m.save()
	}
}

// cameAt notes at which address of its own a node reached this manager: its relay is there
// too (relayFor). An address that this machine does not have (a forward, a container's
// host) says nothing about the relay's port. A new VM that waits for a sender at the
// relay is told when that is somewhere else now. m.mu held.
func (m *Manager) cameAt(n *Node, at string) {
	was, first := m.relayFor(n), n.calls == ""
	n.calls, n.cameTo = at, ""
	host, _, err := net.SplitHostPort(at)
	if err != nil {
		host = at
	}
	for _, a := range liveAddrs() {
		if ip := strings.SplitN(a.Addr, "/", 2)[0]; ip == host {
			n.cameTo = ip
		}
	}
	if j := m.Jobs[n.JobID]; !first && n.Kind == "receiver" && j != nil && j.Receiver == n.ID && j.busy == "" && j.State != "done" && m.relayFor(n) != was {
		m.serve(j, n)
	}
}

// calledAt notes through which door a node polls, and at which address. One that goes over
// from one to the other belongs to that side from then on (relayFor, siteKey).
func (m *Manager) calledAt(id, secret string, r *http.Request) {
	public, at := pubConnOf(r) != nil, ""
	if public {
		at = strings.ToLower(r.Host)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || !m.secretOK(n, secret) {
		return
	}
	if !public && n.calls != r.Host {
		m.cameAt(n, r.Host)
	}
	if n.WAN == public && n.Calls == at {
		return
	}
	n.Calls = at
	if n.WAN != public {
		n.WAN, n.Remote = public, r.RemoteAddr
		f := trace.F{"node_id": n.ID, "kind": n.Kind, "address": at}
		if public {
			m.tr.Event(trace.Info, "wan.node", fmt.Sprintf("%s %q now talks to the manager through its public address", n.Kind, n.Name), f)
		} else {
			m.tr.Event(trace.Info, "wan.node", fmt.Sprintf("%s %q talks to the manager at its own address again", n.Kind, n.Name), f)
		}
	}
	m.save()
}

// tellMost: how long a change of an address waits for the nodes to hear of it.
var tellMost = 3 * time.Second

// tell says the addresses as they are set now to every node that reports, and waits until
// they know them, at most tellMost. told of of those that listen. m.mu not held.
func (m *Manager) tell() (told, of int) {
	m.mu.Lock()
	want := m.addresses()
	for _, n := range m.Nodes {
		if n.Addrs != nil && *n.Addrs != want && n.online() {
			// Its poll ends at once, and the answer carries them (hPoll).
			select {
			case n.wake <- struct{}{}:
			default:
			}
		}
	}
	m.mu.Unlock()
	for end := time.Now().Add(tellMost); ; time.Sleep(50 * time.Millisecond) {
		told, of = 0, 0
		m.mu.Lock()
		for _, n := range m.Nodes {
			if n.Addrs == nil || !n.online() {
				continue
			}
			if of++; *n.Addrs == want {
				told++
			}
		}
		m.mu.Unlock()
		if told == of || !time.Now().Before(end) {
			return told, of
		}
	}
}

// setOwnNext: the address that this machine is about to get ("": it has the one that it
// has). For so long nodes are told that one.
func (m *Manager) setOwnNext(ip string, d time.Duration) {
	m.live.mu.Lock()
	m.live.at = time.Time{} // the address may be another one from now on
	m.live.mu.Unlock()
	m.mu.Lock()
	m.ownNext, m.ownNextTo = ip, time.Now().Add(d)
	m.mu.Unlock()
}

// NextFile names an address that this machine is about to get. Its own screen
// (hcimig-menu) has it written before it sets the address, so that the nodes hear of it
// while the old one still works; it is gone when they did.
func NextFile(dataDir string) string { return filepath.Join(dataDir, "next-address") }

// nextFromFile does what NextFile asks.
func (m *Manager) nextFromFile() {
	f := NextFile(m.cfg.DataDir)
	b, err := os.ReadFile(f)
	if err != nil {
		return
	}
	defer os.Remove(f)
	if ip := net.ParseIP(strings.TrimSpace(string(b))); ip != nil && ip.String() != m.liveIP() {
		m.tellNext(ip.String(), 2*time.Minute)
	}
}

// tellNext tells the nodes the address that this machine is about to get.
func (m *Manager) tellNext(ip string, d time.Duration) {
	m.setOwnNext(ip, d)
	told, of := m.tell()
	m.tr.Event(trace.Info, "network", fmt.Sprintf("this manager gets the address %s: %d of %d machines that report and can be told know it", ip, told, of),
		trace.F{"address": ip, "told": told, "of": of})
}

// nextOwn is the address that nodes will have to call after the change in of this machine's
// network; "" when it stays, or is not known before (DHCP). live: the addresses it has.
func (m *Manager) nextOwn(in NetSettings, live []addrView) string {
	now, ip := m.pickIP(live), strings.SplitN(in.IP, "/", 2)[0]
	for _, a := range live {
		if in.Net == "static" && a.NIC == in.NIC && strings.HasPrefix(a.Addr, now+"/") && ip != now {
			return ip
		}
	}
	return ""
}

// ownTick notes that this machine's own IP is another one than before, whoever changed it:
// a person here or on its screen, DHCP, a start in another network. m.mu held.
func (m *Manager) ownTick() {
	if !m.netst.mu.TryLock() {
		return // it is being changed right now, by commands that may run for long
	}
	trying := m.netst.pending != nil // it may go back
	m.netst.mu.Unlock()
	if !trying {
		m.ownSeen(liveAddrs())
	}
}

// seenKept: how old the machines' last signs on the disk may get.
const seenKept = 10 * time.Minute

// seenTick keeps the last sign of the machines on the disk recent while nothing else
// changes. After a power cut that is what this manager starts with: the page showed a
// machine as silent for hours that had been heard to the end, and ownLost counted machines
// that had been silent long before (the lab, 2026-12-26). m.mu held.
func (m *Manager) seenTick() {
	m.sv.mu.Lock()
	last := m.sv.last
	m.sv.mu.Unlock()
	if time.Since(last) < seenKept {
		return
	}
	for _, n := range m.Nodes {
		if n.LastSeen.After(last) {
			m.save()
			return
		}
	}
}

func (m *Manager) ownSeen(live []addrView) {
	ip := m.pickIP(live)
	if ip == "" {
		return
	}
	first := !m.ownLooked
	m.ownLooked = true
	if ip == m.OwnIP {
		return
	}
	for _, a := range live {
		if strings.HasPrefix(a.Addr, m.OwnIP+"/") {
			return // it still has that one: whoever calls it there is heard
		}
	}
	was := m.OwnIP
	m.OwnIP = ip
	if was != "" {
		c := &AddrChange{Was: was, At: m.now().UTC()}
		if first {
			// It changed while this manager was off. Who has called since came by the new
			// one, and says nothing of when the others were last heard: that is as old as
			// what was saved.
			c.At = m.upSince.UTC()
		}
		for _, n := range m.Nodes {
			if !n.WAN && n.LastSeen.After(c.Last) && n.LastSeen.Before(c.At) {
				c.Last = n.LastSeen
			}
		}
		m.OwnMoved = c
		m.tr.Event(trace.Warn, "network", fmt.Sprintf("this manager's address was %s and is %s now: machines that know no other one than %s cannot find it any more", was, ip, was), trace.F{"was": was, "now": ip})
	}
	m.save()
}

// movedAfter: the address at which a machine of this site, or of another one (wan), called at
// t is not this manager's any more. Its question may wait here for half a minute yet, and what
// is answered then reaches nobody: counted as a word of it, no machine was missed, and its
// new VM was not started again (the lab, 2026-12-26). m.mu held.
func (m *Manager) movedAfter(t time.Time, wan bool) bool {
	c := m.OwnMoved
	if wan {
		c = m.WAN.Moved
	}
	return c != nil && c.At.After(t)
}

// addrLostFor: how long before the change a machine may have called last to count as one
// that the change cut off. One that had been silent for longer has a reason of its own.
const addrLostFor = 10 * time.Minute

// ownLost: the node n reported until this manager's own IP changed, and has not since.
// m.mu held.
func (m *Manager) ownLost(n *Node) bool {
	c := m.OwnMoved
	return c != nil && n != nil && !n.WAN && n.LastSeen.Before(c.At) && c.Last.Sub(n.LastSeen) < addrLostFor
}

// publicLost: the node n of another site has not called since the public address changed,
// and does not know the present one. m.mu held.
func (m *Manager) publicLost(n *Node) bool {
	c := m.WAN.Moved
	return c != nil && n != nil && n.WAN && m.publicReady() && n.LastSeen.Before(c.At) && (n.Addrs == nil || n.Addrs.Public != m.publicBase()) && !sameHostPort(n.Calls, m.WAN.PublicAddress)
}

// ownSystem: the new VM of j starts from its own disk now, or may: the boot image, which
// called this manager, is gone from it, and people may work on it, also while its cutover
// still waits for a person. m.mu held.
func ownSystem(j *Job) bool { return j.VM != nil && (j.VM.OwnDisk || startUnknown(j)) }

// lostVMTick restarts a new VM that calls this manager at an address of before, from an
// image that holds the present ones: on a platform that hcimig operates nobody has to go
// there. One a round, each once for a change. The next copy compares its disks once.
// m.mu held.
func (m *Manager) lostVMTick() {
	for _, j := range m.Jobs {
		rcv := m.Nodes[j.Receiver]
		if rcv == nil || j.VM == nil || ownSystem(j) || j.busy != "" || rcv.online() || time.Since(rcv.LastSeen) < lostVMAfter {
			continue
		}
		c := m.OwnMoved
		if m.publicLost(rcv) {
			c = m.WAN.Moved
		} else if !m.ownLost(rcv) {
			continue
		}
		if !j.movedFor.IsZero() && !j.movedFor.Before(c.At) || !map[string]bool{"provisioned": true, "ready": true, "synced": true, "failed": true}[j.State] {
			continue
		}
		if !m.restarts(j) {
			continue
		}
		j.movedFor = c.At
		id, why := j.ID, fmt.Sprintf("it is silent since this manager's address %s changed, and its image holds that one", c.Was)
		go func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if j := m.Jobs[id]; j != nil {
				if err := m.reimage(j, why); err != nil {
					j.logStep(trace.Warn, "provision.reimage", trace.PhFail, "the new VM cannot find this manager any more, and could not be restarted by itself: "+err.Error(), nil)
				}
			}
		}()
		return
	}
}

// restarts: hcimig can start the new VM of j again from another image by itself. m.mu held.
func (m *Manager) restarts(j *Job) bool {
	drv, err := m.driverFor(j)
	_, can := drv.(dest.Reimager)
	return err == nil && can
}

// lostVMAfter: a new VM asks at the other addresses it knows after a minute of silence.
var lostVMAfter = 5 * time.Minute

// sitesOut: machines of three other sites or more fell silent within sitesTogether, and
// none reports. Then the reason is hardly at each of them but at this end: the internet
// line, its public address, the firewall. They have one cause for all of them.
type sitesOut struct {
	sites map[string]bool // siteKey
	back  time.Time       // the first that reported again; the others may follow for sitesFollow
}

const (
	sitesTogether = 5 * time.Minute
	sitesFollow   = 10 * time.Minute
	sitesLeast    = 3
)

// sitesTick finds out whether all other sites are silent together. m.mu held.
func (m *Manager) sitesTick() {
	now, last, any := time.Now(), time.Time{}, false
	for _, n := range m.Nodes {
		if n.WAN {
			any = any || n.online()
			if n.LastSeen.After(last) {
				last = n.LastSeen
			}
		}
	}
	if o := m.sites; o != nil {
		if any && o.back.IsZero() {
			o.back = now
		} else if !any {
			o.back = time.Time{}
		}
		if !o.back.IsZero() && now.Sub(o.back) > sitesFollow {
			m.sites = nil
		}
		return
	}
	if last.IsZero() || now.Sub(last) < 2*time.Minute || now.Sub(m.upSince) < 3*time.Minute {
		return
	}
	s := map[string]bool{}
	for _, n := range m.Nodes {
		if n.WAN && last.Sub(n.LastSeen) < sitesTogether {
			s[siteKey(n)] = true
		}
	}
	if len(s) < sitesLeast {
		return
	}
	m.sites = &sitesOut{sites: s}
	m.tr.Event(trace.Warn, "wan.silent", fmt.Sprintf("%d other sites fell silent together: look at this end first, the internet line, its public address (%s) and the firewall rule", len(s), m.WAN.PublicAddress),
		trace.F{"sites": len(s), "public_address": m.WAN.PublicAddress})
}

// awayCause is the common cause of machines that are silent for a reason at this end, ""
// when there is none for n. m.mu held.
func (m *Manager) awayCause(n *Node) string {
	switch o := m.sites; {
	case o != nil && o.sites[siteKey(n)]:
		return fmt.Sprintf("sites-offline:%d", len(o.sites))
	case m.ownLost(n):
		return "manager-moved:" + m.OwnMoved.Was
	}
	return ""
}

// NotTold is a machine that knows this manager only at an address of before.
type NotTold struct {
	Name string    `json:"name"`
	Kind string    `json:"kind"`
	Why  string    `json:"why"` // silent | older (its program does not listen; it still calls the old one)
	Do   string    `json:"do"`  // how it finds the manager again: findsBy
	Seen time.Time `json:"last_seen,omitempty"`
}

// findsBy: what brings the node n back that calls an address of before. "install": the
// install command once more on the machine (it stays who it is), "screen": key 3 on the
// screen of a machine that runs the boot image, "itself": hcimig restarts this new VM.
// j: the migration it is the new VM of (or nil). m.mu held.
func (m *Manager) findsBy(n *Node, j *Job) string {
	if n.Kind == "receiver" {
		if j != nil && m.restarts(j) {
			return "itself"
		}
		return "screen"
	}
	if n.Kind == "collector" || n.Machine != nil && n.Machine.BootImage {
		return "screen"
	}
	return "install"
}

// lostView: of the machines that are asked (in), how many know the present address and
// which do not; nil when all do. Not in it: readers (their host, collector or this manager
// starts them), machines whose migration is over and new VMs that start from their own disk.
// m.mu held.
func (m *Manager) lostView(c *AddrChange, in, knows func(*Node) bool) map[string]interface{} {
	open, over := map[string]*Job{}, map[string]bool{}
	for _, j := range m.Jobs {
		for _, id := range []string{j.SourceNode, j.Receiver} {
			if j.State == "done" {
				over[id] = true
			} else {
				open[id] = j
			}
		}
	}
	know, not := 0, []NotTold{}
	for _, n := range m.Nodes {
		j := open[n.ID]
		if n.Via != "" || n.Conn != "" || over[n.ID] && j == nil || n.Kind == "receiver" && j != nil && ownSystem(j) || !in(n) {
			continue
		}
		if knows(n) {
			know++
			continue
		}
		why := "older"
		if n.Addrs != nil || !n.online() {
			why = "silent"
		}
		not = append(not, NotTold{Name: n.Name, Kind: n.Kind, Why: why, Do: m.findsBy(n, j), Seen: n.LastSeen})
	}
	if len(not) == 0 {
		return nil
	}
	sort.Slice(not, func(i, j int) bool { return not[i].Name < not[j].Name })
	return map[string]interface{}{"was": c.Was, "at": c.At, "know": know, "of": know + len(not), "not": not}
}

// movedView: after the public address changed, how many machines at other sites know the
// new one (or came by it), and which do not. nil when there is nothing to do any more, and
// when it never changed. m.mu held.
func (m *Manager) movedView() map[string]interface{} {
	c := m.WAN.Moved
	if c == nil || !m.publicReady() || sameHostPort(c.Was, m.WAN.PublicAddress) {
		return nil
	}
	return m.lostView(c, func(n *Node) bool { return n.WAN }, func(n *Node) bool {
		return sameHostPort(n.Calls, m.WAN.PublicAddress) || n.Addrs != nil && n.Addrs.Public == m.publicBase()
	})
}

// ownMovedView is the same for this manager's own IP. That one is gone: who calls has found
// the present one. m.mu held.
func (m *Manager) ownMovedView() map[string]interface{} {
	c := m.OwnMoved
	if c == nil {
		return nil
	}
	return m.lostView(c, func(n *Node) bool { return !n.WAN && (m.ownLost(n) || !n.LastSeen.Before(c.At)) }, func(n *Node) bool { return !m.ownLost(n) })
}

// aName: what may stand as a manager's name: letters, digits, hyphens and dots, with a
// letter in its last part (an address has none there).
var aName = regexp.MustCompile(`^(?i)([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)*[a-z]([a-z0-9-]*[a-z0-9])?$`)

// ownFrom reads what a person typed as this manager's name: a name, "" for its IP, or the
// IP of one of its cards for that card.
func (m *Manager) ownFrom(s string) (w ownSet, err error) {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	s, _, _ = strings.Cut(s, "/")
	if h, p, e := net.SplitHostPort(s); e == nil {
		if s = h; p != strconv.Itoa(m.cfg.HTTPPort) {
			return w, fmt.Errorf("this manager listens on port %d in its own network, not on %s: give the name alone", m.cfg.HTTPPort, p)
		}
	}
	s = strings.ToLower(strings.TrimSuffix(s, "."))
	live := liveAddrs()
	switch ip := net.ParseIP(s); {
	case s == "":
	case ip != nil:
		var has []string
		for _, a := range live {
			at := strings.SplitN(a.Addr, "/", 2)[0]
			if at == ip.String() {
				return ownSet{Card: a.MAC}, nil
			}
			has = append(has, at)
		}
		return w, fmt.Errorf("%s is not an address of this manager (it has %s). Give a name that leads to it, or nothing: then its own IP is used, also when that changes", s, strings.Join(has, ", "))
	case len(s) > 253 || !aName.MatchString(s):
		return w, fmt.Errorf("%q is not a name that a DNS server can know (hcimig.example.com)", s)
	default:
		w.Name = s
	}
	return w, nil
}

// errNotHere: the name does not lead to this manager, as far as it can see from here.
type errNotHere struct {
	check string   // lookup | elsewhere
	to    []string // where it leads
	msg   string
}

func (e *errNotHere) Error() string { return e.msg }

// leadsHere looks the name up and asks there for this manager, by its key.
func (m *Manager) leadsHere(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), leadsWait)
	defer cancel()
	to, err := lookupHost(ctx, name)
	if err != nil || len(to) == 0 {
		return &errNotHere{"lookup", nil, fmt.Sprintf("the DNS server that this manager asks does not know %s. Enter it there first, for %s, or check the spelling", name, orUnknown(m.liveIP()))}
	}
	d := &net.Dialer{}
	hc := &http.Client{Timeout: leadsWait, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(m.fp),
		DialContext: func(ctx context.Context, network, addr string) (c net.Conn, err error) {
			for _, ip := range to { // one of them may be an IPv6 address that nothing here uses
				if c, err = d.DialContext(ctx, network, net.JoinHostPort(ip, strconv.Itoa(m.cfg.HTTPPort))); err == nil {
					return c, nil
				}
			}
			return nil, err
		}}}
	defer hc.CloseIdleConnections()
	resp, err := hc.Get(m.ownURL(name) + "/api/node/role")
	if err != nil {
		return &errNotHere{"elsewhere", to, fmt.Sprintf("%s leads to %s, and this manager does not answer there. Its own address is %s: correct the entry in your DNS", name, strings.Join(to, ", "), orUnknown(m.liveIP()))}
	}
	resp.Body.Close()
	return nil
}

var (
	leadsWait  = 8 * time.Second
	lookupHost = net.DefaultResolver.LookupHost // tests replace it
)

// addressView: how machines call this manager. m.mu held.
func (m *Manager) addressView() map[string]interface{} {
	w, a := m.ownWord(), m.addresses()
	v := map[string]interface{}{"name": w.Name, "card": w.Card, "ip": m.liveIP(), "port": m.cfg.HTTPPort, "called": strings.TrimPrefix(a.Own, "https://"), "fixed": "", "suggest": ""}
	if w == (ownSet{}) && m.named() != "" {
		v["fixed"] = m.named() // given with --advertise, or in the image
	}
	if mv := m.ownMovedView(); mv != nil {
		v["moved"] = mv
	}
	know, of := 0, 0
	for _, n := range m.Nodes {
		if n.Addrs != nil && n.online() {
			if of++; *n.Addrs == a {
				know++
			}
		}
	}
	v["know"], v["of"] = know, of
	return v
}

// hAddress: GET|POST /api/manager/address.
func (m *Manager) hAddress(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var in struct {
			Name   *string `json:"name"`   // "": by its IP
			Anyway bool    `json:"anyway"` // also when it does not lead here as seen from here
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		if in.Name == nil {
			fail(w, 400, errors.New(`name: the name by which machines call this manager, or "" for its IP`))
			return
		}
		set, err := m.ownFrom(*in.Name)
		if err != nil {
			fail(w, 400, err)
			return
		}
		if set.Name != "" && !in.Anyway {
			if err := m.leadsHere(set.Name); err != nil {
				out := map[string]interface{}{"error": err.Error()}
				if e, ok := err.(*errNotHere); ok {
					out["check"], out["leads_to"], out["ip"] = e.check, nonNil(e.to), m.liveIP()
				}
				writeJSON(w, 409, out)
				return
			}
		}
		m.mu.Lock()
		was := m.advertise()
		m.Options.Own = &set
		if set == (ownSet{}) {
			m.Options.Own = nil
		}
		m.setOwn()
		m.save()
		now := m.advertise()
		m.mu.Unlock()
		told, of := m.tell()
		m.audit(r, "manager.address", now, trace.F{"was": was, "name": set.Name, "card": set.Card, "anyway": in.Anyway})
		m.tr.Event(trace.Info, "network", fmt.Sprintf("machines call this manager at %s from now on (before: %s): %d of %d that report and can be told know it", now, was, told, of), trace.F{"now": now, "was": was, "told": told, "of": of})
	default:
		wrongMethod(w, "GET or POST")
		return
	}
	m.ccMu.Lock()
	names := []string{}
	if m.console != nil {
		names = m.console.names
	}
	m.ccMu.Unlock()
	m.mu.Lock()
	v := m.addressView()
	m.mu.Unlock()
	for _, s := range names { // the one of your own certificate is a good guess
		if aName.MatchString(s) && strings.Contains(s, ".") {
			v["suggest"] = strings.ToLower(s)
			break
		}
	}
	writeJSON(w, 200, v)
}

// sameHostPort: a and b ("host:port", the port may be left out for 443) are one address.
func sameHostPort(a, b string) bool {
	full := func(s string) string {
		if _, _, err := net.SplitHostPort(s); err != nil && s != "" {
			s = net.JoinHostPort(strings.Trim(s, "[]"), "443")
		}
		return strings.ToLower(s)
	}
	return a != "" && full(a) == full(b)
}
