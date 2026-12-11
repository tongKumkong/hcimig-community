package transfer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// liveAreaDisk is a tracked disk with ranges read as they lie on a running
// machine (LiveAreaHinter): a FAT32 volume, the EFI system partition, the
// space outside every volume of a Windows source.
type liveAreaDisk struct {
	*trackDisk
	live []Extent
}

func (d *liveAreaDisk) LiveAreas() []Extent { return d.live }

// P2 of release 143: such ranges are read by the record like the rest, and
// a block in them that differs without a recorded write (written after the
// cut, or zeros a disk hands back after a trim) is sent but is never
// evidence against the record. A block outside them that the record missed
// still is.
func TestLiveAreasNeverEvidence(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 64 << 20
	src := mkImage(t, dir, "s.img", size, 31)
	dstPath := filepath.Join(dir, "t.img")
	open := func(token string, written map[string][]Extent, live []Extent) *liveAreaDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return &liveAreaDisk{trackDisk: &trackDisk{FileDisk: fd, token: token, written: written}, live: live}
	}
	td, err := OpenImageTarget(dstPath, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	poke := func(off int64, b byte) {
		f, err := os.OpenFile(src, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteAt([]byte{b, b ^ 0x5a, 1, 2}, off)
		f.Close()
	}
	live := []Extent{{Offset: 300 * bs, Length: 100 * bs}} // a "FAT32 volume"
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	res, _ := passDisks(t, r, []SourceDisk{open("c1", nil, live)}, SendOptions{BlockSize: bs, Workers: 4})

	// A changed-only pass: the live range is read only where the record
	// names a write (350), not in full.
	poke(350*bs, 0x10)
	d := open("c2", map[string][]Extent{"c1": {{Offset: 350 * bs, Length: 4}}}, live)
	res, _ = passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4, Last: res.Memo})
	same(t, src, dstPath, size)
	if st := res.Disks[0]; st.RecordMissed != 0 || res.ReportWrong || d.reads > unchangedCheck+2 {
		t.Fatalf("changed-only pass: %+v reads %d", st, d.reads)
	}
	// No check block lands in it.
	for _, off := range d.offs {
		if off >= 300*bs && off < 400*bs && off != 350*bs {
			t.Fatalf("a check block in the live range at %d", off)
		}
	}

	// A compare-everything copy: a difference in the live range that the
	// record does not name is sent, and is no miss; one outside is.
	poke(320*bs+7, 0x20) // live, not in the record
	poke(700*bs, 0x30)   // not live, not in the record: a real miss
	d = open("c3", map[string][]Extent{"c2": nil}, live)
	res, _ = passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4, Last: res.Memo, Audit: true})
	same(t, src, dstPath, size)
	if st := res.Disks[0]; st.RecordMissed != 1 || len(st.MissedAt) != 1 || st.MissedAt[0] != 700*bs || st.SentBlocks != 2 {
		t.Fatalf("audit: %+v", st)
	}
	// P1c: the receiver read the missed block before the repair and says
	// which 4 KiB piece differed (the first of the block: 4 bytes poked),
	// and that the new VM held other data there.
	if st := res.Disks[0]; len(st.MissedDiffs) != 1 || st.MissedDiffs[0].Offset != 700*bs || st.MissedDiffs[0].Pieces != 1 ||
		len(st.MissedDiffs[0].At) != 1 || st.MissedDiffs[0].At[0] != 700*bs || st.MissedDiffs[0].WasZero {
		t.Fatalf("diffs: %+v", st.MissedDiffs)
	}
	if st := res.Disks[0]; len(st.MissedWhere) != 1 || !strings.Contains(st.MissedWhere[0], "1 of its 4 KiB pieces differed (the new VM held other data there)") {
		t.Fatalf("where: %q", st.MissedWhere)
	}
}
