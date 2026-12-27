package main

// A new VM finds its way to the manager by itself.
//
// The boot image asks DHCP on every network card. Where the destination names a network for
// the copies, two things can still be missing:
//   - an address: that network has no DHCP. The image then names the addresses that new VMs
//     may take there (net_range, net_gw), and this VM takes one that nobody has;
//   - the right way out: the network of its system gave it an address and a router too, and
//     only the other card leads to the manager. With two routers alike Linux takes sometimes
//     the one and sometimes the other: the manager answers now and then.
//
// The first is looked at only while the manager answers nowhere, the second also once it has
// answered: it says which card is there for the copy. Nothing is done where a person set this
// machine's network. What is found is written for systemd-networkd, as the console menu does
// it (net-files): it outlives a lease that ends and a link that goes down.

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/source"
)

const (
	wayDHCP  = 20 * time.Second // DHCP may take so long before an address is taken
	wayAgain = time.Minute      // between two looks
	wayMark  = "# hcimig role\n"
	// wayNone begins a line on why this machine has no address yet. Its screen shows the
	// rest (hcimig-menu), until one was taken.
	wayNone = "role: waiting for an address: "
	// The console menu knows a fixed address by this name.
	wayFixed = "10-hcimig-static.network"
	wayOut   = "10-hcimig-way.network"
)

// wayCard is a network card of this machine with the IPv4 addresses it has.
type wayCard struct {
	addrlook.Card
	Addrs []*net.IPNet
}

type way struct {
	rng  *addrlook.Range // nil: new VMs take no address by themselves
	gw   net.IP
	urls []string // the manager's; one alone once it has answered there

	dir     string // of systemd-networkd's settings
	say     func(string)
	cards   func() []wayCard
	out     func() []string // the cards that lead out: more than one where they do alike
	arp     addrlook.Listener
	answers func(url, card string) error // the manager answers there, over this card
	apply   func(card string)            // the settings are read anew
	now     func() time.Time
	sleep   func(time.Duration)

	began, next time.Time
	met         bool // the manager has answered
	try         int
	said        string
}

func newWay(c bootConfig, urls []string, say func(string)) *way {
	w := &way{urls: urls, dir: "/run/systemd/network", say: say, cards: wayCards, out: source.WaysOut, answers: managerOver, now: time.Now, sleep: time.Sleep, began: time.Now()}
	w.arp, _ = addrlook.System().(addrlook.Listener)
	if r, err := addrlook.ParseRange(c.NetRange); err == nil {
		w.rng, w.gw = &r, net.ParseIP(c.NetGW).To4()
	}
	w.apply = func(card string) {
		exec.Command("networkctl", "reload").Run()
		exec.Command("networkctl", "reconfigure", card).Run()
	}
	return w
}

func wayCards() []wayCard {
	cs, _ := addrlook.System().Cards()
	out := make([]wayCard, len(cs))
	for i, c := range cs {
		out[i].Card = c
		ifi, err := net.InterfaceByName(c.Name)
		if err != nil {
			continue
		}
		as, _ := ifi.Addrs()
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
				out[i].Addrs = append(out[i].Addrs, n)
			}
		}
	}
	return out
}

// look is called whenever the manager answered nowhere. true: this machine reaches other
// networks now than before, so the manager is worth asking again at once.
func (w *way) look() bool {
	now := w.now()
	if w.arp == nil || now.Sub(w.began) < wayDHCP || now.Before(w.next) || w.byHand() {
		return false
	}
	w.next = now.Add(wayAgain)
	cards := w.cards()
	return w.take(cards) || w.choose(cards)
}

// byHand: there are network settings that this program did not write.
func (w *way) byHand() bool {
	l, _ := filepath.Glob(filepath.Join(w.dir, "10-hcimig-*"))
	for _, f := range l {
		if b, _ := os.ReadFile(f); !bytes.HasPrefix(b, []byte(wayMark)) {
			return true
		}
	}
	return false
}

