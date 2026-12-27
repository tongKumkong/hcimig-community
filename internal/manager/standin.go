package manager

// Machines that stand in for each other (inventory/standin.go): while one of them is
// off for its cutover, another one goes on with its work.
//
// A person is told in the Cut over and Plan dialogs, in one sentence: who takes over,
// that this is as it should be, and what to do before, if anything (standInRoles). Of
// a database or a mirrored disk with a second copy elsewhere, where nothing that was
// seen settles between the two which one is in charge, the sentence is another one: the
// take-over has to be switched off, or both take in data (secondCopies).
//
// The address that moves between them is no address of this machine alone. Another
// machine that answers there before the new VM starts is no conflict (addrSort), and
// what looks for the new VM later looks at its own addresses (cutIPs).
//
// One case holds the start of the new VM: the other machine has the address that the
// source had when its cutover began, it has a second copy of the data, and nothing
// settles which of the two is in charge (otherTookOver). What it took in since then is not on
// the new VM.

import (
	"reflect"
	"sort"
	"strings"

	"hcimig/internal/inventory"
)

// standIns: who takes over from a source, by its own word or by that of its copied disks.
func standIns(src *Node) []inventory.StandIn {
	return inventory.CleanStandIns(append(append([]inventory.StandIn(nil), src.Machine.StandIns...), src.SeenStandIns...))
}

// takeStandIns takes over what the source of j says of them. From the start of the
// cutover on it stands as it is: a service that was stopped for the final copy is gone
// from the source's word. Whether anything changed. m.mu held.
func (m *Manager) takeStandIns(j *Job, src *Node) bool {
	if j == nil || src == nil || src.Machine == nil || j.State == "cutover" || j.State == "done" || j.SourceHold != nil {
		return false
	}
	now := standIns(src)
	if len(now) == 0 && len(j.StandIns) == 0 || reflect.DeepEqual(now, j.StandIns) {
		return false
	}
	j.StandIns = now
	return true
}

// standInsFromLook takes them from a look at the copied disks of a source that nothing of
// hcimig runs in. A look that recognised no system says nothing. m.mu held.
func (m *Manager) standInsFromLook(j *Job, src *Node, g *inventory.GuestLook) {
	if src == nil || src.Machine == nil || g.Platform == "" || g.Facts == nil {
		return
	}
	src.SeenStandIns = g.Facts.StandIns
	m.takeStandIns(j, src)
}

// clusterOf: the cluster software among them that settles who is in charge, nil for none.
func clusterOf(l []inventory.StandIn) *inventory.StandIn {
	for i := range l {
		if l[i].Kind == inventory.StandCluster {
			return &l[i]
		}
	}
	return nil
}

// notShared: the addresses of the source of j without those that move between it and
// other machines.
func notShared(j *Job, addrs []string) []string {
	shared := inventory.SharedAddrs(j.StandIns)
	if len(shared) == 0 {
		return addrs
	}
	var out []string
	for _, a := range addrs {
		if !contains(shared, inventory.PlainAddr(a)) {
			out = append(out, a)
		}
	}
	return out
}

// sharedHere: those that the source of j has now, or had when its cutover began. known:
// it says which addresses it has. m.mu held.
func (m *Manager) sharedHere(j *Job, of []string) (here []string, known bool) {
	has := map[string]bool{}
	for _, a := range m.allIPs(j) {
		has[inventory.PlainAddr(a)] = true
	}
	for _, a := range of {
		if has[a] {
			here = append(here, a)
		}
	}
	return here, len(has) > 0
}

