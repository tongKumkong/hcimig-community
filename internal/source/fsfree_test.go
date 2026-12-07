package source

import (
	"errors"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// fakeBitmap serves a bitmap in pieces of chunk bytes, the start rounded
// down to a byte as NTFS does; failAt >= 0: the call from that cluster on
// fails.
type fakeBitmap struct {
	cs, total int64
	used      []bool
	chunk     int64
	failAt    int64
	geoErr    error
	calls     int
}

func (f *fakeBitmap) Geometry() (int64, int64, error) { return f.cs, f.total, f.geoErr }
func (f *fakeBitmap) Bitmap(from int64) (int64, int64, []byte, error) {
	f.calls++
	if f.failAt >= 0 && from >= f.failAt {
		return 0, 0, nil, errors.New("the device is not ready")
	}
	start := from &^ 7
	n := f.chunk * 8
	if start+n > f.total {
		n = f.total - start
	}
	bits := make([]byte, (n+7)/8)
	for c := start; c < start+n; c++ {
		if f.used[c] {
			bits[(c-start)/8] |= 1 << uint((c-start)%8)
		}
	}
	// Bits past the last cluster are set, as NTFS leaves them.
	for c := start + n; c < start+int64(len(bits))*8; c++ {
		bits[(c-start)/8] |= 1 << uint((c-start)%8)
	}
	return start, n, bits, nil
}

// slowFree: the free byte ranges, one cluster at a time (the reference).
func slowFree(used []bool, cs, base, limit int64) []transfer.Extent {
	var out []transfer.Extent
	for c := int64(0); c < int64(len(used)); c++ {
		if used[c] {
			continue
		}
		a, b := c*cs, (c+1)*cs
		if b > limit {
			b = limit
		}
		if a >= b {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Offset+out[n-1].Length == base+a {
			out[n-1].Length += b - a
		} else {
			out = append(out, transfer.Extent{Offset: base + a, Length: b - a})
		}
	}
	return out
}

func TestVolumeBitmapToFreeAreas(t *testing.T) {
	const cs = 4096
	for seed := int64(1); seed <= 40; seed++ {
		r := rand.New(rand.NewSource(seed))
		total := 1 + r.Int63n(5000) // not a multiple of 8: a last partial byte
		used := make([]bool, total)
		// Runs of used and free clusters of any length, at any place.
		for c := int64(0); c < total; {
			n := 1 + r.Int63n(int64([]int{2, 9, 300}[r.Intn(3)]))
			u := r.Intn(2) == 0
			for k := int64(0); k < n && c < total; k++ {
				used[c] = u
				c++
			}
		}
		used[0] = true                     // the boot sector
		base := 1<<20 + 512*r.Int63n(4096) // the volume starts anywhere on the disk
		limit := total*cs + 512            // the backup boot sector after the last cluster
		if seed%5 == 0 {
			limit = total*cs - 3000 // read less of the volume than the bitmap covers
		}
		fb := &fakeBitmap{cs: cs, total: total, used: used, chunk: 1 + r.Int63n(40), failAt: -1}
		vf, err := readVolumeFree(fb, base, limit)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		want := slowFree(used, cs, base, limit)
		if !reflect.DeepEqual(vf.Free, want) {
			t.Fatalf("seed %d (total %d, chunk %d): got %v\nwant %v", seed, total, fb.chunk, vf.Free, want)
		}
		var nfree, bytes int64
		for _, u := range used {
			if !u {
				nfree++
			}
		}
		for _, x := range want {
			bytes += x.Length
		}
		if vf.FreeClusters != nfree || vf.FreeBytes != bytes || vf.UsedBytes() != (total-nfree)*cs {
			t.Fatalf("seed %d: free %d (want %d), bytes %d (want %d)", seed, vf.FreeClusters, nfree, vf.FreeBytes, bytes)
		}
	}
}

func TestVolumeBitmapFailsWhole(t *testing.T) {
	used := make([]bool, 4000)
	used[0] = true
	// An error half-way: no partial list.
	fb := &fakeBitmap{cs: 4096, total: 4000, used: used, chunk: 16, failAt: 2000}
	if vf, err := readVolumeFree(fb, 0, 4000*4096); err == nil || vf != nil {
		t.Fatalf("want an error and nothing, got %v, %v", vf, err)
	}
	// Not NTFS (the geometry cannot be had), or a geometry that does not fit.
	for _, fb := range []*fakeBitmap{
		{cs: 4096, total: 4000, used: used, chunk: 16, failAt: -1, geoErr: errors.New("not supported")},
		{cs: 3000, total: 4000, used: used, chunk: 16, failAt: -1},
		{cs: 4096, total: 9000, used: make([]bool, 9000), chunk: 16, failAt: -1},
	} {
		if _, err := readVolumeFree(fb, 0, 4000*4096+512); err == nil {
			t.Fatalf("want an error for %+v", fb)
		}
	}
	line := freeLine("C:", "NTFS", 4000*4096, nil, errors.New("not supported"))
	if !strings.Contains(line, "read whole") || !strings.Contains(line, "not supported") {
		t.Fatal(line)
	}
}

func TestVolumeBitmapTooFragmented(t *testing.T) {
	old := freeMaxExtents
	freeMaxExtents = 50
	defer func() { freeMaxExtents = old }()
	const total = 4000
	used := make([]bool, total)
	for c := range used {
		used[c] = c%3 == 0 // one free run of 2 clusters in every 3
	}
	for c := 1000; c < 1100; c++ {
		used[c] = false // and one long run
	}
	vf, err := readVolumeFree(&fakeBitmap{cs: 4096, total: total, used: used, chunk: 64, failAt: -1}, 0, total*4096)
	if err != nil {
		t.Fatal(err)
	}
	if vf.MinRun <= 2 || len(vf.Free) != 1 || vf.Free[0].Length < 99*4096 {
		t.Fatalf("min run %d, %v", vf.MinRun, vf.Free)
	}
	if vf.FreeClusters <= 2000 {
		t.Fatalf("the free count must cover all free clusters: %d", vf.FreeClusters)
	}
	if line := freeLine("D:", "NTFS", total*4096, vf, nil); !strings.Contains(line, "fragmented") {
		t.Fatal(line)
	}
}

func TestFreeLine(t *testing.T) {
	vf := &volumeFree{ClusterSize: 4096, Clusters: (39<<30 + 700<<20) / 4096, FreeClusters: (31<<30 + 512<<20) / 4096, FreeBytes: 31<<30 + 512<<20, MinRun: 1}
	got := freeLine("C:", "NTFS", 39<<30+700<<20, vf, nil)
	want := "C: NTFS 39.7 GiB, 8.2 GiB in use; 31.5 GiB of free space is not read"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}