// take gives this machine an address of the range, on the card that is on its network.
func (w *way) take(cards []wayCard) bool {
	var bare []wayCard // connected, and without an address
	for _, c := range cards {
		if c.Down == "" && len(c.Addrs) == 0 {
			bare = append(bare, c)
		}
		for _, a := range c.Addrs {
			if w.rng != nil && w.rng.InNet(a.IP) {
				return false
			}
		}
	}
	if w.rng == nil || len(bare) == 0 {
		return false
	}
	return w.takeFor(w.onNet(bare))
}

// takeFor is take for this card.
func (w *way) takeFor(c wayCard) bool {
	if w.said == "" {
		w.tell(fmt.Sprintf(wayNone+"looking for a free one of %s, because the network card %s got none from DHCP", w.rng, c.Name))
	}
	for tries := 0; tries < 3; tries++ {
		ip, err := addrlook.Take(w.arp, c.Card, *w.rng, w.try, w.gw)
		if errors.Is(err, addrlook.ErrNoneFree) && w.met {
			w.tell(fmt.Sprintf("role: other machines have every address of %s: this one goes on over another network card", w.rng))
			return false
		} else if errors.Is(err, addrlook.ErrNoneFree) {
			w.tell(fmt.Sprintf(wayNone+"other machines have every address of %s. This one takes the next that is free. For more new VMs at once, give the destination in hcimig more addresses", w.rng))
			return false
		} else if err != nil {
			w.tell(fmt.Sprintf(wayNone+"none of %s could be taken: %v", w.rng, err))
			return false
		}
		addr := &net.IPNet{IP: ip, Mask: net.CIDRMask(w.rng.Bits, 32)}
		w.write(wayFixed, c, addr)
		// Whoever took it at the same moment has it by now as well.
		if held, _, err := w.arp.Listen(c.Card, []net.IP{ip}, addrlook.Tries, addrlook.Wait); err == nil && held[ip.String()] == nil {
			w.tell(fmt.Sprintf("role: took the address %s for the network card %s, which got none from DHCP", addr, c.Name))
			return true
		}
		os.Remove(filepath.Join(w.dir, wayFixed))
		w.apply(c.Name)
		w.try++
	}
	return false
}

// onNet is the one of these cards that is on the network of the range: its router answers
// there, or the manager itself. Where neither does on any: the last, which is where the
// platform puts the card for the copies.
func (w *way) onNet(cards []wayCard) wayCard {
	var ask []net.IP
	if w.gw != nil {
		ask = append(ask, w.gw)
	}
	for _, ip := range w.managers() {
		if w.rng.InNet(ip) {
			ask = append(ask, ip)
		}
	}
	last := len(cards) - 1
	for i := last; len(ask) > 0 && i >= 0; i-- {
		if held, _, err := w.arp.Listen(cards[i].Card, ask, addrlook.Tries, addrlook.Wait); err == nil && len(held) > 0 {
			return cards[i]
		}
	}
	return cards[last]
}

// managers: the manager's addresses that are IPv4 addresses, not names.
func (w *way) managers() (out []net.IP) {
	for _, s := range w.urls {
		if u, err := url.Parse(s); err == nil {
			if ip := net.ParseIP(u.Hostname()).To4(); ip != nil {
				out = append(out, ip)
			}
		}
	}
	return out
}

// choose has everything go out over the card on which the manager answers, where more than
// one has an address.
func (w *way) choose(cards []wayCard) bool {
	with := connected(cards)
	for i := len(with) - 1; len(with) > 1 && i >= 0; i-- {
		if w.hears(with[i].Name) {
			if !w.sure() { // else it had been away, and answers again
				w.over(with[i])
			}
			return true
		}
	}
	return false
}

// settle is called once the manager has answered at url. mac is the card that this new VM has
// for the copy alone, "" for none: what it sends goes out there. Without one it is the card
// that leads to the manager, where another leads out in the same way.
func (w *way) settle(url, mac string) {
	if w.arp == nil || w.byHand() {
		return
	}
	w.met, w.urls = true, []string{url}
	c, ok := w.withAddress(mac)
	with := connected(w.cards())
	if len(with) < 2 {
		return
	}
	if ok && w.hears(c.Name) {
		w.over(c)
	} else if len(w.out()) > 1 {
		w.choose(with)
	}
}

