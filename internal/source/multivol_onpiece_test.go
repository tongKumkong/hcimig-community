package source

import (
	"math/rand"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// onPiece against logical: a sector of the piece is in the result exactly
// when the place it has in the volume is in one of the volume's ranges.
func TestOnPieceAgreesWithLogical(t *testing.T) {
	const sector = 512
	rng := rand.New(rand.NewSource(7))
	runs := []pieceRun{
		{},                  // a mirror half, or the first piece of a spanned volume
		{Voff: 40 * sector}, // a later piece of a spanned volume
		{Voff: 0, Unit: 8 * sector, Step: 16 * sector},           // stripe column 1 of 2
		{Voff: 8 * sector, Unit: 8 * sector, Step: 16 * sector},  // column 2 of 2
		{Voff: 16 * sector, Unit: 8 * sector, Step: 24 * sector}, // column 3 of 3
	}
	for ri, r := range runs {
		for round := 0; round < 200; round++ {
			length := int64(rng.Intn(60)+4) * sector
			start := int64(rng.Intn(9)) * 1024 * 1024
			// Sorted ranges of the volume, cluster-sized pieces of it.
			var vol []transfer.Extent
			at := int64(0)
			for i := 0; i < rng.Intn(6); i++ {
				at += int64(rng.Intn(20)) * sector
				n := int64(rng.Intn(30)+1) * sector
				vol = append(vol, transfer.Extent{Offset: at, Length: n})
				at += n + sector
			}
			inVol := func(v int64) bool {
				for _, e := range vol {
					if v >= e.Offset && v < e.Offset+e.Length {
						return true
					}
				}
				return false
			}
			got := onPiece(vol, r, start, length)
			prev := int64(-1)
			for _, e := range got {
				if e.Length <= 0 || e.Offset <= prev || e.Offset < start || e.Offset+e.Length > start+length {
					t.Fatalf("run %d: range %+v out of order or outside the piece (start %d, length %d): %+v", ri, e, start, length, got)
				}
				prev = e.Offset + e.Length // touching ranges are joined, so the next starts later
			}
			inGot := func(d int64) bool {
				for _, e := range got {
					if start+d >= e.Offset && start+d < e.Offset+e.Length {
						return true
					}
				}
				return false
			}
			for d := int64(0); d < length; d += sector {
				if want := inVol(r.logical(d)); inGot(d) != want {
					t.Fatalf("run %d %+v: sector at byte %d of the piece (byte %d of the volume): in the result %v, in the volume's ranges %v\nvolume %+v\nresult %+v", ri, r, d, r.logical(d), inGot(d), want, vol, got)
				}
			}
		}
	}
}

// One free range over a whole striped volume is one range of each piece.
func TestOnPieceStripedIsOneRange(t *testing.T) {
	const unit = 64 << 10
	vol := []transfer.Extent{{Offset: 0, Length: 4 << 30}}
	for col := int64(0); col < 2; col++ {
		r := pieceRun{Voff: col * unit, Unit: unit, Step: 2 * unit}
		got := onPiece(vol, r, 1<<20, 2<<30)
		if len(got) != 1 || got[0].Offset != 1<<20 || got[0].Length != 2<<30 {
			t.Fatalf("column %d: %+v", col, got)
		}
	}
	// A mirrored volume: the same range on both halves.
	for i := 0; i < 2; i++ {
		got := onPiece([]transfer.Extent{{Offset: 4096, Length: 8192}}, pieceRun{}, 1<<20, 3<<30)
		if len(got) != 1 || got[0].Offset != 1<<20+4096 || got[0].Length != 8192 {
			t.Fatalf("mirror half %d: %+v", i, got)
		}
	}
	// A spanned volume: a range across the seam is cut at it.
	first := onPiece([]transfer.Extent{{Offset: 1000 * 512, Length: 100 * 512}}, pieceRun{}, 0, 1024*512)
	second := onPiece([]transfer.Extent{{Offset: 1000 * 512, Length: 100 * 512}}, pieceRun{Voff: 1024 * 512}, 7<<20, 1<<30)
	if len(first) != 1 || first[0].Length != 24*512 || len(second) != 1 || second[0].Offset != 7<<20 || second[0].Length != 76*512 {
		t.Fatalf("across the seam: %+v and %+v", first, second)
	}
}

func TestPieceCheckLine(t *testing.T) {
	for _, c := range []struct {
		same, differ, empty, unread int
		err                         error
		want, not                   string
	}{
		{same: 30, differ: 1, want: "M: piece 1 on PhysicalDrive1 (3.0 GiB from byte 1048576): 30 of 31 places hold the same data", not: "could not"},
		{same: 30, unread: 2, err: errTest("Incorrect function."), want: "; 2 more could not be read (Incorrect function.)"},
		{unread: 48, err: errTest("reading byte 1048576 of PhysicalDrive1: The parameter is incorrect."), want: "Windows' answer alone. The data on the disk and in the shadow copy could not be compared: none of 48 places could be read (reading byte 1048576 of PhysicalDrive1: The parameter is incorrect.)", not: "hold the same"},
		{empty: 48, want: "The 48 places looked at are empty on the disk and in the shadow copy", not: "hold the same"},
	} {
		got := pieceCheckLine("M:", 1, "PhysicalDrive1", 3<<30, 1048576, c.same, c.differ, c.empty, c.unread, c.err)
		if !strings.Contains(got, c.want) || (c.not != "" && strings.Contains(got, c.not)) || strings.Contains(got, "M::") {
			t.Errorf("%+v:\n%s", c, got)
		}
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }
