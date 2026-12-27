package source

import "strconv"

// localFree is about what a copy finds free in the NTFS volumes of each of the disks.
func localFree(disks []string) map[string]int64 {
	free := map[string]int64{}
	add := func(name string, pieces []VolPiece) {
		var all int64
		for _, p := range pieces {
			all += p.Length
		}
		n := shadowVolOf(name).free
		for _, p := range pieces {
			free["PhysicalDrive"+strconv.Itoa(p.Disk)] += share(n, p.Length, all)
		}
	}
	vols, multi := listAllVolumes()
	for _, v := range vols {
		if v.fs == "NTFS" {
			add(v.name, []VolPiece{{Disk: v.disk, Start: v.start, Length: v.length}})
		}
	}
	for _, v := range multi {
		if v.fs == "NTFS" {
			add(v.name, v.pieces)
		}
	}
	return free
}
