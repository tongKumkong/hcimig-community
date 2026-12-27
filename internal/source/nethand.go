package source

// What of this machine's network somebody set by hand and no setting brings back: an IP
// address ("ip addr add"), a route ("ip route add", "route add" without -p). It is in effect
// until the next start, and a migration is one: the new VM cannot be reached at that address,
// or does not reach that network, years after anybody typed it.

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"hcimig/internal/inventory"
)

// netFiles: where a Linux, or somebody on it, writes down addresses and routes: the settings
// of its network, what runs at its start and by the clock, what moves an address between
// machines, VPNs.
var netFiles = []string{
	"etc/sysconfig/network*", "etc/sysconfig/network*/*", "etc/sysconfig/static-routes", // Red Hat, SUSE
	"etc/netplan/*", "run/netplan/*", "lib/netplan/*", "usr/lib/netplan/*",
	"etc/network/*", "etc/network/*/*", "run/network/*",
	"etc/NetworkManager/*/*", "run/NetworkManager/system-connections/*", "usr/lib/NetworkManager/system-connections/*",
	"etc/systemd/network/*", "etc/systemd/network/*/*", "run/systemd/network/*", "usr/lib/systemd/network/*",
	"etc/conf.d/*", "etc/local.d/*", "etc/wicked/*", "etc/connman/*", "var/lib/connman/*/settings",
	"etc/rc.local", "etc/rc.d/rc.local", "etc/init.d/*", "etc/systemd/system/*", "etc/systemd/system/*/*.conf",
	"etc/crontab", "etc/cron.*/*", "var/spool/cron/*", "var/spool/cron/crontabs/*", "etc/profile.d/*",
	"etc/keepalived/*", "etc/ha.d/*", "etc/ucarp/*", "etc/ppp/*", "etc/openvpn/*", "etc/openvpn/*/*", "etc/wireguard/*", "etc/ipsec*", "etc/swanctl/*/*",
	"etc/quagga/*", "etc/frr/*", "etc/bird*", "etc/dhcp/*", "etc/dhclient*", "etc/kubernetes/*", "etc/kubernetes/*/*",
	"usr/local/bin/*", "usr/local/sbin/*", "root/*.sh",
}

const (
	netFileMost  = 256 << 10 // a file larger than that is no setting
	netFilesMost = 3000
)

// named: paths in what runs at the start: a script that lies elsewhere.
var pathNamed = regexp.MustCompile(`/(?:opt|srv|home|root|usr/local|var/lib|data|app)/[\w./+@-]+`)

// netWords: every address that those files name, and every network with its length.
func netWords(root string) map[string]bool {
	words, seen := map[string]bool{}, map[string]bool{}
	read := func(file string) string {
		if st, err := os.Stat(file); err != nil || !st.Mode().IsRegular() || st.Size() > netFileMost || seen[file] || len(seen) >= netFilesMost {
			return ""
		}
		seen[file] = true
		b, _ := os.ReadFile(file)
		t := string(b)
		if strings.IndexByte(t, 0) >= 0 { // a program
			return ""
		}
		for _, w := range strings.FieldsFunc(t, func(r rune) bool { return (r < '0' || r > '9') && r != '.' && r != '/' }) {
			if strings.Contains(w, ".") {
				words[strings.Trim(w, "./")] = true
				words[strings.Trim(strings.SplitN(w, "/", 2)[0], ".")] = true
			}
		}
		return t
	}
	for _, p := range netFiles {
		files, _ := filepath.Glob(filepath.Join(root, p))
		for _, f := range files {
			for _, script := range pathNamed.FindAllString(read(f), 50) {
				read(filepath.Join(root, script))
			}
		}
	}
	return words
}

