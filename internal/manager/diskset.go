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
	"fmt"
	"strings"
	"time"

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

// diskPlaces: what stays with each of a migration's disks when a restart of its
// source gives them other names, by their names now (Job.DiskPlaces); "" for one
// of which that is not known: they are all read by name then. left: the same of
// the others of all, so that none of them is read under the name of one of these.
// A RAID set that becomes a plain disk is followed by its own id (PlainIDs).
func diskPlaces(disks, all []inventory.Disk) (ours, left map[string]string) {
	ours, left = map[string]string{}, map[string]string{}
	known := false
	for _, d := range disks {
		if d.Plain == nil {
			ours[d.Name] = d.Place
			known = known || d.Place != ""
		}
	}
	if !known {
		return nil, nil
	}
	for _, d := range all {
		if _, is := ours[d.Name]; !is && d.Plain == nil && d.Place != "" {
			left[d.Name] = d.Place
		}
	}
	return ours, left
}

// placesKept gives a migration that was set up with an earlier release, whose
// agent did not say what stays with each disk, that of now: from here on its
// disks are followed. When the machine has been running since before the
// migration was set up (up: for how long; 0: not known), the names mean the
// disks that they meant then. Otherwise nobody can say so, and the record asks
// a person to look. Not when the earlier copies read other names or sizes: the
// next copy says that (transfer.CheckDiskSet). m.mu held.
func (m *Manager) placesKept(n *Node, up time.Duration) {
	j := m.jobOfSource(n.ID)
	if j == nil || j.DiskPlaces != nil || n.Machine == nil || j.State == "cutover" {
		return
	}
	mc, all := jobMachine(j, n.Machine), everyDisk(n.Machine, j.Plain)
	var ours []inventory.Disk
	size := map[string]int64{}
	for _, d := range mc.Disks {
		if len(j.Disks) == 0 || contains(j.Disks, d.Name) {
			ours = append(ours, d)
			size[d.Name] = d.Size
		}
	}
	for _, d := range j.SrcDisks {
		if size[d.Name] < d.Size || d.Size <= 0 {
			return
		}
	}
	places, left := diskPlaces(ours, all)
	if places == nil || len(all) < 2 {
		return
	}
	j.DiskPlaces, j.LeftPlaces = places, left
	list := func(l []inventory.Disk, which map[string]string) string {
		var s []string
		for _, d := range l {
			if _, is := which[d.Name]; is {
				s = append(s, d.Name+" ("+transfer.Human(d.Size)+")")
			}
		}
		return strings.Join(s, ", ")
	}
	f := trace.F{"disk_places": places, "left_places": left, "up_s": int64(up / time.Second)}
	if up > 0 && m.now().Add(-up).Before(j.Created) {
		j.logStep(trace.Info, "source.disk-names", trace.PhOK, "this migration was set up with an earlier release of hcimig. From now on its disks are followed when a restart of the source gives them other names", f)
		return
	}
	msg := "this migration was set up with an earlier release of hcimig, and its source was started again since, or may have been: a restart can give a disk's name to another disk, and nothing says whether that happened. The next copy reads " + list(ours, places)
	if len(left) > 0 {
		msg += "; not copied: " + list(all, left)
	}
	j.logStep(trace.Warn, "source.disk-names", "", msg+". Look on the source whether these are the disks you chose. When they are not, remove this migration and set it up again. From now on they are followed when a restart gives them other names", f)
}

// disksAsNamed is the machine with the names that its disks had when the
// migration was set up, where a restart gave them to others since
// (Job.DiskPlaces): its record pairs them with sizes. A disk that is not the
// migration's and has one of these names now gets the one that this left free.
// mc is not changed.
func disksAsNamed(mc *inventory.Machine, places map[string]string) *inventory.Machine {
	now := inventory.NamesNow(places, everyDisk(mc, false))
	if now == nil {
		return mc
	}
	then := map[string]string{}
	for was, is := range now {
		then[is] = was
	}
	name := func(n string) string {
		if was, ours := then[n]; ours {
			return was
		}
		for now[n] != "" {
			n = now[n]
		}
		return n
	}
	named := func(disks []inventory.Disk) []inventory.Disk {
		disks = append([]inventory.Disk(nil), disks...)
		for i, d := range disks {
			if d.Plain == nil {
				disks[i].Name = name(d.Name)
			}
		}
		return disks
	}
	c := *mc
	c.Disks, c.USBDisks = named(mc.Disks), named(mc.USBDisks)
	c.Sets = append([]inventory.DiskSet(nil), mc.Sets...)
	for i, s := range c.Sets {
		c.Sets[i].Disks = append([]string(nil), s.Disks...)
		for k, n := range s.Disks {
			c.Sets[i].Disks[k] = name(n)
		}
	}
	if mc.Plain != nil {
		c.Plain = mc.Plain.Clone()
		c.Plain.Disks, c.Plain.USBDisks = named(c.Plain.Disks), named(c.Plain.USBDisks)
		c.Plain.Dropped = append([]string(nil), mc.Plain.Dropped...)
		for i, n := range c.Plain.Dropped {
			c.Plain.Dropped[i] = name(n)
		}
	}
	return &c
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
		if !j.copied(d.Name) {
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

// disksMisfit: why the next copy of j would be refused for the disks that its
// source has now, by the source's last description ("": it would not, or that
// is not known): other disks than the copies read, or one that was made larger
// than what the new VM has for it. A final copy would be refused when the
// source is off already. m.mu held.
func (m *Manager) disksMisfit(j *Job) string {
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	if src == nil || src.Machine == nil || len(src.Machine.Disks) == 0 || len(j.SrcDisks) == 0 {
		return ""
	}
	disks := j.newVMDisks(src.Machine)
	var copied []inventory.Disk
	for _, d := range disks {
		if j.copied(d.Name) {
			copied = append(copied, d)
		}
	}
	// Where only their number is held to, which disk is which is seen by the copy.
	names := diskNamesHold(src) && transfer.DisksNamed(j.SrcDisks)
	if what := transfer.DiskSetChange(j.SrcDisks, copied, names); what != "" && (names || len(copied) != len(j.SrcDisks)) {
		return transfer.DiskSetChanged + " (" + what + "), so nothing is copied. Put the disks back as they were. If the change is meant, remove this machine and add it again, so that its new VM is made for the disks the source has now"
	}
	if rcv == nil || len(rcv.DiskMB) < len(disks) {
		return ""
	}
	need := make([]int64, len(disks))
	for i, d := range disks {
		need[i] = d.Size >> 20 // as the new VM says it: whole MiB
	}
	_, _, none := transfer.PlaceDisks(need, rcv.DiskMB)
	if none < 0 {
		return ""
	}
	return fmt.Sprintf("disk %s of the source has grown to %s and fits on no disk of the new VM any more, so it is not copied. Shut the new VM down, make its disk for it at least %d GiB and start it again: it starts from the hcimig image, and the next copy compares everything",
		disks[none].Name, transfer.Human(disks[none].Size), (disks[none].Size+1<<30-1)>>30)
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
