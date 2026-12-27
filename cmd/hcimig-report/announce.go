package main

import (
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"time"
)

// announce: the new system tells its network which IPv4 addresses it has.
//
// After a cutover each address is on another card, with another MAC address.
// A router remembers for every address the card that had it (one maker's
// routers for four hours) and goes on sending there. For the first address
// this is put right at once: the system asks for its gateway with it. With
// its other addresses it never speaks first, and of the programs that set
// addresses some announce them and some do not (ifupdown and
// systemd-networkd do not). A web server with twelve addresses then answers
// from outside on one of them.
//
// Usage: hcimig-report announce
//
// Every address is asked for first, as RFC 5227 has it. Another machine that
// answers keeps it: the source that is still on the network, or the load
// balancer that sends to this system (which then holds the address for
// itself only). An address that nobody else has is announced, and the
// routers of its network are asked for their own address with it: one that
// ignores an unasked announcement still learns from a question to itself.
// Each address is announced when it appears, half a minute later and at the
// end, five minutes after the first one. Addresses that a hosting panel sets
// some time after the start are seen when they come. A system that starts
// with its cards disconnected waits for the network for a day at most.
// Nothing is changed in this system.
//
// IPv6 is left out: there a router asks a neighbour it has not heard of for
// half a minute again, so an old entry ends by itself.
const (
	annFor    = 5 * time.Minute
	annAgain  = 30 * time.Second
	annStep   = 2 * time.Second
	annListen = 500 * time.Millisecond
	// annPace: one frame in this time. Some switches close a port that sends
	// more than 15 ARP frames a second.
	annPace  = 100 * time.Millisecond
	annBatch = 8
)

// heldAddr is one IPv4 address of this system on one of its cards.
type heldAddr struct {
	card    string
	index   int
	mac     net.HardwareAddr
	ip      net.IP
	routers []net.IP // those of its own network
}

func (h heldAddr) key() string { return h.card + " " + h.ip.String() }

// wire is one card: what is sent on it, and the ARP that comes in there.
type wire interface {
	send(frame []byte) error
	hear(d time.Duration) []byte // nil when nothing came within d
	close()
}

type annState struct {
	due  time.Time
	said int
	foe  string // the MAC address that answered for it
}

type announcer struct {
	held  func() []heldAddr
	own   func() map[string]bool // the MAC addresses of this system's cards
	open  func(index int) (wire, error)
	now   func() time.Time
	sleep func(time.Duration)
	out   io.Writer
	known map[string]*annState
}

// The system's part (announce_linux.go); nil elsewhere.
var (
	annHeld func() []heldAddr
	annOpen func(index int) (wire, error)
)

func announceMain(out io.Writer) int {
	if annHeld == nil {
		return notSent // Windows announces by itself
	}
	a := &announcer{held: annHeld, own: ownMACs, open: annOpen, now: time.Now, sleep: time.Sleep, out: out}
	a.run()
	return sent
}

func ownMACs() map[string]bool {
	m := map[string]bool{}
	cards, _ := net.Interfaces()
	for _, c := range cards {
		m[c.HardwareAddr.String()] = true
	}
	return m
}

func (a *announcer) logf(format string, v ...interface{}) {
	fmt.Fprintf(a.out, "%s hcimig: network: %s\n", a.now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, v...))
}

func (a *announcer) run() {
	a.known = map[string]*annState{}
	begun := a.now()
	var first time.Time
	for {
		now, held := a.now(), a.held()
		if first.IsZero() && len(held) > 0 {
			first = now
		}
		if first.IsZero() && now.Sub(begun) >= laterFor {
			return
		}
		last := !first.IsZero() && now.Sub(first) >= annFor
		cards := map[int][]heldAddr{}
		var order []int
		for _, h := range held {
			s := a.known[h.key()]
			if s == nil {
				s = &annState{due: now}
				a.known[h.key()] = s
			}
			if last || s.said < 2 && !now.Before(s.due) {
				if cards[h.index] == nil {
					order = append(order, h.index)
				}
				cards[h.index] = append(cards[h.index], h)
			}
		}
		sort.Ints(order)
		var told []string
		for _, i := range order {
			told = append(told, a.tell(cards[i])...)
		}
		if len(told) > 0 {
			a.logf("the routers are told that this system has %s", someOf(told, 12))
		}
		if last {
			return
		}
		if first.IsZero() && now.Sub(begun) >= annFor {
			a.sleep(laterStep)
		} else {
			a.sleep(annStep)
		}
	}
}

