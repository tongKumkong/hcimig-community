package inventory

import (
	"net"
	"sort"
	"strconv"
	"strings"
)

// Carries is what a network of a platform hands to a card on it, beside its name.
// Two networks can have names that look alike and differ in this. nil: the platform
// does not say.
type Carries struct {
	// VLAN: the network that the card's frames without a number belong to. 0: the
	// platform sets none (or this is a VLAN of the switches outside).
	VLAN int `json:"vlan,omitempty"`
	// Tagged: the VLANs whose frames come and go with their number: AllVLANs, a list
	// ("10,100-319"), or SomeVLANs. "": none, the card is in one network.
	Tagged string `json:"tagged,omitempty"`
	// OtherMACs: frames from and to MAC addresses that are not the card's own pass,
	// too: containers and VMs inside the VM, an address that moves between machines.
	OtherMACs bool `json:"other_macs,omitempty"`
	// Inside: it ends on its host: that host's switch has no way out.
	Inside bool `json:"inside,omitempty"`
}

// Carries.Tagged where every VLAN passes, and where the platform does not say which.
const (
	AllVLANs  = "all"
	SomeVLANs = "some"
)

// Within is what a Linux has on one of its cards beside addresses of its own.
type Within struct {
	// Tagged: the VLANs whose frames it sends and takes with their number ("10,100-319").
	Tagged string `json:"tagged,omitempty"`
	// On: the VLAN of those of the card's addresses (without their length) that are in one.
	// 0: their frames carry two numbers.
	On map[string]int `json:"on,omitempty"`
	// Others: a bridge of this system is on the card, for its VMs or containers. Which VLANs
	// those use is not known.
	Others bool `json:"others,omitempty"`
}

// VLANOf: the VLAN whose number the frames of the card's address a carry; tagged and 0: they
// carry two.
func (n NIC) VLANOf(a string) (vlan int, tagged bool) {
	if n.Within != nil {
		vlan, tagged = n.Within.On[strings.SplitN(a, "/", 2)[0]]
	}
	return vlan, tagged
}

// Untagged is the card with only the addresses whose frames carry no number, and with its
// router where that is among them.
func (n NIC) Untagged() NIC {
	var l []string
	for _, a := range n.Addrs {
		if _, tagged := n.VLANOf(a); !tagged {
			l = append(l, a)
		} else if _, in, err := net.ParseCIDR(a); err == nil && in.Contains(net.ParseIP(n.Gateway)) {
			n.Gateway = ""
		}
	}
	n.Addrs = l
	return n
}

// OnCards: the cards with what the settings on the disk of their system name. Those do not say
// on which card of a VM it is; the platform does where it gives tagged VLANs (tagged) to one only.
func (w *Within) OnCards(l []NIC, tagged func(i int) bool) []NIC {
	if w == nil {
		return l
	}
	none := w.Tagged == "" && !w.Others
	var on []int
	for i := range l {
		if none || len(l) == 1 || tagged != nil && tagged(i) {
			on = append(on, i)
		}
	}
	if !none && len(on) != 1 {
		return l
	}
	l = append([]NIC(nil), l...)
	for _, i := range on {
		l[i].Within = w
	}
	return l
}

const lastVLAN = 4094

// VLANRanges writes VLANs, given as ranges with both ends, as a list in their order.
func VLANRanges(l [][2]int) string {
	l = append([][2]int(nil), l...)
	sort.Slice(l, func(i, j int) bool { return l[i][0] < l[j][0] })
	var out [][2]int
	for _, r := range l {
		if r[0] < 1 {
			r[0] = 1 // 0 is no VLAN: frames without a number
		}
		if r[1] > lastVLAN {
			r[1] = lastVLAN
		}
		if r[0] > r[1] {
			continue
		}
		if n := len(out); n > 0 && r[0] <= out[n-1][1]+1 {
			if r[1] > out[n-1][1] {
				out[n-1][1] = r[1]
			}
			continue
		}
		out = append(out, r)
	}
	if len(out) == 1 && out[0] == [2]int{1, lastVLAN} {
		return AllVLANs
	}
	var w []string
	for _, r := range out {
		s := strconv.Itoa(r[0])
		if r[1] > r[0] {
			s += "-" + strconv.Itoa(r[1])
		}
		w = append(w, s)
	}
	return strings.Join(w, ",")
}

