package manager

import (
	"fmt"
	"strings"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/planlist"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// notAdapted reads from the adaptation's log whether it found a system it
// could change. "" when it did; otherwise "bitlocker", "luks",
// "bitlocker,luks" (the system is on an encrypted volume, copied as it is)
// "unknown" (no Linux or Windows recognized), or "asked" (the migration
// leaves the copied system as it is: nothing was looked for).
//
//	[finalize] RESULT adapted=none
//	[finalize] RESULT encrypted=bitlocker,luks
//	[finalize] RESULT adapted=as-is
//
// Boot images older than the first line say "data copied, nothing adapted".
func notAdapted(log string) string {
	none, enc := false, ""
	if strings.Contains(log, "RESULT adapted=as-is") {
		return "asked"
	}
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "RESULT adapted=none") || strings.Contains(l, "data copied, nothing adapted") {
			none = true
		}
		if i := strings.Index(l, "RESULT encrypted="); i >= 0 {
			enc = strings.TrimSpace(l[i+len("RESULT encrypted="):])
		}
	}
	// The encrypted line is only written when nothing was adapted.
	if enc != "" {
		return enc
	}
	if none {
		return "unknown"
	}
	return ""
}

// notAdaptedText says it in one sentence for the job's log and timeline.
func notAdaptedText(why string) string {
	if why == "asked" {
		return "the copied system was left as it is, as this migration was set up or because the destination is a physical machine: " + asIsWhat + ". It starts on the destination with the drivers and settings it had on the source"
	}
	if why == "unknown" {
		return "no Linux or Windows system was recognized on the copied disks. The data is complete, but nothing was changed for HCI: no disk or network driver was checked, no network names, no guest tools. The new VM starts from an IDE disk and may need changes that you make yourself before it runs"
	}
	kind := map[string]string{"bitlocker": "BitLocker", "luks": "LUKS", "bitlocker,luks": "BitLocker and LUKS"}[why]
	if kind == "" {
		kind = why
	}
	t := "the system is on an encrypted volume (" + kind + "). It was copied exactly as it is, still encrypted, and nothing inside it was changed for HCI: no VirtIO driver, no network settings, no guest tools. The new VM starts from an IDE disk; have the recovery key or passphrase at hand for its first start"
	if strings.Contains(why, "bitlocker") {
		// The owner's decision (2026-12-11): the recovery screen is expected;
		// the ways around it are options, never a condition.
		t += ". Windows asks for the BitLocker recovery key there, as expected, unless BitLocker was suspended on the source before the final copy (then it starts without the key: run Resume-BitLocker on the new VM). For an adapted system, migrate it through the agent inside Windows"
	}
	return t
}

// notAdaptableOS: the name of the machine's system when hcimig knows from it
// that it cannot adapt it ("" otherwise): what the source's platform calls
// it. An agent in a running system is in a Linux or a Windows, and the boot
// image looks at the disks itself.
func notAdaptableOS(mc *inventory.Machine) string {
	if mc == nil || !platform.IsAgentless(mc.Platform) || !planlist.NotAdaptable(mc.OS) {
		return ""
	}
	return strings.TrimSpace(mc.OS)
}

// unadaptedHardware: what such a system finds on the new VM. The BSD
// systems are named: they put the driver's name into the disk's and the
// card's, and firewalls are built on them.
const unadaptedHardware = "The new VM gets IDE disks and E1000 network cards, for which nearly every system has drivers, and the names of its disks and cards may change with them. " +
	"FreeBSD, pfSense and OPNsense: a disk da0 or vtbd0 becomes ada0, a card vmx0 or vtnet0 becomes em0. Before the cutover let /etc/fstab name the disk by a label, and give the card its old name (in /etc/rc.conf: ifconfig_em0_name=\"vmx0\"); pfSense and OPNsense ask at the console which card is which. "

// unadaptedPorts: the same of the addresses of its cards. Many systems that are neither
// are routers, and hcimig ties no old name to the new address in them.
const unadaptedPorts = "Routers and firewalls often know their ports by the MAC address: with new ones the ports come up without their settings. The setting \"Keep the same MAC addresses\" of this machine gives the new VM the old ones. "

// unadaptedFinds: all of it for one machine. named: its settings were seen to name a
// card, which has a line of its own (macsFromLook).
func unadaptedFinds(mc *inventory.Machine, named bool) string {
	s := unadaptedHardware
	if !named && hasCards(mc) {
		s += unadaptedPorts
	}
	return s + "Make a test start first, and have the new VM's console open at the cutover"
}

