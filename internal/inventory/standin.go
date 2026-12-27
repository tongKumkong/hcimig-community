package inventory

// Machines that stand in for each other. While this one is off for its cutover,
// another one goes on with its work: a node of the same cluster, or the machine
// that gets the address which moves between the two. A person who does not know
// that takes both off at once; one who is not told that it is meant to be so
// takes it for a fault.
//
// It is read where the software that does it keeps its settings, and on the
// network cards: nothing is asked, started or changed. A database that sends its
// changes to another server is known by its role (Role.Partners).

import (
	"encoding/hex"
	"encoding/xml"
	"io"
	"net"
	"sort"
	"strings"
)

// StandIn is one thing that lets another machine take over from this one.
type StandIn struct {
	Kind string `json:"kind"`
	// Name: what the machines have in common: the cluster's name, the number
	// of a VRRP router.
	Name string `json:"name,omitempty"`
	// With: the other machines, by the names or addresses this one knows them by.
	With []string `json:"with,omitempty"`
	// Addrs: the addresses that go with the work, without the prefix length.
	Addrs []string `json:"addrs,omitempty"`
	// Disks: the machines of the cluster share disks.
	Disks bool `json:"disks,omitempty"`
	// Stop: the service of a Linux cluster that, stopped here, hands the work over.
	Stop string `json:"-"`
}

// StandIn.Kind.
const (
	// StandCluster: cluster software settles between the machines which of them
	// does what, also when one comes back.
	StandCluster = "cluster"
	// StandAddress: an address goes to the other machine when this one is gone.
	StandAddress = "address"
	// StandBalance: all of them have the address at the same time (Windows
	// Network Load Balancing).
	StandBalance = "balance"
	// StandDomain: a domain controller; any other one of its domain (Name) signs
	// the users in as well.
	StandDomain = "domain"
)

const (
	maxStandIns = 16
	maxStandIn  = 64 // names or addresses in one
)

// CleanStandIns: what a machine said of its stand-ins, as far as it can be used:
// addresses that are addresses, names of a line, each once.
func CleanStandIns(l []StandIn) (out []StandIn) {
	for _, s := range l {
		switch s.Kind {
		case StandCluster, StandAddress, StandBalance, StandDomain:
		default:
			continue
		}
		if len(out) == maxStandIns {
			break
		}
		s.Name = cleanName(s.Name)
		var with, addrs []string
		for _, w := range s.With {
			if w = cleanName(w); w != "" && !contains(with, w) && len(with) < maxStandIn {
				with = append(with, w)
			}
		}
		for _, a := range s.Addrs {
			if a = PlainAddr(a); a != "" && !contains(addrs, a) && len(addrs) < maxStandIn {
				addrs = append(addrs, a)
			}
		}
		s.With, s.Addrs = with, addrs
		out = append(out, s)
	}
	return out
}

