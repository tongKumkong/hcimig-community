package source

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// Records made by hand, as NTFS lays them out (FILE header, update sequence
// array, attributes, end mark), for the decoding of file records that
// places $LogFile and $Bitmap (release 142).

func align8(n int) int { return (n + 7) &^ 7 }

func utf16le(s string) []byte {
	var b []byte
	for _, r := range s {
		b = append(b, byte(r), byte(r>>8))
	}
	return b
}

func nonResAttr(typ uint32, name string, startVCN int64, runs []byte) []byte {
	nameOff := 64
	runOff := align8(nameOff + 2*len(name))
	ln := align8(runOff + len(runs))
	a := make([]byte, ln)
	binary.LittleEndian.PutUint32(a[0:], typ)
	binary.LittleEndian.PutUint32(a[4:], uint32(ln))
	a[8] = 1
	a[9] = byte(len(name))
	binary.LittleEndian.PutUint16(a[10:], uint16(nameOff))
	binary.LittleEndian.PutUint64(a[16:], uint64(startVCN))
	binary.LittleEndian.PutUint16(a[32:], uint16(runOff))
	copy(a[nameOff:], utf16le(name))
	copy(a[runOff:], runs)
	return a
}

func resAttr(typ uint32, name string, value []byte) []byte {
	nameOff := 24
	valOff := align8(nameOff + 2*len(name))
	ln := align8(valOff + len(value))
	a := make([]byte, ln)
	binary.LittleEndian.PutUint32(a[0:], typ)
	binary.LittleEndian.PutUint32(a[4:], uint32(ln))
	a[9] = byte(len(name))
	binary.LittleEndian.PutUint16(a[10:], uint16(nameOff))
	binary.LittleEndian.PutUint32(a[16:], uint32(len(value)))
	binary.LittleEndian.PutUint16(a[20:], uint16(valOff))
	copy(a[nameOff:], utf16le(name))
	copy(a[valOff:], value)
	return a
}

// fileRecord makes a record of size bytes in use, with the update sequence
// applied as on disk when onDisk.
func fileRecord(size int, onDisk bool, attrs ...[]byte) []byte {
	r := make([]byte, size)
	copy(r, "FILE")
	sectors := size / 512
	binary.LittleEndian.PutUint16(r[4:], 48)
	binary.LittleEndian.PutUint16(r[6:], uint16(sectors+1))
	first := align8(48 + 2*(sectors+1))
	binary.LittleEndian.PutUint16(r[20:], uint16(first))
	binary.LittleEndian.PutUint16(r[22:], 1) // in use
	off := first
	for _, a := range attrs {
		copy(r[off:], a)
		off += len(a)
	}
	binary.LittleEndian.PutUint32(r[off:], attrEnd)
	off += 8
	binary.LittleEndian.PutUint32(r[24:], uint32(off))
	binary.LittleEndian.PutUint32(r[28:], uint32(size))
	if onDisk {
		usn := []byte{0x07, 0x00}
		copy(r[48:], usn)
		for k := 1; k <= sectors; k++ {
			end := k*512 - 2
			copy(r[48+2*k:], r[end:end+2])
			copy(r[end:], usn)
		}
	}
	return r
}

