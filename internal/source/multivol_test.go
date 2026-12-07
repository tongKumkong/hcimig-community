package source

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

const tGiB = int64(1) << 30

// What is said about a Windows volume the agent cannot read from a shadow copy.
func TestMultiVolumeNote(t *testing.T) {
	raid5 := multiVolumeNote("E:", "NTFS", []VolPiece{{Disk: 3, Length: tGiB}, {Disk: 2, Length: tGiB}, {Disk: 1, Length: tGiB}}, "no layout this program knows")
	for _, want := range []string{"volume E: (NTFS)", "3 pieces", "3.0 GiB of disk in all", "PhysicalDrive1, PhysicalDrive2, PhysicalDrive3", "RAID-5 or striped", "cannot read this volume from a shadow copy (no layout this program knows)", "every one of these disks must be in the migration", "source boot image"} {
		if !strings.Contains(raid5, want) {
			t.Errorf("%q is missing in %q", want, raid5)
		}
	}
	plain := multiVolumeNote(`\\?\Volume{x}\`, "", []VolPiece{{Disk: 1, Length: 5 * tGiB}, {Disk: 2, Length: 3 * tGiB}}, "")
	if !strings.Contains(plain, "no file system named") || strings.Contains(plain, "RAID-5") || strings.Contains(plain, "()") {
		t.Errorf("two pieces: %q", plain)
	}
	ok := multiVolumeMappedNote("F:", "NTFS", "mirrored", []VolPiece{{Disk: 2, Length: tGiB}, {Disk: 1, Length: tGiB}})
	if !strings.Contains(ok, "a mirrored volume") || !strings.Contains(ok, "PhysicalDrive1, PhysicalDrive2") || !strings.Contains(ok, "read from its shadow copy") || !strings.Contains(ok, "when one does not") {
		t.Errorf("mapped: %q", ok)
	}
}

// fakeLayout answers "where in the volume is this byte of a disk" for
// volumes laid out the way Windows' disk management lays them out.
type fakeLayout struct {
	kind   string // spanned | mirror | stripe | raid5
	pieces []VolPiece
	unit   int64
	asked  int
}

var errNoPlace = errors.New("ERROR_INVALID_PARAMETER")

func (f *fakeLayout) p2l(disk int, off int64) (int64, error) {
	f.asked++
	for i, p := range f.pieces {
		if p.Disk != disk || off < p.Start || off >= p.Start+p.Length {
			continue
		}
		d := off - p.Start
		switch f.kind {
		case "spanned":
			var before int64
			for _, q := range f.pieces[:i] {
				before += q.Length
			}
			return before + d, nil
		case "mirror":
			return d, nil
		case "stripe":
			n := int64(len(f.pieces))
			return (d/f.unit*n+int64(i))*f.unit + d%f.unit, nil
		case "raid5":
			// Left-symmetric: in row r the parity is on column n-1-(r mod n).
			n := int64(len(f.pieces))
			row := d / f.unit
			par := n - 1 - row%n
			col := int64(i)
			if col == par {
				return 0, errNoPlace
			}
			k := (col - par - 1 + n) % n // which data stripe of the row
			return (row*(n-1)+k)*f.unit + d%f.unit, nil
		}
	}
	return 0, errNoPlace
}

func TestMapVolume(t *testing.T) {
	// Spanned over two disks, and extended on one disk: straight runs, one after the other.
	sp := &fakeLayout{kind: "spanned", pieces: []VolPiece{{Disk: 1, Start: 1 << 20, Length: 2 * tGiB}, {Disk: 3, Start: 33 << 20, Length: 3*tGiB + 4096}}}
	runs, kind, err := mapVolume(sp.pieces, 5*tGiB+4096, sp.p2l)
	if err != nil || kind != "spanned or extended" || runs[0] != (pieceRun{}) || runs[1] != (pieceRun{Voff: 2 * tGiB}) {
		t.Fatalf("spanned: %v %q %+v", err, kind, runs)
	}
	if runs[1].logical(4096) != 2*tGiB+4096 || runs[1].span(4096) < tGiB {
		t.Fatalf("spanned: place of a byte: %d", runs[1].logical(4096))
	}
	// Mirrored: both pieces are the whole volume.
	mi := &fakeLayout{kind: "mirror", pieces: []VolPiece{{Disk: 1, Start: 1 << 20, Length: 3 * tGiB}, {Disk: 2, Start: 5 << 20, Length: 3 * tGiB}}}
	runs, kind, err = mapVolume(mi.pieces, 3*tGiB, mi.p2l)
	if err != nil || kind != "mirrored" || runs[0] != (pieceRun{}) || runs[1] != (pieceRun{}) {
		t.Fatalf("mirror: %v %q %+v", err, kind, runs)
	}
	// Striped over two and over three disks, 64 KiB stripes.
	for _, n := range []int{2, 3} {
		st := &fakeLayout{kind: "stripe", unit: 64 << 10}
		for i := 0; i < n; i++ {
			st.pieces = append(st.pieces, VolPiece{Disk: i + 1, Start: 1 << 20, Length: 2 * tGiB})
		}
		runs, kind, err = mapVolume(st.pieces, int64(n)*2*tGiB, st.p2l)
		if err != nil || kind != "striped" {
			t.Fatalf("striped over %d: %v %q", n, err, kind)
		}
		for i, r := range runs {
			if r.Unit != 64<<10 || r.Step != int64(n)*(64<<10) || r.Voff != int64(i)*(64<<10) {
				t.Fatalf("striped over %d, piece %d: %+v", n, i, r)
			}
			// Every byte of a few stripes, against the layout itself.
			for d := int64(0); d < 5*(64<<10); d += 4096 {
				want, _ := st.p2l(st.pieces[i].Disk, st.pieces[i].Start+d)
				if r.logical(d) != want {
					t.Fatalf("striped over %d, piece %d, byte %d: %d, the layout says %d", n, i, d, r.logical(d), want)
				}
			}
			if r.span(4096) != (64<<10)-4096 {
				t.Fatalf("a read must end at the stripe's end: %d", r.span(4096))
			}
		}
		if st.asked > 4000 {
			t.Fatalf("Windows is asked %d times for one volume", st.asked)
		}
	}
	// RAID-5: parity belongs to no place in the volume. Never mapped.
	r5 := &fakeLayout{kind: "raid5", unit: 64 << 10, pieces: []VolPiece{{Disk: 1, Start: 1 << 20, Length: tGiB}, {Disk: 2, Start: 1 << 20, Length: tGiB}, {Disk: 3, Start: 1 << 20, Length: tGiB}}}
	if _, _, err = mapVolume(r5.pieces, 2*tGiB, r5.p2l); err == nil {
		t.Fatal("a RAID-5 volume was taken for one that can be read from a shadow copy")
	}
	// Windows does not answer (an old version, a layout it does not explain).
	if _, _, err = mapVolume(sp.pieces, 5*tGiB, func(int, int64) (int64, error) { return 0, errNoPlace }); err == nil || !strings.Contains(err.Error(), "does not say") {
		t.Fatalf("no answer: %v", err)
	}
	// An answer outside the volume.
	if _, _, err = mapVolume(sp.pieces, tGiB, sp.p2l); err == nil {
		t.Fatal("a place beyond the end of the volume was accepted")
	}
	// A stripe size that changes in the middle of a piece (no real layout): refused.
	odd := func(disk int, off int64) (int64, error) {
		d := off - (1 << 20)
		if d >= tGiB {
			return d + 4096, nil
		}
		return d, nil
	}
	if _, _, err = mapVolume([]VolPiece{{Disk: 1, Start: 1 << 20, Length: 2 * tGiB}}, 4*tGiB, odd); err == nil {
		t.Fatal("a piece that is not one rule from start to end was accepted")
	}
}

func TestClipPiece(t *testing.T) {
	if got := clipPiece(pieceRun{Voff: tGiB}, 2*tGiB, 3*tGiB-4096); got != 2*tGiB-4096 {
		t.Fatalf("a straight piece past the shadow copy's end: %d", got)
	}
	if got := clipPiece(pieceRun{}, tGiB, 2*tGiB); got != tGiB {
		t.Fatalf("a piece that fits: %d", got)
	}
	st := pieceRun{Voff: 64 << 10, Unit: 64 << 10, Step: 128 << 10}
	got := clipPiece(st, tGiB, 2*tGiB-(64<<10))
	if got <= 0 || got > tGiB || st.logical(got-512)+512 > 2*tGiB-(64<<10) {
		t.Fatalf("a striped piece past the shadow copy's end: %d", got)
	}
	if got := clipPiece(pieceRun{Voff: 3 * tGiB}, tGiB, 2*tGiB); got != 0 {
		t.Fatalf("a piece wholly past the end: %d", got)
	}
}

// The check of a piece looks only where a shadow copy keeps the data: on
// release 76 it looked all over each piece, and a volume that was mostly
// free was refused (lab: 28 of 48 places differed on a volume 82% free).
func TestCheckPlaces(t *testing.T) {
	const blk = 4096
	in := func(d int64, es []transfer.Extent) bool {
		for _, e := range es {
			if d < e.Offset+e.Length && d+blk > e.Offset {
				return true
			}
		}
		return false
	}
	// Nothing known about the volume: the first blocks and the whole piece.
	all := checkPlaces(pieceRun{}, 1<<30, blk, nil)
	if len(all) != 48 || all[0] != 0 || all[15] != 15*blk || all[47] < 900<<20 {
		t.Fatalf("no skip: %d places, %v", len(all), all)
	}
	// 82% free in two runs, a page file, and a range that is not a whole
	// number of blocks: no place touches any of them.
	skip := []transfer.Extent{
		{Offset: 64 << 20, Length: 400 << 20},
		{Offset: 500<<20 + 512, Length: 1 << 20},
		{Offset: 560 << 20, Length: 464 << 20},
	}
	got := checkPlaces(pieceRun{}, 1<<30, blk, skip)
	if len(got) != 48 {
		t.Fatalf("%d places: %v", len(got), got)
	}
	last := int64(-1)
	for i, d := range got {
		if d%blk != 0 || d+blk > 1<<30 || in(d, skip) {
			t.Errorf("place %d at %d is not a whole block in use", i, d)
		}
		if i >= 16 && d <= last {
			t.Errorf("place %d at %d does not follow %d", i, d, last)
		}
		last = d
	}
	if got[0] != 0 || got[47] < 501<<20 {
		t.Errorf("not spread over what is in use: first %d, last %d", got[0], got[47])
	}
	// The first block free: the boot sector is not there, the first block in use is.
	if got := checkPlaces(pieceRun{}, 1<<20, blk, []transfer.Extent{{Offset: 0, Length: 8192}}); len(got) == 0 || got[0] != 8192 {
		t.Errorf("first block free: %v", got)
	}
	// A few blocks in use: each once. Nothing in use: nothing to compare.
	if got := checkPlaces(pieceRun{}, 1<<20, blk, []transfer.Extent{{Offset: 3 * blk, Length: 1<<20 - 3*blk}}); len(got) != 3 {
		t.Errorf("three blocks in use: %v", got)
	}
	if got := checkPlaces(pieceRun{}, 1<<20, blk, []transfer.Extent{{Offset: 0, Length: 2 << 20}}); len(got) != 0 {
		t.Errorf("all free: %v", got)
	}
	// A striped piece with stripes shorter than a block has no place at all;
	// with 64 KiB stripes every place lies inside one stripe.
	if got := checkPlaces(pieceRun{Unit: 2048, Step: 4096}, 1<<20, blk, nil); len(got) != 0 {
		t.Errorf("short stripes: %v", got)
	}
	if got := checkPlaces(pieceRun{Unit: 65536, Step: 131072}, 1<<24, blk, nil); len(got) != 48 {
		t.Errorf("striped: %d places", len(got))
	}
}

// The first place that differs is named by where it was read on both sides
// and whether each held anything, never by its content.
func TestFirstDifference(t *testing.T) {
	a, b := make([]byte, 4096), make([]byte, 4096)
	a[7], a[100] = 0x41, 0x42
	got := firstDifference(1, 1048576+8192, 8192, a, b)
	for _, want := range []string{"byte 1056768 of PhysicalDrive1 holds data", "byte 8192 of the shadow copy holds all zeros", "part at byte 7 of the 4096 read"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in %q", want, got)
		}
	}
	if strings.Contains(got, "41") && strings.Contains(got, "42") {
		t.Errorf("content shown: %q", got)
	}
}

// What a list of ranges leaves out of a piece, and how a piece's place in
// its volume is said.
func TestInvertExtentsAndRunText(t *testing.T) {
	got := invertExtents([]transfer.Extent{{Offset: 0, Length: 10}, {Offset: 20, Length: 5}, {Offset: 90, Length: 50}}, 100)
	want := []transfer.Extent{{Offset: 10, Length: 10}, {Offset: 25, Length: 65}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if all := invertExtents(nil, 7); len(all) != 1 || all[0] != (transfer.Extent{Offset: 0, Length: 7}) {
		t.Fatalf("nothing left out: %v", all)
	}
	if s := (pieceRun{Voff: 4096}).text(); s != "one straight run of the volume from its byte 4096" {
		t.Fatal(s)
	}
	if s := (pieceRun{Voff: 65536, Unit: 65536, Step: 131072}).text(); !strings.Contains(s, "stripes of 65536 bytes, one in every 131072") {
		t.Fatal(s)
	}
	thin := pieceCheckLine("S:", 2, "PhysicalDrive3", 2<<30, 1048576, 1, 0, 0, 0, nil)
	if !strings.Contains(thin, "1 of 1 places") || !strings.Contains(thin, "few places to compare") {
		t.Fatal(thin)
	}
	if full := pieceCheckLine("S:", 1, "PhysicalDrive1", 2<<30, 1048576, 48, 0, 0, 0, nil); strings.Contains(full, "few places") {
		t.Fatal(full)
	}
}
