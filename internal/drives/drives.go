// Package drives says which disks the system it runs in sees, and which of the volumes on
// them it can use. With it the small report program in a new VM (cmd/hcimig-report) tells
// the manager whether the drives of the old machine are there.
//
// It asks the system for what that knows already: Windows for its disks and volumes, Linux
// for its mounts and its list of them, /etc/fstab. No disk is read, nothing is changed.
package drives

import (
	"encoding/binary"

	"hcimig/internal/inventory"
)

// most: so many volumes are named, and room: so many bytes of names. One report is not long.
const most, room = 100, 5 << 10

// list names a volume that can be used.
func list(d *inventory.Drives, v inventory.DiskVolume) {
	n := len(v.At) + len(v.Label)
	for _, h := range d.Here {
		n += len(h.At) + len(h.Label)
	}
	if len(d.Here) == most || n > room {
		d.More++
		return
	}
	d.Here = append(d.Here, v)
}

// What Windows answers about a disk or a volume, in its own structures.

const (
	busUSB     = 7
	busISCSI   = 9
	busVHDFile = 15 // the image of a disk, opened as one
	busSpaces  = 16 // made of other disks in a storage pool, which Windows shows no more
)

// geometry: a DISK_GEOMETRY_EX.
func geometry(b []byte) (size int64, removable bool) {
	if len(b) < 32 {
		return 0, false
	}
	return int64(binary.LittleEndian.Uint64(b[24:])), binary.LittleEndian.Uint32(b[8:]) == 11
}

// bus: what a disk hangs on, by its STORAGE_DEVICE_DESCRIPTOR.
func bus(b []byte) uint32 {
	if len(b) < 32 {
		return 0
	}
	return binary.LittleEndian.Uint32(b[28:])
}

// offline: a GET_DISK_ATTRIBUTES.
func offline(b []byte) bool { return len(b) >= 16 && b[8]&1 != 0 }

// disksOf: the numbers of the disks that a volume lies on, by its VOLUME_DISK_EXTENTS.
func disksOf(b []byte) (out []int) {
	if len(b) < 8 {
		return nil
	}
	for n := binary.LittleEndian.Uint32(b); n > 0 && len(b) >= 32; n, b = n-1, b[24:] {
		out = append(out, int(binary.LittleEndian.Uint32(b[8:])))
	}
	return out
}
