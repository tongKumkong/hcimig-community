package manager

// The network for the copies of an HCI that hcimig signs in to itself (dest.CopyNet): while
// the boot image runs in it, a new VM has one more network card there, which its system never
// sees. So that card is left out wherever the manager goes by the new VM's cards or its
// addresses, and a new VM that waits in silence is started again when the network is chosen
// after it was made: nothing was copied yet, and with a card there it reports in.

import (
	"errors"
	"fmt"
	"net"
	"strings"

	"hcimig/internal/dest"
)

// checkCopyNet refuses settings of a destination that cannot be right.
func (m *Manager) checkCopyNet(d *Destination) error {
	n, err := dest.ReadCopyNet(d.Params)
	switch {
	case err != nil || n == nil:
		return err
	case d.Driver != "hci":
		return errors.New("copy_network, copy_range and copy_gateway are settings of an HCI that hcimig signs in to itself (driver hci). Through SCP, new VMs copy on the network in the setting network")
	case n.Range != nil && d.Params["iso"] != "":
		return errors.New("new VMs of this destination start from a boot image of its own (iso), which does not know these addresses: take iso out of its settings, or leave the addresses empty")
	case n.Range == nil || n.Gateway != nil:
		return nil
	}
	// Without a gateway a new VM reaches only what is in that network.
	own := ""
	for _, a := range []string{m.advertise(), m.liveIP(), urlHost(m.imagePublicURL())} {
		ip := net.ParseIP(a)
		if ip != nil && n.Range.InNet(ip) {
			return nil
		}
		if ip != nil && own == "" {
			own = a
		}
	}
	if own == "" {
		return nil
	}
	return fmt.Errorf("this manager (%s) is not in that network: enter the gateway of that network too", own)
}

// copyNetOf is the network for the copies of d with what new VMs are told of it, in one line;
// "" for none.
func copyNetOf(d *Destination) string {
	if d == nil || d.Driver != "hci" {
		return ""
	}
	n, err := dest.ReadCopyNet(d.Params)
	if err != nil || n == nil {
		return ""
	}
	return strings.TrimRight(n.Network+" "+n.Slot()["net_range"]+" "+n.Slot()["net_gw"], " ")
}

// partIPs parts the addresses of j's new VM n: that of the card for the copy, and those of
// the system's own cards. m.mu held.
func (j *Job) partIPs(n *Node) (extra, own []string) {
	for _, a := range n.IPs {
		copies := false
		for _, c := range n.Nets {
			copies = copies || j.VM != nil && j.VM.CopyMAC != "" && normMAC(c.MAC) == normMAC(j.VM.CopyMAC) && ipOf(c.Addr) == a
		}
		if copies {
			extra = append(extra, a)
		} else {
			own = append(own, a)
		}
	}
	return extra, own
}

// copyCardOf: the one of these cards of a new VM that it has for the copy alone, "" for
// none. m.mu held.
func (m *Manager) copyCardOf(macs []string) string {
	for _, j := range m.Jobs {
		if j.VM != nil && overlap([]string{j.VM.CopyMAC}, macs) {
			return j.VM.CopyMAC
		}
	}
	return ""
}

// copyMAC adds the card that vm has for the copy alone to what its boot image is told.
func copyMAC(vm *dest.VM, o map[string]string) map[string]string {
	if vm != nil && vm.CopyMAC != "" {
		o["copy_mac"] = vm.CopyMAC
	}
	return o
}

// copyCard takes over what a call of the driver did with the card for the copy of j's new
// VM, where it was made with a copy of it. m.mu held.
func (j *Job) copyCard(vm *dest.VM) {
	if j.VM != nil && j.VM.ID == vm.ID {
		j.VM.CopyMAC, j.VM.CopyNote = vm.CopyMAC, vm.CopyNote
	}
}

// copyNetTick starts one new VM again that has not reported in and was started before the
// network for the copies was chosen, or changed. One that may be about to report in is waited
// for. m.mu held.
func (m *Manager) copyNetTick() {
	for _, j := range m.Jobs {
		if j.State != "provisioned" || j.Receiver != "" || j.VM == nil || j.busy != "" || j.QueuedAt != nil || j.ProvisionedAt == nil {
			continue
		}
		want := copyNetOf(m.Dests[j.Destination])
		if want == "" || want == j.CopyNet || m.now().Sub(*j.ProvisionedAt) < m.vmLateAfter()/2 {
			continue
		}
		j.CopyNet = want // once, whatever comes of it
		go func(j *Job) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.Jobs[j.ID] == j && j.State == "provisioned" && j.Receiver == "" {
				m.reimage(j, "by itself: it has not reported in, and the network while copying was chosen after it was started")
			}
		}(j)
		return
	}
}
