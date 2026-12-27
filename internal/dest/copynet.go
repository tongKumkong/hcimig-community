package dest

import (
	"errors"
	"fmt"
	"net"
	"strings"

	"hcimig/internal/addrlook"
)

// CopyNet is the network that new VMs copy on (a destination's settings copy_network,
// copy_range and copy_gateway): while the boot image runs in a new VM it has one more
// network card, on this network, for a system whose own network gives the image no address
// or no way to the manager. The migrated system never sees that card.
type CopyNet struct {
	Network string // as the setting "network" names one
	// Range: the addresses new VMs take there, where the network has no DHCP (nil: it has).
	Range   *addrlook.Range
	Gateway net.IP
}

// ReadCopyNet reads it from the settings p of a destination. nil: none is set, and new VMs
// copy in the network their system gets.
func ReadCopyNet(p map[string]string) (*CopyNet, error) {
	n := &CopyNet{Network: strings.TrimSpace(p["copy_network"])}
	addrs, gw := strings.TrimSpace(p["copy_range"]), strings.TrimSpace(p["copy_gateway"])
	switch {
	case n.Network == "" && addrs+gw == "":
		return nil, nil
	case n.Network == "":
		return nil, errors.New("these addresses are for the network while copying: choose that network too")
	case addrs+gw == "":
		return n, nil
	}
	r, err := addrlook.ParseRange(addrs)
	if err != nil {
		return nil, err
	}
	n.Range = &r
	if gw == "" {
		return n, nil
	}
	if n.Gateway = net.ParseIP(gw).To4(); n.Gateway == nil {
		return nil, fmt.Errorf("the gateway %q is not an IPv4 address", gw)
	}
	if !r.InNet(n.Gateway) {
		return nil, fmt.Errorf("%s is not in the network of %s/%d", n.Gateway, r.From, r.Bits)
	}
	return n, nil
}

// Slot is what the boot image is told of it: nothing where the network has DHCP.
func (n *CopyNet) Slot() map[string]string {
	if n == nil || n.Range == nil {
		return nil
	}
	s := map[string]string{"net_range": n.Range.String()}
	if n.Gateway != nil {
		s["net_gw"] = n.Gateway.String()
	}
	return s
}

// For is the image that new VMs of a destination with the settings p start from: where its
// network for the copies has no DHCP, the image names the addresses there.
func (i *Image) For(p map[string]string) *Image {
	n, _ := ReadCopyNet(p)
	if more := n.Slot(); more != nil && i.With != nil {
		return i.With(more)
	}
	return i
}

// AllMACs: the addresses of all the VM's cards, that of the network it copies on last.
func (vm *VM) AllMACs() []string {
	if vm.CopyMAC == "" {
		return vm.MACs
	}
	return append(append([]string{}, vm.MACs...), vm.CopyMAC)
}
