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

// A check block that differed on a running source is settled by the next copy:
// the record names it as written by then, or it missed a write. What a file
// system discarded meanwhile is not written and reads otherwise all the same: it
// is among the live areas then, and nothing was missed. The same for a block that
// a copy which did not end sent although the record did not name it.
func TestLiveAreasSettleACheckBlock(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	dir := t.TempDir()
	src := mkImage(t, dir, "s.img", size, 33)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	defer td.Close()
	open := func(token string, written map[string][]Extent, live ...Extent) *liveAreaDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return &liveAreaDisk{trackDisk: &trackDisk{FileDisk: fd, token: token, written: written}, live: live}
	}
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	for _, how := range []string{"left open by the last copy", "sent by a copy that did not end"} {
		for _, discarded := range []bool{true, false} {
			before, _ := passDisks(t, r, []SourceDisk{open("c1", nil)}, SendOptions{BlockSize: bs, Workers: 4})
			memo, o := *before.Memo, SendOptions{BlockSize: bs, Workers: 4}
			if how == "left open by the last copy" {
				memo.Pending = [][]int64{{500 * bs}}
			} else {
				o.Seen = NewSeen()
				o.Seen.fit(bs)
				o.Seen.noteOutside(0, 500*bs)
			}
			o.Last = &memo
			d := open("c1", map[string][]Extent{"c1": {{Offset: 10 * bs, Length: bs}}}, Extent{Offset: 90 * bs, Length: bs})
			if discarded {
				d.live = append(d.live, Extent{Offset: 500*bs + 4096, Length: 4096})
			}
			res, _ := passDisks(t, r, []SourceDisk{d}, o)
			if res.ReportWrong == discarded || len(res.Disks[0].CheckPending) > 0 {
				t.Errorf("%s, discarded: %v: wrong %v, left open %v", how, discarded, res.ReportWrong, res.Disks[0].CheckPending)
			}
			if discarded && d.reads > unchangedCheck+3 {
				t.Errorf("%s: %d blocks were read", how, d.reads)
			}
		}
	}
}

// freeLiveDisk is one with free space too.
type freeLiveDisk struct {
	*liveAreaDisk
	free []Extent
}

func (d *freeLiveDisk) FreeAreas() []Extent { return d.free }

// The end of a disk is free, and an earlier copy left it out: the new VM has zeros
// there, the source what was deleted. A later copy reads and sends what was written,
// and nothing of that. The check blocks that lay there stayed there once, as no used
// block came after them: up to 256 MiB of a disk went over in every later copy, for
// nothing. Nor is one read in free space because it was moved off a range before it
// that is read as it lies.
func TestNoCheckBlockInWhatWasLeftOut(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20 // 1024 blocks
	dir := t.TempDir()
	src := mkImage(t, dir, "s.img", size, 35)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	defer td.Close()
	free := []Extent{{Offset: 200 * bs, Length: 100 * bs}}
	left := []Extent{{Offset: 100 * bs, Length: 100 * bs}, {Offset: 500 * bs, Length: size - 500*bs}}
	open := func(token string, written map[string][]Extent) *freeLiveDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return &freeLiveDisk{&liveAreaDisk{trackDisk: &trackDisk{FileDisk: fd, token: token, written: written}, live: left}, free}
	}
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	d := open("c1", nil)
	d.free = append(append([]Extent(nil), free...), left...)
	first, _ := passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4})
	d = open("c2", map[string][]Extent{"c1": {{Offset: 10 * bs, Length: bs}}})
	res, _ := passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4, Last: first.Memo})
	if st := res.Disks[0]; st.SentBlocks > 1 || res.ReportWrong || d.reads < unchangedCheck || d.reads > unchangedCheck+2 {
		t.Errorf("%d blocks sent, %d read, called wrong: %v", st.SentBlocks, d.reads, res.ReportWrong)
	}
	for _, off := range d.offs {
		if overlaps(free, off, bs) || overlaps(left, off, bs) {
			t.Fatalf("read at block %d, in what the first copy left out", off/bs)
		}
	}
}
