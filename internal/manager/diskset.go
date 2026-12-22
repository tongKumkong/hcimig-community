package manager

// The disks a new VM was filled from.
//
// A copy sends the source's disks one after the other, and each goes to the
// new VM's disk in the same position. Nothing held the set of disks to what
// the earlier copies read: with one disk removed on the source the later
// ones moved up, a copy wrote one of them over the removed disk's copy, and
// that disk's own earlier copy stayed on the new VM as one more disk, old
// and with the same identity, and the job went on to "done".
//
// The first good copy onto a new VM fixes the set (Job.SrcDisks: name and
// size of each disk, as the sender reports them). Every later copy is
// ordered with that set (Command.Expect) and the sender refuses before it
// sends anything when the source has another one (transfer.CheckDiskSet).
// A sender that does not know the order yet (an older agent, a boot image
// made before) is caught when its copy reports: that copy counts as failed
// and says the same, so the machine cannot be cut over from it.

import (
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// diskNamesHold: this kind of source names its disks durably, so a later
// copy must read disks of the same names. A VMware VM's "Hard disk 2" stays
// that disk, and a Hyper-V VM's "Hard disk SCSI 0:1" is its controller
// place (2026-12-11); what a system calls sda or PhysicalDrive1 is only the
// order it found its disks in at this start, and the other platforms' names
// are not proven to stay: there the number of disks is held to. Where the
// platform gives a disk its own identity (Hyper-V, Nutanix: DiskRef.ID) that
// is held to as well, place by place (transfer.CheckDiskSet).
func diskNamesHold(src *Node) bool {
	return src != nil && src.Machine != nil && (src.Machine.Platform == "vmware" || src.Machine.Platform == "hyperv")
}

// diskSetFitsAgain: a job whose copy was refused for its disks is told,
// as soon as its reader's description of the VM shows the earlier set
// again, that a copy goes through now. It stays failed until a good copy
// (the lab, 2026-12-11: it said only source.disk-set after the disk was
// back). mc: the machine as the migration reads it. m.mu held.
func (m *Manager) diskSetFitsAgain(j *Job, src *Node, mc *inventory.Machine) {
	if j.State != "failed" || j.FailedStep != "source.disk-set" || len(j.SrcDisks) == 0 || mc == nil {
		return
	}
	var now []inventory.Disk
	for _, d := range mc.Disks {
		if len(j.Disks) > 0 && !contains(j.Disks, d.Name) {
			continue
		}
		now = append(now, d)
	}
	if transfer.CheckDiskSet(j.SrcDisks, now, diskNamesHold(src)) != nil {
		return
	}
	const fits = "copy again: the disks fit now (the source has the disks the earlier copies read again); the copy that was refused for its disks stays the last word until a copy ends well"
	if j.Detail == fits {
		return
	}
	j.Detail = fits
	j.logStep(trace.Info, "source.disk-set", trace.PhOK, "the source's disks are the ones the earlier copies read again: copy again (nothing was copied since the refusal)", nil)
	m.save()
}

// diskSetOf is the set a pass read: what the sender says it sent, or, from a
// sender that does not say, the sizes its per-disk figures carry.
func diskSetOf(res *transfer.SendResult) []transfer.DiskRef {
	if res == nil {
		return nil
	}
	if len(res.Sent) > 0 {
		return res.Sent
	}
	out := make([]transfer.DiskRef, len(res.Disks))
	for _, d := range res.Disks {
		if d.Disk >= 0 && d.Disk < len(out) {
			out[d.Disk].Size = d.Size
		}
	}
	return out
}

// diskSetAfterPass keeps the set of the first good copy, and returns the
// reason when a later copy that reported as good read another set (its
// sender did not hold to the order's Expect). m.mu held.
func (m *Manager) diskSetAfterPass(j *Job, res *transfer.SendResult) string {
	now := diskSetOf(res)
	if len(now) == 0 {
		return ""
	}
	if len(j.SrcDisks) == 0 {
		j.SrcDisks = now
		return ""
	}
	as := make([]inventory.Disk, len(now))
	named := len(res.Sent) > 0
	for i, d := range now {
		as[i] = inventory.Disk{Index: i, Name: d.Name, Size: d.Size, Ident: d.ID}
	}
	if err := transfer.CheckDiskSet(j.SrcDisks, as, named && diskNamesHold(m.Nodes[j.SourceNode])); err != nil {
		return err.Error() + ". This copy was made by a reader that does not check this yet and has already written to the new VM: do not cut over from it"
	}
	// A set kept before the reader named each disk's identity takes it from
	// this good copy of the same disks: from here on a disk put in the place
	// of another is refused too.
	if len(now) == len(j.SrcDisks) {
		for i := range j.SrcDisks {
			if j.SrcDisks[i].ID == "" && now[i].ID != "" {
				j.SrcDisks[i].ID = now[i].ID
			}
			// The same for the names, from a set kept without them (an
			// older reader made the first good copy): the disk in this
			// place, when it is as large as the one kept there.
			if j.SrcDisks[i].Name == "" && now[i].Name != "" && j.SrcDisks[i].Size == now[i].Size {
				j.SrcDisks[i].Name = now[i].Name
			}
		}
	}
	return ""
}