// calledHere: names and addresses of other machines, as this manager calls these where it
// knows them and whoever sees src sees them too. m.mu held.
func (m *Manager) calledHere(src *Node, with []string) (out []string) {
	if len(with) == 0 || src == nil {
		return append(out, with...)
	}
	x := m.pairsNow()
	for _, w := range with {
		if n := m.nodeCalled(x, src, w); n != nil && !m.unseen(src, n) {
			w = n.Name
		}
		if !contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// standsWith: the machines that take over by s: those it names, else those that have the
// same address to share. m.mu held.
func (m *Manager) standsWith(src *Node, s inventory.StandIn) []string {
	if len(s.With) > 0 {
		return m.calledHere(src, s.With)
	}
	var out []string
	x := m.pairsNow()
	for _, k := range alikeKeys(s) {
		for _, id := range x.alike[wanSite(src)+"|"+k] {
			if n := m.Nodes[id]; n != nil && n != src && !contains(out, n.Name) && !m.strangers(src, n) && !m.unseen(src, n) {
				out = append(out, n.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// secondCopies: the machines that hold the data of role r of j's machine as well, as far
// as they are known, and whether one of them can take over with nobody to settle which of
// the two is in charge when this one is back. A server that others follow does not always
// know who they are; they do. m.mu held.
func (m *Manager) secondCopies(j *Job, r inventory.Role) (with []string, open bool) {
	src := m.Nodes[j.SourceNode]
	open = inventory.SecondCopy(r)
	switch r.Kind {
	case inventory.RolePostgres, inventory.RoleMySQL, inventory.RoleSQL, inventory.RoleOracle, inventory.RoleMirror:
	default:
		return nil, false
	}
	with = m.calledHere(src, r.With)
	own := m.cutIPs(j)
	for _, id := range m.pairsNow().knows[j.SourceNode] {
		n := m.Nodes[id]
		if n == nil || n.Machine == nil || m.strangers(src, n) || m.unseen(src, n) {
			continue
		}
		for _, o := range m.rolesAt(n) {
			for _, w := range o.With {
				if o.Kind == r.Kind && o.Link == inventory.LinkFollows && contains(own, w) && !contains(with, n.Name) {
					with, open = append(with, n.Name), open || r.Link == "" && r.State != inventory.RoleStopped
				}
			}
		}
	}
	if open && len(with) == 0 {
		for _, s := range j.StandIns {
			with = append(with, m.standsWith(src, s)...)
		}
	}
	sort.Strings(with)
	return with, open && clusterOf(j.StandIns) == nil
}

// otherTookOver: another machine has the shared address ip, the source of j had it when its
// cutover began, and that machine can have taken in data since: which one. m.mu held.
func (m *Manager) otherTookOver(j *Job, ip string) (who string, did bool) {
	if here, _ := m.sharedHere(j, []string{ip}); len(here) == 0 {
		return "", false
	}
	for _, r := range rolesOf(j) {
		if with, open := m.secondCopies(j, r); open {
			return andList(with), true
		}
	}
	return "", false
}

// standInRoles: what the Cut over dialog says of who takes over while the source of j is
// off. m.mu held.
func (m *Manager) standInRoles(j *Job, src *Node) (out []cutoverRole) {
	if src == nil || src.Machine == nil {
		return nil
	}
	who := func(with []string, unnamed string) string {
		if len(with) == 0 {
			return unnamed
		}
		return andList(with)
	}
	for _, r := range rolesOf(j) {
		if _, open := m.secondCopies(j, r); open {
			return nil // its own line says it (cutoverRoles)
		}
	}
	if c := clusterOf(j.StandIns); c != nil {
		r := cutoverRole{Kind: "stand-in-cluster", Name: c.Name, Label: "cluster " + c.Name, With: m.standsWith(src, *c), Shared: c.Disks}
		r.Addrs, _ = m.sharedHere(j, c.Addrs)
		with := who(r.With, "another node")
		if c.Disks {
			r.Note = "a node of the cluster " + c.Name + ", like " + with + ": disks that they share are not copied"
			return []cutoverRole{r}
		}
		r.Note = "while the source is off, its work moves to " + with + " (cluster " + c.Name + "). That is normal: the new VM catches up by itself"
		if len(r.Addrs) > 0 {
			r.Note += ". The source is in charge now (" + strings.Join(r.Addrs, ", ") + "): move its roles to another node before the cutover"
		}
		return []cutoverRole{r}
	}
	for _, kind := range []string{inventory.StandAddress, inventory.StandBalance} {
		r := cutoverRole{Kind: "stand-in-" + kind}
		for _, s := range j.StandIns {
			if s.Kind != kind {
				continue
			}
			here, known := m.sharedHere(j, s.Addrs)
			if !known {
				here = s.Addrs
			}
			if len(here) == 0 {
				continue // it is not in charge: nobody notices that it is off
			}
			r.Addrs = append(r.Addrs, here...)
			for _, w := range m.standsWith(src, s) {
				if !contains(r.With, w) {
					r.With = append(r.With, w)
				}
			}
		}
		if len(r.Addrs) == 0 {
			continue
		}
		at := strings.Join(r.Addrs, ", ")
		if r.Label = "shared address " + at; kind == inventory.StandAddress {
			r.Note = "while the source is off, its shared address (" + at + ") moves to " + who(r.With, "another server") + ". That is normal: nothing to do"
		} else {
			r.Note = "while the source is off, all users of " + at + " go to " + who(r.With, "another server") + ". That is normal: nothing to do now"
		}
		out = append(out, r)
	}
	return out
}

// takesOverWords: what to do about a server that could take over by itself.
func takesOverWords(with []string) string {
	who := "another server"
	if len(with) > 0 {
		who = andList(with)
	}
	return "If " + who + " can take over by itself, switch that off before the cutover. Otherwise both take in data once the new VM runs, and what one of them took in is lost"
}