// unadaptedAheadText: the pre-check's line for a system that is known, before
// anything is copied, to be one hcimig does not adapt.
func unadaptedAheadText(os string, mc *inventory.Machine) string {
	return "hcimig copies this system (" + os + ") as it is and cannot adapt it: it adapts Linux and Windows. " + unadaptedFinds(mc, false)
}

// unadaptedDisksText: such a system with more disks than IDE shows it.
func unadaptedDisksText(disks, seen int) string {
	return fmt.Sprintf("this machine has %d disks, and on IDE its system sees only %d of them. After the cutover, change the disks to VirtIO on the platform if the system has the driver (FreeBSD has it from version 10 on), or move the data of the others by another way", disks, seen)
}

// unseenSystemText: the same when a look at the copied disks recognised no
// system, whatever the platform calls it.
func unseenSystemText(os string, mc *inventory.Machine, named bool) string {
	said := ""
	if os = strings.TrimSpace(os); os != "" {
		said = " (the source's platform calls it " + os + ")"
	}
	return "no Linux or Windows was recognised on the copied disks" + said + ": it is another system, or a file system hcimig cannot read, and nothing in it will be adapted at the cutover. " + unadaptedFinds(mc, named)
}

// notAdaptedAhead: what is known before the cutover of a system that will
// not be adapted, for the dialog: the system's name, or "?" when none was
// recognised on the copied disks; "" when nothing says so, or the system is
// left as it is by choice. m.mu held.
func (m *Manager) notAdaptedAhead(j *Job) string {
	src := m.Nodes[j.SourceNode]
	if as, _ := leaveAsIs(j, m.Nodes[j.Receiver]); as || src == nil {
		return ""
	}
	if os := notAdaptableOS(src.Machine); os != "" {
		return os
	}
	if j.NoSystem {
		return "?"
	}
	return ""
}

// asIsWhat says what "left as it is" leaves out, and the one thing that is
// still done.
const asIsWhat = "no driver is added, no ramdisk rebuilt, no device or network name changed, no network setting or platform tool placed, no boot entry written. Only hcimig's own agent is removed from the copy, when the source had one and the migration does not keep it"

// leaveAsIs: whether the cutover of j onto rcv leaves the copied system as
// it is, with the line for the job's log ("" when there is nothing to say).
//   - the job says so (adapt=off), or says the opposite (adapt=on);
//   - otherwise a destination that is a physical machine is left as it is:
//     what the adaptation adds is for the platform's virtual hardware
//     (VirtIO drivers, its tools), and such a machine may be the one the
//     system came from. Not when the migration turned software RAID into
//     plain disks: then the system has to be told, and only the platform's
//     tools are left out.
func leaveAsIs(j *Job, rcv *Node) (bool, string) {
	physical := rcv != nil && rcv.Hardware != nil && rcv.Hardware.Physical
	what := ""
	if physical {
		what = rcv.Hardware.Text()
	}
	switch j.Params["adapt"] {
	case "off":
		return true, "as this migration was set up, the copied system is left as it is: " + asIsWhat
	case "on":
		if physical {
			return false, "the destination is " + what + ", and this migration asks for the adaptation all the same (adapt=on): the system is adapted as for a VM of the platform, without the platform's tools"
		}
		return false, ""
	}
	if !physical {
		return false, ""
	}
	if j.Plain {
		return false, "the destination is " + what + ". The copied system is still adapted, because this migration turned its software RAID into plain disks and the system has to be told; the platform's tools are not placed on a physical machine"
	}
	return true, "the destination is " + what + ": the copied system is left as it is (" + asIsWhat + "). To have it adapted all the same, set the migration up with adapt=on"
}

// sourceOnVirtio: every disk of the source is a VirtIO disk there, by the
// source's own inventory (an agent on Linux says so; a platform's list does
// not). Such a system runs on the VirtIO disk driver now, with the driver
// in what it starts from: a copy that is left as it is finds VirtIO disks
// on the new VM too.
func sourceOnVirtio(src *Node) bool {
	if src == nil || src.Machine == nil {
		return false
	}
	n := 0
	for _, d := range src.Machine.Disks {
		if d.Removable || d.Plain != nil {
			continue
		}
		if d.Bus != "virtio" {
			return false
		}
		n++
	}
	return n > 0
}

