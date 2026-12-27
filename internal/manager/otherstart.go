package manager

import (
	"fmt"
	"strings"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// otherstart.go: the new VM starts with BIOS and the machine that is copied to it with
// UEFI, or the other way round. Such a system never comes up there. A new VM that hcimig
// makes is as its source is. One that somebody made, or changed by hand, can be the
// other, and so can a computer that is to take the system: its boot menu often shows a
// stick twice. The boot image on it says how it was started, so a person hears it before
// the first copy, and until it is right. Nothing waits for that.

// OtherStart: the new VM starts with VM ("bios" or "uefi"), the copied system with Needs.
// Physical: it is a computer, whose setup may offer both.
type OtherStart struct {
	VM       string `json:"vm"`
	Needs    string `json:"needs"`
	Physical bool   `json:"physical,omitempty"`
}

// startDisks: the disks of j whose partitions say what they can be started with. m.mu held.
func startDisks(j *Job, mc *inventory.Machine) []inventory.Disk {
	if j.Plain || len(j.Disks) == 0 {
		return mc.Disks // (the plan of plain disks does not say it)
	}
	var out []inventory.Disk
	for _, d := range disksAsNamed(mc, j.DiskPlaces).Disks {
		if containsFold(j.Disks, d.Name) {
			out = append(out, d)
		}
	}
	return inventory.OrderBootFirst(out)
}

// otherStart: nil when the new VM starts as the system does, or when one of the two is not
// known. m.mu held.
func (m *Manager) otherStart(j *Job) *OtherStart {
	rcv := m.Nodes[j.Receiver]
	if rcv == nil || rcv.Hardware == nil {
		return nil
	}
	o := m.startsOther(j, rcv.Hardware.Firmware)
	if o != nil {
		o.Physical = rcv.Hardware.Physical
	}
	return o
}

// startsOther: the same for a new VM that was started with is. m.mu held.
func (m *Manager) startsOther(j *Job, is string) *OtherStart {
	if is != "bios" && is != "uefi" || j.Spec == nil {
		return nil // (an older boot image does not say it)
	}
	needs := j.Spec.Firmware
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil {
		mc := src.Machine
		disks := startDisks(j, mc)
		switch {
		case mc.BootImage, mc.Platform == "image" && j.Params["firmware"] == "": // only the disks say it
			needs = inventory.StartsAs(is, disks)
		case inventory.StartsEither(disks):
			return nil
		}
	}
	if needs == "" || needs == is {
		return nil
	}
	return &OtherStart{VM: is, Needs: needs}
}

// foundStart is what the boot image found in a new VM that does not come up (nostart.go),
// and before it that this VM starts with the one and its system with the other, when that
// is so. That a system wrote nothing then says nothing of where it stops: it is left out.
// A system that did come up since, however far, can be started there. m.mu held.
func (m *Manager) foundStart(j *Job, in LookReport) []LookFound {
	o := m.startsOther(j, in.Firmware)
	if o == nil {
		return in.Found
	}
	out := []LookFound{{Code: "firmware", Args: map[string]string{"vm": strings.ToUpper(o.VM), "needs": strings.ToUpper(o.Needs)}}}
	for _, f := range in.Found {
		if nsCameUp[f.Code] {
			return in.Found
		}
		if !strings.HasPrefix(f.Code, "mute-") {
			out = append(out, f)
		}
	}
	return out
}

// lookStart looks how the new VM of j starts, and writes into the record when that becomes
// wrong or right. Whether it changed. m.mu held.
func (m *Manager) lookStart(j *Job) bool {
	if j == nil || j.State == "cutover" || j.State == "done" {
		return false
	}
	was, is := j.OtherStart, m.otherStart(j)
	if (was == nil) == (is == nil) && (is == nil || *was == *is) {
		return false
	}
	j.OtherStart = is
	if is != nil {
		j.logStep(trace.Warn, "preflight", "", is.Text(), trace.F{"starts": is.VM, "needs": is.Needs})
		return true
	}
	msg := "the new VM starts with " + strings.ToUpper(was.Needs) + " now, as this machine does"
	if rcv := m.Nodes[j.Receiver]; rcv == nil || rcv.Hardware == nil || rcv.Hardware.Firmware != was.Needs {
		msg = "the new VM starts with " + strings.ToUpper(was.VM) + ", and the disks of this machine can be started with it too"
	}
	j.logStep(trace.Info, "preflight", trace.PhOK, msg, nil)
	return true
}

// Text says it for the record and for hcimig ctl, with what to do.
func (o *OtherStart) Text() string {
	is, needs := strings.ToUpper(o.VM), strings.ToUpper(o.Needs)
	const why = "a system that is set up for one of them does not start with the other"
	switch {
	case !o.Physical:
		return fmt.Sprintf("the new VM starts with %s, this machine with %s: %s. Before the cutover, power the new VM off, set it to %s in its settings on the platform (Sangfor HCI: Other Hardware, BIOS Type) and start it from the boot image again", is, needs, why, needs)
	case o.Needs == "bios":
		return fmt.Sprintf("the destination computer was started from the boot image with %s, this machine starts with %s: %s. Before the cutover, set the destination computer to start its disk with BIOS (its setup often calls it Legacy or CSM). A computer without that choice cannot start such a system", is, needs, why)
	}
	return fmt.Sprintf("the destination computer was started from the boot image with %s, this machine starts with %s: %s. Before the cutover, set the destination computer to start with UEFI in its setup", is, needs, why)
}

// startOpenLine: the line of the check before starting for a machine started from the boot
// image whose disks do not say how its system starts: its new VM is as the image was
// started. "" when they say it.
func startOpenLine(mc *inventory.Machine, disks []inventory.Disk) string {
	if !mc.BootImage || mc.Firmware == "" || inventory.StartsKnown(disks) {
		return ""
	}
	other, called := "UEFI", ""
	if mc.Firmware == "uefi" {
		other, called = "BIOS", " (often called Legacy)"
	}
	return fmt.Sprintf("the disks of this machine do not show whether it starts with BIOS or with UEFI. The new VM gets %s, because the boot image was started with it here. Look at the boot mode in this machine's setup: if it is %s%s, set the new VM to %s before the cutover (Sangfor HCI: the VM's settings, Other Hardware, BIOS Type)", strings.ToUpper(mc.Firmware), other, called, other)
}
