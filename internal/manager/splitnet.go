package manager

// Networks that do not leave their host.
//
// The machines on a port group whose switch has no uplink, or on an internal or private
// switch of Hyper-V, reach each other because they are on one host. A wave that takes some
// of them parts them: the new VMs are in a network of the destination, the others are still
// on the old host, and nothing leads from one to the other. The platform says which networks
// these are, and its list of VMs who is on them, also those that nobody has added. So the
// wave's page names them before its night.
//
// Nothing is said of a network that the platform does not call closed: a VLAN that both
// sides carry parts nobody. One that is closed in another way (an isolated network of Cloud
// Director, a segment of NSX) looks like an open one in that list.

import (
	"fmt"
	"sort"
	"time"
)

// splitNet: networks inside one host, their machines in a wave, and those that run on the
// old platform and are not in it.
type splitNet struct {
	Host     string    `json:"host"`
	Networks []string  `json:"networks"`
	Here     []string  `json:"here"`
	Away     []stayOff `json:"away"`
}

type stayOff struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`   // of its migration; "": nobody has added it
	Wave string `json:"wave,omitempty"` // the one it is in
}

// lastListed: the VMs of c as its platform listed them last. It is asked, beside this, only
// where there is no list, or one of yesterday. m.mu held.
func (m *Manager) lastListed(c *Connection) []vmRow {
	if c.Kind == "hyperv" { // its host sends them by itself
		_, n := m.collectorOf(c)
		if h := collectorStatus(n).Host; h != nil {
			return hostRows(c.Name, h, c.MemMost)
		}
		return nil
	}
	m.lists.mu.Lock()
	l := m.lists.m[c.Name]
	m.lists.mu.Unlock()
	if l == nil {
		m.oldList(c.Name, oldOpened, m.now())
		return nil
	}
	m.oldList(c.Name, 24*time.Hour, m.now())
	return l.Rows
}

// splitNets: the networks of which wave takes only some of the machines, nil for none. sees:
// the machines that an account is told of (nil: all, also those that nobody has added).
// m.mu held.
func (m *Manager) splitNets(wave string, sees func(*Job) bool) []*splitNet {
	from := map[string]bool{}
	for _, j := range m.Jobs {
		if j.Wave == wave && j.State != "done" && j.Origin != nil && m.Conns[j.Origin.Connection] != nil {
			from[j.Origin.Connection] = true
		}
	}
	var out []*splitNet
	same := map[string]*splitNet{} // two networks that part the same machines are said once
	for conn := range from {
		on := map[[2]string][]*vmRow{} // by host and network
		rows := m.lastListed(m.Conns[conn])
		for i := range rows {
			v := &rows[i]
			if v.Origin == nil || len(v.Origin.Carries) != len(v.Origin.Networks) {
				continue
			}
			for k, has := range v.Origin.Carries {
				at := [2]string{v.Origin.Host, v.Origin.Networks[k]}
				if l := on[at]; has != nil && has.Inside && (len(l) == 0 || l[len(l)-1] != v) {
					on[at] = append(l, v)
				}
			}
		}
		if len(on) == 0 {
			continue
		}
		added := m.addedOf(conn)
		for at, vs := range on {
			s := &splitNet{Host: at[0], Networks: []string{at[1]}}
			for _, v := range vs {
				j, runs := m.Jobs[added[v.Ref]], powerSays(v.Power) == "on"
				switch {
				case j == nil:
					if runs && sees == nil {
						s.Away = append(s.Away, stayOff{Name: v.Name})
					}
				case sees != nil && !sees(j) || !runs && j.State != "done" || !contains(cardNets(j, m.Nodes[j.SourceNode], v.Origin).Networks, at[1]):
					// Not to be told of, off, or its new VM has no card for this network.
				case j.Wave == wave:
					s.Here = append(s.Here, j.Name)
				case j.State != "done" && j.State != "cutover":
					s.Away = append(s.Away, stayOff{j.Name, j.ID, j.Wave})
				}
			}
			if len(s.Here) == 0 || len(s.Away) == 0 {
				continue
			}
			sort.Strings(s.Here)
			sort.Slice(s.Away, func(a, b int) bool { return s.Away[a].Name < s.Away[b].Name })
			k := fmt.Sprint(conn, s.Host, s.Here, s.Away)
			if is := same[k]; is != nil {
				is.Networks = append(is.Networks, at[1])
				sort.Strings(is.Networks)
				continue
			}
			same[k] = s
			out = append(out, s)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Host != out[b].Host {
			return out[a].Host < out[b].Host
		}
		return out[a].Networks[0] < out[b].Networks[0]
	})
	return out
}
