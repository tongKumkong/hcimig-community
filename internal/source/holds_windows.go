package source

import (
	"fmt"
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func openRaw(d inventory.Disk) (transfer.SourceDisk, func() error, error) {
	pool, err := newHandlePool(d.Path, 1)
	if err != nil {
		return nil, nil, err
	}
	w := &winDisk{info: d, raw: pool, logf: func(string, ...interface{}) {}}
	fmt.Sscanf(d.Name, "PhysicalDrive%d", &w.num)
	return w, w.close, nil
}

// volumeName: the name that people gave a volume ("Recordings").
func volumeName(volume string) string {
	p, err := syscall.UTF16PtrFromString(volume)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 64)
	procGetVolumeInformationW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0, 0, 0, 0)
	return syscall.UTF16ToString(buf)
}

// localHolds: the volumes on each disk, by letter or folder.
func localHolds() map[string][]inventory.DiskVolume {
	out := map[string][]inventory.DiskVolume{}
	add := func(name string, on []VolPiece) {
		s := shadowVolOf(name)
		if !s.path {
			return // no letter and no folder: nobody works with it
		}
		v, seen := inventory.DiskVolume{At: s.label, Label: volumeName(name), Size: s.size, Used: inSteps(s.size-s.free, s.size)}, map[int]bool{}
		for _, p := range on {
			if d := fmt.Sprintf("PhysicalDrive%d", p.Disk); !seen[p.Disk] {
				seen[p.Disk] = true
				out[d] = append(out[d], v)
			}
		}
	}
	vols, multi := listAllVolumes()
	for _, v := range vols {
		add(v.name, []VolPiece{{Disk: v.disk, Start: v.start, Length: v.length}})
	}
	for _, v := range multi {
		add(v.name, v.pieces)
	}
	return out
}

// localNeeds: what the running Windows needs of a disk, by its registry.
func localNeeds() func(inventory.Disk) *inventory.Need {
	needs := inventory.WindowsNeeds(liveRegistry{}, SettingsText)
	return func(d inventory.Disk) *inventory.Need { return d.NeededBy(needs) }
}
