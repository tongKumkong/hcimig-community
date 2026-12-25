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
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"hcimig/internal/inventory"
)

// netIf is an interface as the system lists it: a card, or one made of
// others.
type netIf struct {
	name, mac string
	addrs     []string
}

// nicStack reads below root ("/": this machine) what is built on what.
type nicStack struct {
	root string
	perm func(card string) string // the address a card was built with ("": not known)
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
// it. notes: which cards form which bond.
func (s nicStack) nics(ifs []netIf) (out []inventory.NIC, notes []string) {
	at := map[string]int{}
	for _, i := range ifs {
		if !s.card(i.name) {
			continue
		}
		n := inventory.NIC{Name: i.name, MAC: i.mac, Addrs: append([]string(nil), i.addrs...)}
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
			for _, a := range i.addrs {
				if !containsStr(out[k].Addrs, a) {
					out[k].Addrs = append(out[k].Addrs, a)
				}
				if !strings.HasPrefix(a, "fe80:") {
					held[cards[0]] = append(held[cards[0]], a+" on "+i.name)
				}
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
			line += ", which holds " + strings.Join(h, ", ")
		}
		notes = append(notes, line+": the new VM keeps the bond. When it gets more than one of these cards, put them on the same network")
	}
	return out, notes
}
