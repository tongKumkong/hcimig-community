package manager

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// What the network of a card lets through (inventory.Carries): the one it has on the
// source against the one chosen for the new VM. Where the second lets less through, the
// copy is whole and the new VM answers on one address, and all behind the others is gone.

// The first words of what is said about a machine's networks (netLines), which the page
// knows it by.
const (
	togetherSaid = "on the source these network cards are in different networks: "
	oneSaid      = "on the source the network card "
	usesSaid     = "the system uses tagged VLANs on these network cards: "
	taggedSaid   = "on the source these network cards get tagged VLANs: "
	trunkSaid    = "these network cards are in one VLAN on the source and get a trunk on the new VM: "
)

// netLines: what is said in the check before starting about the networks that the new VM's
// cards get. m.mu held.
func (m *Manager) netLines(j *Job, mach *inventory.Machine) []string {
	out := []string{}
	if l := m.cardsTogether(j, mach); l != "" {
		out = append(out, l)
	}
	return append(append(out, m.lessThrough(j, mach)...), m.oneAddrLines(j, mach)...)
}

// sayNets says that anew when the target of j was changed. The log keeps what was said
// before; the page shows what holds now, which is j.NetSaid. m.mu held.
func (m *Manager) sayNets(j *Job) {
	now, was := []string{}, j.NetSaid
	if conn, tenant, pool := m.scpPlaceOf(j); was != nil && pool != "" && m.scpc.place(conn, tenant, pool) == nil {
		return // this manager was started again and has not read SCP yet (scpNetsRead)
	}
	if n := m.Nodes[j.SourceNode]; n != nil && n.Machine != nil {
		now = m.netLines(j, jobMachine(j, n.Machine))
	}
	j.NetSaid = &now
	for _, l := range now {
		if was == nil || !contains(*was, l) {
			j.logStep(trace.Warn, "preflight", "", "preflight: "+l, nil)
		}
	}
}

// givenOnSource: what the source's networks hand to the cards of mach, the machine as the
// job has it; nil: its platform does not say. m.mu held.
func (m *Manager) givenOnSource(j *Job, mach *inventory.Machine) []*inventory.Carries {
	out := make([]*inventory.Carries, len(mach.NICs))
	o := cardNets(j, m.Nodes[j.SourceNode], j.Origin)
	for i, n := range mach.NICs {
		if out[i] = n.Carries; out[i] == nil && o != nil && len(o.Carries) == len(out) {
			out[i] = o.Carries[i]
		}
	}
	return out
}

// newNet is a network that a card of the new VM can get: its name, and what it hands to the
// card; nil: the platform does not say, or was not asked yet.
type newNet struct {
	name    string
	carries *inventory.Carries
}

// hciNetsRead keeps what the networks of an HCI hand to a card, as a check of it or a choice of
// a network has read it, and says anew what it changes for the machines that go there.
func (m *Manager) hciNetsRead(conn string, nets map[string]*inventory.Carries) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if reflect.DeepEqual(m.hciNets[conn], nets) {
		return
	}
	if m.hciNets == nil {
		m.hciNets = map[string]map[string]*inventory.Carries{}
	}
	m.hciNets[conn] = nets
	for _, j := range m.Jobs {
		if d := m.Dests[j.Destination]; d != nil && d.Params["connection"] == conn && j.State != "cutover" && j.State != "done" {
			m.sayNets(j)
		}
	}
	m.save()
}

// scpPlaceOf: the place on an SCP that the new VM of j goes to; no pool: to none. m.mu held.
func (m *Manager) scpPlaceOf(j *Job) (conn, tenant, pool string) {
	if t := j.Target; t != nil && t.Pool != "" {
		return t.SCP, t.Tenant, t.Pool
	}
	if d := m.Dests[j.Destination]; d != nil {
		return d.Params["connection"], "", d.Params["pool"]
	}
	return "", "", ""
}

// scpNetsRead is hciNetsRead for a place on an SCP: was is what was read before, nil for
// nothing. Not with m.mu held.
func (m *Manager) scpNetsRead(conn, tenant, pool string, was, is *scpPlace) {
	if was != nil && reflect.DeepEqual(was.Networks, is.Networks) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.Jobs {
		if c, t, p := m.scpPlaceOf(j); c == conn && t == tenant && p == pool && j.State != "cutover" && j.State != "done" {
			m.sayNets(j)
		}
	}
	m.save()
}

