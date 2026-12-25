package addrlook

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

// Item is one address to look for.
type Item struct {
	IP string
	// Card: the position of the source's network card that held the
	// address, counted from 0 in the order the source reported its cards;
	// -1 when that is not known (the address was read from the copied
	// system's own settings).
	Card int
}

// Found is what the look found for one address.
type Found struct {
	Item
	MAC   string // the MAC address that answered; "" when nobody did
	Iface string // the card of this machine it answered on
	// NotLooked: why this address could not be looked for ("" when it was).
	NotLooked string
}

// Verdicts of a look, as the RESULT line carries them.
const (
	Clear    = "clear"     // every address was looked for and nobody answered
	Answered = "answered"  // at least one address answered
	NotKnown = "not-known" // the look could not be made (why follows)
	None     = "none"      // no IPv4 address of the source is known
)

// Result is a whole look.
type Result struct {
	Verdict string
	Found   []Found
	Why     string // for NotKnown
}

// Card is one wired network card of this machine.
type Card struct {
	Name string
	MAC  net.HardwareAddr
	// Down: why nothing can be asked through it ("" when it can).
	Down string
}

// Prober asks on real cards. Cards lists this machine's wired cards in the
// order of their place in the machine (the order hcimig pairs the source's
// cards with: finalize.sh, local_macs); Ask sends the probe for every
// address on one card and returns who answered within the time.
type Prober interface {
	Cards() ([]Card, error)
	Ask(c Card, ips []net.IP, tries int, wait time.Duration) (map[string]net.HardwareAddr, error)
}

// How often an address is asked for on a card and how long answers are
// waited for after the first question (a machine on the same network
// answers within milliseconds; three questions cover a lost frame). The
// whole look takes about Wait, whatever the number of addresses and cards.
var (
	Tries = 3
	Wait  = 1500 * time.Millisecond
)

// usable reports whether ip is an address another machine could hold on a
// network: IPv4, not loopback, not link-local (169.254/16), not
// unspecified, multicast or the broadcast address.
func usable(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	return !ip4.IsLoopback() && !ip4.IsLinkLocalUnicast() && !ip4.IsUnspecified() && !ip4.IsMulticast() && !ip4.Equal(net.IPv4bcast)
}

// ResultAddrs is the prefix of the line in which the guest adaptation
// names the IPv4 addresses it found in the copied system's own network
// settings (finalize.sh, block guestaddrs): "RESULT addrs=192.0.2.10 192.0.2.11".
const ResultAddrs = "RESULT addrs="

// ResultLeases is the prefix of the line in which it names the addresses the
// source had from DHCP, and how the DHCP server will know the new VM there
// (finalize.sh, nic_leases): "RESULT dhcp-addrs=192.0.2.12=card 192.0.2.13=id".
const ResultLeases = "RESULT dhcp-addrs="

// The words of that line.
const (
	LeaseCard = "card" // by its card's MAC address: it gets another address
	LeaseSame = "same" // by an identifier copied with the system: the same address
	LeaseID   = "id"   // by one that is partly copied: it can be the same address
)

// LeaseOf is what the adaptation (log) said of ip in that line, "" for nothing.
func LeaseOf(log, ip string) (word string) {
	for _, l := range strings.Split(log, "\n") {
		if i := strings.Index(l, ResultLeases); i >= 0 {
			word = ""
			for _, f := range strings.Fields(l[i+len(ResultLeases):]) {
				if strings.HasPrefix(f, ip+"=") {
					word = f[len(ip)+1:]
				}
			}
		}
	}
	return word
}

// ItemsOf lists the addresses to look for: every IPv4 address the source
// reported on its cards (a machine with hcimig on it: what it holds now,
// fixed or leased). Only when it reported none (a VM read through its
// platform) the addresses the adaptation found in the copied system's
// settings (log) are taken instead: those settings also keep what a card
// the machine no longer has once held, and such an address may rightly be
// another machine's today, so they are not added to a list that is
// already complete. A machine started from the hcimig image reports the
// address the image holds, not its own: those in the copied system's settings
// come first then, and the image's after them (with the same MAC address the
// new VM may get it from DHCP). One address is listed once.
func ItemsOf(m *inventory.Machine, log string) []Item {
	var out []Item
	seen := map[string]int{}
	add := func(s string, card int) {
		if i := strings.IndexByte(s, '/'); i >= 0 {
			s = s[:i]
		}
		ip := net.ParseIP(strings.TrimSpace(s))
		if !usable(ip) {
			return
		}
		k := ip.To4().String()
		if i, ok := seen[k]; ok {
			if out[i].Card < 0 && card >= 0 {
				out[i].Card = card
			}
			return
		}
		seen[k] = len(out)
		out = append(out, Item{IP: k, Card: card})
	}
	reported := func() {
		if m != nil {
			for i, n := range m.NICs {
				for _, a := range n.Addrs {
					add(a, i)
				}
			}
		}
	}
	if m == nil || !m.BootImage {
		reported()
	}
	if len(out) > 0 {
		return out
	}
	for _, l := range strings.Split(log, "\n") {
		if i := strings.Index(l, ResultAddrs); i >= 0 {
			for _, a := range strings.Fields(l[i+len(ResultAddrs):]) {
				add(a, -1)
			}
		}
	}
	reported()
	return out
}

