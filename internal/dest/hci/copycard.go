package hci

// The network card that a new VM has besides its own while the boot image runs in it, on
// the network its destination names for the copies (dest.CopyNet). It is the last card, and
// goes at the switch to the system's own disk, while the VM is off.
//
// HCI's console sends a VM's whole settings with every change, and so do the edits here: a
// card whose netN is not among them is one card less. Whether every HCI does that is not
// known, so the VM is looked at afterwards.

import (
	"fmt"
	"strconv"
	"strings"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// copyNet is the network for the copies, nil when the destination names none.
func (d *driver) copyNet(c *Client) (*network, error) {
	cn, err := dest.ReadCopyNet(d.p)
	if cn == nil || err != nil {
		return nil, err
	}
	n, err := c.pickNetwork(cn.Network)
	if err != nil {
		return nil, fmt.Errorf("network while copying: %w", err)
	}
	return n, nil
}

// has: a card with this setting is on the network n.
func (n *network) has(card string) bool {
	_, _, kv := lineParts(card)
	return kv["peer_device_id"] == n.evsID && kv["peer_vlan_group_id"] == n.groupID
}

func cardOff(card string) bool { return strings.Contains(card, "connect=off") }

func cardMAC(card string) string {
	i := strings.Index(card, "=")
	if i < 0 {
		return ""
	}
	return strings.ToLower(strings.SplitN(card[i+1:], ",", 2)[0])
}

// copySlot is where the VM's card for the copy is ("net2"), "" when it has none.
func copySlot(cfg Config, vm *dest.VM) string {
	for _, k := range netSlots(cfg) {
		if vm.CopyMAC != "" && cardMAC(cfg[k].(string)) == strings.ToLower(vm.CopyMAC) {
			return k
		}
	}
	return ""
}

// newCard is the edit that gives a VM the card.
func newCard(slot string, n *network, model, mac, connect string) map[string]string {
	return map[string]string{slot: n.nicValue(model, mac, connect),
		"ip_" + slot: slot + "=" + mac + ",ip=,mask=,gateway=,dns1=,dns2=", "ip6_" + slot: slot + "=" + mac + ",ipv6=,prefixlen=,gateway=,dns1=,dns2="}
}

// copyCardOut takes the card out of the VM; bus is what its edits name as "Support VirtIO"
// (BootDisk's read-back says why). Where HCI keeps the card it is disconnected, and
// vm.CopyNote says what is left for a person. Nothing waits for it.
func (d *driver) copyCardOut(c *Client, vm *dest.VM, bus, step string) {
	if vm.CopyMAC == "" {
		return
	}
	vm.CopyNote = ""
	look := func() (slot, card string, err error) { // as HCI shows it, "" when it is out
		cfg, err := c.config(vm.ID)
		slot = copySlot(cfg, vm)
		card, _ = cfg[slot].(string)
		return slot, card, err
	}
	slot, card, err := look()
	var said error
	for _, want := range []string{"", cardConnect(card, false)} {
		if err != nil || slot == "" {
			break
		}
		if e := cardEdit(c, vm.ID, bus, map[string]string{slot: want}); e != nil && said == nil {
			said = e
		}
		slot, card, err = look()
	}
	if err == nil && slot == "" {
		d.tl.Event(trace.Info, step, fmt.Sprintf("VM %s: the network card for the copy (%s) was taken out", vm.ID, strings.ToUpper(vm.CopyMAC)), trace.F{"vmid": vm.ID, "mac": vm.CopyMAC})
		vm.CopyMAC = ""
		return
	}
	left := ": disconnect it on HCI, and remove it while the new VM is off"
	if err != nil {
		said = err
	} else if cardOff(card) {
		left = ", disconnected: remove it on HCI while the new VM is off"
	}
	vm.CopyNote = fmt.Sprintf("the network card it copied over (%s) is still in it%s", strings.ToUpper(vm.CopyMAC), left)
	d.tl.Event(trace.Warn, step, fmt.Sprintf("VM %s: HCI did not take out the network card for the copy (%s)", vm.ID, errText(said, "it took the change, and the card is still there")), trace.F{"vmid": vm.ID, "mac": vm.CopyMAC, "card": card})
}

// copyCardIn gives the VM, which is off, its card on the network n for the copies: the one
// it has, connected and on that network, or a new one. None when a card of its own is on
// that network and connected. Where HCI does not add one the VM runs the image with the
// cards it has.
func (d *driver) copyCardIn(c *Client, vm *dest.VM, n *network, bus, step string) {
	if n == nil && vm.CopyMAC == "" {
		return
	}
	vm.CopyNote = ""
	none := func(err error) {
		d.tl.Event(trace.Warn, step, fmt.Sprintf("VM %s: HCI did not give it a network card for the copy (%s): it copies in its own network. If that has no way to the manager, delete the new VM and make it again", vm.ID, errText(err, "it took the change, and there is no such card")), trace.F{"vmid": vm.ID})
	}
	cfg, err := c.config(vm.ID)
	if err != nil { // one that it has stays known: the switch looks for it
		none(err)
		return
	}
	slot, ch := copySlot(cfg, vm), map[string]string{}
	if slot != "" {
		card := cfg[slot].(string)
		ch[slot] = cardConnect(card, true)
		if n != nil && !n.has(card) {
			ch[slot] = n.nicValue(cardModelOf(card), strings.ToUpper(vm.CopyMAC), "on")
		}
		if ch[slot] == card {
			return
		}
	} else {
		vm.CopyMAC = ""
		if n == nil { // the one it had is out, and no network is named for another
			return
		}
		next := 0
		for _, k := range netSlots(cfg) {
			if card := cfg[k].(string); n.has(card) && !cardOff(card) {
				return
			}
			i, _ := strconv.Atoi(k[3:])
			next = i + 1
		}
		macs, err := c.macs(1)
		if err != nil {
			none(err)
			return
		}
		slot, vm.CopyMAC = fmt.Sprintf("net%d", next), strings.ToLower(macs[0])
		ch = newCard(slot, n, dest.CopyNICModel, macs[0], "on")
	}
	err = cardEdit(c, vm.ID, bus, ch)
	if now, e := c.config(vm.ID); e == nil && copySlot(now, vm) == "" {
		vm.CopyMAC = ""
		none(err)
		return
	}
	d.tl.Event(trace.Info, step, fmt.Sprintf("VM %s copies over one more network card (%s, %s)", vm.ID, slot, strings.ToUpper(vm.CopyMAC)), trace.F{"vmid": vm.ID, "mac": vm.CopyMAC, "card": slot})
}

// cardEdit makes the change ch with bus as "Support VirtIO". HCI refuses "yes" for a
// Windows whose disks are on IDE after all.
func cardEdit(c *Client, vmid, bus string, ch map[string]string) error {
	if bus != "" {
		ch["use_vblk"] = bus
	}
	err := c.edit(vmid, ch)
	if refused(err) && aboutVirtio(err) && bus == "yes" {
		ch["use_vblk"] = "no"
		err = c.edit(vmid, ch)
	}
	return err
}

func errText(err error, none string) string {
	if err == nil {
		return none
	}
	return err.Error()
}
