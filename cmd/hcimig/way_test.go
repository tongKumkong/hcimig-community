package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/addrlook"
)

const (
	wayMgr   = "https://192.0.2.5:8443#sha256=aa"
	wayRange = "198.51.100.200-198.51.100.203/24"
)

// wayRig is a machine with network cards, the networks they are on, and a manager.
type wayRig struct {
	t      *testing.T
	w      *way
	dir    string
	addrs  map[string]string            // a card's address from DHCP
	down   map[string]string            // why a card has no link
	hosts  map[string]map[string]string // a card's network: who answers there for an address
	after  func(card string)            // when a setting was read
	leads  map[string]bool              // the cards that lead to the manager; "": by itself
	out    []string                     // the cards that lead out alike
	asked  int                          // how often the manager was asked for
	again  int                          // how often it was worth asking the manager at once
	said   []string
	at     time.Time
	listen func(card string, ips []net.IP) // before every question
}

func (r *wayRig) card(name string) addrlook.Card {
	return addrlook.Card{Name: name, MAC: net.HardwareAddr{0xfe, 0xfc, 0xfe, 0, 0, name[3] - '0' + 1}}
}

// set is what the file for the card says, "" for none.
func (r *wayRig) set(name string) (file, text string) {
	l, _ := filepath.Glob(filepath.Join(r.dir, "*"))
	for _, f := range l {
		if b, _ := os.ReadFile(f); strings.Contains(string(b), "MACAddress="+r.card(name).MAC.String()+"\n") {
			return filepath.Base(f), string(b)
		}
	}
	return "", ""
}

func (r *wayRig) Cards() ([]addrlook.Card, error) { return nil, errors.New("not used here") }
func (r *wayRig) Ask(addrlook.Card, []net.IP, int, time.Duration) (map[string]net.HardwareAddr, error) {
	return nil, errors.New("not used here")
}
func (r *wayRig) Listen(c addrlook.Card, ips []net.IP, _ int, _ time.Duration) (held, wanted map[string]net.HardwareAddr, err error) {
	if r.listen != nil {
		r.listen(c.Name, ips)
	}
	held = map[string]net.HardwareAddr{}
	for _, ip := range ips {
		if m := r.hosts[c.Name][ip.String()]; m != "" {
			held[ip.String()], _ = net.ParseMAC(m)
		}
	}
	return held, nil, nil
}

func newWayRig(t *testing.T, c bootConfig, cards ...string) *wayRig {
	r := &wayRig{t: t, dir: t.TempDir(), addrs: map[string]string{}, down: map[string]string{}, hosts: map[string]map[string]string{}, leads: map[string]bool{}, at: time.Now()}
	for _, n := range cards {
		r.hosts[n] = map[string]string{}
	}
	c.Manager = wayMgr
	r.w = newWay(c, managerURLs(c), func(s string) { r.said = append(r.said, s) })
	r.w.dir, r.w.arp, r.w.now, r.w.began = r.dir, r, func() time.Time { return r.at }, r.at
	r.w.out = func() []string { return r.out }
	r.w.sleep = func(d time.Duration) { r.at = r.at.Add(d) }
	r.w.apply = func(card string) {
		if r.after != nil {
			r.after(card)
		}
	}
	r.w.answers = func(u, card string) error {
		r.asked++
		if u != wayMgr || !r.leads[card] {
			return errors.New("no answer")
		}
		return nil
	}
	r.w.cards = func() (out []wayCard) {
		for _, n := range cards {
			wc := wayCard{Card: r.card(n)}
			wc.Down = r.down[n]
			a := r.addrs[n]
			if _, s := r.set(n); strings.Contains(s, "\nAddress=") {
				a = strings.SplitN(strings.SplitN(s, "\nAddress=", 2)[1], "\n", 2)[0]
			}
			if a != "" {
				ip, n, _ := net.ParseCIDR(a)
				wc.Addrs = []*net.IPNet{{IP: ip.To4(), Mask: n.Mask}}
			}
			out = append(out, wc)
		}
		return out
	}
	return r
}

// run has the manager answer nowhere for so long.
func (r *wayRig) run(d time.Duration) {
	for end := r.at.Add(d); r.at.Before(end); r.at = r.at.Add(5 * time.Second) {
		if r.w.look() {
			r.again++
		}
	}
}

