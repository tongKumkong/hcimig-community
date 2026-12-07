package transfer

import (
	"bytes"
	"errors"
	"testing"
)

type failingDisk struct{}

func (failingDisk) ReadAt([]byte, int64) (int, error) { return 0, errors.New("I/O error") }

// A machine started from the boot image is taken as a new VM by itself only
// when its disks are empty. "Empty" is asked of the places where partition
// tables, file systems, volume managers and RAID sets keep their marks.
func TestHoldsData(t *testing.T) {
	const size = 64 << 20
	empty := make([]byte, size)
	if HoldsData(bytes.NewReader(empty), size) {
		t.Fatal("a disk of zeros was taken for one that holds data")
	}
	mbr := make([]byte, size)
	mbr[510], mbr[511] = 0x55, 0xaa
	if !HoldsData(bytes.NewReader(mbr), size) {
		t.Fatal("a partition table at the start was not seen")
	}
	lvm := make([]byte, size)
	copy(lvm[512+0x18:], "LVM2 001")
	if !HoldsData(bytes.NewReader(lvm), size) {
		t.Fatal("a volume manager's label in the second sector was not seen")
	}
	fs := make([]byte, size)
	copy(fs[1<<20+1080:], []byte{0x53, 0xef}) // ext4 on a partition at 1 MiB
	if !HoldsData(bytes.NewReader(fs), size) {
		t.Fatal("a file system at 1 MiB was not seen")
	}
	tail := make([]byte, size)
	copy(tail[size-512:], "EFI PART") // backup GPT header in the last sector
	if !HoldsData(bytes.NewReader(tail), size) {
		t.Fatal("a mark at the end of the disk was not seen")
	}
	if !HoldsData(failingDisk{}, size) {
		t.Fatal("a disk that cannot be read must count as holding data")
	}
	small := make([]byte, 1<<20)
	if HoldsData(bytes.NewReader(small), int64(len(small))) {
		t.Fatal("a small empty disk was taken for one that holds data")
	}
	small[4096] = 1
	if !HoldsData(bytes.NewReader(small), int64(len(small))) {
		t.Fatal("data on a small disk was not seen")
	}
}