// VLANList is VLANRanges for single VLANs.
func VLANList(ids ...int) string {
	var l [][2]int
	for _, id := range ids {
		l = append(l, [2]int{id, id})
	}
	return VLANRanges(l)
}

// VLANsBut is a list without the VLAN id.
func VLANsBut(list string, id int) string {
	l, _ := ParseVLANs(list)
	var out [][2]int
	for _, r := range l {
		if id >= r[0] && id <= r[1] {
			out = append(out, [2]int{r[0], id - 1}, [2]int{id + 1, r[1]}) // VLANRanges drops an empty one
			continue
		}
		out = append(out, r)
	}
	return VLANRanges(out)
}

// VLANsText is such a list for a person, the end of a long one as a number: "1, 3, 5 +94".
func VLANsText(list string) string {
	w := strings.Split(list, ",")
	if len(w) <= 8 {
		return strings.Join(w, ", ")
	}
	return strings.Join(w[:6], ", ") + " +" + strconv.Itoa(CountVLANs(strings.Join(w[6:], ",")))
}

// ParseVLANs reads such a list, also with spaces, as platforms write it. ok is false
// for a text that is none.
func ParseVLANs(list string) (l [][2]int, ok bool) {
	if strings.EqualFold(strings.TrimSpace(list), AllVLANs) {
		return [][2]int{{1, lastVLAN}}, true
	}
	for _, w := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ';' }) {
		from, to, more := strings.Cut(strings.TrimSpace(w), "-")
		a, err := strconv.Atoi(strings.TrimSpace(from))
		b := a
		if more && err == nil {
			b, err = strconv.Atoi(strings.TrimSpace(to))
		}
		if err != nil || a < 0 || b < a {
			return nil, false
		}
		l = append(l, [2]int{a, b})
	}
	return l, len(l) > 0
}

// PortGroupCarries reads a port group of HCI, as HCI and SCP describe it: kind "access" with
// its VLAN, or "trunk" with those that pass; native: the VLAN of a trunk's frames without a
// number. nil for one that SCP made for its own networks: it is not one to propose for a VM.
func PortGroupCarries(name, kind, vlans string, native int) *Carries {
	l, ok := ParseVLANs(vlans)
	switch {
	case strings.HasPrefix(name, "acmp-"):
	case kind == "trunk":
		k := &Carries{VLAN: native, Tagged: SomeVLANs}
		if ok {
			k.Tagged = VLANRanges(l)
		}
		return k
	case kind == "access" && ok && len(l) == 1 && l[0][0] == l[0][1]:
		return &Carries{VLAN: l[0][0]}
	}
	return nil
}

// CountVLANs: how many VLANs a list names.
func CountVLANs(list string) (n int) {
	l, _ := ParseVLANs(list)
	for _, r := range l {
		n += r[1] - r[0] + 1
	}
	return n
}

// Lets: the frames of all these VLANs pass with their number, as far as it is known.
func (c *Carries) Lets(list string) bool {
	if list == SomeVLANs || c.Tagged == SomeVLANs {
		return c.Tagged != "" && list != ""
	}
	want, ok := ParseVLANs(list)
	if !ok {
		return false
	}
	have, _ := ParseVLANs(c.Tagged)
	for _, w := range want {
		in := false
		for _, h := range have {
			in = in || h[0] <= w[0] && w[1] <= h[1]
		}
		if !in {
			return false
		}
	}
	return true
}
