package source

import (
	"encoding/binary"

	"hcimig/internal/transfer"
)

// winLoad is what Windows has counted on the drives that a disk lies on. Each answer is
// a DISK_PERFORMANCE (winioctl.h; IOCTL_DISK_PERFORMANCE), its times in 100 ns.
// QueueDepth is all that the drive was given and has not ended: writes and flushes, and
// reads too, which are other programs' while the copy stands still.
func winLoad(drives [][]byte) (l transfer.DiskLoad) {
	le, took := binary.LittleEndian, uint64(0)
	for _, b := range drives {
		l.ReadBytes += le.Uint64(b[0:])       // BytesRead
		took += le.Uint64(b[24:])             // WriteTime
		l.Writes += uint64(le.Uint32(b[44:])) // WriteCount
		l.Waiting += int(le.Uint32(b[48:]))   // QueueDepth
	}
	l.Timed, l.WriteMS = true, uint32(took/1e4)
	return l
}

const diskPerformanceSize = 88 // sizeof(DISK_PERFORMANCE)