func TestAnAddressIsTakenWhereNoDHCPIs(t *testing.T) {
	c := bootConfig{NetRange: wayRange, NetGW: "198.51.100.1"}
	const other = "00:50:56:aa:bb:01"
	in := func(s string) bool {
		return strings.Contains(s, "\nAddress=198.51.100.20") && strings.Contains(s, "/24\n")
	}

	r := newWayRig(t, c, "eth0", "eth1")
	r.run(15 * time.Second)
	if _, s := r.set("eth1"); s != "" || len(r.said) != 0 {
		t.Errorf("DHCP was not waited for: %q %q", s, r.said)
	}
	// The last card is the one for the copies, where nothing else says which it is.
	r.run(20 * time.Second)
	f, s := r.set("eth1")
	if f0, _ := r.set("eth0"); f0 != "" || f != wayFixed || !in(s) || !strings.Contains(s, "/24\nGateway=198.51.100.1\n") || !strings.Contains(s, "[Route]\nDestination=192.0.2.5/32\nGateway=198.51.100.1\n") || strings.Contains(s, "DHCP=yes") {
		t.Errorf("%s: %s", f, s)
	}
	if l := strings.Join(r.said, "\n"); strings.Count(l, "role: took the address 198.51.100.20") != 1 || !strings.Contains(l, "for the network card eth1") || r.again != 1 {
		t.Errorf("said: %q; the manager is asked at once %d times", r.said, r.again)
	}
	r.run(3 * time.Minute)
	if _, s2 := r.set("eth1"); s2 != s {
		t.Errorf("another one is taken: %s", s2)
	}

	// Its router is on the first card's network: that is the one.
	r = newWayRig(t, c, "eth0", "eth1")
	r.hosts["eth0"]["198.51.100.1"] = other
	r.run(30 * time.Second)
	if _, s := r.set("eth0"); !in(s) {
		t.Errorf("not on the card where its router answers: %q", s)
	}
	// So is the manager, where it is in the network itself: reached there, without a router.
	near := c
	near.NetGW, near.ManagerIP = "", "https://198.51.100.5:8443#sha256=aa"
	r = newWayRig(t, near, "eth0", "eth1")
	r.hosts["eth0"]["198.51.100.5"] = other
	r.run(30 * time.Second)
	if _, s := r.set("eth0"); !in(s) || strings.Contains(s, "Gateway=") || !strings.Contains(s, "[Route]\nDestination=198.51.100.5/32\nScope=link\n") {
		t.Errorf("not on the card where the manager answers: %q", s)
	}

	// A card with an address has DHCP: the other one it is.
	r = newWayRig(t, c, "eth0", "eth1")
	r.addrs["eth1"] = "203.0.113.9/24"
	r.run(30 * time.Second)
	if _, s := r.set("eth0"); !in(s) {
		t.Errorf("one card has an address from DHCP: %q", s)
	}
	// A card without a link leads nowhere.
	r = newWayRig(t, c, "eth0", "eth1")
	r.down["eth1"] = "the card has no link"
	r.run(30 * time.Second)
	if _, s := r.set("eth0"); !in(s) {
		t.Errorf("the last card has no link: %q", s)
	}
	// The router's address is in the range, and it does not answer at this moment.
	r = newWayRig(t, bootConfig{NetRange: "198.51.100.200-198.51.100.201/24", NetGW: "198.51.100.200"}, "eth0")
	r.run(30 * time.Second)
	if _, s := r.set("eth0"); !strings.Contains(s, "\nAddress=198.51.100.201/24\n") {
		t.Errorf("the address of the router is not for a new VM: %q", s)
	}
	// DHCP is there after all.
	r = newWayRig(t, c, "eth0", "eth1")
	r.addrs["eth1"] = "198.51.100.77/24"
	r.run(2 * time.Minute)
	if f, _ := r.set("eth0"); f != "" {
		t.Error("an address is taken beside the one from DHCP")
	}
	// No range, no address.
	r = newWayRig(t, bootConfig{}, "eth0")
	r.run(2 * time.Minute)
	if f, _ := r.set("eth0"); f != "" || len(r.said) != 0 {
		t.Errorf("without a range: %s %q", f, r.said)
	}
	// A person set this machine's network.
	r = newWayRig(t, c, "eth0")
	os.WriteFile(filepath.Join(r.dir, "10-hcimig-vlan.netdev"), []byte("[NetDev]\nName=vlan20\n"), 0o644)
	r.run(2 * time.Minute)
	if f, _ := r.set("eth0"); f != "" || len(r.said) != 0 {
		t.Errorf("a person's setting: %s %q", f, r.said)
	}
}

