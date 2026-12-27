package manager

// Another address on the new VM.
//
// A server that moves into another network (a shop's server into the head
// office, a site into a data centre) needs another address there. A person gives
// it per card: on the machine's page, in the list of machines, with ctl. The
// adaptation of the final copy writes it into the copied system (finalize.sh,
// blocks linuxaddrs and winnet), and whatever looks at the new VM afterwards
// looks there. Where it could not be written the cutover goes on, and a person is
// told what to set on the console.
//
// That one is needed is said only when it is known. A new VM that reports in says
// which network each of its cards is on. Where the source's address is not in that
// network, its boot image is asked to look there for the source and for the
// source's router. When nobody answers, the two networks are not one
// (Job.OtherNet). It is a hint. Nothing waits for it, and "as on the source" is an
// answer as well: for a card that gets its final network at the cutover.
//
// The cards of a VM that goes to a subnet of an SCP tenant have their address in
// the target (CardTarget.IP), because SCP gives it to the card; it is written into
// the system the same way.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// KnowsNewAddress: a boot image whose adaptation writes a chosen address into the
// copied system. An older one would leave a Linux as it is and say that the
// platform's tools set the address.
const KnowsNewAddress = "new-address"

// CardNet is the network that a card of a machine on the boot image is on.
type CardNet struct {
	MAC  string `json:"mac"`
	Addr string `json:"addr"`         // "198.51.100.77/25"
	GW   string `json:"gw,omitempty"` // the router it was told
}

// CardAddress is what a person chose for a card of the new VM. Without an address:
// as on the source.
type CardAddress struct {
	Address string   `json:"address,omitempty"` // "198.51.100.20/25"
	Gateway string   `json:"gateway,omitempty"` // "": the router of that network, where the new VM knows it
	DNS     []string `json:"dns,omitempty"`     // none: the source's stay
	// TakenBy: the MAC address of a machine that answered there when it was looked.
	TakenBy string `json:"taken_by,omitempty"`
}

// OtherNet is a card of the new VM that is on another network than the source's.
type OtherNet struct {
	Card    int      `json:"card"`    // of the new VM, from 1
	Addrs   []string `json:"addrs"`   // what the source has there
	Network string   `json:"network"` // the new VM's: "198.51.100.0/25"
	Router  string   `json:"router,omitempty"`
	// MayAsk: nobody said whether the source has Addrs from DHCP. Then the new VM
	// gets one of its network by itself.
	MayAsk bool `json:"may_ask_dhcp,omitempty"`
}

// netLook is a look at the new VM's network that its boot image was asked for:
// for the source and its router, and for the addresses that were chosen.
type netLook struct {
	id    string
	at    time.Time
	cards []OtherNet       // each is one if nobody answered at asked
	asked map[int][]string // by card: who has to be silent
}

// newCards: how many cards the new VM of j has. m.mu held.
func (m *Manager) newCards(j *Job) int {
	if j.Spec != nil && len(j.Spec.NICs) > 0 {
		return len(j.Spec.NICs)
	}
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil {
		if n := len(jobMachine(j, src.Machine).NICs); n > 0 {
			return n
		}
	}
	return 1
}

// needsAddress: a card of the new VM is on another network than the source's, and
// nobody has said yet what it gets. m.mu held.
func (j *Job) needsAddress() bool {
	return len(j.OtherNet) > 0 && j.NewAddrs == nil && j.State != "done"
}

// inTenant: card i of the new VM goes to a subnet of an SCP tenant, which gives it
// an address. m.mu held.
func (j *Job) inTenant(i int) bool {
	return j.Target != nil && i < len(j.Target.Cards) && strings.HasPrefix(j.Target.Cards[i].Network, "vpc:")
}

// ownNet: the network card i of the new VM is on now, as its boot image says. nil:
// not known, or not the one it will be on (SCP moves it at the hand-over). m.mu held.
func (m *Manager) ownNet(j *Job, i int) *CardNet {
	n := m.Nodes[j.Receiver]
	if n == nil || j.VM == nil || i >= len(j.VM.MACs) || j.Target != nil && j.Target.Pool != "" && i < len(j.Target.Cards) && j.Target.Cards[i].Network != "" {
		return nil
	}
	for k := range n.Nets {
		if normMAC(n.Nets[k].MAC) == normMAC(j.VM.MACs[i]) {
			return &n.Nets[k]
		}
	}
	return nil
}

// subnet: "198.51.100.77/25" as its network, "198.51.100.0/25"; "" for none.
func subnet(addr string) string {
	_, n, err := net.ParseCIDR(addr)
	if err != nil {
		return ""
	}
	return n.String()
}

// inNet: ip is an address of the network cidr.
func inNet(ip, cidr string) bool {
	_, n, err := net.ParseCIDR(cidr)
	a := net.ParseIP(ip)
	return err == nil && a != nil && n.Contains(a)
}

// cleanAddress checks what was given for a card. nets: the networks it may lie in,
// as far as they are known, for an address without the length of its network.
func cleanAddress(c CardAddress, nets ...string) (CardAddress, error) {
	a, gw := strings.TrimSpace(c.Address), strings.TrimSpace(c.Gateway)
	if a == "" {
		if gw != "" || len(c.DNS) > 0 {
			return c, errors.New("give the new address as well: without one the card keeps what the source has")
		}
		return CardAddress{}, nil
	}
	text, length, given := strings.Cut(a, "/")
	ip := net.ParseIP(strings.TrimSpace(text)).To4()
	if ip == nil || !ip.IsGlobalUnicast() {
		return c, fmt.Errorf("%q is not an IPv4 address that a machine can have", text)
	}
	bits := 0
	if given {
		bits = netLength(strings.TrimSpace(length))
		if bits == 0 {
			return c, fmt.Errorf("%q: the length of the network is a number from 1 to 30, or a mask such as 255.255.255.0", a)
		}
	}
	for _, n := range nets {
		if _, sub, err := net.ParseCIDR(n); err == nil && bits == 0 && sub.Contains(ip) {
			bits, _ = sub.Mask.Size()
		}
	}
	if bits == 0 {
		return c, fmt.Errorf("give %s with the length of its network, for example %s/24", ip, ip)
	}
	sub := &net.IPNet{IP: ip.Mask(net.CIDRMask(bits, 32)), Mask: net.CIDRMask(bits, 32)}
	if atEdge(sub, ip) {
		return c, fmt.Errorf("%s is the first or the last address of the network %s, which no machine can have", ip, sub)
	}
	out := CardAddress{Address: fmt.Sprintf("%s/%d", ip, bits)}
	if gw != "" {
		g := net.ParseIP(gw).To4()
		switch {
		case g == nil:
			return c, fmt.Errorf("the gateway %q is not an IPv4 address", gw)
		case !sub.Contains(g) || atEdge(sub, g):
			return c, fmt.Errorf("the gateway %s is not in the network %s of the new address", g, sub)
		case g.Equal(ip):
			return c, fmt.Errorf("%s is given as the new address and as its gateway", g)
		}
		out.Gateway = g.String()
	}
	for _, d := range c.DNS {
		s := net.ParseIP(strings.TrimSpace(d)).To4()
		if s == nil {
			return c, fmt.Errorf("the DNS server %q is not an IPv4 address", d)
		}
		if !contains(out.DNS, s.String()) {
			out.DNS = append(out.DNS, s.String())
		}
	}
	return out, nil
}

