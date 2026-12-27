package sockets

import (
	"errors"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

// User is another machine that has a connection to a port which this one serves. Port 0
// stands for all those that the system hands out by itself: a service there has another
// one after each start.
type User struct {
	Port int
	Addr netip.Addr
}

// MarshalText: "1433 192.0.2.7", so that a map of them can be kept as JSON.
func (u User) MarshalText() ([]byte, error) {
	return []byte(strconv.Itoa(u.Port) + " " + u.Addr.String()), nil
}

func (u *User) UnmarshalText(b []byte) (err error) {
	port, addr, ok := strings.Cut(string(b), " ")
	if !ok {
		return errors.New("not a port and an address")
	}
	if u.Port, err = strconv.Atoi(port); err == nil {
		u.Addr, err = netip.ParseAddr(addr)
	}
	return err
}

// Talks is with whom a machine was connected for a while: addresses and ports, nothing
// of what was said, and no names of people.
type Talks struct {
	// AgoS: how many seconds ago the hour began for which it stands; of a new VM's
	// system it is what came since its last word.
	AgoS  int64       `json:"ago_s,omitempty"`
	Users []PortUsers `json:"users,omitempty"`
	Calls []Called    `json:"calls,omitempty"`
}

// PortUsers are the machines that were connected to one port (0: see User), those that
// were there most often first. Steady: the first so many of them were there nearly all
// the time.
type PortUsers struct {
	Port   int          `json:"port"`
	From   []netip.Addr `json:"from"`
	Steady int          `json:"steady,omitempty"`
}

// Called is a machine to which this one opened a connection, and the program that did.
type Called struct {
	To netip.AddrPort `json:"to"`
	By string         `json:"by,omitempty"`
	// Silent: nobody there has answered.
	Silent bool `json:"silent,omitempty"`
}

// Tally adds up, over many readings of the system's tables, with whom it is connected.
// One reading shows only who is there at that moment, and who has just gone.
type Tally struct {
	reads int
	users map[User]*seen
	calls map[netip.AddrPort]*seen
	names map[uint64]string // the program that holds a connection, by its owner
}

type seen struct {
	n    int    // in so many readings
	by   string // of a call: the program
	up   bool   // of a call: there was an answer
	said bool   // it was passed on (Talks)
}

// tallyMost: of so many users, and calls, a Tally keeps count. Of more it keeps those
// that were there most often: a public web server has another crowd every minute, and
// the few that are always there are the ones that matter.
const tallyMost = 8000

// Read adds one reading.
func (t *Tally) Read() {
	from, to := HandOut(false)
	t.add(openTCP(), from, to, ownAddrs(), Conns, programs)
}

// openTCP: the TCP ports that this machine serves.
func openTCP() map[int]bool {
	open := map[int]bool{}
	for _, p := range Ports() {
		if !p.UDP {
			open[p.Port] = true
		}
	}
	return open
}

func ownAddrs() map[netip.Addr]bool {
	own := map[netip.Addr]bool{}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			own[p.Addr().Unmap()] = true
		}
	}
	return own
}

func (t *Tally) add(open map[int]bool, from, to int, own map[netip.Addr]bool, conns func(func(Conn)), programs func(map[uint64]bool) map[uint64]string) {
	if t.users == nil {
		t.users, t.calls = map[User]*seen{}, map[netip.AddrPort]*seen{}
	}
	t.reads++
	users, calls := map[User]bool{}, map[netip.AddrPort]seen{}
	owner, names, unknown := map[netip.AddrPort]uint64{}, map[uint64]string{}, map[uint64]bool{}
	conns(func(c Conn) {
		far := c.Far.Addr()
		if own[far] || far.IsLinkLocalUnicast() { // (that one has a second address, which says who it is)
			return
		}
		if port := int(c.Own.Port()); open[port] {
			if port >= from && port <= to {
				port = 0
			}
			users[User{port, far}] = true
			return
		}
		s := calls[c.Far]
		s.up = s.up || c.State != Trying
		calls[c.Far] = s
		if c.Owner == 0 {
			return
		}
		owner[c.Far] = c.Owner
		if n, ok := t.names[c.Owner]; ok {
			names[c.Owner] = n
		} else {
			unknown[c.Owner] = true
		}
	})
	if len(unknown) > 0 {
		for o, n := range programs(unknown) {
			names[o] = n
			delete(unknown, o)
		}
		for o := range unknown {
			names[o] = "" // it is over already: not asked for again
		}
	}
	t.names = names
	for u := range users {
		if t.users[u] == nil {
			t.users[u] = &seen{}
		}
		t.users[u].n++
	}
	for to, s := range calls {
		by := names[owner[to]]
		if strings.HasPrefix(by, "hcimig") {
			continue
		}
		c := t.calls[to]
		if c == nil {
			c = &seen{}
			t.calls[to] = c
		}
		if c.n++; c.by == "" {
			c.by = by
		}
		if s.up && !c.up {
			c.up, c.said = true, false
		} else if !c.up {
			c.said = false // it is still trying: said again
		}
	}
	fewer(t.users)
	fewer(t.calls)
}

// fewer leaves the ones that were there most often.
func fewer[K comparable](m map[K]*seen) {
	if len(m) <= tallyMost+tallyMost/4 {
		return
	}
	for _, k := range often(m, func(*seen) bool { return true })[tallyMost:] {
		delete(m, k)
	}
}

// often: those that count, the ones seen most often first.
func often[K comparable](m map[K]*seen, counts func(*seen) bool) (keys []K) {
	for k, s := range m {
		if counts(s) {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(a, b int) bool { return m[keys[a]].n > m[keys[b]].n })
	return keys
}

// Talks puts what was not passed on yet into words, so many users and calls at most and
// the most frequent first (nil: nothing is new). more: there is more than that. taken:
// call it once they have arrived.
func (t *Tally) Talks(users, calls int) (w *Talks, more bool, taken func()) {
	fresh := func(s *seen) bool { return !s.said }
	us, cs := often(t.users, fresh), often(t.calls, fresh)
	if len(us)+len(cs) == 0 {
		return nil, false, func() {}
	}
	if len(us) > users {
		us, more = us[:users], true
	}
	if len(cs) > calls {
		cs, more = cs[:calls], true
	}
	w = &Talks{}
	at := map[int]int{}
	for _, u := range us {
		i, ok := at[u.Port]
		if !ok {
			i = len(w.Users)
			at[u.Port] = i
			w.Users = append(w.Users, PortUsers{Port: u.Port})
		}
		p := &w.Users[i]
		if p.From = append(p.From, u.Addr); 10*t.users[u].n >= 9*t.reads {
			p.Steady++
		}
	}
	for _, c := range cs {
		w.Calls = append(w.Calls, Called{To: c, By: t.calls[c].by, Silent: !t.calls[c].up})
	}
	return w, more, func() {
		for _, u := range us {
			if s := t.users[u]; s != nil {
				s.said = true
			}
		}
		for i, c := range cs {
			if s := t.calls[c]; s != nil && s.up != w.Calls[i].Silent {
				s.said = true
			}
		}
	}
}

// Fresh begins a new sum. What is known of the programs stays.
func (t *Tally) Fresh() { t.reads, t.users, t.calls = 0, nil, nil }
