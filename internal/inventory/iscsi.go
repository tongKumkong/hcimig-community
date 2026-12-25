package inventory

// ISCSI is a target on iSCSI storage that a machine is signed in to. Its disks
// look like any other: a copy of one is a plain disk of the new VM. The
// copied system would sign in again at its first start, by the entries it
// keeps for that, and have the disk twice with one UUID.
type ISCSI struct {
	// Target: its name; "": all the iSCSI disks of a Windows, which does not
	// say with a disk where it is from.
	Target string `json:"target,omitempty"`
	// LUNs: the names of each LUN's disks here, one for each path to it.
	LUNs [][]string `json:"luns"`
	// Auto: the system signs in to it by itself at every start.
	Auto bool `json:"auto,omitempty"`
}

// Split: the target's LUNs that are among the disks copied, and those that
// are not, each by its first path.
func (t ISCSI) Split(copied func(disk string) bool) (in, out []string) {
	for _, paths := range t.LUNs {
		name := ""
		for _, p := range paths {
			if copied(p) {
				name = p
				break
			}
		}
		if name != "" {
			in = append(in, name)
		} else if len(paths) > 0 {
			out = append(out, paths[0])
		}
	}
	return in, out
}