// FormatItems writes items as "192.0.2.10#0 192.0.2.11" (#N: the source's
// card), ParseItems reads it: the form in which a manager names the
// addresses of a repeated look.
func FormatItems(items []Item) string {
	var b []string
	for _, it := range items {
		s := it.IP
		if it.Card >= 0 {
			s += "#" + strconv.Itoa(it.Card)
		}
		b = append(b, s)
	}
	return strings.Join(b, " ")
}

// ParseItems reads what FormatItems wrote; a word that is not a usable
// IPv4 address is left out.
func ParseItems(s string) []Item {
	var out []Item
	for _, f := range strings.Fields(s) {
		it := Item{Card: -1}
		if i := strings.IndexByte(f, '#'); i >= 0 {
			if n, err := strconv.Atoi(f[i+1:]); err == nil && n >= 0 && n < 4096 {
				it.Card = n
			}
			f = f[:i]
		}
		ip := net.ParseIP(f)
		if !usable(ip) {
			continue
		}
		it.IP = ip.To4().String()
		out = append(out, it)
	}
	return out
}

// Look asks for every item on this machine's cards. An address whose
// source card is known is asked for on the card in the same position, when
// this machine has as many cards as the source (srcCards) so that the
// positions correspond; otherwise on every card. own are this machine's
// own addresses: one of them is not asked for (the answer would be
// nobody's, and the address is in use here by the boot image itself).
func Look(p Prober, items []Item, srcCards int, own []net.IP) Result {
	if len(items) == 0 {
		return Result{Verdict: None}
	}
	if p == nil {
		return Result{Verdict: NotKnown, Why: "this boot image cannot ask on its network cards"}
	}
	cards, err := p.Cards()
	if err != nil {
		return Result{Verdict: NotKnown, Why: "the network cards of the new VM could not be listed: " + err.Error()}
	}
	if len(cards) == 0 {
		return Result{Verdict: NotKnown, Why: "the new VM has no network card"}
	}
	res := Result{Found: make([]Found, len(items))}
	// Which addresses go to which card.
	ask := make([][]int, len(cards))
	for i, it := range items {
		res.Found[i].Item = it
		mine := false
		for _, o := range own {
			if o4 := o.To4(); o4 != nil && o4.String() == it.IP {
				mine = true
			}
		}
		if mine {
			res.Found[i].NotLooked = "the boot image itself uses this address on the new VM"
			continue
		}
		if it.Card >= 0 && srcCards == len(cards) && it.Card < len(cards) {
			ask[it.Card] = append(ask[it.Card], i)
			continue
		}
		for c := range cards {
			ask[c] = append(ask[c], i)
		}
	}
	type got struct {
		ans map[string]net.HardwareAddr
		err string
	}
	gots := make([]got, len(cards))
	var wg sync.WaitGroup
	for c := range cards {
		if len(ask[c]) == 0 {
			continue
		}
		if cards[c].Down != "" {
			gots[c].err = cards[c].Down
			continue
		}
		var ips []net.IP
		for _, i := range ask[c] {
			ips = append(ips, net.ParseIP(items[i].IP))
		}
		wg.Add(1)
		go func(c int, ips []net.IP) {
			defer wg.Done()
			a, err := p.Ask(cards[c], ips, Tries, Wait)
			gots[c].ans = a
			if err != nil {
				gots[c].err = err.Error()
			}
		}(c, ips)
	}
	wg.Wait()
	asked := make([]int, len(items))
	for c := range cards {
		for _, i := range ask[c] {
			f := &res.Found[i]
			if mac, ok := gots[c].ans[items[i].IP]; ok && f.MAC == "" {
				f.MAC, f.Iface = mac.String(), cards[c].Name
			}
			if gots[c].err != "" {
				if f.NotLooked == "" {
					f.NotLooked = cards[c].Name + ": " + gots[c].err
				}
				continue
			}
			asked[i]++
		}
	}
	answered, notLooked := 0, 0
	why := ""
	for i := range res.Found {
		f := &res.Found[i]
		switch {
		case f.MAC != "":
			answered++
			f.NotLooked = ""
		case f.NotLooked != "":
			// Not asked at all, or a card it belonged on could not ask:
			// "nobody answered" cannot be said of this address.
			notLooked++
			why = f.IP + ": " + f.NotLooked
		case asked[i] == 0:
			f.NotLooked = "no card to ask on"
			notLooked++
			why = f.IP + ": " + f.NotLooked
		}
	}
	switch {
	case answered > 0:
		res.Verdict = Answered
	case notLooked > 0:
		res.Verdict, res.Why = NotKnown, why
	default:
		res.Verdict = Clear
	}
	return res
}