// tell looks for the addresses of one card and announces those that nobody
// else has. It returns the ones announced for the first time.
func (a *announcer) tell(as []heldAddr) (told []string) {
	for _, h := range as {
		a.known[h.key()].due = a.now().Add(annAgain)
	}
	w, err := a.open(as[0].index)
	if err != nil {
		if s := a.known[as[0].key()]; s.foe == "" {
			s.foe = "-"
			a.logf("nothing can be sent on %s: %s", as[0].card, oneLine(err.Error()))
		}
		return nil
	}
	defer w.close()
	own := a.own()
	for len(as) > 0 {
		n := annBatch
		if n > len(as) {
			n = len(as)
		}
		some := as[:n]
		as = as[n:]
		taken := a.taken(w, some, own)
		for _, h := range some {
			s := a.known[h.key()]
			s.due = a.now().Add(annAgain)
			if mac := taken[h.ip.String()]; mac != "" {
				if s.foe != mac {
					s.foe = mac
					a.logf("%s is not announced: another machine on this network answers for it (%s)", h.ip, mac)
				}
				continue
			}
			err := w.send(arpFrame(h.mac, h.ip, h.ip))
			a.sleep(annPace)
			for _, r := range h.routers {
				w.send(arpFrame(h.mac, h.ip, r))
				a.sleep(annPace)
			}
			if err != nil {
				continue
			}
			if s.said++; s.said == 1 {
				told = append(told, h.ip.String())
			}
		}
	}
	return told
}

// taken asks twice who has the addresses and returns the MAC address of
// every other machine that answers for one.
func (a *announcer) taken(w wire, as []heldAddr, own map[string]bool) map[string]string {
	got := map[string]string{}
	hear := func(d time.Duration) {
		for end := a.now().Add(d); a.now().Before(end); {
			if ip, mac := arpSender(w.hear(end.Sub(a.now()))); mac != "" && !own[mac] {
				got[ip] = mac
			}
		}
	}
	for n := 0; n < 2; n++ {
		for _, h := range as {
			w.send(arpFrame(h.mac, nil, h.ip))
			hear(annPace)
		}
	}
	hear(annListen)
	return got
}

// arpFrame asks, as a broadcast from src, who has target. sender is the
// address the question comes from: nil for a look that changes no neighbour
// table, target itself for an announcement.
func arpFrame(src net.HardwareAddr, sender, target net.IP) []byte {
	f := make([]byte, 60)
	copy(f, "\xff\xff\xff\xff\xff\xff")
	copy(f[6:12], src)
	copy(f[12:], "\x08\x06\x00\x01\x08\x00\x06\x04\x00\x01") // ARP, Ethernet, IPv4, a question
	copy(f[22:28], src)
	copy(f[28:32], sender.To4())
	copy(f[38:42], target.To4())
	return f
}

// arpSender is who speaks in an ARP frame: the address it says it has, and
// its MAC address. "" for anything else, and for a look.
func arpSender(f []byte) (ip, mac string) {
	if len(f) < 42 || string(f[12:20]) != "\x08\x06\x00\x01\x08\x00\x06\x04" {
		return "", ""
	}
	if a := net.IP(f[28:32]); !a.IsUnspecified() {
		return a.String(), net.HardwareAddr(f[22:28]).String()
	}
	return "", ""
}

// routersOf: the routers that share a network with ip on its card.
func routersOf(ip net.IP, nets []*net.IPNet, routers []net.IP) (out []net.IP) {
	for _, r := range routers {
		if r.Equal(ip) {
			continue
		}
		for _, n := range nets {
			if n.Contains(ip) && n.Contains(r) {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

func someOf(s []string, most int) string {
	if len(s) > most {
		return fmt.Sprintf("%s and %d more", strings.Join(s[:most], ", "), len(s)-most)
	}
	return strings.Join(s, ", ")
}