// netByHand names them on a Linux. addrs and routes: what "ip -o -4 addr show" and "ip -4
// route show proto boot" print (boot: whoever adds a route and does not say who he is; the
// kernel's own, a DHCP server's and a routing service's have other names). nics: with the
// router of each card. Said is only what goes over a network card, and nothing where none of
// the files names a fixed address that is in effect: such a system keeps its settings
// somewhere else.
func netByHand(root, addrs, routes string, nics []inventory.NIC) (out []inventory.ByHand) {
	if ofCluster(root) || strings.TrimSpace(addrs) == "" {
		return nil
	}
	s, words, sure, leased, tunnel := nicStack{root: root}, netWords(root), false, map[string]bool{}, false
	type set struct{ dev, ip string }
	var hand []set
	for _, l := range strings.Split(addrs, "\n") { // 2: eth0    inet 192.0.2.10/24 brd 192.0.2.255 scope global dynamic eth0\       valid_lft ...
		f := strings.Fields(l)
		if len(f) < 4 || f[2] != "inet" {
			continue
		}
		dev, ip := strings.SplitN(f[1], "@", 2)[0], strings.SplitN(f[3], "/", 2)[0]
		if len(s.cards(dev, 0)) == 0 {
			tunnel = tunnel || dev != "lo" && len(s.below(dev)) == 0 && s.kind(dev) != "bridge"
			continue
		}
		switch at := net.ParseIP(ip); {
		case at == nil || at.IsLinkLocalUnicast() || at.IsLoopback():
		case strings.Contains(l, " dynamic "):
			leased[dev], sure = true, true
		case words[ip]:
			sure = true
		default:
			hand = append(hand, set{dev, ip})
		}
	}
	if !sure {
		return nil
	}
	for _, h := range hand {
		out = append(out, inventory.ByHand{What: "IP address " + h.ip + " on " + h.dev + ", set by hand", Fix: "add it to the network settings of that card"})
	}
	if nets, _ := filepath.Glob(filepath.Join(root, "etc/cni/net.d/*")); len(nets) > 0 {
		return out // the network of containers sets routes to its other nodes
	}
	usual := theRouter(nics)
	for _, l := range strings.Split(routes, "\n") { // 10.1.0.0/16 via 192.0.2.254 dev eth0 metric 100
		f := strings.Fields(l)
		if len(f) < 3 || strings.HasPrefix(l, " ") {
			continue
		}
		to, via, dev := f[0], "", ""
		for i := 1; i+1 < len(f); i++ {
			switch f[i] {
			case "via":
				via = f[i+1]
			case "dev":
				dev = f[i+1]
			}
		}
		// A card with a lease: its DHCP server may have sent the route. A VPN sets a route to
		// its own server beside the default one.
		if via == "" || len(s.cards(dev, 0)) == 0 || leased[dev] || tunnel && !strings.Contains(to, "/") {
			continue
		}
		switch {
		case to == "default" && !words[via]: // the settings have another router, or none
			out = append(out, inventory.ByHand{What: "default gateway " + via + ", set by hand", Fix: "write it into the network settings"})
		case to != "default" && via != usual && !routeNamed(words, to):
			out = append(out, routeByHand(to, via, "add it to the network settings"))
		}
	}
	return out
}

// theRouter: the one router of this machine, "" when it has several or none. A route through
// it changes nothing: without it the way is the same.
func theRouter(nics []inventory.NIC) string {
	one := ""
	for _, n := range nics {
		if n.Gateway == "" || n.Gateway == one {
			continue
		}
		if one != "" {
			return ""
		}
		one = n.Gateway
	}
	return one
}

func routeByHand(to, via, fix string) inventory.ByHand {
	return inventory.ByHand{What: "route to " + to + " through " + via + ", set by hand", Fix: fix}
}

// routeNamed: one of the files names this network ("10.1.0.0/16"), also shortened ("10.1/16").
func routeNamed(words map[string]bool, to string) bool {
	ip, bits := to, ""
	if i := strings.IndexByte(to, '/'); i >= 0 {
		ip, bits = to[:i], to[i:]
	}
	for short := ip; ; short = strings.TrimSuffix(short, ".0") {
		if words[short+bits] || short == ip && words[ip] {
			return true
		}
		if !strings.HasSuffix(short, ".0") {
			return false
		}
	}
}

// winRoute is a route in effect on a Windows that no part of Windows made itself.
type winRoute struct {
	to   net.IPNet
	via  net.IP
	card string // the GUID of the card's settings
}

// routesByHand names those that Windows does not keep. usual: theRouter. kept: what "netsh
// interface ipv4 show route store=persistent" prints, asked for only when there is a route to
// look for.
func routesByHand(active []winRoute, cards map[string]bool, usual string, kept func() (text string, ok bool)) (out []inventory.ByHand) {
	var has map[string]bool
	for _, r := range active {
		n, _ := r.to.Mask.Size()
		if n == 0 || n == 32 || len(r.via) == 0 || r.via.IsUnspecified() || r.via.String() == usual || r.to.IP.IsMulticast() || !cards[strings.ToLower(r.card)] {
			continue // (the default route is the card's own setting; one address: a VPN's way to its server)
		}
		if has == nil {
			t, ok := kept() // nothing at all where it keeps none
			if !ok {
				return nil
			}
			has = map[string]bool{}
			for _, w := range strings.Fields(t) {
				has[w] = true
			}
		}
		if to := r.to.String(); !has[to] {
			out = append(out, routeByHand(to, r.via.String(), fmt.Sprintf("route -p add %s mask %s %s", r.to.IP, net.IP(r.to.Mask), r.via)))
		}
	}
	return out
}