func TestAnAddressThatAnotherTookAtTheSameMoment(t *testing.T) {
	r := newWayRig(t, bootConfig{NetRange: wayRange}, "eth0")
	first := ""
	r.after = func(string) { // the other machine has it as well once this one's setting is read
		if _, s := r.set("eth0"); s != "" && first == "" {
			first = strings.SplitN(strings.SplitN(s, "\nAddress=", 2)[1], "/", 2)[0]
			r.hosts["eth0"][first] = "00:50:56:aa:bb:02"
		}
	}
	r.run(30 * time.Second)
	_, s := r.set("eth0")
	if first == "" || !strings.Contains(s, "\nAddress=198.51.100.20") || strings.Contains(s, "\nAddress="+first+"/") {
		t.Errorf("first %q, then %q", first, s)
	}
	if n := strings.Count(strings.Join(r.said, "\n"), "role: took the address "); n != 1 {
		t.Errorf("said: %q", r.said)
	}
	// The other one gives it up at the same moment too: they do not meet at the same place again.
	r = newWayRig(t, bootConfig{NetRange: wayRange}, "eth0")
	first = ""
	r.after = func(string) {
		_, s := r.set("eth0")
		if s == "" {
			delete(r.hosts["eth0"], first)
		} else if a := strings.SplitN(strings.SplitN(s, "\nAddress=", 2)[1], "/", 2)[0]; first == "" || a == first {
			first = a
			r.hosts["eth0"][first] = "00:50:56:aa:bb:02"
		}
	}
	r.run(30 * time.Second)
	if _, s := r.set("eth0"); !strings.Contains(s, "\nAddress=198.51.100.20") || strings.Contains(s, "\nAddress="+first+"/") {
		t.Errorf("both gave up %s, and then %q", first, s)
	}
	// There is no other: the address of another machine does not stay set.
	r = newWayRig(t, bootConfig{NetRange: "198.51.100.200/24"}, "eth0")
	r.after = func(string) { r.hosts["eth0"]["198.51.100.200"] = "00:50:56:aa:bb:02" }
	r.run(30 * time.Second)
	if f, s := r.set("eth0"); f != "" || !strings.Contains(strings.Join(r.said, "\n"), "other machines have every address") {
		t.Errorf("another machine's address stays: %s, said %q", s, r.said)
	}
}

func TestNoAddressIsFree(t *testing.T) {
	r := newWayRig(t, bootConfig{NetRange: wayRange}, "eth0")
	for i := 0; i < 4; i++ {
		r.hosts["eth0"]["198.51.100.20"+string(rune('0'+i))] = "00:50:56:aa:bb:03"
	}
	r.run(5 * time.Minute)
	l := strings.Join(r.said, "\n")
	if f, _ := r.set("eth0"); f != "" || len(r.said) != 2 || !strings.Contains(l, "role: waiting for an address: other machines have every address of "+wayRange+". This one takes the next that is free") || r.again != 0 {
		t.Errorf("%s, said %q; the manager is asked at once %d times", f, r.said, r.again)
	}
	delete(r.hosts["eth0"], "198.51.100.202")
	r.run(time.Minute + 10*time.Second)
	if _, s := r.set("eth0"); !strings.Contains(s, "\nAddress=198.51.100.202/24\n") {
		t.Errorf("one became free: %q", s)
	}
}

