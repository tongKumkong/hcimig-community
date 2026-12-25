package source

import (
	"fmt"
	"strings"

	"hcimig/internal/transfer"
)

// A volume without room for its shadow copy.
//
// Windows refuses the whole set (0x8004231F) when one of its volumes has no
// room, and the set holds small volumes too: the 100 MB of Windows 7 and Server
// 2008 R2 that hold nothing but the start-up files. Until 2026-12-24 every
// other volume then lost the common moment and the applications' writers, at
// every copy. Now the set is made again at once without the volumes that have
// too little room.

// firstStorage is what Windows begins a volume's shadow copy storage with
// (MinDiffAreaFileSize in "Registry Keys and Values for Backup and Restore").
func firstStorage(size int64) int64 {
	if size < 500<<20 {
		return 32 << 20
	}
	return 320 << 20
}

func (v shadowVol) full() bool { return v.size > 0 && v.free < firstStorage(v.size) }

// startUp: a small volume that Windows shows nobody (no drive letter, no
// folder): it holds the files Windows starts or repairs itself with, and is
// written when those are updated, not while a machine does its work.
func (v shadowVol) startUp() bool { return !v.path && v.size > 0 && v.size <= 1<<30 }

// readQuietly: this volume has no shadow copy because of err, and needs none.
func (v shadowVol) readQuietly(err error) bool { return shadowCode(err) == vssNoRoom && v.startUp() }

// noRoom: the volumes of a set that failed with err which have no room for a
// shadow copy, and the others. No full ones when the set failed for something
// else, or when none or all of them are full.
func noRoom(err error, vols []shadowVol) (full, rest []shadowVol) {
	if shadowCode(err) != vssNoRoom {
		return nil, vols
	}
	for _, v := range vols {
		if v.full() {
			full = append(full, v)
		} else {
			rest = append(rest, v)
		}
	}
	if len(rest) == 0 {
		return nil, vols
	}
	return full, rest
}

// leftOut notes the volumes the set was made without for want of room.
func (s *shadowSet) leftOut(full []shadowVol) {
	for _, v := range full {
		room := fmt.Sprintf("%s free, and Windows begins with %s", transfer.Human(v.free), transfer.Human(firstStorage(v.size)))
		if v.startUp() {
			s.lines = append(s.lines, fmt.Sprintf("the volume %s (%s, without a drive letter: Windows' start-up or recovery files) has no room for a shadow copy (%s): the set is made without it", strings.TrimRight(v.name, `\`), transfer.Human(v.size), room))
			continue
		}
		s.note.Apart = append(s.note.Apart, v.label)
		s.lines = append(s.lines, fmt.Sprintf("WARNING: volume %s has no room for a shadow copy (%s): the set is made without it, and it gets a shadow copy of its own, made at another time, if Windows makes one. Free some space on it", v.label, room))
	}
}