// withAddress is the card with this MAC address once it has an IP address: DHCP takes a
// while, and where there is none the card gets one of the range. false: there is no such
// card, or it gets none.
func (w *way) withAddress(mac string) (wayCard, bool) {
	for taken := false; ; {
		var c *wayCard
		for _, x := range w.cards() {
			if x := x; strings.EqualFold(x.MAC.String(), mac) {
				c = &x
			}
		}
		switch {
		case c == nil:
			return wayCard{}, false
		case len(connected([]wayCard{*c})) > 0:
			return *c, true
		case w.now().Sub(w.began) < wayDHCP:
			w.sleep(time.Second)
		case taken || w.rng == nil || c.Down != "" || !w.takeFor(*c):
			return *c, false
		default:
			taken = true
		}
	}
}

// connected: those of the cards that have a link and an address.
func connected(cards []wayCard) (out []wayCard) {
	for _, c := range cards {
		if c.Down == "" && len(c.Addrs) > 0 {
			out = append(out, c)
		}
	}
	return out
}

// hears: the manager answers over this card, "" for the way this machine goes by itself.
func (w *way) hears(card string) bool {
	for _, u := range w.urls {
		if w.answers(u, card) == nil {
			return true
		}
	}
	return false
}

// sure: the way this machine goes by itself leads to the manager, whichever Linux takes.
func (w *way) sure() bool {
	out := w.out()
	if len(out) < 2 {
		return w.hears("")
	}
	for _, card := range out {
		if !w.hears(card) {
			return false
		}
	}
	return true
}

// over has everything go out over the card c. An address that was taken for it stays.
func (w *way) over(c wayCard) {
	name, fixed := wayOut, (*net.IPNet)(nil)
	if b, err := os.ReadFile(filepath.Join(w.dir, wayFixed)); err == nil && bytes.Contains(b, []byte(c.MAC.String())) {
		name, fixed = wayFixed, c.Addrs[0]
	}
	if w.write(name, c, fixed) {
		w.tell("role: this machine reaches the manager over the network card " + c.Name)
	}
}

// write sets the card c for good and waits until it has its address: addr, or nil for the
// one that DHCP gives. The manager has a route of its own over it: the other card's network
// may have the same addresses as the manager's. false: it was set so already.
func (w *way) write(name string, c wayCard, addr *net.IPNet) bool {
	var b strings.Builder
	on, by := c.Addrs, "_dhcp4"
	fmt.Fprintf(&b, "%s[Match]\nMACAddress=%s\n[Network]\nLinkLocalAddressing=ipv6\n", wayMark, c.MAC)
	if addr != nil {
		on, by = []*net.IPNet{addr}, ""
		fmt.Fprintf(&b, "Address=%s\n", addr)
		if w.gw != nil {
			by = w.gw.String()
			fmt.Fprintf(&b, "Gateway=%s\n", by)
		}
	} else {
		b.WriteString("DHCP=yes\n[DHCPv4]\nClientIdentifier=mac\nRouteMetric=100\n")
	}
	for _, ip := range w.managers() {
		here := false
		for _, a := range on {
			here = here || a.Contains(ip)
		}
		if here {
			fmt.Fprintf(&b, "[Route]\nDestination=%s/32\nScope=link\n", ip)
		} else if by != "" {
			fmt.Fprintf(&b, "[Route]\nDestination=%s/32\nGateway=%s\n", ip, by)
		}
	}
	f := filepath.Join(w.dir, name)
	if had, _ := os.ReadFile(f); string(had) == b.String() {
		return false
	}
	if err := os.WriteFile(f, []byte(b.String()), 0o644); err != nil {
		w.tell("role: the network card " + c.Name + " could not be set: " + err.Error())
		return false
	}
	w.apply(c.Name)
	for i := 0; i < 20; i++ {
		w.sleep(500 * time.Millisecond)
		for _, n := range w.cards() {
			if n.Name == c.Name && len(n.Addrs) > 0 && (addr == nil || n.Addrs[0].IP.Equal(addr.IP)) {
				return true
			}
		}
	}
	return true
}

// tell says a thing once.
func (w *way) tell(s string) {
	if s != w.said {
		w.say(s)
		w.said = s
	}
}