func TestTheCardThatLeadsToTheManager(t *testing.T) {
	two := func() *wayRig {
		r := newWayRig(t, bootConfig{}, "eth0", "eth1", "eth2")
		r.addrs["eth0"], r.addrs["eth1"] = "203.0.113.9/24", "198.51.100.77/24"
		return r
	}
	r := two()
	r.leads["eth1"] = true
	r.run(30 * time.Second)
	f, s := r.set("eth1")
	if f != wayOut || !strings.Contains(s, "\nDHCP=yes\n") || !strings.Contains(s, "\nRouteMetric=100\n") || !strings.Contains(s, "ClientIdentifier=mac") || !strings.Contains(s, "[Route]\nDestination=192.0.2.5/32\nGateway=_dhcp4\n") {
		t.Errorf("%s: %q", f, s)
	}
	if len(r.said) != 1 || r.said[0] != "role: this machine reaches the manager over the network card eth1" || r.again != 1 {
		t.Errorf("said: %q; the manager is asked at once %d times", r.said, r.again)
	}
	// Later it answers over another one: this machine follows.
	r.leads["eth1"], r.leads["eth0"] = false, true
	r.run(time.Minute + 10*time.Second)
	if f, _ := r.set("eth0"); f != wayOut {
		t.Errorf("the manager answers over the other card now: %q", f)
	}
	// The other card's network has the manager's addresses as well, and this one is the manager's.
	r = two()
	r.addrs["eth0"], r.addrs["eth1"], r.leads["eth1"] = "192.0.2.77/24", "192.0.2.78/24", true
	r.run(30 * time.Second)
	if _, s := r.set("eth1"); !strings.Contains(s, "[Route]\nDestination=192.0.2.5/32\nScope=link\n") {
		t.Errorf("the manager in the card's own network: %q", s)
	}
	// By itself it goes out over either: that it answers by itself at this moment says nothing.
	r = two()
	r.leads["eth1"], r.leads[""], r.out = true, true, []string{"eth0", "eth1"}
	r.run(30 * time.Second)
	if f, _ := r.set("eth1"); f != wayOut {
		t.Errorf("two ways out: %q", f)
	}
	// Nothing is set while it answers over none, over all, or there is only one card; and it is not asked all the time.
	for name, set := range map[string]func(r *wayRig){
		"none":       func(r *wayRig) {},
		"it is back": func(r *wayRig) { r.leads["eth0"], r.leads["eth1"], r.leads[""] = true, true, true },
		"it is back over both": func(r *wayRig) {
			r.leads["eth0"], r.leads["eth1"], r.out = true, true, []string{"eth0", "eth1"}
		},
		"one card": func(r *wayRig) { delete(r.addrs, "eth0"); r.leads["eth1"] = true },
		"set by a person": func(r *wayRig) {
			os.WriteFile(filepath.Join(r.dir, wayFixed), []byte("[Match]\nName=eth0\n"), 0o644)
			r.leads["eth1"] = true
		},
	} {
		r := two()
		set(r)
		r.run(2 * time.Minute)
		if f, _ := r.set("eth1"); f != "" || len(r.said) != 0 || r.asked > 6 || (r.again > 0) != strings.HasPrefix(name, "it is back") {
			t.Errorf("%s: %q, said %q, asked %d times, at once %d", name, f, r.said, r.asked, r.again)
		}
	}
	// A card whose address was taken keeps it.
	r = newWayRig(t, bootConfig{NetRange: wayRange, NetGW: "198.51.100.1"}, "eth0", "eth1")
	r.addrs["eth0"] = "192.0.2.77/24"
	r.run(30 * time.Second)
	_, before := r.set("eth1")
	r.leads["eth1"], r.after = true, func(string) { t.Error("its setting is written again") }
	r.run(90 * time.Second)
	if f, s := r.set("eth1"); f != wayFixed || s != before || !strings.Contains(s, "\nAddress=198.51.100.20") {
		t.Errorf("after an address was taken: %s %q", f, s)
	}
}

