package source

import "hcimig/internal/inventory"

// Which disks on USB are the machine's own, and which are not (inventory/usb.go
// says why they are told apart).

// asideUSB marks the disks on USB that are not the machine's own
// (inventory.Disk.Aside), as far as that can be told:
//
//   - starts: the disks that the running system starts from. nil: they are not
//     known, as in the boot image, where that system does not run. When none of
//     the other disks looks as if the machine could start from it, the first one
//     on USB that does is its own, unless it is a stick.
//   - joined: disks of which the system has made one thing (a volume group, a
//     RAID set). That is not taken apart.
//   - Where the machine had no disk then, those on USB are its own, but no stick.
//
// What the system starts from is no removable disk either, whatever it says.
func asideUSB(disks []inventory.Disk, starts map[string]bool, joined [][]string, o *Options) {
	own, bootable := map[string]bool{}, false
	var maybe []inventory.Disk
	for i, d := range disks {
		usb := d.Bus == "usb"
		switch {
		case diskIn(o.Exclude, d) || d.View != "":
		case starts[d.Name], !usb && !d.Removable:
			own[d.Name], bootable = true, bootable || d.Bootable
			disks[i].Removable = false
		case usb && !d.Removable:
			maybe = append(maybe, d)
		}
	}
	for _, d := range maybe {
		if starts == nil && !bootable && d.Bootable {
			own[d.Name], bootable = true, true
		}
	}
	if len(own) == 0 {
		for _, d := range maybe {
			own[d.Name] = true
		}
	}
	for more := true; more; {
		more = false
		for _, set := range joined {
			with := false
			for _, n := range set {
				with = with || own[n]
			}
			for _, n := range set {
				if with && !own[n] {
					own[n], more = true, true
				}
			}
		}
	}
	var mine []inventory.Disk
	aside := false
	for i, d := range disks {
		disks[i].Aside = d.Bus == "usb" && !own[d.Name]
		aside = aside || disks[i].Aside
		if own[d.Name] {
			mine = append(mine, d)
		}
	}
	if aside && len(mine) > 0 {
		// It comes first on the new VM, also when somebody names a disk on USB
		// from which a machine can start as well.
		boot := inventory.OrderBootFirst(mine)[0].Name
		for i := range disks {
			disks[i].Boot = disks[i].Name == boot
		}
	}
}

// apart parts the disks of a reading (inventory.PartUSB). One on USB that somebody
// named does not stay aside, nor one that this migration has read before.
func apart(all []inventory.Disk, o *Options) (disks, usb []inventory.Disk) {
	all = append([]inventory.Disk(nil), all...)
	for i, d := range all {
		all[i].Aside = d.Aside && !diskIn(o.Disks, d) && !diskIn(o.ReadBefore, d)
	}
	return inventory.PartUSB(all)
}
