package vhdx

import (
	"encoding/binary"
	"os"
	"testing"
)

// patchRegion rewrites the offset and length of one region (BAT or
// metadata) in both region tables of the fixture dyn1m.vhdx, with valid
// checksums, so only the numbers are wrong.
func patchRegion(t *testing.T, guid string, off uint64, ln uint32) string {
	t.Helper()
	p := fixture(t, t.TempDir(), "dyn1m.vhdx")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	patched := 0
	for _, at := range []int{rt1Off, rt2Off} {
		rt := b[at : at+rtSize]
		n := int(binary.LittleEndian.Uint32(rt[8:]))
		for i := 0; i < n; i++ {
			e := rt[16+32*i:]
			if guidString(e[0:16]) == guid {
				binary.LittleEndian.PutUint64(e[16:], off)
				binary.LittleEndian.PutUint32(e[24:], ln)
				patched++
			}
		}
		putChecksum(rt, 4)
	}
	if patched != 2 {
		t.Fatalf("patched %d entries", patched)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// regionOf reads the offset and length the fixture gives a region.
func regionOf(t *testing.T, guid string) (uint64, uint32) {
	t.Helper()
	b, err := os.ReadFile(fixture(t, t.TempDir(), "dyn1m.vhdx"))
	if err != nil {
		t.Fatal(err)
	}
	rt := b[rt1Off : rt1Off+rtSize]
	for i := 0; i < int(binary.LittleEndian.Uint32(rt[8:])); i++ {
		e := rt[16+32*i:]
		if guidString(e[0:16]) == guid {
			return binary.LittleEndian.Uint64(e[16:]), binary.LittleEndian.Uint32(e[24:])
		}
	}
	t.Fatalf("no region %s", guid)
	return 0, 0
}

// A region table with valid checksums but impossible numbers (a metadata
// region shorter than its table header, an offset past the end of the
// file or with the top bit set) makes Open return an error; it never
// panics, since a panic ends the Hyper-V reader without removing its
// checkpoint.
func TestRegionTableNumbersAreChecked(t *testing.T) {
	mdOff, mdLen := regionOf(t, guidMetadata)
	batOff, batLen := regionOf(t, guidBAT)
	cases := []struct {
		name string
		guid string
		off  uint64
		ln   uint32
	}{
		{"metadata of 1 byte", guidMetadata, mdOff, 1},
		{"metadata of 7 bytes", guidMetadata, mdOff, 7},
		{"metadata of 8 bytes", guidMetadata, mdOff, 8},
		{"metadata of 11 bytes", guidMetadata, mdOff, 11},
		{"metadata of 31 bytes", guidMetadata, mdOff, 31},
		{"metadata offset with the top bit set", guidMetadata, 1 << 63, mdLen},
		{"metadata offset that wraps with its length", guidMetadata, 1<<63 - 8, mdLen},
		{"BAT offset with the top bit set", guidBAT, 1 << 63, batLen},
		{"BAT offset that wraps with its length", guidBAT, 1<<63 - 8, batLen},
		{"BAT offset past the end of the file", guidBAT, 1 << 40, batLen},
	}
	for _, c := range cases {
		p := patchRegion(t, c.guid, c.off, c.ln)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: Open panicked: %v", c.name, r)
				}
			}()
			d, err := Open(p)
			if err == nil {
				d.Close()
				t.Errorf("%s: opened", c.name)
			}
		}()
	}
	// The fixture's own numbers still open.
	d, err := Open(patchRegion(t, guidMetadata, mdOff, mdLen))
	if err != nil {
		t.Fatalf("the fixture as it is: %v", err)
	}
	d.Close()
	_ = batOff
}
