package source

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"hcimig/internal/inventory"
)

// netSets: where a Linux keeps the settings of its interfaces.
var netSets = []string{
	"etc/sysconfig/network-scripts/ifcfg-*", "etc/sysconfig/network/ifcfg-*", // Red Hat, SUSE
	"etc/netplan/*.yaml", "etc/network/interfaces", "etc/network/interfaces.d/*",
	"etc/NetworkManager/system-connections/*", "etc/systemd/network/*",
	"etc/rc.local", "etc/rc.d/rc.local",
}

var (
	setAside = regexp.MustCompile(`(~|\.(bak|old|orig|save|rpm\w+|dpkg-\w+))$`)
	setNote  = regexp.MustCompile(`(?m)^\s*[#;].*$`)
	setOff   = regexp.MustCompile(`(?mi)^\s*(onboot=["']?no|startmode=["']?(off|manual)|autoconnect=false)`)
	// A card that has settings of its own.
	setCard = regexp.MustCompile(`(?mi)^\s*(iface\s+([^l\s]|l[^o\s])|device=([^l\s]|l[^o\s])|ethernets:|\[network\]|\[(802-3-)?ethernet\]|type=(802-3-)?ethernet)`)
	// A VLAN: by its number, by the name of its interface (eth0.20, vlan20), in a command.
	setVLAN = regexp.MustCompile(`(?mi)^\s*vlan[-_]id[=\s]\s*["']?(\d+)|^\s*(?:iface\s+|device=["']?)(?:\S+\.|vlan)0*(\d+)\b|` +
		`^\s*\[vlan\][^\[]*?\n\s*id\s*=\s*(\d+)|\bvconfig\s+add\s+\S+\s+(\d+)|\btype\s+vlan\b.*\sid\s+(\d+)`)
	setPlan = regexp.MustCompile(`\bid:\s*["']?(\d+)`) // of netplan, where it has VLANs
	// A bridge, or another way for others to be on the network of a card.
	setOthers = regexp.MustCompile(`(?mi)^\s*(bridge[-_]ports[=\s]|bridge=|bridges:|\[(bridge|macvlan|ovs-bridge)\]|kind=(bridge|macvlan)|macvlan=|ovs[-_]|type=["']?ovs)`)
)

// settingsWithin: what the settings on the disk at root say of the VLANs of that Linux and of
// others behind its cards (of a running one nicStack reads what is in effect). nil: they name
// no card, so nothing can be said: it keeps its settings elsewhere, or has none.
func settingsWithin(root string) *inventory.Within {
	w, known, ids := &inventory.Within{}, false, []int(nil)
	for _, p := range netSets {
		files, _ := filepath.Glob(filepath.Join(root, p))
		for _, f := range files {
			text := setNote.ReplaceAllString(readSmall(InRoot(root, strings.TrimPrefix(f, root), false)), "")
			if name := filepath.Base(f); strings.HasPrefix(name, "ifcfg-") {
				text = "DEVICE=" + strings.TrimPrefix(name, "ifcfg-") + "\n" + text // SUSE has it in the name only
			}
			if setAside.MatchString(f) || setOff.MatchString(text) {
				continue
			}
			said := setVLAN.FindAllStringSubmatch(text, -1)
			if strings.Contains(text, "vlans:") {
				said = append(said, setPlan.FindAllStringSubmatch(text, -1)...)
			}
			for _, m := range said {
				if id, err := strconv.Atoi(strings.Join(m[1:], "")); err == nil {
					ids = append(ids, id)
				}
			}
			known = known || len(said) > 0 || setCard.MatchString(text)
			w.Others = w.Others || setOthers.MatchString(text)
		}
	}
	if !known {
		return nil
	}
	w.Tagged = inventory.VLANList(ids...)
	return w
}
