package source

// What stands on a Linux machine's network cards.
//
// A server with two cards in a bond has its address on bond0, on a VLAN of
// it or on a bridge above, none of which is a card. And while a card is in a
// bond the kernel shows the bond's hardware address as the card's own, so
// both cards looked like one. The new VM is made from this list: which card
// is which is told by the address each one was built with, and the look for
// the source's address before the new VM starts (addrlook) knows only the
// addresses listed here.

import (
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"hcimig/internal/inventory"
)

// netIf is an interface as the system lists it: a card, or one made of
// others.
type netIf struct {
	name, mac string
	addrs     []string
	leased    string // the first of them that a DHCP server gave it
	gw        string // the router of the default route through it
	down      bool   // switched off
}

// DefaultRouters: the router of each interface's default route on this Linux
// (nothing on any other system).
func DefaultRouters() map[string]string {
	b, _ := os.ReadFile("/proc/net/route")
	r, _ := defaultRouters(string(b))
	return r
}

// WaysOut: the interfaces over which this Linux sends what no other route is
// for. Of more than one (their default routes have the same metric) it takes
// sometimes the one and sometimes the other.
func WaysOut() []string {
	b, _ := os.ReadFile("/proc/net/route")
	return waysOut(string(b))
}

func waysOut(text string) (out []string) {
	_, metric := defaultRouters(text)
	least := uint64(math.MaxUint64)
	for name, m := range metric {
		if m < least {
			least, out = m, nil
		}
		if m == least {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// defaultRouters reads /proc/net/route: the router of each interface's default
// route, the one the kernel prefers, and its metric.
func defaultRouters(text string) (out map[string]string, best map[string]uint64) {
	out, best = map[string]string{}, map[string]uint64{}
	for _, l := range strings.Split(text, "\n") {
		f := strings.Fields(l) // Iface Destination Gateway Flags RefCnt Use Metric Mask
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		gw, err := strconv.ParseUint(f[2], 16, 32)
		metric, err2 := strconv.ParseUint(f[6], 10, 64)
		if err != nil || err2 != nil || gw == 0 {
			continue
		}
		if b, ok := best[f[0]]; !ok || metric < b {
			best[f[0]] = metric
			out[f[0]] = net.IPv4(byte(gw), byte(gw>>8), byte(gw>>16), byte(gw>>24)).String()
		}
	}
	return out, best
}

// nicStack reads below root ("/": this machine) what is built on what.
type nicStack struct {
	root string
	perm func(card string) string // the address a card was built with ("": not known)
	vlan map[string]int           // the VLAN of each interface that has one (nics)
}

func (s nicStack) sys(name, file string) string {
	return filepath.Join(s.root, "sys/class/net", name, file)
}

// card: a device is behind it, real or virtual.
func (s nicStack) card(name string) bool {
	_, err := os.Stat(s.sys(name, "device"))
	return err == nil
}

var pciPlace = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)

// place: where a card sits on the PCI bus and what it is, "0000:02:05.0
// 8086:100f"; "" for a card that is not there (USB).
func (s nicStack) place(card string) string {
	p, err := filepath.EvalSymlinks(s.sys(card, "device"))
	if err != nil {
		return ""
	}
	if strings.HasPrefix(filepath.Base(p), "virtio") {
		p = filepath.Dir(p) // a VirtIO device stands on its card
	}
	if !pciPlace.MatchString(filepath.Base(p)) {
		return ""
	}
	id := func(file string) string {
		return strings.TrimPrefix(strings.TrimSpace(readSmall(filepath.Join(p, file))), "0x")
	}
	return filepath.Base(p) + " " + id("vendor") + ":" + id("device")
}

// below: the interfaces that name is made of, in order (a bond's or a
// team's cards, a bridge's ports, what a VLAN is on). A tunnel is made of
// nothing: its addresses (a cluster's inner network) are not the card's.
func (s nicStack) below(name string) []string {
	switch s.kind(name) {
	case "vxlan", "geneve":
		return nil
	}
	var out []string
	seen := map[string]bool{name: true}
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, n := range strings.Fields(readSmall(s.sys(name, "bonding/slaves"))) {
		add(n)
	}
	for _, pat := range []string{"brif/*", "lower_*"} {
		l, _ := filepath.Glob(s.sys(name, pat))
		sort.Strings(l)
		for _, p := range l {
			add(strings.TrimPrefix(filepath.Base(p), "lower_"))
		}
	}
	// Kernels before 3.15 have no lower_ links.
	for _, l := range strings.Split(readSmall(filepath.Join(s.root, "proc/net/vlan", name)), "\n") {
		if d := strings.TrimPrefix(l, "Device:"); d != l {
			add(strings.TrimSpace(d))
		}
	}
	return out
}

// cards: the network cards under name, in order.
func (s nicStack) cards(name string, depth int) []string {
	if s.card(name) {
		return []string{name}
	}
	var out []string
	if depth < 8 {
		for _, n := range s.below(name) {
			for _, c := range s.cards(n, depth+1) {
				if !containsStr(out, c) {
					out = append(out, c)
				}
			}
		}
	}
	return out
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// bond: the bond or team a card is in ("" none).
func (s nicStack) bond(card string) string {
	t, err := os.Readlink(s.sys(card, "master"))
	if err != nil {
		return ""
	}
	m := filepath.Base(t)
	if s.bonds(m) {
		return m
	}
	return ""
}

// bonds: name is a bond or a team.
func (s nicStack) bonds(name string) bool {
	_, err := os.Stat(s.sys(name, "bonding"))
	return err == nil || s.kind(name) == "team"
}

// kind: what the kernel calls an interface that is no plain card ("vlan",
// "bridge", "vxlan"; "" when it does not say).
func (s nicStack) kind(name string) string {
	for _, l := range strings.Split(readSmall(s.sys(name, "uevent")), "\n") {
		if v := strings.TrimPrefix(l, "DEVTYPE="); v != l {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// vlans reads /proc/net/vlan/config: "eth0.20        | 20  | eth0".
func (s nicStack) vlans() map[string]int {
	out := map[string]int{}
	for _, l := range strings.Split(readSmall(filepath.Join(s.root, "proc/net/vlan/config")), "\n") {
		if f := strings.Split(l, "|"); len(f) == 3 {
			if id, err := strconv.Atoi(strings.TrimSpace(f[1])); err == nil {
				out[strings.TrimSpace(f[0])] = id
			}
		}
	}
	return out
}

// tag: the VLAN whose number the frames of name have on the card below it, 0 for none. two:
// they have a second one inside.
func (s nicStack) tag(name string, depth int) (id int, two bool) {
	if s.card(name) || depth > 8 {
		return 0, false
	}
	for _, n := range s.below(name) {
		if len(s.cards(n, depth+1)) == 0 {
			continue
		}
		id, two = s.tag(n, depth+1)
		if v := s.vlan[name]; v != 0 && id != 0 {
			return id, true
		} else if v != 0 {
			return v, false
		}
		return id, two
	}
	return 0, false
}

// shared: name is a port of a bridge or of Open vSwitch, which are there for the VMs and
// containers of this machine, running now or not.
func (s nicStack) shared(name string) bool {
	_, err := os.Stat(s.sys(name, "brport"))
	to, _ := os.Readlink(s.sys(name, "master"))
	return err == nil || filepath.Base(to) == "ovs-system"
}

// ownMAC: the address a card in a bond was built with. The kernel shows the
// bond's for it.
func (s nicStack) ownMAC(card, bond string) string {
	if s.perm != nil {
		if m := s.perm(card); m != "" {
			return m
		}
	}
	at := ""
	for _, l := range strings.Split(readSmall(filepath.Join(s.root, "proc/net/bonding", bond)), "\n") {
		if v := strings.TrimPrefix(l, "Slave Interface:"); v != l {
			at = strings.TrimSpace(v)
		}
		if v := strings.TrimPrefix(l, "Permanent HW addr:"); v != l && at == card {
			return strings.ToLower(strings.TrimSpace(v))
		}
	}
	return ""
}

// nics lists the cards among ifs, each with the address of its own, and
// credits the addresses of what is built on cards to the first card below
// it, with the VLAN whose number their frames carry there. notes: which cards
// form which bond.
func (s nicStack) nics(ifs []netIf) (out []inventory.NIC, notes []string) {
	s.vlan = s.vlans()
	tags, others := map[string][]int{}, map[string]bool{}
	for _, i := range ifs {
		tagged, shared := s.vlan[i.name] != 0 && !i.down, s.shared(i.name)
		if !tagged && !shared {
			continue
		}
		id, _ := s.tag(i.name, 0)
		for _, c := range s.cards(i.name, 0) { // of a bond every one: any of them may carry the frames
			if tagged {
				tags[c] = append(tags[c], id)
			}
			others[c] = others[c] || shared && id == 0 // else theirs is the VLAN of that interface
		}
	}
	at := map[string]int{}
	for _, i := range ifs {
		if !s.card(i.name) {
			continue
		}
		n := inventory.NIC{Name: i.name, MAC: i.mac, Addrs: append([]string(nil), i.addrs...), Gateway: i.gw, DHCP: i.leased,
			Within: &inventory.Within{Tagged: inventory.VLANList(tags[i.name]...), Others: others[i.name]}}
		if b := s.bond(i.name); b != "" {
			if m := s.ownMAC(i.name, b); m != "" && m != i.mac {
				n.MAC, n.UsedMAC = m, i.mac
			}
		}
		at[i.name] = len(out)
		out = append(out, n)
	}
	held := map[string][]string{} // card -> "192.0.2.10/24 on bond0.20"
	for _, i := range ifs {
		cards := s.cards(i.name, 0)
		if s.card(i.name) || len(cards) == 0 || len(i.addrs) == 0 {
			continue
		}
		if k, ok := at[cards[0]]; ok {
			// Not a virtual router's (VRRP), with which the other server answers as well.
			if n := &out[k]; i.mac != "" && i.mac != n.MAC && i.mac != n.UsedMAC && !strings.HasPrefix(i.mac, "00:00:5e:00:") && !containsStr(n.AboveMACs, i.mac) {
				n.AboveMACs = append(n.AboveMACs, i.mac)
			}
			if out[k].Gateway == "" {
				out[k].Gateway = i.gw
			}
			id, two := s.tag(i.name, 0)
			if id != 0 && out[k].Within.On == nil {
				out[k].Within.On = map[string]int{}
			}
			for _, a := range i.addrs {
				if !containsStr(out[k].Addrs, a) {
					out[k].Addrs = append(out[k].Addrs, a)
					if id != 0 {
						out[k].Within.On[strings.SplitN(a, "/", 2)[0]] = map[bool]int{false: id}[two]
					}
				}
				if !strings.HasPrefix(a, "fe80:") {
					held[cards[0]] = append(held[cards[0]], a+" on "+i.name)
				}
			}
			if out[k].DHCP == "" {
				out[k].DHCP = i.leased
			}
		}
	}
	for _, i := range ifs {
		if !s.bonds(i.name) {
			continue
		}
		cards := s.cards(i.name, 0)
		if len(cards) == 0 {
			continue
		}
		kind := "bond"
		if m := strings.Fields(readSmall(s.sys(i.name, "bonding/mode"))); len(m) > 0 {
			kind = "bond, " + m[0]
		}
		line := fmt.Sprintf("network cards %s form %s (%s)", strings.Join(cards, ", "), i.name, kind)
		if h := held[cards[0]]; len(h) > 0 {
			if n := len(h); n > 8 {
				h = append(h[:6], fmt.Sprintf("+%d", n-6))
			}
			line += ". Its addresses: " + strings.Join(h, ", ")
		}
		notes = append(notes, line+". The new VM keeps the bond. When it gets more than one of these cards, put them on the same network")
	}
	return out, notes
}