// givenOnNew: the network that card i of the new VM gets; there: all that it could get in that
// place. m.mu held.
func (m *Manager) givenOnNew(j *Job, i int) (gets newNet, there func() []newNet) {
	there = func() []newNet { return nil }
	d, t := m.Dests[j.Destination], j.Target
	if d == nil || d.Driver == "manual" {
		return gets, there
	}
	conn, tenant, pool, id := d.Params["connection"], "", d.Params["pool"], d.Params["network"]
	if t != nil && i < len(t.Cards) && t.Cards[i].Network != "" {
		id = t.Cards[i].Network
		if t.Pool != "" {
			conn, tenant, pool = t.SCP, t.Tenant, t.Pool
		}
	}
	if pool != "" && id != "" {
		if pl := m.scpc.place(conn, tenant, pool); pl != nil {
			if n, ok := findNetwork(pl.Networks, id); ok {
				return newNet{n.Label(), n.Carries}, func() (l []newNet) {
					for _, n := range pl.Networks {
						l = append(l, newNet{n.Label(), n.Carries})
					}
					return l
				}
			}
		}
	}
	gets.name = firstOf(m.netName(j, id), j.Destination)
	nets := m.hciNets[conn]
	for n, k := range nets {
		if strings.EqualFold(n, id) {
			gets.carries = k
		}
	}
	return gets, func() (l []newNet) {
		for n, k := range nets {
			l = append(l, newNet{n, k})
		}
		sort.Slice(l, func(a, b int) bool { return l[a].name < l[b].name })
		return l
	}
}

// lacks: cards that have tagged VLANs on the source and get a network that is not known to let
// them through.
type lacks struct {
	had     []string // each with its VLANs: "eth0 (10, 100-319)"
	no, ask []string // each with its new network: it does not let them through; it is not known
	none    bool     // no network there does
}

// put takes the card in if it is one, which it says.
func (l *lacks) put(card, vlans string, gets newNet, there func() []newNet) bool {
	name := fmt.Sprintf(`%s ("%s")`, card, gets.name)
	switch k := gets.carries; {
	case k == nil:
		l.ask = append(l.ask, name)
	case k.Lets(vlans):
		return false
	default:
		l.no = append(l.no, name)
		l.none = l.none || len(those(there(), func(k *inventory.Carries) bool { return k.Lets(vlans) })) == 0
	}
	l.had = append(l.had, card+vlansOf(vlans))
	return true
}

// said: that with what to do. ifUsed: "" where the system is known to use them; byHand: a
// person makes the new VM.
func (l *lacks) said(head, ifUsed string, byHand bool) []string {
	if len(l.had) == 0 {
		return nil
	}
	do := func(s string) string { return ". " + upperFirst(ifUsed+s) }
	s := head + strings.Join(l.had, ", ")
	switch {
	case byHand:
		s += do("connect the new VM to a network that lets them through, too")
	case len(l.no) > 0:
		s += ". The network chosen for the new VM does not let all of them through: " + strings.Join(l.no, ", ")
		if l.none {
			s += do(`make a port group of the type "trunk" for them first and choose it under "Change where it goes"`)
		} else {
			s += do(`choose one that does under "Change where it goes"`)
		}
	}
	if len(l.ask) > 0 && !byHand {
		s += do("the network of the new VM has to let them through, too: " + strings.Join(l.ask, ", "))
	}
	return []string{s}
}

// those: the names of the networks that are known to fit.
func those(l []newNet, fits func(*inventory.Carries) bool) (out []string) {
	for _, n := range l {
		if n.carries != nil && fits(n.carries) {
			out = append(out, `"`+n.name+`"`)
		}
	}
	return out
}

// lessThrough: cards whose network on the source hands them more than the one they get on the
// new VM does: what the system uses of it, and where nobody knows that, what it may use. m.mu
// held.
func (m *Manager) lessThrough(j *Job, mach *inventory.Machine) []string {
	byHand := m.driverName(j) == "manual"
	var uses, gets lacks
	var trunk, same []string
	for i, was := range m.givenOnSource(j, mach) {
		card, in := mach.NICs[i].Name, mach.NICs[i].Within
		net, there := m.givenOnNew(j, i)
		// What the system uses is all there is to know, unless its VLANs do not reach it today.
		known := in != nil && (in.Tagged == "" || was == nil || was.Lets(in.Tagged))
		short := known && in.Tagged != "" && uses.put(card, in.Tagged, net, there)
		if !short && was != nil && was.Tagged != "" && (!known || in.Others) && !byHand {
			gets.put(card, was.Tagged, net, there)
		}
		if k := net.carries; was != nil && was.Tagged == "" && was.VLAN > 0 && k != nil && k.Tagged != "" && k.VLAN != was.VLAN {
			// Only where a network for that VLAN is there: else the trunk may end on a port of
			// the switch outside that puts its frames into the VLAN.
			if l := those(there(), func(k *inventory.Carries) bool { return k.Tagged == "" && k.VLAN == was.VLAN }); len(l) > 0 {
				trunk = append(trunk, fmt.Sprintf(`%s (VLAN %d, "%s")`, card, was.VLAN, net.name))
				for _, n := range l {
					if !contains(same, n) {
						same = append(same, n)
					}
				}
			}
		}
	}
	out := append(uses.said(usesSaid, "", byHand), gets.said(taggedSaid, "If the system uses them (a router, a firewall, a host of VMs), ", byHand)...)
	if len(trunk) > 0 {
		if n := len(same); n > 4 {
			same = append(same[:3], fmt.Sprintf("+%d", n-3))
		}
		out = append(out, trunkSaid+strings.Join(trunk, ", ")+`. Choose the network with the same VLAN under "Change where it goes": `+strings.Join(same, ", "))
	}
	return out
}

