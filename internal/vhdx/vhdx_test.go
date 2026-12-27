package vhdx

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/transfer"
)

// The fixtures in testdata/ were made by qemu-img from the image rawImage
// returns (testdata/make.sh). Every test compares every byte with it.

const rawSize = 20*mib + 64*kib

// dataRanges hold content; everything else of the raw image is zero.
var dataRanges = [][2]int64{{0, 1 * mib}, {4 * mib, 4*mib + 512*kib}, {9 * mib, 12 * mib}, {16 * mib, rawSize}}

var writeRaw = flag.String("write-raw", "", "write the raw source image of the fixtures to this file and exit (testdata/make.sh)")

// rawImage is deterministic: every sector carries its own offset and a
// pattern derived from it, so a block read from the wrong place shows up,
// yet the images compress well.
func rawImage() []byte {
	b := make([]byte, rawSize)
	for _, r := range dataRanges {
		for off := r[0]; off < r[1]; off += 512 {
			s := b[off : off+512]
			fillSector(s, off, 0x5a)
		}
	}
	return b
}

func fillSector(s []byte, off int64, seed byte) {
	sec := off / 512
	for i := range s {
		s[i] = byte(sec*31) + byte(i*7) + byte(sec>>8) + seed
	}
	binary.BigEndian.PutUint64(s[0:], uint64(off))
	s[8] = seed
}

