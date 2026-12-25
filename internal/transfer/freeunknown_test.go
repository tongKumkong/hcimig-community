package transfer

import (
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"hcimig/internal/inventory"
)

// noMapDisk is a tracked disk with a volume whose free places are not known
// and read as zeros (FreeUnknownHinter): ReFS on a shadow copy.
type noMapDisk struct {
	*trackDisk
	noMap []Extent
}

func (d *noMapDisk) FreeUnknownAreas() []Extent { return d.noMap }

// A file deleted on such a volume makes its places read as zeros, and no write
// names them: the new VM gets the zeros, and the record is not blamed for it.
// A change without zeros there, and any change elsewhere, still speaks against
// the record.
func TestFreedSpaceWithoutAMapIsNoEvidence(t *testing.T) {
	dir := t.TempDir()
	const bs, size = 64 << 10, 64 << 20
	const n = size / bs
	src, dst := mkImage(t, dir, "s.img", size, 5), filepath.Join(dir, "t.img")
	put := func(off int64, b []byte) {
		f, err := os.OpenFile(src, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteAt(b, off); err != nil {
			t.Fatal(err)
		}
	}
	full := make([]byte, 600*bs) // blocks 200 to 799: no zeros anywhere
	rand.New(rand.NewSource(1)).Read(full)
	put(200*bs, full)
	volume := []Extent{{Offset: 300 * bs, Length: 200 * bs}}
	td, err := OpenImageTarget(dst, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	var last *SendResult
	pass := func(token, before string, o SendOptions) *SendResult {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		o.BlockSize, o.Workers = bs, 4
		if last != nil {
			o.Last = last.Memo
		}
		last, _ = passDisks(t, r, []SourceDisk{&noMapDisk{trackDisk: &trackDisk{FileDisk: fd, token: token, written: map[string][]Extent{before: nil}}, noMap: volume}}, o)
		same(t, src, dst, size)
		return last
	}
	pass("c1", "", SendOptions{})
	var in []int64 // the check blocks on the volume
	for _, b := range checkBlocks(n) {
		if b >= 300 && b < 500 {
			in = append(in, b)
		}
	}
	freed, changed := make([]byte, 8<<10), []byte{1, 2, 3, 4}
	put(in[3]*bs+512, freed)
	put(in[9]*bs, make([]byte, bs))
	if res := pass("c2", "c1", SendOptions{}); res.ReportWrong || res.Disks[0].SentBlocks != 1 || res.Disks[0].ZeroBlocks != 1 {
		t.Fatalf("freed space at check blocks: the record is blamed: %v, %d blocks sent, %d as zeros", res.ReportWrong, res.Disks[0].SentBlocks, res.Disks[0].ZeroBlocks)
	}
	put(321*bs+3<<10, freed)
	put(401*bs+9, changed)
	put(701*bs, freed)
	st := pass("c3", "c2", SendOptions{Audit: true}).Disks[0]
	missed := map[int64]bool{}
	for _, off := range st.MissedAt {
		missed[off/bs] = true
	}
	if st.RecordMissed != 2 || !missed[401] || !missed[701] || st.SentBlocks != 3 {
		t.Fatalf("a compare of everything: %d missed at %v, %d sent", st.RecordMissed, st.MissedAt, st.SentBlocks)
	}
	pass("c4", "", SendOptions{}) // what was missed ended the trust: a new start
	put(in[5]*bs+100, changed)
	if res := pass("c5", "c4", SendOptions{}); !res.ReportWrong {
		t.Fatal("a change without zeros at a check block is not taken for a write that the record missed")
	}
}

// Where freed space can be: zeros of a cluster's size, wherever its sectors
// begin, inside a range without a map.
func TestFreeUnknown(t *testing.T) {
	sd := &sendDisk{noMap: []Extent{{Offset: 1 << 20, Length: 1 << 20}}}
	block := func(from, sectors int) []byte {
		p := make([]byte, 64<<10)
		rand.New(rand.NewSource(2)).Read(p)
		copy(p[from*512:(from+sectors)*512], make([]byte, 64<<10))
		return p
	}
	for _, c := range []struct {
		name          string
		from, sectors int
		off           int64
		zero, want    bool
	}{
		{"none", 0, 0, 1 << 20, false, false},
		{"less than a cluster", 5, 7, 1 << 20, false, false},
		{"a cluster", 5, 8, 1 << 20, false, true},
		{"at the end", 120, 8, 1 << 20, false, true},
		{"outside", 5, 8, 0, false, false},
		{"behind", 5, 8, 2 << 20, false, false},
		{"all zeros", 0, 0, 1 << 20, true, true},
	} {
		if got := sd.freeUnknown(block(c.from, c.sectors), c.zero, c.off); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if (&sendDisk{}).freeUnknown(block(0, 128), true, 1<<20) {
		t.Error("a disk whose free space is known")
	}
}