func TestDecodeRunsSparseAndNegative(t *testing.T) {
	runs := []byte{
		0x21, 0x10, 0x00, 0x10, // 16 clusters at 0x1000
		0x01, 0x20, // 32 sparse
		0x21, 0x08, 0x00, 0xF8, // 8 clusters at 0x1000-0x800
		0x11, 0x04, 0x80, // 4 clusters at 0x800-128 (one byte, high bit: negative)
		0x21, 0x02, 0x80, 0x00, // 2 clusters at 0x780+0x80 (two bytes: positive)
		0x00,
	}
	got, err := decodeRuns(runs, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []lcnRun{{0, 0x1000, 16}, {16, -1, 32}, {48, 0x800, 8}, {56, 0x780, 4}, {60, 0x800, 2}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	// A list that starts further in (an extent in another record).
	if got, _ := decodeRuns([]byte{0x11, 0x05, 0x10, 0}, 1000); !reflect.DeepEqual(got, []lcnRun{{1000, 0x10, 5}}) {
		t.Fatalf("%+v", got)
	}
	for _, bad := range [][]byte{
		{0x21, 0x10},             // cut short
		{0x21, 0x10, 0x00, 0x10}, // no end mark
		{0x11, 0x01, 0xF0, 0x00}, // before the volume's start
		{0x10, 0x05, 0x00},       // no length bytes
		{0x11, 0x00, 0x05, 0x00}, // length 0
	} {
		if _, err := decodeRuns(bad, 0); err == nil {
			t.Errorf("%x: no error", bad)
		}
	}
}

type fakeRecords struct {
	recs     map[int64][]byte
	clusters map[int64][]byte // by LCN, cs bytes each
	cs       int64
}

func (f fakeRecords) Record(num int64) ([]byte, error) {
	r, ok := f.recs[num]
	if !ok {
		return nil, fmt.Errorf("file record %d is %w", num, errRecordFree)
	}
	rec := append([]byte(nil), r...)
	return rec, fixupRecord(rec, 512)
}

func (f fakeRecords) Clusters(lcn, n int64) ([]byte, error) {
	var b []byte
	for i := int64(0); i < n; i++ {
		c, ok := f.clusters[lcn+i]
		if !ok {
			c = make([]byte, f.cs)
		}
		b = append(b, c...)
	}
	return b, nil
}

// $LogFile and $Bitmap as they lie: one $DATA each; $MFT with its $DATA
// and its $BITMAP; the update sequence on disk or put back already.
func TestRecordRunsOfMetadata(t *testing.T) {
	src := fakeRecords{cs: 4096, recs: map[int64][]byte{
		recLogFile: fileRecord(1024, true, resAttr(0x10, "", make([]byte, 72)), resAttr(0x30, "", make([]byte, 82)),
			nonResAttr(attrData, "", 0, []byte{0x32, 0x00, 0x40, 0x00, 0x00, 0x02, 0})), // 16384 clusters at 0x20000
		recBitmap: fileRecord(1024, false, nonResAttr(attrData, "", 0, []byte{0x31, 0x50, 0x40, 0x0D, 0x03, 0})), // 80 at 0x30D40
		recMFT: fileRecord(4096, true, nonResAttr(attrData, "", 0, []byte{0x31, 0x40, 0x00, 0x00, 0x0C, 0x21, 0x40, 0x00, 0xF0, 0}),
			nonResAttr(0xB0, "", 0, []byte{0x11, 0x01, 0x02, 0})),
	}}
	got, err := recordRuns(src, recLogFile, nil)
	if err != nil || !reflect.DeepEqual(got, []lcnRun{{0, 0x20000, 16384}}) {
		t.Fatalf("$LogFile: %+v %v", got, err)
	}
	got, err = recordRuns(src, recBitmap, nil)
	if err != nil || !reflect.DeepEqual(got, []lcnRun{{0, 200000, 80}}) {
		t.Fatalf("$Bitmap: %+v %v", got, err)
	}
	got, err = recordRuns(src, recMFT, nil)
	want := []lcnRun{{0, 0xC0000, 64}, {64, 0xC0000 - 0x1000, 64}, {0, 2, 1}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("$MFT: %+v %v", got, err)
	}
	// Only its $DATA.
	if got, _ := recordRuns(src, recMFT, func(typ uint32, _ string) bool { return typ == attrData }); len(got) != 2 {
		t.Fatalf("$MFT $DATA: %+v", got)
	}
	ext, err := runExtents(want, 1<<20, 40<<30, 4096, 10<<20)
	if err != nil || len(ext) != 3 || ext[0] != (transfer.Extent{Offset: 1<<20 + 2*4096, Length: 4096}) {
		t.Fatalf("extents %+v %v", ext, err)
	}
	if _, err := runExtents([]lcnRun{{0, 100, 10}}, 0, 1<<40, 4096, 105); err == nil {
		t.Fatal("a run past the volume's clusters")
	}
	if _, err := recordRuns(src, 77, nil); err == nil {
		t.Fatal("a record not in use")
	}
}

func listEntryBytes(typ uint32, name string, vcn, rec int64) []byte {
	ln := align8(26 + 2*len(name))
	e := make([]byte, ln)
	binary.LittleEndian.PutUint32(e[0:], typ)
	binary.LittleEndian.PutUint16(e[4:], uint16(ln))
	e[6] = byte(len(name))
	e[7] = 26
	binary.LittleEndian.PutUint64(e[8:], uint64(vcn))
	binary.LittleEndian.PutUint64(e[16:], uint64(rec)|3<<48) // with a sequence number
	copy(e[26:], utf16le(name))
	return e
}

// A file whose $DATA does not fit in its record: an $ATTRIBUTE_LIST sends
// its parts to other records, in the record (resident) or, longer, in
// clusters of its own.
func TestRecordRunsThroughAttributeList(t *testing.T) {
	var list []byte
	list = append(list, listEntryBytes(0x10, "", 0, 100)...)
	list = append(list, listEntryBytes(attrData, "", 0, 200)...)
	list = append(list, listEntryBytes(attrData, "", 0x30, 201)...)
	list = append(list, listEntryBytes(attrData, "$J", 0, 202)...) // another stream, not wanted below
	src := fakeRecords{cs: 4096, recs: map[int64][]byte{
		100: fileRecord(1024, true, resAttr(0x10, "", make([]byte, 48)), resAttr(attrList, "", list)),
		200: fileRecord(1024, true, nonResAttr(attrData, "", 0, []byte{0x21, 0x30, 0x00, 0x50, 0})),
		201: fileRecord(1024, false, nonResAttr(attrData, "", 0x30, []byte{0x21, 0x10, 0x00, 0x60, 0x01, 0x08, 0})),
		202: fileRecord(1024, true, nonResAttr(attrData, "$J", 0, []byte{0x11, 0x01, 0x09, 0})),
	}}
	unnamedData := func(typ uint32, name string) bool { return typ == attrData && name == "" }
	got, err := recordRuns(src, 100, unnamedData)
	// Each part's runs start from cluster 0 again.
	want := []lcnRun{{0, 0x5000, 0x30}, {0x30, 0x6000, 0x10}, {0x40, -1, 8}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v %v\nwant %+v", got, err, want)
	}
	if got, _ := recordRuns(src, 100, nil); len(got) != 4 {
		t.Fatalf("every attribute: %+v", got)
	}
	// The list itself in clusters (non-resident): read from there.
	src.recs[100] = fileRecord(1024, true, nonResAttr(attrList, "", 0, []byte{0x11, 0x01, 0x40, 0}))
	cl := make([]byte, 4096)
	copy(cl, list)
	src.clusters = map[int64][]byte{0x40: cl}
	got, err = recordRuns(src, 100, unnamedData)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("list in clusters: %+v %v", got, err)
	}
	// A part in a record that cannot be read: an error, nothing kept.
	delete(src.recs, 201)
	if _, err := recordRuns(src, 100, unnamedData); err == nil || !strings.Contains(err.Error(), "file record 201") {
		t.Fatalf("%v", err)
	}
}

func TestFixupRecord(t *testing.T) {
	r := fileRecord(1024, true, nonResAttr(attrData, "", 0, []byte{0x11, 0x01, 0x02, 0}))
	if r[510] != 0x07 || r[1022] != 0x07 {
		t.Fatal("the test record is not as on disk")
	}
	if err := fixupRecord(r, 512); err != nil {
		t.Fatal(err)
	}
	if r[510] == 0x07 && r[511] == 0x00 {
		t.Fatal("the sector end was not put back")
	}
	if _, err := parseRecord(r); err != nil {
		t.Fatal(err)
	}
	if err := fixupRecord([]byte("BAAD"+strings.Repeat("\x00", 60)), 512); err == nil {
		t.Fatal("not a record")
	}
	free := fileRecord(1024, false)
	free[22] = 0
	if _, err := parseRecord(free); err == nil {
		t.Fatal("a record not in use")
	}
}

func TestMetaFirst(t *testing.T) {
	got := metaFirst([]string{`\Program Files\a.exe::$DATA`, `\$LogFile::$DATA`, "(bytes 1 to 2 of the disk: …)", `\b.dll::$DATA`, `$Bitmap`})
	want := []string{`\$LogFile::$DATA`, "(bytes 1 to 2 of the disk: …)", `$Bitmap`, `\Program Files\a.exe::$DATA`, `\b.dll::$DATA`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
}
