package transfer

import (
	"fmt"
	"strings"

	"hcimig/internal/inventory"
)

// DiskRef names one source disk of a pass: what the manager keeps of the
// disks a new VM was filled from.
type DiskRef struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	// ID: the platform's identity of the disk (inventory.Disk.Ident).
	ID string `json:"id,omitempty"`
	// Place: what stays with a disk of a system that names its disks anew at
	// every start (inventory.Disk.Place).
	Place string `json:"place,omitempty"`
}

// DiskRefs is the DiskRef of each disk, in order.
func DiskRefs(disks []inventory.Disk) []DiskRef {
	out := make([]DiskRef, len(disks))
	for i, d := range disks {
		out[i] = DiskRef{Name: d.Name, Size: d.Size, ID: d.Ident, Place: d.Place}
	}
	return out
}

// toldBy is what tells two disks apart, as each of them has it: the platform's
// identity where both have one, else what stays with the disk, else the name.
func toldBy(was, is DiskRef) (a, b string) {
	if was.ID != "" && is.ID != "" {
		return was.ID, is.ID
	}
	if was.Place != "" && is.Place != "" {
		return was.Place, is.Place
	}
	return was.Name, is.Name
}

// exchanged says of each disk of a pass that is another one than the pass of
// this memo read in the same place what that was.
func (m *PassMemo) exchanged(now []DiskRef) map[int]string {
	out := map[int]string{}
	if m == nil || len(m.Disks) != len(now) {
		return out
	}
	for i, d := range now {
		a, b := toldBy(m.Disks[i], d)
		if a != "" && b != "" && !strings.EqualFold(a, b) {
			out[i] = fmt.Sprintf("it is another disk than the last copy read in this place (%s then, %s now)", a, b)
		}
	}
	return out
}

// DiskSetChanged is in the reason of a copy that was refused because the
// source's disks are no longer the ones the earlier copies read.
const DiskSetChanged = "the source's disks are not the ones the earlier copies read"

// DisksNamed: every disk of the set has a name. A set kept from a reader
// that did not name its disks yet (an older collector or host agent, its
// first good copy after the manager was updated) has none, and can only be
// held to its number: an empty name matches no disk, and every later copy
// was refused for good ("gone: , ; new: Hard disk 1").
func DisksNamed(set []DiskRef) bool {
	for _, d := range set {
		if d.Name == "" {
			return false
		}
	}
	return len(set) > 0
}

// CheckDiskSet refuses a pass whose disks are not the set the earlier good
// passes of this migration read (expect; nil: nothing is known, nothing is
// checked). Disks reach their place on the new VM by their position in the
// pass, so with one disk fewer the others moved up: a later disk was written
// over the copy of the removed one, and its own earlier copy stayed on the
// new VM as one more disk, old and with the same identity, without a word.
// names: this kind of source names its disks durably (a VMware VM's "Hard
// disk 2"), so the names must be the same as well; where a name is only the
// order the system found the disks in (sda, PhysicalDrive1) only the number
// is held to.
//
// Where the platform gives each disk an identity of its own (DiskRef.ID:
// Hyper-V, Nutanix) the disk of each name (or, where names are not held
// to, in each place) must be the same one as well: another VHDX put at the
// same controller place has the same name and number (the lab, 2026-12-11,
// read in the code: not refused). Compared only where both copies know the
// identity (a job
// whose first copy was made before identities were kept is held to names
// and number until a good copy records them, see the manager).
func CheckDiskSet(expect []DiskRef, now []inventory.Disk, names bool) error {
	what := DiskSetChange(expect, now, names)
	if what == "" {
		return nil
	}
	list := func(l []DiskRef) string {
		var s []string
		for _, d := range l {
			s = append(s, fmt.Sprintf("%s (%s)", d.Name, human(d.Size)))
		}
		return strings.Join(s, ", ")
	}
	return fmt.Errorf("%s (%s). Earlier: %s. Now: %s. Nothing was copied this time: each disk goes to its place on the new VM by its position, so a copy now would write one disk over another's copy and leave an old copy behind. "+
		"If a disk was taken away or added on the source by mistake, put it back as it was and copy again. If the change is meant, remove this migration and add the machine again, so that the new VM is made for the disks the source has now",
		DiskSetChanged, what, list(expect), list(DiskRefs(now)))
}

// DiskSetChange: what is another set now ("": nothing is; CheckDiskSet).
func DiskSetChange(expect []DiskRef, now []inventory.Disk, names bool) string {
	if len(expect) == 0 {
		return ""
	}
	names = names && DisksNamed(expect)
	cur := DiskRefs(now)
	var gone, added []string
	if names {
		have := map[string]int{}
		for _, d := range cur {
			have[strings.ToLower(d.Name)]++
		}
		for _, d := range expect {
			if have[strings.ToLower(d.Name)] == 0 {
				gone = append(gone, d.Name)
			} else {
				have[strings.ToLower(d.Name)]--
			}
		}
		was := map[string]int{}
		for _, d := range expect {
			was[strings.ToLower(d.Name)]++
		}
		for _, d := range cur {
			if was[strings.ToLower(d.Name)] == 0 {
				added = append(added, d.Name)
			} else {
				was[strings.ToLower(d.Name)]--
			}
		}
	}
	var replaced []string
	if len(cur) == len(expect) && len(gone) == 0 && len(added) == 0 {
		// The disk of the same name where names are held to (the same
		// disks may come in another order), else the one in the same place.
		idOf := map[string]string{}
		for _, d := range expect {
			idOf[strings.ToLower(d.Name)] = d.ID
		}
		for i := range cur {
			was := expect[i].ID
			if names {
				was = idOf[strings.ToLower(cur[i].Name)]
			}
			if was != "" && cur[i].ID != "" && !strings.EqualFold(was, cur[i].ID) {
				replaced = append(replaced, fmt.Sprintf("%s was %s, is %s now", cur[i].Name, was, cur[i].ID))
			}
		}
		if len(replaced) == 0 {
			return ""
		}
	}
	what := fmt.Sprintf("there were %d, there are %d now", len(expect), len(cur))
	if len(replaced) > 0 {
		what = "another disk in the same place: " + strings.Join(replaced, "; ")
	}
	if len(gone) > 0 || len(added) > 0 {
		what = ""
		if len(gone) > 0 {
			what = "gone: " + strings.Join(gone, ", ")
		}
		if len(added) > 0 {
			if what != "" {
				what += "; "
			}
			what += "new: " + strings.Join(added, ", ")
		}
	}
	return what
}