// The manager has answered. What this machine sends goes out over the card that it has for
// the copy; without one, over the card that leads to the manager where another leads out in
// the same way.
func TestWhereTheCopyGoesOut(t *testing.T) {
	const card = "FE:FC:FE:00:00:02" // eth1
	both := []string{"eth0", "eth1"}
	for name, c := range map[string]struct {
		mac        string   // the card for the copy
		leads, out []string // to the manager; out of this machine, alike
		set        func(r *wayRig)
		want       string // the card that is set
	}{
		"a card for the copy":                     {mac: card, leads: both, out: []string{"eth0"}, want: "eth1"},
		"the manager does not answer over it":     {mac: card, leads: []string{"eth0"}, out: []string{"eth0"}},
		"not over it, and there are two ways out": {mac: card, leads: []string{"eth0"}, out: both, want: "eth0"},
		"its DHCP takes a while": {mac: card, leads: both, out: []string{"eth0"}, want: "eth1", set: func(r *wayRig) {
			delete(r.addrs, "eth1")
			start := r.at
			r.w.sleep = func(d time.Duration) {
				if r.at = r.at.Add(d); r.at.Sub(start) > 12*time.Second {
					r.addrs["eth1"] = "198.51.100.77/24"
				}
			}
		}},
		"it gets no address": {mac: card, leads: both, out: []string{"eth0"}, set: func(r *wayRig) { delete(r.addrs, "eth1") }},
		"it has no link": {mac: card, leads: both, out: []string{"eth0"}, set: func(r *wayRig) {
			r.down["eth1"] = "the card has no link"
			rng, _ := addrlook.ParseRange(wayRange)
			r.w.rng = &rng
		}},
		"a card that is not there":                   {mac: "fe:fc:fe:00:00:77", leads: both, out: []string{"eth0"}},
		"two ways out, one leads to the manager":     {leads: []string{"eth0"}, out: both, want: "eth0"},
		"two ways out, and it is the other":          {leads: []string{"eth1"}, out: both, want: "eth1"},
		"two ways out, both lead there":              {leads: both, out: both},
		"three ways out, two lead there: the later":  {leads: both, out: []string{"eth0", "eth1", "eth2"}, want: "eth1", set: func(r *wayRig) { r.addrs["eth2"] = "10.0.0.7/24" }},
		"two ways out, and it is away again":         {out: both},
		"one way out":                                {leads: []string{"eth0"}, out: []string{"eth0"}},
		"the card for the copy is the only one":      {mac: card, leads: []string{"eth1"}, out: []string{"eth1"}, set: func(r *wayRig) { delete(r.addrs, "eth0") }},
		"the card for the copy, and a person set it": {mac: card, leads: both, set: func(r *wayRig) { os.WriteFile(filepath.Join(r.dir, "10-hcimig-vlan.netdev"), nil, 0o644) }},
	} {
		r := newWayRig(t, bootConfig{ManagerPublic: "https://203.0.113.5:8443#sha256=aa"}, "eth0", "eth1", "eth2")
		r.addrs["eth0"], r.addrs["eth1"], r.out = "203.0.113.9/24", "198.51.100.77/24", c.out
		for _, k := range c.leads {
			r.leads[k] = true
		}
		if c.set != nil {
			c.set(r)
		}
		start := r.at
		r.w.settle(wayMgr, c.mac)
		if took := r.at.Sub(start); took > 25*time.Second {
			t.Errorf("%s: it is waited for %s", name, took)
		}
		got := ""
		for _, k := range []string{"eth0", "eth1", "eth2"} {
			// The manager has a way of its own there: where it answered, not its other addresses.
			if f, s := r.set(k); f == wayOut && strings.Contains(s, "\nRouteMetric=100\n") && strings.Contains(s, "=192.0.2.5/32\n") && !strings.Contains(s, "203.0.113.5") {
				got += k
			}
		}
		if got != c.want || len(r.said) != len(got)/4 {
			t.Errorf("%s: %q is set, want %q, said %q", name, got, c.want, r.said)
		}
	}

	// The manager answered over the system's network before the card for the copy had an
	// address, and no DHCP server is there: it takes one of the range.
	r := newWayRig(t, bootConfig{NetRange: wayRange, NetGW: "198.51.100.1"}, "eth0", "eth1", "eth2")
	r.addrs["eth0"], r.leads["eth0"], r.leads["eth1"], r.out = "192.0.2.77/24", true, true, []string{"eth0"}
	r.w.settle(wayMgr, card)
	if f, s := r.set("eth1"); f != wayFixed || !strings.Contains(s, "\nAddress=198.51.100.20") || len(r.said) != 2 || !strings.HasPrefix(r.said[0], wayNone+"looking for a free one of ") || !strings.Contains(r.said[1], "for the network card eth1") {
		t.Errorf("no DHCP server there: %s %q, said %q", f, s, r.said)
	}
	// Nor is an address of the range free: it goes on over the card that it has, and says so.
	r = newWayRig(t, bootConfig{NetRange: "198.51.100.200/24"}, "eth0", "eth1")
	r.addrs["eth0"], r.leads["eth0"], r.out = "192.0.2.77/24", true, []string{"eth0"}
	r.hosts["eth1"]["198.51.100.200"] = "00:50:56:aa:bb:03"
	r.w.settle(wayMgr, card)
	if f, _ := r.set("eth1"); f != "" || len(r.said) != 2 || r.said[1] != "role: other machines have every address of 198.51.100.200-198.51.100.200/24: this one goes on over another network card" {
		t.Errorf("no address is free there: %s, said %q", f, r.said)
	}

	// The address that it took stays, and so does its setting; the other card is not asked.
	r = newWayRig(t, bootConfig{NetRange: wayRange, NetGW: "198.51.100.1"}, "eth0", "eth1")
	r.addrs["eth0"] = "192.0.2.77/24"
	r.run(30 * time.Second)
	_, before := r.set("eth1")
	r.leads["eth1"], r.after = true, func(string) { t.Error("its setting is written again") }
	r.w.settle(wayMgr, card)
	if f, s := r.set("eth1"); f != wayFixed || s != before || len(r.said) != 2 || r.asked != 1 {
		t.Errorf("after an address was taken: %s %q, said %q, asked %d times", f, s, r.said, r.asked)
	}
}