// SharedAddrs: the addresses that are not this machine's alone.
func SharedAddrs(l []StandIn) (out []string) {
	for _, s := range l {
		for _, a := range s.Addrs {
			if !contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// PlainAddr: an address without its prefix length and card, as Go writes it; ""
// for anything that no machine is reached by.
func PlainAddr(s string) string {
	if i := strings.IndexAny(s, "/%"); i >= 0 {
		s = s[:i]
	}
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil || ip.IsUnspecified() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
		return ""
	}
	return ip.String()
}

// HostKey: a machine's name without the domain that may stand behind it, in lower
// case, or its address as Go writes it: the same for two names that mean one machine.
func HostKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	s, _, _ = strings.Cut(s, ".")
	return s
}

// SameHost: do two names mean one machine?
func SameHost(a, b string) bool {
	a, b = HostKey(a), HostKey(b)
	return a != "" && a == b
}

// others: the machines of a list without this one, sorted. self: its name, and its
// addresses where they are known. all: how many the list names with it. Where it
// is not found among addresses, it is not known which of them is this one: none is
// named.
func others(names []string, self ...string) (out []string, all int) {
	mine, addrs := false, 0
	for _, n := range names {
		if n = strings.TrimSpace(n); n == "" || contains(out, n) {
			continue
		}
		is := false
		for _, s := range self {
			is = is || SameHost(n, s)
		}
		if mine = mine || is; is {
			continue
		}
		if out = append(out, n); net.ParseIP(n) != nil {
			addrs++
		}
	}
	if all = len(out); mine {
		all++
	}
	if !mine && addrs > 0 {
		return nil, all
	}
	sort.Strings(out)
	return out, all
}

// ---------------------------------------------------------------------------
// Windows

const (
	winCluster = `Cluster` // the cluster's own hive, below HKEY_LOCAL_MACHINE while its service runs
	winBalance = winSvc + `\WLBS\Parameters\Interface`
)

// WindowsStandIns: those of a Windows, by its registry. host: its name.
func WindowsStandIns(r Registry, host string) (out []StandIn) {
	if name := regText(r.Value(winCluster, "ClusterName")); name != "" {
		c := StandIn{Kind: StandCluster, Name: name}
		var nodes []string
		for _, n := range r.Keys(winCluster + `\Nodes`) {
			nodes = append(nodes, regText(r.Value(winCluster+`\Nodes\`+n, "NodeName")))
		}
		c.With, _ = others(nodes, host)
		// A disk that only casts a vote holds nothing of the machine's work.
		witness := regText(r.Value(winCluster+`\Quorum`, "Resource"))
		for _, id := range r.Keys(winCluster + `\Resources`) {
			k := winCluster + `\Resources\` + id
			switch strings.ToLower(regText(r.Value(k, "Type"))) {
			case "physical disk":
				c.Disks = c.Disks || !strings.EqualFold(id, witness)
			case "ip address", "ipv6 address":
				c.Addrs = append(c.Addrs, regText(r.Value(k+`\Parameters`, "Address")))
			}
		}
		out = append(out, c)
	}
	for _, id := range r.Keys(winBalance) {
		k := winBalance + `\` + id
		b := StandIn{Kind: StandBalance, Name: regText(r.Value(k, "ClusterName")), Addrs: []string{regText(r.Value(k, "ClusterIPAddress"))}}
		if PlainAddr(b.Addrs[0]) == "" {
			continue // settings of a card that no longer takes part
		}
		// Since Windows Server 2008 all that the cluster shares are listed (seen on
		// 2025). Before, the card's other fixed addresses are the cluster's too, all but
		// the one that is this machine's own.
		if all := regList(r.Value(k, "VirtualIPAddresses")); len(all) > 0 {
			b.Addrs = append(b.Addrs, all...)
		} else if own := PlainAddr(regText(r.Value(k, "DedicatedIPAddress"))); own != "" {
			for _, a := range regList(r.Value(winSvc+`\Tcpip\Parameters\Interfaces\`+id, "IPAddress")) {
				if PlainAddr(a) != own {
					b.Addrs = append(b.Addrs, a)
				}
			}
		}
		out = append(out, b)
	}
	if strings.EqualFold(regText(r.Value(winCtl+`\ProductOptions`, "ProductType")), "LanmanNT") {
		if d := regText(r.Value(winSvc+`\Tcpip\Parameters`, "NV Domain")); d != "" {
			out = append(out, StandIn{Kind: StandDomain, Name: strings.ToLower(d)})
		}
	}
	return CleanStandIns(out)
}

// AddedAddrs: the IPv4 addresses that a card of a Windows has now and that are in
// none of its settings: a program put them there, and the next machine it gives
// them to can be another one. fixed: those of the settings (KeptAddrs, and the
// card's own list); lease: the one from DHCP. nil too where none of the card's
// addresses is in its settings: these are then not understood.
func AddedAddrs(now, fixed []string, lease string) (out []string) {
	known := map[string]bool{PlainAddr(lease): true}
	for _, a := range fixed {
		known[PlainAddr(a)] = true
	}
	understood := false
	for _, a := range now {
		if a = PlainAddr(a); a == "" || net.ParseIP(a).To4() == nil {
			continue
		}
		if known[a] {
			understood = true
		} else {
			out = append(out, a)
		}
	}
	if !understood {
		return nil
	}
	return out
}

// KeptAddrs: the IPv4 addresses that a Windows from Vista on keeps for its next
// start, of all its cards: the names in this table are the card's id (8 bytes) and
// the address (4, and 4 of zero), in hex digits. PowerShell writes some only here.
func KeptAddrs(r Registry) (out []string) {
	for _, n := range r.Names(winCtl + `\Nsi\{eb004a00-9b1a-11d4-9123-0050047759bc}\10`) {
		if len(n) != 32 {
			continue
		}
		if b, err := hex.DecodeString(n[16:24]); err == nil {
			out = append(out, net.IP(b).String())
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Linux

// Keepalived: what the settings of a VRRP program (keepalived.conf, with the files
// it includes) say: one for each address or set of addresses that moves together.
func Keepalived(conf string) (out []StandIn) {
	var in []string // the blocks around the place that is read
	var cur StandIn
	within := func(b string) bool { return len(in) > 0 && strings.HasPrefix(in[len(in)-1], b) }
	for _, l := range strings.Split(conf, "\n") {
		if i := strings.IndexAny(l, "#!"); i >= 0 {
			l = l[:i]
		}
		l = strings.ReplaceAll(strings.ReplaceAll(l, "{", " { "), "}", " } ")
		word := "" // the first word since the line or the block began
		for _, w := range strings.Fields(l) {
			switch {
			case w == "{":
				if word == "vrrp_instance" {
					cur = StandIn{Kind: StandAddress}
				}
				in, word = append(in, word), ""
			case w == "}":
				if len(in) == 0 {
					break
				}
				if within("vrrp_instance") && len(cur.Addrs) > 0 {
					out = append(out, cur)
				}
				in, word = in[:len(in)-1], ""
			case word == "":
				word = w
				if within("virtual_ipaddress") {
					cur.Addrs = append(cur.Addrs, w)
				} else if within("unicast_peer") {
					cur.With = append(cur.With, w)
				}
			case word == "virtual_router_id":
				cur.Name = w
			}
		}
	}
	return CleanStandIns(out)
}

// ClusterFiles are the settings of a Linux cluster, "" for those it does not have.
type ClusterFiles struct {
	Corosync string // corosync.conf: the machines
	CIB      string // Pacemaker's cib.xml: what they run
	Cluster  string // cluster.conf, of older systems: both
}

// LinuxCluster: the cluster that a Linux is a member of, together with others.
// self: its name and its addresses, as far as they are known.
func LinuxCluster(f ClusterFiles, self ...string) (StandIn, bool) {
	c := StandIn{Kind: StandCluster}
	switch {
	case f.Corosync != "" || f.CIB != "":
		c.Stop = "pacemaker"
	case f.Cluster != "":
		c.Stop = "rgmanager"
	}
	var links []string // as corosync has them: by name, or by the address it uses
	at := map[string]string{}
	var in []string // the blocks around the line that is read
	for _, l := range strings.Split(f.Corosync, "\n") {
		l = strings.TrimSpace(l)
		block := ""
		if len(in) > 0 {
			block = in[len(in)-1]
		}
		switch k, v, pair := strings.Cut(l, ":"); {
		case strings.HasPrefix(l, "#"):
		case strings.HasSuffix(l, "{"):
			in, at = append(in, strings.TrimSpace(strings.TrimSuffix(l, "{"))), map[string]string{}
		case l == "}" && len(in) > 0:
			if n := at["name"]; block == "node" && n != "" {
				links = append(links, n)
			} else if block == "node" {
				links = append(links, at["ring0_addr"])
			}
			in = in[:len(in)-1]
		case pair:
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if at[k] = v; block == "totem" && k == "cluster_name" {
				c.Name = v
			}
		}
	}
	var nodes []string
	for _, text := range []string{f.CIB, f.Cluster} {
		d := xml.NewDecoder(strings.NewReader(text))
		d.Strict, d.CharsetReader = false, func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
		kind := "" // of the resource that is read
		for {
			t, err := d.Token()
			if err != nil {
				break
			}
			e, ok := t.(xml.StartElement)
			if !ok {
				continue
			}
			at := map[string]string{}
			for _, a := range e.Attr {
				at[a.Name.Local] = a.Value
			}
			switch e.Name.Local {
			case "cluster":
				c.Name = at["name"]
			case "node":
				nodes = append(nodes, at["uname"])
			case "clusternode":
				nodes = append(nodes, at["name"])
			case "primitive":
				kind = at["type"]
			case "nvpair":
				v := at["value"]
				switch {
				case strings.HasPrefix(kind, "IPaddr") && at["name"] == "ip", kind == "IPv6addr" && at["name"] == "ipv6addr":
					c.Addrs = append(c.Addrs, v)
				case kind == "Filesystem" && at["name"] == "device":
					c.Disks = c.Disks || sharedDevice(v)
				}
			case "ip":
				c.Addrs = append(c.Addrs, at["address"])
			case "fs", "clusterfs":
				c.Disks = c.Disks || sharedDevice(at["device"])
			}
		}
	}
	if len(nodes) == 0 {
		nodes = links
	}
	with, all := others(nodes, self...)
	if c.With = with; all < 2 {
		return StandIn{}, false // set up for this machine alone, or not at all
	}
	return CleanStandIns([]StandIn{c})[0], true
}

// sharedDevice: is a file system that moves between the machines of a cluster on a
// disk they share? Not one from the network, nor one that is mirrored (DRBD).
func sharedDevice(dev string) bool {
	return strings.HasPrefix(dev, "/dev/") && !strings.HasPrefix(dev, "/dev/drbd") || strings.HasPrefix(dev, "UUID=") || strings.HasPrefix(dev, "LABEL=")
}

// Mirrored: the other machines that DRBD mirrors disks of this one to, by the
// settings of its resources (drbd.conf and drbd.d). host: this machine's name.
func Mirrored(conf, host string) []string {
	var clean []string
	for _, l := range strings.Split(conf, "\n") {
		if i := strings.IndexByte(l, '#'); i >= 0 {
			l = l[:i]
		}
		clean = append(clean, l)
	}
	var names []string
	words := strings.Fields(strings.NewReplacer("{", " { ", "}", " } ", ";", " ; ", `"`, "").Replace(strings.Join(clean, "\n")))
	for i := 0; i < len(words); i++ {
		switch words[i] {
		case "on", "hosts": // "on alpha {", "on alpha bravo {", "hosts alpha bravo;"
			for i++; i < len(words) && words[i] != "{" && words[i] != ";"; i++ {
				names = append(names, words[i])
			}
		case "host": // "host alpha address 192.0.2.11:7789;"
			if i+1 < len(words) {
				names = append(names, words[i+1])
			}
		}
	}
	for _, n := range names {
		if SameHost(n, host) {
			with, _ := others(names, host)
			return with
		}
	}
	return nil // settings that were copied here, of other machines
}