// netLength: "24" or "255.255.255.0" as a number of bits; 0 for anything else.
func netLength(s string) int {
	if m := net.ParseIP(s).To4(); m != nil {
		n, all := net.IPMask(m).Size()
		if all == 0 || n > 30 {
			return 0
		}
		return n
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 30 {
		return 0
	}
	return n
}

// atEdge: ip is the first or the last address of n: the network's own, and the one
// that means everybody.
func atEdge(n *net.IPNet, ip net.IP) bool {
	first, last := true, true
	for i, b := range ip.To4() {
		first = first && b == n.IP.To4()[i]
		last = last && b == n.IP.To4()[i]|^n.Mask[i]
	}
	return first || last
}

// CardChoice is one card in POST /api/jobs/{id}/addresses.
type CardChoice struct {
	Card int `json:"card"` // of the new VM, from 1
	CardAddress
}

// SetAddresses sets the addresses of cards of job id's new VM; the cards that are
// not named stay as they were. a: the account asking (nil: admin). What it needs
// of SCP is read without the lock, as in SetTarget.
func (m *Manager) SetAddresses(id string, given []CardChoice, a *Account) (*Job, error) {
	for i := 0; ; i++ {
		m.mu.Lock()
		j := m.Jobs[id]
		err := errNoSuchJob
		if j != nil && (a == nil || m.seesJob(a, j)) {
			err = m.givenFor(a, m.setAddresses(j, given))
		}
		m.mu.Unlock()
		var ns *needSCP
		if i < 3 && errors.As(err, &ns) {
			if ferr := m.scpFetch(ns); ferr != nil {
				return nil, fmt.Errorf("reading SCP %s: %v", ns.conn, ferr)
			}
			continue
		}
		return j, err
	}
}

// setAddresses is SetAddresses for one try. m.mu held.
func (m *Manager) setAddresses(j *Job, given []CardChoice) error {
	next, t, err := m.checkAddresses(j, given)
	if err != nil {
		return err
	}
	j.NewAddrs, j.Target, j.OtherNet, j.netLook = next, t, nil, nil
	if h := j.SourceHold; h != nil && h.Chosen != nil {
		if h.Later = cardSettings(next) != *h.Chosen; h.Later {
			h.Looking, h.LookAt, j.addrClear = "", nil, false // the look was for the ones before
		}
	}
	if rcv := m.Nodes[j.Receiver]; rcv != nil {
		rcv.netsSeen = false // the chosen ones are looked for
	}
	j.logStep(trace.Info, "job.addresses", trace.PhOK, "the addresses of the new VM were set: "+m.addressWords(j), trace.F{"new_addrs": next})
	m.sayNets(j)
	m.save()
	return nil
}

// checkAddresses: what j has once given is set, and why that cannot be. m.mu held.
func (m *Manager) checkAddresses(j *Job, given []CardChoice) ([]CardAddress, *Target, error) {
	no := func(err error) ([]CardAddress, *Target, error) { return nil, nil, err }
	switch {
	case j.State == "cutover" || j.State == "done" || j.ThenCutover:
		return no(errors.New("the cutover has started or is over: change the address on the new VM itself"))
	case j.busy != "":
		return no(errBusy(j.busy))
	case len(given) == 0:
		return no(errors.New(`give the cards: {"cards": [{"card": 1, "address": "198.51.100.20/25", "gateway": "198.51.100.1"}]}. One without an address keeps the source's`))
	}
	n := m.newCards(j)
	next := make([]CardAddress, n)
	copy(next, j.NewAddrs)
	t := j.Target.clone()
	var subs []cardAddr
	seen := map[int]bool{}
	for _, g := range given {
		i := g.Card - 1
		switch {
		case i < 0 || i >= n:
			return no(fmt.Errorf("card %d: the new VM has %d network card(s), counted from 1", g.Card, n))
		case seen[i]:
			return no(fmt.Errorf("card %d is given twice", g.Card))
		}
		seen[i] = true
		c, err := CardAddress{}, error(nil)
		if j.inTenant(i) {
			if subs == nil {
				if m.scpc.place(t.SCP, t.Tenant, t.Pool) == nil {
					return no(&needSCP{conn: t.SCP, tenant: t.Tenant, pool: t.Pool})
				}
				subs, _ = m.cardAddrList(j)
			}
			if c, err = cleanAddress(g.CardAddress, subs[i].CIDR); err == nil && c.Address != "" {
				switch ip, _, _ := strings.Cut(c.Address, "/"); {
				case !inNet(ip, subs[i].CIDR):
					err = fmt.Errorf("%s is not in the subnet it goes to, %s", ip, orText(subs[i].CIDR, t.Cards[i].Label))
				case c.Gateway != "" && subs[i].GW != "" && c.Gateway != subs[i].GW:
					err = fmt.Errorf("the gateway of the subnet %s is %s", subs[i].CIDR, subs[i].GW)
				default:
					t.Cards[i].IP, c.Address, c.Gateway = ip, "", "" // SCP gives it, with the subnet's length and router
				}
			} else if err == nil {
				t.Cards[i].IP = ""
			}
		} else if own := m.ownNet(j, i); own != nil {
			c, err = cleanAddress(g.CardAddress, own.Addr)
		} else {
			c, err = cleanAddress(g.CardAddress)
		}
		if err != nil {
			return no(fmt.Errorf("card %d: %v", g.Card, err))
		}
		next[i] = c
	}
	for i := range next {
		ip, _, _ := strings.Cut(next[i].Address, "/")
		for k := range next[:i] {
			if ip != "" && strings.HasPrefix(next[k].Address, ip+"/") {
				return no(fmt.Errorf("card %d and card %d have one address, %s", k+1, i+1, ip))
			}
		}
		gets := ip
		if j.inTenant(i) {
			gets = t.Cards[i].IP
		}
		if o := m.sameAddress(j, i, gets); o != nil {
			return no(&givenTwice{card: i + 1, ip: gets, by: o, name: o.Name})
		}
		if ip != "" {
			if asIs, _ := leaveAsIs(j, m.Nodes[j.Receiver]); asIs {
				return no(errors.New("this migration leaves the copied system as it is, so its address cannot be changed: change it on the new machine after the cutover"))
			}
		}
	}
	if h := j.SourceHold; cutoverHeld(j) && (h == nil || h.Chosen == nil) && cardSettings(next) != cardSettings(j.NewAddrs) {
		return no(errors.New("the cutover of this machine waits for a person, and the copied system has its addresses already. Give that cutover up first; then choose the address and cut over again"))
	}
	return next, t, nil
}

// cardSettings: what a cutover sets on the network cards of the new VM, "" for nothing. In a
// tenant's subnet that is done by SCP, after the switch.
func cardSettings(l []CardAddress) string {
	var out []string
	for _, c := range l {
		out = append(out, strings.Join(append([]string{c.Address, c.Gateway}, c.DNS...), " "))
	}
	return strings.TrimRight(strings.Join(out, ";"), "; ")
}

// laterText: why a cutover that waits is not let go on with IP settings that were chosen
// since: the new VM would start with the ones before, and what is missing be said after it.
func laterText(j *Job) string {
	if heldFromCopy(j) {
		return "other IP settings were chosen for the new VM since its system was prepared. Start it from its last copy again: that sets them"
	}
	return "other IP settings were chosen for the new VM since its system was prepared. Cut over again: that sets them"
}

// sameAddress: another machine that is still to be cut over gets ip on the network
// that card i of j's new VM goes to; nil for none. Another customer's network, or
// another destination's, can have the same address. m.mu held.
func (m *Manager) sameAddress(j *Job, i int, ip string) *Job {
	if ip == "" {
		return nil
	}
	to := m.cardGoesTo(j, i)
	for _, o := range m.givenTo(ip) {
		if o == j || o.State == "done" || o.Destination != j.Destination {
			continue
		}
		for k, a := range o.givenIPs() {
			if a == ip && m.cardGoesTo(o, k) == to {
				return o
			}
		}
	}
	return nil
}

// givenIPs: the address that was chosen for each card of j's new VM, "" for none, an SCP
// tenant's among them. m.mu held.
func (j *Job) givenIPs() []string {
	n := len(j.NewAddrs)
	if t := j.Target; t != nil && len(t.Cards) > n {
		n = len(t.Cards)
	}
	ips := make([]string, n)
	for i := range ips {
		ips[i] = chosenIP(j, i)
	}
	return ips
}

// givenTo: the machines whose new VM gets ip, on whatever network. m.mu held.
func (m *Manager) givenTo(ip string) (js []*Job) {
	if m.given != nil {
		return m.given[ip]
	}
	for _, j := range m.Jobs {
		if contains(j.givenIPs(), ip) {
			js = append(js, j)
		}
	}
	return js
}

// keepGiven notes who has which new address, until the function that it returns is
// called: a list can give one to thousands of machines, and all of them were gone through
// for each of its rows. m.mu held all the time, and no address is changed.
func (m *Manager) keepGiven() (done func()) {
	m.given = map[string][]*Job{}
	for _, j := range m.Jobs {
		for _, ip := range j.givenIPs() {
			if ip != "" {
				m.given[ip] = append(m.given[ip], j)
			}
		}
	}
	return func() { m.given = nil }
}

// givenTwice: the machine by gets the address ip as well.
type givenTwice struct {
	card int
	ip   string
	by   *Job
	name string // as it is named to whoever asked (givenFor)
}

func (e *givenTwice) Error() string {
	return fmt.Sprintf("card %d: %s is the new address of %s as well, on the same network", e.card, e.ip, e.name)
}

// givenFor: err, why an address cannot be set, as it is said to a: without the name of a
// machine that this account does not see. m.mu held.
func (m *Manager) givenFor(a *Account, err error) error {
	var e *givenTwice
	if errors.As(err, &e) && a != nil && !m.seesJob(a, e.by) {
		e.name = "another machine"
	}
	return err
}

// cardGoesTo: the network of card i of j's new VM: what it was made with, else its
// target's, else the destination's. m.mu held.
func (m *Manager) cardGoesTo(j *Job, i int) string {
	if t := j.Target; t != nil && t.Pool != "" && i < len(t.Cards) && t.Cards[i].Network != "" {
		// SCP moves it there at the hand-over. Not by its name: two tenants can have
		// networks of one name.
		return t.Cards[i].Network
	}
	if j.Made != nil && i < len(j.Made.Networks) && j.Made.Networks[i] != "" {
		return m.netName(j, j.Made.Networks[i])
	}
	if j.Target != nil && i < len(j.Target.Cards) && j.Target.Cards[i].Network != "" {
		return m.netName(j, j.Target.Cards[i].Network)
	}
	if d := m.Dests[j.Destination]; d != nil {
		return firstOf(d.Params["network_name"], d.Params["network"])
	}
	return ""
}

// chosenIP: the address that was chosen for card i of j's new VM, in its target (an SCP
// tenant's) or by SetAddresses; "" for none. m.mu held.
func chosenIP(j *Job, i int) string {
	if j.Target != nil && i < len(j.Target.Cards) && j.Target.Cards[i].IP != "" {
		return j.Target.Cards[i].IP
	}
	if i < len(j.NewAddrs) {
		return inventory.PlainAddr(j.NewAddrs[i].Address)
	}
	return ""
}

// chosen is what one card of the new VM gets instead of the source's address.
type chosen struct {
	ip, cidr, gw string
	dns          []string
	was          []string // the source's, its own first
	tenant       bool
}

// text: the address with the length of its network, where that is known.
func (c *chosen) text() string {
	if _, l, ok := strings.Cut(c.cidr, "/"); ok {
		return c.ip + "/" + l
	}
	return c.ip
}

// chosenAddrs: per card of the new VM, nil for one that stays as on the source.
// The router and the source's addresses are looked up now: the new VM's network and
// the source may not have been known when the address was given. m.mu held.
func (m *Manager) chosenAddrs(j *Job) []*chosen {
	var out []*chosen
	some := false
	subs, _ := m.cardAddrList(j)
	for i := 0; i < m.newCards(j); i++ {
		var c *chosen
		given := CardAddress{}
		if i < len(j.NewAddrs) {
			given = j.NewAddrs[i]
		}
		if j.inTenant(i) {
			if i < len(subs) && subs[i].IP != "" {
				c = &chosen{ip: subs[i].IP, cidr: subs[i].CIDR, gw: subs[i].GW, tenant: true}
			}
		} else if ip, _, ok := strings.Cut(given.Address, "/"); ok {
			c = &chosen{ip: ip, cidr: subnet(given.Address), gw: given.Gateway}
			if own := m.ownNet(j, i); c.gw == "" && own != nil && own.GW != ip && inNet(own.GW, c.cidr) {
				c.gw = own.GW
			}
		}
		if c != nil {
			some = true
			c.dns = given.DNS
			c.was, _ = m.cardIPs(j, i)
		}
		out = append(out, c)
	}
	if !some {
		return nil
	}
	return out
}

// addrsNow is chosenAddrs for the adaptation. An earlier start from the last copy can have set
// another address in the copied system, and there is no copy after it: that one makes room now, before
// those of the source. It does so for the source's own as well, when that was chosen again. (Windows
// sets its address at its first start: nothing is in the copied system before.) m.mu held.
func (m *Manager) addrsNow(j *Job) []*chosen {
	all := m.chosenAddrs(j)
	if m.windowsThere(j) {
		return all
	}
	for i, told := range j.AddrsTold {
		for len(all) <= i {
			all = append(all, nil)
		}
		c := all[i]
		if c == nil && len(told) > 0 {
			c = m.asOnSource(j, i)
		}
		if c == nil {
			continue
		}
		var was []string
		for _, a := range told {
			if a != c.ip && !contains(c.was, a) {
				was = append(was, a)
			}
		}
		if all[i] != nil || len(was) > 0 {
			c.was = append(was, c.was...)
			all[i] = c
		}
	}
	return all
}

// asOnSource: the fixed address of the source for card i of the new VM as one that was chosen;
// nil where it has none, or a tenant's subnet gives one. m.mu held.
func (m *Manager) asOnSource(j *Job, i int) *chosen {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil || j.inTenant(i) {
		return nil
	}
	nics, own := jobMachine(j, src.Machine).NICs, []string(nil)
	if own, _ = m.cardIPs(j, i); len(own) == 0 || i >= len(nics) || asksDHCP(nics[i]) {
		return nil
	}
	for _, a := range nics[i].Addrs {
		if net := subnet(a); net != "" && inventory.PlainAddr(a) == own[0] {
			c := &chosen{ip: own[0], cidr: net, was: own}
			if inNet(nics[i].Gateway, net) {
				c.gw = nics[i].Gateway
			}
			return c
		}
	}
	return nil
}

// gatewayCards: for each card of the new VM that had no default gateway on the source, the number
// of the card that has it; 0 for the others. all: chosenAddrs. That card stays the only one, also
// where the new network of another card has a gateway, as every subnet of a tenant does: with two of
// them the answers leave by the wrong card. The adaptation finds it in the copied system's own
// settings (finalize.sh: la_way, wn_way); this is what the source said of them. m.mu held.
func (m *Manager) gatewayCards(j *Job, all []*chosen) []int {
	out, way := make([]int, m.newCards(j)), 0
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil || src.Machine.BootImage {
		return out
	}
	subs, _ := m.cardAddrList(j)
	nics := jobMachine(j, src.Machine).NICs
	for i := 0; i < len(nics) && i < len(out) && way == 0; i++ {
		gw := nics[i].Gateway
		if gw != "" && (i >= len(all) || all[i] == nil || all[i].gw != "" || inNet(gw, all[i].cidr) || i < len(subs) && subs[i].DHCP) {
			way = i + 1
		}
	}
	for i := 0; i < len(nics) && i < len(out); i++ {
		if nics[i].Untagged().Gateway == "" {
			out[i] = way
		}
	}
	return out
}

// cardIPs: the IPv4 addresses that the source has on the card that card i of the new VM
// comes from: not those that move between servers, and those in a VLAN only where it has
// no other. seen: what its platform saw there, for a source that is read from outside.
// m.mu held.
func (m *Manager) cardIPs(j *Job, i int) (ips, seen []string) {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil || src.Machine.BootImage {
		return nil, nil
	}
	mc := jobMachine(j, src.Machine)
	was, _ := m.srcCardAddrs(j, mc)
	if i >= len(mc.NICs) || i >= len(was) {
		return nil, nil
	}
	c := mc.NICs[i]
	c.Addrs = was[i]
	if own := c.Untagged().Addrs; len(own) > 0 {
		c.Addrs = own
	}
	return usableIPs(plainAddrs(notShared(j, c.Addrs))), usableIPs(notShared(j, c.Seen))
}

// staysInSubnet: the address of the source that card i of the new VM keeps in a tenant's
// subnet when nobody chose one: its first that belongs there. SCP is asked for it; else SCP
// takes any, and its guest tools set that one in the system. m.mu held.
func (m *Manager) staysInSubnet(j *Job, i int, cidr, gw string) string {
	ips, seen := m.cardIPs(j, i)
	if len(ips) == 0 {
		ips = seen
	}
	// After the final copy the settings of the copied system say it best.
	if fixed := usableIPs(addrlook.InSystem(finalLog(j))); len(fixed) > 0 {
		var both []string
		for _, a := range ips {
			if contains(fixed, a) {
				both = append(both, a)
			}
		}
		if ips = append(both, ips...); len(both) == 0 && m.newCards(j) == 1 {
			ips = fixed
		}
	}
	for _, a := range ips {
		if inNet(a, cidr) && a != gw {
			return a
		}
	}
	return ""
}

// oneAddr is a card of the new VM that does not get every address of the source's.
type oneAddr struct {
	card    int    // from 1
	gets    string // "": SCP chooses it
	gone    []string
	several bool // the source's card has several, and one is what it gets for them
	tenant  bool
	other   bool // another of them could stay in its place
}

// oneAddrs: those cards. In a subnet of an SCP tenant a card has one address. Elsewhere all
// of the source's come along, unless a person gave the card another one: in the same network
// that takes the place of the first, and in another one none of the old has a place. m.mu held.
func (m *Manager) oneAddrs(j *Job) (out []oneAddr) {
	all := m.chosenAddrs(j)
	subs, _ := m.cardAddrList(j)
	for i := 0; i < m.newCards(j); i++ {
		ips, seen := m.cardIPs(j, i)
		if len(ips) == 0 {
			ips = seen
		}
		o := oneAddr{card: i + 1, tenant: j.inTenant(i)}
		cidr := ""
		if i < len(all) && all[i] != nil {
			o.gets, cidr = all[i].ip, all[i].cidr
		} else if o.tenant && i < len(subs) {
			cidr = subs[i].CIDR
			o.gets = m.staysInSubnet(j, i, cidr, subs[i].GW)
		}
		if len(ips) == 0 || cidr == "" {
			continue
		}
		if !o.tenant && inNet(ips[0], cidr) {
			if !contains(ips, o.gets) {
				o.gone = ips[:1]
			}
		} else {
			for _, a := range ips {
				if in := inNet(a, cidr); a != o.gets && (o.tenant || !in) {
					o.gone, o.other = append(o.gone, a), o.other || in
				}
			}
			o.several = len(ips) > 1 && (o.tenant || len(o.gone) > 1)
		}
		if len(o.gone) > 0 {
			out = append(out, o)
		}
	}
	return out
}

// apartAhead: as things are set, the new VM comes up with none of the source's addresses.
// None of them is looked for before its start then, and the cutover does not wait for the
// source (apartFor says the same at that look). m.mu held.
func (m *Manager) apartAhead(j *Job) bool {
	var gone []string
	for _, o := range m.oneAddrs(j) {
		gone = append(gone, o.gone...)
	}
	ips := usableIPs(m.cutIPs(j))
	for _, a := range ips {
		if !contains(gone, a) && !m.tenantAway(j, a) {
			return false
		}
	}
	return len(ips) > 0
}

// oneAddrLines: what the check before starting says of them. m.mu held.
func (m *Manager) oneAddrLines(j *Job, mach *inventory.Machine) (out []string) {
	for _, o := range m.oneAddrs(j) {
		if !o.several || o.card > len(mach.NICs) {
			continue
		}
		l := o.gone
		if n := len(l); n > 8 {
			l = append(append([]string(nil), l[:6]...), fmt.Sprintf("+%d", n-6))
		}
		gone := strings.Join(l, ", ")
		s := oneSaid + mach.NICs[o.card-1].Name + " has several addresses, "
		switch {
		case !o.tenant:
			s += "and one new address takes their place: " + o.gets + ". Tell whoever uses " + gone + " before the cutover"
		case o.gets == "":
			s += `and in the tenant's subnet SCP gives it one, which it chooses. Enter one under Settings, "Address on the new VM", and tell whoever uses the old ones before the cutover: ` + gone
		default:
			s += "and in the tenant's subnet SCP gives it one: " + o.gets + ". Tell whoever uses " + gone + " before the cutover"
			if o.other {
				s += `. If another one is to stay, enter it under Settings, "Address on the new VM"`
			}
		}
		out = append(out, s)
	}
	return out
}

// plainAddrs: without the length of their networks.
func plainAddrs(l []string) (out []string) {
	for _, a := range l {
		out = append(out, inventory.PlainAddr(a))
	}
	return out
}

// addressWords says what the cards of j's new VM get, for the record. m.mu held.
func (m *Manager) addressWords(j *Job) string {
	var say []string
	all := m.chosenAddrs(j)
	at := m.gatewayCards(j, all)
	gone := map[int]oneAddr{}
	for _, o := range m.oneAddrs(j) {
		gone[o.card] = o
	}
	for i := 0; i < m.newCards(j); i++ {
		s := fmt.Sprintf("card %d: ", i+1)
		o, less := gone[i+1]
		if i >= len(all) || all[i] == nil {
			switch {
			case !less:
				s += "as on the source"
			case o.gets == "":
				s += "SCP chooses it"
			default:
				s += o.gets + ", as on the source"
			}
			say = append(say, s)
			continue
		}
		c := all[i]
		s += c.text()
		if less {
			s += " instead of " + strings.Join(o.gone, ", ")
		}
		if c.gw != "" && at[i] > 0 {
			s += fmt.Sprintf(", no default gateway: it stays at card %d, as on the source", at[i])
		} else if c.gw != "" {
			s += ", gateway " + c.gw
		}
		if len(c.dns) > 0 {
			s += ", DNS servers " + strings.Join(c.dns, ", ")
		}
		say = append(say, s)
	}
	return strings.Join(say, "; ")
}

// addrOption is the option card_addrs of the adaptation: what is known of each card
// of the new VM (cardAddr), "" for nothing. rcv: the machine that runs it. m.mu held.
func (m *Manager) addrOption(j *Job, rcv *Node) string {
	out, known := m.cardAddrList(j)
	if rcv != nil && contains(rcv.Knows, KnowsNewAddress) {
		for i, c := range m.addrsNow(j) {
			for len(out) <= i {
				out = append(out, cardAddr{})
			}
			if c != nil {
				o := &out[i]
				o.IP, o.CIDR, o.GW, o.Set, o.Tenant = c.ip, c.cidr, c.gw, true, c.tenant
				o.DNS, o.Was = strings.Join(c.dns, " "), strings.Join(c.was, " ")
				known = true
			}
		}
	}
	if !known {
		return ""
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(b)
}

// ---- is the new VM on another network?

// netsLook looks at the networks of the new VM n once after it reported in, after
// this manager started, and after an address was chosen. Only what cannot be told
// from the addresses alone is asked for. m.mu held.
func (m *Manager) netsLook(n *Node) {
	j := m.Jobs[n.JobID]
	if n.netsSeen || len(n.Nets) == 0 || j == nil || j.Receiver != n.ID || j.VM == nil || j.SourceHold != nil || j.aheadLook != nil {
		return
	}
	n.netsSeen = true
	if j.State == "cutover" || j.State == "done" {
		return
	}
	src := m.Nodes[j.SourceNode]
	l := &netLook{id: proto.NewToken()[:12], at: m.now(), asked: map[int][]string{}}
	var items []addrlook.Item
	cards := 0
	if src != nil && src.Machine != nil {
		mc := jobMachine(j, src.Machine)
		cards = len(mc.NICs)
		had := j.OtherNet
		j.OtherNet = nil
		if j.NewAddrs == nil && !src.Machine.BootImage {
			for i := range mc.NICs {
				if o, ask := m.maybeOther(j, src, mc, i); o != nil {
					l.cards, l.asked[i+1] = append(l.cards, *o), ask
					for _, a := range ask {
						items = append(items, addrlook.Item{IP: a, Card: i})
					}
				}
			}
		}
		if len(had) > 0 && len(l.cards) == 0 {
			m.save()
		}
	}
	for i := range j.NewAddrs {
		ip, _, ok := strings.Cut(j.NewAddrs[i].Address, "/")
		if own := m.ownNet(j, i); ok && own != nil && inNet(ip, own.Addr) {
			items = append(items, addrlook.Item{IP: ip, Card: i})
		}
	}
	if len(items) == 0 {
		return
	}
	j.netLook = l
	m.enqueue(n, Command{Cmd: "addr-probe", Job: j.ID, Pass: j.PassNo, Options: copyMAC(j.VM, map[string]string{"id": l.id, "addrs": addrlook.FormatItems(items), "cards": strconv.Itoa(cards), "for": "network"})})
}

// asksDHCP: the source's card has its main address from a DHCP server: the new VM asks for
// one of its own.
func asksDHCP(c inventory.NIC) bool {
	ips := usableIPs(append(plainAddrs(c.Addrs), c.Seen...))
	return len(ips) > 0 && ips[0] == c.DHCP
}

// otherNet: card i of the new VM is on another network than the source with its card c,
// by the numbers: the one that the boot image found there holds none of ips, the
// source's addresses on c. false also where that is not known. m.mu held.
func (m *Manager) otherNet(j *Job, i int, c inventory.NIC, ips ...string) bool {
	if own := m.ownNet(j, i); own != nil {
		for _, a := range ips {
			if inNet(a, own.Addr) {
				return false
			}
		}
		return true
	}
	// An older boot image names its addresses without their cards: it is another one where
	// none of them is on the source's network.
	vm := m.Nodes[j.Receiver]
	_, sub, err := net.ParseCIDR(c.Subnet())
	if vm == nil || len(vm.Nets) > 0 || err != nil || j.Target != nil && j.Target.Pool != "" {
		return false
	}
	has := usableIPs(vm.IPs)
	for _, a := range has {
		if sub.Contains(net.ParseIP(a)) {
			return false
		}
	}
	return len(has) > 0
}

// maybeOther: card i of the new VM is on another network than the source (otherNet).
// ask: the addresses of which one must answer there if it is one network all the
// same: the source's router, and the source itself while it is on. nil: it is the
// same, nothing is known, or the card asks DHCP. m.mu held.
func (m *Manager) maybeOther(j *Job, src *Node, mc *inventory.Machine, i int) (o *OtherNet, ask []string) {
	own, c := m.ownNet(j, i), mc.NICs[i].Untagged() // own is what the card is on without a number
	if own == nil || asksDHCP(c) {
		return nil, nil
	}
	ips, said := usableIPs(plainAddrs(notShared(j, c.Addrs))), true
	if len(ips) == 0 {
		ips, said = usableIPs(c.Seen), false // read from outside: what its platform saw
	}
	if len(ips) == 0 || !m.otherNet(j, i, c, ips...) {
		return nil, nil
	}
	if gw := net.ParseIP(c.Gateway).To4(); gw != nil {
		ask = append(ask, gw.String())
	}
	if off, known := m.srcPower(j); src.online() && (agentInside(src) || known && !off) {
		ask = append(ask, ips...)
	}
	if len(ask) == 0 {
		return nil, nil
	}
	o = &OtherNet{Card: i + 1, Network: subnet(own.Addr), Router: own.GW}
	for _, a := range ips {
		if a != c.DHCP { // the card asks for that one again, and gets another
			o.Addrs = append(o.Addrs, a)
		}
	}
	if len(o.Addrs) == 0 {
		return nil, nil
	}
	// An agent from before it was said, and most platforms, do not tell where the
	// address is from. One that names a router says that too.
	routers := false
	for _, k := range mc.NICs {
		routers = routers || k.Gateway != ""
	}
	o.MayAsk = !said || !routers
	return o, ask
}

// netsLooked takes the answer to netsLook from the status the new VM reports.
// m.mu held.
func (m *Manager) netsLooked(n *Node) {
	j := m.Jobs[n.JobID]
	if j == nil || j.netLook == nil || j.Receiver != n.ID {
		return
	}
	l := j.netLook
	var st transfer.Status
	if json.Unmarshal(n.Status, &st) != nil || st.AddrLook == nil || st.AddrLook.ID != l.id {
		if m.now().Sub(l.at) > 2*AddrLookWait {
			j.netLook = nil // nothing is known then
		}
		return
	}
	j.netLook = nil
	r, ok := addrlook.ParseResult(st.AddrLook.Result)
	if !ok {
		return
	}
	found := map[string]addrlook.Found{}
	for _, f := range r.Found {
		found[f.IP] = f
	}
	for _, o := range l.cards {
		silent := true
		for _, a := range l.asked[o.Card] {
			f, asked := found[a]
			silent = silent && asked && f.MAC == "" && f.NotLooked == ""
		}
		if silent && j.NewAddrs == nil {
			j.OtherNet = append(j.OtherNet, o)
			j.logStep(trace.Info, "address.network", trace.PhOK, otherNetText(o)+". Choose an address of that network under Settings, Address on the new VM. Nothing is to be done where the card gets another network at the cutover",
				trace.F{"card": o.Card, "source": o.Addrs, "network": o.Network, "router": o.Router, "asked": l.asked[o.Card]})
		}
	}
	for i := range j.NewAddrs {
		c := &j.NewAddrs[i]
		ip, _, _ := strings.Cut(c.Address, "/")
		f, asked := found[ip]
		if ip == "" || !asked {
			continue
		}
		if c.TakenBy = f.MAC; f.MAC != "" {
			j.logStep(trace.Warn, "address.network", trace.PhFail, takenText(i+1, ip, f.MAC), trace.F{"card": i + 1, "addr": ip, "mac": f.MAC})
		}
	}
	m.save()
}

// otherNetText: what is known, without what to do about it.
func otherNetText(o OtherNet) string {
	return fmt.Sprintf("network card %d of the new VM is on %s, another network than the source's: %s cannot work there", o.Card, o.Network, strings.Join(o.Addrs, ", "))
}

func takenText(card int, ip, mac string) string {
	return fmt.Sprintf("the new address of card %d, %s, is in use: a machine with the MAC address %s answers there. Choose another one, or take that machine off the network before the cutover", card, ip, mac)
}

// ---- what became of it

// addrsSet: which addresses the adaptation of j's final copy wrote into the copied
// system, and what they took the place of. notSet: why the others are not there. m.mu held.
func addrsSet(j *Job) (set []addrlook.NewAddr, notSet string) {
	return addrlook.NewAddrs(finalLog(j))
}

// addrNotSet: the chosen addresses that are not on the new VM after the final copy,
// and why; none where the platform gives them (a tenant's subnet). m.mu held.
func (m *Manager) addrNotSet(j *Job) (ips []string, why string) {
	log := finalLog(j)
	if log == "" {
		return nil, ""
	}
	set, why := addrlook.NewAddrs(log)
	for _, c := range m.chosenAddrs(j) {
		there := c == nil || c.tenant
		for _, s := range set {
			there = there || s.New == c.ip
		}
		if !there {
			ips = append(ips, c.ip)
		}
	}
	if len(ips) == 0 {
		return nil, ""
	}
	if why == "" {
		why = "the adaptation did not change this system"
		if rcv := m.Nodes[j.Receiver]; rcv != nil && !contains(rcv.Knows, KnowsNewAddress) {
			why = olderImage
		}
	}
	return ips, why
}

// newFor: the address that took the place of addr on the new VM: addr's card has a
// chosen one, and it is set. "": addr stays, as a further address of a card does that
// is on the same network. Of a source that named no address, "" asks for the first
// one. m.mu held.
func (m *Manager) newFor(j *Job, addr string) string {
	set, _ := addrsSet(j)
	if len(set) == 0 {
		return ""
	}
	if addr == "" {
		if len(m.cutIPs(j)) > 0 {
			return ""
		}
		return set[0].New
	}
	for _, s := range set {
		if s.Old == addr {
			return s.New
		}
	}
	if contains(addrlook.InSystem(finalLog(j)), addr) {
		return ""
	}
	all := m.chosenAddrs(j)
	for _, s := range set {
		for _, c := range all {
			if c != nil && c.ip == s.New && contains(c.was, addr) {
				return s.New
			}
		}
	}
	return ""
}

// isNew: addr was chosen for the new VM and is set. m.mu held.
func isNew(j *Job, addr string) bool {
	set, _ := addrsSet(j)
	for _, s := range set {
		if s.New == addr && s.Old != addr {
			return true
		}
	}
	return false
}

// renewed: ips, addresses of the source, as the new VM has them. m.mu held.
func (m *Manager) renewed(j *Job, ips []string) (out []string) {
	for _, a := range ips {
		if n := m.newFor(j, inventory.PlainAddr(a)); n != "" {
			a = n
		}
		if !contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

const olderImage = "the new VM runs an older boot image, which cannot do that"

// newAddrsSaid adds to the record what the adaptation itself did not say of the
// addresses: that a chosen one was not set, and which files of the copied system still
// name one that the new VM does not have. m.mu held.
func (m *Manager) newAddrsSaid(j *Job) {
	log := finalLog(j)
	ips, why := m.addrNotSet(j)
	if _, said := addrlook.NewAddrs(log); len(ips) > 0 && said == "" {
		j.logStep(trace.Warn, "address.new", trace.PhFail, addrNotSetText(ips, why), trace.F{"addrs": ips})
	}
	if t := oldAddrText(log); t != "" {
		j.logStep(trace.Warn, "address.new", trace.PhOK, t, nil)
	}
}

// oldAddrText names the files of the copied system that have the address the source
// had, from the adaptation's log; "" for none. They are not changed: only a person
// knows what a program means by it.
func oldAddrText(log string) string {
	files := ""
	for _, l := range strings.Split(log, "\n") {
		if i := strings.Index(l, "RESULT old-addr-in="); i >= 0 {
			files = strings.TrimSpace(l[i+len("RESULT old-addr-in="):])
		}
	}
	if files == "" {
		return ""
	}
	return "files on the new VM still name an address that it does not have: " + strings.ReplaceAll(files, "|", ", ") + ". Change them where a program uses it"
}

func addrNotSetText(ips []string, why string) string {
	return "the new address " + strings.Join(ips, ", ") + " was not set: " + why + ". Set it on the new VM's console"
}

func newOnes(set []addrlook.NewAddr) (out []string) {
	for _, s := range set {
		out = append(out, s.New)
	}
	return out
}

// missingOf: those of want that are not in have.
func missingOf(have, want []string) (no []string) {
	for _, w := range want {
		if !contains(have, w) {
			no = append(no, w)
		}
	}
	return no
}

// fromNet: a card of the new VM reported to this manager from the network of addr
// while it was copied to. m.mu held.
func (m *Manager) fromNet(j *Job, addr string) bool {
	n := m.Nodes[j.Receiver]
	if n == nil {
		return false
	}
	for _, c := range n.Nets {
		if inNet(addr, c.Addr) && sameHost(inventory.PlainAddr(c.Addr), n.Remote) {
			return true
		}
	}
	return false
}

// ---- what is shown

// addressView is one card of the new VM: what the machine's page, the check before a
// cutover and ctl show of its address.
type addressView struct {
	Card          int      `json:"card"`
	Source        []string `json:"source,omitempty"` // what the source has there
	SourceGateway string   `json:"source_gateway,omitempty"`
	DHCP          bool     `json:"dhcp,omitempty"` // and has it from DHCP
	// Network, Router: where the card is, or goes: what a new address has to fit.
	Network string `json:"network,omitempty"`
	Router  string `json:"router,omitempty"`
	Tenant  bool   `json:"tenant,omitempty"` // a subnet of an SCP tenant, which gives an address itself
	// Keeps: with none chosen, SCP is asked for this one of the source's.
	Keeps string `json:"keeps,omitempty"`
	// Gone: of the source's, what the new VM does not get.
	Gone []string `json:"gone,omitempty"`
	// Other: it is another network than the source's, and nobody has chosen yet.
	Other  bool `json:"other_network,omitempty"`
	MayAsk bool `json:"may_ask_dhcp,omitempty"`
	CardAddress
	// Chosen: a person gave an address, or said that it stays.
	Chosen bool `json:"chosen,omitempty"`
	// Outside: the new address is not in Network.
	Outside bool `json:"outside,omitempty"`
	// GatewayCard: the card that has the machine's default gateway, where this one had none:
	// a new address brings it none (gatewayCards), and Gateway is for its own routes only.
	GatewayCard int `json:"gateway_card,omitempty"`
	// Taken: the source's address that stays, where another machine has it on the new VM's
	// network (TakenBy: which one).
	Taken string `json:"taken,omitempty"`
	// Set, NotSet: after the final copy: it is in the copied system, or why not.
	Set    bool   `json:"set,omitempty"`
	NotSet string `json:"not_set,omitempty"`
	// OlderImage: the new VM's boot image is from before this and cannot set it.
	OlderImage bool `json:"older_image,omitempty"`
}

// addressViews: one per card. m.mu held.
func (m *Manager) addressViews(j *Job) []addressView {
	out := make([]addressView, m.newCards(j))
	all := m.chosenAddrs(j)
	at := m.gatewayCards(j, all)
	subs, _ := m.cardAddrList(j)
	set, _ := addrsSet(j)
	not, why := m.addrNotSet(j)
	var mc *inventory.Machine
	var was [][]string
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil && !src.Machine.BootImage {
		mc = jobMachine(j, src.Machine)
		was, _ = m.srcCardAddrs(j, mc)
	}
	for i := range out {
		v := &out[i]
		v.Card, v.GatewayCard = i+1, at[i]
		if mc != nil && i < len(mc.NICs) {
			v.Source, v.SourceGateway, v.DHCP = was[i], mc.NICs[i].Gateway, asksDHCP(mc.NICs[i])
			if len(v.Source) == 0 {
				v.Source = mc.NICs[i].Seen
			}
		}
		if i < len(j.NewAddrs) {
			v.CardAddress, v.Chosen = j.NewAddrs[i], true
		}
		if own := m.ownNet(j, i); own != nil {
			v.Network, v.Router = subnet(own.Addr), own.GW
		}
		if j.inTenant(i) && i < len(subs) {
			v.Tenant, v.Network, v.Router = true, subs[i].CIDR, subs[i].GW
			v.Keeps = m.staysInSubnet(j, i, v.Network, v.Router)
		}
		if i < len(all) && all[i] != nil {
			c := all[i]
			v.Address, v.Gateway, v.Chosen = c.text(), c.gw, true
			v.Outside = v.Network != "" && !inNet(c.ip, v.Network)
			for _, s := range set {
				v.Set = v.Set || s.New == c.ip
			}
			if contains(not, c.ip) {
				v.NotSet = why
			}
			rcv := m.Nodes[j.Receiver]
			v.OlderImage = rcv != nil && !c.tenant && !v.Set && j.State != "done" && !contains(rcv.Knows, KnowsNewAddress)
		}
		for _, o := range j.OtherNet {
			if o.Card == v.Card {
				v.Other, v.MayAsk = true, o.MayAsk
			}
		}
	}
	for _, o := range m.oneAddrs(j) {
		out[o.card-1].Gone = o.gone
	}
	for _, a := range m.takenAhead(j) {
		for i := range out {
			if v := &out[i]; v.Address == "" && contains(plainAddrs(v.Source), a.IP) {
				v.Taken, v.TakenBy = a.IP, a.MAC
			}
		}
	}
	return out
}

// hJobAddresses: POST /api/jobs/{id}/addresses.
func (m *Manager) hJobAddresses(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var b struct {
		Cards []CardChoice `json:"cards"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&b); err != nil {
		fail(w, 400, err)
		return
	}
	j, err := m.SetAddresses(id, b.Cards, acctOf(r))
	if err != nil {
		m.auditResult(r, "job.addresses", id, err.Error(), trace.F{"cards": b.Cards})
		fail(w, statusOf(err, 400), err)
		return
	}
	m.mu.Lock()
	out := map[string]interface{}{"id": j.ID, "addresses": m.addressViews(j)}
	m.mu.Unlock()
	m.audit(r, "job.addresses", id, trace.F{"cards": b.Cards})
	m.Flush()
	writeJSON(w, 200, out)
}
