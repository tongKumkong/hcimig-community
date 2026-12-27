package vmware

import (
	"context"
	"sort"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// What the network of each card hands to it beside its name (inventory.Carries): one VLAN
// or many with their numbers, frames of other MAC addresses, and whether it leaves its host.

// cardOn: what a card is connected to: a distributed port group, by its id, or a host's
// port group, by its name.
type cardOn struct {
	group, name string
	host        moRef
	at          string // the host's cluster, or the host itself where it is in none
}

const hostTrunk = 4095 // a host's port group with this VLAN hands on all of them

// ReadCarries fills in Carries of the VMs that ListVMs returned. It asks for each network
// once, however many VMs are on it: for the distributed port groups in use, and for the port
// groups of as few hosts as have those in use. The hosts of a cluster have the same ones, else
// no VM could move between them. What cannot be read stays nil, and the log says why.
func (c *Client) ReadCarries(vms []VMSummary) {
	ctx, cancel := ctxTimeout(5 * time.Minute)
	defer cancel()
	type place struct{ at, name string }
	groups, own := map[string]*inventory.Carries{}, map[place]*inventory.Carries{}
	on := map[string]map[string]bool{} // by host: the names its VMs are on
	at := map[string]string{}
	for i := range vms {
		for _, k := range vms[i].on {
			switch {
			case k.group != "":
				groups[k.group] = nil
			case k.name != "" && k.host.Value != "":
				if on[k.host.Value] == nil {
					on[k.host.Value], at[k.host.Value] = map[string]bool{}, k.at
				}
				on[k.host.Value][k.name] = true
			}
		}
	}
	var ids []string
	for id := range groups {
		ids = append(ids, id)
	}
	err := c.eachOf(ctx, "DistributedVirtualPortgroup", ids, []string{"config.defaultPortConfig"}, func(oc objContent) {
		groups[oc.Ref.Value] = groupCarries(oc.Props["config.defaultPortConfig"])
	})
	if err != nil {
		c.logf("vmware: reading what the distributed port groups carry: %v (left empty)", err)
	}
	// A host that does not answer for itself (disconnected) leaves its cluster to another one.
	hosts := make([]string, 0, len(on))
	for h := range on {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	asked := map[string]bool{}
	for round := 0; round < 3; round++ {
		var ask []string
		will := map[place]bool{}
		for _, h := range hosts {
			if asked[h] {
				continue
			}
			more := false
			for n := range on[h] {
				p := place{at[h], n}
				if own[p] == nil && !will[p] {
					more, will[p] = true, true
				}
			}
			if more {
				ask, asked[h] = append(ask, h), true
			}
		}
		if len(ask) == 0 {
			break
		}
		if err := c.eachOf(ctx, "HostSystem", ask, []string{"config.network.portgroup", "config.network.vswitch"}, func(oc objContent) {
			for n, k := range hostCarries(oc.Props["config.network.portgroup"], oc.Props["config.network.vswitch"]) {
				own[place{at[oc.Ref.Value], n}] = k
			}
		}); err != nil {
			c.logf("vmware: reading what the hosts' port groups carry: %v (left empty)", err)
			break
		}
	}
	for i := range vms {
		v, some := &vms[i], false
		l := make([]*inventory.Carries, len(v.on))
		for n, k := range v.on {
			if l[n] = groups[k.group]; k.group == "" {
				l[n] = own[place{k.at, k.name}]
			}
			some = some || l[n] != nil
		}
		if some {
			v.Carries = l
		}
	}
}

// eachOf asks for these properties of the objects of one type, a hundred in a question.
func (c *Client) eachOf(ctx context.Context, typ string, ids, paths []string, each func(objContent)) error {
	sort.Strings(ids)
	for len(ids) > 0 {
		n := len(ids)
		if n > 100 {
			n = 100
		}
		var objs strings.Builder
		for _, id := range ids[:n] {
			objs.WriteString(objSpec(moRef{Type: typ, Value: id}, false, ""))
		}
		ids = ids[n:]
		if err := c.retrieveEach(ctx, propSpec(typ, paths...)+objs.String(), func(oc objContent) error { each(oc); return nil }); err != nil {
			return err
		}
	}
	return nil
}

// groupCarries reads the port settings of a distributed port group.
func groupCarries(set *node) *inventory.Carries {
	v, k := set.child("vlan"), &inventory.Carries{}
	switch {
	case strings.HasSuffix(v.typ(), "VlanIdSpec"):
		k.VLAN = int(v.int64("vlanId"))
	case strings.HasSuffix(v.typ(), "TrunkVlanSpec"):
		var l [][2]int
		for _, r := range v.children("vlanId") {
			l = append(l, [2]int{int(r.int64("start")), int(r.int64("end"))})
		}
		k.Tagged = inventory.VLANRanges(l)
	default:
		return nil // not told, or a private VLAN, which no other platform has under its number
	}
	// From vSphere 6.7 on macManagementPolicy has the three switches, before securityPolicy.
	if p := set.child("macManagementPolicy"); p != nil {
		k.OtherMACs = p.bool("forgedTransmits") && (p.bool("allowPromiscuous") || p.bool("macLearningPolicy", "enabled"))
	} else if p := set.child("securityPolicy"); p != nil {
		k.OtherMACs = p.bool("forgedTransmits", "value") && p.bool("allowPromiscuous", "value")
	}
	return k
}

// hostCarries reads a host's own port groups, by their names.
func hostCarries(groups, switches *node) map[string]*inventory.Carries {
	out, closed := map[string]*inventory.Carries{}, map[string]bool{}
	if switches != nil {
		for _, s := range switches.Kids {
			closed[s.str("name")] = len(s.children("pnic")) == 0
		}
	}
	if groups == nil {
		return out
	}
	for _, g := range groups.Kids {
		k := &inventory.Carries{VLAN: int(g.int64("spec", "vlanId")), Inside: closed[g.str("spec", "vswitchName")]}
		if k.VLAN == hostTrunk {
			k.VLAN, k.Tagged = 0, inventory.AllVLANs
		}
		s := g.path("computedPolicy", "security")
		k.OtherMACs = s.bool("forgedTransmits") && s.bool("allowPromiscuous")
		out[g.str("spec", "name")] = k
	}
	return out
}
