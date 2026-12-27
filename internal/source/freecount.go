package source

import "hcimig/internal/inventory"

// How much of each disk a first copy leaves out as free space, for a person who wants to
// know before it how much it sends (inventory.Disk.Free). The file systems are asked for
// their own count, which each of them keeps: nothing is looked through for it. Where the
// free space lies is asked when a copy begins (fsmap.go, fsfree.go).

// countFree puts it on the disks of the machine that this program runs on.
func countFree(disks []inventory.Disk) {
	names := make([]string, len(disks))
	for i, d := range disks {
		names[i] = d.Name
	}
	free := localFree(names)
	for i, d := range disks {
		disks[i].Free = inSteps(free[d.Name], d.Size)
	}
}

// inSteps rounds free space down to a sixty-fourth of the disk: a machine at work does not
// send its inventory anew for every file.
func inSteps(free, size int64) int64 {
	if free > size {
		free = size
	}
	step := size / 64
	if step <= 0 || free <= 0 {
		return 0
	}
	return free / step * step
}

// share is what of the free space of a file system lies on a piece of its device, when
// only its sum is known.
func share(free, piece, device int64) int64 {
	if device <= 0 || piece >= device {
		return free
	}
	return int64(float64(free) * (float64(piece) / float64(device)))
}