// ideDisks: how many disks the system of j's new VM sees when the VM's
// disks are emulated IDE; 0 when the destination has no such limit or is
// not known.
func (m *Manager) ideDisks(j *Job) int {
	drv, err := m.driverFor(j)
	if err != nil {
		return 0
	}
	if l, ok := drv.(dest.IDELimiter); ok {
		if j.VM != nil && j.VM.IDESeen > 0 {
			return j.VM.IDESeen
		}
		return l.IDEDisks()
	}
	return 0
}

// endsOnIDE: it is known before the new VM is made that its system will run on emulated IDE
// disks: asked for, or the system is left as it is and never had the VirtIO driver. m.mu held.
func (m *Manager) endsOnIDE(j *Job) bool {
	n := m.Nodes[j.SourceNode]
	return j.Spec != nil && j.Spec.DiskBus == "ide" || j.Params["virtio"] == "off" || j.Params["adapt"] == "off" && n != nil && !sourceOnVirtio(n)
}

// idePlaces: why a system on IDE sees no more of its disks than seen.
func idePlaces(seen int) string {
	if seen == 2 {
		return "IDE has four places and the CD drives take two"
	}
	return "IDE has four places and the CD drive takes one"
}

// ideKeepRefused: why j's new VM may not be kept on IDE disks ("" when it
// may): it has more disks than IDE shows a system there.
func (m *Manager) ideKeepRefused(j *Job) error {
	if j.Spec == nil {
		return nil
	}
	if lim := m.ideDisks(j); lim > 0 && len(j.Spec.DiskMB) > lim {
		return fmt.Errorf("this machine has %d disks: on IDE disks the system of its new VM sees only %d of them (%s), so the new VM cannot be kept on IDE", len(j.Spec.DiskMB), lim, idePlaces(lim))
	}
	return nil
}

// ideHiddenText: what a person has to know when a new VM ends on IDE disks
// with more disks than its system can see there.
func ideHiddenText(disks, seen int) string {
	return fmt.Sprintf("the new VM has %d disks and runs on IDE disks, where its system sees only the first %d (%s): %d disk(s) are not visible to the system. "+
		"They were copied and are on the platform; they appear when the VM's disks are VirtIO (on HCI: \"Support VirtIO\"), which needs the VirtIO disk driver in the system. "+
		"Until then file systems on them are missing and a software RAID set with a member there starts degraded: do not let the system write for long in that state",
		disks, seen, idePlaces(seen), disks-seen)
}

// ideHiddenNote: the same in the machine's own line.
func ideHiddenNote(j *Job) string {
	return fmt.Sprintf("; %d of its %d disks are not visible to its system on IDE", j.IDEHidden, len(j.Spec.DiskMB))
}

// hardware: what the node says its machine is: a destination machine says
// it for itself, a source in its inventory.
func (n *Node) hardware() *inventory.Hardware {
	if n.Hardware != nil {
		return n.Hardware
	}
	if n.Machine != nil {
		return n.Machine.Hardware
	}
	return nil
}

// hasCards: the addresses of its cards are known: not those of a disk image.
func hasCards(mc *inventory.Machine) bool {
	return mc != nil && len(mc.NICs) > 0 && mc.NICs[0].MAC != ""
}

// portsBound: whose address the settings of a system that hcimig does not know name.
// m.mu held.
func (m *Manager) portsBound(j *Job) licenceBound {
	if src := m.Nodes[j.SourceNode]; j.NamedMAC != nil && src != nil && src.Machine != nil {
		return macBound(j.NamedMAC.MAC, jobMachine(j, src.Machine))
	}
	return licenceBound{}
}

// macsFromLook takes from a look at the copied disks that the settings of a system
// which hcimig does not know name a card of the source by its address, and says it
// once. m.mu held.
func (m *Manager) macsFromLook(j *Job, src *Node, g *inventory.GuestLook) {
	if j.NamedMAC != nil || src == nil || src.Machine == nil || g.Platform != "" || g.Facts == nil {
		return
	}
	mc := jobMachine(j, src.Machine)
	for i, n := range g.Facts.NamedMACs {
		b := macBound(n.MAC, mc)
		if b.To != boundCard {
			continue
		}
		j.NamedMAC = &g.Facts.NamedMACs[i]
		l := "preflight: the settings of this system name the MAC address of its network card " + b.Card + " (" + n.File + "). The new VM needs the same address, or its ports can come up without their settings" + keepMACHow(mc)
		m.logEvent(j, l, trace.Event{Level: trace.Warn, Step: "preflight", Msg: l, F: trace.F{"named_mac": n, "from": "copied-disks"}})
		m.save()
		return
	}
}