// vlansOf is a list of VLANs in brackets behind the name of a card; "" where it is not
// known which they are.
func vlansOf(list string) string {
	if list == inventory.SomeVLANs {
		return ""
	}
	return " (" + inventory.VLANsText(list) + ")"
}

// mappedNet is one network of the machines that a rule takes.
type mappedNet struct {
	Name string `json:"name"`
	VMs  int    `json:"vms"`
	// Carries: null where it is not known, or where two networks have this name.
	Carries *inventory.Carries `json:"carries,omitempty"`
}

// hMappingNets: POST /api/mappings/networks {"match": {...}}: the networks of the machines
// that a rule with this match takes, or of those chosen for a batch ("connection" with
// "refs" or "select"), so that nobody has to type their names. From the VM lists in
// memory; a connection without one is asked. unread: those that gave none.
func (m *Manager) hMappingNets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var in struct {
		Match      MappingMatch `json:"match"`
		Connection string       `json:"connection"`
		Refs       []string     `json:"refs"`
		Select     *BatchSelect `json:"select"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&in); err != nil {
		fail(w, 400, err)
		return
	}
	takes := func(*vmRow) bool { return true }
	if a := acctOf(r); in.Connection == "" && a != nil && a.Role != RoleAdmin {
		fail(w, 403, fmt.Errorf("your account %s may not see the networks of a mapping rule", a.Name))
		return
	} else if in.Connection != "" {
		m.mu.Lock()
		c := m.Conns[in.Connection]
		known := c != nil && (a == nil || a.Role == RoleAdmin || m.connIn(a, c.Name))
		m.mu.Unlock()
		if !known {
			fail(w, 404, fmt.Errorf("no connection called %q", in.Connection))
			return
		}
		in.Match = MappingMatch{Connection: in.Connection}
		refs := map[string]bool{}
		for _, r := range in.Refs {
			refs[r] = true
		}
		takes = func(v *vmRow) bool { return refs[v.Ref] || in.Select != nil && in.Select.filter().match(v, "") }
	}
	rule, unread := &MappingRule{Match: in.Match}, []string{}
	m.mu.Lock()
	var cs []*Connection
	for _, c := range m.Conns {
		named := strings.EqualFold(in.Match.Connection, c.Name)
		if connKinds[c.Kind] == nil || in.Match.Connection != "" && !named || c.Kind == "hci" && !named ||
			in.Match.Site != "" && !strings.EqualFold(in.Match.Site, m.connSite(c)) {
			continue
		}
		if at, _ := m.listedAt(c.Name); at.IsZero() && c.Kind != "hyperv" && !m.canList(c) {
			unread = append(unread, c.Name) // it waits for a person to sign in
			continue
		}
		cs = append(cs, c)
	}
	m.mu.Unlock()
	lists := make([]*listing, len(cs))
	var wg sync.WaitGroup
	for i := range cs {
		wg.Add(1)
		go func(i int) { defer wg.Done(); lists[i], _ = m.listConn(cs[i], 24*time.Hour) }(i)
	}
	wg.Wait()

	nets := map[string]*mappedNet{} // in lower case, as cardsFor compares them
	take := func(o *Origin, name string) {
		if o == nil || !rule.matches(o, name) {
			return
		}
		here := map[string]bool{}
		for i, n := range o.Networks {
			k := strings.ToLower(n)
			if n == "" {
				continue
			}
			var has *inventory.Carries
			if i < len(o.Carries) {
				has = o.Carries[i]
			}
			x := nets[k]
			if x == nil {
				x = &mappedNet{Name: n, Carries: has}
				nets[k] = x
			} else if x.Carries != nil && (has == nil || *has != *x.Carries) {
				x.Carries = nil
			}
			if !here[k] {
				here[k] = true
				x.VMs++
			}
		}
	}
	read := map[string]*listing{}
	for i, l := range lists {
		if l == nil {
			unread = append(unread, cs[i].Name)
			continue
		}
		read[cs[i].Name] = l
		for k := range l.Rows {
			if v := &l.Rows[k]; takes(v) {
				take(v.Origin, v.Name)
			}
		}
	}
	m.mu.Lock()
	for _, n := range m.Nodes { // machines with an agent, and those of a connection that gave no list
		if n.Kind == "agent" && n.Machine != nil && in.Connection == "" && (n.Conn == "" || read[n.Conn] == nil) {
			take(n.Origin, n.Name)
		}
	}
	m.mu.Unlock()
	out := make([]*mappedNet, 0, len(nets))
	for _, x := range nets {
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	sort.Strings(unread)
	writeJSON(w, 200, map[string]interface{}{"networks": out, "unread": unread})
}
