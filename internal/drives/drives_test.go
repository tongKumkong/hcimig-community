package drives

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// What Windows answers, as its own structures lie in memory.
func TestWhatWindowsAnswersOfADisk(t *testing.T) {
	put := func(n int, at map[int]uint64) []byte {
		b := make([]byte, n)
		for i, v := range at {
			binary.LittleEndian.PutUint32(b[i:], uint32(v))
			if i+8 <= n && v>>32 != 0 {
				binary.LittleEndian.PutUint64(b[i:], v)
			}
		}
		return b
	}
	if size, removable := geometry(put(40, map[int]uint64{8: 12, 24: 2 << 40})); size != 2<<40 || removable {
		t.Errorf("a fixed disk of 2 TiB: %d %v", size, removable)
	}
	if _, removable := geometry(put(40, map[int]uint64{8: 11, 24: 1 << 34})); !removable {
		t.Error("a stick is not known as one")
	}
	if got := bus(put(1024, map[int]uint64{4: 1024, 28: busISCSI})); got != busISCSI {
		t.Errorf("bus %d", got)
	}
	for b, want := range map[uint64]bool{0: false, 1: true, 2: false, 3: true} { // 2: read-only
		if got := offline(put(16, map[int]uint64{0: 16, 8: b})); got != want {
			t.Errorf("attributes %d: offline %v", b, got)
		}
	}
	one := map[int]uint64{0: 1, 8: 3, 16: 1 << 20, 24: 1 << 40}
	if got := disksOf(put(32, one)); !reflect.DeepEqual(got, []int{3}) {
		t.Errorf("a volume on one disk: %v", got)
	}
	if got := disksOf(put(56, map[int]uint64{0: 2, 8: 1, 32: 2})); !reflect.DeepEqual(got, []int{1, 2}) {
		t.Errorf("a mirror: %v", got)
	}
	// An answer that is short, or none, says nothing.
	size, removable := geometry(nil)
	if size != 0 || removable || bus(nil) != 0 || offline(nil) || disksOf(nil) != nil || len(disksOf(put(32, map[int]uint64{0: 9, 8: 1}))) != 1 {
		t.Error("something is read out of nothing")
	}
}

// One report is not long, however many volumes there are: how many are left out is said.
func TestAListOfVolumesIsNotLong(t *testing.T) {
	for _, c := range []struct{ name, volumes, want int }{{3, 90, 90}, {3, 130, most}, {400, 90, room / 400}} {
		var d inventory.Drives
		for i := 0; i < c.volumes; i++ {
			list(&d, inventory.DiskVolume{At: fmt.Sprintf("%0*d", c.name, i)})
		}
		if len(d.Here) != c.want || d.More != c.volumes-c.want || strings.TrimLeft(d.Here[c.want-1].At, "0") != fmt.Sprint(c.want-1) {
			t.Errorf("%d names of %d: %d are there, %d more", c.volumes, c.name, len(d.Here), d.More)
		}
	}
}
