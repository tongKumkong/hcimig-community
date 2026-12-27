package manager

import (
	"strconv"
	"strings"

	"hcimig/internal/inventory"
)

// iscsiLines: what the storage a machine signs in to by itself means for the
// new VM, which holds the same entries and the same name. mach holds the
// disks of this migration only.
func iscsiLines(mach *inventory.Machine) []string {
	have := map[string]bool{}
	for _, d := range mach.Disks {
		have[d.Name] = true
	}
	var w []string
	for _, t := range mach.ISCSI {
		in, out := t.Split(func(d string) bool { return have[d] })
		switch {
		case t.Auto && len(in) > 0 && t.Target == "":
			// A Windows that did not say which targets they come from (an agent of
			// before does not): they stay on its list.
			w = append(w, "this Windows signs in by itself to iSCSI storage. Its disks there are copied ("+strings.Join(in, ", ")+") and are plain disks of the new VM, which keeps the list of targets too and opens the originals as well. "+iscsiTwice+
				". Then, on the new VM, take those targets out of the iSCSI Initiator (Favorite Targets), so that it has each disk once")
			if len(out) > 0 {
				w = append(w, "of the iSCSI disks of this Windows these are not copied: "+strings.Join(out, ", "))
			}
		case !t.Auto || len(out) == 0:
			// Copied: the adaptation takes the entry out (finalize.sh).
		case len(in) == 0:
			from := ""
			if t.Target != "" {
				from = "; target " + t.Target
			}
			w = append(w, "this server signs in by itself to iSCSI storage whose disks are not copied ("+strings.Join(out, ", ")+from+"). "+iscsiTwice)
		default:
			w = append(w, "iSCSI target "+t.Target+" holds disks that are copied ("+strings.Join(in, ", ")+") and disks that are not ("+strings.Join(out, ", ")+"): the new VM signs in to it again for those, and then has the copied ones twice. Copy all of them, or none")
		}
	}
	return w
}

// iscsiLeft: the targets a source signs in to by itself and its new VM too: those
// of which the job copies no disk, and of a Windows that did not name them (by
// its disks) also those it copies. copied: these are the latter.
func iscsiLeft(j *Job, mach *inventory.Machine) (left []string, copied bool) {
	for _, t := range mach.ISCSI {
		in, out := t.Split(func(d string) bool { return len(j.Disks) == 0 || contains(j.Disks, d) })
		switch {
		case !t.Auto:
		case t.Target == "":
			left, copied = append(left, append(in, out...)...), len(in) > 0
		case len(in) == 0:
			left = append(left, t.Target)
		}
	}
	return left, copied
}

// iscsiTwice: two machines with one name at one storage.
const iscsiTwice = "The new VM signs in to the same storage under the same name: the storage then drops one of the two, or both write to one file system. Switch this server off, or take it off the network, before the new VM starts"

// notesHere: what the source says of itself, without what it says of a disk that this
// migration leaves out (mach.NotCopied). On a server whose new VM is to use the SAN itself the
// record said of the disk there "It is copied like a local disk ... leave this disk out", after a
// person had. What it says of a disk that is in no list stays: that nobody can copy it.
func notesHere(mach *inventory.Machine) (w []string) {
	for _, l := range mach.Notes {
		left := false
		for _, d := range mach.NotCopied {
			left = left || strings.HasPrefix(l, "disk "+d.Name+" (") || strings.HasPrefix(l, "disk "+strconv.Quote(d.Name)+" ")
		}
		if !left {
			w = append(w, l)
		}
	}
	return w
}

// withLeft: mach, the machine as this migration copies it, with those disks of its source mc that
// it leaves out in NotCopied.
func withLeft(j *Job, mc *inventory.Machine, mach inventory.Machine) *inventory.Machine {
	all := mc.WithUSB(j.Disks)
	if j.Plain {
		if pm, err := all.AsPlain(nil); err == nil { // by the names of the plan
			all = pm
		}
	}
	mach.NotCopied = notIn(all.Disks, mach.Disks)
	return &mach
}

// notIn: the disks of all that are not among some.
func notIn(all, some []inventory.Disk) (left []inventory.Disk) {
	have := map[string]bool{}
	for _, d := range some {
		have[d.Name] = true
	}
	for _, d := range all {
		if !have[d.Name] {
			left = append(left, d)
		}
	}
	return left
}
