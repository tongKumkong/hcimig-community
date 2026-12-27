package manager

import "hcimig/internal/inventory"

// A server that has its address from a DHCP server.
//
// It may have had the same one for years: reserved for its MAC address, or because the lease
// never ran out. The new VM has network cards of its own, for which that server may have
// another address, and what reaches the machine by its address then does not find it. With the
// MAC addresses of the source the new VM gets the old address again. So that is proposed before
// the cutover, with one button, for a machine that others use. Nothing waits for it.

// leaseMoves: the network card from which the machine of j has its main address by DHCP, where
// others use the machine and its new VM may get another address there; nil: not so, or not
// known. m.mu held.
func (m *Manager) leaseMoves(j *Job, src *Node) *inventory.NIC {
	if m.onImage(j) || !usedByOthers(j, src) {
		return nil
	}
	ip, chosen := mainAddr(m.cutIPs(j)), m.chosenAddrs(j)
	for i, n := range src.Machine.WithoutCards(cardsLeft(j, src.Machine)).NICs {
		if n.DHCP == "" || n.DHCP != ip {
			continue
		}
		given, _ := m.cardAddrList(j)
		if i < len(given) && (given[i].IP != "" || given[i].CIDR != "") || i < len(chosen) && chosen[i] != nil || m.otherNet(j, i, n, ip) {
			return nil // it gets one from the platform, one that a person chose, or one of another network, whatever its MAC address
		}
		return &n
	}
	return nil
}

// usedByOthers: other machines were connected to this one in the last week, or it has a
// database or shared folders that they work with.
func usedByOthers(j *Job, src *Node) bool {
	if src.UsedBy > 0 {
		return true
	}
	for _, r := range rolesOf(j) {
		if inventory.ServesOthers(r, src.Machine.Listens) {
			return true
		}
	}
	return false
}
