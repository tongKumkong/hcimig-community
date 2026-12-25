package source

import (
	"sort"
	"strings"

	"hcimig/internal/inventory"
)

// followPlaces takes the disks of a migration by what stays with them
// (inventory.Disk.Place) when a restart gave their names to others: o names them
// as they are called now, and they come in the order that they had. less is the
// order of the names on this system. An error when a name went to a disk that the
// migration leaves out, and its own cannot be found.
func followPlaces(disks []inventory.Disk, o *Options, less func(a, b string) bool) ([]inventory.Disk, error) {
	now := inventory.NamesNow(o.Places, disks)
	if now == nil {
		return disks, inventory.LeftOutNow(o.Places, o.LeftPlaces, disks)
	}
	then := map[string]string{}
	var all, said []string
	for was, is := range now {
		then[is] = was
		all = append(all, is)
		if is != was {
			said = append(said, was+" is "+is+" now")
		}
	}
	sort.Strings(said)
	o.logf("the system gave disks of this machine other names since the migration was set up (%s). They are followed by their own ids or by where they sit; nothing to do", strings.Join(said, ", "))
	names := func(list []string) (out []string) {
		for _, n := range list {
			for was, is := range now {
				if strings.EqualFold(was, strings.TrimPrefix(strings.TrimSpace(n), "/dev/")) {
					n = is
					break
				}
			}
			out = append(out, n)
		}
		return out
	}
	o.Disks, o.ReadBefore, o.PlainPick = names(o.Disks), names(o.ReadBefore), names(o.PlainPick)
	if len(o.Exclude) > 0 {
		// Those are the names of the day the agent was installed: what it
		// leaves out is what the migration does not have.
		switch {
		case !o.Plain:
			o.Disks = all
		case len(o.PlainPick) == 0:
			// The members of the RAID sets are not among these disks, and the
			// sets are read from them.
			for set := range o.PlainIDs {
				all = append(all, set)
			}
			o.PlainPick = all
		}
		o.Exclude = nil
	}
	key := func(d inventory.Disk) string {
		if was, ok := then[d.Name]; ok {
			return was
		}
		return d.Name
	}
	sort.SliceStable(disks, func(i, j int) bool { return less(key(disks[i]), key(disks[j])) })
	return disks, nil
}

// driveLess is the order of Windows' disk numbers: PhysicalDrive2 before
// PhysicalDrive10.
func driveLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}
