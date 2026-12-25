package source

import (
	"fmt"

	"hcimig/internal/transfer"
)

// Free space of a volume that is read without a shadow copy.
//
// The free space that a shadow copy names is of the same moment as the data
// read from it (fsfree.go). A running volume goes on: what it calls free at one
// look can hold a file a second later, and the copy that left it out has zeros
// there. That is no harm while another copy follows, because each one reads
// what the copies before it cannot have:
//
//   - by the record of writes: what was written since that copy began, before the
//     look, and what was left out then and is in use now, written or not
//     (freeHist);
//   - without the record: everything that is in use.
//
// No copy follows the final one. It leaves nothing out for being free on a
// running volume; when it goes by the record it only does not read again what
// the copy before left out and what is free still.
//
// Until 2026-12-24 such a volume was read whole at the first copy, and its free
// space once more whenever the copy before had had a shadow copy of it:
// terabytes of nothing on a file server.

// leftOut is what a copy does not read of a disk: free by the shadow copies
// (page files and the like with it), live by the volumes read as they run.
func leftOut(free, live []transfer.Extent, final bool) []transfer.Extent {
	if final || len(live) == 0 {
		return free
	}
	return unreadAreas(free, live)
}

// unreadAreas is what the new VM may not hold of a disk after a copy that went
// by the record, for the copies after it.
func unreadAreas(free, live []transfer.Extent) []transfer.Extent {
	return mergeExtents(append(append([]transfer.Extent(nil), free...), live...))
}

// liveFreeLine is the record's line for such a volume.
func liveFreeLine(label string, size int64, vf *volumeFree, err error, final bool) string {
	if err != nil {
		return fmt.Sprintf("%s NTFS %s: read whole, free space included (%v)", label, transfer.Human(size), err)
	}
	s := fmt.Sprintf("%s NTFS %s, %s in use, by the running volume: ", label, transfer.Human(size), transfer.Human(vf.UsedBytes()))
	if final {
		return s + fmt.Sprintf("its %s of free space is read only if this final copy compares everything", transfer.Human(vf.FreeBytes))
	}
	return s + fmt.Sprintf("%s of free space is not read; what is taken into use from now on is for the next copy", transfer.Human(vf.FreeBytes))
}
