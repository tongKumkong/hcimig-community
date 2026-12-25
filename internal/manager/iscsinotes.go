package manager

import (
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
		case t.Auto && len(in) > 0 && mach.Platform == "windows":
			// Nothing of a Windows' list of targets is touched on the new VM.
			w = append(w, "this Windows signs in by itself to iSCSI storage. Its disks there are copied ("+strings.Join(in, ", ")+") and are plain disks of the new VM, which keeps the list of targets too and opens the originals as well. "+iscsiTwice+
				". Then, on the new VM, take those targets out of the iSCSI Initiator (Favorite Targets), so that it has each disk once")
			if len(out) > 0 {
				w = append(w, "of the iSCSI disks of this Windows these are not copied: "+strings.Join(out, ", "))
			}
		case !t.Auto || len(out) == 0:
			// Copied: the adaptation switches the entry off (finalize.sh).
		case len(in) == 0:
			from := ""
			if t.Target != "" {
				from = "; target " + t.Target
			}
			w = append(w, "this server signs in by itself to iSCSI storage whose disks are not copied ("+strings.Join(out, ", ")+from+"). "+iscsiTwice)
		default:
			w = append(w, "iSCSI target "+t.Target+" holds disks that are copied ("+strings.Join(in, ", ")+") and disks that are not ("+strings.Join(out, ", ")+"): the new VM signs in to it again for those, and then has the copied ones twice, with one UUID. Copy all of them, or none")
		}
	}
	return w
}

// iscsiLeft: the targets a source signs in to by itself and its new VM too: those
// of which the job copies no disk, and of a Windows (by its disks) also those
// it copies. copied: these are the latter.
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