func TestWriteRaw(t *testing.T) {
	if *writeRaw == "" {
		t.Skip("only for testdata/make.sh")
	}
	if err := os.WriteFile(*writeRaw, rawImage(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture unpacks testdata/<name>.gz into a temporary directory.
func fixture(t *testing.T, dir, name string) string {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name+".gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// compareAll reads the disk in pieces of varying size and alignment and
// compares every byte with want (zeros past the end of want).
func compareAll(t *testing.T, d *Disk, want []byte) {
	t.Helper()
	size := d.Size()
	if size < int64(len(want)) {
		t.Fatalf("virtual size %d smaller than the original %d", size, len(want))
	}
	exp := func(off int64, n int) []byte {
		e := make([]byte, n)
		if off < int64(len(want)) {
			copy(e, want[off:])
		}
		return e
	}
	steps := []int{1 << 20, 333333, 4096, 1 << 21, 777, 3 << 20}
	off, k := int64(0), 0
	for off < size {
		n := steps[k%len(steps)]
		k++
		if int64(n) > size-off {
			n = int(size - off)
		}
		got := make([]byte, n)
		m, err := d.ReadAt(got, off)
		if err != nil && !(err == io.EOF && off+int64(m) == size) {
			t.Fatalf("ReadAt(%d, %d): %v", off, n, err)
		}
		if m != n {
			t.Fatalf("ReadAt(%d, %d) read %d", off, n, m)
		}
		if e := exp(off, n); !bytes.Equal(got, e) {
			i := 0
			for got[i] == e[i] {
				i++
			}
			t.Fatalf("content differs at %d (read at %d+%d): got %#x want %#x", off+int64(i), off, n, got[i], e[i])
		}
		off += int64(n)
	}
}

// checkAlloc: every non-zero sector of want lies inside an extent, and the
// given ranges (holes) are outside all extents.
func checkAlloc(t *testing.T, d *Disk, want []byte, holes [][2]int64) {
	t.Helper()
	ext, ok := d.Allocated()
	if !ok {
		t.Fatal("no allocation information")
	}
	for i := 1; i < len(ext); i++ {
		if ext[i].Offset <= ext[i-1].Offset+ext[i-1].Length {
			t.Fatalf("extents not sorted and merged: %v", ext)
		}
	}
	in := func(off int64) bool {
		for _, e := range ext {
			if off >= e.Offset && off < e.Offset+e.Length {
				return true
			}
		}
		return false
	}
	for off := int64(0); off < int64(len(want)); off += 512 {
		if !isZero(want[off:off+512]) && !in(off) {
			t.Fatalf("data at %d is outside the allocated extents %v", off, ext)
		}
	}
	for _, h := range holes {
		for _, e := range ext {
			if e.Offset < h[1] && h[0] < e.Offset+e.Length {
				t.Fatalf("hole [%d,%d) reported allocated: %v", h[0], h[1], ext)
			}
		}
	}
}

func isZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func TestQemuFixtures(t *testing.T) {
	raw := rawImage()
	dir := t.TempDir()
	cases := []struct {
		file, format, kind string
		bs                 int64
		holes              [][2]int64
	}{
		{"dyn.vhdx", "vhdx", "dynamic", 0, nil},
		{"dyn1m.vhdx", "vhdx", "dynamic", 1 * mib, [][2]int64{{1 * mib, 4 * mib}, {5 * mib, 9 * mib}, {12 * mib, 16 * mib}}},
		{"fixed.vhdx", "vhdx", "fixed", 0, nil},
		{"dyn.vhd", "vhd", "dynamic", 2 * mib, [][2]int64{{2 * mib, 4 * mib}, {6 * mib, 8 * mib}, {12 * mib, 16 * mib}}},
		{"fixed.vhd", "vhd", "fixed", 0, nil},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			p := fixture(t, dir, c.file)
			d, err := Open(p)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if d.Format() != c.format || d.Kind() != c.kind {
				t.Fatalf("format %s kind %s, want %s %s", d.Format(), d.Kind(), c.format, c.kind)
			}
			if c.bs != 0 && d.BlockSize() != c.bs {
				t.Fatalf("block size %d, want %d", d.BlockSize(), c.bs)
			}
			if d.LogicalSectorSize() != 512 {
				t.Fatalf("logical sector size %d", d.LogicalSectorSize())
			}
			// qemu-img keeps the exact size (force_size=on for VHD).
			if d.Size() != rawSize {
				t.Fatalf("virtual size %d, want %d", d.Size(), rawSize)
			}
			if ch := d.Chain(); len(ch) != 1 || ch[0] != p {
				t.Fatalf("chain %v", ch)
			}
			compareAll(t, d, raw)
			checkAlloc(t, d, raw, c.holes)
			t.Logf("%s: %s %s, block %d, allocated %v", c.file, d.Format(), d.Kind(), d.BlockSize(), summary(d))
		})
	}
}

func summary(d *Disk) string {
	ext, _ := d.Allocated()
	var n int64
	for _, e := range ext {
		n += e.Length
	}
	return fmt.Sprintf("%d extents, %d of %d bytes", len(ext), n, d.Size())
}

func TestEndOfDiskAndOffsets(t *testing.T) {
	d, err := Open(fixture(t, t.TempDir(), "dyn1m.vhdx"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	raw := rawImage()
	b := make([]byte, 8192)
	n, err := d.ReadAt(b, rawSize-4096)
	if n != 4096 || err != io.EOF || !bytes.Equal(b[:4096], raw[rawSize-4096:]) {
		t.Fatalf("read across the end: n=%d err=%v", n, err)
	}
	if n, err := d.ReadAt(b, rawSize); n != 0 || err != io.EOF {
		t.Fatalf("read at the end: n=%d err=%v", n, err)
	}
	if _, err := d.ReadAt(b, -1); err == nil {
		t.Fatal("negative offset accepted")
	}
	// Unaligned read across a block boundary (1 MiB blocks).
	b = make([]byte, 1000)
	if _, err := d.ReadAt(b, 1*mib-333); err != nil || !bytes.Equal(b, raw[1*mib-333:1*mib+667]) {
		t.Fatalf("unaligned read across a block: %v", err)
	}
}

// activeHeader returns the offset and bytes of the current VHDX header.
func activeHeader(t *testing.T, b []byte) (cur, other int64) {
	h1, e1 := parseHeader(b[hdr1Off : hdr1Off+hdrSize])
	h2, e2 := parseHeader(b[hdr2Off : hdr2Off+hdrSize])
	if e1 != nil || e2 != nil {
		t.Fatalf("fixture headers: %v %v", e1, e2)
	}
	if h1.seq > h2.seq {
		return hdr1Off, hdr2Off
	}
	return hdr2Off, hdr1Off
}

func putChecksum(b []byte, at int) {
	binary.LittleEndian.PutUint32(b[at:], 0)
	binary.LittleEndian.PutUint32(b[at:], crc32c(b))
}

func TestCorruptHeaderFallsBack(t *testing.T) {
	dir := t.TempDir()
	p := fixture(t, dir, "dyn1m.vhdx")
	b, _ := os.ReadFile(p)
	cur, _ := activeHeader(t, b)
	b[cur+200] ^= 0xff // breaks its checksum
	os.WriteFile(p, b, 0o600)
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	compareAll(t, d, rawImage())
	// Both broken: refused.
	_, other := activeHeader2(b)
	b[other+200] ^= 0xff
	os.WriteFile(p, b, 0o600)
	if _, err := Open(p); err == nil || !strings.Contains(err.Error(), "no valid VHDX header") {
		t.Fatalf("two broken headers: %v", err)
	}
}

func activeHeader2(b []byte) (int64, int64) {
	if _, err := parseHeader(b[hdr1Off : hdr1Off+hdrSize]); err != nil {
		return hdr1Off, hdr2Off
	}
	return hdr2Off, hdr1Off
}

func TestLogNotEmptyIsRefused(t *testing.T) {
	p := fixture(t, t.TempDir(), "dyn1m.vhdx")
	b, _ := os.ReadFile(p)
	cur, other := activeHeader(t, b)
	h := append([]byte(nil), b[cur:cur+hdrSize]...)
	seq := binary.LittleEndian.Uint64(h[8:])
	binary.LittleEndian.PutUint64(h[8:], seq+1)
	copy(h[48:64], guidBytes("11111111-2222-3333-4444-555555555555"))
	putChecksum(h, 4)
	copy(b[other:], h)
	os.WriteFile(p, b, 0o600)
	_, err := Open(p)
	if !errors.Is(err, ErrLogNotEmpty) || !strings.Contains(err.Error(), "unreplayed log") {
		t.Fatalf("log GUID set: %v", err)
	}
}

func TestNotAVirtualDisk(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.vhdx")
	os.WriteFile(p, make([]byte, 4096), 0o600)
	if _, err := Open(p); err == nil {
		t.Fatal("zeros accepted as a virtual disk")
	}
}

// ---------------------------------------------------------------------------
// Differencing VHDX: the chain qemu-made parent <- child <- grandchild,
// the children written by writeDiffVHDX below. This path is only
// self-consistent: no third-party tool that writes differencing VHDX files
// was available.

type wblock struct {
	state   uint64
	data    []byte // block content (FULLY / PARTIALLY present)
	present func(sector int64) bool
}

func diffChain(t *testing.T) (dir string, want []byte, parent, child, grand string) {
	dir = t.TempDir()
	parent = fixture(t, dir, "dyn1m.vhdx")
	pb, _ := os.ReadFile(parent)
	cur, _ := activeHeader(t, pb)
	pid := guidString(pb[cur+32 : cur+48])
	want = rawImage()
	const bs = 2 * mib
	pat := func(blk int64, seed byte) []byte {
		b := make([]byte, bs)
		for o := int64(0); o < bs; o += 512 {
			fillSector(b[o:o+512], blk*bs+o, seed)
		}
		return b
	}
	apply := func(blk int64, w wblock) {
		base := blk * bs
		for s := int64(0); s < bs/512; s++ {
			o := base + s*512
			if o >= rawSize {
				break
			}
			switch {
			case w.state == pbZero || w.state == pbUnmapped:
				copy(want[o:o+512], make([]byte, 512))
			case w.state == pbFullyPresent || (w.state == pbPartiallyPresent && w.present(s)):
				copy(want[o:o+512], w.data[s*512:])
			}
		}
	}
	blocks := map[int64]wblock{
		0:  {state: pbFullyPresent, data: pat(0, 1)},
		2:  {state: pbPartiallyPresent, data: pat(2, 2), present: func(s int64) bool { return s < 10 || (s >= 100 && s < 300) }},
		4:  {state: pbZero},
		5:  {state: pbUnmapped},
		8:  {state: pbNotPresent},
		9:  {state: pbPartiallyPresent, data: pat(9, 3), present: func(s int64) bool { return s%2 == 1 }},
		10: {state: pbFullyPresent, data: pat(10, 4)}, // the last block, partly beyond the end
	}
	for _, k := range []int64{0, 2, 4, 5, 8, 9, 10} {
		apply(k, blocks[k])
	}
	child = filepath.Join(dir, "child.avhdx")
	cid := writeDiffVHDX(t, child, rawSize, bs, map[string]string{"parent_linkage": "{" + strings.ToLower(pid) + "}", "relative_path": `.\dyn1m.vhdx`}, blocks)
	// Grandchild: 1 MiB blocks, one partially present block and one full.
	g := map[int64]wblock{
		3:  {state: pbPartiallyPresent, data: pat2(3, mib, 9), present: func(s int64) bool { return s >= 1000 }},
		17: {state: pbFullyPresent, data: pat2(17, mib, 8)},
	}
	for k, w := range g {
		for s := int64(0); s < mib/512; s++ {
			o := k*mib + s*512
			if w.state == pbFullyPresent || w.present(s) {
				copy(want[o:o+512], w.data[s*512:])
			}
		}
	}
	grand = filepath.Join(dir, "grand.avhdx")
	writeDiffVHDX(t, grand, rawSize, mib, map[string]string{"parent_linkage": "{" + cid + "}", "relative_path": `child.avhdx`, "absolute_win32_path": `C:\nowhere\child.avhdx`}, g)
	return
}

// A block that the guest gave back (TRIM) after a checkpoint reads as zeros,
// not as what the file below still holds from before.
func TestGivenBackBlocksOfAChainReadAsZeros(t *testing.T) {
	dir := t.TempDir()
	parent := fixture(t, dir, "dyn1m.vhdx")
	pb, _ := os.ReadFile(parent)
	cur, _ := activeHeader(t, pb)
	want := rawImage()
	const bs = 2 * mib
	blocks := map[int64]wblock{}
	states := []uint64{pbUnmapped, pbUndefined, pbUnmappedDraft}
	for _, state := range states {
		for b := int64(0); b < rawSize/bs; b++ {
			if held := want[b*bs : (b+1)*bs]; !isZero(held) {
				blocks[b] = wblock{state: state}
				zero(held)
				break
			}
		}
	}
	if len(blocks) != len(states) {
		t.Fatal("the file below holds too little")
	}
	child := filepath.Join(dir, "child.avhdx")
	writeDiffVHDX(t, child, rawSize, bs, map[string]string{"parent_linkage": "{" + guidString(pb[cur+32:cur+48]) + "}", "relative_path": `.\dyn1m.vhdx`}, blocks)
	d, err := Open(child)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	compareAll(t, d, want)
}

func pat2(blk, bs int64, seed byte) []byte {
	b := make([]byte, bs)
	for o := int64(0); o < bs; o += 512 {
		fillSector(b[o:o+512], blk*bs+o, seed)
	}
	return b
}

func TestDifferencingChain(t *testing.T) {
	_, want, parent, child, grand := diffChain(t)
	d, err := Open(grand)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Kind() != "differencing" || d.Format() != "vhdx" || d.BlockSize() != mib {
		t.Fatalf("kind %s format %s block %d", d.Kind(), d.Format(), d.BlockSize())
	}
	if ch := d.Chain(); len(ch) != 3 || ch[0] != grand || ch[1] != child || ch[2] != parent {
		t.Fatalf("chain %v", ch)
	}
	compareAll(t, d, want)
	checkAlloc(t, d, want, [][2]int64{{12 * mib, 16 * mib}})

	// Reading the middle file alone gives the middle state.
	c, err := Open(child)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n := len(c.Chain()); n != 2 {
		t.Fatalf("child chain %d", n)
	}

	// Concurrent readers see the same bytes.
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			x := uint64(g*7919 + 1)
			for i := 0; i < 200; i++ {
				x ^= x << 13
				x ^= x >> 7
				x ^= x << 17
				off := int64(x % uint64(rawSize))
				n := int(x>>40)%(3*mib) + 1
				if off+int64(n) > rawSize {
					n = int(rawSize - off)
				}
				b := make([]byte, n)
				if _, err := d.ReadAt(b, off); err != nil && err != io.EOF {
					errs <- err
					return
				}
				if !bytes.Equal(b, want[off:off+int64(n)]) {
					errs <- fmt.Errorf("concurrent read at %d+%d differs", off, n)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// Hyper-V merges a file of an open chain into the one below, cuts it and
// deletes it: a read of what it held fails, it never gives zeros, and the disk
// says which file it was.
func TestAFileThatIsMergedAwayUnderTheReader(t *testing.T) {
	_, want, _, child, grand := diffChain(t)
	d, err := Open(grand)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	compareAll(t, d, want)
	if f := d.MergedAway(); f != "" {
		t.Fatalf("%s is whole", f)
	}
	p := make([]byte, 64<<10)
	for _, gone := range []func() error{func() error { return os.Truncate(child, 2*mib) }, func() error { return os.Remove(child) }} {
		if err := gone(); err != nil {
			t.Fatal(err)
		}
		if f := d.MergedAway(); f != child {
			t.Fatalf("%q, want %s", f, child)
		}
		if n, err := d.ReadAt(p, 0); err == nil { // block 0 is in the child
			t.Fatalf("read %d bytes of a file that is not there any more", n)
		}
		if _, err := d.ReadAt(p, 17*mib); err != nil || !bytes.Equal(p, want[17*mib:17*mib+int64(len(p))]) { // in the file above it
			t.Fatalf("the other files are read as before: %v", err)
		}
	}
}

func TestParentMismatchAndMissing(t *testing.T) {
	dir := t.TempDir()
	fixture(t, dir, "dyn1m.vhdx")
	p := filepath.Join(dir, "bad.avhdx")
	writeDiffVHDX(t, p, rawSize, 2*mib, map[string]string{"parent_linkage": "{01234567-89AB-CDEF-0123-456789ABCDEF}", "relative_path": `.\dyn1m.vhdx`}, nil)
	if _, err := Open(p); !errors.Is(err, ErrParentMismatch) {
		t.Fatalf("wrong linkage: %v", err)
	}
	q := filepath.Join(dir, "orphan.avhdx")
	writeDiffVHDX(t, q, rawSize, 2*mib, map[string]string{"parent_linkage": "{01234567-89AB-CDEF-0123-456789ABCDEF}", "relative_path": `.\gone.vhdx`}, nil)
	if _, err := Open(q); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing parent: %v", err)
	}
	// A custom resolver decides where the parent is.
	r := filepath.Join(dir, "elsewhere.avhdx")
	pb, _ := os.ReadFile(filepath.Join(dir, "dyn1m.vhdx"))
	cur, _ := activeHeader(t, pb)
	writeDiffVHDX(t, r, rawSize, 2*mib, map[string]string{"parent_linkage": "{" + guidString(pb[cur+32:cur+48]) + "}", "absolute_win32_path": `D:\Hyper-V\dyn1m.vhdx`}, nil)
	var asked map[string]string
	d, err := OpenWith(r, Options{ParentPath: func(child string, loc map[string]string) []string {
		asked = loc
		return []string{filepath.Join(dir, "dyn1m.vhdx")}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if asked["absolute_win32_path"] != `D:\Hyper-V\dyn1m.vhdx` {
		t.Fatalf("locator given to the resolver: %v", asked)
	}
	compareAll(t, d, rawImage())
}

func TestDefaultParentPaths(t *testing.T) {
	got := DefaultParentPaths(filepath.Join("vm", "disk.avhdx"), map[string]string{"relative_path": `.\sub\base.vhdx`, "absolute_win32_path": `C:\VMs\base.vhdx`})
	if len(got) < 2 || got[0] != filepath.Join("vm", "sub", "base.vhdx") {
		t.Fatalf("%v", got)
	}
}

// guidBytes is the inverse of guidString.
func guidBytes(s string) []byte {
	var b [16]byte
	var d1 uint32
	var d2, d3 uint16
	var rest [8]byte
	fmt.Sscanf(strings.ReplaceAll(s[:18], "-", " "), "%08X %04X %04X", &d1, &d2, &d3)
	h := strings.ReplaceAll(s[19:], "-", "")
	for i := 0; i < 8; i++ {
		fmt.Sscanf(h[2*i:2*i+2], "%02X", &rest[i])
	}
	binary.LittleEndian.PutUint32(b[0:], d1)
	binary.LittleEndian.PutUint16(b[4:], d2)
	binary.LittleEndian.PutUint16(b[6:], d3)
	copy(b[8:], rest[:])
	return b[:]
}

var guidSeq uint32

func newGUID() string {
	guidSeq++
	return fmt.Sprintf("%08X-1234-4ABC-89DE-%012X", 0xC0DE0000+guidSeq, guidSeq*977)
}

// writeDiffVHDX writes the smallest differencing VHDX the reader needs:
// headers, region tables, metadata with a parent locator, a BAT with
// sector bitmap entries, payload blocks and sector bitmaps, following
// [MS-VHDX]. It returns the file's DataWriteGuid.
func writeDiffVHDX(t *testing.T, path string, vsize, bs int64, loc map[string]string, blocks map[int64]wblock) string {
	t.Helper()
	const lss = 512
	cr := (int64(1) << 23) * lss / bs
	dataBlocks := (vsize + bs - 1) / bs
	sbBlocks := (dataBlocks + cr - 1) / cr
	total := sbBlocks * (cr + 1)
	batLen := (total*8 + mib - 1) / mib * mib
	const mdOff, logOff, batOff = 1 * mib, 2 * mib, 3 * mib
	next := batOff + batLen
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteAt([]byte("vhdxfile"), 0)
	dw := newGUID()
	for i, off := range []int64{hdr1Off, hdr2Off} {
		h := make([]byte, hdrSize)
		copy(h, "head")
		binary.LittleEndian.PutUint64(h[8:], uint64(i+1))
		copy(h[16:], guidBytes(newGUID()))
		copy(h[32:], guidBytes(dw))
		binary.LittleEndian.PutUint16(h[66:], 1)
		binary.LittleEndian.PutUint32(h[68:], mib)
		binary.LittleEndian.PutUint64(h[72:], logOff)
		putChecksum(h, 4)
		f.WriteAt(h, off)
	}
	rt := make([]byte, rtSize)
	copy(rt, "regi")
	binary.LittleEndian.PutUint32(rt[8:], 2)
	for i, r := range []struct {
		g      string
		off, n int64
	}{{guidBAT, batOff, batLen}, {guidMetadata, mdOff, mib}} {
		e := rt[16+32*i:]
		copy(e, guidBytes(r.g))
		binary.LittleEndian.PutUint64(e[16:], uint64(r.off))
		binary.LittleEndian.PutUint32(e[24:], uint32(r.n))
		binary.LittleEndian.PutUint32(e[28:], 1)
	}
	putChecksum(rt, 4)
	f.WriteAt(rt, rt1Off)
	f.WriteAt(rt, rt2Off)

	// Metadata.
	md := make([]byte, mib)
	copy(md, "metadata")
	u16 := func(s string) []byte {
		var b []byte
		for _, r := range s {
			b = append(b, byte(r), byte(r>>8))
		}
		return b
	}
	lb := make([]byte, 20)
	copy(lb, guidBytes(guidVHDXLocator))
	binary.LittleEndian.PutUint16(lb[18:], uint16(len(loc)))
	var kv []byte
	hdrLen := 20 + 12*len(loc)
	ents := make([]byte, 12*len(loc))
	i := 0
	for k, v := range loc {
		kb, vb := u16(k), u16(v)
		e := ents[12*i:]
		binary.LittleEndian.PutUint32(e[0:], uint32(hdrLen+len(kv)))
		kv = append(kv, kb...)
		binary.LittleEndian.PutUint32(e[4:], uint32(hdrLen+len(kv)))
		kv = append(kv, vb...)
		binary.LittleEndian.PutUint16(e[8:], uint16(len(kb)))
		binary.LittleEndian.PutUint16(e[10:], uint16(len(vb)))
		i++
	}
	locator := append(append(lb, ents...), kv...)
	fp := make([]byte, 8)
	binary.LittleEndian.PutUint32(fp, uint32(bs))
	binary.LittleEndian.PutUint32(fp[4:], 2) // HasParent
	vs := make([]byte, 8)
	binary.LittleEndian.PutUint64(vs, uint64(vsize))
	ls := []byte{0, 2, 0, 0}
	ps := []byte{0, 2, 0, 0}
	items := []struct {
		g     string
		b     []byte
		flags uint32
	}{{guidFileParams, fp, 4}, {guidVirtSize, vs, 6}, {guidPage83, guidBytes(newGUID()), 6}, {guidLogicalSS, ls, 6}, {guidPhysicalSS, ps, 6}, {guidParentLoc, locator, 4}}
	binary.LittleEndian.PutUint16(md[10:], uint16(len(items)))
	at := 64 * kib
	for i, it := range items {
		e := md[32+32*i:]
		copy(e, guidBytes(it.g))
		binary.LittleEndian.PutUint32(e[16:], uint32(at))
		binary.LittleEndian.PutUint32(e[20:], uint32(len(it.b)))
		binary.LittleEndian.PutUint32(e[24:], it.flags)
		copy(md[at:], it.b)
		at += (len(it.b) + 7) / 8 * 8
	}
	f.WriteAt(md, mdOff)

	// BAT, payload blocks and sector bitmaps.
	bat := make([]byte, total*8)
	bitmaps := map[int64][]byte{}
	for blk, w := range blocks {
		e := w.state
		if w.state == pbFullyPresent || w.state == pbPartiallyPresent {
			f.WriteAt(w.data, next)
			e |= uint64(next)
			next += bs
		}
		if w.state == pbPartiallyPresent {
			c := blk / cr
			if bitmaps[c] == nil {
				bitmaps[c] = make([]byte, sectorBitmapSize)
			}
			base := (blk % cr) * (bs / lss)
			for s := int64(0); s < bs/lss; s++ {
				if w.present(s) {
					n := base + s
					bitmaps[c][n/8] |= 1 << uint(n%8)
				}
			}
		}
		binary.LittleEndian.PutUint64(bat[(blk+blk/cr)*8:], e)
	}
	for c, b := range bitmaps {
		f.WriteAt(b, next)
		binary.LittleEndian.PutUint64(bat[(c*(cr+1)+cr)*8:], uint64(next)|sbPresent)
		next += sectorBitmapSize
	}
	f.WriteAt(bat, batOff)
	f.Truncate(next)
	return dw
}

// ---------------------------------------------------------------------------
// VHD differencing, on the qemu-made dynamic VHD. Self-consistent only.

func TestVHDDifferencing(t *testing.T) {
	dir := t.TempDir()
	parent := fixture(t, dir, "dyn.vhd")
	pb, _ := os.ReadFile(parent)
	pfoot := pb[len(pb)-512:]
	want := rawImage()
	const bs = 2 * mib
	n := int64((rawSize + bs - 1) / bs)
	bmLen := int64(512)
	batOff := int64(1536)
	batLen := (4*n + 511) / 512 * 512
	locOff := batOff + batLen
	rel := []byte{}
	for _, r := range `.\dyn.vhd` {
		rel = append(rel, byte(r), byte(r>>8))
	}
	next := locOff + 512
	bat := make([]byte, batLen)
	for i := range bat {
		bat[i] = 0xff
	}
	body := map[int64][]byte{}
	type blk struct {
		idx     int64
		present func(s int64) bool
	}
	for _, b := range []blk{{1, func(s int64) bool { return s < 100 }}, {3, func(int64) bool { return true }}, {9, func(s int64) bool { return s%3 == 0 }}} {
		bm := make([]byte, bmLen)
		data := pat2(b.idx, bs, 7)
		for s := int64(0); s < bs/512; s++ {
			if b.present(s) {
				bm[s/8] |= 0x80 >> uint(s%8)
				o := b.idx*bs + s*512
				if o < rawSize {
					copy(want[o:o+512], data[s*512:])
				}
			}
		}
		binary.BigEndian.PutUint32(bat[4*b.idx:], uint32(next/512))
		body[next] = append(bm, data...)
		next += bmLen + bs
	}
	foot := make([]byte, 512)
	copy(foot, "conectix")
	binary.BigEndian.PutUint32(foot[8:], 2)
	binary.BigEndian.PutUint32(foot[12:], 0x10000)
	binary.BigEndian.PutUint64(foot[16:], 512)
	binary.BigEndian.PutUint64(foot[40:], rawSize)
	binary.BigEndian.PutUint64(foot[48:], rawSize)
	binary.BigEndian.PutUint32(foot[60:], vhdDifferencing)
	copy(foot[68:], "child-unique-id!")
	binary.BigEndian.PutUint32(foot[64:], vhdChecksum(foot, 64))
	dh := make([]byte, 1024)
	copy(dh, "cxsparse")
	binary.BigEndian.PutUint64(dh[8:], ^uint64(0))
	binary.BigEndian.PutUint64(dh[16:], uint64(batOff))
	binary.BigEndian.PutUint32(dh[24:], 0x10000)
	binary.BigEndian.PutUint32(dh[28:], uint32(n))
	binary.BigEndian.PutUint32(dh[32:], bs)
	copy(dh[40:56], pfoot[68:84])
	copy(dh[576:], "W2ru")
	binary.BigEndian.PutUint32(dh[580:], 512)
	binary.BigEndian.PutUint32(dh[584:], uint32(len(rel)))
	binary.BigEndian.PutUint64(dh[592:], uint64(locOff))
	binary.BigEndian.PutUint32(dh[36:], vhdChecksum(dh, 36))
	p := filepath.Join(dir, "child.avhd")
	f, _ := os.Create(p)
	f.WriteAt(foot, 0)
	f.WriteAt(dh, 512)
	f.WriteAt(bat, batOff)
	f.WriteAt(rel, locOff)
	for off, b := range body {
		f.WriteAt(b, off)
	}
	f.WriteAt(foot, next)
	f.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Kind() != "differencing" || d.Format() != "vhd" || len(d.Chain()) != 2 {
		t.Fatalf("kind %s format %s chain %v", d.Kind(), d.Format(), d.Chain())
	}
	compareAll(t, d, want)
	checkAlloc(t, d, want, [][2]int64{{12 * mib, 16 * mib}})

	// Another parent identity: refused.
	copy(pb[len(pb)-512+68:], "something-else!!")
	binary.BigEndian.PutUint32(pb[len(pb)-512+64:], vhdChecksum(pb[len(pb)-512:], 64))
	copy(pb[0:512], pb[len(pb)-512:])
	os.WriteFile(parent, pb, 0o600)
	if _, err := Open(p); !errors.Is(err, ErrParentMismatch) {
		t.Fatalf("VHD parent mismatch: %v", err)
	}
}

func crc32c(b []byte) uint32 { return crc32.Checksum(b, castagnoli) }

var _ transfer.AllocHinter = (*Disk)(nil)