// ResultKey is the prefix of the line a look leaves in the adaptation's
// log, which the manager reads:
//
//	RESULT addr-probe=clear 192.0.2.10#0=- 192.0.2.11=-
//	RESULT addr-probe=answered 192.0.2.10#0=00:50:56:aa:bb:01@eth0 192.0.2.11=-
//	RESULT addr-probe=not-known 192.0.2.10=? (192.0.2.10: eth1: the card has no link)
//	RESULT addr-probe=none
//
// One word per address: "-" nobody answered, "?" not looked for, else the
// MAC address that answered and the card of the new VM it answered on.
const ResultKey = "RESULT addr-probe="

// String is the text after ResultKey.
func (r Result) String() string {
	b := []string{r.Verdict}
	for _, f := range r.Found {
		s := FormatItems([]Item{f.Item}) + "="
		switch {
		case f.MAC != "":
			s += f.MAC + "@" + f.Iface
		case f.NotLooked != "":
			s += "?"
		default:
			s += "-"
		}
		b = append(b, s)
	}
	if r.Verdict == NotKnown && r.Why != "" {
		b = append(b, "("+strings.Join(strings.Fields(r.Why), " ")+")")
	}
	return strings.Join(b, " ")
}

// ParseResult reads the text after ResultKey. ok is false for a text that
// is not one (an image that knows no look writes no such line).
func ParseResult(s string) (r Result, ok bool) {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, " ("); i >= 0 && strings.HasSuffix(s, ")") {
		r.Why = s[i+2 : len(s)-1]
		s = s[:i]
	}
	fs := strings.Fields(s)
	if len(fs) == 0 {
		return Result{}, false
	}
	switch fs[0] {
	case Clear, Answered, NotKnown, None:
		r.Verdict = fs[0]
	default:
		return Result{}, false
	}
	for _, w := range fs[1:] {
		i := strings.IndexByte(w, '=')
		if i < 0 {
			continue
		}
		its := ParseItems(w[:i])
		if len(its) != 1 {
			continue
		}
		f := Found{Item: its[0]}
		switch v := w[i+1:]; v {
		case "-":
		case "?":
			f.NotLooked = "not looked for"
		default:
			mac, iface := v, ""
			if k := strings.IndexByte(v, '@'); k >= 0 {
				mac, iface = v[:k], v[k+1:]
			}
			hw, err := net.ParseMAC(mac)
			if err != nil || len(hw) != 6 {
				continue
			}
			f.MAC, f.Iface = hw.String(), cleanWord(iface)
		}
		r.Found = append(r.Found, f)
	}
	return r, true
}

// LastResult finds the last look's line in an adaptation log.
func LastResult(log string) (Result, bool) {
	var r Result
	ok := false
	for _, l := range strings.Split(log, "\n") {
		if i := strings.Index(l, ResultKey); i >= 0 {
			if p, pok := ParseResult(l[i+len(ResultKey):]); pok {
				r, ok = p, true
			}
		}
	}
	return r, ok
}

// cleanWord keeps what an interface name may hold.
func cleanWord(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' {
			b.WriteRune(c)
		}
	}
	if b.Len() > 32 {
		return b.String()[:32]
	}
	return b.String()
}

// Lines are the look's lines for the adaptation's log, the people's first
// and the RESULT line last.
func (r Result) Lines() []string {
	var out []string
	switch r.Verdict {
	case None:
		out = append(out, "address look: no IPv4 address of the source is known (it reported none, and none is fixed in the copied system's settings): nothing to look for")
	case NotKnown:
		out = append(out, "address look: it could not be seen whether the source's address answers on the new VM's network: "+orWord(r.Why, "no reason given"))
	}
	var free []string
	for _, f := range r.Found {
		switch {
		case f.MAC != "":
			out = append(out, fmt.Sprintf("address look: %s ANSWERS on the new VM's network (card %s) from the MAC address %s: a machine holds this address there", f.IP, f.Iface, f.MAC))
		case f.NotLooked != "":
			out = append(out, fmt.Sprintf("address look: %s was not looked for (%s)", f.IP, f.NotLooked))
		default:
			free = append(free, f.IP)
		}
	}
	if len(free) > 0 {
		sort.Strings(free)
		out = append(out, "address look: nobody answered for "+strings.Join(free, ", ")+" on the new VM's network")
	}
	return append(out, ResultKey+r.String())
}

func orWord(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}
