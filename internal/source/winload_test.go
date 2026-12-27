package source

import (
	"encoding/binary"
	"testing"

	"hcimig/internal/transfer"
)

// A copy gives way to the writes of the machine that it reads, on Windows as on Linux:
// how many there were, how long they took and whether some wait comes from the count that
// Windows keeps of each drive. (On the lab a program's writes to the disk being read
// came ten times slower, and the copy did not know: 2026-12-26.)
func TestWindowsCountsHowLongWritesTake(t *testing.T) {
	drive := func(read, writeTime uint64, writes, depth uint32) []byte {
		b := make([]byte, diskPerformanceSize)
		binary.LittleEndian.PutUint64(b[0:], read)
		binary.LittleEndian.PutUint64(b[8:], 1<<40)  // BytesWritten
		binary.LittleEndian.PutUint64(b[16:], 1<<50) // ReadTime
		binary.LittleEndian.PutUint64(b[24:], writeTime)
		binary.LittleEndian.PutUint64(b[32:], 1<<51) // IdleTime
		binary.LittleEndian.PutUint32(b[40:], 777)   // ReadCount
		binary.LittleEndian.PutUint32(b[44:], writes)
		binary.LittleEndian.PutUint32(b[48:], depth)
		return b
	}
	for _, c := range []struct {
		name   string
		drives [][]byte
		want   transfer.DiskLoad
	}{
		{"one drive", [][]byte{drive(5<<30, 33*420*1e3, 420, 2)}, transfer.DiskLoad{ReadBytes: 5 << 30, Writes: 420, Timed: true, WriteMS: 1386, Waiting: 2}},
		{"a volume over two drives", [][]byte{drive(1<<20, 5e4, 10, 0), drive(2<<20, 7e4, 1, 1)}, transfer.DiskLoad{ReadBytes: 3 << 20, Writes: 11, Timed: true, WriteMS: 12, Waiting: 1}},
		// 50 days of writes one after the other: the ms begin at 0 again, as on Linux.
		{"after 32 bits", [][]byte{drive(0, (1<<32+5)*1e4, 1, 0)}, transfer.DiskLoad{Writes: 1, Timed: true, WriteMS: 5}},
	} {
		if got := winLoad(c.drives); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}
